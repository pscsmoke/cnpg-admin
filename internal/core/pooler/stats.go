package pooler

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"sync"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
)

// PoolerLabel is the label CNPG puts on a Pooler's PgBouncer pods.
const PoolerLabel = "cnpg.io/poolerName"

// adminDB is PgBouncer's own console database, left out of the pools.
const adminDB = "pgbouncer"

// Stats is what a Pooler's PgBouncer pods report through their exporter
// (SHOW POOLS, SHOW STATS and SHOW LISTS), summed over the pods.
type Stats struct {
	Namespace string    `json:"namespace"`
	Name      string    `json:"name"`
	Cluster   string    `json:"cluster"`
	PoolMode  string    `json:"poolMode"`
	At        time.Time `json:"at"`
	// PoolSize is default_pool_size: server connections per database/user
	// pair in each pod.
	PoolSize int `json:"poolSize"`
	// MaxClients is max_client_conn per pod.
	MaxClients int        `json:"maxClients"`
	Pods       []PodStats `json:"pods"`
	Pools      []Pool     `json:"pools"`
	Databases  []DBStats  `json:"databases"`
	Total      Pool       `json:"total"`
	// Clients is every connected client over the pods.
	Clients  int      `json:"clients"`
	Warnings []string `json:"warnings,omitempty"`
}

// PodStats is one PgBouncer pod.
type PodStats struct {
	Pod     string `json:"pod"`
	Ready   bool   `json:"ready"`
	Clients int    `json:"clients"`
	Waiting int    `json:"waiting"`
	Error   string `json:"error,omitempty"`
}

// Pool is one database/user pool, summed over the pods.
type Pool struct {
	Database string `json:"database,omitempty"`
	User     string `json:"user,omitempty"`
	// Client connections: running a query (active) or waiting for a
	// server connection (waiting).
	ClientsActive  int `json:"clientsActive"`
	ClientsWaiting int `json:"clientsWaiting"`
	// Server connections: in use, idle, or needing a check before reuse.
	ServersActive int `json:"serversActive"`
	ServersIdle   int `json:"serversIdle"`
	ServersUsed   int `json:"serversUsed"`
	ServersLogin  int `json:"serversLogin"`
	// MaxWait is how long the oldest waiting client has waited, in
	// seconds, across the pods.
	MaxWait float64 `json:"maxWait"`
}

// Servers is every server connection of the pool.
func (p Pool) Servers() int { return p.ServersActive + p.ServersIdle + p.ServersUsed + p.ServersLogin }

// DBStats is SHOW STATS for one database, summed over the pods: averages
// per second over PgBouncer's last stats period.
type DBStats struct {
	Database string  `json:"database"`
	QPS      float64 `json:"queriesPerSecond"`
	TPS      float64 `json:"transactionsPerSecond"`
	// AvgQuery and AvgWait are in milliseconds (average over the pods).
	AvgQuery float64 `json:"avgQueryMs"`
	AvgXact  float64 `json:"avgTransactionMs"`
	AvgWait  float64 `json:"avgWaitMs"`
	RecvBps  float64 `json:"receivedBytesPerSecond"`
	SentBps  float64 `json:"sentBytesPerSecond"`
}

func podsOf(ctx context.Context, c client.Reader, namespace, name string) ([]corev1.Pod, error) {
	var pods corev1.PodList
	if err := c.List(ctx, &pods, client.InNamespace(namespace), client.MatchingLabels{PoolerLabel: name}); err != nil {
		return nil, fmt.Errorf("listing the pods of pooler %s: %w", name, err)
	}
	sort.Slice(pods.Items, func(i, j int) bool { return pods.Items[i].Name < pods.Items[j].Name })
	return pods.Items, nil
}

