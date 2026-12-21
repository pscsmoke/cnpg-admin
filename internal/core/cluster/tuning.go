package cluster

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Workload kinds for tuning advice, as PGTune names them.
const (
	WorkloadOLTP  = "oltp"  // many short transactions
	WorkloadWeb   = "web"   // web application: many connections, simple queries
	WorkloadOLAP  = "olap"  // reporting and analytics: few, large queries
	WorkloadMixed = "mixed" // both
)

// Workloads lists the kinds in the order interfaces offer them.
var Workloads = []string{WorkloadOLTP, WorkloadWeb, WorkloadMixed, WorkloadOLAP}

// Advice is suggested PostgreSQL parameters for a cluster's CPU, memory,
// storage and workload. It is a starting point in the style of PGTune, not
// a measurement: the workload itself is not read.
type Advice struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	Workload  string `json:"workload"`
	// Memory and CPU are per instance, from limits (or requests).
	Memory         string `json:"memory"`
	CPU            string `json:"cpu,omitempty"`
	MaxConnections int    `json:"maxConnections"`
	// WALVolume is the size the WAL sits on (the WAL volume, or the data
	// volume without one), which caps max_wal_size.
	WALVolume   string       `json:"walVolume,omitempty"`
	Suggestions []Suggestion `json:"suggestions"`
	// Fine lists parameters already within the suggested range.
	Fine  []string `json:"fine,omitempty"`
	Notes []string `json:"notes,omitempty"`
}

// Suggestion is one parameter change.
type Suggestion struct {
	Name      string `json:"name"`
	Current   string `json:"current"`
	Suggested string `json:"suggested"`
	// Default is true when Current is the operator's or PostgreSQL's
	// default rather than a value set in the spec.
	Default bool   `json:"default,omitempty"`
	Restart bool   `json:"restart,omitempty"`
	Reason  string `json:"reason"`
}

// defaults are the values a cluster runs with when spec.postgresql.parameters
// does not set them: CloudNativePG's defaults where it sets one, otherwise
// PostgreSQL's.
var tuningDefaults = map[string]string{
	"shared_buffers":                   "128MB",
	"effective_cache_size":             "4GB",
	"maintenance_work_mem":             "64MB",
	"work_mem":                         "4MB",
	"max_connections":                  "100",
	"random_page_cost":                 "4",
	"effective_io_concurrency":         "1",
	"default_statistics_target":        "100",
	"min_wal_size":                     "80MB",
	"max_wal_size":                     "1GB",
	"checkpoint_completion_target":     "0.9",
	"max_parallel_workers_per_gather":  "2",
	"max_parallel_maintenance_workers": "2",
	"wal_buffers":                      "-1",
}

// GetTuningAdvice reads a cluster and suggests parameters for workload
// (default oltp).
func GetTuningAdvice(ctx context.Context, c client.Reader, namespace, name, workload string) (*Advice, error) {
	cl, err := getCluster(ctx, c, namespace, name)
	if err != nil {
		return nil, err
	}
	return Advise(cl, workload)
}

