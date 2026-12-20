package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
	"github.com/pscsmoke/cnpg-admin/internal/core/report"
	"github.com/pscsmoke/cnpg-admin/internal/core/support"
)

// checkFailed trips --fail-on of cluster check; main exits 3 for it, as for
// the backup health check.
type checkFailed struct{ level support.Level }

func (e checkFailed) Error() string {
	return fmt.Sprintf("support check failed: at least one cluster is %s", e.level)
}
func (e checkFailed) Is(target error) bool { return target == ErrHealth }

type checkTable struct {
	items []cluster.Summary
	now   time.Time
	multi bool
}

func (t checkTable) Headers() []string {
	h := []string{"NAMESPACE", "NAME", "LEVEL", "POSTGRES", "OPERATOR", "CERTS", "NEXT CERT EXPIRY", "FINDING"}
	if t.multi {
		h = append([]string{"CONTEXT"}, h...)
	}
	return h
}

func (t checkTable) Rows() [][]string {
	rows := make([][]string, 0, len(t.items))
	for _, s := range t.items {
		r := s.Support
		if r == nil {
			continue
		}
		op := "-"
		if r.Operator != nil && r.Operator.Version != "" {
			op = r.Operator.Version
		}
		expiry := "-"
		if r.NextCertExpiry != nil {
			expiry = r.NextCertExpiry.UTC().Format("2006-01-02") + " (" + output.HumanDuration(r.NextCertExpiry.Sub(t.now)) + ")"
		}
		finding := "-"
		if len(r.Findings) > 0 {
			finding = worstFinding(r).Text
		}
		row := []string{s.Namespace, s.Name, levelWord(r.Level), r.Postgres.Version + " " + mark(r.Postgres.Level), op + " " + mark(opLevel(r)), string(r.CertLevel), expiry, finding}
		if t.multi {
			row = append([]string{s.Context}, row...)
		}
		rows = append(rows, row)
	}
	return rows
}

func opLevel(r *support.Report) support.Level {
	if r.Operator == nil {
		return support.Unknown
	}
	return r.Operator.Status.Level
}

func worstFinding(r *support.Report) support.Finding {
	best := r.Findings[0]
	for _, f := range r.Findings[1:] {
		if support.Worse(best.Level, f.Level) != best.Level {
			best = f
		}
	}
	return best
}

func levelWord(l support.Level) string {
	if l == support.Critical {
		return "CRITICAL"
	}
	return string(l)
}

// mark is a short tag after a version in the table.
func mark(l support.Level) string {
	switch l {
	case support.Critical:
		return "(EOL)"
	case support.Warning:
		return "(!)"
	case support.Unknown:
		return "(?)"
	}
	return ""
}

func newCheckCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		all       bool
		failOn    string
	)
	cmd := &cobra.Command{
		Use:     "check [CLUSTER]",
		Aliases: []string{"versions", "certs"},
		Short:   "Check operator and PostgreSQL versions against end of life, and certificate expiry",
		Long: `Grade each cluster ok, warning or critical on what it runs on:

  - PostgreSQL: the major version's end of life (critical once past, warning
    within 90 days) and whether the minor version is the latest patch.
  - The CloudNativePG operator, found by its Deployment (any namespace) or,
    without the right to list those, the version it stamps on instance pods.
  - CNPG-I plugins the cluster loads, with their versions.
  - TLS certificates, from the expiry dates the operator records. The
    operator renews the ones it made 7 days ahead, so one inside that window
    is a warning; certificates you provide are a warning within 30 days and
    critical within 7.

Release dates come from a table built into cnpg-admin (` + support.TableDate + `); a
version newer than the table shows as unknown. Nothing is changed.
--fail-on warning|critical exits 3, for monitoring scripts.`,
		Example: `  cnpg-admin cluster check -A
  cnpg-admin cluster check pg-main -n db
  cnpg-admin cluster check -A --context prod-eu,prod-us --fail-on critical`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			var threshold support.Level
			if failOn != "" {
				var ok bool
				if threshold, ok = support.ParseLevel(failOn); !ok {
					return fmt.Errorf("--fail-on must be warning or critical, not %q", failOn)
				}
			}
			now := time.Now()
			if len(args) == 1 {
				kc, err := singleContext(g, cmd.CommandPath())
				if err != nil {
					return err
				}
				clients, ns, err := connectNamespace(g.loader(), kc, namespace)
				if err != nil {
					return err
				}
				d, err := cluster.Get(cmd.Context(), clients.Client, clients.Context, ns, args[0], now)
				if err != nil {
					return err
				}
				if f != output.Table {
					err = output.Render(cmd.OutOrStdout(), f, d.Support)
				} else {
					writeSupport(cmd.OutOrStdout(), clients.Context, ns, args[0], d.Support, now)
				}
				if err != nil {
					return err
				}
				return checkFail(threshold, d.Support.Level)
			}
			items, multi, err := listAcross(cmd, g, func(ctx context.Context, c *kube.Clients) ([]cluster.Summary, error) {
				ns, err := scopeNamespace(g, c.Context, namespace, all)
				if err != nil {
					return nil, err
				}
				return cluster.List(ctx, c.Client, c.Context, cluster.ListOptions{Namespace: ns}, now)
			})
			if items == nil && err != nil {
				return err
			}
			if f != output.Table {
				type row struct {
					Context   string          `json:"context"`
					Namespace string          `json:"namespace"`
					Cluster   string          `json:"cluster"`
					Support   *support.Report `json:"support"`
				}
				rows := []row{}
				for _, s := range items {
					rows = append(rows, row{s.Context, s.Namespace, s.Name, s.Support})
				}
				if rerr := output.Render(cmd.OutOrStdout(), f, rows); rerr != nil {
					return rerr
				}
			} else if len(items) == 0 {
				cmd.PrintErrln("No CNPG clusters found.")
			} else {
				if rerr := output.Render(cmd.OutOrStdout(), f, checkTable{items: items, now: now, multi: multi}); rerr != nil {
					return rerr
				}
				writeOperators(cmd.ErrOrStderr(), items)
			}
			if err != nil {
				return err
			}
			worst := support.OK
			for _, s := range items {
				if s.Support != nil {
					worst = support.Worse(worst, s.Support.Level)
				}
			}
			return checkFail(threshold, worst)
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&namespace, "namespace", "n", "", "namespace (default: the context's namespace)")
	fl.BoolVarP(&all, "all-namespaces", "A", false, "check clusters in every namespace")
	fl.StringVar(&failOn, "fail-on", "", "exit with status 3 if any cluster is at this level or worse: warning or critical")
	return cmd
}

func checkFail(threshold, got support.Level) error {
	if threshold != "" && got.AtLeast(threshold) {
		return checkFailed{got}
	}
	return nil
}

// writeOperators prints one line per context about its operator, below the
// table.
func writeOperators(w io.Writer, items []cluster.Summary) {
	seen := map[string]bool{}
	for _, s := range items {
		if s.Support == nil || s.Support.Operator == nil || seen[s.Context] {
			continue
		}
		seen[s.Context] = true
		op := s.Support.Operator
		line := op.Status.Text
		if op.Name != "" {
			line += fmt.Sprintf(" (Deployment %s/%s)", op.Namespace, op.Name)
		} else if op.Source != "" {
			line += " (from " + op.Source + ")"
		}
		if op.Error != "" {
			line += ": " + op.Error
		}
		fmt.Fprintf(w, "Operator in %s: %s\n", s.Context, line)
	}
}

