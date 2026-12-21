package cluster

import (
	"context"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestServicesLifecycle(t *testing.T) {
	ctx := context.Background()
	rw := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg-rw"},
		Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeClusterIP, ClusterIP: "10.0.0.5", Ports: []corev1.ServicePort{{Port: 5432}}},
	}
	other := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "taken"}}
	c := opsClient(t, threeNodes(), rw, other)

	s, err := GetServices(ctx, c, "db", "pg")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Services) != 3 || !s.Services[0].Exists || s.Services[0].Addresses[0] != "10.0.0.5:5432 (in cluster)" || s.Services[1].Exists {
		t.Fatalf("services = %+v", s.Services)
	}

	// Add a LoadBalancer with no managed stanza at all.
	p, err := PlanService(ctx, c, ServiceRequest{Namespace: "db", Cluster: "pg", Action: "add", Name: "pg-ext"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Destructive || !strings.Contains(strings.Join(p.Warnings, " "), "No source ranges") {
		t.Fatalf("plan = %+v", p)
	}
	applyBoth(t, c, p)
	got := reread(t, c, "pg")
	add := got.Spec.Managed.Services.Additional
	if len(add) != 1 || add[0].ServiceTemplate.ObjectMeta.Name != "pg-ext" || add[0].SelectorType != "rw" ||
		add[0].ServiceTemplate.Spec.Type != corev1.ServiceTypeLoadBalancer {
		t.Fatalf("additional = %+v", add)
	}

	// A second one appends; editing the first replaces it in place.
	p, err = PlanService(ctx, c, ServiceRequest{Namespace: "db", Cluster: "pg", Action: "add", Name: "pg-ro-ext", Selector: "ro", Type: "NodePort"})
	if err != nil {
		t.Fatal(err)
	}
	applyBoth(t, c, p)
	p, err = PlanService(ctx, c, ServiceRequest{Namespace: "db", Cluster: "pg", Action: "add", Name: "pg-ext", SourceRanges: []string{"203.0.113.0/24"},
		Annotations: map[string]string{"service.beta.kubernetes.io/azure-load-balancer-internal": "true"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Diff) != 2 {
		t.Fatalf("diff = %+v", p.Diff)
	}
	applyBoth(t, c, p)
	got = reread(t, c, "pg")
	add = got.Spec.Managed.Services.Additional
	if len(add) != 2 || add[0].ServiceTemplate.Spec.LoadBalancerSourceRanges[0] != "203.0.113.0/24" || add[1].SelectorType != "ro" {
		t.Fatalf("additional = %+v", add)
	}

	// Turn the default ro Service off and on again.
	p, err = PlanService(ctx, c, ServiceRequest{Namespace: "db", Cluster: "pg", Action: "disable", Name: "pg-ro"})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Destructive || p.Confirm != "pg-ro" {
		t.Fatalf("plan = %+v", p)
	}
	applyBoth(t, c, p)
	if d := reread(t, c, "pg").Spec.Managed.Services.DisabledDefaultServices; len(d) != 1 || d[0] != cnpgv1.ServiceSelectorTypeRO {
		t.Fatalf("disabled = %v", d)
	}
	_, err = PlanService(ctx, c, ServiceRequest{Namespace: "db", Cluster: "pg", Action: "disable", Name: "ro"})
	wantErr(t, err, "already turned off")
	p, err = PlanService(ctx, c, ServiceRequest{Namespace: "db", Cluster: "pg", Action: "enable", Name: "ro"})
	if err != nil {
		t.Fatal(err)
	}
	applyBoth(t, c, p)
	if d := reread(t, c, "pg").Spec.Managed.Services.DisabledDefaultServices; len(d) != 0 {
		t.Fatalf("disabled = %v", d)
	}

	// Remove the first; the second stays.
	p, err = PlanService(ctx, c, ServiceRequest{Namespace: "db", Cluster: "pg", Action: "remove", Name: "pg-ext"})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Destructive || p.Confirm != "pg-ext" {
		t.Fatalf("plan = %+v", p)
	}
	applyBoth(t, c, p)
	add = reread(t, c, "pg").Spec.Managed.Services.Additional
	if len(add) != 1 || add[0].ServiceTemplate.ObjectMeta.Name != "pg-ro-ext" {
		t.Fatalf("additional = %+v", add)
	}

	// Refusals.
	for _, tc := range []struct {
		req  ServiceRequest
		want string
	}{
		{ServiceRequest{Action: "add", Name: "pg-rw"}, "default Service"},
		{ServiceRequest{Action: "add", Name: "Bad_Name"}, "service name"},
		{ServiceRequest{Action: "add", Name: "taken"}, "already exists"},
		{ServiceRequest{Action: "add", Name: "x", Selector: "primary"}, "selector"},
		{ServiceRequest{Action: "add", Name: "x", Type: "ExternalName"}, "type"},
		{ServiceRequest{Action: "add", Name: "x", SourceRanges: []string{"10.0.0.1"}}, "CIDR"},
		{ServiceRequest{Action: "add", Name: "x", Type: "ClusterIP", SourceRanges: []string{"10.0.0.0/8"}}, "only to a LoadBalancer"},
		{ServiceRequest{Action: "add", Name: "pg-ro-ext", Selector: "ro", Type: "NodePort"}, "nothing to change"},
		{ServiceRequest{Action: "remove", Name: "pg-r"}, "default Service"},
		{ServiceRequest{Action: "remove", Name: "nope"}, "no additional Service"},
		{ServiceRequest{Action: "disable", Name: "rw"}, "cannot be turned off"},
		{ServiceRequest{Action: "enable", Name: "r"}, "already on"},
		{ServiceRequest{Action: "rename"}, "action"},
	} {
		tc.req.Namespace, tc.req.Cluster = "db", "pg"
		_, err := PlanService(ctx, c, tc.req)
		wantErr(t, err, tc.want)
	}
}

func TestServiceAddresses(t *testing.T) {
	lb := &corev1.Service{Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer, ClusterIP: "10.0.0.9", Ports: []corev1.ServicePort{{Port: 5432, NodePort: 31000}}}}
	addrs, pending := serviceAddresses(lb)
	if !pending || len(addrs) != 1 {
		t.Fatalf("addrs = %v pending = %v", addrs, pending)
	}
	lb.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{Hostname: "abc.elb.amazonaws.com"}}
	addrs, pending = serviceAddresses(lb)
	if pending || addrs[1] != "abc.elb.amazonaws.com:5432" {
		t.Fatalf("addrs = %v", addrs)
	}
	np := &corev1.Service{Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeNodePort, Ports: []corev1.ServicePort{{Port: 5432, NodePort: 31000}}}}
	if addrs, _ := serviceAddresses(np); addrs[0] != "<any node>:31000" {
		t.Fatalf("addrs = %v", addrs)
	}
}