// Advise suggests parameters for a cluster as it is specified.
func Advise(cl *cnpgv1.Cluster, workload string) (*Advice, error) {
	workload = strings.ToLower(strings.TrimSpace(workload))
	if workload == "" {
		workload = WorkloadOLTP
	}
	switch workload {
	case WorkloadOLTP, WorkloadWeb, WorkloadOLAP, WorkloadMixed:
	default:
		return nil, fmt.Errorf("workload %q: use one of %s", workload, strings.Join(Workloads, ", "))
	}
	res := cl.Spec.Resources
	mem, memFrom := quantity(res.Limits, res.Requests, corev1.ResourceMemory)
	if mem == nil {
		return nil, fmt.Errorf("cluster %s sets no memory request or limit, so there is nothing to size from; set one first (cnpg-admin cluster config set %s --memory 4Gi)", cl.Name, cl.Name)
	}
	cpuQ, _ := quantity(res.Limits, res.Requests, corev1.ResourceCPU)
	params := cl.Spec.PostgresConfiguration.Parameters
	cur := func(name string) (string, bool) {
		if v, ok := params[name]; ok {
			return v, false
		}
		return tuningDefaults[name], true
	}
	maxConn := 100
	if v, _ := cur("max_connections"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			maxConn = n
		}
	}
	a := &Advice{Namespace: cl.Namespace, Cluster: cl.Name, Workload: workload, Memory: mem.String(), MaxConnections: maxConn}
	if memFrom == "requests" {
		a.Notes = append(a.Notes, "Sized from the memory request: no limit is set, so the instance may use more or be squeezed under pressure.")
	}
	cpus := 0
	if cpuQ != nil {
		a.CPU = cpuQ.String()
		cpus = int(math.Ceil(float64(cpuQ.MilliValue()) / 1000))
	}

	memMB := mem.Value() / (1 << 20)
	if memMB < 256 {
		return nil, fmt.Errorf("cluster %s has %s of memory; that is too little to tune", cl.Name, mem.String())
	}
	major := majorVersion(cl)
	want := map[string]string{}
	why := map[string]string{}

	// Memory. shared_buffers at a quarter of memory leaves the rest to the
	// page cache, work_mem and maintenance. The pod's memory limit counts
	// shared memory too, so more than a quarter risks the OOM killer.
	sb := memMB / 4
	want["shared_buffers"], why["shared_buffers"] = mb(sb), "a quarter of the instance's memory; the rest serves the page cache and per-query memory"
	want["effective_cache_size"], why["effective_cache_size"] = mb(memMB*3/4), "three quarters of memory: the planner's estimate of shared buffers plus page cache"
	maint := memMB / 16
	if workload == WorkloadOLAP {
		maint = memMB / 8
	}
	maint = min(maint, 2048)
	want["maintenance_work_mem"], why["maintenance_work_mem"] = mb(maint), "speeds up VACUUM, CREATE INDEX and restores; one sixteenth of memory, at most 2GB"
	// work_mem is per sort or hash, per connection, so divide what is left
	// over a share of connections working at once.
	gather := 2
	if cpus > 0 {
		gather = max(1, min(cpus/2, 4))
	}
	div := int64(maxConn) * 3 * int64(gather)
	if workload == WorkloadOLAP || workload == WorkloadMixed {
		div = int64(maxConn) * int64(gather)
	}
	wm := max((memMB-sb)*1024/div, 4096) // kB
	want["work_mem"], why["work_mem"] = kb(wm), fmt.Sprintf("memory after shared_buffers spread over %d connections, each able to run a few sorts or hashes at once", maxConn)

	// Storage: Kubernetes volumes are network or local SSDs, almost never
	// spinning disks.
	want["random_page_cost"], why["random_page_cost"] = "1.1", "SSD-backed volumes: random reads cost about the same as sequential ones, so the planner uses indexes more"
	want["effective_io_concurrency"], why["effective_io_concurrency"] = "200", "SSD-backed volumes handle many concurrent reads"

	// Statistics.
	if workload == WorkloadOLAP {
		want["default_statistics_target"], why["default_statistics_target"] = "500", "finer statistics help the planner on large analytical queries"
	}

	// Parallel query, within CloudNativePG's default of 32 worker processes.
	if cpus > 0 {
		want["max_parallel_workers_per_gather"], why["max_parallel_workers_per_gather"] = strconv.Itoa(gather), fmt.Sprintf("half of the %d CPU(s), at most 4", cpus)
		want["max_parallel_maintenance_workers"], why["max_parallel_maintenance_workers"] = strconv.Itoa(gather), "parallel index builds, matched to the CPUs"
	}

	// WAL. Larger max_wal_size means fewer forced checkpoints; keep it well
	// inside the volume WAL sits on.
	minWal, maxWal := int64(2048), int64(8192)
	switch workload {
	case WorkloadWeb:
		minWal, maxWal = 1024, 4096
	case WorkloadOLAP:
		minWal, maxWal = 4096, 16384
	}
	walVol := cl.Spec.StorageConfiguration.Size
	if cl.Spec.WalStorage != nil && cl.Spec.WalStorage.Size != "" {
		walVol = cl.Spec.WalStorage.Size
	}
	if q, err := resource.ParseQuantity(walVol); err == nil && walVol != "" {
		a.WALVolume = walVol
		capMB := q.Value() / (1 << 20) / 4
		if maxWal > capMB {
			maxWal = max(capMB, 256)
			a.Notes = append(a.Notes, fmt.Sprintf("max_wal_size is held to a quarter of the %s volume WAL is on; a larger volume allows fewer checkpoints.", walVol))
		}
		minWal = min(minWal, maxWal/4)
	}
	want["min_wal_size"], why["min_wal_size"] = mb(minWal), "keeps WAL segments for reuse instead of creating new ones"
	want["max_wal_size"], why["max_wal_size"] = mb(maxWal), "fewer checkpoints forced by WAL volume, so steadier write latency"
	if workload == WorkloadWeb && maxConn < 200 {
		a.Notes = append(a.Notes, "Web workloads open many connections: put a PgBouncer pooler in front (cnpg-admin pooler create) rather than raising max_connections.")
	}

	names := make([]string, 0, len(want))
	for n := range want {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		c, isDefault := cur(n)
		if closeEnough(n, c, want[n]) {
			a.Fine = append(a.Fine, n)
			continue
		}
		a.Suggestions = append(a.Suggestions, Suggestion{Name: n, Current: c, Suggested: want[n], Default: isDefault,
			Restart: RestartNeeded(n, major), Reason: why[n]})
	}
	if a.Suggestions == nil {
		a.Suggestions = []Suggestion{}
	}
	a.Notes = append(a.Notes, "These follow common sizing rules for the instance's resources and the workload you picked; they do not look at your queries. Check the effect with metrics after applying.")
	return a, nil
}

