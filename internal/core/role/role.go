// Package role manages PostgreSQL roles through CloudNativePG's two
// declarative interfaces, never through SQL:
//
//   - DatabaseRole resources (postgresql.cnpg.io/v1 DatabaseRole, CNPG 1.30+),
//     one resource per role. This is the default for new roles: each role can
//     have its own RBAC, and the operator can generate and rotate its password.
//   - The Cluster's spec.managed.roles list, which every supported CNPG
//     version has. Existing roles declared there are listed and can be
//     dropped; new ones go there with InClusterSpec.
//
// Dropping follows CNPG's rules: a DatabaseRole is deleted with its
// databaseRoleReclaimPolicy set to "delete"; a role in spec.managed.roles is
// set to ensure: absent.
package role

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/pgname"
)

// Where a role is declared.
const (
	ViaDatabaseRole = "DatabaseRole"
	ViaClusterSpec  = "Cluster"
)

// Status values.
const (
	StatusApplied = "applied"
	StatusPending = "pending"
	StatusFailed  = "failed"
	StatusAbsent  = "absent" // ensure: absent and nothing pending
)

const (
	labelManagedBy = "app.kubernetes.io/managed-by"
	managedBy      = "cnpg-admin"
)

// Summary is one declared role.
type Summary struct {
	Context    string     `json:"context,omitempty"`
	Namespace  string     `json:"namespace"`
	Cluster    string     `json:"cluster"`
	Name       string     `json:"name"`
	Via        string     `json:"via"`
	Resource   string     `json:"resource,omitempty"` // DatabaseRole name
	Attributes []string   `json:"attributes"`
	InRoles    []string   `json:"inRoles,omitempty"`
	ConnLimit  int64      `json:"connectionLimit"`
	ValidUntil *time.Time `json:"validUntil,omitempty"`
	Password   string     `json:"password"`
	Ensure     string     `json:"ensure"`
	Status     string     `json:"status"`
	Message    string     `json:"message,omitempty"`
}

// ListOptions narrows a list.
type ListOptions struct {
	Namespace string
	Cluster   string
}

// List returns every declared role, from DatabaseRole resources and from
// clusters' spec.managed.roles, sorted by namespace, cluster and name.
func List(ctx context.Context, c client.Reader, opts ListOptions) ([]Summary, error) {
	clusters, err := listClusters(ctx, c, opts)
	if err != nil {
		return nil, err
	}
	var out []Summary
	for i := range clusters {
		cl := &clusters[i]
		if cl.Spec.Managed == nil {
			continue
		}
		for _, r := range cl.Spec.Managed.Roles {
			out = append(out, summarizeManaged(cl, r))
		}
	}
	drs, err := listDatabaseRoles(ctx, c, opts)
	if err != nil {
		return nil, err
	}
	for i := range drs {
		out = append(out, summarizeDatabaseRole(&drs[i]))
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		if a.Cluster != b.Cluster {
			return a.Cluster < b.Cluster
		}
		return a.Name < b.Name
	})
	return out, nil
}

func listClusters(ctx context.Context, c client.Reader, opts ListOptions) ([]cnpgv1.Cluster, error) {
	if opts.Cluster != "" {
		var cl cnpgv1.Cluster
		if err := c.Get(ctx, types.NamespacedName{Namespace: opts.Namespace, Name: opts.Cluster}, &cl); err != nil {
			if apierrors.IsNotFound(err) {
				return nil, fmt.Errorf("cluster %s/%s not found", opts.Namespace, opts.Cluster)
			}
			return nil, fmt.Errorf("reading cluster %s/%s: %w", opts.Namespace, opts.Cluster, err)
		}
		return []cnpgv1.Cluster{cl}, nil
	}
	var l cnpgv1.ClusterList
	var lo []client.ListOption
	if opts.Namespace != "" {
		lo = append(lo, client.InNamespace(opts.Namespace))
	}
	if err := c.List(ctx, &l, lo...); err != nil {
		return nil, fmt.Errorf("listing clusters: %w", err)
	}
	return l.Items, nil
}

