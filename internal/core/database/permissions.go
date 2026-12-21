package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/pgname"
)

// Privileges a Database resource can grant or revoke (CNPG 1.31+).
var (
	DatabasePrivileges = []string{"connect", "create", "temporary", "all"}
	SchemaPrivileges   = []string{"usage", "create"}
)

// Grant is one entry of a Database's or schema's permissions.
type Grant struct {
	// Schema is empty for a privilege on the database itself.
	Schema    string `json:"schema,omitempty"`
	Privilege string `json:"privilege"`
	Role      string `json:"role"`
	// Type is grant or revoke.
	Type string `json:"type"`
}

// Grants lists a Database's declared permissions, database first, then
// each schema's.
func Grants(d *cnpgv1.Database) []Grant {
	var out []Grant
	add := func(schema, priv string, l []cnpgv1.UsageSpec) {
		for _, u := range l {
			t := string(u.Type)
			if t == "" {
				t = string(cnpgv1.GrantUsageSpecType)
			}
			out = append(out, Grant{Schema: schema, Privilege: priv, Role: u.Name, Type: t})
		}
	}
	if p := d.Spec.Permissions; p != nil {
		add("", "connect", p.Connect)
		add("", "create", p.Create)
		add("", "temporary", p.Temporary)
		add("", "all", p.All)
	}
	for _, s := range d.Spec.Schemas {
		if s.Permissions != nil {
			add(s.Name, "usage", s.Permissions.Usage)
			add(s.Name, "create", s.Permissions.Create)
		}
	}
	return out
}

// PermissionRequest grants or revokes privileges on a database, or on one
// of its schemas, to roles.
type PermissionRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	// Database is the PostgreSQL name or the Database resource's name.
	Database string `json:"database"`
	// Schema, if set, targets a schema declared in the Database resource.
	Schema     string   `json:"schema,omitempty"`
	Privileges []string `json:"privileges"`
	// Roles are role names, or public for every role.
	Roles  []string `json:"roles"`
	Revoke bool     `json:"revoke,omitempty"`
}