// ReadStats reads every PgBouncer pod's exporter (port 9127) through src,
// usually a metrics.ProxySource, which needs "get" on pods/proxy.
func ReadStats(ctx context.Context, c client.Reader, src metrics.Source, namespace, name string, now time.Time) (*Stats, error) {
	po, err := get(ctx, c, namespace, name)
	if err != nil {
		return nil, err
	}
	pods, err := podsOf(ctx, c, namespace, name)
	if err != nil {
		return nil, err
	}
	raws := make([]metrics.Raw, len(pods))
	errs := make([]error, len(pods))
	var wg sync.WaitGroup
	for i, p := range pods {
		if p.Status.Phase != corev1.PodRunning {
			errs[i] = fmt.Errorf("pod is %s", p.Status.Phase)
			continue
		}
		wg.Add(1)
		go func(i int, pod string) {
			defer wg.Done()
			raws[i], errs[i] = src.Read(ctx, metrics.Target{Namespace: namespace, Pod: pod, Port: metrics.PoolerPort})
		}(i, p.Name)
	}
	wg.Wait()
	st := Summarize(po, "", now)
	s := &Stats{Namespace: namespace, Name: name, Cluster: st.Cluster, PoolMode: st.PoolMode, At: now,
		PoolSize: intParam(po, "default_pool_size", 20), MaxClients: intParam(po, "max_client_conn", 100)}
	for i, p := range pods {
		ps := PodStats{Pod: p.Name, Ready: podReady(&p)}
		if errs[i] != nil {
			ps.Error = errs[i].Error()
		}
		s.Pods = append(s.Pods, ps)
	}
	aggregate(s, raws)
	return s, nil
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func intParam(po *cnpgv1.Pooler, name string, def int) int {
	if po.Spec.PgBouncer != nil {
		if v, err := strconv.Atoi(po.Spec.PgBouncer.Parameters[name]); err == nil {
			return v
		}
	}
	return def
}

// aggregate sums the pods' raw metrics into s. raws[i] belongs to s.Pods[i]
// and is nil when that pod could not be read.
func aggregate(s *Stats, raws []metrics.Raw) {
	type key struct{ db, user string }
	pools := map[key]*Pool{}
	type dbAcc struct {
		DBStats
		n int
	}
	dbs := map[string]*dbAcc{}
	read := 0
	for i, raw := range raws {
		if raw == nil {
			continue
		}
		read++
		if v, ok := raw.Sum("cnpg_pgbouncer_lists_used_clients", nil); ok {
			s.Pods[i].Clients += int(v)
		}
		s.Clients += s.Pods[i].Clients
		for _, m := range []struct {
			name string
			add  func(p *Pool, v float64)
		}{
			{"cnpg_pgbouncer_pools_cl_active", func(p *Pool, v float64) { p.ClientsActive += int(v) }},
			{"cnpg_pgbouncer_pools_cl_waiting", func(p *Pool, v float64) { p.ClientsWaiting += int(v) }},
			{"cnpg_pgbouncer_pools_sv_active", func(p *Pool, v float64) { p.ServersActive += int(v) }},
			{"cnpg_pgbouncer_pools_sv_idle", func(p *Pool, v float64) { p.ServersIdle += int(v) }},
			{"cnpg_pgbouncer_pools_sv_used", func(p *Pool, v float64) { p.ServersUsed += int(v) }},
			{"cnpg_pgbouncer_pools_sv_login", func(p *Pool, v float64) { p.ServersLogin += int(v) }},
		} {
			for _, ser := range raw[m.name] {
				k := key{ser.Labels["database"], ser.Labels["user"]}
				if k.db == adminDB {
					continue
				}
				p := pools[k]
				if p == nil {
					p = &Pool{Database: k.db, User: k.user}
					pools[k] = p
				}
				m.add(p, ser.Value)
				if m.name == "cnpg_pgbouncer_pools_cl_waiting" {
					s.Pods[i].Waiting += int(ser.Value)
				}
			}
		}
		for _, ser := range raw["cnpg_pgbouncer_pools_maxwait"] {
			k := key{ser.Labels["database"], ser.Labels["user"]}
			if p := pools[k]; p != nil {
				us, _ := raw.Max("cnpg_pgbouncer_pools_maxwait_us", ser.Labels)
				p.MaxWait = max(p.MaxWait, ser.Value+us/1e6)
			}
		}
		for _, m := range []struct {
			name string
			add  func(d *dbAcc, v float64)
		}{
			{"cnpg_pgbouncer_stats_avg_query_count", func(d *dbAcc, v float64) { d.QPS += v }},
			{"cnpg_pgbouncer_stats_avg_xact_count", func(d *dbAcc, v float64) { d.TPS += v }},
			{"cnpg_pgbouncer_stats_avg_query_time", func(d *dbAcc, v float64) { d.AvgQuery += v / 1000 }},
			{"cnpg_pgbouncer_stats_avg_xact_time", func(d *dbAcc, v float64) { d.AvgXact += v / 1000 }},
			{"cnpg_pgbouncer_stats_avg_wait_time", func(d *dbAcc, v float64) { d.AvgWait += v / 1000 }},
			{"cnpg_pgbouncer_stats_avg_recv", func(d *dbAcc, v float64) { d.RecvBps += v }},
			{"cnpg_pgbouncer_stats_avg_sent", func(d *dbAcc, v float64) { d.SentBps += v }},
		} {
			for _, ser := range raw[m.name] {
				db := ser.Labels["database"]
				if db == adminDB {
					continue
				}
				d := dbs[db]
				if d == nil {
					d = &dbAcc{DBStats: DBStats{Database: db}}
					dbs[db] = d
				}
				m.add(d, ser.Value)
			}
		}
		for db := range dbs {
			if _, ok := raw.Sum("cnpg_pgbouncer_stats_avg_query_count", map[string]string{"database": db}); ok {
				dbs[db].n++
			}
		}
	}
	for _, p := range pools {
		s.Pools = append(s.Pools, *p)
		t := &s.Total
		t.ClientsActive += p.ClientsActive
		t.ClientsWaiting += p.ClientsWaiting
		t.ServersActive += p.ServersActive
		t.ServersIdle += p.ServersIdle
		t.ServersUsed += p.ServersUsed
		t.ServersLogin += p.ServersLogin
		t.MaxWait = max(t.MaxWait, p.MaxWait)
	}
	sort.Slice(s.Pools, func(i, j int) bool {
		if s.Pools[i].Database != s.Pools[j].Database {
			return s.Pools[i].Database < s.Pools[j].Database
		}
		return s.Pools[i].User < s.Pools[j].User
	})
	for _, d := range dbs {
		if d.n > 1 {
			// Times are averages: average them over the pods, not sum.
			d.AvgQuery /= float64(d.n)
			d.AvgXact /= float64(d.n)
			d.AvgWait /= float64(d.n)
		}
		s.Databases = append(s.Databases, d.DBStats)
	}
	sort.Slice(s.Databases, func(i, j int) bool { return s.Databases[i].Database < s.Databases[j].Database })

	// What to act on.
	switch {
	case len(s.Pods) == 0:
		s.Warnings = append(s.Warnings, "No PgBouncer pods found for this pooler.")
	case read == 0:
		s.Warnings = append(s.Warnings, "No PgBouncer pod could be read (the exporter listens on port 9127; reading it needs get on pods/proxy).")
	case read < len(s.Pods):
		s.Warnings = append(s.Warnings, fmt.Sprintf("Only %d of %d PgBouncer pods could be read; the numbers cover those.", read, len(s.Pods)))
	}
	if s.Total.ClientsWaiting > 0 {
		s.Warnings = append(s.Warnings, fmt.Sprintf("%d clients are waiting for a server connection (oldest for %.1fs). The pool is full: raise default_pool_size, or find slow queries holding connections.", s.Total.ClientsWaiting, s.Total.MaxWait))
	}
	for _, p := range s.Pools {
		if s.PoolSize > 0 && read > 0 && p.Servers() >= s.PoolSize*read {
			s.Warnings = append(s.Warnings, fmt.Sprintf("Pool %s/%s uses all %d server connections per pod (default_pool_size).", p.Database, p.User, s.PoolSize))
		}
	}
	if read > 0 && s.MaxClients > 0 && s.Clients >= s.MaxClients*read*9/10 {
		s.Warnings = append(s.Warnings, fmt.Sprintf("Client connections are at %d of %d (max_client_conn per pod); new clients will be refused.", s.Clients, s.MaxClients*read))
	}
}
