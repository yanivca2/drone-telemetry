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
	if got := e.Bytes("MISSING", 1024); got != 1024 {
		t.Errorf("Bytes = %d", got)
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

func TestParsesSizes(t *testing.T) {
	for in, want := range map[string]int{"512": 512, "256KB": 256 << 10, "256 kb": 256 << 10, "16MB": 16 << 20, "1mb": 1 << 20} {
		e := FromMap(map[string]string{"B": in})
		if got := e.Bytes("B", 0); got != want || e.Err() != nil {
			t.Errorf("Bytes(%q) = %d, %v; want %d", in, got, e.Err(), want)
		}
	}
	for _, bad := range []string{"0", "-1KB", "KB", "1GB", "1.5MB", "99999999999999999MB"} {
		e := FromMap(map[string]string{"B": bad})
		if got := e.Bytes("B", 7); got != 7 || e.Err() == nil || !strings.Contains(e.Err().Error(), "B=") {
			t.Errorf("Bytes(%q) = %d, %v; want the default and an error", bad, got, e.Err())
		}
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

func TestParsesRates(t *testing.T) {
	for in, want := range map[string]int{"200/s": 200, "50": 50, "7 /s": 7, "9/s\t": 9} {
		e := FromMap(map[string]string{"R": in})
		if got := e.Rate("R", 0); got != want || e.Err() != nil {
			t.Errorf("Rate(%q) = %d, %v; want %d", in, got, e.Err(), want)
		}
	}
	if got := FromMap(nil).Rate("R", 200); got != 200 {
		t.Errorf("unset: %d", got)
	}
	for _, bad := range []string{"0/s", "-5", "fast", "10/min"} {
		e := FromMap(map[string]string{"R": bad})
		if got := e.Rate("R", 9); got != 9 || e.Err() == nil || !strings.Contains(e.Err().Error(), "R=") {
			t.Errorf("Rate(%q) = %d, %v; want the default and an error", bad, got, e.Err())
		}
	}
}

func TestParsesBools(t *testing.T) {
	env := FromMap(map[string]string{"ON": "true", "OFF": "0", "BAD": "maybe"})
	if !env.Bool("ON", false) || env.Bool("OFF", true) || !env.Bool("UNSET", true) || !env.Bool("BAD", true) {
		t.Fatal("bools misread")
	}
	if err := env.Err(); err == nil || !strings.Contains(err.Error(), "BAD") {
		t.Fatalf("err = %v, want BAD reported", err)
	}
}
