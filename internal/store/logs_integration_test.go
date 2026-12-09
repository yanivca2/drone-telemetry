//go:build integration

package store

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"drone-telemetry/internal/contract"
)

// logsDB is a database with 40 stored lines: drones drn-0001 … drn-0004,
// two boots, levels and sources mixed, and many lines sharing a timestamp.
func logsDB(t *testing.T) (*pgxpool.Pool, []string) {
	t.Helper()
	pool, _ := writerDB(t, "")
	base := time.Date(2026, 12, 9, 10, 30, 0, 0, time.UTC)
	levels := []int16{1, 2, 3, 4, 9}
	sources := []string{"kernel", "agent", "server"}
	boots := []string{"aaaaaaaa-0000-4000-8000-000000000001", "bbbbbbbb-0000-4000-8000-000000000002"}
	var keys []string
	for i := range 40 {
		drone := fmt.Sprintf("drn-%04d", i%4+1)
		boot := boots[i%2]
		ts := base.Add(time.Duration(i/5) * time.Second) // five lines per second: ties
		mustExec(t, pool, `INSERT INTO logs (drone_id, boot_id, seq, timestamp, received_at, source, level, error_code, flow_id, message, location, firmware_ver)
			VALUES ($1, $2, $3, $4, $4, $5, $6, 7, 8, $7, point(4.9, 52.4), '1.0')`,
			drone, boot, i, ts, sources[i%3], levels[i%5], fmt.Sprintf("line %d", i))
		keys = append(keys, fmt.Sprintf("line %d", i))
	}
	return pool, keys
}

func messages(lines []StoredLog) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.Message
	}
	return out
}

// The "Done when" check: paging with before goes through every line once,
// newest first, even across lines that share a timestamp.
func TestReadLogsPagesThroughEveryLineOnce(t *testing.T) {
	t.Parallel()
	pool, _ := logsDB(t)
	var all []StoredLog
	var cursor *LogCursor
	for pages := 0; ; pages++ {
		page, err := ReadLogs(t.Context(), pool, LogQuery{Before: cursor, Limit: 7})
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, page...)
		if len(page) < 7 {
			break
		}
		last := page[len(page)-1]
		cursor = &LogCursor{Timestamp: last.Timestamp.Time, DroneID: last.DroneID, BootID: last.BootID, Seq: last.Seq}
		if pages > 10 {
			t.Fatal("paging does not end")
		}
	}
	if len(all) != 40 {
		t.Fatalf("paged through %d lines, want 40", len(all))
	}
	seen := map[string]bool{}
	for i, l := range all {
		if seen[l.Message] {
			t.Fatalf("%s listed twice", l.Message)
		}
		seen[l.Message] = true
		if i > 0 && l.Timestamp.After(all[i-1].Timestamp.Time) {
			t.Fatalf("line %d is newer than the one before", i)
		}
	}
	// Every field comes back.
	first := all[len(all)-1] // line 0
	if first.Message != "line 0" || first.DroneID != "drn-0001" || first.BootID != "aaaaaaaa-0000-4000-8000-000000000001" ||
		first.Seq != 0 || first.Source != "kernel" || first.Level != contract.LevelInfo || first.ErrorCode != 7 || first.FlowID != 8 ||
		first.Location == nil || first.Location.Lat != 52.4 || first.FirmwareVer != "1.0" {
		t.Fatalf("line 0 = %+v", first)
	}

	// A plain time takes the lines strictly older.
	older, err := ReadLogs(t.Context(), pool, LogQuery{Before: &LogCursor{Timestamp: time.Date(2026, 12, 9, 10, 30, 1, 0, time.UTC)}, Limit: 100})
	if err != nil || !slices.Equal(messages(older), []string{"line 3", "line 2", "line 1", "line 4", "line 0"}) {
		t.Fatalf("older than 10:30:01: %v, %v", messages(older), err)
	}
}

