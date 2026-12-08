// Package agent is the edge agent that runs on each drone: it decodes kernel
// log records, buffers them in rings, ships batches to the server and polls
// for commands.
package agent
