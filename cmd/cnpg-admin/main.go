// Command cnpg-admin manages CloudNativePG clusters and databases.
package main

import (
	"context"
	"errors"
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
		if errors.Is(err, cli.ErrHealth) || errors.Is(err, cli.ErrMetrics) || errors.Is(err, cli.ErrMonitoring) || errors.Is(err, cli.ErrAuditBroken) || errors.Is(err, cli.ErrDrift) || errors.Is(err, cli.ErrAlerts) {
			os.Exit(3)
		}
		os.Exit(1)
	}
}
