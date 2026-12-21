package cli

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/fleet"
	"github.com/pscsmoke/cnpg-admin/internal/core/otel"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

type clusterTable struct {
	items []cluster.Summary
	now   time.Time
	multi bool // show the CONTEXT column when listing several contexts
}

func (t clusterTable) Headers() []string {
	h := []string{"NAMESPACE", "NAME", "HEALTH", "READY", "PRIMARY", "IMAGE", "LAST BACKUP", "BACKUPS", "AGE"}
	if t.multi {
		h = append([]string{"CONTEXT"}, h...)
	}
	return h
}

func (t clusterTable) Rows() [][]string {
	rows := make([][]string, 0, len(t.items))
	for _, s := range t.items {
		backup := "never"
		if s.LastBackup != nil {
			backup = output.HumanDuration(t.now.Sub(*s.LastBackup)) + " ago"
		}
		r := []string{
			s.Namespace, s.Name, string(s.Health),
			strconv.Itoa(s.ReadyInstances) + "/" + strconv.Itoa(s.Instances),
			s.Primary, s.Image, backup, backupLevel(s.BackupHealth), output.HumanDuration(t.now.Sub(s.Created)),
		}
		if t.multi {
			r = append([]string{s.Context}, r...)
		}
		rows = append(rows, r)
	}
	return rows
}

func newClusterCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "cluster",
		Aliases: []string{"clusters", "cl"},
		Short:   "Work with CloudNativePG clusters",
	}
	var namespace string
	var allNamespaces bool
	list := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List CNPG clusters with health, primary and last backup",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			contexts := g.contexts
			if len(contexts) == 0 {
				contexts = []string{""} // current context
			}
			now := time.Now()
			var all []cluster.Summary
			var errs []error
			for _, kc := range contexts {
				items, err := listInContext(cmd.Context(), g, kc, namespace, allNamespaces, now)
				if err != nil {
					errs = append(errs, err)
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: %v\n", err)
					continue
				}
				all = append(all, items...)
			}
			if len(errs) == len(contexts) {
				return errors.Join(errs...)
			}
			if f == output.Table && len(all) == 0 {
				fmt.Fprintln(cmd.ErrOrStderr(), "No CNPG clusters found.")
			} else if err := output.Render(cmd.OutOrStdout(), f, renderable(f, clusterTable{items: all, now: now, multi: len(contexts) > 1})); err != nil {
				return err
			}
			if len(errs) > 0 {
				return fmt.Errorf("%d of %d contexts failed", len(errs), len(contexts))
			}
			return nil
		},
	}
	list.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace to list (default: the context's namespace)")
	list.Flags().BoolVarP(&allNamespaces, "all-namespaces", "A", false, "list clusters in every namespace")
	cmd.AddCommand(list, newCreateCommand(g), newImportCommand(g), newTuneCommand(g), newForecastCommand(g), newRestoreCommand(g), newSwitchoverCommand(g), newScaleCommand(g), newLogsCommand(g), newCredentialsCommand(g),
		newHibernateCommand(g, true), newHibernateCommand(g, false), newFenceCommand(g, true), newFenceCommand(g, false),
		newRestartCommand(g), newReloadCommand(g), newDestroyCommand(g), newMaintenanceCommand(g), newReplicaCommand(g), newOTelCommand(g, otel.KindCluster), newUpgradeCommand(g), newVersionInfoCommand(g), newQueryAuditCommand(g), newConfigCommand(g), newSyncCommand(g), newCheckCommand(g), newReplicationCommand(g), newDeleteCommand(g), newReportCommand(g), newServiceCommand(g), newSlotsCommand(g), newSchedulingCommand(g), newExtensionCommand(g), newSessionsCommand(g), newStatementsCommand(g))
	return cmd
}

func listInContext(ctx context.Context, g *globalOptions, kubeContext, namespace string, all bool, now time.Time) ([]cluster.Summary, error) {
	return fleet.ListInContext(ctx, g.loader(), kubeContext, fleet.Scope{Namespace: namespace, AllNamespaces: all}, now)
}

// backupLevel is the BACKUPS column: the health level, upper-cased when
// critical so it stands out in a plain table.
func backupLevel(h *backup.Health) string {
	switch {
	case h == nil:
		return "-"
	case h.Level == backup.Critical:
		return "CRITICAL"
	}
	return string(h.Level)
}
