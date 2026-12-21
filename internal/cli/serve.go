package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/fleet"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/web"
)

func newServeCommand(g *globalOptions) *cobra.Command {
	var (
		addr         string
		namespace    string
		timeout      time.Duration
		allowedHosts []string
		auth         string
		inCluster    bool
		team         web.TeamConfig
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
bind another address, anyone who gets the link acts with your credentials.

Team mode (--auth oidc) is for one shared dashboard. People sign in with
your identity provider (OIDC), and every Kubernetes call impersonates them:
their user name and groups, so their own RBAC applies and the API server's
audit log names them. The server's credentials (kubeconfig, or the pod's
service account with --in-cluster) only need the right to impersonate
users and groups; see deploy/team-mode. Map claims the way your API server
does (--oidc-username-claim, --oidc-*-prefix) so RoleBindings match.
Both prefixes are required ("-" for none), because the server can act as
anyone and a name from the provider must not match an existing user or group.
The client secret is read from CNPG_ADMIN_OIDC_CLIENT_SECRET. Sessions are
kept in memory: run one replica, and a restart signs everyone out. Each
session is checked again with the provider every --session-recheck, so
removing someone there ends their session and group changes take effect.`,
		Example: `  cnpg-admin serve
  cnpg-admin serve --context prod-eu,prod-us -n databases
  cnpg-admin serve --addr 127.0.0.1:9000

  # Team mode, in a pod behind an HTTPS ingress
  CNPG_ADMIN_OIDC_CLIENT_SECRET=... cnpg-admin serve --auth oidc --in-cluster \
    --addr :8484 --external-url https://cnpg-admin.example.com \
    --oidc-issuer https://login.example.com --oidc-client-id cnpg-admin \
    --oidc-username-prefix oidc: --oidc-groups-prefix oidc: \
    --oidc-scopes profile,email,offline_access --oidc-allowed-groups dba,platform`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			l := g.loader()
			l.InCluster = inCluster
			var contexts []string
			var err error
			if inCluster {
				contexts = []string{kube.InClusterContext}
			} else if contexts, err = fleetContexts(g); err != nil {
				return err
			}
			rec, err := g.recorder(audit.Web, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			scope := fleet.Scope{Namespace: namespace, AllNamespaces: namespace == ""}
			cfg := web.Config{
				Contexts:      contexts,
				List:          fleet.KubeLister(l, scope),
				Connect:       l.Connect,
				Timeout:       timeout,
				AllowedHosts:  allowedHosts,
				Version:       Version,
				Audit:         cmd.ErrOrStderr(),
				LocalUser:     localUser(),
				Recorder:      rec,
				MetricsSource: g.metricsSource,
			}
			switch auth {
			case "token":
				if inCluster {
					return errors.New("--in-cluster is for team mode; add --auth oidc")
				}
				// A fixed token lets scripts call the API with
				// "Authorization: Bearer" across restarts.
				if t := os.Getenv("CNPG_ADMIN_TOKEN"); t != "" {
					if len(t) < 32 {
						return errors.New("CNPG_ADMIN_TOKEN must be at least 32 characters; generate one with: openssl rand -hex 32")
					}
					cfg.Token = t
				} else if cfg.Token, err = web.NewToken(); err != nil {
					return err
				}
			case "oidc":
				team.ClientSecret = os.Getenv("CNPG_ADMIN_OIDC_CLIENT_SECRET")
				if u, perr := url.Parse(team.ExternalURL); perr == nil && u.Scheme == "http" && !isLocalName(u.Hostname()) {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: --external-url is plain http; session cookies travel unencrypted. Put the server behind HTTPS.\n")
				}
				cfg.Team = &team
				cfg.ConnectAs = l.ConnectAs
				cfg.ListAs = func(as *kube.Impersonation) fleet.Lister { return fleet.KubeListerAs(l, scope, as) }
			default:
				return fmt.Errorf("--auth must be token or oidc, not %q", auth)
			}
			srv, err := web.New(cfg)
			if err != nil {
				return err
			}
			ln, err := net.Listen("tcp", addr)
			if err != nil {
				return err
			}
			if cfg.Team != nil {
				fmt.Fprintf(cmd.OutOrStdout(), "cnpg-admin web dashboard (team mode) for %d context(s)\nListening on %s; people sign in at %s\nPress Ctrl+C to stop.\n", len(contexts), ln.Addr(), strings.TrimRight(team.ExternalURL, "/"))
				return serveUntilDone(cmd.Context(), ln, srv)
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
			fmt.Fprintf(cmd.OutOrStdout(), "cnpg-admin web dashboard for %d context(s)\nOpen: http://%s:%s/?token=%s\nPress Ctrl+C to stop.\n", len(contexts), host, port, cfg.Token)
			return serveUntilDone(cmd.Context(), ln, srv)
		},
	}
	cmd.Flags().StringVar(&addr, "addr", "127.0.0.1:8484", "address to listen on")
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "show one namespace (default: every namespace)")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Second, "how long to wait for each context in the fleet view")
	cmd.Flags().StringSliceVar(&allowedHosts, "allowed-host", nil, "extra host name(s) the browser may use to reach the server, such as a port-forward name")

	f := cmd.Flags()
	f.StringVar(&auth, "auth", "token", "how people sign in: token (single user, your kubeconfig) or oidc (team mode, impersonating each person)")
	f.BoolVar(&inCluster, "in-cluster", false, "team mode: use the pod's service account instead of kubeconfig")
	f.StringVar(&team.ExternalURL, "external-url", "", "team mode: the https address people open; the OIDC redirect URI is this plus /auth/callback")
	f.StringVar(&team.Issuer, "oidc-issuer", "", "team mode: OIDC issuer URL")
	f.StringVar(&team.ClientID, "oidc-client-id", "", "team mode: OIDC client id (secret from CNPG_ADMIN_OIDC_CLIENT_SECRET)")
	f.StringSliceVar(&team.Scopes, "oidc-scopes", []string{"profile", "email"}, "team mode: scopes to request besides openid (add groups if your provider needs it, and offline_access so sessions can be re-checked)")
	f.StringVar(&team.UsernameClaim, "oidc-username-claim", "email", "team mode: ID token claim used as the Kubernetes user name")
	f.StringVar(&team.GroupsClaim, "oidc-groups-claim", "groups", "team mode: ID token claim holding groups (- for none)")
	f.StringVar(&team.UsernamePrefix, "oidc-username-prefix", "", "team mode, required: prefix added to user names, as the API server's --oidc-username-prefix (- for none)")
	f.StringVar(&team.GroupsPrefix, "oidc-groups-prefix", "", "team mode, required unless groups are off: prefix added to group names, as the API server's --oidc-groups-prefix (- for none)")
	f.StringSliceVar(&team.AllowedGroups, "oidc-allowed-groups", nil, "team mode: only admit people in one of these groups (claim values, before the prefix)")
	f.DurationVar(&team.SessionTTL, "session-ttl", 8*time.Hour, "team mode: the longest a sign-in lasts (one hour at most when the provider gives no refresh token)")
	f.DurationVar(&team.SessionRecheck, "session-recheck", 15*time.Minute, "team mode: how often a session is checked again with the provider (needs a refresh token; add offline_access to --oidc-scopes)")
	return cmd
}

func serveUntilDone(ctx context.Context, ln net.Listener, h http.Handler) error {
	// Bound every phase of a connection, so slow or idle clients cannot
	// hold connections open without limit. The longest handler (metrics
	// history from a backend) takes up to a minute.
	hs := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := hs.Shutdown(sctx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return nil
	}
}

// localUser names the person running single-user mode, for audit lines.
func localUser() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return os.Getenv("USER")
}

func isLocalName(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