// listDatabaseRoles returns nil when the API server does not serve
// DatabaseRole (CNPG before 1.30).
func listDatabaseRoles(ctx context.Context, c client.Reader, opts ListOptions) ([]cnpgv1.DatabaseRole, error) {
	var l cnpgv1.DatabaseRoleList
	var lo []client.ListOption
	if opts.Namespace != "" {
		lo = append(lo, client.InNamespace(opts.Namespace))
	}
	if err := c.List(ctx, &l, lo...); err != nil {
		if meta.IsNoMatchError(err) || apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("listing DatabaseRole resources: %w", err)
	}
	if opts.Cluster == "" {
		return l.Items, nil
	}
	out := l.Items[:0]
	for _, r := range l.Items {
		if r.Spec.ClusterRef.Name == opts.Cluster {
			out = append(out, r)
		}
	}
	return out, nil
}

func attributes(r cnpgv1.RoleConfiguration) []string {
	out := []string{}
	add := func(on bool, name string) {
		if on {
			out = append(out, name)
		}
	}
	add(r.Superuser, "superuser")
	add(r.Login, "login")
	add(r.CreateDB, "createdb")
	add(r.CreateRole, "createrole")
	add(r.Replication, "replication")
	add(r.BypassRLS, "bypassrls")
	add(r.Inherit != nil && !*r.Inherit, "noinherit")
	return out
}

func base(ns, cluster, via string, r cnpgv1.RoleConfiguration) Summary {
	s := Summary{
		Namespace: ns, Cluster: cluster, Name: r.Name, Via: via,
		Attributes: attributes(r), InRoles: r.InRoles, ConnLimit: r.ConnectionLimit,
		Ensure: string(r.Ensure),
	}
	if s.Ensure == "" {
		s.Ensure = string(cnpgv1.EnsurePresent)
	}
	if r.ConnectionLimit == 0 {
		s.ConnLimit = -1 // CRD default: no limit
	}
	if r.ValidUntil != nil {
		t := r.ValidUntil.Time
		s.ValidUntil = &t
	}
	switch {
	case r.DisablePassword:
		s.Password = "disabled"
	case r.PasswordSecret != nil:
		s.Password = "secret " + r.PasswordSecret.Name
	default:
		s.Password = "not managed"
	}
	return s
}

func summarizeManaged(cl *cnpgv1.Cluster, r cnpgv1.RoleConfiguration) Summary {
	s := base(cl.Namespace, cl.Name, ViaClusterSpec, r)
	st := cl.Status.ManagedRolesStatus
	in := func(status cnpgv1.RoleStatus) bool {
		for _, n := range st.ByStatus[status] {
			if n == r.Name {
				return true
			}
		}
		return false
	}
	switch {
	case len(st.CannotReconcile[r.Name]) > 0:
		s.Status, s.Message = StatusFailed, strings.Join(st.CannotReconcile[r.Name], "; ")
	case in(cnpgv1.RoleStatusPendingReconciliation):
		s.Status = StatusPending
	case s.Ensure == string(cnpgv1.EnsureAbsent):
		s.Status = StatusAbsent
	case in(cnpgv1.RoleStatusReconciled):
		s.Status = StatusApplied
	default:
		s.Status = StatusPending
	}
	return s
}

func summarizeDatabaseRole(d *cnpgv1.DatabaseRole) Summary {
	s := base(d.Namespace, d.Spec.ClusterRef.Name, ViaDatabaseRole, d.Spec.RoleConfiguration)
	s.Resource = d.Name
	if p := d.Spec.Password; p != nil {
		switch p.Mode {
		case cnpgv1.PasswordModeGenerate:
			s.Password = "generated, secret " + generatedSecret(d)
			if p.Duration != nil {
				s.Password += ", rotates every " + p.Duration.Duration.String()
			}
		case cnpgv1.PasswordModeSecret:
			s.Password = "secret " + p.Secret
		case cnpgv1.PasswordModeSetNull:
			s.Password = "null"
		case cnpgv1.PasswordModeExternal:
			s.Password = "external"
		}
	}
	s.Message = d.Status.Message
	switch {
	case d.Status.Applied == nil || d.Status.ObservedGeneration < d.Generation:
		s.Status = StatusPending
	case *d.Status.Applied:
		s.Status = StatusApplied
	default:
		s.Status = StatusFailed
	}
	return s
}

