//go:build cgo

package main

import (
	"flag"
	"fmt"
	"os"

	"drone-telemetry/agent/kernelabi/cheader"
)

func main() {
	out := flag.String("o", "layout_gen.go", "output file")
	flag.Parse()
	src, err := cheader.Render(cheader.Read())
	if err == nil {
		err = os.WriteFile(*out, src, 0o644) //nolint:gosec // G306: a source file, readable like the others.
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "kernelabi gen:", err)
		os.Exit(1)
	}
}
