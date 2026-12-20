// Package access asks the API server what the signed-in user may do, with
// SelfSubjectAccessReview, so interfaces can grey out actions up front.
// Kubernetes RBAC stays the only permission model: these answers only shape
// the interface, and every change is still checked by the API server.
package access

import (
	"context"
	"sync"

	authv1 "k8s.io/api/authorization/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Check is one question: may I Verb Resource (in Group) in Namespace?
type Check struct {
	Key       string `json:"key"`
	Verb      string `json:"verb"`
	Group     string `json:"group"`
	Resource  string `json:"resource"`
	Namespace string `json:"namespace"`
	Name      string `json:"name,omitempty"`
}

// Result is the answer to one Check.
type Result struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason,omitempty"`
}

const cnpgGroup = "postgresql.cnpg.io"

// ClusterChecks are the questions behind the actions on one cluster.
func ClusterChecks(namespace, cluster string) []Check {
	return []Check{
		{Key: "restore", Verb: "create", Group: cnpgGroup, Resource: "clusters", Namespace: namespace},
		{Key: "createDatabase", Verb: "create", Group: cnpgGroup, Resource: "databases", Namespace: namespace},
		{Key: "dropDatabase", Verb: "delete", Group: cnpgGroup, Resource: "databases", Namespace: namespace},
		{Key: "createRole", Verb: "create", Group: cnpgGroup, Resource: "databaseroles", Namespace: namespace},
		{Key: "dropRole", Verb: "delete", Group: cnpgGroup, Resource: "databaseroles", Namespace: namespace},
		{Key: "editCluster", Verb: "patch", Group: cnpgGroup, Resource: "clusters", Namespace: namespace, Name: cluster},
		{Key: "listBackups", Verb: "list", Group: cnpgGroup, Resource: "backups", Namespace: namespace},
		{Key: "listEvents", Verb: "list", Group: "", Resource: "events", Namespace: namespace},
	}
}

// Review answers every check concurrently. A check that cannot be asked
// reports not allowed, with the error as the reason.
func Review(ctx context.Context, c client.Client, checks []Check) map[string]Result {
	out := make(map[string]Result, len(checks))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, ch := range checks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := review(ctx, c, ch)
			mu.Lock()
			out[ch.Key] = r
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

func review(ctx context.Context, c client.Client, ch Check) Result {
	ssar := &authv1.SelfSubjectAccessReview{
		Spec: authv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authv1.ResourceAttributes{
				Namespace: ch.Namespace,
				Verb:      ch.Verb,
				Group:     ch.Group,
				Resource:  ch.Resource,
				Name:      ch.Name,
			},
		},
	}
	if err := c.Create(ctx, ssar); err != nil {
		return Result{Reason: "could not ask the API server: " + err.Error()}
	}
	r := Result{Allowed: ssar.Status.Allowed, Reason: ssar.Status.Reason}
	if !r.Allowed && r.Reason == "" {
		r.Reason = "Kubernetes RBAC does not allow " + ch.Verb + " on " + ch.Resource
	}
	return r
}