func generatedSecret(d *cnpgv1.DatabaseRole) string {
	if d.Spec.Password != nil && d.Spec.Password.Secret != "" {
		return d.Spec.Password.Secret
	}
	return d.Name + "-password"
}

// reservedName rejects the names CNPG and PostgreSQL keep for themselves.
func reservedName(name string) error {
	switch {
	case name == "postgres", name == "streaming_replica":
		return fmt.Errorf("role %q is reserved by CNPG", name)
	case strings.HasPrefix(name, "pg_"):
		return fmt.Errorf("role names starting with pg_ are reserved by PostgreSQL")
	case strings.HasPrefix(name, "cnpg_"):
		return fmt.Errorf("role names starting with cnpg_ are reserved by the operator")
	}
	return nil
}

// CreateRequest describes a role to create.
type CreateRequest struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	Name      string `json:"name"`
	// InClusterSpec adds the role to the Cluster's spec.managed.roles instead
	// of creating a DatabaseRole.
	InClusterSpec bool `json:"inClusterSpec,omitempty"`
	// ResourceName is the DatabaseRole's name. Empty means "<cluster>-<name>".
	ResourceName string `json:"resourceName,omitempty"`

	Login       bool     `json:"login,omitempty"`
	Superuser   bool     `json:"superuser,omitempty"`
	CreateDB    bool     `json:"createdb,omitempty"`
	CreateRole  bool     `json:"createrole,omitempty"`
	Replication bool     `json:"replication,omitempty"`
	BypassRLS   bool     `json:"bypassrls,omitempty"`
	NoInherit   bool     `json:"noinherit,omitempty"`
	InRoles     []string `json:"inRoles,omitempty"`
	// ConnectionLimit nil means no limit.
	ConnectionLimit *int64 `json:"connectionLimit,omitempty"`
	// ValidUntil is an RFC 3339 time; empty means no expiry.
	ValidUntil string `json:"validUntil,omitempty"`
	Comment    string `json:"comment,omitempty"`

	// Password: at most one of these. With none, a DatabaseRole that can log
	// in gets a generated password.
	PasswordSecret   string `json:"passwordSecret,omitempty"`
	GeneratePassword bool   `json:"generatePassword,omitempty"`
	NoPassword       bool   `json:"noPassword,omitempty"`

	// Reclaim is for DatabaseRole: "retain" (default) or "delete".
	Reclaim string `json:"reclaimPolicy,omitempty"`
	// ClientCert has the operator issue and renew a TLS client certificate
	// for the role (DatabaseRole spec.clientCertificate, CNPG 1.30+).
	ClientCert bool `json:"clientCert,omitempty"`
}

