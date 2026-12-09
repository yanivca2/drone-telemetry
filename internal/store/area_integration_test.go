//go:build integration

package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestDronesInBoxUsesTheLatestPosition(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	mustExec(t, pool, `INSERT INTO drones (drone_id, firmware_ver, home_location, location) VALUES
		('drn-0001', '1', point(4.9, 52.4), point(4.90, 52.37)),  -- Amsterdam
		('drn-0002', '1', point(4.9, 52.4), point(5.12, 52.09)),  -- Utrecht
		('drn-0003', '1', point(4.9, 52.4), point(4.48, 51.92)),  -- Rotterdam
		('drn-0004', '1', point(4.9, 52.4), NULL)                 -- no frame yet`)

	ids, err := DronesInBox(t.Context(), pool, Box{MinLon: 4.8, MinLat: 52.0, MaxLon: 5.2, MaxLat: 52.5})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"drn-0001", "drn-0002"}; !slices.Equal(ids, want) {
		t.Fatalf("in the box: %v, want %v", ids, want)
	}
	// The edges count as inside.
	ids, err = DronesInBox(t.Context(), pool, Box{MinLon: 4.48, MinLat: 51.92, MaxLon: 4.48, MaxLat: 51.92})
	if err != nil || !slices.Equal(ids, []string{"drn-0003"}) {
		t.Fatalf("on the edge: %v, %v", ids, err)
	}

	// The query can use the GiST index.
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err = conn.Exec(t.Context(), `SET enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	rows, _ := conn.Query(t.Context(), `EXPLAIN `+dronesInBox, 4.8, 52.0, 5.2, 52.5) //nolint:errcheck // CollectRows reports it
	plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !strings.Contains(strings.Join(plan, "\n"), "drones_location") {
		t.Fatalf("plan:\n%s\n%v", strings.Join(plan, "\n"), err)
	}
	if _, err = conn.Exec(t.Context(), `RESET enable_seqscan`); err != nil {
		t.Fatal(err)
	}
}

func TestDronesInBoxFailsWithoutTheDatabase(t *testing.T) {
	t.Parallel()
	pool, _ := migrated(t)
	pool.Close()
	if _, err := DronesInBox(t.Context(), pool, Box{}); err == nil {
		t.Fatal("no error from a closed pool")
	}
}
