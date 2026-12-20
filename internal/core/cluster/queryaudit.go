package cluster

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// pgaudit settings in spec.postgresql.parameters. CNPG adds pgaudit to
// shared_preload_libraries and runs CREATE EXTENSION in every database when
// any pgaudit.* parameter is set, and undoes both when none is left.
const (
	PGAuditLog          = "pgaudit.log"
	PGAuditLogParameter = "pgaudit.log_parameter"
	PGAuditLogRelation  = "pgaudit.log_relation"
	PGAuditLogCatalog   = "pgaudit.log_catalog"
	pgauditPrefix       = "pgaudit."
)

// AuditClasses are the statement classes pgaudit.log takes.
var AuditClasses = []string{"read", "write", "function", "role", "ddl", "misc", "misc_set", "all", "none"}

// DefaultAuditClasses audit schema and privilege changes: low volume, and
// what most audits ask for first.
var DefaultAuditClasses = []string{"ddl", "role"}

// QueryAudit is a cluster's PostgreSQL-side statement auditing.
type QueryAudit struct {
	// Enabled is true when any pgaudit.* parameter is set, so CNPG loads
	// the extension.
	Enabled bool `json:"enabled"`
	// Classes is pgaudit.log as a list; empty means pgaudit logs nothing.
	Classes      []string `json:"classes"`
	LogParameter bool     `json:"logParameter"`
	LogRelation  bool     `json:"logRelation"`
	LogCatalog   bool     `json:"logCatalog"`
	// Parameters are every pgaudit.* parameter as set.
	Parameters map[string]string `json:"parameters"`
	// LogStatement is PostgreSQL's own log_statement, if set; it logs
	// statements without pgaudit's classes.
	LogStatement string `json:"logStatement,omitempty"`
	// Image is the PostgreSQL image, which must include pgaudit.
	Image string `json:"image,omitempty"`
}

// QueryAuditOf reads a cluster's audit settings.
func QueryAuditOf(cl *cnpgv1.Cluster) QueryAudit {
	params := cl.Spec.PostgresConfiguration.Parameters
	q := QueryAudit{Parameters: map[string]string{}, Classes: []string{}, LogCatalog: true, LogStatement: params["log_statement"], Image: cl.Spec.ImageName}
	for k, v := range params {
		if strings.HasPrefix(k, pgauditPrefix) {
			q.Parameters[k] = v
			q.Enabled = true
		}
	}
	if v, ok := q.Parameters[PGAuditLog]; ok {
		q.Classes = splitClasses(v)
		if len(q.Classes) == 1 && q.Classes[0] == "none" {
			q.Classes = []string{}
		}
	}
	q.LogParameter = boolParam(q.Parameters[PGAuditLogParameter], false)
	q.LogRelation = boolParam(q.Parameters[PGAuditLogRelation], false)
	q.LogCatalog = boolParam(q.Parameters[PGAuditLogCatalog], true)
	return q
}

// GetQueryAudit reads one cluster's audit settings.
func GetQueryAudit(ctx context.Context, c client.Reader, namespace, name string) (*QueryAudit, error) {
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &cl); err != nil {
		return nil, fmt.Errorf("reading cluster %s/%s: %w", namespace, name, err)
	}
	q := QueryAuditOf(&cl)
	return &q, nil
}

func splitClasses(v string) []string {
	var out []string
	for _, c := range strings.Split(v, ",") {
		if c = strings.ToLower(strings.TrimSpace(c)); c != "" {
			out = append(out, c)
		}
	}
	return out
}