// PlanCreate checks the request against the cluster and returns the change.
// It reads but writes nothing.
func PlanCreate(ctx context.Context, c client.Reader, req CreateRequest) (*change.Plan, error) {
	if req.Namespace == "" || req.Cluster == "" {
		return nil, errors.New("namespace and cluster are required")
	}
	if err := pgname.Check("role", req.Name); err != nil {
		return nil, err
	}
	if err := reservedName(req.Name); err != nil {
		return nil, err
	}
	n := 0
	for _, b := range []bool{req.PasswordSecret != "", req.GeneratePassword, req.NoPassword} {
		if b {
			n++
		}
	}
	if n > 1 {
		return nil, errors.New("pick one of --password-secret, --generate-password and --no-password")
	}
	if req.InClusterSpec && req.GeneratePassword {
		return nil, errors.New("only a DatabaseRole can have the operator generate its password; drop --in-cluster-spec or pass --password-secret")
	}
	if req.ClientCert && req.InClusterSpec {
		return nil, errors.New("only a DatabaseRole can have the operator issue a client certificate; drop --in-cluster-spec, or issue one with client-cert issue")
	}
	if req.ClientCert && !req.Login {
		return nil, errors.New("a client certificate needs a role that can log in; add --login")
	}
	if req.InClusterSpec && (req.ResourceName != "" || req.Reclaim != "") {
		return nil, errors.New("--resource-name and --reclaim apply to DatabaseRole resources, not to --in-cluster-spec")
	}
	if req.ConnectionLimit != nil && *req.ConnectionLimit < -1 {
		return nil, errors.New("connection limit must be -1 (no limit) or more")
	}
	if req.ConnectionLimit != nil && *req.ConnectionLimit == 0 {
		// The CRD field is omitempty with a default of -1, so 0 cannot be stored.
		return nil, errors.New("CNPG cannot store a connection limit of 0; to stop a role from connecting, create it without --login")
	}
	for _, r := range req.InRoles {
		if err := pgname.Check("member-of role", r); err != nil {
			return nil, err
		}
		if r == req.Name {
			return nil, errors.New("a role cannot be a member of itself")
		}
	}

	rc := cnpgv1.RoleConfiguration{
		Name: req.Name, Comment: req.Comment, Ensure: cnpgv1.EnsurePresent,
		Login: req.Login, Superuser: req.Superuser, CreateDB: req.CreateDB, CreateRole: req.CreateRole,
		Replication: req.Replication, BypassRLS: req.BypassRLS, InRoles: clean(req.InRoles),
		DisablePassword: req.NoPassword,
	}
	if req.NoInherit {
		f := false
		rc.Inherit = &f
	}
	if req.ConnectionLimit != nil {
		rc.ConnectionLimit = *req.ConnectionLimit
	}
	if req.ValidUntil != "" {
		t, err := time.Parse(time.RFC3339, req.ValidUntil)
		if err != nil {
			return nil, fmt.Errorf("valid-until %q: want RFC 3339, such as 2027-06-30T00:00:00Z", req.ValidUntil)
		}
		rc.ValidUntil = &metav1.Time{Time: t}
	}

	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	drs, err := listDatabaseRoles(ctx, c, ListOptions{Namespace: req.Namespace, Cluster: req.Cluster})
	if err != nil {
		return nil, err
	}
	for _, d := range drs {
		if d.Spec.Name == req.Name {
			return nil, fmt.Errorf("role %q on cluster %s is already declared by DatabaseRole %s", req.Name, req.Cluster, d.Name)
		}
	}
	managedIdx := -1
	if cl.Spec.Managed != nil {
		for i, r := range cl.Spec.Managed.Roles {
			if r.Name != req.Name {
				continue
			}
			if r.Ensure != cnpgv1.EnsureAbsent {
				return nil, fmt.Errorf("role %q is already declared in cluster %s's spec.managed.roles", req.Name, req.Cluster)
			}
			if !req.InClusterSpec {
				return nil, fmt.Errorf("cluster %s's spec.managed.roles says role %q must be absent; the operator would fight a DatabaseRole. Recreate it with --in-cluster-spec, or remove that entry first (cnpg-admin role drop %s --cluster %s --keep)", req.Cluster, req.Name, req.Name, req.Cluster)
			}
			managedIdx = i
		}
	}

	p := &change.Plan{Action: "role.create", Target: change.Target{Namespace: req.Namespace, Cluster: req.Cluster}}
	p.Add("Role", req.Name)
	p.Add("Cluster", req.Namespace+"/"+req.Cluster)
	attrs := attributes(rc)
	if len(attrs) == 0 {
		attrs = []string{"nologin"}
	}
	p.Add("Attributes", strings.Join(attrs, ", "))
	if len(rc.InRoles) > 0 {
		p.Add("Member of", strings.Join(rc.InRoles, ", "))
	}
	if rc.ConnectionLimit > 0 {
		p.Add("Conn. limit", fmt.Sprint(rc.ConnectionLimit))
	}
	if rc.ValidUntil != nil {
		p.Add("Valid until", rc.ValidUntil.UTC().Format(time.RFC3339))
	}
	if req.Superuser {
		p.Warnings = append(p.Warnings, "superuser bypasses every permission check, including row-level security; prefer narrower attributes or role membership")
	}
	if req.PasswordSecret != "" {
		rc.PasswordSecret = &cnpgv1.LocalObjectReference{Name: req.PasswordSecret}
		var sec corev1.Secret
		err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.PasswordSecret}, &sec)
		switch {
		case apierrors.IsNotFound(err):
			p.Warnings = append(p.Warnings, fmt.Sprintf("Secret %s does not exist yet; the operator sets the password once it does (type kubernetes.io/basic-auth with username %q and password)", req.PasswordSecret, req.Name))
		case err == nil && sec.Type != corev1.SecretTypeBasicAuth:
			p.Warnings = append(p.Warnings, fmt.Sprintf("Secret %s is of type %s; CNPG expects kubernetes.io/basic-auth", req.PasswordSecret, sec.Type))
		}
	}

	if req.InClusterSpec {
		patched := cl.DeepCopy()
		if patched.Spec.Managed == nil {
			patched.Spec.Managed = &cnpgv1.ManagedConfiguration{}
		}
		if managedIdx >= 0 {
			patched.Spec.Managed.Roles[managedIdx] = rc
		} else {
			patched.Spec.Managed.Roles = append(patched.Spec.Managed.Roles, rc)
		}
		p.Title = fmt.Sprintf("Create role %s on cluster %s/%s (in the cluster spec)", req.Name, req.Namespace, req.Cluster)
		p.Add("Declared in", "Cluster "+req.Cluster+" spec.managed.roles")
		p.Add("Password", passwordWords(rc, nil, ""))
		if req.Login && req.PasswordSecret == "" && !req.NoPassword {
			p.Warnings = append(p.Warnings, "the role can log in but no password is managed; set one with --password-secret, or use a DatabaseRole (the default) to have it generated")
		}
		p.Steps = []change.Step{{
			Verb: change.Patch, Kind: "Cluster", Object: patched,
			Patch: client.MergeFromWithOptions(cl, client.MergeFromWithOptimisticLock{}),
			Why:   "add the role to spec.managed.roles; the operator creates it",
		}}
		p.Manifests = []any{map[string]any{"spec": map[string]any{"managed": map[string]any{"roles": patched.Spec.Managed.Roles}}}}
		return p, nil
	}

	reclaim := cnpgv1.DatabaseRoleReclaimPolicy(req.Reclaim)
	switch reclaim {
	case "":
		reclaim = cnpgv1.DatabaseRoleReclaimRetain
	case cnpgv1.DatabaseRoleReclaimRetain, cnpgv1.DatabaseRoleReclaimDelete:
	default:
		return nil, fmt.Errorf("reclaim policy %q: want retain or delete", req.Reclaim)
	}
	res := req.ResourceName
	if res == "" {
		if res, err = pgname.ResourceName(req.Cluster, req.Name); err != nil {
			return nil, err
		}
	} else if err := pgname.CheckResourceName(res); err != nil {
		return nil, err
	}
	var other cnpgv1.DatabaseRole
	switch err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: res}, &other); {
	case err == nil:
		return nil, fmt.Errorf("a DatabaseRole named %s already exists (for %q on cluster %s); pass another --resource-name", res, other.Spec.Name, other.Spec.ClusterRef.Name)
	case meta.IsNoMatchError(err):
		return nil, fmt.Errorf("this Kubernetes cluster does not serve DatabaseRole (CNPG 1.30+); add the role to the cluster spec with --in-cluster-spec")
	case !apierrors.IsNotFound(err):
		return nil, fmt.Errorf("checking for DatabaseRole %s: %w", res, err)
	}

	d := &cnpgv1.DatabaseRole{
		TypeMeta: metav1.TypeMeta{APIVersion: cnpgv1.SchemeGroupVersion.String(), Kind: "DatabaseRole"},
		ObjectMeta: metav1.ObjectMeta{
			Namespace: req.Namespace, Name: res,
			Labels: map[string]string{labelManagedBy: managedBy},
		},
		Spec: cnpgv1.DatabaseRoleSpec{
			RoleConfiguration: rc,
			ClusterRef:        corev1.LocalObjectReference{Name: req.Cluster},
			ReclaimPolicy:     reclaim,
		},
	}
	// DatabaseRole rejects ensure: absent outright, so leave it unset.
	d.Spec.Ensure = ""
	if req.GeneratePassword || (req.Login && n == 0) {
		d.Spec.Password = &cnpgv1.PasswordConfiguration{Mode: cnpgv1.PasswordModeGenerate}
	}
	p.Title = fmt.Sprintf("Create role %s on cluster %s/%s", req.Name, req.Namespace, req.Cluster)
	p.Add("Declared in", "DatabaseRole "+res)
	p.Add("Password", passwordWords(rc, d.Spec.Password, generatedSecret(d)))
	if req.ClientCert {
		on := true
		d.Spec.ClientCertificate = &cnpgv1.ClientCertificateConfiguration{Enabled: &on}
		p.Add("Client cert", "issued and renewed by the operator into Secret "+res+"-client-cert")
		p.Warnings = append(p.Warnings, fmt.Sprintf("PostgreSQL takes the certificate only with a pg_hba cert rule for the role; check with cnpg-admin client-cert list -c %s, and add one with client-cert auto %s -c %s --add-hba", req.Cluster, req.Name, req.Cluster))
	}
	if reclaim == cnpgv1.DatabaseRoleReclaimDelete {
		p.Add("On delete", "delete (deleting the resource drops the role)")
	} else {
		p.Add("On delete", "retain (deleting the resource leaves the role in place)")
	}
	p.Steps = []change.Step{{Verb: change.Create, Kind: "DatabaseRole", Object: d, Why: "declare the role; the operator creates it"}}
	p.Manifests = []any{manifest(d)}
	if req.ClientCert {
		p.Explain = func(err error) error {
			if strings.Contains(err.Error(), `unknown field "spec.clientCertificate"`) {
				return fmt.Errorf("this CNPG version cannot issue role certificates (CNPG 1.30+ can); drop --client-cert and issue one with client-cert issue: %w", err)
			}
			return err
		}
	}
	if d.Spec.Password != nil {
		explicit := req.GeneratePassword
		prev := p.Explain
		p.Explain = func(err error) error {
			if prev != nil {
				err = prev(err)
			}
			if !strings.Contains(err.Error(), `unknown field "spec.password"`) {
				return err
			}
			if explicit {
				return fmt.Errorf("this CNPG version cannot generate role passwords (CNPG 1.30+ can); pass --password-secret instead: %w", err)
			}
			return fmt.Errorf("this CNPG version cannot generate role passwords (CNPG 1.30+ can), which cnpg-admin does by default for a role that can log in; pass --password-secret with a kubernetes.io/basic-auth Secret, or --no-password: %w", err)
		}
	}
	return p, nil
}