// PlanPermissions plans a change to a Database resource's permissions. Each
// role and privilege becomes an entry of type grant or revoke; an existing
// entry for the same role changes type. CNPG runs the GRANT or REVOKE.
func PlanPermissions(ctx context.Context, c client.Reader, req PermissionRequest) (*change.Plan, error) {
	privs := clean(lowerAll(req.Privileges))
	roles := clean(req.Roles)
	if len(privs) == 0 {
		return nil, errors.New("name at least one privilege")
	}
	if len(roles) == 0 {
		return nil, errors.New("name at least one role (or public)")
	}
	valid := DatabasePrivileges
	if req.Schema != "" {
		valid = SchemaPrivileges
	}
	for _, p := range privs {
		if !slices.Contains(valid, p) {
			on := "a database"
			if req.Schema != "" {
				on = "a schema"
			}
			return nil, fmt.Errorf("privilege %q does not apply to %s; use %s", p, on, strings.Join(valid, ", "))
		}
	}
	for i, r := range roles {
		if strings.EqualFold(r, "public") {
			roles[i] = "public"
			continue
		}
		if err := pgname.Check("role", r); err != nil {
			return nil, err
		}
	}
	d, err := Find(ctx, c, req.Namespace, req.Cluster, req.Database)
	if err != nil {
		return nil, err
	}
	if d.Spec.Ensure == cnpgv1.EnsureAbsent {
		return nil, fmt.Errorf("database %s is set to be dropped (ensure: absent)", d.Spec.Name)
	}
	after := d.DeepCopy()
	after.ManagedFields = nil

	var lists map[string]*[]cnpgv1.UsageSpec
	where := "database " + d.Spec.Name
	if req.Schema == "" {
		if after.Spec.Permissions == nil {
			after.Spec.Permissions = &cnpgv1.DatabasePermissionsSpec{}
		}
		pp := after.Spec.Permissions
		lists = map[string]*[]cnpgv1.UsageSpec{"connect": &pp.Connect, "create": &pp.Create, "temporary": &pp.Temporary, "all": &pp.All}
	} else {
		i := slices.IndexFunc(after.Spec.Schemas, func(s cnpgv1.SchemaSpec) bool { return s.Name == req.Schema })
		if i < 0 || after.Spec.Schemas[i].Ensure == cnpgv1.EnsureAbsent {
			return nil, fmt.Errorf("schema %s is not declared in Database %s; permissions can only be set on schemas the resource declares", req.Schema, d.Name)
		}
		s := &after.Spec.Schemas[i]
		if s.Permissions == nil {
			s.Permissions = &cnpgv1.SchemaPermissionsSpec{}
		}
		lists = map[string]*[]cnpgv1.UsageSpec{"usage": &s.Permissions.Usage, "create": &s.Permissions.Create}
		where = "schema " + req.Schema + " in database " + d.Spec.Name
	}
	want := cnpgv1.GrantUsageSpecType
	if req.Revoke {
		want = cnpgv1.RevokeUsageSpecType
	}
	var diff []change.FieldChange
	for _, priv := range privs {
		l := lists[priv]
		for _, role := range roles {
			field := "permissions." + priv + "[" + role + "]"
			if req.Schema != "" {
				field = "schemas[" + req.Schema + "]." + field
			}
			i := slices.IndexFunc(*l, func(u cnpgv1.UsageSpec) bool { return u.Name == role })
			if i < 0 {
				*l = append(*l, cnpgv1.UsageSpec{Name: role, Type: want})
				diff = append(diff, change.FieldChange{Field: field, To: string(want)})
				continue
			}
			cur := (*l)[i].Type
			if cur == "" {
				cur = cnpgv1.GrantUsageSpecType
			}
			if cur == want {
				continue
			}
			(*l)[i].Type = want
			diff = append(diff, change.FieldChange{Field: field, From: string(cur), To: string(want)})
		}
	}
	if len(diff) == 0 {
		return nil, fmt.Errorf("nothing to change: %s already declares these", where)
	}
	verb, prep := "Grant", "to"
	if req.Revoke {
		verb, prep = "Revoke", "from"
	}
	p := &change.Plan{
		Action: "database.grant",
		Target: change.Target{Namespace: d.Namespace, Cluster: d.Spec.ClusterRef.Name},
		Title:  fmt.Sprintf("%s %s on %s %s %s", verb, strings.ToUpper(strings.Join(privs, ", ")), where, prep, strings.Join(roles, ", ")),
		Diff:   diff,
		Steps: []change.Step{{Verb: change.Patch, Kind: "Database", Object: after,
			Patch: client.MergeFromWithOptions(d, client.MergeFromWithOptimisticLock{}),
			Why:   "declare the permissions; the operator runs the GRANT or REVOKE"}},
		Manifests: []any{manifest(after)},
		Explain: func(err error) error {
			if strings.Contains(err.Error(), "unknown field") && strings.Contains(err.Error(), "permissions") {
				return fmt.Errorf("this CNPG version does not support database and schema permissions (CNPG 1.31 or later): %w", err)
			}
			return err
		},
	}
	if req.Revoke {
		p.Action = "database.revoke"
		p.Destructive = true
		p.Confirm = d.Spec.Name
		p.Warnings = append(p.Warnings, "A revoke only removes what was granted to the role itself: privileges it has through PUBLIC or another role stay. PostgreSQL grants CONNECT and TEMPORARY on every database to PUBLIC by default; revoke from public to close that.")
	}
	p.Add("Cluster", d.Namespace+"/"+d.Spec.ClusterRef.Name)
	p.Add("Database", d.Spec.Name+" (resource "+d.Name+")")
	if req.Schema != "" {
		p.Add("Schema", req.Schema)
	}
	if cl, err := getCluster(ctx, c, d.Namespace, d.Spec.ClusterRef.Name); err == nil {
		for _, r := range roles {
			if r != "public" && !roleDeclared(ctx, c, cl, r) {
				p.Warnings = append(p.Warnings, fmt.Sprintf("Role %s is not declared on the cluster; the operator reports an error until it exists.", r))
			}
		}
	}
	p.Warnings = append(p.Warnings, "Removing an entry later does not undo it in PostgreSQL; to take a grant back, revoke it.")
	return p, nil
}

func lowerAll(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = strings.ToLower(strings.TrimSpace(s))
	}
	return out
}
