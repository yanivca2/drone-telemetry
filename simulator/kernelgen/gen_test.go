package kernelgen

import (
	"bytes"
	"encoding/json"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"drone-telemetry/agent"
	"drone-telemetry/agent/kernelabi"
)

// Parameters of `make -C kernel golden`.
const (
	goldenN    = 200
	goldenSeed = 42
)

var goldenEpoch = time.Unix(0, 1796637600000000000) // GEN_GOLDEN_EPOCH_NS

// golden replays gen_write_golden's generated records (not its hand-built
// edge records): an error episode starts halfway through, and timestamps
// advance by the generator's own intervals.
func golden(n int) []byte {
	g := New(goldenSeed, DefaultRate)
	out := make([]byte, n*kernelabi.RecordSize)
	var now time.Duration
	for i := range n {
		if i == n/2 {
			g.SetMode(ModeError, now)
		}
		g.Next(now, goldenEpoch.Add(now), out[i*kernelabi.RecordSize:])
		now += g.Interval(now)
	}
	return out
}

func TestRecordsAreByteIdenticalToTheCGoldenRecords(t *testing.T) {
	want, err := os.ReadFile("../../kernel/testdata/records.bin")
	if err != nil {
		t.Fatal(err)
	}
	want = want[:goldenN*kernelabi.RecordSize]
	got := golden(goldenN)
	for i := range goldenN {
		r := got[i*kernelabi.RecordSize : (i+1)*kernelabi.RecordSize]
		w := want[i*kernelabi.RecordSize : (i+1)*kernelabi.RecordSize]
		if !bytes.Equal(r, w) {
			t.Fatalf("record %d differs:\n go %x\n  c %x", i, r, w)
		}
	}
}

// goldenJSON is one record of kernel/testdata/records.json.
type goldenJSON struct {
	TimestampNs int64  `json:"timestamp_ns"`
	Level       string `json:"level"`
	ErrorCode   int32  `json:"error_code"`
	FlowID      uint32 `json:"flow_id"`
	Message     string `json:"message"`
}

func TestRecordsDecodeLikeTheCGoldenRecords(t *testing.T) {
	raw, err := os.ReadFile("../../kernel/testdata/records.json")
	if err != nil {
		t.Fatal(err)
	}
	var want []goldenJSON
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	var unknown atomic.Int64
	d := agent.NewDecoder(bytes.NewReader(golden(goldenN)), &unknown)
	for i := range goldenN {
		e, err := d.Next()
		if err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
		got := goldenJSON{e.Timestamp.UnixNano(), e.Level, e.ErrorCode, e.FlowID, string(e.Message())}
		if got != want[i] {
			t.Fatalf("record %d decodes to %+v, want %+v", i, got, want[i])
		}
		e.Release()
	}
	if unknown.Load() != 0 {
		t.Fatalf("%d unknown levels", unknown.Load())
	}
}

func TestModes(t *testing.T) {
	g := New(1, 10)
	if m := g.ModeAt(0); m != ModeNormal {
		t.Fatalf("starts in mode %d", m)
	}
	rec := make([]byte, kernelabi.RecordSize)

	// An error episode: only ERROR and CRITICAL, in one flow, at twice the rate, for 5 s.
	g.SetMode(ModeError, time.Second)
	flow := g.flowID
	for i := range 50 {
		g.Next(time.Second, time.Unix(1, 0), rec)
		if lvl := rec[kernelabi.LogLevelOffset]; lvl < kernelabi.LevelError || g.flowID != flow {
			t.Fatalf("episode record %d: level %d, flow %d (episode flow %d)", i, lvl, g.flowID, flow)
		}
	}
	if d := meanInterval(g, time.Second); d < 40*time.Millisecond || d > 60*time.Millisecond {
		t.Fatalf("mean interval in an error episode = %v, want about 50ms", d)
	}
	if m := g.ModeAt(6 * time.Second); m != ModeNormal || g.flowLeft != 0 {
		t.Fatalf("after 5 s: mode %d, flow left %d", m, g.flowLeft)
	}

	// A storm replaces an episode and multiplies the rate by 250 for 10 s.
	g.SetMode(ModeError, 7*time.Second)
	g.SetMode(ModeStorm, 7*time.Second)
	if g.flowLeft != 0 || g.ModeAt(16*time.Second) != ModeStorm {
		t.Fatalf("storm: flow left %d, mode %d", g.flowLeft, g.mode)
	}
	if d := meanInterval(g, 8*time.Second); d < 320*time.Microsecond || d > 480*time.Microsecond {
		t.Fatalf("mean interval in a storm = %v, want about 400µs", d)
	}
	// Normal ends it early.
	g.SetMode(ModeNormal, 9*time.Second)
	if g.ModeAt(9*time.Second) != ModeNormal {
		t.Fatal("normal did not end the storm")
	}
	if d := meanInterval(g, 9*time.Second); d < 80*time.Millisecond || d > 120*time.Millisecond {
		t.Fatalf("mean interval = %v, want about 100ms", d)
	}
}

func meanInterval(g *Generator, now time.Duration) time.Duration {
	const n = 2000
	var sum time.Duration
	for range n {
		sum += g.Interval(now)
	}
	return sum / n
}

func TestFlowIDsSkipZero(t *testing.T) {
	g := New(1, 1)
	g.flowID = ^uint32(0)
	g.newFlow(1)
	if g.flowID != 1 {
		t.Fatalf("flow after the last ID = %d, want 1", g.flowID)
	}
}

func TestNextDoesNotAllocate(t *testing.T) {
	g := New(7, DefaultRate)
	rec := make([]byte, kernelabi.RecordSize)
	if n := testing.AllocsPerRun(1000, func() { g.Next(0, goldenEpoch, rec) }); n != 0 {
		t.Fatalf("Next allocates %.1f times per record", n)
	}
}
