package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"go.uber.org/zap"
)

// main bootstraps the OCI Registry Mirror process.
//
// Responsibilities:
//   - initialize logging
//   - install OS signal handling for graceful shutdown (SIGINT/SIGTERM)
//   - delegate execution to the CLI root command
//
// The process exits with status 1 if any fatal error occurs during runtime.
func main() {
	os.Exit(run())
}

// run is main without os.Exit, so the deferred calls (signal handler, log
// flush) always run before the process exits.
func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger, err := zap.NewProduction()
	if err != nil {
		panic(err)
	}
	defer func() {
		_ = logger.Sync()
	}()

	// Set global logger
	zap.ReplaceGlobals(logger)

	if err := Execute(ctx); err != nil {
		zap.L().Error("fatal error during execution", zap.Error(err))
		return 1
	}

	zap.L().Info("shutdown complete")
	return 0
}