func passwordWords(rc cnpgv1.RoleConfiguration, pc *cnpgv1.PasswordConfiguration, secret string) string {
	switch {
	case pc != nil && pc.Mode == cnpgv1.PasswordModeGenerate:
		return "generated by the operator into Secret " + secret
	case rc.DisablePassword:
		return "none (password login disabled)"
	case rc.PasswordSecret != nil:
		return "from Secret " + rc.PasswordSecret.Name
	}
	return "not managed by the operator"
}

// DropRequest describes a role to drop.
type DropRequest struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	Name      string `json:"name"`
	// Keep stops managing the role and leaves it in PostgreSQL.
	Keep bool `json:"keep,omitempty"`
}

// PlanDrop returns the change that drops a role. It writes nothing.
func PlanDrop(ctx context.Context, c client.Reader, req DropRequest) (*change.Plan, error) {
	if req.Namespace == "" || req.Cluster == "" {
		return nil, errors.New("namespace and cluster are required")
	}
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	drs, err := listDatabaseRoles(ctx, c, ListOptions{Namespace: req.Namespace, Cluster: req.Cluster})
	if err != nil {
		return nil, err
	}
	var dr *cnpgv1.DatabaseRole
	for i := range drs {
		if drs[i].Spec.Name == req.Name || drs[i].Name == req.Name {
			dr = &drs[i]
			if drs[i].Spec.Name == req.Name {
				break
			}
		}
	}
	idx := -1
	if cl.Spec.Managed != nil {
		for i, r := range cl.Spec.Managed.Roles {
			if r.Name == req.Name {
				idx = i
			}
		}
	}

	p := &change.Plan{Action: "role.drop", Target: change.Target{Namespace: req.Namespace, Cluster: req.Cluster}}
	switch {
	case dr != nil:
		p.Confirm = dr.Spec.Name
		planDropDatabaseRole(p, dr, req.Keep)
	case idx >= 0:
		p.Confirm = req.Name
		if err := planDropManaged(p, cl, idx, req.Keep); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("role %q is not declared on cluster %s/%s (neither a DatabaseRole nor spec.managed.roles); cnpg-admin only manages declared roles", req.Name, req.Namespace, req.Cluster)
	}

	if !req.Keep {
		if owned := ownedDatabases(ctx, c, cl, p.Confirm); len(owned) > 0 {
			p.Warnings = append(p.Warnings, fmt.Sprintf("the role owns declared database(s) %s; PostgreSQL refuses to drop a role that owns objects, so the operator will report an error until they are dropped or given a new owner", strings.Join(owned, ", ")))
		}
		if b := cl.Spec.Bootstrap; b != nil && b.InitDB != nil {
			owner := b.InitDB.Owner
			if owner == "" {
				owner = b.InitDB.Database
				if owner == "" {
					owner = "app"
				}
			}
			if owner == p.Confirm {
				p.Warnings = append(p.Warnings, fmt.Sprintf("%q is the owner of the cluster's bootstrap database; applications using the app Secret will lose access", owner))
			}
		}
		p.Warnings = append(p.Warnings, "Objects the role owns inside databases (tables, schemas) block the drop too; reassign them first (REASSIGN OWNED).")
	}
	return p, nil
}