func writeSupport(w io.Writer, kubeContext, ns, name string, r *support.Report, now time.Time) {
	fmt.Fprintf(w, "Support check of %s/%s: %s\n", ns, name, strings.ToUpper(string(r.Level)))
	line := func(label, v string) { fmt.Fprintf(w, "  %-14s %s\n", label, v) }
	line("Context", kubeContext)
	line("PostgreSQL", fmt.Sprintf("[%s] %s", r.Postgres.Level, r.Postgres.Text))
	if op := r.Operator; op != nil {
		v := fmt.Sprintf("[%s] %s", op.Status.Level, op.Status.Text)
		if op.Name != "" {
			v += fmt.Sprintf(" (Deployment %s/%s)", op.Namespace, op.Name)
		} else if op.Source != "" {
			v += " (from " + op.Source + ")"
		}
		if op.Error != "" {
			v += ": " + op.Error
		}
		line("Operator", v)
	}
	for _, p := range r.Plugins {
		line("Plugin", p.Name+" "+p.Version)
	}
	if len(r.Certificates) == 0 {
		line("Certificates", "none reported by the operator yet")
	}
	for _, c := range r.Certificates {
		v := fmt.Sprintf("[%s] %s", c.Level, c.Text)
		if c.Expires != nil && c.Expires.After(now) {
			v += " (" + output.HumanDuration(c.Expires.Sub(now)) + " left)"
		}
		line("Certificate", v)
	}
}

func newDeleteCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:     "delete CLUSTER",
		Aliases: []string{"destroy", "rm"},
		Short:   "Delete a cluster and all its data (asks you to type NAMESPACE/NAME)",
		Long: `Delete a Cluster. Kubernetes then deletes what it owns: the instance pods,
the PersistentVolumeClaims with the PostgreSQL data, the services, and the
secrets and certificates the operator made. This cannot be undone.

Backups in the object store and volume snapshots are kept, so a restore is
still possible ("cnpg-admin cluster restore --object-store ..."). Objects
that only name the cluster (Databases, DatabaseRoles, Poolers,
ScheduledBackups, Backups) stay too; the plan lists them.

The plan shows the volumes, dependent clusters and what is kept, and the API
server checks the delete first (dry run). You are asked to type the
cluster's NAMESPACE/NAME; --yes skips the question, so use it with care.`,
		Example: `  cnpg-admin cluster delete pg-old -n db --dry-run
  cnpg-admin cluster delete pg-old -n db`,
		Args: cobra.ExactArgs(1),
	}
	return clusterChange(g, cmd, &namespace, &fl, "deleting", func(ctx context.Context, c *kube.Clients, ns, name string, _ []string) (*change.Plan, error) {
		return cluster.PlanDelete(ctx, c.Client, cluster.DeleteRequest{Namespace: ns, Cluster: name})
	})
}

func newReportCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		file      string
		tail      int64
		noLogs    bool
	)
	cmd := &cobra.Command{
		Use:     "report CLUSTER",
		Aliases: []string{"diagnose", "diagnostics"},
		Short:   "Write a diagnostics report: status, versions, certificates, backups, pods, events, logs",
		Long: `Gather what support usually asks for about one cluster into one document:
status and conditions, versions and certificates, backup health, instance
pods (restarts, last termination), volumes, recent events, the cluster spec
and the last lines of every instance's log merged by time.

It only reads, and never reads a Secret. Logs can hold SQL with data in it:
--no-logs leaves them out. The default is Markdown; -o json or -o yaml gives
everything, including the spec. --file writes to a file instead of stdout.`,
		Example: `  cnpg-admin cluster report pg-main -n db > pg-main-report.md
  cnpg-admin cluster report pg-main -n db -o json --file report.json
  cnpg-admin cluster report pg-main -n db --no-logs`,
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
			opts := report.Options{LogTail: tail}
			if noLogs {
				opts.LogTail = -1
			}
			r, err := report.Collect(cmd.Context(), clients.Client, clients.Kubernetes, clients.Context, ns, args[0], opts, time.Now())
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if file != "" {
				fh, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
				if err != nil {
					return err
				}
				defer fh.Close()
				out = fh
			}
			if f == output.Table {
				_, err = io.WriteString(out, r.Markdown())
			} else {
				err = output.Render(out, f, r)
			}
			if err != nil {
				return err
			}
			if file != "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "Report on %s/%s written to %s\n", ns, args[0], file)
			}
			if len(r.Errors) > 0 {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: %d part(s) could not be collected; see \"Not collected\" in the report\n", len(r.Errors))
			}
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	fl.StringVar(&file, "file", "", "write the report to this file (mode 0600)")
	fl.Int64Var(&tail, "log-tail", report.DefaultLogTail, "log lines per instance")
	fl.BoolVar(&noLogs, "no-logs", false, "leave the instance logs out")
	return cmd
}
