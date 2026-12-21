package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

// ErrAuditBroken makes the command exit with status 3.
var ErrAuditBroken = audit.ErrBroken

func newAuditCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "audit",
		Short: "Show what cnpg-admin changed: the admin audit log",
		Long: `cnpg-admin records every change it applies and every password it reveals,
from the CLI, the TUI and the web dashboard: when, who (the Kubernetes user
the API server authenticated, and the local account), which interface, the
context, cluster, plan and result. A failed change is recorded too.

Records go to a JSON Lines file on this machine (--audit-log, default
~/.local/state/cnpg-admin/audit.jsonl). Each line holds the SHA-256 of the
line before it, so "audit verify" finds edited or removed lines. If the
file cannot be written, the change is refused before it runs.

With --audit-events (on by default) each record is also a Kubernetes Event
on the PostgreSQL cluster, so other admins see it with kubectl describe or
"cnpg-admin audit events". The API server drops Events after a while (one
hour by default); the file is the lasting record.

For statements run inside PostgreSQL, see "cnpg-admin cluster query-audit".`,
	}
	cmd.AddCommand(newAuditLogCommand(g), newAuditVerifyCommand(g), newAuditEventsCommand(g))
	return cmd
}

type auditTable []audit.Record

func (t auditTable) Headers() []string {
	return []string{"TIME", "ACTOR", "VIA", "CONTEXT", "CLUSTER", "ACTION", "RESULT", "WHAT"}
}

func (t auditTable) Rows() [][]string {
	rows := make([][]string, 0, len(t))
	for _, r := range t {
		cl := "-"
		if r.Cluster != "" {
			cl = r.Namespace + "/" + r.Cluster
		}
		what := r.Title
		if r.Error != "" {
			what += ": " + oneLine(r.Error, 80)
		}
		rows = append(rows, []string{r.Time.Local().Format("2006-01-02 15:04:05"), orDash(r.Actor.String()), r.Interface, orDash(r.Context), cl, r.Action, r.Result, what})
	}
	return rows
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n-1] + "…"
	}
	return s
}

