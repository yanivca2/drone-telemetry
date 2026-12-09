package simulator

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Placeholders in a GeneratorCommand: the drone's kernel socket path
// (required) and its kernel log rate in events per second (optional; a
// command without it leaves the generator at its own rate).
const (
	SocketPlaceholder = "{socket}"
	RatePlaceholder   = "{rate}"
)

// GeneratorCommand is the command that starts one drone's kernel generator:
// the program, then its arguments. Every {socket} and {rate} in them is
// replaced with the drone's socket path and log rate. It is run directly,
// without a shell.
type GeneratorCommand []string

// ParseGeneratorCommand splits a template such as "mockgen {socket}" on
// whitespace (there is no quoting) and checks it.
func ParseGeneratorCommand(template string) (GeneratorCommand, error) {
	c := GeneratorCommand(strings.Fields(template))
	return c, c.Check()
}

// Check reports a command with no program or no {socket} placeholder.
func (c GeneratorCommand) Check() error {
	if len(c) == 0 || c[0] == "" {
		return errors.New("generator command is empty")
	}
	for _, arg := range c {
		if strings.Contains(arg, SocketPlaceholder) {
			return nil
		}
	}
	return fmt.Errorf("generator command %q has no %s placeholder for the drone's socket path", strings.Join(c, " "), SocketPlaceholder)
}

// For returns the program and arguments for the drone whose socket is at
// socket, logging rate events per second.
func (c GeneratorCommand) For(socket string, rate float64) []string {
	r := strings.NewReplacer(SocketPlaceholder, socket, RatePlaceholder, strconv.FormatFloat(rate, 'g', -1, 64))
	args := make([]string, len(c))
	for i, arg := range c {
		args[i] = r.Replace(arg)
	}
	return args
}

// Bounds of KERNEL_LOG_RATE, as mockgen accepts for --rate.
const (
	MinKernelLogRate = 0.01
	MaxKernelLogRate = 1000.0
)

// ParseKernelLogRate parses KERNEL_LOG_RATE, average kernel events per
// second per drone, written "5/s" or "5".
func ParseKernelLogRate(s string) (float64, error) {
	v, err := strconv.ParseFloat(strings.TrimSuffix(s, "/s"), 64)
	if err != nil || !(v >= MinKernelLogRate && v <= MaxKernelLogRate) {
		return 0, fmt.Errorf("%q is not a rate such as 5/s between %g/s and %g/s", s, MinKernelLogRate, MaxKernelLogRate)
	}
	return v, nil
}
