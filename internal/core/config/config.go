// Package config reads cnpg-admin's own settings file. Today it holds the
// metrics backend of each kube context:
//
//	metrics:
//	  backends:
//	    prod-eu:                      # a kubeconfig context name
//	      url: https://prod-ws.westeurope.prometheus.monitor.azure.com
//	    arn:aws:eks:eu-west-1:123456789012:cluster/prod:
//	      url: https://aps-workspaces.eu-west-1.amazonaws.com/workspaces/ws-1234
//	    "*":                          # every other context
//	      url: http://prometheus.example.com
//	      selector: cluster="shared"
//
// Credentials are never stored here: Azure and AWS use their standard
// credential chains, and a Prometheus token is read from a file.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"sigs.k8s.io/yaml"

	"github.com/pscsmoke/cnpg-admin/internal/core/metrics/prom"
)

// File is the settings file.
type File struct {
	Metrics struct {
		Backends map[string]prom.Config `json:"backends,omitempty"`
	} `json:"metrics"`
}

// DefaultPath is $XDG_CONFIG_HOME/cnpg-admin/config.yaml or the platform's
// equivalent.
func DefaultPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "cnpg-admin", "config.yaml")
}

// Load reads a settings file. A missing file at the default path is not
// an error; a missing file that was named explicitly is.
func Load(path string, explicit bool) (*File, error) {
	f := &File{}
	if path == "" {
		return f, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) && !explicit {
		return f, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if err := yaml.UnmarshalStrict(b, f); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	for name, b := range f.Metrics.Backends {
		if b.URL == "" {
			return nil, fmt.Errorf("%s: metrics backend %q has no url", path, name)
		}
		if b.BearerToken != "" || b.Password != "" {
			return nil, fmt.Errorf("%s: metrics backend %q: put secrets in bearerTokenFile or passwordFile, not in this file", path, name)
		}
	}
	return f, nil
}

// MetricsBackend returns the backend for a context: its own entry, else
// the "*" entry.
func (f *File) MetricsBackend(kubeContext string) (prom.Config, bool) {
	if b, ok := f.Metrics.Backends[kubeContext]; ok {
		return b, true
	}
	b, ok := f.Metrics.Backends["*"]
	return b, ok
}
