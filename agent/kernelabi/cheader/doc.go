// Package cheader reads the layout of struct kernel_log from the kernel
// header with cgo, and renders it as Go constants for package kernelabi.
//
// kernel_log.h here is a symlink to the header in kernel/. Go's build cache
// tracks headers in the package directory, so editing the header always
// rebuilds this package; an #include from outside it would not.
//
// Only the generator and the layout test import this package, so the agent
// itself builds without cgo; without cgo this package is just this file.
package cheader
