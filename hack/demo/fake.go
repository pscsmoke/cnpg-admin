package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"math/big"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// The API server reaches a pod's metrics through its pod proxy, which dials
// the pod IP, and its logs through the kubelet of the pod's node. This file
// serves a fake CNPG metrics exporter on each pod IP and a fake kubelet on
// each node IP. Values move with the clock, so rates and charts have shape.
//
// Nodes get loopback addresses (127.0.200.x). The pod proxy refuses
// loopback, so pods get 10.244.x.y, which this machine must treat as local:
// on Linux, `sudo ip route add local 10.244.0.0/16 dev lo`. Without it the
// demo still runs, and metrics show as unreadable.

type pod struct {
	ns, name, cluster, role string
	ready                   bool
	weight                  float64 // relative load of its cluster
}

// fakeInstances starts an exporter for every pod and a kubelet for every
// node it finds through c.
func fakeInstances(ctx context.Context, c client.Client, start time.Time) error {
	var pods corev1.PodList
	if err := c.List(ctx, &pods); err != nil {
		return err
	}
	byName := map[string]pod{}
	warned := false
	for _, p := range pods.Items {
		cl := p.Labels["cnpg.io/cluster"]
		if cl == "" || p.Status.PodIP == "" {
			continue
		}
		ready := false
		for _, cond := range p.Status.Conditions {
			if cond.Type == corev1.PodReady && cond.Status == corev1.ConditionTrue {
				ready = true
			}
		}
		info := pod{ns: p.Namespace, name: p.Name, cluster: cl, role: p.Labels["cnpg.io/instanceRole"], ready: ready, weight: load(cl)}
		byName[p.Namespace+"/"+p.Name] = info
		if err := listen(p.Status.PodIP+":9187", nil, exporter(info, start)); err != nil {
			if !warned {
				fmt.Fprintf(os.Stderr, "demo: no fake metrics (%v); on Linux run: sudo ip route add local 10.244.0.0/16 dev lo\n", err)
				warned = true
			}
		}
	}
	var nodes corev1.NodeList
	if err := c.List(ctx, &nodes); err != nil {
		return err
	}
	for _, n := range nodes.Items {
		for _, a := range n.Status.Addresses {
			if a.Type != corev1.NodeInternalIP {
				continue
			}
			port := n.Status.DaemonEndpoints.KubeletEndpoint.Port
			cert, err := selfSigned(a.Address)
			if err != nil {
				return err
			}
			if err := listen(fmt.Sprintf("%s:%d", a.Address, port), cert, kubelet(byName, start)); err != nil {
				return err
			}
		}
	}
	return nil
}

func listen(addr string, cert *tls.Certificate, h http.Handler) error {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", addr, err)
	}
	if cert != nil {
		l = tls.NewListener(l, &tls.Config{Certificates: []tls.Certificate{*cert}})
	}
	go func() { _ = http.Serve(l, h) }()
	return nil
}

// load gives each cluster its own steady transaction rate.
func load(cluster string) float64 {
	switch cluster {
	case "orders-db":
		return 1
	case "payments-db":
		return 0.55
	case "ledger":
		return 0.3
	case "warehouse":
		return 0.12
	}
	return 0.05
}

func seedOf(s string) float64 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return float64(h.Sum32()%1000) / 1000
}

// wave is a slow, smooth variation around 1 so charts are not flat lines.
func wave(t float64, seed float64) float64 {
	return 1 + 0.2*math.Sin(t/420+seed*6) + 0.08*math.Sin(t/95+seed*11)
}

// integral of wave from 0 to t, so counters grow at the wave's rate.
func waveIntegral(t float64, seed float64) float64 {
	return t - 0.2*420*(math.Cos(t/420+seed*6)-math.Cos(seed*6)) - 0.08*95*(math.Cos(t/95+seed*11)-math.Cos(seed*11))
}

