// Package pgname checks PostgreSQL object names and turns them into
// Kubernetes resource names.
package pgname

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

// MaxIdentifier is PostgreSQL's NAMEDATALEN - 1.
const MaxIdentifier = 63

// Check rejects names PostgreSQL would truncate or that hold a NUL.
func Check(kind, name string) error {
	switch {
	case name == "":
		return fmt.Errorf("%s name is empty", kind)
	case len(name) > MaxIdentifier:
		return fmt.Errorf("%s name %q is longer than %d bytes; PostgreSQL would truncate it", kind, name, MaxIdentifier)
	case strings.ContainsRune(name, 0):
		return fmt.Errorf("%s name %q holds a NUL byte", kind, name)
	}
	return nil
}

// ResourceName builds the default Kubernetes name for a PostgreSQL object
// that belongs to a cluster: "<cluster>-<name>", lowercased, with characters
// Kubernetes does not allow replaced by "-". It returns an error when no
// valid name comes out, so the caller can ask for one.
func ResourceName(cluster, name string) (string, error) {
	var b strings.Builder
	for _, r := range strings.ToLower(cluster + "-" + name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), "-.")
	if msgs := validation.IsDNS1123Subdomain(out); len(msgs) > 0 || out == "" {
		return "", fmt.Errorf("cannot make a Kubernetes name from %q; pass one with --resource-name", name)
	}
	return out, nil
}

// CheckResourceName validates a Kubernetes name given by a person.
func CheckResourceName(name string) error {
	if msgs := validation.IsDNS1123Subdomain(name); len(msgs) > 0 {
		return fmt.Errorf("resource name %q: %s", name, msgs[0])
	}
	return nil
}
