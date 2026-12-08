package simulator

import (
	"errors"
	"fmt"
	"strings"
)

// SocketPlaceholder stands for a drone's kernel socket path in a
// GeneratorCommand.
const SocketPlaceholder = "{socket}"

// GeneratorCommand is the command that starts one drone's kernel generator:
// the program, then its arguments. Every {socket} in them is replaced with
// the drone's socket path. It is run directly, without a shell.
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

// For returns the program and arguments for the drone whose socket is at socket.
func (c GeneratorCommand) For(socket string) []string {
	args := make([]string, len(c))
	for i, arg := range c {
		args[i] = strings.ReplaceAll(arg, SocketPlaceholder, socket)
	}
	return args
}