func planDropDatabaseRole(p *change.Plan, d *cnpgv1.DatabaseRole, keep bool) {
	p.Add("Role", d.Spec.Name)
	p.Add("Cluster", d.Namespace+"/"+d.Spec.ClusterRef.Name)
	p.Add("Declared in", "DatabaseRole "+d.Name)
	want := cnpgv1.DatabaseRoleReclaimDelete
	if keep {
		want = cnpgv1.DatabaseRoleReclaimRetain
		p.Title = fmt.Sprintf("Stop managing role %s on cluster %s/%s (the role stays)", d.Spec.Name, d.Namespace, d.Spec.ClusterRef.Name)
		p.Add("Effect", "deletes the DatabaseRole only; the role stays in PostgreSQL, no longer managed")
	} else {
		p.Destructive = true
		p.Title = fmt.Sprintf("Drop role %s on cluster %s/%s", d.Spec.Name, d.Namespace, d.Spec.ClusterRef.Name)
		p.Add("Effect", "the operator runs DROP ROLE; anyone logging in as it loses access")
	}
	if d.Spec.Password != nil && d.Spec.Password.Mode == cnpgv1.PasswordModeGenerate {
		p.Add("Password", "the generated Secret "+generatedSecret(d)+" is deleted with the resource")
	}
	cur := d.Spec.ReclaimPolicy
	if cur == "" {
		cur = cnpgv1.DatabaseRoleReclaimRetain
	}
	if cur != want {
		patched := d.DeepCopy()
		patched.Spec.ReclaimPolicy = want
		p.Steps = append(p.Steps, change.Step{
			Verb: change.Patch, Kind: "DatabaseRole", Object: patched,
			Patch: client.MergeFromWithOptions(d, client.MergeFromWithOptimisticLock{}),
			Why:   "set databaseRoleReclaimPolicy: " + string(want),
		})
	}
	p.Steps = append(p.Steps, change.Step{Verb: change.Delete, Kind: "DatabaseRole", Object: d.DeepCopy(), Why: "delete the resource"})
}

