package contract

import (
	"strings"
	"testing"
)

func TestValidDroneID(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"drn-0042", "d", "DRN_7.a", strings.Repeat("a", 64)} {
		if !ValidDroneID(id) {
			t.Errorf("%q refused", id)
		}
	}
	for _, id := range []string{"", ".x", "_x", "a/b", "é", "a\x00", "drone 7", strings.Repeat("a", 65)} {
		if ValidDroneID(id) {
			t.Errorf("%q accepted", id)
		}
	}
}
