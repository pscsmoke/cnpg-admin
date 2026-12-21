package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/otel"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

// newOTelCommand is "cluster otel" or "pooler otel": OpenTelemetry log
// export settings (CNPG 1.31+).
func newOTelCommand(g *globalOptions, kind string) *cobra.Command {
	what := strings.ToLower(kind)
	upper := strings.ToUpper(what)
	cmd := &cobra.Command{
		Use:     "otel",
		Aliases: []string{"log-export"},
		Short:   "Show or set where the " + what + " sends its logs over OpenTelemetry (OTLP)",
		Long: `CloudNativePG 1.31 can push logs to an OpenTelemetry Collector over OTLP,
besides standard output, when the standard OTEL_* variables are set.

"set" writes OTEL_EXPORTER_OTLP_ENDPOINT, OTEL_EXPORTER_OTLP_PROTOCOL,
OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES (pod and namespace), adds the
headers Secret to envFrom (put OTEL_EXPORTER_OTLP_HEADERS in it, such as
Authorization=Bearer%20<token>), and mounts the collector's CA from a
Secret at ` + otel.CAPath + `. "off" removes them again; other OTEL_*
variables you set yourself are kept.

The operator's own logs are set on its Deployment: see "cnpg-admin operator
manifest --otel-endpoint".`,
	}
	cmd.AddCommand(newOTelShowCommand(g, kind, what, upper), newOTelSetCommand(g, kind, what, upper, false), newOTelSetCommand(g, kind, what, upper, true))
	return cmd
}

func newOTelShowCommand(g *globalOptions, kind, what, upper string) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:   "show " + upper,
		Short: "Show the " + what + "'s OpenTelemetry log export settings",
		Args:  cobra.ExactArgs(1),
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
			s, err := otel.Get(cmd.Context(), clients.Client, kind, ns, args[0])
			if err != nil {
				return err
			}
			if f != output.Table {
				return output.Render(cmd.OutOrStdout(), f, s)
			}
			writeOTel(cmd.OutOrStdout(), clients.Context, s)
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace (default: the context's namespace)")
	return cmd
}

func writeOTel(w io.Writer, kubeContext string, s *otel.Show) {
	fmt.Fprintf(w, "%s %s/%s (context %s)\n", s.Kind, s.Namespace, s.Name, kubeContext)
	st := s.Status
	if !st.Enabled {
		fmt.Fprintf(w, "  %-12s off: logs go to standard output only\n", "Export")
	} else {
		fmt.Fprintf(w, "  %-12s %s (%s)\n", "Collector", st.Endpoint, orDash(st.Protocol))
		fmt.Fprintf(w, "  %-12s %s\n", "Service", orDash(st.ServiceName))
		fmt.Fprintf(w, "  %-12s %s\n", "Headers", orDash(st.HeadersSecret))
		tls := "system CAs"
		switch {
		case st.CASecret != "":
			tls = "CA from Secret " + st.CASecret
		case st.Insecure:
			tls = "none (insecure)"
		}
		fmt.Fprintf(w, "  %-12s %s\n", "TLS", tls)
	}
	if len(st.Other) > 0 {
		fmt.Fprintf(w, "  %-12s %s\n", "Also set", strings.Join(st.Other, ", "))
	}
	if s.Note != "" {
		fmt.Fprintf(w, "  Note: %s\n", s.Note)
	}
	if v := s.Operator.Version; v != "" {
		fmt.Fprintf(w, "  %-12s %s (OTLP log export needs %s or later)\n", "Operator", v, otel.MinOperator)
	}
}

func newOTelSetCommand(g *globalOptions, kind, what, upper string, off bool) *cobra.Command {
	var (
		namespace string
		s         otel.Settings
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "set " + upper + " --endpoint URL",
		Short: "Send the " + what + "'s logs to an OpenTelemetry Collector",
		Long: `Set the OTEL_* variables so the ` + what + ` pushes its logs to a collector over
OTLP. The pods roll to pick them up. The API server checks the change first
(dry run), and you are asked to type the name; --yes skips the question.

The export carries PostgreSQL and PGAudit records with statement text and
error details: send them only to a collector you trust, over https.`,
		Example: `  cnpg-admin ` + what + ` otel set pg-main --endpoint https://otel-collector.observability.svc:4317 \
    --protocol grpc --headers-secret otel-auth --ca-secret otel-ca -n db`,
		Args: cobra.ExactArgs(1),
	}
	if off {
		cmd.Use = "off " + upper
		cmd.Aliases = []string{"unset", "disable"}
		cmd.Short = "Stop sending the " + what + "'s logs over OpenTelemetry"
		cmd.Long = "Remove the OTEL_* variables, headers Secret and CA this tool set; the pods roll."
		cmd.Example = "  cnpg-admin " + what + " otel off pg-main -n db"
	} else {
		f := cmd.Flags()
		f.StringVar(&s.Endpoint, "endpoint", "", "collector's OTLP URL, such as https://otel-collector.observability.svc:4318")
		f.StringVar(&s.Protocol, "protocol", "", "grpc or http/protobuf (default http/protobuf)")
		f.StringVar(&s.HeadersSecret, "headers-secret", "", "Secret with OTEL_EXPORTER_OTLP_HEADERS (added to envFrom)")
		f.StringVar(&s.CASecret, "ca-secret", "", "Secret with the collector's CA as ca.crt")
		f.BoolVar(&s.Insecure, "insecure", false, "gRPC without TLS (logs and headers in clear text)")
		f.StringVar(&s.ServiceName, "service-name", "", "OTEL_SERVICE_NAME (default: the "+what+" name)")
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
			req := otel.Request{Kind: kind, Namespace: ns, Name: args[0], Off: off}
			if !off {
				req.Settings = &s
			}
			return otel.Plan(ctx, c.Client, req)
		})
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace (default: the context's namespace)")
	fl.register(cmd, "changing")
	return cmd
}
