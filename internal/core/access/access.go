// Package access asks the API server what the signed-in user may do, with
// SelfSubjectAccessReview, so interfaces can grey out actions up front.
// Kubernetes RBAC stays the only permission model: these answers only shape
// the interface, and every change is still checked by the API server.
package access

import (
	"context"
	"strings"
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

const (
	cnpgGroup   = "postgresql.cnpg.io"
	barmanGroup = "barmancloud.cnpg.io"
)

// ClusterChecks are the questions behind the actions on one cluster.
// appSecret and superuserSecret name the credential Secrets; an empty name
// asks about every Secret in the namespace, and superuser is skipped when
// superuserSecret is "-" (superuser access off).
func ClusterChecks(namespace, cluster, appSecret, superuserSecret string) []Check {
	checks := []Check{
		{Key: "restore", Verb: "create", Group: cnpgGroup, Resource: "clusters", Namespace: namespace},
		{Key: "createDatabase", Verb: "create", Group: cnpgGroup, Resource: "databases", Namespace: namespace},
		{Key: "dropDatabase", Verb: "delete", Group: cnpgGroup, Resource: "databases", Namespace: namespace},
		{Key: "editDatabase", Verb: "patch", Group: cnpgGroup, Resource: "databases", Namespace: namespace},
		{Key: "createRole", Verb: "create", Group: cnpgGroup, Resource: "databaseroles", Namespace: namespace},
		{Key: "dropRole", Verb: "delete", Group: cnpgGroup, Resource: "databaseroles", Namespace: namespace},
		{Key: "editCluster", Verb: "patch", Group: cnpgGroup, Resource: "clusters", Namespace: namespace, Name: cluster},
		{Key: "listBackups", Verb: "list", Group: cnpgGroup, Resource: "backups", Namespace: namespace},
		{Key: "listEvents", Verb: "list", Group: "", Resource: "events", Namespace: namespace},
		{Key: "backup", Verb: "create", Group: cnpgGroup, Resource: "backups", Namespace: namespace},
		{Key: "listSchedules", Verb: "list", Group: cnpgGroup, Resource: "scheduledbackups", Namespace: namespace},
		{Key: "createSchedule", Verb: "create", Group: cnpgGroup, Resource: "scheduledbackups", Namespace: namespace},
		{Key: "editSchedule", Verb: "patch", Group: cnpgGroup, Resource: "scheduledbackups", Namespace: namespace},
		{Key: "deleteSchedule", Verb: "delete", Group: cnpgGroup, Resource: "scheduledbackups", Namespace: namespace},
		{Key: "deleteBackup", Verb: "delete", Group: cnpgGroup, Resource: "backups", Namespace: namespace},
		// Backup targets: Barman Cloud plugin ObjectStores (and the
		// credentials Secret a new one may come with). Retention on the
		// plugin is set on the ObjectStore too.
		{Key: "listObjectStores", Verb: "list", Group: barmanGroup, Resource: "objectstores", Namespace: namespace},
		{Key: "createObjectStore", Verb: "create", Group: barmanGroup, Resource: "objectstores", Namespace: namespace},
		{Key: "editObjectStore", Verb: "patch", Group: barmanGroup, Resource: "objectstores", Namespace: namespace},
		{Key: "deleteObjectStore", Verb: "delete", Group: barmanGroup, Resource: "objectstores", Namespace: namespace},
		{Key: "createSecret", Verb: "create", Group: "", Resource: "secrets", Namespace: namespace},
		{Key: "switchover", Verb: "patch", Group: cnpgGroup, Resource: "clusters/status", Namespace: namespace, Name: cluster},
		{Key: "scale", Verb: "patch", Group: cnpgGroup, Resource: "clusters", Namespace: namespace, Name: cluster},
		// Hibernation, fencing, the rolling restart and replica cluster
		// promotion patch the Cluster; restarting the primary patches its
		// status; restarting a replica deletes its pod.
		{Key: "lifecycle", Verb: "patch", Group: cnpgGroup, Resource: "clusters", Namespace: namespace, Name: cluster},
		{Key: "deleteCluster", Verb: "delete", Group: cnpgGroup, Resource: "clusters", Namespace: namespace, Name: cluster},
		{Key: "restartPrimary", Verb: "patch", Group: cnpgGroup, Resource: "clusters/status", Namespace: namespace, Name: cluster},
		{Key: "restartPod", Verb: "delete", Group: "", Resource: "pods", Namespace: namespace},
		// Destroying an instance deletes its pod and jobs and deletes (or,
		// keeping them, patches) its PersistentVolumeClaims.
		{Key: "destroyInstance", Verb: "delete", Group: "", Resource: "persistentvolumeclaims", Namespace: namespace},
		{Key: "detachVolume", Verb: "patch", Group: "", Resource: "persistentvolumeclaims", Namespace: namespace},
		{Key: "listPoolers", Verb: "list", Group: cnpgGroup, Resource: "poolers", Namespace: namespace},
		{Key: "createPooler", Verb: "create", Group: cnpgGroup, Resource: "poolers", Namespace: namespace},
		{Key: "editPooler", Verb: "patch", Group: cnpgGroup, Resource: "poolers", Namespace: namespace},
		{Key: "deletePooler", Verb: "delete", Group: cnpgGroup, Resource: "poolers", Namespace: namespace},
		// Logical replication; a subscription from a new source also patches the Cluster.
		{Key: "listPublications", Verb: "list", Group: cnpgGroup, Resource: "publications", Namespace: namespace},
		{Key: "createPublication", Verb: "create", Group: cnpgGroup, Resource: "publications", Namespace: namespace},
		{Key: "dropPublication", Verb: "delete", Group: cnpgGroup, Resource: "publications", Namespace: namespace},
		{Key: "listSubscriptions", Verb: "list", Group: cnpgGroup, Resource: "subscriptions", Namespace: namespace},
		{Key: "createSubscription", Verb: "create", Group: cnpgGroup, Resource: "subscriptions", Namespace: namespace},
		{Key: "dropSubscription", Verb: "delete", Group: cnpgGroup, Resource: "subscriptions", Namespace: namespace},
		// Foreign data wrappers and servers patch the Database resource.
		{Key: "editForeignData", Verb: "patch", Group: cnpgGroup, Resource: "databases", Namespace: namespace},
		// An in-place upgrade patches the Cluster; one by import creates one.
		{Key: "createCatalog", Verb: "create", Group: cnpgGroup, Resource: "imagecatalogs", Namespace: namespace},
		{Key: "editCatalog", Verb: "patch", Group: cnpgGroup, Resource: "imagecatalogs", Namespace: namespace},
		{Key: "editClusterCatalog", Verb: "patch", Group: cnpgGroup, Resource: "clusterimagecatalogs"},
		{Key: "upgrade", Verb: "patch", Group: cnpgGroup, Resource: "clusters", Namespace: namespace, Name: cluster},
		{Key: "logs", Verb: "get", Group: "", Resource: "pods/log", Namespace: namespace},
		{Key: "metrics", Verb: "get", Group: "", Resource: "pods/proxy", Namespace: namespace},
		{Key: "createJob", Verb: "create", Group: "batch", Resource: "jobs", Namespace: namespace},
		{Key: "createCronJob", Verb: "create", Group: "batch", Resource: "cronjobs", Namespace: namespace},
		// Inspection runs fixed read-only queries with psql over pods/exec;
		// the query console port-forwards and reads its role's Secret.
		{Key: "inspect", Verb: "create", Group: "", Resource: "pods/exec", Namespace: namespace},
		{Key: "console", Verb: "create", Group: "", Resource: "pods/portforward", Namespace: namespace},
		{Key: "consoleSecret", Verb: "get", Group: "", Resource: "secrets", Namespace: namespace, Name: cluster + "-cnpg-admin-readonly"},
		{Key: "consoleSetup", Verb: "create", Group: "", Resource: "secrets", Namespace: namespace},
		// Client certificates: listing reads every Secret in the namespace;
		// issuing creates one, renewing updates it, revoking deletes it.
		{Key: "listClientCerts", Verb: "list", Group: "", Resource: "secrets", Namespace: namespace},
		{Key: "issueClientCert", Verb: "create", Group: "", Resource: "secrets", Namespace: namespace},
		{Key: "renewClientCert", Verb: "update", Group: "", Resource: "secrets", Namespace: namespace},
		{Key: "revokeClientCert", Verb: "delete", Group: "", Resource: "secrets", Namespace: namespace},
		{Key: "autoClientCert", Verb: "patch", Group: cnpgGroup, Resource: "databaseroles", Namespace: namespace},
		{Key: "appCredentials", Verb: "get", Group: "", Resource: "secrets", Namespace: namespace, Name: appSecret},
	}
	if superuserSecret != "-" {
		checks = append(checks, Check{Key: "superuserCredentials", Verb: "get", Group: "", Resource: "secrets", Namespace: namespace, Name: superuserSecret})
	}
	return checks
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
	// "pods/log" is resource pods, subresource log.
	res, sub, _ := strings.Cut(ch.Resource, "/")
	ssar := &authv1.SelfSubjectAccessReview{
		Spec: authv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authv1.ResourceAttributes{
				Namespace:   ch.Namespace,
				Verb:        ch.Verb,
				Group:       ch.Group,
				Resource:    res,
				Subresource: sub,
				Name:        ch.Name,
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
