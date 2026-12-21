package cluster

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// Resources are CPU and memory quantities, such as "500m" and "2Gi". Empty
// means not set.
type Resources struct {
	CPU    string `json:"cpu,omitempty"`
	Memory string `json:"memory,omitempty"`
}

// Config is the part of a cluster's spec that config editing changes, as
// it is now, for interfaces to fill in their forms.
type Config struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	// MajorVersion is the PostgreSQL major version the data directory runs,
	// 0 when the operator has not reported it yet.
	MajorVersion int `json:"majorVersion,omitempty"`
	Instances    int `json:"instances"`
	// Parameters are spec.postgresql.parameters, the values set on top of
	// the operator's defaults.
	Parameters     map[string]string `json:"parameters"`
	Requests       Resources         `json:"requests"`
	Limits         Resources         `json:"limits"`
	StorageSize    string            `json:"storageSize,omitempty"`
	StorageClass   string            `json:"storageClass,omitempty"`
	WALStorageSize string            `json:"walStorageSize,omitempty"`
	// PrimaryUpdateStrategy and PrimaryUpdateMethod say what happens to the
	// primary when a change needs a restart.
	PrimaryUpdateStrategy string `json:"primaryUpdateStrategy"`
	PrimaryUpdateMethod   string `json:"primaryUpdateMethod"`
	// ResourcesUpdateStrategy says how CPU and memory changes reach the
	// pods: recreate (default, rolling update) or inPlace (CNPG 1.31+,
	// Kubernetes 1.33+).
	ResourcesUpdateStrategy string `json:"resourcesUpdateStrategy"`
	// Sync says in words what a commit waits for (synchronous replication).
	Sync string `json:"sync,omitempty"`
	// Catalog lists the parameters this major version knows, with whether
	// a change needs a restart, so forms can say so as you type.
	Catalog []ParameterInfo `json:"catalog,omitempty"`
}

// ParameterInfo says how a PostgreSQL parameter can be changed.
type ParameterInfo struct {
	Name string `json:"name"`
	// Restart is true when PostgreSQL only reads it at start.
	Restart bool `json:"restart,omitempty"`
	// Managed is set when the operator owns it and refuses changes.
	Managed string `json:"managed,omitempty"`
}

// managedParameters are the parameters CloudNativePG sets itself and its
// webhook refuses in spec.postgresql.parameters (FixedConfigurationParameters
// in pkg/postgres/configuration.go), with where to change them instead.
var managedParameters = map[string]string{
	"allow_system_table_mods": "", "archive_mode": "set by the operator from the backup and replica settings",
	"bonjour": "", "bonjour_name": "", "cluster_name": "", "config_file": "", "data_directory": "",
	"data_sync_retry": "", "event_source": "", "external_pid_file": "", "hba_file": "use spec.postgresql.pg_hba",
	"hot_standby": "", "ident_file": "use spec.postgresql.pg_ident", "jit_provider": "", "listen_addresses": "",
	"logging_collector": "", "port": "", "primary_conninfo": "", "primary_slot_name": "",
	"recovery_target": "", "recovery_target_action": "", "recovery_target_inclusive": "", "recovery_target_lsn": "",
	"recovery_target_name": "", "recovery_target_time": "", "recovery_target_timeline": "", "recovery_target_xid": "",
	"restore_command": "", "shared_preload_libraries": "use spec.postgresql.shared_preload_libraries or an extension",
	"temp_tablespaces": "use spec.tablespaces (temporary: true)", "unix_socket_directories": "", "unix_socket_group": "",
	"unix_socket_permissions": "", "archive_cleanup_command": "", "archive_command": "set by the operator for WAL archiving",
	"log_destination": "", "log_directory": "", "log_file_mode": "", "log_filename": "", "log_rotation_age": "",
	"log_rotation_size": "", "log_truncate_on_rotation": "", "pg_failover_slots.primary_dsn": "",
	"pg_failover_slots.standby_slot_names": "", "promote_trigger_file": "", "recovery_end_command": "",
	"recovery_min_apply_delay": "use spec.replica.minApplyDelay", "restart_after_crash": "", "ssl": "",
	"ssl_ca_file": "use spec.certificates", "ssl_cert_file": "use spec.certificates", "ssl_crl_file": "",
	"ssl_dh_params_file": "", "ssl_key_file": "use spec.certificates", "ssl_passphrase_command": "",
	"ssl_passphrase_command_supports_reload": "", "ssl_prefer_server_ciphers": "", "stats_temp_directory": "",
	"synchronous_standby_names": "use spec.postgresql.synchronous", "synchronized_standby_slots": "",
	"syslog_facility": "", "syslog_ident": "", "syslog_sequence_numbers": "", "syslog_split_messages": "",
}

