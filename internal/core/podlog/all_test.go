package podlog

import (
	"context"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func TestMerge(t *testing.T) {
	a := []Line{
		Parse(`{"level":"info","ts":"2026-12-20T10:00:00.100Z","msg":"a1"}`),
		Parse(`no time: stays after a1`),
		Parse(`{"level":"info","ts":"2026-12-20T10:00:00.300Z","msg":"a2"}`),
	}
	b := []Line{
		Parse(`{"level":"info","ts":"2026-12-20T10:00:00.200Z","msg":"b1"}`),
		Parse(`{"level":"info","ts":1797760800.05,"msg":"b0 out of order"}`),
	}
	var got []string
	for _, l := range Merge(a, b) {
		got = append(got, l.Message)
	}
	want := []string{"a1", "no time: stays after a1", "b1", "b0 out of order", "a2"}
	if len(got) != len(want) {
		t.Fatalf("got %q", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}

func TestReadAll(t *testing.T) {
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	instance := func(name string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name, Labels: map[string]string{"cnpg.io/cluster": "pg", "cnpg.io/podRole": "instance"}}}
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(
		&cnpgv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg"},
			Status: cnpgv1.ClusterStatus{CurrentPrimary: "pg-2", InstanceNames: []string{"pg-1", "pg-2"}}},
		instance("pg-1"), instance("pg-2"), instance("pg-3"),
	).Build()
	res, err := ReadAll(context.Background(), k8sfake.NewClientset(), c, Request{Namespace: "db", Cluster: "pg"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Instances) != 3 || res.Instances[0] != "pg-2" || len(res.Lines) != 3 {
		t.Fatalf("res = %+v", res)
	}
	pods := map[string]bool{}
	for _, l := range res.Lines {
		pods[l.Pod] = true
	}
	if len(pods) != 3 {
		t.Fatalf("lines from %v", pods)
	}
}
