package seed

import (
	"errors"
	"testing"
)

// rowsOf feeds COPY one row at a time, leaves out nil rows, and stops at
// the first error.
func TestRowsOf(t *testing.T) {
	bad := errors.New("boot_id \"x\" is not a UUID")
	src := rowsOf([]int{1, 2, 3, 4}, func(n int) ([]any, error) {
		switch n {
		case 2:
			return nil, nil // left out
		case 4:
			return nil, bad
		default:
			return []any{n}, nil
		}
	})
	var got []any
	for src.Next() {
		v, err := src.Values()
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, v...)
	}
	if len(got) != 2 || got[0] != 1 || got[1] != 3 || !errors.Is(src.Err(), bad) {
		t.Fatalf("rows %v, err %v", got, src.Err())
	}
	if src = rowsOf([]int{}, func(int) ([]any, error) { return nil, bad }); src.Next() || src.Err() != nil {
		t.Fatalf("no items: next or err %v", src.Err())
	}
}
