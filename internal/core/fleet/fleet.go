// Package fleet lists CNPG clusters across many kubeconfig contexts at once.
// The CLI and the TUI both use it, so every interface reads the fleet the
// same way: one result per context, so a context that fails never hides the
// clusters of the others.
package fleet

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

// Scope says which namespaces to read in each context.
type Scope struct {
	// Namespace to read. Empty means the context's own namespace, unless
	// AllNamespaces is set.
	Namespace     string
	AllNamespaces bool
}

// ListInContext returns the clusters in one context ("" = current).
func ListInContext(ctx context.Context, l kube.Loader, kubeContext string, scope Scope, now time.Time) ([]cluster.Summary, error) {
	return ListInContextAs(ctx, l, kubeContext, scope, nil, now)
}

// ListInContextAs is ListInContext acting as another user (nil = the
// context's own credentials).
func ListInContextAs(ctx context.Context, l kube.Loader, kubeContext string, scope Scope, as *kube.Impersonation, now time.Time) ([]cluster.Summary, error) {
	clients, err := l.ConnectAs(kubeContext, as)
	if err != nil {
		return nil, err
	}
	ns := ""
	if !scope.AllNamespaces {
		ns = scope.Namespace
		if ns == "" {
			if ns, err = l.DefaultNamespace(clients.Context); err != nil {
				return nil, err
			}
		}
	}
	items, err := cluster.List(ctx, clients.Client, clients.Context, cluster.ListOptions{Namespace: ns}, now)
	if err != nil {
		return nil, fmt.Errorf("context %q: listing clusters: %w", clients.Context, err)
	}
	return items, nil
}

// Lister lists the clusters of one context.
type Lister func(ctx context.Context, kubeContext string, now time.Time) ([]cluster.Summary, error)

// KubeLister returns a Lister that reads kubeconfig through l.
func KubeLister(l kube.Loader, scope Scope) Lister {
	return func(ctx context.Context, kubeContext string, now time.Time) ([]cluster.Summary, error) {
		return ListInContext(ctx, l, kubeContext, scope, now)
	}
}

// KubeListerAs returns a Lister that reads kubeconfig through l and acts as
// as on every call.
func KubeListerAs(l kube.Loader, scope Scope, as *kube.Impersonation) Lister {
	return func(ctx context.Context, kubeContext string, now time.Time) ([]cluster.Summary, error) {
		return ListInContextAs(ctx, l, kubeContext, scope, as, now)
	}
}

// ContextResult is what one context returned.
type ContextResult struct {
	Context  string
	Clusters []cluster.Summary
	Err      error
	Took     time.Duration
}

// Snapshot is the whole fleet at one moment.
type Snapshot struct {
	At      time.Time
	Results []ContextResult // sorted by context name
}

// Clusters returns every cluster in the snapshot, in context order.
func (s Snapshot) Clusters() []cluster.Summary {
	var out []cluster.Summary
	for _, r := range s.Results {
		out = append(out, r.Clusters...)
	}
	return out
}

// Failed returns the results whose context could not be read.
func (s Snapshot) Failed() []ContextResult {
	var out []ContextResult
	for _, r := range s.Results {
		if r.Err != nil {
			out = append(out, r)
		}
	}
	return out
}

// Counts tallies clusters by health.
func (s Snapshot) Counts() map[cluster.Health]int {
	out := map[cluster.Health]int{}
	for _, c := range s.Clusters() {
		out[c.Health]++
	}
	return out
}

// Options tune Fetch.
type Options struct {
	// Timeout bounds each context, so one unreachable API server cannot
	// stall the whole fleet. Zero means no per-context limit.
	Timeout time.Duration
	// Parallel caps how many contexts are read at once. Zero means 8.
	Parallel int
}

// Fetch lists clusters in every context concurrently.
func Fetch(ctx context.Context, contexts []string, list Lister, opts Options, now time.Time) Snapshot {
	parallel := opts.Parallel
	if parallel <= 0 {
		parallel = 8
	}
	results := make([]ContextResult, len(contexts))
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i, kc := range contexts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			cctx := ctx
			if opts.Timeout > 0 {
				var cancel context.CancelFunc
				cctx, cancel = context.WithTimeout(ctx, opts.Timeout)
				defer cancel()
			}
			start := time.Now()
			items, err := list(cctx, kc, now)
			if err == nil && cctx.Err() != nil {
				err = cctx.Err()
			}
			if err != nil && kc != "" {
				err = fmt.Errorf("context %q: %w", kc, unwrapContext(err, kc))
			}
			results[i] = ContextResult{Context: kc, Clusters: items, Err: err, Took: time.Since(start)}
		}()
	}
	wg.Wait()
	sort.SliceStable(results, func(i, j int) bool { return results[i].Context < results[j].Context })
	return Snapshot{At: now, Results: results}
}

// unwrapContext avoids "context "x": context "x": ..." when the lister
// already named the context.
func unwrapContext(err error, kc string) error {
	prefix := fmt.Sprintf("context %q: ", kc)
	if msg := err.Error(); len(msg) > len(prefix) && msg[:len(prefix)] == prefix {
		return trimmed{msg: msg[len(prefix):], err: err}
	}
	return err
}

type trimmed struct {
	msg string
	err error
}

func (t trimmed) Error() string { return t.msg }
func (t trimmed) Unwrap() error { return t.err }
