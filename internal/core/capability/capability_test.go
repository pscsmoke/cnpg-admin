package capability

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	fakediscovery "k8s.io/client-go/discovery/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestDiscover(t *testing.T) {
	dc := &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{}}
	dc.Resources = []*metav1.APIResourceList{{
		GroupVersion: CNPGGroupVersion,
		APIResources: []metav1.APIResource{{Name: "clusters"}, {Name: "clusters/status"}, {Name: "backups"}, {Name: "databases"}},
	}}
	rep, err := Discover(dc)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.CNPGInstalled || rep.BarmanPluginInstalled {
		t.Fatalf("report = %+v", rep)
	}
	if !rep.Has("databases") || rep.Has("clusters/status") || rep.Has("poolers") {
		t.Fatalf("resources = %v", rep.CNPGResources)
	}
}

func TestDiscoverNothingInstalled(t *testing.T) {
	dc := &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{}}
	rep, err := Discover(dc)
	if err != nil {
		t.Fatal(err)
	}
	if rep.CNPGInstalled || rep.BarmanPluginInstalled {
		t.Fatalf("report = %+v", rep)
	}
}
