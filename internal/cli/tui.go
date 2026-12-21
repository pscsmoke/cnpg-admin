package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/credentials"
	"github.com/pscsmoke/cnpg-admin/internal/core/database"
	"github.com/pscsmoke/cnpg-admin/internal/core/fleet"
	"github.com/pscsmoke/cnpg-admin/internal/core/inspect"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
	"github.com/pscsmoke/cnpg-admin/internal/core/podlog"
	"github.com/pscsmoke/cnpg-admin/internal/core/provision"
	"github.com/pscsmoke/cnpg-admin/internal/core/report"
	"github.com/pscsmoke/cnpg-admin/internal/core/restore"
	"github.com/pscsmoke/cnpg-admin/internal/core/role"
	"github.com/pscsmoke/cnpg-admin/internal/tui"
)

func newTUICommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		refresh   time.Duration
		timeout   time.Duration
	)
	cmd := &cobra.Command{
		Use:     "tui",
		Aliases: []string{"fleet", "ui"},
		Short:   "Open the terminal dashboard of CNPG clusters across your contexts",
		Long: `Open a live terminal dashboard of every CNPG cluster your kubeconfig can reach.

By default it reads every context in your kubeconfig and every namespace.
Use --context to pick contexts and -n to stay in one namespace. A context
that cannot be reached is listed below the table and never hides the others.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			contexts, err := fleetContexts(g)
			if err != nil {
				return err
			}
			list := fleet.KubeLister(g.loader(), fleet.Scope{Namespace: namespace, AllNamespaces: namespace == ""})
			// Warnings would draw over the screen; the record notes them.
			rec, err := g.recorder(audit.TUI, nil)
			if err != nil {
				return err
			}
			m := tui.New(cmd.Context(), tui.Config{
				Refresh: refresh,
				Restore: restoreHooks(g.loader(), rec),
				Manage:  manageHooks(g.loader(), rec),
				Operate: operateHooks(g.loader(), rec),
				Metrics: metricsHooks(g),
				Create:  createHooks(g.loader(), rec),
				Audit:   auditHooks(rec),
				Fetch: func(ctx context.Context, now time.Time) fleet.Snapshot {
					return fleet.Fetch(ctx, contexts, list, fleet.Options{Timeout: timeout}, now)
				},
			})
			_, err = tea.NewProgram(m, tea.WithContext(cmd.Context()), tea.WithOutput(cmd.OutOrStdout())).Run()
			if errors.Is(err, tea.ErrInterrupted) || (errors.Is(err, tea.ErrProgramKilled) && cmd.Context().Err() != nil) {
				return nil // interrupted from the terminal
			}
			return err
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "show one namespace (default: every namespace)")
	cmd.Flags().DurationVar(&refresh, "refresh", 15*time.Second, "how often to refresh; 0 turns auto-refresh off")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Second, "how long to wait for each context")
	return cmd
}

// fleetContexts is --context if given, otherwise every kubeconfig context.
func fleetContexts(g *globalOptions) ([]string, error) {
	if len(g.contexts) > 0 {
		return g.contexts, nil
	}
	all, err := g.loader().Contexts()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(all))
	for _, c := range all {
		out = append(out, c.Name)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no contexts in kubeconfig")
	}
	return out, nil
}

// restoreHooks connects the TUI's restore screen to the core.
func restoreHooks(l kube.Loader, rec *audit.Recorder) *tui.RestoreConfig {
	return &tui.RestoreConfig{
		Backups: func(ctx context.Context, kc, ns, name string) ([]backup.Summary, error) {
			c, err := l.Connect(kc)
			if err != nil {
				return nil, err
			}
			return backup.List(ctx, c.Client, backup.ListOptions{Namespace: ns, Cluster: name})
		},
		Plan: func(ctx context.Context, kc string, req restore.Request) (*restore.Plan, error) {
			c, err := l.Connect(kc)
			if err != nil {
				return nil, err
			}
			p, err := restore.Build(ctx, c.Client, req, time.Now())
			if err != nil {
				return nil, err
			}
			if err := restore.Create(ctx, c.Client, p, true); err != nil {
				return nil, fmt.Errorf("the API server rejected the plan: %w", err)
			}
			return p, nil
		},
		Create: func(ctx context.Context, kc string, p *restore.Plan) error {
			c, err := l.Connect(kc)
			if err != nil {
				return err
			}
			return rec.Do(ctx, c, audit.Actor{}, p.AuditEntry(""), func(ctx context.Context) error {
				return restore.Create(ctx, c.Client, p, false)
			})
		},
	}
}

// manageHooks connects the TUI's databases and roles screen to the core.
func manageHooks(l kube.Loader, rec *audit.Recorder) *tui.ManageConfig {
	return &tui.ManageConfig{
		Load: func(ctx context.Context, kc, ns, name string) ([]database.Summary, []role.Summary, error) {
			c, err := l.Connect(kc)
			if err != nil {
				return nil, nil, err
			}
			dbs, err := database.List(ctx, c.Client, database.ListOptions{Namespace: ns, Cluster: name})
			if err != nil {
				return nil, nil, err
			}
			roles, err := role.List(ctx, c.Client, role.ListOptions{Namespace: ns, Cluster: name})
			return dbs, roles, err
		},
		Plan: func(ctx context.Context, kc string, build tui.Builder) (*change.Plan, error) {
			c, err := l.Connect(kc)
			if err != nil {
				return nil, err
			}
			p, err := build(ctx, c.Client)
			if err != nil {
				return nil, err
			}
			if err := p.Apply(ctx, c.Client, true); err != nil {
				return nil, fmt.Errorf("the API server rejected the change: %w", err)
			}
			return p, nil
		},
		Apply: func(ctx context.Context, kc string, p *change.Plan) error {
			c, err := l.Connect(kc)
			if err != nil {
				return err
			}
			return rec.Do(ctx, c, audit.Actor{}, audit.EntryOf(p), func(ctx context.Context) error {
				return p.Apply(ctx, c.Client, false)
			})
		},
	}
}

// createHooks connects the TUI's new cluster screen to the core.
func createHooks(l kube.Loader, rec *audit.Recorder) *tui.CreateConfig {
	mh := manageHooks(l, rec)
	return &tui.CreateConfig{
		Options: func(ctx context.Context, kc, ns string) (provision.Options, error) {
			c, err := l.Connect(kc)
			if err != nil {
				return provision.Options{}, err
			}
			return provision.ReadOptions(ctx, c.Client, ns), nil
		},
		Plan:  mh.Plan,
		Apply: mh.Apply,
	}
}

// metricsHooks connects the TUI's metrics screen to the core, with one
// collector, and so one history, per context.
func metricsHooks(g *globalOptions) *tui.MetricsConfig {
	l := g.loader()
	var mu sync.Mutex
	cols := map[string]*metrics.Collector{}
	collector := func(ctx context.Context, kc string) (*metrics.Collector, error) {
		mu.Lock()
		defer mu.Unlock()
		if c, ok := cols[kc]; ok {
			return c, nil
		}
		c, err := l.Connect(kc)
		if err != nil {
			return nil, err
		}
		col, err := newCollector(ctx, g, c, &metrics.Store{})
		if err != nil {
			return nil, err
		}
		cols[kc] = col
		return col, nil
	}
	return &tui.MetricsConfig{
		Collect: func(ctx context.Context, kc, ns, name string, now time.Time) (*metrics.Snapshot, error) {
			col, err := collector(ctx, kc)
			if err != nil {
				return nil, err
			}
			return col.Collect(ctx, ns, name, now)
		},
		History: func(ctx context.Context, kc, ns, name string, since time.Time) ([]*metrics.Snapshot, error) {
			col, err := collector(ctx, kc)
			if err != nil {
				return nil, err
			}
			if col.Info().Ranges {
				now := time.Now()
				return col.Range(ctx, ns, name, since, now, 15*time.Second)
			}
			return col.Store.Since(metrics.Key(ns, name), since), nil
		},
	}
}

// operateHooks connects the TUI's operations screen to the core.
func operateHooks(l kube.Loader, rec *audit.Recorder) *tui.OperateConfig {
	mh := manageHooks(l, rec)
	return &tui.OperateConfig{
		Detail: func(ctx context.Context, kc, ns, name string) (*cluster.Detail, error) {
			c, err := l.Connect(kc)
			if err != nil {
				return nil, err
			}
			return cluster.Get(ctx, c.Client, kc, ns, name, time.Now())
		},
		Plan:  mh.Plan,
		Apply: mh.Apply,
		Config: func(ctx context.Context, kc, ns, name string) (*cluster.Config, error) {
			c, err := l.Connect(kc)
			if err != nil {
				return nil, err
			}
			return cluster.GetConfig(ctx, c.Client, ns, name)
		},
		Logs: func(ctx context.Context, kc string, req podlog.Request) (*podlog.Result, error) {
			c, err := l.Connect(kc)
			if err != nil {
				return nil, err
			}
			return podlog.Read(ctx, c.Kubernetes, c.Client, req, time.Now())
		},
		LogsAll: func(ctx context.Context, kc string, req podlog.Request) (*podlog.AllResult, error) {
			c, err := l.Connect(kc)
			if err != nil {
				return nil, err
			}
			return podlog.ReadAll(ctx, c.Kubernetes, c.Client, req, time.Now())
		},
		Report: func(ctx context.Context, kc, ns, name string) (string, error) {
			c, err := l.Connect(kc)
			if err != nil {
				return "", err
			}
			r, err := report.Collect(ctx, c.Client, c.Kubernetes, c.Context, ns, name, report.Options{}, time.Now())
			if err != nil {
				return "", err
			}
			path := r.Filename("md")
			if err := os.WriteFile(path, []byte(r.Markdown()), 0o600); err != nil {
				return "", err
			}
			if abs, err := filepath.Abs(path); err == nil {
				path = abs
			}
			return path, nil
		},
		Inspect: func(ctx context.Context, kc, ns, name string) (*inspect.Report, error) {
			c, err := l.Connect(kc)
			if err != nil {
				return nil, err
			}
			return inspect.Inventory(ctx, c.Client, inspect.NewExec(c.REST, c.Kubernetes), inspect.Options{Namespace: ns, Cluster: name})
		},
		Credentials: func(ctx context.Context, kc, ns, name string, u credentials.User, reveal bool) (*credentials.Credentials, error) {
			c, err := l.Connect(kc)
			if err != nil {
				return nil, err
			}
			if !reveal {
				return credentials.Get(ctx, c.Client, ns, name, u, false)
			}
			var cr *credentials.Credentials
			err = rec.Do(ctx, c, audit.Actor{}, revealEntry(ns, name, u), func(ctx context.Context) (err error) {
				cr, err = credentials.Get(ctx, c.Client, ns, name, u, true)
				return err
			})
			return cr, err
		},
		Read: func(ctx context.Context, kc string, read func(context.Context, client.Reader) error) error {
			c, err := l.Connect(kc)
			if err != nil {
				return err
			}
			return read(ctx, c.Client)
		},
		QueryAudit: queryAuditHooks(l),
	}
}

// auditHooks connects the TUI's admin audit screen to the local log.
func auditHooks(rec *audit.Recorder) *tui.AuditConfig {
	if rec == nil || rec.Log == nil {
		return &tui.AuditConfig{}
	}
	path := rec.Log.Path
	return &tui.AuditConfig{
		Path: path,
		Read: func(f audit.Filter) ([]audit.Record, error) { return audit.Read(path, f) },
	}
}

// queryAuditHooks connects the TUI's query audit stage to the core.
func queryAuditHooks(l kube.Loader) *tui.QueryAuditConfig {
	return &tui.QueryAuditConfig{
		Settings: func(ctx context.Context, kc, ns, name string) (*cluster.QueryAudit, error) {
			c, err := l.Connect(kc)
			if err != nil {
				return nil, err
			}
			return cluster.GetQueryAudit(ctx, c.Client, ns, name)
		},
		Logs: func(ctx context.Context, kc string, req podlog.AuditRequest) (*podlog.AuditResult, error) {
			c, err := l.Connect(kc)
			if err != nil {
				return nil, err
			}
			return podlog.ReadAudit(ctx, c.Kubernetes, c.Client, req, time.Now())
		},
	}
}
