// Command cnpg-admin manages CloudNativePG clusters and databases.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"github.com/pscsmoke/cnpg-admin/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := cli.NewRootCommand(os.Stdout, os.Stderr).ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
