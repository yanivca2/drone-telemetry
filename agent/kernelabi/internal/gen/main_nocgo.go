//go:build !cgo

package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "kernelabi gen: needs cgo (a C compiler) to read kernel_log.h")
	os.Exit(1)
}