// parseSince reads --since as a duration (24h, 7d) or a time.
func parseSince(s string, now time.Time) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if strings.HasSuffix(s, "d") {
		var d int
		if _, err := fmt.Sscanf(s, "%dd", &d); err == nil && fmt.Sprintf("%dd", d) == s {
			return now.Add(-time.Duration(d) * 24 * time.Hour), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil {
		return now.Add(-d), nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("--since %q: use a duration such as 2h or 7d, or a time such as 2026-12-20 or 2026-12-20T14:00:00Z", s)
}

func newAuditLogCommand(g *globalOptions) *cobra.Command {
	var (
		f       audit.Filter
		since   string
		cluster string
	)
	cmd := &cobra.Command{
		Use:     "log",
		Aliases: []string{"list", "ls"},
		Short:   "List audit records, newest first",
		Example: `  cnpg-admin audit log --since 24h
  cnpg-admin audit log --cluster db/pg-main --action database
  cnpg-admin audit log --result failed -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fm, err := g.format()
			if err != nil {
				return err
			}
			path, err := audit.ResolvePath(g.auditLog)
			if err != nil {
				return err
			}
			if path == "" {
				return errors.New("the audit log is off (--audit-log off or $" + audit.EnvPath + "); name a file to read")
			}
			if f.Since, err = parseSince(since, time.Now()); err != nil {
				return err
			}
			if ns, name, ok := strings.Cut(cluster, "/"); ok {
				f.Namespace, f.Cluster = ns, name
			} else {
				f.Cluster = cluster
			}
			if len(g.contexts) == 1 {
				f.Context = g.contexts[0]
			} else if len(g.contexts) > 1 {
				return errors.New("audit log filters by one context; pass a single --context")
			}
			recs, err := audit.Read(path, f)
			if err != nil {
				return err
			}
			if fm != output.Table {
				return output.Render(cmd.OutOrStdout(), fm, recs)
			}
			if len(recs) == 0 {
				fmt.Fprintf(cmd.ErrOrStderr(), "No matching records in %s.\n", path)
				return nil
			}
			return output.Render(cmd.OutOrStdout(), fm, auditTable(recs))
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&since, "since", "", "only records newer than this: a duration (2h, 7d) or a time")
	fl.StringVar(&f.Action, "action", "", "action, or its group: database, role, cluster, backup, schedule, replica, credentials")
	fl.StringVar(&cluster, "cluster", "", "PostgreSQL cluster, as NAME or NAMESPACE/NAME")
	fl.StringVarP(&f.Namespace, "namespace", "n", "", "namespace of the cluster")
	fl.StringVar(&f.Actor, "actor", "", "Kubernetes user or local account (part of the name)")
	fl.StringVar(&f.Result, "result", "", "applied, failed or revealed")
	fl.StringVar(&f.Interface, "via", "", "cli, tui or web")
	fl.IntVar(&f.Limit, "limit", 100, "at most this many records; 0 for all")
	return cmd
}

func newAuditVerifyCommand(g *globalOptions) *cobra.Command {
	var events bool
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Check that no audit record was edited, removed or inserted",
		Long: `Check the hash chain of the audit log. Each record carries the SHA-256 of
the line before it, so a change to any line breaks the chain at the next
one.

The chain alone shows careless edits only: someone able to write the file
can change a record and recompute every hash after it. Two things close
that gap:

  - A key (--audit-key-file, or $CNPG_ADMIN_AUDIT_KEY) signs each record as
    it is written. Keep it where the file's writers cannot read it, and
    pass it here to check the signatures.
  - --events compares the file with the Events cnpg-admin wrote on each
    cluster, which carry a hash of the file at that point. Kubernetes
    stores them, so a rewritten or shortened file does not match. Events
    last about an hour unless you ship them elsewhere.

Lines cut from the end cannot otherwise be seen: the last hash is printed
so you can keep it elsewhere and compare later. Actions that were started
and have no recorded outcome are listed; cnpg-admin stopped before it could
write one, so check whether they took effect. Exits with status 3 when a
check fails.`,
		Example: `  cnpg-admin audit verify
  cnpg-admin audit verify --audit-key-file /etc/cnpg-admin/audit.key
  cnpg-admin audit verify --events --context prod-eu,prod-us`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fm, err := g.format()
			if err != nil {
				return err
			}
			path, err := audit.ResolvePath(g.auditLog)
			if err != nil {
				return err
			}
			if path == "" {
				return errors.New("the audit log is off; name a file to check with --audit-log")
			}
			key, err := audit.ResolveKey(g.auditKey)
			if err != nil {
				return err
			}
			rep, last, err := audit.Verify(path, key)
			if err != nil {
				return err
			}
			anchored := -1
			if events {
				evs, _, lerr := listAcross(cmd, g, func(ctx context.Context, clients *kube.Clients) ([]audit.ClusterEvent, error) {
					return audit.ListEvents(ctx, clients, "")
				})
				if lerr != nil && evs == nil {
					return lerr
				}
				if lerr != nil {
					rep.Notes = append(rep.Notes, "some Events could not be read: "+lerr.Error())
				}
				problems, matched, cerr := audit.CheckAnchors(path, audit.Anchors(evs))
				if cerr != nil {
					return cerr
				}
				rep.Problems = append(rep.Problems, problems...)
				anchored = matched
			}
			out := cmd.OutOrStdout()
			if fm != output.Table {
				v := map[string]any{"report": rep, "lastHash": last}
				if anchored >= 0 {
					v["eventsMatched"] = anchored
				}
				if err := output.Render(out, fm, v); err != nil {
					return err
				}
			} else {
				fmt.Fprintf(out, "%s: %d line(s), %d signed\n", path, rep.Records, rep.Signed)
				for _, p := range rep.Problems {
					fmt.Fprintf(out, "  BROKEN: %s\n", p)
				}
				for _, u := range rep.Unfinished {
					fmt.Fprintf(out, "  NO OUTCOME: %s\n", u)
				}
				for _, n := range rep.Notes {
					fmt.Fprintf(out, "  note: %s\n", n)
				}
				if len(rep.Problems) == 0 {
					switch {
					case rep.Signed > 0 && key != nil:
						fmt.Fprintln(out, "Chain and signatures intact.")
					default:
						fmt.Fprintln(out, "Chain intact.")
					}
				}
				if anchored >= 0 {
					fmt.Fprintf(out, "Events matched: %d\n", anchored)
				}
				fmt.Fprintf(out, "Last hash: %s\n", orDash(last))
			}
			if len(rep.Problems) > 0 {
				return ErrAuditBroken
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&events, "events", false, "also compare the file with the audit Events on the clusters of --context (needs \"list\" on events in every namespace)")
	return cmd
}

type eventsTable []audit.ClusterEvent

func (t eventsTable) Headers() []string {
	return []string{"TIME", "CONTEXT", "CLUSTER", "ACTOR", "ACTION", "RESULT", "NOTE"}
}

func (t eventsTable) Rows() [][]string {
	rows := make([][]string, 0, len(t))
	for _, e := range t {
		rows = append(rows, []string{e.Time.Local().Format("2006-01-02 15:04:05"), e.Context, e.Namespace + "/" + e.Cluster, orDash(e.Actor), e.Action, e.Result, oneLine(e.Note, 100)})
	}
	return rows
}

func newAuditEventsCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		all       bool
	)
	cmd := &cobra.Command{
		Use:   "events",
		Short: "List the audit Events cnpg-admin wrote in Kubernetes, by any admin",
		Long: `List the Kubernetes Events cnpg-admin wrote for changes, from every admin
and machine, newest first. They last only as long as the API server keeps
Events (one hour by default). Needs "list" on events.`,
		Example: `  cnpg-admin audit events -A
  cnpg-admin audit events -n db --context prod`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fm, err := g.format()
			if err != nil {
				return err
			}
			evs, _, err := listAcross(cmd, g, func(ctx context.Context, clients *kube.Clients) ([]audit.ClusterEvent, error) {
				ns, err := scopeNamespace(g, clients.Context, namespace, all)
				if err != nil {
					return nil, err
				}
				return audit.ListEvents(ctx, clients, ns)
			})
			if err != nil && evs == nil {
				return err
			}
			if fm != output.Table {
				if evs == nil {
					evs = []audit.ClusterEvent{}
				}
				return output.Render(cmd.OutOrStdout(), fm, evs)
			}
			if len(evs) == 0 {
				fmt.Fprintln(cmd.ErrOrStderr(), "No cnpg-admin audit Events (they expire after about an hour by default).")
				return err
			}
			if rerr := output.Render(cmd.OutOrStdout(), fm, eventsTable(evs)); rerr != nil {
				return rerr
			}
			return err
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace (default: the context's namespace)")
	cmd.Flags().BoolVarP(&all, "all-namespaces", "A", false, "every namespace")
	return cmd
}
