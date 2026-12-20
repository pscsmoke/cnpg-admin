package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/fleet"
	"github.com/pscsmoke/cnpg-admin/internal/web"
)

func newServeCommand(g *globalOptions) *cobra.Command {
	var (
		addr         string
		namespace    string
		timeout      time.Duration
		allowedHosts []string
	)
	cmd := &cobra.Command{
		Use:     "serve",
		Aliases: []string{"web"},
		Short:   "Open the web dashboard on this machine",
		Long: `Serve the web dashboard on localhost, using your kubeconfig.

The dashboard acts as you: every read and change uses your kubeconfig
credentials, so Kubernetes RBAC decides what it can do, as for the CLI and
TUI. Actions you are not allowed to take are greyed out.

Changes work as in the CLI: the change is checked by the API server in a dry
run and shown first, and drops ask you to type the name.

It prints a link with a one-time session token. Only a browser that opened
that link can use the dashboard. It listens on 127.0.0.1 by default; if you
bind another address, anyone who gets the link acts with your credentials.`,
		Example: `  cnpg-admin serve
  cnpg-admin serve --context prod-eu,prod-us -n databases
  cnpg-admin serve --addr 127.0.0.1:9000`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			contexts, err := fleetContexts(g)
			if err != nil {
				return err
			}
			rec, err := g.recorder(audit.Web, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			token, err := web.NewToken()
			if err != nil {
				return err
			}
			l := g.loader()
			srv, err := web.New(web.Config{
				Contexts:      contexts,
				List:          fleet.KubeLister(l, fleet.Scope{Namespace: namespace, AllNamespaces: namespace == ""}),
				Connect:       l.Connect,
				Timeout:       timeout,
				Token:         token,
				AllowedHosts:  allowedHosts,
				Version:       Version,
				Audit:         cmd.ErrOrStderr(),
				Recorder:      rec,
				MetricsSource: g.metricsSource,
			})
			if err != nil {
				return err
			}
			ln, err := net.Listen("tcp", addr)
			if err != nil {
				return err
			}
			host, port, _ := net.SplitHostPort(ln.Addr().String())
			ip := net.ParseIP(host)
			if ip == nil || !ip.IsLoopback() {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: listening on %s, not just this machine. Anyone with the link below acts with your Kubernetes credentials.\n", host)
				host = "localhost"
			}
			if ip != nil && ip.To4() == nil && ip.IsLoopback() {
				host = "[" + host + "]"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "cnpg-admin web dashboard for %d context(s)\nOpen: http://%s:%s/?token=%s\nPress Ctrl+C to stop.\n", len(contexts), host, port, token)

			hs := &http.Server{Handler: srv, ReadHeaderTimeout: 10 * time.Second}
			errc := make(chan error, 1)
			go func() { errc <- hs.Serve(ln) }()
			select {
			case err := <-errc:
				return err
			case <-cmd.Context().Done():
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := hs.Shutdown(ctx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
					return err
				}
				return nil
			}
		},
	}
	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1:8484", "address to listen on")
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "show one namespace (default: every namespace)")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Second, "how long to wait for each context in the fleet view")
	cmd.Flags().StringSliceVar(&allowedHosts, "allowed-host", nil, "extra host name(s) the browser may use to reach the server, such as a port-forward name")
	return cmd
}