func quantity(limits, requests corev1.ResourceList, name corev1.ResourceName) (*resource.Quantity, string) {
	if q, ok := limits[name]; ok && !q.IsZero() {
		return &q, "limits"
	}
	if q, ok := requests[name]; ok && !q.IsZero() {
		return &q, "requests"
	}
	return nil, ""
}

func mb(v int64) string {
	if v >= 1024 && v%1024 == 0 {
		return strconv.FormatInt(v/1024, 10) + "GB"
	}
	return strconv.FormatInt(v, 10) + "MB"
}

func kb(v int64) string {
	if v >= 1024 {
		return mb(v / 1024)
	}
	return strconv.FormatInt(v, 10) + "kB"
}

// pgBytes parses a PostgreSQL memory setting into bytes; base is the unit
// of a bare number (8kB pages for shared_buffers and effective_cache_size,
// kB for the *_mem settings, MB for WAL sizes).
func pgBytes(v string, base int64) (int64, bool) {
	v = strings.TrimSpace(v)
	i := 0
	for i < len(v) && (v[i] >= '0' && v[i] <= '9' || v[i] == '.') {
		i++
	}
	n, err := strconv.ParseFloat(v[:i], 64)
	if err != nil {
		return 0, false
	}
	unit := map[string]int64{"": base, "B": 1, "kB": 1 << 10, "MB": 1 << 20, "GB": 1 << 30, "TB": 1 << 40}
	m, ok := unit[strings.TrimSpace(v[i:])]
	if !ok {
		return 0, false
	}
	return int64(n * float64(m)), true
}

var sizeBase = map[string]int64{
	"shared_buffers": 8 << 10, "effective_cache_size": 8 << 10,
	"maintenance_work_mem": 1 << 10, "work_mem": 1 << 10,
	"min_wal_size": 1 << 20, "max_wal_size": 1 << 20,
}

// closeEnough reports whether the current value is within a quarter of the
// suggestion (sizes) or equal (everything else).
func closeEnough(name, cur, want string) bool {
	if base, ok := sizeBase[name]; ok {
		c, ok1 := pgBytes(cur, base)
		w, ok2 := pgBytes(want, base)
		if ok1 && ok2 && w > 0 {
			r := float64(c) / float64(w)
			return r >= 0.75 && r <= 1.25
		}
	}
	cf, e1 := strconv.ParseFloat(cur, 64)
	wf, e2 := strconv.ParseFloat(want, 64)
	if e1 == nil && e2 == nil {
		return cf == wf
	}
	return cur == want
}

// Request turns the suggestions into a config edit, optionally limited to
// the named parameters.
func (a *Advice) Request(only []string) ConfigRequest {
	req := ConfigRequest{Namespace: a.Namespace, Cluster: a.Cluster, Set: map[string]string{}}
	for _, s := range a.Suggestions {
		if len(only) == 0 || contains(only, s.Name) {
			req.Set[s.Name] = s.Suggested
		}
	}
	return req
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