func planDropManaged(p *change.Plan, cl *cnpgv1.Cluster, idx int, keep bool) error {
	r := cl.Spec.Managed.Roles[idx]
	p.Add("Role", r.Name)
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Declared in", "Cluster "+cl.Name+" spec.managed.roles")
	patched := cl.DeepCopy()
	roles := patched.Spec.Managed.Roles
	var why string
	if keep {
		p.Title = fmt.Sprintf("Stop managing role %s on cluster %s/%s (the role stays)", r.Name, cl.Namespace, cl.Name)
		p.Add("Effect", "removes the entry from spec.managed.roles; the role stays in PostgreSQL, no longer managed")
		patched.Spec.Managed.Roles = append(roles[:idx:idx], roles[idx+1:]...)
		why = "remove the role from spec.managed.roles"
	} else {
		if r.Ensure == cnpgv1.EnsureAbsent {
			return fmt.Errorf("role %q is already set to ensure: absent on cluster %s; pass --keep to remove the entry", r.Name, cl.Name)
		}
		p.Destructive = true
		p.Title = fmt.Sprintf("Drop role %s on cluster %s/%s", r.Name, cl.Namespace, cl.Name)
		p.Add("Effect", "sets ensure: absent; the operator runs DROP ROLE and anyone logging in as it loses access")
		roles[idx].Ensure = cnpgv1.EnsureAbsent
		why = "set the role to ensure: absent in spec.managed.roles"
	}
	p.Steps = []change.Step{{
		Verb: change.Patch, Kind: "Cluster", Object: patched,
		Patch: client.MergeFromWithOptions(cl, client.MergeFromWithOptimisticLock{}),
		Why:   why,
	}}
	return nil
}

