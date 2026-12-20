package cluster

import (
	"context"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func newCluster(ns, name string, instances, ready int, phase string) *cnpgv1.Cluster {
	return &cnpgv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, CreationTimestamp: metav1.NewTime(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))},
		Spec:       cnpgv1.ClusterSpec{Instances: instances},
		Status:     cnpgv1.ClusterStatus{Phase: phase, ReadyInstances: ready, CurrentPrimary: name + "-1"},
	}
}

func TestHealth(t *testing.T) {
	cases := []struct {
		name             string
		instances, ready int
		phase            string
		want             Health
	}{
		{"healthy", 3, 3, cnpgv1.PhaseHealthy, Healthy},
		{"healthy phase but replica down", 3, 2, cnpgv1.PhaseHealthy, Degraded},
		{"switchover in progress", 3, 3, "Switchover in progress", Working},
		{"nothing ready", 3, 0, "Setting up primary", Degraded},
		{"no status yet", 1, 0, "", Unknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Summarize(newCluster("db", "pg", tc.instances, tc.ready, tc.phase), "ctx", time.Now()).Health
			if got != tc.want {
				t.Fatalf("health = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestSummarizeBackupAndImage(t *testing.T) {
	cl := newCluster("db", "pg", 1, 1, cnpgv1.PhaseHealthy)
	cl.Spec.ImageName = "ghcr.io/cloudnative-pg/postgresql:18"
	cl.Status.LastSuccessfulBackup = "2026-12-19T10:00:00Z"
	s := Summarize(cl, "ctx", time.Now())
	if s.Image != "ghcr.io/cloudnative-pg/postgresql:18" {
		t.Errorf("image = %q, want spec image as fallback", s.Image)
	}
	if s.LastBackup == nil || !s.LastBackup.Equal(time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("last backup = %v", s.LastBackup)
	}
	cl.Status.Image = "ghcr.io/cloudnative-pg/postgresql:18.1"
	if got := Summarize(cl, "ctx", time.Now()).Image; got != cl.Status.Image {
		t.Errorf("image = %q, want status image", got)
	}
}

func TestListFiltersNamespaceAndSorts(t *testing.T) {
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(
		newCluster("b", "zeta", 1, 1, cnpgv1.PhaseHealthy),
		newCluster("a", "beta", 1, 1, cnpgv1.PhaseHealthy),
		newCluster("a", "alpha", 1, 1, cnpgv1.PhaseHealthy),
	).Build()

	all, err := List(context.Background(), c, "ctx", ListOptions{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range all {
		got = append(got, s.Namespace+"/"+s.Name)
	}
	want := []string{"a/alpha", "a/beta", "b/zeta"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}

	onlyB, err := List(context.Background(), c, "ctx", ListOptions{Namespace: "b"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(onlyB) != 1 || onlyB[0].Name != "zeta" || onlyB[0].Context != "ctx" {
		t.Fatalf("namespace filter: got %+v", onlyB)
	}
}