// hotStandbyParameters must be at least as high on a replica as on the
// primary, so the operator restarts the primary first when one goes down.
var hotStandbyParameters = []string{"max_connections", "max_locks_per_transaction", "max_prepared_transactions", "max_wal_senders", "max_worker_processes"}

type pgParam struct{ exists, restart uint16 }

func versionBit(major int) uint16 {
	if major < 13 || major > 13+15 {
		return 0
	}
	return 1 << (major - 13)
}

// paramKnown says whether PostgreSQL major knows the parameter (any version
// when major is 0). Names with a dot belong to extensions and are accepted.
func paramKnown(name string, major int) bool {
	if strings.Contains(name, ".") {
		return true
	}
	p, ok := pgParams[name]
	if !ok {
		return false
	}
	if b := versionBit(major); b != 0 {
		return p.exists&b != 0
	}
	return true
}

// RestartNeeded says whether changing the parameter needs PostgreSQL to
// restart in major (in any known version when major is 0 or unknown).
func RestartNeeded(name string, major int) bool {
	p, ok := pgParams[name]
	if !ok {
		return false
	}
	if b := versionBit(major); b != 0 && p.exists&b != 0 {
		return p.restart&b != 0
	}
	return p.restart != 0
}

// Catalog lists the parameters a major version knows (every version's when
// major is 0), sorted by name.
func Catalog(major int) []ParameterInfo {
	out := make([]ParameterInfo, 0, len(pgParams))
	for name := range pgParams {
		if !paramKnown(name, major) {
			continue
		}
		info := ParameterInfo{Name: name, Restart: RestartNeeded(name, major)}
		if why, ok := managedParameters[name]; ok {
			info.Managed = managedText(why)
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func managedText(why string) string {
	if why == "" {
		return "managed by the operator"
	}
	return "managed by the operator; " + why
}

func majorVersion(cl *cnpgv1.Cluster) int {
	if i := cl.Status.PGDataImageInfo; i != nil {
		return i.MajorVersion
	}
	return 0
}

// GetConfig reads the editable configuration of a cluster.
func GetConfig(ctx context.Context, c client.Reader, namespace, name string) (*Config, error) {
	cl, err := getCluster(ctx, c, namespace, name)
	if err != nil {
		return nil, err
	}
	return describeConfig(cl), nil
}

func describeConfig(cl *cnpgv1.Cluster) *Config {
	s := cl.Spec
	major := majorVersion(cl)
	cfg := &Config{
		Namespace: cl.Namespace, Cluster: cl.Name, MajorVersion: major, Instances: s.Instances,
		Parameters:            map[string]string{},
		Requests:              resourcesOf(s.Resources.Requests),
		Limits:                resourcesOf(s.Resources.Limits),
		StorageSize:           s.StorageConfiguration.Size,
		PrimaryUpdateStrategy: string(s.PrimaryUpdateStrategy),
		PrimaryUpdateMethod:   string(s.PrimaryUpdateMethod),
		Catalog:               Catalog(major),
		Sync:                  syncWords(s.PostgresConfiguration.Synchronous, s.MinSyncReplicas, s.MaxSyncReplicas, s.Instances),
	}
	for k, v := range s.PostgresConfiguration.Parameters {
		cfg.Parameters[k] = v
	}
	if sc := s.StorageConfiguration.StorageClass; sc != nil {
		cfg.StorageClass = *sc
	}
	if s.WalStorage != nil {
		cfg.WALStorageSize = s.WalStorage.Size
	}
	if cfg.PrimaryUpdateStrategy == "" {
		cfg.PrimaryUpdateStrategy = string(cnpgv1.PrimaryUpdateStrategyUnsupervised)
	}
	if cfg.PrimaryUpdateMethod == "" {
		cfg.PrimaryUpdateMethod = string(cnpgv1.PrimaryUpdateMethodRestart)
	}
	cfg.ResourcesUpdateStrategy = string(s.ResourcesUpdateStrategy)
	if cfg.ResourcesUpdateStrategy == "" {
		cfg.ResourcesUpdateStrategy = string(cnpgv1.ResourcesUpdateStrategyRecreate)
	}
	return cfg
}

func resourcesOf(l corev1.ResourceList) Resources {
	var r Resources
	if q, ok := l[corev1.ResourceCPU]; ok {
		r.CPU = q.String()
	}
	if q, ok := l[corev1.ResourceMemory]; ok {
		r.Memory = q.String()
	}
	return r
}

// ResourceEdit changes CPU and memory. A nil field is kept; a pointer to ""
// removes the value.
type ResourceEdit struct {
	CPU    *string `json:"cpu,omitempty"`
	Memory *string `json:"memory,omitempty"`
}

// ConfigRequest is an edit of a cluster's configuration. Fields left empty
// are kept as they are.
type ConfigRequest struct {
	Namespace string `json:"-"`
	Cluster   string `json:"-"`
	// Set sets PostgreSQL parameters (spec.postgresql.parameters).
	Set map[string]string `json:"set,omitempty"`
	// Unset removes parameters, so the operator's default applies again.
	Unset []string `json:"unset,omitempty"`
	// AllowUnknown accepts parameter names this PostgreSQL version does not
	// know. An unknown name stops PostgreSQL from starting at its next
	// restart, so this is only for names the tables here lack.
	AllowUnknown   bool         `json:"allowUnknown,omitempty"`
	Requests       ResourceEdit `json:"requests,omitempty"`
	Limits         ResourceEdit `json:"limits,omitempty"`
	StorageSize    string       `json:"storageSize,omitempty"`
	WALStorageSize string       `json:"walStorageSize,omitempty"`
	// ResourcesUpdateStrategy sets how CPU and memory changes reach the
	// pods: recreate or inPlace. Empty keeps it.
	ResourcesUpdateStrategy string `json:"resourcesUpdateStrategy,omitempty"`
}

var paramName = regexp.MustCompile(`^[a-z_][a-z0-9_]*(\.[a-z_][a-z0-9_]*)*$`)

// PlanConfig plans an edit of PostgreSQL parameters, CPU and memory, and
// volume sizes. The plan carries a diff of every field, each marked with
// what it takes to apply (reload, restart, rolling update, volume resize),
// and asks for the cluster name to be typed before it is applied.
func PlanConfig(ctx context.Context, c client.Reader, req ConfigRequest) (*change.Plan, error) {
	cl, err := getCluster(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	major := majorVersion(cl)
	after := cl.DeepCopy()
	after.Status = cnpgv1.ClusterStatus{}
	after.ManagedFields = nil
	var (
		diff     []change.FieldChange
		ops      []jsonPatchOp
		warnings []string
	)

	// PostgreSQL parameters.
	pdiff, params, err := planParameters(cl.Spec.PostgresConfiguration.Parameters, req, major)
	if err != nil {
		return nil, err
	}
	if len(pdiff) > 0 {
		diff = append(diff, pdiff...)
		after.Spec.PostgresConfiguration.Parameters = params
		switch {
		case cl.Spec.PostgresConfiguration.Parameters != nil:
			// Refuse if anyone changed the parameters since they were read.
			ops = append(ops,
				jsonPatchOp{Op: "test", Path: "/spec/postgresql/parameters", Value: cl.Spec.PostgresConfiguration.Parameters},
				jsonPatchOp{Op: "replace", Path: "/spec/postgresql/parameters", Value: params})
		case reflect.ValueOf(cl.Spec.PostgresConfiguration).IsZero():
			ops = append(ops, jsonPatchOp{Op: "add", Path: "/spec/postgresql", Value: map[string]any{"parameters": params}})
		default:
			ops = append(ops, jsonPatchOp{Op: "add", Path: "/spec/postgresql/parameters", Value: params})
		}
	}

	// How CPU and memory changes reach the pods.
	resStrategy := cl.Spec.ResourcesUpdateStrategy
	if s := req.ResourcesUpdateStrategy; s != "" {
		if s != string(cnpgv1.ResourcesUpdateStrategyRecreate) && s != string(cnpgv1.ResourcesUpdateStrategyInPlace) {
			return nil, fmt.Errorf("resources update strategy must be recreate or inPlace, not %q", s)
		}
		cur := orDefault(string(cl.Spec.ResourcesUpdateStrategy), string(cnpgv1.ResourcesUpdateStrategyRecreate))
		if s != cur {
			resStrategy = cnpgv1.ResourcesUpdateStrategy(s)
			after.Spec.ResourcesUpdateStrategy = resStrategy
			d := change.FieldChange{Field: "resourcesUpdateStrategy", To: s, Note: "applies to later CPU and memory changes"}
			if cl.Spec.ResourcesUpdateStrategy != "" {
				d.From = cur
				ops = append(ops,
					jsonPatchOp{Op: "test", Path: "/spec/resourcesUpdateStrategy", Value: cur},
					jsonPatchOp{Op: "replace", Path: "/spec/resourcesUpdateStrategy", Value: s})
			} else {
				ops = append(ops, jsonPatchOp{Op: "add", Path: "/spec/resourcesUpdateStrategy", Value: s})
			}
			diff = append(diff, d)
			if resStrategy == cnpgv1.ResourcesUpdateStrategyInPlace {
				warnings = append(warnings, "inPlace needs Kubernetes 1.33 or later (in-place pod resize); on older clusters the API server or operator refuses it. A node that cannot fit the new size still gets its pod recreated.")
			}
		}
	}

	// CPU and memory.
	rdiff, res, err := planResources(cl.Spec.Resources, req)
	if err != nil {
		return nil, err
	}
	if resStrategy == cnpgv1.ResourcesUpdateStrategyInPlace {
		for i := range rdiff {
			rdiff[i].Effect = change.InPlace
		}
	}
	if len(rdiff) > 0 {
		diff = append(diff, rdiff...)
		after.Spec.Resources = res
		ops = append(ops, resourceOps(cl.Spec.Resources, res)...)
	}

	// Volumes.
	if req.StorageSize != "" {
		d, err := planVolume("storage.size", cl.Spec.StorageConfiguration.Size, req.StorageSize, "the data volume is defined by storage.pvcTemplate; edit its size there")
		if err != nil {
			return nil, err
		}
		if d != nil {
			diff = append(diff, *d)
			after.Spec.StorageConfiguration.Size = req.StorageSize
			ops = append(ops,
				jsonPatchOp{Op: "test", Path: "/spec/storage/size", Value: cl.Spec.StorageConfiguration.Size},
				jsonPatchOp{Op: "replace", Path: "/spec/storage/size", Value: req.StorageSize})
			warnings = append(warnings, volumeWarnings(ctx, c, cl, cl.Spec.StorageConfiguration, "data")...)
		}
	}
	if req.WALStorageSize != "" {
		if cl.Spec.WalStorage == nil {
			return nil, fmt.Errorf("cluster %s has no separate WAL volume (spec.walStorage); adding one is not supported here", cl.Name)
		}
		d, err := planVolume("walStorage.size", cl.Spec.WalStorage.Size, req.WALStorageSize, "the WAL volume is defined by walStorage.pvcTemplate; edit its size there")
		if err != nil {
			return nil, err
		}
		if d != nil {
			diff = append(diff, *d)
			after.Spec.WalStorage.Size = req.WALStorageSize
			ops = append(ops,
				jsonPatchOp{Op: "test", Path: "/spec/walStorage/size", Value: cl.Spec.WalStorage.Size},
				jsonPatchOp{Op: "replace", Path: "/spec/walStorage/size", Value: req.WALStorageSize})
			warnings = append(warnings, volumeWarnings(ctx, c, cl, *cl.Spec.WalStorage, "WAL")...)
		}
	}

	if len(diff) == 0 {
		return nil, fmt.Errorf("nothing to change: the values given are what cluster %s already has", cl.Name)
	}
	patch, err := jsonPatch(ops...)
	if err != nil {
		return nil, err
	}

	effects := map[change.Effect]bool{}
	for _, d := range diff {
		effects[d.Effect] = true
	}
	restarts := effects[change.Restart] || effects[change.Rolling]
	var fields []string
	for _, d := range diff {
		fields = append(fields, d.Field)
	}
	p := &change.Plan{
		Action:  "cluster.config",
		Target:  change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:   fmt.Sprintf("Change the configuration of cluster %s", cl.Name),
		Confirm: cl.Name,
		Diff:    diff,
		Steps: []change.Step{{
			Verb: change.Patch, Kind: "Cluster", Object: after, Patch: patch,
			Why: "set " + strings.Join(fields, ", ") + "; refused if any of them changed since they were read",
		}},
		Manifests: []any{after},
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	if major > 0 {
		p.Add("PostgreSQL", fmt.Sprint(major))
	}
	p.Add("Takes effect", takesEffect(cl, effects))

	strategy, method := describeConfig(cl).PrimaryUpdateStrategy, describeConfig(cl).PrimaryUpdateMethod
	if restarts {
		p.Add("Primary", fmt.Sprintf("%s (primaryUpdateStrategy %s, primaryUpdateMethod %s)", primaryWords(strategy, method), strategy, method))
		w := fmt.Sprintf("Every instance restarts, one at a time, replicas first. Then the primary %s", primaryAction(method))
		if strategy == string(cnpgv1.PrimaryUpdateStrategySupervised) {
			w = "Every replica restarts, one at a time. primaryUpdateStrategy is supervised, so the operator then waits: finish with a switchover (cnpg-admin cluster switchover) or by restarting the primary."
		}
		warnings = append(warnings, w)
		if cl.Spec.Instances == 1 {
			warnings = append(warnings, "The cluster has one instance, so the database is down while it restarts.")
		}
	}
	for _, d := range pdiff {
		if d.Effect == change.Restart && slices.Contains(hotStandbyParameters, paramOf(d.Field)) && lower(d.From, d.To) {
			warnings = append(warnings, fmt.Sprintf("Lowering %s: replicas need it at least as high as the primary, so the operator restarts the primary first.", paramOf(d.Field)))
		}
	}
	if cl.Status.Phase != cnpgv1.PhaseHealthy && cl.Status.Phase != "" {
		warnings = append(warnings, fmt.Sprintf("The cluster is not healthy right now (%q).", cl.Status.Phase))
	}
	p.Warnings = append(p.Warnings, warnings...)
	if resStrategy != cl.Spec.ResourcesUpdateStrategy {
		p.Explain = func(err error) error {
			if strings.Contains(err.Error(), `unknown field "spec.resourcesUpdateStrategy"`) {
				return fmt.Errorf("this CNPG version does not support resourcesUpdateStrategy (in-place resize needs CNPG 1.31 or later): %w", err)
			}
			return err
		}
	}
	return p, nil
}

func paramOf(field string) string { return strings.TrimPrefix(field, "postgresql.parameters.") }

func primaryWords(strategy, method string) string {
	switch {
	case strategy == string(cnpgv1.PrimaryUpdateStrategySupervised):
		return "waits for you"
	case method == string(cnpgv1.PrimaryUpdateMethodSwitchover):
		return "switched over automatically"
	}
	return "restarted in place automatically"
}

func primaryAction(method string) string {
	if method == string(cnpgv1.PrimaryUpdateMethodSwitchover) {
		return "is switched over to an updated replica (primaryUpdateMethod switchover): writes pause for a few seconds."
	}
	return "restarts in place (primaryUpdateMethod restart): writes stop until it is back."
}

func takesEffect(cl *cnpgv1.Cluster, effects map[change.Effect]bool) string {
	var parts []string
	switch {
	case effects[change.Restart] && effects[change.Rolling]:
		parts = append(parts, fmt.Sprintf("rolling update of all %d instance(s), which also applies the restart", cl.Spec.Instances))
	case effects[change.Restart]:
		parts = append(parts, fmt.Sprintf("restart of all %d instance(s)", cl.Spec.Instances))
	case effects[change.Rolling]:
		parts = append(parts, fmt.Sprintf("rolling update of all %d instance(s)", cl.Spec.Instances))
	case effects[change.Reload]:
		parts = append(parts, "configuration reload, no restart")
	}
	if effects[change.InPlace] {
		parts = append(parts, "CPU and memory resized on the running pods (a pod is recreated only if its node cannot resize it)")
	}
	if effects[change.Resize] {
		parts = append(parts, "volumes grow online")
	}
	return strings.Join(parts, "; ")
}

func planParameters(cur map[string]string, req ConfigRequest, major int) ([]change.FieldChange, map[string]string, error) {
	next := make(map[string]string, len(cur)+len(req.Set))
	for k, v := range cur {
		next[k] = v
	}
	check := func(name string) error {
		if !paramName.MatchString(name) {
			return fmt.Errorf("%q is not a PostgreSQL parameter name (lowercase letters, digits and _; extensions use prefix.name)", name)
		}
		if why, ok := managedParameters[name]; ok {
			return fmt.Errorf("%s is %s and cannot be set in spec.postgresql.parameters", name, managedText(why))
		}
		return nil
	}
	var diff []change.FieldChange
	names := make([]string, 0, len(req.Set))
	for k := range req.Set {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		v := req.Set[k]
		if slices.Contains(req.Unset, k) {
			return nil, nil, fmt.Errorf("%s is both set and unset", k)
		}
		if err := check(k); err != nil {
			return nil, nil, err
		}
		if !req.AllowUnknown && !paramKnown(k, major) {
			ver := "any supported PostgreSQL version"
			if major > 0 {
				ver = fmt.Sprintf("PostgreSQL %d", major)
			}
			return nil, nil, fmt.Errorf("%s is not a parameter of %s; PostgreSQL refuses to start with an unknown parameter, so check the name (pass allow-unknown only if you are sure)", k, ver)
		}
		if v == "" {
			return nil, nil, fmt.Errorf("give %s a value, or unset it to go back to the default", k)
		}
		old, had := cur[k]
		if had && old == v {
			continue
		}
		diff = append(diff, change.FieldChange{Field: "postgresql.parameters." + k, From: old, To: v, Effect: paramEffect(k, major)})
		next[k] = v
	}
	unset := slices.Clone(req.Unset)
	sort.Strings(unset)
	for _, k := range slices.Compact(unset) {
		old, had := cur[k]
		if !had {
			return nil, nil, fmt.Errorf("%s is not set on this cluster, so there is nothing to unset", k)
		}
		diff = append(diff, change.FieldChange{Field: "postgresql.parameters." + k, From: old, Removed: true, Effect: paramEffect(k, major), Note: "back to the operator's or PostgreSQL's default"})
		delete(next, k)
	}
	return diff, next, nil
}

func paramEffect(name string, major int) change.Effect {
	if RestartNeeded(name, major) {
		return change.Restart
	}
	return change.Reload
}

// lower says whether to is a smaller number than from; values that are
// not plain integers are not compared.
func lower(from, to string) bool {
	var a, b int64
	if _, err := fmt.Sscan(from, &a); err != nil {
		return false
	}
	if _, err := fmt.Sscan(to, &b); err != nil {
		return false
	}
	return b < a
}

func planResources(cur corev1.ResourceRequirements, req ConfigRequest) ([]change.FieldChange, corev1.ResourceRequirements, error) {
	next := *cur.DeepCopy()
	var diff []change.FieldChange
	edit := func(group string, list *corev1.ResourceList, name corev1.ResourceName, v *string) error {
		if v == nil {
			return nil
		}
		field := "resources." + group + "." + string(name)
		old, had := (*list)[name]
		if *v == "" {
			if !had {
				return nil
			}
			delete(*list, name)
			diff = append(diff, change.FieldChange{Field: field, From: old.String(), Removed: true, Effect: change.Rolling})
			return nil
		}
		q, err := resource.ParseQuantity(*v)
		if err != nil {
			return fmt.Errorf("%s: %q is not a quantity such as 500m, 2 or 4Gi", field, *v)
		}
		if q.Sign() <= 0 {
			return fmt.Errorf("%s must be more than zero", field)
		}
		if had && old.Cmp(q) == 0 {
			return nil
		}
		if *list == nil {
			*list = corev1.ResourceList{}
		}
		(*list)[name] = q
		d := change.FieldChange{Field: field, To: q.String(), Effect: change.Rolling}
		if had {
			d.From = old.String()
		}
		diff = append(diff, d)
		return nil
	}
	for _, e := range []struct {
		group string
		list  *corev1.ResourceList
		name  corev1.ResourceName
		v     *string
	}{
		{"requests", &next.Requests, corev1.ResourceCPU, req.Requests.CPU},
		{"requests", &next.Requests, corev1.ResourceMemory, req.Requests.Memory},
		{"limits", &next.Limits, corev1.ResourceCPU, req.Limits.CPU},
		{"limits", &next.Limits, corev1.ResourceMemory, req.Limits.Memory},
	} {
		if err := edit(e.group, e.list, e.name, e.v); err != nil {
			return nil, cur, err
		}
	}
	for _, n := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		r, okR := next.Requests[n]
		l, okL := next.Limits[n]
		if okR && okL && r.Cmp(l) > 0 {
			return nil, cur, fmt.Errorf("the %s request (%s) is above its limit (%s)", n, r.String(), l.String())
		}
	}
	if len(next.Requests) == 0 {
		next.Requests = nil
	}
	if len(next.Limits) == 0 {
		next.Limits = nil
	}
	return diff, next, nil
}

// resourceOps patches only the quantities that change. The Cluster is a
// custom resource, so quantities are stored as written ("1024Mi", 1) and a
// test of the whole object against the parsed values would fail.
func resourceOps(cur, next corev1.ResourceRequirements) []jsonPatchOp {
	if reflect.ValueOf(cur).IsZero() {
		return []jsonPatchOp{{Op: "add", Path: "/spec/resources", Value: next}}
	}
	var ops []jsonPatchOp
	for _, g := range []struct {
		name      string
		cur, next corev1.ResourceList
	}{{"requests", cur.Requests, next.Requests}, {"limits", cur.Limits, next.Limits}} {
		base := "/spec/resources/" + g.name
		if len(g.cur) == 0 {
			if len(g.next) > 0 {
				ops = append(ops, jsonPatchOp{Op: "add", Path: base, Value: g.next})
			}
			continue
		}
		for _, n := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
			o, had := g.cur[n]
			q, has := g.next[n]
			switch {
			case has && (!had || o.Cmp(q) != 0):
				ops = append(ops, jsonPatchOp{Op: "add", Path: base + "/" + string(n), Value: q.String()})
			case had && !has:
				ops = append(ops, jsonPatchOp{Op: "remove", Path: base + "/" + string(n)})
			}
		}
	}
	return ops
}

func planVolume(field, cur, want, noSize string) (*change.FieldChange, error) {
	q, err := resource.ParseQuantity(want)
	if err != nil {
		return nil, fmt.Errorf("%s: %q is not a size such as 20Gi", field, want)
	}
	if cur == "" {
		return nil, fmt.Errorf("%s", noSize)
	}
	old, err := resource.ParseQuantity(cur)
	if err != nil {
		return nil, fmt.Errorf("%s: cannot read the current size %q: %w", field, cur, err)
	}
	switch q.Cmp(old) {
	case 0:
		return nil, nil
	case -1:
		return nil, fmt.Errorf("%s cannot shrink from %s to %s: Kubernetes volumes only grow", field, cur, want)
	}
	return &change.FieldChange{Field: field, From: cur, To: want, Effect: change.Resize}, nil
}

// volumeWarnings says when a volume may not grow by itself: the storage
// class does not allow expansion, or the operator may not resize volumes
// in use. Failing to read the storage class is not an error.
func volumeWarnings(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster, s cnpgv1.StorageConfiguration, what string) []string {
	var out []string
	if s.ResizeInUseVolumes != nil && !*s.ResizeInUseVolumes {
		out = append(out, fmt.Sprintf("resizeInUseVolumes is off for the %s volumes, so the operator does not resize them while pods use them; plan for the pods to be recreated.", what))
	}
	class := ""
	if s.StorageClass != nil {
		class = *s.StorageClass
	} else if t := s.PersistentVolumeClaimTemplate; t != nil && t.StorageClassName != nil {
		class = *t.StorageClassName
	}
	if class == "" {
		var pvc corev1.PersistentVolumeClaim
		if cl.Status.CurrentPrimary != "" && c.Get(ctx, types.NamespacedName{Namespace: cl.Namespace, Name: cl.Status.CurrentPrimary}, &pvc) == nil && pvc.Spec.StorageClassName != nil {
			class = *pvc.Spec.StorageClassName
		}
	}
	if class == "" {
		return append(out, fmt.Sprintf("Could not tell the storage class of the %s volumes; it must allow volume expansion (allowVolumeExpansion: true) or the resize stays pending.", what))
	}
	var sc storagev1.StorageClass
	if err := c.Get(ctx, types.NamespacedName{Name: class}, &sc); err != nil {
		return append(out, fmt.Sprintf("Could not read storage class %s (%v); it must allow volume expansion or the resize stays pending.", class, shortErr(err)))
	}
	if sc.AllowVolumeExpansion == nil || !*sc.AllowVolumeExpansion {
		out = append(out, fmt.Sprintf("Storage class %s does not allow volume expansion, so the %s volumes will not grow; the PVCs stay at their old size.", class, what))
	}
	return out
}

func shortErr(err error) string {
	s := err.Error()
	if i := strings.Index(s, ":"); i > 0 && i < 60 {
		return s[:i]
	}
	return s
}

// MarshalJSON keeps ResourceEdit's "" (remove) distinct from absent (keep).
func (r ResourceEdit) MarshalJSON() ([]byte, error) {
	m := map[string]string{}
	if r.CPU != nil {
		m["cpu"] = *r.CPU
	}
	if r.Memory != nil {
		m["memory"] = *r.Memory
	}
	return json.Marshal(m)
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}