func ownedDatabases(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster, role string) []string {
	var l cnpgv1.DatabaseList
	if err := c.List(ctx, &l, client.InNamespace(cl.Namespace)); err != nil {
		return nil
	}
	var out []string
	for _, d := range l.Items {
		if d.Spec.ClusterRef.Name == cl.Name && d.Spec.Owner == role && d.Spec.Ensure != cnpgv1.EnsureAbsent {
			out = append(out, d.Spec.Name)
		}
	}
	sort.Strings(out)
	return out
}

func getCluster(ctx context.Context, c client.Reader, ns, name string) (*cnpgv1.Cluster, error) {
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &cl); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("cluster %s/%s not found", ns, name)
		}
		return nil, fmt.Errorf("reading cluster %s/%s: %w", ns, name, err)
	}
	return &cl, nil
}

func clean(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// Manifest is a DatabaseRole as an applyable object, without status.
type Manifest struct {
	APIVersion string                  `json:"apiVersion"`
	Kind       string                  `json:"kind"`
	Metadata   ManifestMeta            `json:"metadata"`
	Spec       cnpgv1.DatabaseRoleSpec `json:"spec"`
}

// ManifestMeta is the part of ObjectMeta a new object carries.
type ManifestMeta struct {
	Name      string            `json:"name"`
	Namespace string            `json:"namespace"`
	Labels    map[string]string `json:"labels,omitempty"`
}

func manifest(d *cnpgv1.DatabaseRole) Manifest {
	return Manifest{
		APIVersion: cnpgv1.SchemeGroupVersion.String(), Kind: "DatabaseRole",
		Metadata: ManifestMeta{Name: d.Name, Namespace: d.Namespace, Labels: d.Labels},
		Spec:     d.Spec,
	}
}