func exporter(p pod, start time.Time) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		t := time.Since(start).Seconds() + 3600 // as if it had run an hour
		s := seedOf(p.cluster + p.name)
		var b strings.Builder
		g := func(name, labels string, v float64) {
			if labels != "" {
				labels = "{" + labels + "}"
			}
			fmt.Fprintf(&b, "%s%s %s\n", name, labels, strconv.FormatFloat(v, 'g', -1, 64))
		}
		if !p.ready {
			g("cnpg_collector_up", `cluster="`+p.cluster+`"`, 0)
			_, _ = w.Write([]byte(b.String()))
			return
		}
		primary := p.role == "primary"
		tps := 900 * p.weight
		if !primary {
			tps = 0 // replicas commit nothing of their own
		}
		g("cnpg_collector_up", `cluster="`+p.cluster+`"`, 1)
		g("cnpg_collector_pg_wal", `value="size"`, (256+64*math.Sin(t/300+s))*(1<<20))
		g("cnpg_collector_pg_wal_archive_status", `value="ready"`, math.Round(1+math.Max(0, 2*math.Sin(t/300+s))))
		conns := math.Round(12 + 90*p.weight*wave(t, s))
		if !primary {
			conns = math.Round(conns / 4)
		}
		g("cnpg_backends_total", `datname="app",state="active",usename="app"`, math.Round(conns/6))
		g("cnpg_backends_total", `datname="app",state="idle",usename="app"`, conns-math.Round(conns/6))
		g("cnpg_backends_max_tx_duration_seconds", `datname="app",state="active",usename="app"`, math.Abs(4+2.5*math.Sin(t/240+s)))
		g("cnpg_pg_settings_setting", `name="max_connections"`, 200)
		if primary {
			g("cnpg_pg_replication_in_recovery", "", 0)
			g("cnpg_pg_replication_lag", "", 0)
			g("cnpg_pg_stat_replication_replay_diff_bytes", `application_name="`+p.cluster+`-2"`, math.Abs(64*1024*wave(t, s+0.3)))
			g("cnpg_pg_stat_archiver_seconds_since_last_archival", "", math.Mod(t, 60))
			g("cnpg_pg_stat_archiver_seconds_since_last_failure", "", -1)
			g("cnpg_pg_stat_checkpointer_checkpoints_req", "", math.Floor(t/1800))
			g("cnpg_pg_stat_checkpointer_checkpoints_timed", "", math.Floor(t/300))
		} else {
			g("cnpg_pg_replication_in_recovery", "", 1)
			g("cnpg_pg_replication_lag", "", math.Abs(0.4*wave(t, s)))
		}
		g("cnpg_pg_database_size_bytes", `datname="app"`, (40+400*p.weight)*(1<<30)+t*1500)
		g("cnpg_pg_database_size_bytes", `datname="postgres"`, 7.5e6)
		g("cnpg_pg_database_xid_age", `datname="app"`, 1.8e8*p.weight+t*tps*0.01)
		g("cnpg_pg_replication_slots_active", `slot_name="_cnpg_`+strings.ReplaceAll(p.cluster, "-", "_")+`_2",slot_type="physical"`, 1)
		g("cnpg_pg_replication_slots_pg_wal_lsn_diff", `slot_name="_cnpg_`+strings.ReplaceAll(p.cluster, "-", "_")+`_2",slot_type="physical"`, 8192)
		commits := tps * waveIntegral(t, s)
		g("cnpg_pg_stat_database_xact_commit", `datname="app"`, 1e7+commits)
		g("cnpg_pg_stat_database_xact_rollback", `datname="app"`, 1e4+commits/400)
		g("cnpg_pg_stat_database_blks_hit", `datname="app"`, 5e8+commits*60)
		g("cnpg_pg_stat_database_blks_read", `datname="app"`, 2e6+commits*0.4)
		g("cnpg_pg_stat_database_deadlocks", `datname="app"`, 3)
		g("cnpg_pg_stat_database_temp_bytes", `datname="app"`, 1e8+commits*20)
		_, _ = w.Write([]byte(b.String()))
	})
}

// kubelet serves /containerLogs/{ns}/{pod}/{container}: CNPG's JSON log
// lines, with a few pgaudit records, over the last half hour.
func kubelet(pods map[string]pod, start time.Time) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /containerLogs/{ns}/{pod}/{container}", func(w http.ResponseWriter, r *http.Request) {
		p, ok := pods[r.PathValue("ns")+"/"+r.PathValue("pod")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		now := time.Now().UTC()
		for _, l := range logLines(p, now) {
			_, _ = w.Write(append(l, '\n'))
		}
		if r.URL.Query().Get("follow") != "true" {
			return
		}
		fl, _ := w.(http.Flusher)
		tick := time.NewTicker(4 * time.Second)
		defer tick.Stop()
		for {
			if fl != nil {
				fl.Flush()
			}
			select {
			case <-r.Context().Done():
				return
			case at := <-tick.C:
				_, _ = w.Write(append(pgLine(p, at.UTC(), "LOG", "checkpoint starting: time", "", "", ""), '\n'))
			}
		}
	})
	return mux
}

