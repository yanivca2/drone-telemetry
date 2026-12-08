//go:build !race

// The race detector makes sync.Pool drop items on purpose, so allocation
// counts are only meaningful without it.

package agent

import "testing"

func TestDecoderDoesNotAllocate(t *testing.T) {
	d := NewDecoder(goldenStream(t), nil)
	allocs := testing.AllocsPerRun(10000, func() {
		e, err := d.Next()
		if err != nil {
			t.Fatal(err)
		}
		e.Release()
	})
	if allocs != 0 {
		t.Fatalf("%v allocations per record, want 0", allocs)
	}
}
