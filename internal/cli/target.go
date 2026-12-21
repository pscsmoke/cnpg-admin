package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/backup"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

type targetTable struct {
	items []backup.StoreInfo
	now   time.Time
}

func (t targetTable) Headers() []string {
	return []string{"NAMESPACE", "NAME", "DESTINATION", "AUTH", "RETENTION", "CLUSTERS", "LAST BACKUP", "AGE"}
}

func (t targetTable) Rows() [][]string {
	rows := make([][]string, 0, len(t.items))
	for _, s := range t.items {
		last := "-"
		var newest *time.Time
		for _, sv := range s.Servers {
			if sv.LastSuccessful != nil && (newest == nil || sv.LastSuccessful.After(*newest)) {
				newest = sv.LastSuccessful
			}
		}
		if newest != nil {
			last = output.HumanDuration(t.now.Sub(*newest)) + " ago"
		}
		auth := s.Provider + "/" + s.Auth
		if s.Secret != "" {
			auth += " (" + s.Secret + ")"
		}
		rows = append(rows, []string{s.Namespace, s.Name, s.DestinationPath, auth, orNone(s.Retention), orNone(strings.Join(s.Clusters, ",")), last, output.HumanDuration(t.now.Sub(s.Created))})
	}
	return rows
}

func newTargetCommand(g *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "target",
		Aliases: []string{"targets", "objectstore", "objectstores", "store"},
		Short:   "Set up where backups go: Barman Cloud plugin ObjectStores",
		Long: `A backup target is a Barman Cloud plugin ObjectStore: a bucket or container
in S3 (or an S3-compatible store such as MinIO), Azure Blob Storage or Google
Cloud Storage, with the credentials to reach it. Clusters archive WAL and
take base backups to it once it is attached.

In-core Barman Cloud (spec.backup.barmanObjectStore) is removed in CNPG 1.32;
"target migrate" moves a cluster to the plugin with the same bucket.

Every change is checked by the API server first (dry run). Credentials are
read from the environment or files, never from flags, and never shown.`,
	}
	cmd.AddCommand(newTargetListCommand(g), newTargetShowCommand(g), newTargetCreateCommand(g), newTargetEditCommand(g),
		newTargetAttachCommand(g), newTargetDetachCommand(g), newTargetMigrateCommand(g), newTargetDeleteCommand(g))
	return cmd
}