func pgLine(p pod, at time.Time, severity, msg, user, db, query string) []byte {
	rec := map[string]any{
		"log_time":       at.Format("2006-01-02 15:04:05.000 UTC"),
		"error_severity": severity,
		"message":        msg,
		"process_id":     "1042",
		"backend_type":   "client backend",
	}
	if user != "" {
		rec["user_name"], rec["database_name"] = user, db
	}
	if query != "" {
		rec["query"] = query
	}
	b, _ := json.Marshal(map[string]any{"level": "info", "ts": at.Format(time.RFC3339Nano), "logger": "postgres", "msg": "record", "logging_pod": p.name, "record": rec})
	return b
}

func operatorLine(p pod, at time.Time, msg string) []byte {
	b, _ := json.Marshal(map[string]any{"level": "info", "ts": at.Format(time.RFC3339Nano), "logger": "instance-manager", "msg": msg, "logging_pod": p.name})
	return b
}

func auditLine(p pod, at time.Time, id int, user, db, class, command, object, statement string) []byte {
	b, _ := json.Marshal(map[string]any{
		"level": "info", "ts": at.Format(time.RFC3339Nano), "logger": "pgaudit", "msg": "record", "logging_pod": p.name,
		"record": map[string]any{
			"log_time": at.Format("2006-01-02 15:04:05.000 UTC"), "user_name": user, "database_name": db, "connection_from": "10.42.7.21:51514",
			"audit": map[string]any{"audit_type": "SESSION", "statement_id": strconv.Itoa(id), "substatement_id": "1", "class": class, "command": command, "object_type": "TABLE", "object_name": object, "statement": statement, "parameter": "<not logged>"},
		},
	})
	return b
}

func logLines(p pod, now time.Time) [][]byte {
	ago := func(m float64) time.Time { return now.Add(-time.Duration(m * float64(time.Minute))) }
	var out [][]byte
	out = append(out,
		operatorLine(p, ago(31), "Instance is up and running"),
		pgLine(p, ago(30), "LOG", "database system is ready to accept connections", "", "", ""),
	)
	if p.role != "primary" {
		out = append(out,
			pgLine(p, ago(29.5), "LOG", "started streaming WAL from primary at A2/41000000 on timeline 1", "", "", ""),
			pgLine(p, ago(12), "LOG", "restartpoint starting: time", "", "", ""),
			pgLine(p, ago(11.2), "LOG", "restartpoint complete: wrote 1840 buffers (11.2%); write=48.1 s, sync=0.012 s, total=48.2 s", "", "", ""),
		)
		if !p.ready {
			out = append(out, pgLine(p, ago(2), "FATAL", "could not receive data from WAL stream: replication slot \"_cnpg_"+strings.ReplaceAll(p.cluster, "-", "_")+"_3\" does not exist", "", "", ""))
		}
		return out
	}
	out = append(out,
		pgLine(p, ago(25), "LOG", "checkpoint starting: time", "", "", ""),
		pgLine(p, ago(24.2), "LOG", "checkpoint complete: wrote 2210 buffers (13.5%); 0 WAL file(s) added, 0 removed, 3 recycled; write=45.0 s", "", "", ""),
		auditLine(p, ago(22), 1, "orders_app", "orders", "DDL", "CREATE TABLE", "sales.refunds", "CREATE TABLE sales.refunds (id bigint PRIMARY KEY, order_id bigint NOT NULL, amount numeric(12,2))"),
		auditLine(p, ago(21.8), 2, "orders_app", "orders", "DDL", "CREATE INDEX", "sales.refunds_order_id_idx", "CREATE INDEX refunds_order_id_idx ON sales.refunds (order_id)"),
		pgLine(p, ago(18), "LOG", "duration: 812.402 ms  statement: SELECT customer_id, sum(total) FROM sales.orders WHERE created_at > now() - interval '30 days' GROUP BY 1", "reporting_ro", "reporting", ""),
		pgLine(p, ago(14), "ERROR", "duplicate key value violates unique constraint \"orders_pkey\"", "orders_app", "orders", "INSERT INTO sales.orders (id, customer_id, total) VALUES ($1, $2, $3)"),
		auditLine(p, ago(9), 3, "postgres", "orders", "ROLE", "GRANT", "", "GRANT SELECT ON ALL TABLES IN SCHEMA sales TO readers"),
		pgLine(p, ago(6), "LOG", "duration: 640.118 ms  statement: VACUUM (ANALYZE) sales.order_items", "postgres", "orders", ""),
		auditLine(p, ago(3), 4, "orders_app", "orders", "DDL", "ALTER TABLE", "sales.orders", "ALTER TABLE sales.orders ADD COLUMN refunded_at timestamptz"),
		pgLine(p, ago(1), "LOG", "checkpoint starting: time", "", "", ""),
	)
	return out
}

func selfSigned(ip string) (*tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "demo-kubelet"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		IPAddresses:  []net.IP{net.ParseIP(ip)},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}
