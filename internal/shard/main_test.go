package shard

import (
	"flag"
	"fmt"
	"os"
	"testing"
)

// shuffleChecks is how many random cases each property test runs by
// default (plan task E5.6); -rapid.checks on the command line overrides it.
const shuffleChecks = "1000"

func TestMain(m *testing.M) {
	flag.Parse()
	explicit := false
	flag.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "rapid.checks" })
	if !explicit {
		if err := flag.Set("rapid.checks", shuffleChecks); err != nil {
			fmt.Fprintln(os.Stderr, "shard tests: cannot raise rapid's case count:", err)
			os.Exit(2)
		}
	}
	os.Exit(m.Run())
}
