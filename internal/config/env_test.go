package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDefaultsWhenUnsetOrBlank(t *testing.T) {
	e := FromMap(map[string]string{"BLANK": "  "})
	if got := e.String("MISSING", "def"); got != "def" {
		t.Errorf("String = %q", got)
	}
	if got := e.String("BLANK", "def"); got != "def" {
		t.Errorf("String of a blank value = %q", got)
	}
	if got := e.Int("MISSING", 7, 1); got != 7 {
		t.Errorf("Int = %d", got)
	}
	if got := e.Duration("MISSING", time.Second); got != time.Second {
		t.Errorf("Duration = %v", got)
	}
	if got := e.List("MISSING", []string{"a"}); !slices.Equal(got, []string{"a"}) {
		t.Errorf("List = %v", got)
	}
	if err := e.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestParsesValues(t *testing.T) {
	e := FromMap(map[string]string{"S": " x ", "N": "42", "D": "250ms", "L": " a, ,b ,"})
	if e.String("S", "") != "x" || e.Int("N", 0, 1) != 42 || e.Duration("D", 0) != 250*time.Millisecond ||
		!slices.Equal(e.List("L", nil), []string{"a", "b"}) {
		t.Fatal("a value was not parsed")
	}
	if err := e.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestReportsEveryBadValueAndKeepsDefaults(t *testing.T) {
	e := FromMap(map[string]string{"N": "ten", "LOW": "0", "D": "1 second", "NEG": "-1s"})
	if e.Int("N", 5, 1) != 5 || e.Int("LOW", 5, 1) != 5 || e.Duration("D", time.Second) != time.Second ||
		e.Duration("NEG", time.Second) != time.Second {
		t.Fatal("a bad value did not fall back to the default")
	}
	err := e.Err()
	if err == nil {
		t.Fatal("no error")
	}
	for _, name := range []string{"N=", "LOW=", "D=", "NEG="} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %q does not name %s", err, name)
		}
	}
}