func TestReadLogsFilters(t *testing.T) {
	t.Parallel()
	pool, _ := logsDB(t)
	read := func(q LogQuery) []string {
		t.Helper()
		q.Limit = 100
		lines, err := ReadLogs(t.Context(), pool, q)
		if err != nil {
			t.Fatal(err)
		}
		return messages(lines)
	}
	if got := read(LogQuery{DroneID: "drn-0002"}); len(got) != 10 || !strings.HasPrefix(got[0], "line 37") {
		t.Fatalf("one drone: %v", got)
	}
	if got := read(LogQuery{Levels: []string{"CRITICAL"}}); len(got) != 8 || got[0] != "line 38" {
		t.Fatalf("CRITICAL: %v", got) // level index 3: lines 3, 8, …, 38
	}
	if got := read(LogQuery{Levels: []string{"WARN", "ERROR", "CRITICAL", "UNKNOWN"}}); len(got) != 32 {
		t.Fatalf("WARN and up: %d lines", len(got))
	}
	if got := read(LogQuery{Levels: []string{"DEBUG"}}); len(got) != 0 {
		t.Fatalf("DEBUG is never stored: %v", got)
	}
	if got := read(LogQuery{Source: "kernel", DroneID: "drn-0001", Levels: []string{"INFO", "DEBUG"}}); !slices.Equal(got, []string{"line 0"}) {
		t.Fatalf("combined: %v", got) // drn-0001: i%4==0; kernel: i%3==0; INFO: i%5==0 → 0
	}
}

