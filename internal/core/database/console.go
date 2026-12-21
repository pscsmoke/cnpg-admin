package database

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/pgname"
	"github.com/pscsmoke/cnpg-admin/internal/core/support"
)

// ConsoleRole is the read-only role the query console logs in as.
const ConsoleRole = "cnpgadmin_readonly"

// CNPG 1.31 revokes CONNECT from PUBLIC on the databases it creates, so the
// console's role needs a grant on each. The same release added
// spec.permissions to Database, which is how the operator is asked for one;
// older releases reject the field and leave CONNECT to PUBLIC.

// needsConnectGrant says whether the operator is one that revokes CONNECT
// from PUBLIC; known is false when its version could not be found.
func needsConnectGrant(ctx context.Context, c client.Reader, namespace string) (needed, known bool) {
	var major, minor int
	op := support.FindOperator(ctx, c, namespace, time.Now())
	if n, _ := fmt.Sscanf(op.Version, "%d.%d", &major, &minor); n != 2 {
		return false, false
	}
	return major > 1 || major == 1 && minor >= 31, true
}

// hasConsole says whether the console's role is declared on the cluster.
func hasConsole(cl *cnpgv1.Cluster) bool {
	return cl.Spec.Managed != nil && slices.ContainsFunc(cl.Spec.Managed.Roles, func(r cnpgv1.RoleConfiguration) bool {
		return r.Name == ConsoleRole && r.Ensure != cnpgv1.EnsureAbsent
	})
}

// connectEntry finds what a Database declares about the console's CONNECT.
func connectEntry(d *cnpgv1.Database) (cnpgv1.UsageSpecType, bool) {
	if d.Spec.Permissions == nil {
		return "", false
	}
	for _, l := range [][]cnpgv1.UsageSpec{d.Spec.Permissions.Connect, d.Spec.Permissions.All} {
		for _, u := range l {
			if u.Name == ConsoleRole {
				if u.Type == "" {
					return cnpgv1.GrantUsageSpecType, true
				}
				return u.Type, true
			}
		}
	}
	return "", false
}

func grantConnect(d *cnpgv1.Database) {
	if d.Spec.Permissions == nil {
		d.Spec.Permissions = &cnpgv1.DatabasePermissionsSpec{}
	}
	d.Spec.Permissions.Connect = append(d.Spec.Permissions.Connect, cnpgv1.UsageSpec{Name: ConsoleRole, Type: cnpgv1.GrantUsageSpecType})
}

// AddConsoleGrants adds to a plan what lets the console's role connect to
// the cluster's databases, when the operator needs it: a CONNECT grant in
// each Database resource, and a Database resource for the application
// database when it has none. It returns how many databases it covers.
func AddConsoleGrants(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster, p *change.Plan) (int, error) {
	needed, known := needsConnectGrant(ctx, c, cl.Namespace)
	if !known {
		p.Warnings = append(p.Warnings, "Could not tell the operator's version. CNPG 1.31 and later let only granted roles connect to a database: if queries are refused, run \"cnpg-admin database grant DATABASE --privilege connect --role "+ConsoleRole+"\".")
		return 0, nil
	}
	if !needed {
		return 0, nil
	}
	items, err := list(ctx, c, ListOptions{Namespace: cl.Namespace, Cluster: cl.Name})
	if err != nil {
		return 0, err
	}
	var granted []string
	app, owner := appDatabase(cl)
	for i := range items {
		d := &items[i]
		if d.Spec.Name == app {
			app = ""
		}
		if d.Spec.Ensure == cnpgv1.EnsureAbsent || d.DeletionTimestamp != nil {
			continue
		}
		if t, ok := connectEntry(d); ok {
			if t == cnpgv1.RevokeUsageSpecType {
				p.Warnings = append(p.Warnings, fmt.Sprintf("Database %s revokes CONNECT from %s, so the console cannot query it; that is left as it is.", d.Name, ConsoleRole))
			}
			continue
		}
		after := d.DeepCopy()
		after.ManagedFields = nil
		grantConnect(after)
		p.Steps = append(p.Steps, change.Step{Verb: change.Patch, Kind: "Database", Object: after,
			Patch: client.MergeFromWithOptions(d, client.MergeFromWithOptimisticLock{}),
			Why:   "let " + ConsoleRole + " connect to " + d.Spec.Name})
		granted = append(granted, d.Spec.Name)
	}
	if app != "" {
		res, err := pgname.ResourceName(cl.Name, app)
		if err != nil {
			return 0, err
		}
		create, err := PlanCreate(ctx, c, CreateRequest{Namespace: cl.Namespace, Cluster: cl.Name, Name: app, Owner: owner, ResourceName: res})
		if err != nil {
			return 0, fmt.Errorf("declaring the application database %s, to grant CONNECT on it: %w", app, err)
		}
		d := create.Steps[0].Object.(*cnpgv1.Database)
		if _, ok := connectEntry(d); !ok {
			grantConnect(d)
		}
		p.Steps = append(p.Steps, change.Step{Verb: change.Create, Kind: "Database", Object: d,
			Why: "declare the existing database " + app + ", to let " + ConsoleRole + " connect to it"})
		p.Warnings = append(p.Warnings, fmt.Sprintf("Database %s gets a Database resource (%s), because CNPG grants privileges only through one. The database and its data stay as they are, also if the resource is deleted later.", app, res))
		granted = append(granted, app)
	}
	if len(granted) > 0 {
		p.Add("Connect to", strings.Join(granted, ", "))
	}
	return len(granted), nil
}

// appDatabase is the application database initdb made, and its owner; empty
// for clusters bootstrapped another way, which bring their own privileges.
func appDatabase(cl *cnpgv1.Cluster) (name, owner string) {
	name = "app"
	if b := cl.Spec.Bootstrap; b != nil {
		if b.InitDB == nil {
			if b.Recovery != nil || b.PgBaseBackup != nil {
				return "", ""
			}
		} else {
			if b.InitDB.Import != nil && b.InitDB.Import.Type == cnpgv1.MonolithSnapshotType {
				return "", ""
			}
			if b.InitDB.Database != "" {
				name = b.InitDB.Database
			}
			owner = b.InitDB.Owner
		}
	}
	if reserved[name] {
		return "", ""
	}
	if owner == "" {
		owner = name
	}
	return name, owner
}
