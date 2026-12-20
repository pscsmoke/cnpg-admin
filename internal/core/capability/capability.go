// Package capability discovers which CloudNativePG features a Kubernetes
// cluster serves, so interfaces can hide what is not available.
package capability

import (
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/discovery"
)

const (
	// CNPGGroupVersion is the API group/version of CloudNativePG resources.
	CNPGGroupVersion = "postgresql.cnpg.io/v1"
	// BarmanCloudGroupVersion is the API group/version of the Barman Cloud plugin.
	BarmanCloudGroupVersion = "barmancloud.cnpg.io/v1"
)

// Report says what a cluster serves.
type Report struct {
	CNPGInstalled         bool     `json:"cnpgInstalled"`
	CNPGResources         []string `json:"cnpgResources"`
	BarmanPluginInstalled bool     `json:"barmanPluginInstalled"`
}

// Has reports whether a CNPG resource (plural, e.g. "databases") is served.
func (r Report) Has(resource string) bool {
	for _, res := range r.CNPGResources {
		if res == resource {
			return true
		}
	}
	return false
}

// Discover queries the API server's discovery endpoint.
func Discover(dc discovery.DiscoveryInterface) (Report, error) {
	var rep Report
	cnpg, err := servedResources(dc, CNPGGroupVersion)
	if err != nil {
		return rep, err
	}
	rep.CNPGResources = cnpg
	rep.CNPGInstalled = len(cnpg) > 0
	barman, err := servedResources(dc, BarmanCloudGroupVersion)
	if err != nil {
		return rep, err
	}
	rep.BarmanPluginInstalled = len(barman) > 0
	return rep, nil
}

func servedResources(dc discovery.DiscoveryInterface, gv string) ([]string, error) {
	list, err := dc.ServerResourcesForGroupVersion(gv)
	if errors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("discovering %s: %w", gv, err)
	}
	var out []string
	for _, r := range list.APIResources {
		if !strings.Contains(r.Name, "/") { // skip subresources such as clusters/status
			out = append(out, r.Name)
		}
	}
	sort.Strings(out)
	return out, nil
}