// boolParam reads a PostgreSQL boolean the way PostgreSQL does.
func boolParam(v string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "on", "true", "yes", "1", "t", "y":
		return true
	case "off", "false", "no", "0", "f", "n":
		return false
	}
	return def
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// QueryAuditRequest turns statement auditing on or changes it (Off false),
// or turns it off.
type QueryAuditRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	Off       bool   `json:"off"`
	// Classes for pgaudit.log, such as ddl and role; "-x" excludes a class
	// from "all". Empty means DefaultAuditClasses.
	Classes []string `json:"classes"`
	// LogParameter logs bind parameter values with each statement.
	LogParameter bool `json:"logParameter"`
	// LogRelation logs one line per table a READ or WRITE statement touches.
	LogRelation bool `json:"logRelation"`
	// LogCatalog also audits statements that only touch pg_catalog, which
	// tools such as psql run a lot; off keeps the log quieter.
	LogCatalog bool `json:"logCatalog"`
}

// ValidateClasses checks pgaudit.log classes and returns them normalized.
func ValidateClasses(classes []string) ([]string, error) {
	var out []string
	for _, c := range classes {
		for _, one := range splitClasses(c) {
			name := strings.TrimPrefix(one, "-")
			if !slices.Contains(AuditClasses, name) {
				return nil, fmt.Errorf("unknown audit class %q; use %s, with - in front to exclude one from all", one, strings.Join(AuditClasses, ", "))
			}
			if !slices.Contains(out, one) {
				out = append(out, one)
			}
		}
	}
	if len(out) == 0 {
		out = slices.Clone(DefaultAuditClasses)
	}
	if slices.Contains(out, "none") && len(out) > 1 {
		return nil, fmt.Errorf("audit class none cannot be combined with others")
	}
	return out, nil
}

