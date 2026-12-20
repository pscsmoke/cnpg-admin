package cli

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/credentials"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
	"github.com/pscsmoke/cnpg-admin/internal/core/podlog"
)

func newBackupCreateCommand(g *globalOptions) *cobra.Command {
	var (
		req             backup.CreateRequest
		namespace       string
		online, offline bool
		fl              changeFlags
	)
	cmd := &cobra.Command{
		Use:   "create CLUSTER",
		Short: "Take an on-demand backup by creating a Backup resource",
		Long: `Take an on-demand backup of a cluster, as "kubectl cnpg backup" does: create
a Backup resource and let the operator take it. The method defaults to what
the cluster is set up for: the Barman Cloud plugin, in-core Barman Cloud
(spec.backup.barmanObjectStore) or volume snapshots, in that order.

The API server checks the Backup first (dry run). Follow it with
"cnpg-admin backup list --cluster CLUSTER".`,
		Example: `  cnpg-admin backup create pg-main -n db
  cnpg-admin backup create pg-main --method volumeSnapshot --offline
  cnpg-admin backup create pg-main --target primary --name pg-main-before-upgrade`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if online && offline {
				return fmt.Errorf("pass --online or --offline, not both")
			}
			if online || offline {
				req.Online = &online
			}
			req.Cluster = args[0]
			now := time.Now()
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return backup.PlanCreate(ctx, c.Client, r, now)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVar(&req.Name, "name", "", "name of the Backup resource (default: CLUSTER-YYYYMMDDHHMMSS)")
	f.StringVarP(&req.Method, "method", "m", "", "plugin, barmanObjectStore or volumeSnapshot (default: what the cluster is set up for)")
	f.StringVar(&req.Plugin, "plugin", "", "backup plugin for --method plugin (default: the cluster's WAL archiver plugin)")
	f.StringVarP(&req.Target, "target", "t", "", "primary or prefer-standby (default: the cluster's setting)")
	f.BoolVar(&online, "online", false, "volume snapshots: take a hot snapshot")
	f.BoolVar(&offline, "offline", false, "volume snapshots: stop the instance for a cold snapshot")
	fl.register(cmd, "creating")
	return cmd
}

func newSwitchoverCommand(g *globalOptions) *cobra.Command {
	var (
		req       cluster.SwitchoverRequest
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:     "switchover CLUSTER --to INSTANCE",
		Aliases: []string{"promote"},
		Short:   "Make a replica the primary (planned switchover)",
		Long: `Start a planned switchover to a healthy replica, the same request as
"kubectl cnpg promote": the Cluster status's targetPrimary is set and the
operator shuts the primary down cleanly, promotes the replica and moves the
-rw service. Writes pause for a few seconds and clients reconnect.

The API server checks the change first (dry run), and you are asked to type
the instance name; --yes skips the question. The change is refused if a
failover happened since it was planned.`,
		Example: `  cnpg-admin cluster switchover pg-main --to pg-main-2 -n db
  cnpg-admin cluster switchover pg-main -n db   # lists the healthy replicas`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Cluster = args[0]
			now := time.Now()
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return cluster.PlanSwitchover(ctx, c.Client, r, now)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVar(&req.Target, "to", "", "instance (pod) to promote, such as pg-main-2")
	fl.register(cmd, "changing")
	return cmd
}

func newScaleCommand(g *globalOptions) *cobra.Command {
	var (
		req       cluster.ScaleRequest
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "scale CLUSTER --instances N",
		Short: "Change the number of instances (primary plus replicas)",
		Long: `Set spec.instances. Scaling up adds replicas that clone the primary;
scaling down removes the highest-numbered replicas and their volumes, never
the primary, and asks you to type the cluster name first (--yes skips it).
The API server checks the change first (dry run).`,
		Example: `  cnpg-admin cluster scale pg-main --instances 3 -n db
  cnpg-admin cluster scale pg-main --instances 2 --dry-run`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Cluster = args[0]
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return cluster.PlanScale(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.IntVar(&req.Instances, "instances", 0, "number of instances, primary included (required)")
	fl.register(cmd, "changing")
	_ = cmd.MarkFlagRequired("instances")
	return cmd
}

func newLogsCommand(g *globalOptions) *cobra.Command {
	var (
		req          podlog.Request
		namespace    string
		raw          bool
		allInstances bool
	)
	cmd := &cobra.Command{
		Use:   "logs CLUSTER",
		Short: "Show the PostgreSQL log of an instance (the primary by default)",
		Long: `Print one instance's log. CNPG writes JSON; by default each line is shown
as time, level, logger and message, with PostgreSQL's own records as
severity, user@database and message. --raw prints the JSON as written.

--all-instances (-a) reads every instance at once: each line starts with its
pod, and without -f the lines are merged in time order (--tail is per
instance). Needs "get" on pods/log in the namespace.`,
		Example: `  cnpg-admin cluster logs pg-main -n db
  cnpg-admin cluster logs pg-main --instance pg-main-2 --tail 50 -f
  cnpg-admin cluster logs pg-main --since 1h --raw | jq .
  cnpg-admin cluster logs pg-main -a --since 10m
  cnpg-admin cluster logs pg-main -a -f`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			kc, err := singleContext(g, cmd.CommandPath())
			if err != nil {
				return err
			}
			clients, ns, err := connectNamespace(g.loader(), kc, namespace)
			if err != nil {
				return err
			}
			req.Namespace, req.Cluster = ns, args[0]
			if allInstances {
				if req.Instance != "" {
					return fmt.Errorf("pass --instance or --all-instances, not both")
				}
				return allLogs(cmd, clients, req, raw)
			}
			rc, pod, err := podlog.Open(cmd.Context(), clients.Kubernetes, clients.Client, req)
			if err != nil {
				return err
			}
			defer rc.Close()
			fmt.Fprintf(cmd.ErrOrStderr(), "Log of %s/%s (container %s), context %s\n", ns, pod, podlog.Container, clients.Context)
			out := cmd.OutOrStdout()
			if raw {
				_, err = io.Copy(out, rc)
				return err
			}
			return podlog.Scan(rc, func(l podlog.Line) { fmt.Fprintln(out, l.String()) })
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVarP(&req.Instance, "instance", "i", "", "instance (pod) to read (default: the primary)")
	f.Int64Var(&req.Tail, "tail", podlog.DefaultTail, "lines from the end to show; -1 for the whole log")
	f.DurationVar(&req.Since, "since", 0, "only lines newer than this, such as 10m or 2h")
	f.BoolVarP(&req.Follow, "follow", "f", false, "keep printing new lines")
	f.BoolVarP(&req.Previous, "previous", "p", false, "the log of the container's previous run, after a restart")
	f.BoolVar(&raw, "raw", false, "print the JSON lines as written")
	f.BoolVarP(&allInstances, "all-instances", "a", false, "every instance, merged by time (each line starts with its pod)")
	return cmd
}

type credentialsTable struct{ c *credentials.Credentials }

func (t credentialsTable) Headers() []string { return []string{"FIELD", "VALUE"} }

func (t credentialsTable) Rows() [][]string {
	c := t.c
	rows := [][]string{
		{"secret", c.Secret}, {"username", c.Username}, {"password", c.Password},
		{"host", c.Host}, {"port", c.Port},
	}
	for _, kv := range [][2]string{{"dbname", c.Database}, {"uri", c.URI}, {"jdbc-uri", c.JDBCURI}} {
		if kv[1] != "" {
			rows = append(rows, []string{kv[0], kv[1]})
		}
	}
	return rows
}

func newCredentialsCommand(g *globalOptions) *cobra.Command {
	var (
		namespace, user string
		superuser       bool
		reveal          bool
	)
	cmd := &cobra.Command{
		Use:     "credentials CLUSTER",
		Aliases: []string{"creds", "secret"},
		Short:   "Show how to connect: the app (or superuser) credentials",
		Long: `Show the connection details from the Secret CNPG keeps for the application
owner (CLUSTER-app, or the initdb secret), or with --superuser for postgres
(CLUSTER-superuser, only when spec.enableSuperuserAccess is on).

The password is masked unless you pass --reveal. Reading the Secret needs
"get" on it; Kubernetes RBAC decides who may.`,
		Example: `  cnpg-admin cluster credentials pg-main -n db
  cnpg-admin cluster credentials pg-main --reveal -o json | jq -r .uri
  cnpg-admin cluster credentials pg-main --superuser --reveal`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			if superuser {
				user = "superuser"
			}
			u, err := credentials.ParseUser(user)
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
			var c *credentials.Credentials
			get := func(ctx context.Context) (err error) {
				c, err = credentials.Get(ctx, clients.Client, ns, args[0], u, reveal)
				return err
			}
			if reveal {
				rec, rerr := g.recorder(audit.CLI, cmd.ErrOrStderr())
				if rerr != nil {
					return rerr
				}
				err = rec.Do(cmd.Context(), clients, audit.Actor{}, revealEntry(ns, args[0], u), get)
			} else {
				err = get(cmd.Context())
			}
			if err != nil {
				return err
			}
			var v any = c
			if f == output.Table {
				v = credentialsTable{c}
			}
			if err := output.Render(cmd.OutOrStdout(), f, v); err != nil {
				return err
			}
			if !reveal && c.Password != "" {
				fmt.Fprintln(cmd.ErrOrStderr(), "Password masked; pass --reveal to show it.")
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVar(&user, "user", "app", "whose credentials: app or superuser")
	f.BoolVar(&superuser, "superuser", false, "the postgres superuser's credentials (same as --user superuser)")
	f.BoolVar(&reveal, "reveal", false, "show the password instead of masking it")
	return cmd
}

// allLogs prints every instance's log: merged by time, or as lines arrive
// with -f.
func allLogs(cmd *cobra.Command, clients *kube.Clients, req podlog.Request, raw bool) error {
	out := cmd.OutOrStdout()
	print := func(l podlog.Line) {
		text := l.String()
		if raw {
			text = l.Raw
		}
		fmt.Fprintf(out, "%s | %s\n", l.Pod, text)
	}
	ctx := cmd.Context()
	if !req.Follow {
		res, err := podlog.ReadAll(ctx, clients.Kubernetes, clients.Client, req, time.Now())
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "Logs of %s/%s, instances %s, context %s\n", req.Namespace, req.Cluster, strings.Join(res.Instances, ", "), clients.Context)
		failed := make([]string, 0, len(res.Errors))
		for pod := range res.Errors {
			failed = append(failed, pod)
		}
		sort.Strings(failed)
		for _, pod := range failed {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s: %s\n", pod, res.Errors[pod])
		}
		for _, l := range res.Lines {
			print(l)
		}
		return nil
	}
	pods, err := podlog.Instances(ctx, clients.Client, req.Namespace, req.Cluster)
	if err != nil {
		return err
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "Following %s/%s, instances %s, context %s\n", req.Namespace, req.Cluster, strings.Join(pods, ", "), clients.Context)
	podlog.Follow(ctx, clients.Kubernetes, clients.Client, req, pods, print, func(pod string, err error) {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s: %v\n", pod, err)
	})
	return nil
}

// revealEntry describes a password reveal for the audit log.
func revealEntry(ns, cluster string, u credentials.User) audit.Entry {
	return audit.Entry{
		Action: "credentials.reveal", Namespace: ns, Cluster: cluster,
		Title: fmt.Sprintf("Show %s password of %s/%s", u, ns, cluster),
	}
}
