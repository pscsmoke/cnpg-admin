package cli

import (
	"context"
	"sync"

	"github.com/pscsmoke/cnpg-admin/internal/core/config"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/metrics"
	"github.com/pscsmoke/cnpg-admin/internal/core/metrics/prom"
)

// sourceCache keeps one query backend per context: cloud sign-in and the
// settings file are read once. Exporter sources are not cached, because they
// carry the caller's clients, which in team mode act as a signed-in user.
type sourceCache struct {
	mu   sync.Mutex
	file *config.File
	set  map[string]metrics.Source
}

// metricsSource picks where a context's metrics come from: --metrics-url,
// else the settings file's backend for the context, else each pod's
// exporter through the API server.
func (g *globalOptions) metricsSource(ctx context.Context, c *kube.Clients) (metrics.Source, error) {
	g.sources.mu.Lock()
	defer g.sources.mu.Unlock()
	if s, ok := g.sources.set[c.Context]; ok {
		return s, nil
	}
	cfg, ok := prom.Config{URL: g.metricsURL, Type: g.metricsType}, g.metricsURL != ""
	if !ok {
		if g.sources.file == nil {
			path, explicit := g.configPath, g.configPath != ""
			if !explicit {
				path = config.DefaultPath()
			}
			f, err := config.Load(path, explicit)
			if err != nil {
				return nil, err
			}
			g.sources.file = f
		}
		cfg, ok = g.sources.file.MetricsBackend(c.Context)
	}
	if !ok {
		return metrics.ProxySource{Kubernetes: c.Kubernetes}, nil
	}
	src, err := prom.New(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if g.sources.set == nil {
		g.sources.set = map[string]metrics.Source{}
	}
	g.sources.set[c.Context] = src
	return src, nil
}
