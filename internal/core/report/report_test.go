package report

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func TestCollect(t *testing.T) {
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cl := &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg"},
		Spec:       cnpgv1.ClusterSpec{Instances: 1, StorageConfiguration: cnpgv1.StorageConfiguration{Size: "1Gi"}},
		Status: cnpgv1.ClusterStatus{Phase: cnpgv1.PhaseHealthy, ReadyInstances: 1, CurrentPrimary: "pg-1", InstanceNames: []string{"pg-1"},
			Image: "ghcr.io/cloudnative-pg/postgresql:14.25"},
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-1", Labels: map[string]string{"cnpg.io/cluster": "pg", "cnpg.io/podRole": "instance"}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "postgres", RestartCount: 2}}}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-app"}, Data: map[string][]byte{"password": []byte("hunter2")}}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(cl, pod, secret).Build()

	r, err := Collect(context.Background(), c, k8sfake.NewClientset(), "kind", "db", "pg", Options{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Pods) != 1 || r.Pods[0].Restarts != 2 || r.Logs == nil || len(r.Logs.Lines) != 1 {
		t.Fatalf("report = %+v", r)
	}
	md := r.Markdown()
	for _, want := range []string{"# Diagnostics report: cluster db/pg", "PostgreSQL 14 reached end of life", "pg-1 | fake logs", "| pg-1 | primary"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
	js, _ := json.Marshal(r)
	if strings.Contains(string(js)+md, "hunter2") {
		t.Fatal("a secret value leaked into the report")
	}
	if r, err = Collect(context.Background(), c, nil, "kind", "db", "pg", Options{LogTail: -1}, now); err != nil || r.Logs != nil {
		t.Fatalf("no-logs report = %+v, %v", r, err)
	}
	if !strings.HasPrefix(r.Filename("md"), "cnpg-report-db-pg-20261220-120000") {
		t.Errorf("filename %s", r.Filename("md"))
	}
}
