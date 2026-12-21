package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/clientcert"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

type clientCertTable struct{ certs []clientcert.Cert }

func (t clientCertTable) Headers() []string {
	return []string{"SECRET", "USER", "MADE BY", "EXPIRES", "RENEWAL", "LOGIN", "STATUS"}
}

func (t clientCertTable) Rows() [][]string {
	rows := make([][]string, 0, len(t.certs))
	for _, c := range t.certs {
		exp := "-"
		if c.Expires != nil {
			exp = c.Expires.UTC().Format("2006-01-02")
		}
		if c.Pending {
			exp = "pending"
		}
		renew := "manual"
		if c.AutoRenew {
			renew = "auto"
		}
		login := "no pg_hba cert rule"
		switch {
		case c.HBA.Accepts && c.HBA.PasswordToo:
			login = "cert + password"
		case c.HBA.Accepts && c.HBA.Conditional:
			login = "cert (some dbs/addresses)"
		case c.HBA.Accepts:
			login = "cert"
		}
		rows = append(rows, []string{c.Secret, c.User, string(c.Source), exp, renew, login, levelWord(c.Level)})
	}
	return rows
}

func newClientCertCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "client-cert",
		Aliases: []string{"client-certs", "certificate", "cert", "certs"},
		Short:   "Manage TLS client certificates for passwordless login (list, issue, renew, revoke, auto, get)",
		Long: `Client certificates let a user log in to PostgreSQL with a key instead of a
password. Two ways to get one:

  auto    The operator issues the certificate and renews it before it expires
          (a DatabaseRole's spec.clientCertificate, CNPG 1.30+). Preferred.
  issue   cnpg-admin signs one with the cluster's client CA, as
          "kubectl cnpg certificate" does. Nothing renews it: use renew.

Either way PostgreSQL only takes the certificate when pg_hba has a cert rule
for the user, which CNPG does not add on its own. list shows whether each
user has one; issue and auto add it with --add-hba.

Revoking deletes the Secret. PostgreSQL in CNPG does not check revocation
lists, so a copy of the certificate made earlier still logs in until it
expires unless you also remove the user's cert rule (--remove-hba).`,
	}
	cmd.AddCommand(newClientCertListCommand(g), newClientCertIssueCommand(g), newClientCertRenewCommand(g),
		newClientCertRevokeCommand(g), newClientCertAutoCommand(g), newClientCertGetCommand(g))
	return cmd
}

func newClientCertListCommand(g *globalOptions) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:     "list CLUSTER",
		Aliases: []string{"ls"},
		Short:   "List a cluster's client certificates, who renews them and whether PostgreSQL takes them",
		Long: `List every client certificate the cluster's client CA signed: the ones the
operator issues for DatabaseRoles, and kubernetes.io/tls Secrets made by
cnpg-admin, kubectl cnpg certificate, cert-manager or anything else. It reads
the Secrets in the namespace (list on Secrets); private keys are not shown.`,
		Example: `  cnpg-admin client-cert list pg-main -n db
  cnpg-admin client-cert list pg-main -o json | jq '.certs[] | select(.level != "ok")'`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			kc, err := singleContext(g, cmd.CommandPath())
			if err != nil {
				return err
			}
			clients, ns, err := connectNamespace(g.loader(), kc, namespace)
			if err != nil {
				return err
			}
			inv, err := clientcert.List(cmd.Context(), clients.Client, ns, args[0], time.Now())
			if err != nil {
				return err
			}
			if f != output.Table {
				return output.Render(cmd.OutOrStdout(), f, inv)
			}
			if len(inv.Certs) == 0 {
				cmd.PrintErrln("No client certificates found.")
			} else if err := output.Render(cmd.OutOrStdout(), f, clientCertTable{inv.Certs}); err != nil {
				return err
			}
			errOut := cmd.ErrOrStderr()
			for _, c := range inv.Certs {
				if c.Level != "ok" {
					fmt.Fprintf(errOut, "  %s: %s\n", c.Secret, c.Text)
				}
			}
			ca := "Client CA: " + inv.ClientCA
			if inv.ClientCAExpires != nil {
				ca += ", expires " + inv.ClientCAExpires.UTC().Format("2006-01-02")
			}
			fmt.Fprintln(errOut, ca)
			if !inv.CanSign {
				fmt.Fprintln(errOut, "  "+inv.CannotSign)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	return cmd
}

