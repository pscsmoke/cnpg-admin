package cli

import (
	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

type contextTable []kube.Context

func (t contextTable) Headers() []string {
	return []string{"CURRENT", "NAME", "CLUSTER", "USER", "NAMESPACE"}
}

func (t contextTable) Rows() [][]string {
	rows := make([][]string, 0, len(t))
	for _, c := range t {
		cur := ""
		if c.Current {
			cur = "*"
		}
		rows = append(rows, []string{cur, c.Name, c.Cluster, c.User, c.Namespace})
	}
	return rows
}

func newContextCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "context",
		Aliases: []string{"contexts", "ctx"},
		Short:   "Work with kubeconfig contexts",
	}
	cmd.AddCommand(&cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List kubeconfig contexts",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			ctxs, err := g.loader().Contexts()
			if err != nil {
				return err
			}
			return output.Render(cmd.OutOrStdout(), f, contextTable(ctxs))
		},
	})
	return cmd
}
