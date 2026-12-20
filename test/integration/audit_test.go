//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
)

func TestAuditAgainstAPIServer(t *testing.T) {
	c, kubeconfig := startAPIServer(t)
	ctx := context.Background()
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "databases"}}); err != nil {
		t.Fatal(err)
	}
	createCluster(t, c, "databases", "orders", 2, 2, "Cluster in healthy state")
	logPath := filepath.Join(t.TempDir(), "audit.jsonl")
	base := []string{"--kubeconfig", kubeconfig, "--context", "test-cluster", "--audit-log", logPath}

	// Turn query audit on: the plan needs the cluster name typed.
	_, errOut, err := runWithInput(t, "orders\n", append(base, "cluster", "query-audit", "set", "orders", "--log", "ddl,role,write")...)
	if err != nil {
		t.Fatalf("query-audit set: %v\n%s", err, errOut)
	}
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: "databases", Name: "orders"}, &cl); err != nil {
		t.Fatal(err)
	}
	p := cl.Spec.PostgresConfiguration.Parameters
	if p["pgaudit.log"] != "ddl, role, write" || p["pgaudit.log_catalog"] != "off" {
		t.Fatalf("parameters = %v", p)
	}
	out, _, err := run(t, append(base, "cluster", "query-audit", "show", "orders", "-o", "json")...)
	if err != nil || !strings.Contains(out, `"enabled": true`) {
		t.Fatalf("show: %v\n%s", err, out)
	}
	// Changing classes needs no restart, so no typed name.
	if _, errOut, err := run(t, append(base, "cluster", "query-audit", "set", "orders", "--log", "ddl")...); err != nil {
		t.Fatalf("change classes: %v\n%s", err, errOut)
	}
	// A refused change is recorded as failed.
	if _, _, err := run(t, append(base, "cluster", "scale", "orders", "--instances", "0")...); err == nil {
		t.Fatal("scale to 0 should be refused")
	}
	if _, errOut, err := runWithInput(t, "orders\n", append(base, "cluster", "query-audit", "off", "orders")...); err != nil {
		t.Fatalf("off: %v\n%s", err, errOut)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "databases", Name: "orders"}, &cl); err != nil {
		t.Fatal(err)
	}
	for k := range cl.Spec.PostgresConfiguration.Parameters {
		if strings.HasPrefix(k, "pgaudit.") {
			t.Fatalf("pgaudit parameter left: %s", k)
		}
	}

	out, _, err = run(t, append(base, "audit", "log", "-o", "json")...)
	if err != nil {
		t.Fatal(err)
	}
	var recs []audit.Record
	if err := json.Unmarshal([]byte(out), &recs); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(recs) != 3 {
		t.Fatalf("want 3 records (planning errors are not changes), got %d:\n%s", len(recs), out)
	}
	r := recs[2]
	if r.Action != "cluster.query-audit" || r.Result != audit.Applied || r.Actor.KubeUser != "admin" || r.Interface != audit.CLI ||
		r.Context != "test-cluster" || r.Cluster != "orders" || r.Event != "written" {
		t.Fatalf("record = %+v", r)
	}
	out, _, err = run(t, append(base, "audit", "log", "--action", "cluster", "--cluster", "databases/orders")...)
	if err != nil || strings.Count(out, "cluster.query-audit") != 3 {
		t.Fatalf("table: %v\n%s", err, out)
	}
	out, _, err = run(t, append(base, "audit", "verify")...)
	if err != nil || !strings.Contains(out, "Chain intact") {
		t.Fatalf("verify: %v\n%s", err, out)
	}

	// Events are visible to other admins.
	out, _, err = run(t, append(base, "audit", "events", "-o", "json")...)
	if err != nil || strings.Count(out, `"action": "cluster.query-audit"`) != 3 {
		t.Fatalf("events: %v\n%s", err, out)
	}

	// Tampering breaks the chain and the command fails.
	b, _ := os.ReadFile(logPath)
	os.WriteFile(logPath, []byte(strings.Replace(string(b), `"ddl"`, `"all"`, 1)), 0o600)
	if _, _, err := run(t, append(base, "audit", "verify")...); err == nil {
		t.Fatal("verify should fail after an edit")
	}

	// A log that cannot be written refuses the change before it runs.
	blocked := filepath.Join(t.TempDir(), "file")
	os.WriteFile(blocked, nil, 0o600)
	bad := []string{"--kubeconfig", kubeconfig, "--context", "test-cluster", "--audit-log", filepath.Join(blocked, "x.jsonl")}
	if _, _, err := run(t, append(bad, "cluster", "scale", "orders", "--instances", "3", "--yes")...); err == nil || !strings.Contains(err.Error(), "audit log") {
		t.Fatalf("err = %v", err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "databases", Name: "orders"}, &cl); err != nil || cl.Spec.Instances != 2 {
		t.Fatalf("instances = %d, %v", cl.Spec.Instances, err)
	}
	_ = metav1.Now
}
