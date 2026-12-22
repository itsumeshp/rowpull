// Command rowpull copies one row and everything it needs from a MySQL database.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/itsumeshp/rowpull/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
