// Command simulator runs a fleet of simulated drones, each with a mock kernel and an edge agent.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("service", "simulator")

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	if err := run(ctx, logger); err != nil {
		logger.Error("exiting", "err", err)
		os.Exit(1)
	}
}

// run starts the simulator and blocks until ctx is cancelled, then shuts down.
func run(ctx context.Context, logger *slog.Logger) error {
	logger.Info("ready")
	<-ctx.Done()
	logger.Info("shutting down", "reason", context.Cause(ctx).Error())
	return nil
}
