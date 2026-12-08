// Command server is the central server: it ingests batches from drone agents, keeps fleet state, raises alerts, delivers commands and streams live data to the dashboard.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil)).With("service", "server")

	if err := runUntilSignal(logger); err != nil {
		logger.Error("exiting", "err", err)
		os.Exit(1)
	}
}

// runUntilSignal runs until SIGTERM or Ctrl-C. It is separate from main so its
// deferred cleanup runs before main calls os.Exit.
func runUntilSignal(logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	return run(ctx, logger)
}

// run starts the server and blocks until ctx is canceled, then shuts down.
func run(ctx context.Context, logger *slog.Logger) error {
	logger.Info("ready")
	<-ctx.Done()
	logger.Info("shutting down", "reason", context.Cause(ctx).Error())
	return nil
}
