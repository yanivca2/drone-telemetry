// Package kernelabi holds the binary layout of struct kernel_log, generated
// from the kernel header (kernel/kernel_log.h) so the decoder never repeats
// it by hand. After changing the header, run `go generate ./agent/kernelabi`
// and commit layout_gen.go; a cgo test fails while the two disagree.
package kernelabi

//go:generate go run ./internal/gen -o layout_gen.go
