package cli

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/provision"
)

func newImportCommand(g *globalOptions) *cobra.Command {
	var (
		req       provision.Request
		imp       provision.ImportRequest
		namespace string
		pwEnv     string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "import NAME --host HOST --user USER --database DB",
		Short: "Create a new cluster by importing databases from PostgreSQL outside it (VM, RDS, Cloud SQL, Azure)",
		Long: `Create a new CNPG cluster and fill it from an existing PostgreSQL server with
pg_dump and pg_restore (CNPG's bootstrap.initdb.import). The source is only
read. Every flag of "cluster create" applies to the new cluster.

Two import types:

  microservice  one database, loaded into the new cluster's application
                database (--database on the new cluster names it) and owned
                by its owner; roles are not copied
  monolith      several databases ("*" for all) and roles (default all),
                as they are on the source; needs a superuser there

The type is chosen from --import-database when --type is left out: one
database means microservice. The password comes from an existing Secret
(--password-secret) or from an environment variable (--password-env), which
creates the Secret NAME-import-source; it is never put on the command line.

The import is a snapshot: writes to the source after the new cluster starts
are not copied. Stop writes first, or catch up with a logical replication
subscription. pg_restore cannot load into an older major, so pass
--source-version to have that checked.`,
		Example: `  # One database from RDS into a new HA cluster on PostgreSQL 18
  kubectl create secret generic rds-ca -n db --from-file=ca.crt=global-bundle.pem
  PGPASS=... cnpg-admin cluster import orders -n db --preset ha --pg-version 18 \
    --host orders.abc123.eu-west-1.rds.amazonaws.com --user admin --password-env PGPASS \
    --ca-secret rds-ca --import-database orders --database orders --source-version 16

  # Everything from a VM, schema only, as YAML to review
  cnpg-admin cluster import legacy --host 10.0.0.5 --user postgres --password-secret vm-pw \
    --type monolith --import-database '*' --schema-only --dry-run -o yaml`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Name = args[0]
			if pwEnv != "" {
				v, ok := os.LookupEnv(pwEnv)
				if !ok || v == "" {
					return fmt.Errorf("environment variable %s is not set", pwEnv)
				}
				imp.Password = v
			}
			now := time.Now()
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r, q := req, imp
				r.Namespace, r.Import = ns, &q
				return provision.Build(ctx, c.Client, r, now)
			})
		},
	}
	createFlags(cmd, &req, &namespace)
	f := cmd.Flags()
	f.StringVar(&imp.Type, "type", "", "import type: microservice or monolith (default: from the number of databases)")
	f.StringVar(&imp.Host, "host", "", "source host name or IP address")
	f.IntVar(&imp.Port, "port", 5432, "source port")
	f.StringVar(&imp.User, "user", "", "user to connect to the source as")
	f.StringVar(&imp.DBName, "dbname", "", "database to connect to first (default: postgres)")
	f.StringVar(&imp.SSLMode, "sslmode", "", "sslmode for the source (default: verify-full with --ca-secret, otherwise require)")
	f.StringVar(&imp.PasswordSecret, "password-secret", "", "existing Secret with the source password")
	f.StringVar(&imp.PasswordKey, "password-key", "", "key in the password Secret (default: password)")
	f.StringVar(&pwEnv, "password-env", "", "environment variable holding the source password; creates the Secret NAME-import-source")
	f.StringVar(&imp.CASecret, "ca-secret", "", "Secret with the source's CA certificate, to verify it")
	f.StringVar(&imp.CAKey, "ca-key", "", "key in the CA Secret (default: ca.crt)")
	f.StringSliceVar(&imp.Databases, "import-database", nil, `source database(s) to import; "*" for all (monolith)`)
	f.StringSliceVar(&imp.Roles, "import-role", nil, `roles to import, monolith only (default: "*", all)`)
	f.BoolVar(&imp.SchemaOnly, "schema-only", false, "import the schema without data")
	f.StringArrayVar(&imp.PgDumpExtraOptions, "pg-dump-option", nil, "extra pg_dump option, repeatable, such as --exclude-table=audit_log")
	f.StringArrayVar(&imp.PgRestoreExtraOptions, "pg-restore-option", nil, "extra pg_restore option, repeatable, such as --jobs=4")
	f.IntVar(&imp.SourceMajor, "source-version", 0, "PostgreSQL major version of the source, to check the new cluster is not older")
	_ = cmd.MarkFlagRequired("host")
	_ = cmd.MarkFlagRequired("user")
	_ = cmd.MarkFlagRequired("import-database")
	_ = cmd.RegisterFlagCompletionFunc("type", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return []string{provision.ImportMicroservice, provision.ImportMonolith}, cobra.ShellCompDirectiveNoFileComp
	})
	fl.register(cmd, "creating")
	return cmd
}
