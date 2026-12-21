package cli

import (
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

type backupTable struct {
	items []backup.Summary
	now   time.Time
}

func (t backupTable) Headers() []string {
	return []string{"NAMESPACE", "NAME", "CLUSTER", "METHOD", "PHASE", "BACKUP ID", "FINISHED"}
}

func (t backupTable) Rows() [][]string {
	rows := make([][]string, 0, len(t.items))
	for _, b := range t.items {
		finished := "-"
		if b.Stopped != nil {
			finished = output.HumanDuration(t.now.Sub(*b.Stopped)) + " ago"
		}
		method := b.Method
		if b.Plugin != "" {
			method += " (" + b.Plugin + ")"
		}
		rows = append(rows, []string{b.Namespace, b.Name, b.Cluster, method, orDash(b.Phase), orDash(b.BackupID), finished})
	}
	return rows
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func newBackupCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "backup",
		Aliases: []string{"backups"},
		Short:   "Work with CloudNativePG backups",
	}
	var namespace, clusterName string
	var all bool
	list := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List Backup resources, newest first, to pick one to restore",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			kc := ""
			if len(g.contexts) > 0 {
				kc = g.contexts[0]
			}
			clients, ns, err := connectNamespace(g.loader(), kc, namespace)
			if err != nil {
				return err
			}
			if all {
				ns = ""
			}
			items, err := backup.List(cmd.Context(), clients.Client, backup.ListOptions{Namespace: ns, Cluster: clusterName})
			if err != nil {
				return err
			}
			if f != output.Table {
				if items == nil {
					items = []backup.Summary{}
				}
				return output.Render(cmd.OutOrStdout(), f, items)
			}
			if len(items) == 0 {
				cmd.PrintErrln("No backups found.")
				return nil
			}
			return output.Render(cmd.OutOrStdout(), f, backupTable{items: items, now: time.Now()})
		},
	}
	list.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace to list (default: the context's namespace)")
	list.Flags().BoolVarP(&all, "all-namespaces", "A", false, "list backups in every namespace")
	list.Flags().StringVar(&clusterName, "cluster", "", "only backups of this cluster")
	cmd.AddCommand(list, newBackupCreateCommand(g), newBackupDeleteCommand(g), newRetentionCommand(g), newScheduleCommand(g), newBackupHealthCommand(g), newTargetCommand(g))
	return cmd
}
