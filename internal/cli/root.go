// Package cli holds the Cobra commands. Commands parse flags, call the core
// and render the result; they hold no Kubernetes logic themselves.
package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/config"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

// Version is set at build time with -ldflags.
var Version = "dev"

type globalOptions struct {
	kubeconfig  string
	contexts    []string
	output      string
	configPath  string
	metricsURL  string
	metricsType string
	auditLog    string
	auditKey    string
	auditEvents bool

	sources sourceCache
}

// recorder writes the audit log for one interface. Problems that do not stop
// an action, such as an Event that could not be written, go to warn.
func (g *globalOptions) recorder(iface string, warn io.Writer) (*audit.Recorder, error) {
	path, err := audit.ResolvePath(g.auditLog)
	if err != nil {
		return nil, err
	}
	r := &audit.Recorder{Events: g.auditEvents, Interface: iface}
	if path != "" {
		key, err := audit.ResolveKey(g.auditKey)
		if err != nil {
			return nil, err
		}
		r.Log = &audit.File{Path: path, Key: key}
	}
	if warn != nil {
		r.Warn = func(err error) { fmt.Fprintf(warn, "warning: %v\n", err) }
	}
	return r, nil
}

func (g *globalOptions) loader() kube.Loader { return kube.Loader{Kubeconfig: g.kubeconfig} }

func (g *globalOptions) format() (output.Format, error) { return output.ParseFormat(g.output) }

// NewRootCommand builds the cnpg-admin command tree.
func NewRootCommand(out, errOut io.Writer) *cobra.Command {
	g := &globalOptions{}
	root := &cobra.Command{
		Use:           "cnpg-admin",
		Short:         "Manage CloudNativePG clusters and databases",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetOut(out)
	root.SetErr(errOut)
	pf := root.PersistentFlags()
	pf.StringVar(&g.kubeconfig, "kubeconfig", "", "path to the kubeconfig file (default: $KUBECONFIG or ~/.kube/config)")
	pf.StringSliceVar(&g.contexts, "context", nil, "kubeconfig context(s) to use; repeat or comma-separate for several (default: current)")
	pf.StringVarP(&g.output, "output", "o", "table", "output format: table, json or yaml")
	pf.StringVar(&g.configPath, "config", "", "cnpg-admin settings file (default: "+config.DefaultPath()+")")
	pf.StringVar(&g.metricsURL, "metrics-url", "", "Prometheus-compatible query URL for metrics, for every context (overrides the settings file); Azure Monitor and Amazon Managed Prometheus URLs are recognised")
	pf.StringVar(&g.metricsType, "metrics-type", "", "metrics backend type for --metrics-url: prometheus, azure or aws (default: from the URL)")
	pf.StringVar(&g.auditLog, "audit-log", "", "audit log file for changes and password reveals, or \"off\" (default: $"+audit.EnvPath+" or ~/.local/state/cnpg-admin/audit.jsonl)")
	pf.StringVar(&g.auditKey, "audit-key-file", "", "file holding a key that signs every audit record, so the log cannot be rewritten without it (default: $"+audit.EnvKeyFile+", or the key itself in $"+audit.EnvKey+")")
	pf.BoolVar(&g.auditEvents, "audit-events", true, "also record each change as a Kubernetes Event on the PostgreSQL cluster")

	root.AddCommand(
		newVersionCommand(),
		newContextCommand(g),
		newClusterCommand(g),
		newBackupCommand(g),
		newDatabaseCommand(g),
		newRoleCommand(g),
		newPoolerCommand(g), newDBMaintenanceCommand(g), newAlertsCommand(g),
		newCatalogCommand(g),
		newPublicationCommand(g),
		newSubscriptionCommand(g),
		newFDWCommand(g),
		newForeignServerCommand(g),
		newClientCertCommand(g),
		newCapabilitiesCommand(g),
		newTUICommand(g),
		newMetricsCommand(g),
		newMonitoringCommand(g),
		newOperatorCommand(g),
		newBenchCommand(g),
		newServeCommand(g),
		newAuditCommand(g),
	)
	return root
}

func newVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the cnpg-admin version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.Println(Version)
			return nil
		},
	}
}
