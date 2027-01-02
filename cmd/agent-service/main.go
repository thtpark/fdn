package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/thtpark/fdn/internal/cli"
	"github.com/thtpark/fdn/internal/watchdog"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, args, err := watchdog.Native(ctx, os.Args[1:])
	if err != nil {
		os.Exit(1)
	}
	os.Exit(cli.RunService(ctx, args, os.Stdin, os.Stdout, os.Stderr))
}
