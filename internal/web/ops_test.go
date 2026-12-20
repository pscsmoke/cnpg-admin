package web

import (
	"context"
	"net/http"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/credentials"
	"github.com/pscsmoke/cnpg-admin/internal/core/podlog"
)

func opsCluster() *cnpgv1.Cluster {
	cl := pgCluster()
	cl.Status.TargetPrimary = "pg-1"
	cl.Spec.Bootstrap = nil
	cl.Spec.Backup = &cnpgv1.BackupConfiguration{VolumeSnapshot: &cnpgv1.VolumeSnapshotConfiguration{}}
	return cl
}

func TestSwitchoverScaleAndBackup(t *testing.T) {
	h := newHarness(t, opsCluster())
	ctx := context.Background()
	get := func() *cnpgv1.Cluster {
		var cl cnpgv1.Cluster
		if err := h.c.Get(ctx, types.NamespacedName{Namespace: "db", Name: "pg"}, &cl); err != nil {
			t.Fatal(err)
		}
		return &cl
	}

	w := h.do("POST", "/api/clusters/prod/db/pg/switchover/plan", map[string]string{"target": "pg-2"})
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	p := decodeBody[planView](t, w)
	if p.Kind != "cluster.switchover" || p.Confirm != "pg-2" || p.Steps[0].Verb != "patch-status" {
		t.Fatalf("plan = %+v", p)
	}
	if get().Status.TargetPrimary != "pg-1" {
		t.Fatal("planning changed the cluster")
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{}); w.Code != http.StatusBadRequest {
		t.Fatalf("apply without confirm: %d", w.Code)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{"confirm": "pg-2"}); w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	if got := get().Status.TargetPrimary; got != "pg-2" {
		t.Fatalf("targetPrimary = %q", got)
	}
	if w := h.do("POST", "/api/clusters/prod/db/pg/switchover/plan", map[string]string{"target": "pg-1"}); w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "in progress") {
		t.Fatalf("second switchover: %d %s", w.Code, w.Body)
	}

	w = h.do("POST", "/api/clusters/prod/db/pg/scale/plan", map[string]int{"instances": 3})
	if w.Code != 200 {
		t.Fatalf("scale plan: %d %s", w.Code, w.Body)
	}
	p = decodeBody[planView](t, w)
	if p.Confirm != "" || p.Kind != "cluster.scale" {
		t.Fatalf("scale plan = %+v", p)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{}); w.Code != 200 {
		t.Fatalf("scale apply: %d %s", w.Code, w.Body)
	}
	if got := get().Spec.Instances; got != 3 {
		t.Fatalf("instances = %d", got)
	}

	w = h.do("POST", "/api/clusters/prod/db/pg/backup/plan", map[string]any{"online": false})
	if w.Code != 200 {
		t.Fatalf("backup plan: %d %s", w.Code, w.Body)
	}
	p = decodeBody[planView](t, w)
	if !strings.Contains(p.Manifest, "method: volumeSnapshot") || !strings.Contains(p.Manifest, "online: false") {
		t.Fatalf("backup manifest:\n%s", p.Manifest)
	}
	if w := h.do("POST", "/api/plans/"+p.ID+"/apply", map[string]string{}); w.Code != 200 {
		t.Fatalf("backup apply: %d %s", w.Code, w.Body)
	}
	var list cnpgv1.BackupList
	if err := h.c.List(ctx, &list); err != nil || len(list.Items) != 1 {
		t.Fatalf("backups = %d, %v", len(list.Items), err)
	}
	for _, k := range []string{"kind=cluster.switchover", "kind=cluster.scale", "kind=backup.create"} {
		if !strings.Contains(h.audit.String(), k) {
			t.Errorf("audit lacks %s: %q", k, h.audit)
		}
	}
}

func TestCredentialsMaskedUntilRevealed(t *testing.T) {
	cl := opsCluster()
	cl.Spec.EnableSuperuserAccess = ptr.To(false)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-app"},
		Data:       map[string][]byte{"username": []byte("app"), "password": []byte("hunter2"), "uri": []byte("postgresql://app:hunter2@pg-rw.db:5432/app")},
	}
	h := newHarness(t, cl, secret)

	w := h.do("GET", "/api/clusters/prod/db/pg/credentials", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), "hunter2") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("masked: %d %s %v", w.Code, w.Body, w.Header())
	}
	if c := decodeBody[credentials.Credentials](t, w); c.Password != credentials.Mask || c.Revealed {
		t.Fatalf("masked = %+v", c)
	}
	if h.audit.Len() != 0 {
		t.Fatalf("a masked read should not be audited: %q", h.audit)
	}
	// Revealing is a POST, so the CSRF guard applies.
	req := map[string]string{"user": "app"}
	w = h.do("POST", "/api/clusters/prod/db/pg/credentials/reveal", req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "hunter2") {
		t.Fatalf("reveal: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(h.audit.String(), "kind=credentials.reveal") || !strings.Contains(h.audit.String(), "revealed") {
		t.Fatalf("audit = %q", h.audit)
	}
	if recs, err := audit.Read(h.log, audit.Filter{}); err != nil || len(recs) != 1 || recs[0].Result != audit.Revealed || recs[0].Action != "credentials.reveal" {
		t.Fatalf("audit log = %+v, %v", recs, err)
	}
	if w := h.do("POST", "/api/clusters/prod/db/pg/credentials/reveal", map[string]string{"user": "superuser"}); w.Code == 200 || !strings.Contains(w.Body.String(), "superuser access is off") {
		t.Fatalf("superuser: %d %s", w.Code, w.Body)
	}
	if w := h.do("GET", "/api/clusters/prod/db/pg/credentials?user=root", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("bad user: %d", w.Code)
	}
}

func TestLogs(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-1", Labels: map[string]string{"cnpg.io/cluster": "pg"}}}
	h := newHarness(t, opsCluster(), pod)
	w := h.do("GET", "/api/clusters/prod/db/pg/logs?tail=50", nil)
	if w.Code != 200 {
		t.Fatalf("logs: %d %s", w.Code, w.Body)
	}
	res := decodeBody[podlog.Result](t, w)
	if res.Pod != "pg-1" || len(res.Lines) != 1 {
		t.Fatalf("logs = %+v", res)
	}
	if w := h.do("GET", "/api/clusters/prod/db/pg/logs?instance=pg-2", nil); w.Code == 200 {
		t.Fatalf("missing pod: %d", w.Code)
	}
	if w := h.do("GET", "/api/clusters/prod/db/pg/logs?tail=-1", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("bad tail: %d", w.Code)
	}
}
