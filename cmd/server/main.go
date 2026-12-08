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

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	if err := run(ctx, logger); err != nil {
		logger.Error("exiting", "err", err)
		os.Exit(1)
	}
}

// run starts the server and blocks until ctx is cancelled, then shuts down.
func run(ctx context.Context, logger *slog.Logger) error {
	logger.Info("ready")
	<-ctx.Done()
	logger.Info("shutting down", "reason", context.Cause(ctx).Error())
	return nil
}
