// Package config reads settings from environment variables. Every limit,
// interval and timeout the design docs name is a setting with the documented
// default; this package parses them and reports every bad value at once.
package config

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Env reads typed settings from a lookup function (os.LookupEnv in
// production, a map in tests) and collects every parse error.
type Env struct {
	lookup func(string) (string, bool)
	errs   []error
}

// New returns an Env reading from lookup.
func New(lookup func(string) (string, bool)) *Env {
	return &Env{lookup: lookup}
}

// FromMap returns an Env reading from m, for tests.
func FromMap(m map[string]string) *Env {
	return New(func(k string) (string, bool) { v, ok := m[k]; return v, ok })
}

func (e *Env) raw(name string) (string, bool) {
	v, ok := e.lookup(name)
	v = strings.TrimSpace(v)
	return v, ok && v != ""
}

func (e *Env) fail(name, value, want string) {
	e.errs = append(e.errs, fmt.Errorf("%s=%q: want %s", name, value, want))
}

// String returns the variable, or def when it is unset or empty.
func (e *Env) String(name, def string) string {
	if v, ok := e.raw(name); ok {
		return v
	}
	return def
}

// List returns the comma-separated variable with empty items removed, or def.
func (e *Env) List(name string, def []string) []string {
	v, ok := e.raw(name)
	if !ok {
		return def
	}
	var out []string
	for item := range strings.SplitSeq(v, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// Int returns the variable as an integer of at least min, or def.
func (e *Env) Int(name string, def, minimum int) int {
	v, ok := e.raw(name)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < minimum {
		e.fail(name, v, fmt.Sprintf("an integer >= %d", minimum))
		return def
	}
	return n
}

// Duration returns the variable as a Go duration ("1s", "250ms") greater than zero, or def.
func (e *Env) Duration(name string, def time.Duration) time.Duration {
	v, ok := e.raw(name)
	if !ok {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		e.fail(name, v, "a positive duration such as 1s or 250ms")
		return def
	}
	return d
}

// Bytes returns the variable as a positive size in bytes, or def. It takes a
// plain number of bytes or one with a KB or MB suffix (1 KB = 1024 bytes), as
// in "256KB" or "16MB".
func (e *Env) Bytes(name string, def int) int {
	v, ok := e.raw(name)
	if !ok {
		return def
	}
	digits, unit := v, 1
	for suffix, size := range map[string]int{"KB": 1 << 10, "MB": 1 << 20} {
		if d, found := strings.CutSuffix(strings.ToUpper(v), suffix); found {
			digits, unit = strings.TrimSpace(d), size
		}
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n <= 0 || n > math.MaxInt/unit {
		e.fail(name, v, "a positive size such as 262144, 256KB or 16MB")
		return def
	}
	return n * unit
}

// Rate returns the variable as a positive number per second, written "200/s"
// or "200", or def.
func (e *Env) Rate(name string, def int) int {
	v, ok := e.raw(name)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), "/s")))
	if err != nil || n <= 0 {
		e.fail(name, v, "a positive rate such as 200/s")
		return def
	}
	return n
}

// Bool returns the variable as true or false (also 1 or 0), or def.
func (e *Env) Bool(name string, def bool) bool {
	v, ok := e.raw(name)
	if !ok {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		e.fail(name, v, "true or false")
		return def
	}
	return b
}

// Err returns every parse error so far, joined, or nil.
func (e *Env) Err() error { return errors.Join(e.errs...) }