func newClientCertIssueCommand(g *globalOptions) *cobra.Command {
	var (
		req       clientcert.IssueRequest
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "issue CLUSTER USER",
		Short: "Sign a client certificate for a user with the cluster's client CA",
		Long: `Sign a new client certificate for USER (its common name) with the cluster's
client CA, and store it with its key and the server CA in a kubernetes.io/tls
Secret (default CLUSTER-USER-client-tls), as "kubectl cnpg certificate" does.
It is valid for 90 days unless you pass --days or --lifetime, and nothing
renews it: run "client-cert renew" before it expires, or prefer "client-cert
auto" for a DatabaseRole on CNPG 1.30+.

The key is made on your machine and sent only to the API server. Mount the
Secret in a pod, or write the files with "client-cert get --out DIR".

--add-hba adds "hostssl all USER all cert" at the top of the cluster's
pg_hba rules when no rule takes the certificate yet (a reload, no restart).`,
		Example: `  cnpg-admin client-cert issue pg-main alice -n db --add-hba
  cnpg-admin client-cert issue pg-main etl --days 30 --secret etl-pg-tls --dry-run`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Cluster, req.User = args[0], args[1]
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return clientcert.PlanIssue(ctx, c.Client, r, time.Now())
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVar(&req.Secret, "secret", "", "name of the Secret to create (default: CLUSTER-USER-client-tls)")
	f.IntVar(&req.Days, "days", 0, "days the certificate is valid (default 90)")
	f.DurationVar(&req.Lifetime, "lifetime", 0, "how long the certificate is valid, such as 720h (instead of --days)")
	f.BoolVar(&req.AddHBA, "add-hba", false, "add a pg_hba cert rule for the user when none takes the certificate")
	fl.register(cmd, "issuing")
	return cmd
}

func newClientCertRenewCommand(g *globalOptions) *cobra.Command {
	var (
		req       clientcert.RenewRequest
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "renew CLUSTER SECRET",
		Short: "Sign a new key and certificate for the same user in an existing Secret",
		Long: `Replace the key and certificate in SECRET with new ones for the same user,
signed by the cluster's client CA. It works for certificates made by
cnpg-admin, kubectl cnpg certificate or another tool; the operator and
cert-manager renew their own. The old certificate keeps working until it
expires; pods that mount the Secret get the new files on their own.`,
		Example: `  cnpg-admin client-cert renew pg-main pg-main-alice-client-tls -n db
  cnpg-admin client-cert renew pg-main etl-pg-tls --days 30`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Cluster, req.Secret = args[0], args[1]
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return clientcert.PlanRenew(ctx, c.Client, r, time.Now())
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.IntVar(&req.Days, "days", 0, "days the new certificate is valid (default 90)")
	f.DurationVar(&req.Lifetime, "lifetime", 0, "how long the new certificate is valid, such as 720h (instead of --days)")
	fl.register(cmd, "renewing")
	return cmd
}

func newClientCertRevokeCommand(g *globalOptions) *cobra.Command {
	var (
		req       clientcert.RevokeRequest
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "revoke CLUSTER SECRET",
		Short: "Delete a client certificate's Secret, and optionally the user's cert rule",
		Long: `Delete the Secret holding a client certificate. For a certificate the
operator issues, spec.clientCertificate on its DatabaseRole is turned off
first so the operator does not issue it again.

PostgreSQL in CNPG does not check revocation lists, so a copy of the
certificate made before still logs in until it expires. --remove-hba also
removes pg_hba cert rules written for exactly this user, which stops every
certificate for the user from logging in.

You are asked to type the Secret name; --yes skips the question.`,
		Example: `  cnpg-admin client-cert revoke pg-main pg-main-alice-client-tls -n db --remove-hba`,
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Cluster, req.Secret = args[0], args[1]
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return clientcert.PlanRevoke(ctx, c.Client, r, time.Now())
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.BoolVar(&req.RemoveHBA, "remove-hba", false, "also remove pg_hba cert rules for exactly this user")
	fl.register(cmd, "revoking")
	return cmd
}

func newClientCertAutoCommand(g *globalOptions) *cobra.Command {
	var (
		req       clientcert.AutoRequest
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "auto CLUSTER ROLE",
		Short: "Have the operator issue and renew a role's certificate (DatabaseRole, CNPG 1.30+)",
		Long: `Set spec.clientCertificate on the DatabaseRole that declares ROLE, so the
operator issues a client certificate into Secret <databaserole>-client-cert
and renews it before it expires. The role must be a DatabaseRole that can log
in; roles in the cluster's spec.managed.roles cannot, so use issue for those.

--lifetime and --renew-before override the operator's defaults (90 days, and
7 days before expiry; CNPG 1.31+); renew-before must be at most half the
lifetime.`,
		Example: `  cnpg-admin client-cert auto pg-main alice -n db --add-hba
  cnpg-admin client-cert auto pg-main etl --lifetime 720h --renew-before 168h`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Cluster, req.Role = args[0], args[1]
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return clientcert.PlanAuto(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.DurationVar(&req.Lifetime, "lifetime", 0, "certificate lifetime, such as 2160h (default: the operator's, 90 days)")
	f.DurationVar(&req.RenewBefore, "renew-before", 0, "renew this long before expiry, such as 168h (needs --lifetime)")
	f.BoolVar(&req.AddHBA, "add-hba", false, "add a pg_hba cert rule for the role when none takes the certificate")
	fl.register(cmd, "changing")
	return cmd
}

func newClientCertGetCommand(g *globalOptions) *cobra.Command {
	var namespace, dir string
	var force bool
	cmd := &cobra.Command{
		Use:   "get CLUSTER SECRET",
		Short: "Write a certificate's tls.crt, tls.key and ca.crt to a folder, with a psql connection string",
		Long: `Read a client certificate's Secret and write tls.crt, tls.key (mode 0600) and
ca.crt (the server CA) to --out, then print a libpq connection string that
uses them with sslmode=verify-full. -o json or -o yaml prints them instead.

The Secret must hold a certificate signed by the cluster's client CA. Each
read is written to the audit log, as reading a password is.`,
		Example: `  cnpg-admin client-cert get pg-main pg-main-alice-client-tls -n db --out ~/.pg/alice
  cd ~/.pg/alice && psql "$(cnpg-admin client-cert get pg-main pg-main-alice-client-tls -o json | jq -r .conninfo)"`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			if dir == "" && f == output.Table {
				return errors.New("pass --out DIR to write the files, or -o json / -o yaml to print them")
			}
			kc, err := singleContext(g, cmd.CommandPath())
			if err != nil {
				return err
			}
			clients, ns, err := connectNamespace(g.loader(), kc, namespace)
			if err != nil {
				return err
			}
			rec, err := g.recorder(audit.CLI, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			var b *clientcert.Bundle
			err = rec.Do(cmd.Context(), clients, audit.Actor{}, clientCertRevealEntry(ns, args[0], args[1]), func(ctx context.Context) (err error) {
				b, err = clientcert.GetBundle(ctx, clients.Client, ns, args[0], args[1], time.Now())
				return err
			})
			if err != nil {
				return err
			}
			if dir == "" {
				return output.Render(cmd.OutOrStdout(), f, b)
			}
			if err := writeBundle(dir, b, force); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Wrote tls.crt, tls.key and ca.crt for %s to %s\n", b.User, dir)
			if b.Expires != nil {
				fmt.Fprintf(out, "The certificate expires %s.\n", b.Expires.UTC().Format("2006-01-02 15:04 UTC"))
			}
			if !b.HBA.Accepts {
				fmt.Fprintf(out, "PostgreSQL does not take it yet: %s\n", b.HBA.Text)
			}
			fmt.Fprintf(out, "From inside the Kubernetes cluster (or after kubectl port-forward, with host=localhost and sslmode=verify-ca):\n  cd %s && psql %q\n", dir, b.Conninfo)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVar(&dir, "out", "", "folder to write tls.crt, tls.key and ca.crt to (made if missing)")
	f.BoolVar(&force, "force", false, "overwrite files already in --out")
	return cmd
}

func clientCertRevealEntry(ns, cluster, secret string) audit.Entry {
	return audit.Entry{
		Action: "clientcert.reveal", Namespace: ns, Cluster: cluster,
		Title: fmt.Sprintf("Show client certificate key in Secret %s of %s/%s", secret, ns, cluster),
	}
}

func writeBundle(dir string, b *clientcert.Bundle, force bool) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	files := []struct {
		name, data string
		mode       os.FileMode
	}{{"tls.crt", b.TLSCert, 0o644}, {"tls.key", b.TLSKey, 0o600}, {"ca.crt", b.CACert, 0o644}}
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if force {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	for _, fl := range files {
		p := filepath.Join(dir, fl.name)
		fh, err := os.OpenFile(p, flags, fl.mode)
		if err != nil {
			if os.IsExist(err) {
				return fmt.Errorf("%s exists; pass --force to overwrite it", p)
			}
			return err
		}
		if err := fh.Chmod(fl.mode); err != nil { // an existing file keeps its mode otherwise
			fh.Close()
			return err
		}
		if _, err := fh.WriteString(fl.data); err != nil {
			fh.Close()
			return err
		}
		if err := fh.Close(); err != nil {
			return err
		}
	}
	return nil
}
