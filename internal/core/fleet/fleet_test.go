package fleet

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pscsmoke/cnpg-admin/internal/core/cluster"
)

func TestFetchKeepsGoodContextsWhenOneFails(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	list := func(_ context.Context, kc string, _ time.Time) ([]cluster.Summary, error) {
		switch kc {
		case "broken":
			return nil, errors.New(`context "broken": connection refused`)
		case "empty":
			return nil, nil
		}
		return []cluster.Summary{{Context: kc, Name: "pg", Health: cluster.Healthy}, {Context: kc, Name: "pg2", Health: cluster.Degraded}}, nil
	}
	snap := Fetch(context.Background(), []string{"prod", "broken", "empty", "dev"}, list, Options{}, now)

	if !snap.At.Equal(now) {
		t.Errorf("At = %v", snap.At)
	}
	var names []string
	for _, r := range snap.Results {
		names = append(names, r.Context)
	}
	if got := strings.Join(names, ","); got != "broken,dev,empty,prod" {
		t.Errorf("results not sorted by context: %s", got)
	}
	if n := len(snap.Clusters()); n != 4 {
		t.Errorf("Clusters() = %d, want 4", n)
	}
	failed := snap.Failed()
	if len(failed) != 1 || failed[0].Context != "broken" {
		t.Fatalf("Failed() = %+v", failed)
	}
	if got := failed[0].Err.Error(); got != `context "broken": connection refused` {
		t.Errorf("error repeats the context name: %q", got)
	}
	c := snap.Counts()
	if c[cluster.Healthy] != 2 || c[cluster.Degraded] != 2 {
		t.Errorf("Counts() = %v", c)
	}
}

func TestFetchTimesOutSlowContext(t *testing.T) {
	list := func(ctx context.Context, kc string, _ time.Time) ([]cluster.Summary, error) {
		if kc == "slow" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return []cluster.Summary{{Context: kc, Name: "pg"}}, nil
	}
	start := time.Now()
	snap := Fetch(context.Background(), []string{"slow", "fast"}, list, Options{Timeout: 50 * time.Millisecond}, time.Now())
	if time.Since(start) > 2*time.Second {
		t.Fatal("Fetch waited past the timeout")
	}
	failed := snap.Failed()
	if len(failed) != 1 || !errors.Is(failed[0].Err, context.DeadlineExceeded) {
		t.Fatalf("Failed() = %+v", failed)
	}
	if !strings.Contains(failed[0].Err.Error(), `context "slow"`) {
		t.Errorf("error does not name the context: %v", failed[0].Err)
	}
	if len(snap.Clusters()) != 1 {
		t.Errorf("fast context's cluster missing")
	}
}

func TestFetchCapsParallelism(t *testing.T) {
	var running, peak atomic.Int32
	list := func(_ context.Context, kc string, _ time.Time) ([]cluster.Summary, error) {
		n := running.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		running.Add(-1)
		return nil, nil
	}
	ctxs := []string{"a", "b", "c", "d", "e", "f"}
	Fetch(context.Background(), ctxs, list, Options{Parallel: 2}, time.Now())
	if p := peak.Load(); p > 2 {
		t.Errorf("peak concurrency %d, want <= 2", p)
	}
}
