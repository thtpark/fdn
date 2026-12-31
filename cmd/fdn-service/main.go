package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/thtpark/fdn/internal/cli"
	"github.com/thtpark/fdn/internal/history"
	"github.com/thtpark/fdn/internal/history/archive"
)

func main() {
	// Only the server links the complete archive. Install the lazy reader
	// before creating any command or serving requests.
	history.Open = archive.Load
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(cli.RunFoundation(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