func newTargetListCommand(g *globalOptions) *cobra.Command {
	var namespace string
	var all bool
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List ObjectStores, the clusters that use them, and clusters still on in-core Barman Cloud",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f, err := g.format()
			if err != nil {
				return err
			}
			type result struct {
				Context string `json:"context"`
				*backup.Targets
			}
			items, _, err := listAcross(cmd, g, func(ctx context.Context, c *kube.Clients) ([]result, error) {
				ns, err := scopeNamespace(g, c.Context, namespace, all)
				if err != nil {
					return nil, err
				}
				t, err := backup.ListTargets(ctx, c.Client, ns)
				if err != nil {
					return nil, err
				}
				return []result{{Context: c.Context, Targets: t}}, nil
			})
			if items == nil && err != nil {
				return err
			}
			if f != output.Table {
				if items == nil {
					items = []result{}
				}
				if rerr := output.Render(cmd.OutOrStdout(), f, items); rerr != nil {
					return rerr
				}
				return err
			}
			var stores []backup.StoreInfo
			var inCore []string
			missing := 0
			for _, r := range items {
				stores = append(stores, r.Stores...)
				for _, ic := range r.InCore {
					inCore = append(inCore, ic.Namespace+"/"+ic.Name+" ("+ic.DestinationPath+")")
				}
				if r.PluginMissing {
					missing++
				}
			}
			out := cmd.OutOrStdout()
			if len(stores) == 0 {
				cmd.PrintErrln("No ObjectStores found.")
			} else if rerr := output.Render(out, f, targetTable{items: stores, now: time.Now()}); rerr != nil {
				return rerr
			}
			if missing > 0 {
				cmd.PrintErrln("The Barman Cloud plugin is not installed (no ObjectStore resource type) in", missing, "context(s).")
			}
			if len(inCore) > 0 {
				sort.Strings(inCore)
				cmd.PrintErrln("\nStill on in-core Barman Cloud, removed in CNPG 1.32 (move with: cnpg-admin backup target migrate CLUSTER):")
				for _, s := range inCore {
					cmd.PrintErrln("  " + s)
				}
			}
			return err
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace to list (default: the context's namespace)")
	cmd.Flags().BoolVarP(&all, "all-namespaces", "A", false, "list ObjectStores in every namespace")
	return cmd
}

func newTargetShowCommand(g *globalOptions) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:   "show NAME",
		Short: "Show one ObjectStore: destination, credentials, compression, clusters and recovery windows",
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
			info, err := backup.GetStore(cmd.Context(), clients.Client, ns, args[0])
			if err != nil {
				return err
			}
			if f != output.Table {
				return output.Render(cmd.OutOrStdout(), f, info)
			}
			writeStore(cmd.OutOrStdout(), info, time.Now())
			return nil
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the ObjectStore (default: the context's namespace)")
	return cmd
}

func writeStore(w io.Writer, s *backup.StoreInfo, now time.Time) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	line := func(k, v string) {
		if v != "" {
			fmt.Fprintf(tw, "%s:\t%s\n", k, v)
		}
	}
	line("ObjectStore", s.Namespace+"/"+s.Name)
	line("Destination", s.DestinationPath)
	line("Endpoint", s.EndpointURL)
	line("Endpoint CA", s.EndpointCA)
	auth := s.Provider + ", " + s.Auth
	if s.Secret != "" {
		auth += ", Secret " + s.Secret
	}
	line("Authentication", auth)
	line("Retention", orElse(s.Retention, "none (backups kept until deleted)"))
	line("Compression", "WAL "+orElse(s.WALCompression, "none")+", base backups "+orElse(s.DataCompression, "none"))
	line("Encryption", s.Encryption)
	if s.MaxParallel > 0 {
		line("WAL max parallel", fmt.Sprint(s.MaxParallel))
	}
	line("Clusters", orElse(strings.Join(s.Clusters, ", "), "none attached"))
	line("Error", s.Error)
	tw.Flush()
	if len(s.Servers) > 0 {
		fmt.Fprintln(w, "\nRecovery windows:")
		tw = tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "  SERVER\tFIRST RECOVERABILITY\tLAST BACKUP\tLAST FAILURE")
		at := func(t *time.Time) string {
			if t == nil {
				return "-"
			}
			return t.UTC().Format(time.RFC3339) + " (" + output.HumanDuration(now.Sub(*t)) + " ago)"
		}
		for _, sv := range s.Servers {
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", sv.Name, at(sv.FirstRecoverability), at(sv.LastSuccessful), at(sv.LastFailed))
		}
		tw.Flush()
	}
}

func orElse(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// credentialFlags read credentials from the environment or files, so they
// stay out of shell history and process lists.
type credentialFlags struct {
	fromEnv   bool
	fromFiles []string
}

func (c *credentialFlags) register(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&c.fromEnv, "credentials-from-env", false, "read the credentials from environment variables named like the Secret keys (ACCESS_KEY_ID, ACCESS_SECRET_KEY, ACCESS_SESSION_TOKEN, ACCESS_REGION, AZURE_STORAGE_ACCOUNT, AZURE_STORAGE_KEY, AZURE_STORAGE_SAS_TOKEN, AZURE_CONNECTION_STRING)")
	cmd.Flags().StringArrayVar(&c.fromFiles, "credential-file", nil, "KEY=PATH: read one credential from a file, such as gcsCredentials=key.json (repeatable)")
}

var envKeys = []string{backup.KeyAccessKeyID, backup.KeySecretAccessKey, backup.KeySessionToken, backup.KeyRegion,
	backup.KeyStorageAccount, backup.KeyStorageKey, backup.KeySASToken, backup.KeyConnectionString}

