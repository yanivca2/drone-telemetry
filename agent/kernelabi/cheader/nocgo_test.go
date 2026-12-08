//go:build !cgo

package cheader

import (
	"os"
	"testing"
)

// Without cgo the layout cannot be checked against the header. That is fine
// on a laptop without a C compiler, but CI must always check it.
func TestLayoutNeedsCgo(t *testing.T) {
	if os.Getenv("CI") != "" {
		t.Fatal("cgo is off in CI: the generated kernel layout is not checked against the header")
	}
	t.Skip("cgo is off: the kernel layout is not checked against the header")
}
