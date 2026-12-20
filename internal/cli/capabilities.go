package cli

import (
	"strings"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/capability"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

type capabilityRow struct {
	Context string `json:"context"`
	capability.Report
}

type capabilityTable []capabilityRow

func (t capabilityTable) Headers() []string {
	return []string{"CONTEXT", "CNPG", "BARMAN PLUGIN", "CNPG RESOURCES"}
}

func (t capabilityTable) Rows() [][]string {
	yn := func(b bool) string {
		if b {
			return "yes"
		}
		return "no"
	}
	rows := make([][]string, 0, len(t))
	for _, r := range t {
		rows = append(rows, []string{r.Context, yn(r.CNPGInstalled), yn(r.BarmanPluginInstalled), strings.Join(r.CNPGResources, ",")})
	}
	return rows
}

func newCapabilitiesCommand(g *globalOptions) *cobra.Command {
	return &cobra.Command{
		Use:     "capabilities",
		Aliases: []string{"caps"},
		Short:   "Show which CNPG resources and plugins each context serves",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			contexts := g.contexts
			if len(contexts) == 0 {
				contexts = []string{""}
			}
			var rows capabilityTable
			for _, kc := range contexts {
				c, err := g.loader().Connect(kc)
				if err != nil {
					return err
				}
				rep, err := capability.Discover(c.Discovery)
				if err != nil {
					return err
				}
				rows = append(rows, capabilityRow{Context: c.Context, Report: rep})
			}
			return output.Render(cmd.OutOrStdout(), f, rows)
		},
	}
}