func (c *credentialFlags) read() (map[string]string, error) {
	out := map[string]string{}
	if c.fromEnv {
		for _, k := range envKeys {
			if v := os.Getenv(k); v != "" {
				out[k] = v
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("--credentials-from-env: none of %s is set", strings.Join(envKeys, ", "))
		}
	}
	for _, kv := range c.fromFiles {
		k, path, ok := strings.Cut(kv, "=")
		if !ok || k == "" || path == "" {
			return nil, fmt.Errorf("--credential-file wants KEY=PATH, not %q", kv)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		out[k] = strings.TrimRight(string(b), "\r\n")
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func newTargetCreateCommand(g *globalOptions) *cobra.Command {
	var (
		req       backup.StoreRequest
		namespace string
		creds     credentialFlags
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "create NAME --destination PATH",
		Short: "Create an ObjectStore (and its credentials Secret)",
		Long: `Create a Barman Cloud plugin ObjectStore.

The provider follows from the destination: s3://bucket/path (Amazon S3, or
MinIO and other S3-compatible stores with --endpoint), gs://bucket/path
(Google Cloud Storage) or https://ACCOUNT.blob.core.windows.net/CONTAINER/path
(Azure Blob Storage).

--auth picks how the plugin signs in:
  s3:    keys (default; ACCESS_KEY_ID, ACCESS_SECRET_KEY, optional
         ACCESS_SESSION_TOKEN and ACCESS_REGION) or iam (EKS IRSA or Pod Identity)
  azure: storage-key (default; AZURE_STORAGE_ACCOUNT, AZURE_STORAGE_KEY),
         sas-token, connection-string, azure-ad (AKS workload identity) or
         azure-default (DefaultAzureCredential)
  gcs:   keys (default; gcsCredentials, a service account key JSON) or gke
         (GKE Workload Identity)

Keys come from an existing Secret (--secret) or are written to a new one
(default NAME-creds) from --credentials-from-env or --credential-file.
Attach the store to a cluster afterwards with "backup target attach".`,
		Example: `  ACCESS_KEY_ID=... ACCESS_SECRET_KEY=... cnpg-admin backup target create s3-main \
      --destination s3://acme-pg-backups/prod --credentials-from-env --retention 30d -n db
  cnpg-admin backup target create minio --destination s3://pg/backups --endpoint https://minio.minio:9000 \
      --endpoint-ca minio-ca --secret minio-creds -n db
  cnpg-admin backup target create eks --destination s3://acme-pg/prod --auth iam --wal-compression zstd -n db
  cnpg-admin backup target create azure --destination https://acme.blob.core.windows.net/pg/prod --auth azure-ad -n db
  cnpg-admin backup target create gcs --destination gs://acme-pg/prod --credential-file gcsCredentials=key.json -n db`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Name = args[0]
			c, err := creds.read()
			if err != nil {
				return err
			}
			req.Credentials = c
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, cl *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return backup.PlanCreateStore(ctx, cl.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the ObjectStore, the same as the clusters that use it (default: the context's namespace)")
	f.StringVarP(&req.DestinationPath, "destination", "d", "", "where backups go: s3://..., gs://... or https://ACCOUNT.blob.core.windows.net/... (required)")
	f.StringVar(&req.Provider, "provider", "", "s3, azure or gcs (default: from the destination)")
	f.StringVar(&req.EndpointURL, "endpoint", "", "endpoint URL of an S3-compatible store or Azurite")
	f.StringVar(&req.EndpointCA, "endpoint-ca", "", "SECRET or SECRET/KEY holding the endpoint's CA bundle (key ca.crt by default)")
	f.StringVar(&req.Auth, "auth", "", "how the plugin signs in (see above; default: keys for s3 and gcs, storage-key for azure)")
	f.StringVar(&req.Secret, "secret", "", "Secret with the keys (default: NAME-creds)")
	f.StringVar(&req.RetentionPolicy, "retention", "", "delete base backups and WAL older than this, such as 30d, 4w or 3m (default: keep all)")
	f.StringVar(&req.WALCompression, "wal-compression", "", "gzip, bzip2, lz4, snappy, xz or zstd")
	f.StringVar(&req.DataCompression, "data-compression", "", "base backup compression: gzip, bzip2, lz4, snappy, xz or zstd")
	f.StringVar(&req.Encryption, "encryption", "", "S3 server-side encryption: AES256 or aws:kms")
	f.IntVar(&req.MaxParallel, "wal-max-parallel", 0, "WAL files uploaded in parallel (default 1)")
	f.StringToStringVar(&req.Tags, "tag", nil, "object tag KEY=VALUE on uploaded files (repeatable)")
	creds.register(cmd)
	_ = cmd.MarkFlagRequired("destination")
	fl.register(cmd, "creating")
	return cmd
}

func newTargetEditCommand(g *globalOptions) *cobra.Command {
	var (
		namespace                                   string
		dest, endpoint, ca, auth, secret, wc, dc, e string
		maxPar                                      int
		creds                                       credentialFlags
		fl                                          changeFlags
	)
	cmd := &cobra.Command{
		Use:   "edit NAME",
		Short: "Change an ObjectStore's destination, credentials, compression or encryption",
		Long: `Patch an ObjectStore. Only the flags you pass change; "none" clears a
value. The patch carries the resource version, so it fails if someone
changed the store since it was read. New credentials replace the Secret's
keys (only a Secret cnpg-admin created). When clusters use the store you
are asked to type its name. Change the retention policy with
"backup retention".`,
		Example: `  ACCESS_KEY_ID=... ACCESS_SECRET_KEY=... cnpg-admin backup target edit s3-main --credentials-from-env -n db
  cnpg-admin backup target edit s3-main --wal-compression zstd --data-compression zstd -n db
  cnpg-admin backup target edit s3-main --auth iam -n db`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			fs := cmd.Flags()
			str := func(name, v string) *string {
				if !fs.Changed(name) {
					return nil
				}
				if v == "none" {
					v = ""
				}
				return &v
			}
			req := backup.StoreEdit{Name: args[0], DestinationPath: str("destination", dest), EndpointURL: str("endpoint", endpoint), EndpointCA: str("endpoint-ca", ca),
				Auth: str("auth", auth), Secret: str("secret", secret), WALCompression: str("wal-compression", wc), DataCompression: str("data-compression", dc), Encryption: str("encryption", e)}
			if fs.Changed("wal-max-parallel") {
				req.MaxParallel = &maxPar
			}
			c, err := creds.read()
			if err != nil {
				return err
			}
			req.Credentials = c
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, cl *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return backup.PlanEditStore(ctx, cl.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the ObjectStore (default: the context's namespace)")
	f.StringVarP(&dest, "destination", "d", "", "new destination path")
	f.StringVar(&endpoint, "endpoint", "", "endpoint URL (none removes it)")
	f.StringVar(&ca, "endpoint-ca", "", "SECRET or SECRET/KEY with the endpoint CA (none removes it)")
	f.StringVar(&auth, "auth", "", "how the plugin signs in")
	f.StringVar(&secret, "secret", "", "Secret with the keys")
	f.StringVar(&wc, "wal-compression", "", "WAL compression (none turns it off)")
	f.StringVar(&dc, "data-compression", "", "base backup compression (none turns it off)")
	f.StringVar(&e, "encryption", "", "S3 server-side encryption: AES256, aws:kms or none")
	f.IntVar(&maxPar, "wal-max-parallel", 0, "WAL files uploaded in parallel (0 = default)")
	creds.register(cmd)
	fl.register(cmd, "changing")
	return cmd
}

func newTargetAttachCommand(g *globalOptions) *cobra.Command {
	var (
		req       backup.AttachRequest
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "attach CLUSTER --store NAME",
		Short: "Archive a cluster's WAL and base backups to an ObjectStore",
		Long: `Point a cluster at an ObjectStore: add the Barman Cloud plugin to
spec.plugins as the WAL archiver. If the cluster archives elsewhere through a
plugin, that is replaced. The operator adds the plugin's sidecar, so pods are
recreated one by one. ScheduledBackups that used another plugin move to
this one. You are asked to type the cluster name; --yes skips the question.

Clusters on in-core Barman Cloud use "backup target migrate" instead.`,
		Example: `  cnpg-admin backup target attach pg-main --store s3-main -n db
  cnpg-admin backup target attach pg-main --store s3-main --server-name pg-main-v2 -n db`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Cluster = args[0]
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				r := req
				r.Namespace = ns
				return backup.PlanAttach(ctx, c.Client, r)
			})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the cluster (default: the context's namespace)")
	f.StringVarP(&req.Store, "store", "s", "", "ObjectStore in the same namespace (required)")
	f.StringVar(&req.ServerName, "server-name", "", "folder in the store for this cluster (default: the cluster name)")
	_ = cmd.MarkFlagRequired("store")
	fl.register(cmd, "changing")
	return cmd
}

func newTargetDetachCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "detach CLUSTER",
		Short: "Stop archiving a cluster to its ObjectStore",
		Long: `Remove the Barman Cloud plugin from a cluster: WAL archiving and plugin
backups stop, so the cluster can no longer be recovered to a point in time
from that store. The files in the bucket stay. You are asked to type the
cluster name; --yes skips the question.`,
		Args: cobra.ExactArgs(1),
	}
	return clusterChange(g, cmd, &namespace, &fl, "changing", func(ctx context.Context, c *kube.Clients, ns, name string, _ []string) (*change.Plan, error) {
		return backup.PlanDetach(ctx, c.Client, backup.DetachRequest{Namespace: ns, Cluster: name})
	})
}

func newTargetMigrateCommand(g *globalOptions) *cobra.Command {
	var (
		namespace, store string
		fl               changeFlags
	)
	cmd := &cobra.Command{
		Use:   "migrate CLUSTER",
		Short: "Move a cluster from in-core Barman Cloud to the Barman Cloud plugin",
		Long: `CNPG 1.32 removes in-core Barman Cloud (spec.backup.barmanObjectStore).
This creates an ObjectStore with the same destination, credentials,
compression and retention (unless --store names one that already exists
with the same destination), switches the cluster to the plugin with the
same server name, and moves its barmanObjectStore ScheduledBackups to the
plugin. Existing backups and WAL stay in the recovery window.

Install plugin-barman-cloud first. Pods are recreated one by one to add the
plugin's sidecar. You are asked to type the cluster name.`,
		Example: `  cnpg-admin backup target migrate pg-main -n db --dry-run
  cnpg-admin backup target migrate pg-main --store shared-s3 -n db`,
		Args: cobra.ExactArgs(1),
	}
	cmd.Flags().StringVarP(&store, "store", "s", "", "ObjectStore name (default: CLUSTER-store)")
	return clusterChange(g, cmd, &namespace, &fl, "changing", func(ctx context.Context, c *kube.Clients, ns, name string, _ []string) (*change.Plan, error) {
		return backup.PlanMigrate(ctx, c.Client, backup.MigrateRequest{Namespace: ns, Cluster: name, Store: store})
	})
}

func newTargetDeleteCommand(g *globalOptions) *cobra.Command {
	var (
		namespace string
		fl        changeFlags
	)
	cmd := &cobra.Command{
		Use:   "delete NAME",
		Short: "Delete an ObjectStore no cluster uses (the bucket's files stay)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runChange(cmd, g, namespace, fl, func(ctx context.Context, c *kube.Clients, ns string) (*change.Plan, error) {
				return backup.PlanDeleteStore(ctx, c.Client, ns, args[0])
			})
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the ObjectStore (default: the context's namespace)")
	fl.register(cmd, "deleting")
	return cmd
}
