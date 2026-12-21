package podlog

import (
	"context"
	"fmt"
	"io"
	"sort"
	"sync"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// AllResult is the logs of every instance, merged by time.
type AllResult struct {
	Instances []string `json:"instances"`
	// Lines are in time order across instances; each carries its Pod.
	Lines []Line `json:"lines"`
	// Errors are the instances that could not be read, by pod name.
	Errors map[string]string `json:"errors,omitempty"`
	At     time.Time         `json:"at"`
}

// Instances returns the pods of a cluster's instances, the primary first.
// Pods that exist but are not yet in the status are included too.
func Instances(ctx context.Context, c client.Reader, namespace, cluster string) ([]string, error) {
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: cluster}, &cl); err != nil {
		return nil, fmt.Errorf("reading cluster %s/%s: %w", namespace, cluster, err)
	}
	seen := map[string]bool{}
	var out []string
	add := func(n string) {
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	add(cl.Status.CurrentPrimary)
	names := append([]string(nil), cl.Status.InstanceNames...)
	var pods corev1.PodList
	if err := c.List(ctx, &pods, client.InNamespace(namespace), client.MatchingLabels{"cnpg.io/cluster": cluster, "cnpg.io/podRole": "instance"}); err == nil {
		for _, p := range pods.Items {
			names = append(names, p.Name)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		add(n)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("cluster %s has no instances yet", cl.Name)
	}
	return out, nil
}

// ReadAll returns the tail of every instance's log, merged into one list in
// time order. An instance that cannot be read is reported in Errors; the
// read fails only when none can be.
func ReadAll(ctx context.Context, cs kubernetes.Interface, c client.Reader, req Request, now time.Time) (*AllResult, error) {
	req.Follow = false
	if req.Tail < 0 || req.Tail > 2000 {
		req.Tail = 2000 // per instance: a page, not an export
	}
	pods, err := Instances(ctx, c, req.Namespace, req.Cluster)
	if err != nil {
		return nil, err
	}
	per := make([][]Line, len(pods))
	errs := make([]error, len(pods))
	var wg sync.WaitGroup
	for i, pod := range pods {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rc, err := cs.CoreV1().Pods(req.Namespace).GetLogs(pod, options(req)).Stream(ctx)
			if err != nil {
				errs[i] = err
				return
			}
			defer rc.Close()
			errs[i] = Scan(rc, func(l Line) {
				l.Pod = pod
				per[i] = append(per[i], l)
			})
		}()
	}
	wg.Wait()
	res := &AllResult{Instances: pods, At: now}
	failed := 0
	for i, e := range errs {
		if e != nil {
			failed++
			if res.Errors == nil {
				res.Errors = map[string]string{}
			}
			res.Errors[pods[i]] = e.Error()
		}
	}
	if failed == len(pods) {
		return nil, fmt.Errorf("no instance log could be read; %s: %s", pods[0], res.Errors[pods[0]])
	}
	res.Lines = Merge(per...)
	return res, nil
}

// Merge interleaves several logs, each already in order, by time. A line
// without a time stays right after the line before it in its own log.
func Merge(logs ...[]Line) []Line {
	n := 0
	for _, l := range logs {
		n += len(l)
	}
	out := make([]Line, 0, n)
	idx := make([]int, len(logs))
	last := make([]time.Time, len(logs))
	key := func(i int) time.Time {
		if t := logs[i][idx[i]].at; !t.IsZero() {
			return t
		}
		return last[i]
	}
	for len(out) < n {
		best := -1
		for i := range logs {
			if idx[i] >= len(logs[i]) {
				continue
			}
			if best < 0 || key(i).Before(key(best)) {
				best = i
			}
		}
		l := logs[best][idx[best]]
		if !l.at.IsZero() {
			last[best] = l.at
		}
		out = append(out, l)
		idx[best]++
	}
	return out
}

// Follow streams every instance's log at once and calls each for every line
// as it arrives, with Pod set. It returns when ctx ends or every stream
// closes. each is never called concurrently.
func Follow(ctx context.Context, cs kubernetes.Interface, c client.Reader, req Request, pods []string, each func(Line), onErr func(pod string, err error)) {
	req.Follow = true
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, pod := range pods {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rc, err := cs.CoreV1().Pods(req.Namespace).GetLogs(pod, options(req)).Stream(ctx)
			if err != nil {
				mu.Lock()
				onErr(pod, err)
				mu.Unlock()
				return
			}
			defer rc.Close()
			stop := context.AfterFunc(ctx, func() { rc.Close() })
			defer stop()
			if err := Scan(rc, func(l Line) {
				l.Pod = pod
				mu.Lock()
				each(l)
				mu.Unlock()
			}); err != nil && ctx.Err() == nil && err != io.EOF {
				mu.Lock()
				onErr(pod, err)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
}