// The queries ReadLogs builds go through the data layer's indexes: one
// drone's lines through logs (drone_id, timestamp DESC), WARN and up across
// the fleet through the partial index, any other severity across the fleet
// through logs (timestamp DESC), cursor and all.
func TestReadLogsUsesTheBackfillIndexes(t *testing.T) {
	t.Parallel()
	pool, _ := logsDB(t)
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err = conn.Exec(t.Context(), `SET enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	// A deployment has several hourly partitions, empty future ones first in
	// newest-first order: with more than one, the plan must merge them in
	// time order rather than sort everything.
	mustExec(t, pool, `CREATE TABLE logs_h9 PARTITION OF logs FOR VALUES FROM ('2026-12-09 09:00Z') TO ('2026-12-09 10:00Z')`)
	mustExec(t, pool, `CREATE TABLE logs_h11 PARTITION OF logs FOR VALUES FROM ('2026-12-09 11:00Z') TO ('2026-12-09 12:00Z')`)
	// Enough lines, from many drones over two hours, that the planner's
	// choices are the ones it makes on real data, not on a handful of rows.
	mustExec(t, pool, `INSERT INTO logs (drone_id, boot_id, seq, timestamp, received_at, source, level, message)
		SELECT 'drn-' || lpad((n % 1000)::text, 4, '0'), 'cccccccc-0000-4000-8000-000000000003', 1000 + n,
			'2026-12-09 09:00Z'::timestamptz + n * interval '360 ms', now(),
			(ARRAY['kernel', 'agent'])[1 + n % 2], (ARRAY[1, 1, 1, 2, 3])[1 + n % 5], 'bulk'
		FROM generate_series(1, 19000) AS n`)
	mustExec(t, pool, `ANALYZE logs`)
	fullSort := regexp.MustCompile(`(?m)(^|->)\s*Sort\s+\(`) // a plain Sort; Incremental Sort is fine
	// Partitions get their own copies of the parent's indexes, under
	// generated names: map each copy back to its parent.
	parentOf := map[string]string{}
	rows, _ := conn.Query(t.Context(), `SELECT c.relname, p.relname FROM pg_inherits i
		JOIN pg_class c ON c.oid = i.inhrelid JOIN pg_class p ON p.oid = i.inhparent WHERE p.relkind = 'I'`) //nolint:errcheck // CollectRows reports it
	pairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var pair [2]string
		return pair, row.Scan(&pair[0], &pair[1])
	})
	if err != nil || len(pairs) == 0 {
		t.Fatalf("partition indexes: %v, %v", pairs, err)
	}
	for _, p := range pairs {
		parentOf[p[0]] = p[1]
	}
	// Index scans of logs_h, the partition with the fixture's lines. The
	// near-empty partitions around it may go through any index.
	scanned := regexp.MustCompile(`(?:Index|Index Only) Scan(?: Backward)? using (\S+) on logs_h |Bitmap Index Scan on (logs_h_\S+)`)
	cursor := &LogCursor{Timestamp: time.Date(2026, 12, 9, 10, 30, 5, 0, time.UTC), DroneID: "drn-0002", BootID: "aaaaaaaa-0000-4000-8000-000000000001", Seq: 9}
	for _, tc := range []struct {
		q     LogQuery
		index string
	}{
		{LogQuery{DroneID: "drn-0001", Limit: 200}, "logs_drone_time"},
		{LogQuery{DroneID: "drn-0001", Before: cursor, Limit: 200}, "logs_drone_time"},
		{LogQuery{Levels: []string{"WARN", "CRITICAL"}, Limit: 200}, "logs_warn_time"},
		{LogQuery{Levels: []string{"WARN", "CRITICAL"}, Before: cursor, Limit: 200}, "logs_warn_time"},
		{LogQuery{Limit: 200}, "logs_time"},
		{LogQuery{Levels: []string{"INFO", "WARN", "ERROR", "CRITICAL"}, Source: "kernel", Before: cursor, Limit: 200}, "logs_time"},
	} {
		sql, args, err := logsSQL(tc.q)
		if err != nil {
			t.Fatal(err)
		}
		rows, _ := conn.Query(t.Context(), "EXPLAIN "+sql, args...) //nolint:errcheck // CollectRows reports it
		plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
		text := strings.Join(plan, "\n")
		var used []string
		for _, m := range scanned.FindAllStringSubmatch(text, -1) {
			name := cmp.Or(m[1], m[2])
			used = append(used, cmp.Or(parentOf[name], name))
		}
		if err != nil || len(used) == 0 || slices.ContainsFunc(used, func(u string) bool { return u != tc.index }) {
			t.Fatalf("%+v: want only %s, used %v in\n%s\n%v", tc.q, tc.index, used, text, err)
		}
		// Across the fleet, many lines match: they must come in index order.
		// For one drone a sort of its few lines is the planner's fair choice.
		if tc.index == "logs_time" && fullSort.MatchString(text) {
			t.Fatalf("%+v: sorts every matching row instead of reading the index in order:\n%s", tc.q, text)
		}
	}
}

// Stored times finer than a millisecond: the cursor keeps them, so paging
// neither skips nor repeats a line.
func TestReadLogsCursorKeepsMicroseconds(t *testing.T) {
	t.Parallel()
	pool, _ := writerDB(t, "")
	at := time.Date(2026, 12, 9, 10, 30, 0, 0, time.UTC)
	for i, us := range []int{900, 500, 100} {
		mustExec(t, pool, `INSERT INTO logs (drone_id, boot_id, seq, timestamp, received_at, source, level, message)
			VALUES ('drn-0001', 'aaaaaaaa-0000-4000-8000-000000000001', $1, $2, $2, 'kernel', 2, $3)`,
			i, at.Add(time.Duration(us)*time.Microsecond), fmt.Sprintf("line %d", i))
	}
	first, err := ReadLogs(t.Context(), pool, LogQuery{Limit: 1})
	if err != nil || len(first) != 1 || first[0].Message != "line 0" || !first[0].At.Equal(at.Add(900*time.Microsecond)) {
		t.Fatalf("first page: %+v, %v", first, err)
	}
	l := first[0]
	rest, err := ReadLogs(t.Context(), pool, LogQuery{Before: &LogCursor{Timestamp: l.At, DroneID: l.DroneID, BootID: l.BootID, Seq: l.Seq}, Limit: 10})
	if err != nil || !slices.Equal(messages(rest), []string{"line 1", "line 2"}) {
		t.Fatalf("after line 0: %v, %v", messages(rest), err)
	}
}

func TestReadLogsReportsFailures(t *testing.T) {
	t.Parallel()
	pool, _ := logsDB(t)
	if _, err := ReadLogs(t.Context(), pool, LogQuery{Before: &LogCursor{DroneID: "drn-0001", BootID: "not-a-uuid"}, Limit: 1}); err == nil {
		t.Fatal("a cursor with a bad boot was accepted")
	}
	pool.Close()
	if _, err := ReadLogs(t.Context(), pool, LogQuery{Limit: 1}); err == nil {
		t.Fatal("no error from a closed pool")
	}
}
