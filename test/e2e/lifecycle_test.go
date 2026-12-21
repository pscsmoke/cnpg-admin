//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// TestHALifecycle takes one HA cluster through the day-to-day operations and
// checks that its data survives each of them.
func TestHALifecycle(t *testing.T) {
	e := newEnv(t)

	create := []string{"cluster", "create", "pg", "--preset", "ha", "--image", pgNew, "--storage-size", "1Gi", "--wal-size", "1Gi"}
	e.run(append(create, "--dry-run")...)
	if _, err := e.getCluster("pg"); !apierrors.IsNotFound(err) {
		t.Fatalf("--dry-run left a cluster behind (err %v)", err)
	}
	e.run(append(create, "--yes")...)
	cl := e.waitHealthy("pg", 3, readyWait)
	primary := cl.Status.CurrentPrimary
	e.sql(primary, "app", "CREATE TABLE keep (id int); INSERT INTO keep SELECT generate_series(1, 100); GRANT SELECT ON keep TO app;")
	const count = "SELECT count(*) FROM keep"

	var rows []struct {
		Name           string `json:"name"`
		Health         string `json:"health"`
		Primary        string `json:"primary"`
		ReadyInstances int    `json:"readyInstances"`
	}
	e.runJSON(&rows, "cluster", "list")
	if len(rows) != 1 || rows[0].Name != "pg" || rows[0].Health != "Healthy" || rows[0].Primary != primary || rows[0].ReadyInstances != 3 {
		t.Fatalf("cluster list = %+v", rows)
	}

	// Credentials: the revealed URI logs in through the rw service.
	var cred struct {
		URI string `json:"uri"`
	}
	e.runJSON(&cred, "cluster", "credentials", "pg", "--reveal")
	out, err := e.kubectl("exec", primary, "-c", "postgres", "--", "psql", cred.URI, "-qAtXc", count).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "100" {
		t.Fatalf("login with the revealed credentials: %v: %s", err, out)
	}

	// Switchover.
	target := "pg-2"
	if primary == target {
		target = "pg-1"
	}
	e.run("cluster", "switchover", "pg", "--to", target, "--yes")
	e.waitHealthy("pg", 3, changeWait, func(cl *cnpgv1.Cluster) error {
		if cl.Status.CurrentPrimary != target {
			return fmt.Errorf("primary is %s", cl.Status.CurrentPrimary)
		}
		return nil
	})
	e.wantSQL(target, "app", "SELECT pg_is_in_recovery()", "f")
	e.eventuallySQL(primary, "app", "SELECT pg_is_in_recovery()", "t")
	e.wantSQL(target, "app", count, "100")

	// Fence a replica: its PostgreSQL stops and the pod stays.
	uid := e.pods("pg")[primary]
	e.run("cluster", "fence", "pg", primary, "--yes")
	e.eventually("fenced instance stops", changeWait, func() error {
		if _, err := e.trySQL(primary, "app", "SELECT 1"); err == nil {
			return fmt.Errorf("%s still answers", primary)
		}
		return nil
	})
	if got := e.pods("pg")[primary]; got != uid {
		t.Fatalf("fencing replaced pod %s", primary)
	}
	e.run("cluster", "unfence", "pg", primary, "--yes")
	e.eventuallySQL(primary, "app", count, "100")
	e.waitHealthy("pg", 3, changeWait)

	// Scale down removes a replica and its volumes, then back up.
	e.run("cluster", "scale", "pg", "--instances", "2", "--yes")
	e.waitHealthy("pg", 2, changeWait)
	e.eventually("replica and its volumes gone", changeWait, func() error {
		pods, pvcs := len(e.pods("pg")), e.volumes()
		if pods != 2 || pvcs != 4 { // data and WAL for each instance
			return fmt.Errorf("%d pods, %d volumes", pods, pvcs)
		}
		return nil
	})
	e.wantSQL(e.cluster("pg").Status.CurrentPrimary, "app", count, "100")
	e.run("cluster", "scale", "pg", "--instances", "3", "--yes")
	e.waitHealthy("pg", 3, changeWait)

	// Rolling restart replaces or restarts every instance.
	started := map[string]string{}
	const startTime = "SELECT pg_postmaster_start_time()"
	for pod := range e.pods("pg") {
		started[pod] = e.sql(pod, "postgres", startTime)
	}
	e.run("cluster", "restart", "pg", "--yes")
	for pod, before := range started {
		e.eventually(pod+" restarted", changeWait, func() error {
			now, err := e.trySQL(pod, "postgres", startTime)
			if err == nil && now == before {
				err = fmt.Errorf("still up since %s", before)
			}
			return err
		})
	}
	e.waitHealthy("pg", 3, changeWait)

	// Hibernate keeps the volumes, wake brings the data back.
	e.run("cluster", "hibernate", "pg", "--yes")
	e.eventually("hibernated", changeWait, func() error {
		if n := len(e.pods("pg")); n != 0 {
			return fmt.Errorf("%d pods left", n)
		}
		return nil
	})
	e.run("cluster", "wake", "pg", "--yes")
	cl = e.waitHealthy("pg", 3, changeWait)
	e.wantSQL(cl.Status.CurrentPrimary, "app", count, "100")

	// Delete takes the volumes with it.
	e.run("cluster", "delete", "pg", "--yes")
	e.eventually("cluster and volumes deleted", changeWait, func() error {
		if _, err := e.getCluster("pg"); !apierrors.IsNotFound(err) {
			return fmt.Errorf("cluster still there (err %v)", err)
		}
		if n := e.volumes(); n != 0 {
			return fmt.Errorf("%d volumes left", n)
		}
		return nil
	})
}