// PlanQueryAudit plans a change to the cluster's pgaudit parameters.
func PlanQueryAudit(ctx context.Context, c client.Reader, req QueryAuditRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	cur := QueryAuditOf(cl)
	want := map[string]*string{} // nil removes the key
	if req.Off {
		if !cur.Enabled {
			return nil, fmt.Errorf("query audit is already off on cluster %s (no pgaudit.* parameter is set)", cl.Name)
		}
		for k := range cur.Parameters {
			want[k] = nil
		}
	} else {
		classes, err := ValidateClasses(req.Classes)
		if err != nil {
			return nil, err
		}
		set := func(k, v string) { want[k] = &v }
		set(PGAuditLog, strings.Join(classes, ", "))
		set(PGAuditLogParameter, onOff(req.LogParameter))
		set(PGAuditLogRelation, onOff(req.LogRelation))
		set(PGAuditLogCatalog, onOff(req.LogCatalog))
	}

	var ops []jsonPatchOp
	var changes []string
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	params := cl.Spec.PostgresConfiguration.Parameters
	after := cl.DeepCopy()
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil
	if after.Spec.PostgresConfiguration.Parameters == nil {
		after.Spec.PostgresConfiguration.Parameters = map[string]string{}
	}
	for _, k := range keys {
		old, had := params[k]
		v := want[k]
		path := "/spec/postgresql/parameters/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(k)
		switch {
		case v == nil && had:
			ops = append(ops, jsonPatchOp{Op: "test", Path: path, Value: old}, jsonPatchOp{Op: "remove", Path: path})
			changes = append(changes, fmt.Sprintf("remove %s (was %q)", k, old))
			delete(after.Spec.PostgresConfiguration.Parameters, k)
		case v != nil && had && old != *v:
			ops = append(ops, jsonPatchOp{Op: "test", Path: path, Value: old}, jsonPatchOp{Op: "replace", Path: path, Value: *v})
			changes = append(changes, fmt.Sprintf("%s: %q → %q", k, old, *v))
			after.Spec.PostgresConfiguration.Parameters[k] = *v
		case v != nil && !had:
			ops = append(ops, jsonPatchOp{Op: "add", Path: path, Value: *v})
			changes = append(changes, fmt.Sprintf("set %s = %q", k, *v))
			after.Spec.PostgresConfiguration.Parameters[k] = *v
		}
	}
	if len(ops) == 0 {
		return nil, fmt.Errorf("cluster %s already audits exactly this; nothing to change", cl.Name)
	}
	var patch client.Patch
	if params == nil {
		// No parameters map yet: a JSON patch cannot add below a missing
		// parent, so merge in just the new keys.
		add := map[string]string{}
		for k, v := range want {
			if v != nil {
				add[k] = *v
			}
		}
		b, err := json.Marshal(map[string]any{"spec": map[string]any{"postgresql": map[string]any{"parameters": add}}})
		if err != nil {
			return nil, err
		}
		patch = client.RawPatch(types.MergePatchType, b)
	} else if patch, err = jsonPatch(ops...); err != nil {
		return nil, err
	}

	restart := req.Off || !cur.Enabled
	title := "Change query audit on cluster " + cl.Name
	switch {
	case req.Off:
		title = "Turn off query audit (pgaudit) on cluster " + cl.Name
	case !cur.Enabled:
		title = "Turn on query audit (pgaudit) on cluster " + cl.Name
	}
	p := &change.Plan{
		Action: "cluster.query-audit",
		Target: change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:  title,
		Steps: []change.Step{{
			Verb: change.Patch, Kind: "Cluster", Object: after, Patch: patch,
			Why: "set the pgaudit.* parameters in spec.postgresql.parameters: " + strings.Join(changes, "; "),
		}},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	if req.Off {
		p.Add("Audit", "off: CNPG drops the pgaudit extension and unloads it")
	} else {
		qa := QueryAuditOf(after)
		p.Add("Classes", strings.Join(qa.Classes, ", "))
		p.Add("Parameters", "log_parameter "+onOff(qa.LogParameter)+", log_relation "+onOff(qa.LogRelation)+", log_catalog "+onOff(qa.LogCatalog))
	}
	if cur.LogStatement != "" && cur.LogStatement != "none" {
		p.Add("log_statement", cur.LogStatement+" (unchanged; PostgreSQL logs these statements too, without audit classes)")
	}
	if restart {
		p.Confirm = cl.Name
		verb := "loads"
		if req.Off {
			verb = "unloads"
		}
		how := "the operator restarts the replicas, then the primary"
		switch {
		case cl.Spec.PrimaryUpdateStrategy == cnpgv1.PrimaryUpdateStrategySupervised:
			how = "the operator restarts the replicas, then waits for you to switch over or restart the primary (primaryUpdateStrategy is supervised)"
		case cl.Spec.PrimaryUpdateMethod == cnpgv1.PrimaryUpdateMethodSwitchover:
			how = "the operator restarts the replicas, then switches over to one and restarts the former primary"
		default:
			how += " in place"
		}
		p.Add("Restart", "yes: "+how)
		p.Warnings = append(p.Warnings, fmt.Sprintf("Changing shared_preload_libraries needs a PostgreSQL restart. CNPG %s pgaudit and %s, so clients reconnect at least once.", verb, how))
	}
	if !req.Off {
		if !cur.Enabled {
			p.Warnings = append(p.Warnings, "The PostgreSQL image must include the pgaudit extension. CNPG's standard images do; minimal images do not, and instances cannot start without it.")
			if strings.Contains(strings.ToLower(cl.Spec.ImageName), "minimal") {
				p.Warnings = append(p.Warnings, fmt.Sprintf("This cluster's image %s looks like a minimal image, which does not ship pgaudit. Switch to a standard image first.", cl.Spec.ImageName))
			}
		}
		classes := QueryAuditOf(after).Classes
		if slices.Contains(classes, "read") || slices.Contains(classes, "all") {
			p.Warnings = append(p.Warnings, "Auditing READ (or ALL) logs every SELECT: log volume and disk use can grow a lot on a busy database.")
		}
		p.Warnings = append(p.Warnings, "Audit lines hold statement text as written, which can include literal values such as passwords in CREATE or ALTER ROLE. Limit who can read pod logs.")
		if req.LogParameter {
			p.Warnings = append(p.Warnings, "log_parameter writes bind parameter values to the log too.")
		}
		p.Warnings = append(p.Warnings, "Audit lines go to the instances' logs (stdout). Ship pod logs to your log store to keep them; cnpg-admin reads only what the pods still have.")
	}
	return p, nil
}
