//go:build e2e

package e2e

import (
	"fmt"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

const ids = "SELECT coalesce(string_agg(id::text, ',' ORDER BY id), '') FROM t"

// createStore makes an ObjectStore on the test S3 server.
func (e *env) createStore(name string) {
	e.t.Helper()
	out, errOut, code := e.tryEnv([]string{"ACCESS_KEY_ID=e2e-access", "ACCESS_SECRET_KEY=e2e-secret-key"},
		"backup", "target", "create", name, "--destination", "s3://backups/"+e.ns,
		"--endpoint", "http://s3.s3:7070", "--credentials-from-env", "--yes")
	if code != 0 {
		e.t.Fatalf("backup target create: exit %d\n%s%s", code, out, errOut)
	}
}

// backUp takes a backup with the CLI and waits for it to complete.
func (e *env) backUp(cluster, name string) {
	e.t.Helper()
	e.run("backup", "create", cluster, "--name", name, "--yes")
	e.eventually("backup "+name, changeWait, func() error {
		out, err := e.kubectl("get", "backup", name, "-o", "jsonpath={.status.phase} {.status.error}").Output()
		if err != nil {
			return err
		}
		if phase := string(out); phase != "completed " {
			return fmt.Errorf("phase %s", phase)
		}
		return nil
	})
}

// archiveWAL closes the current WAL file and waits until it is archived, so
// a restore can see everything written so far.
func (e *env) archiveWAL(pod string) {
	e.t.Helper()
	wal := e.sql(pod, "postgres", "SELECT pg_walfile_name(pg_switch_wal())")
	e.eventuallySQL(pod, "postgres", fmt.Sprintf("SELECT last_archived_wal >= '%s' FROM pg_stat_archiver", wal), "t")
}

// TestBackupAndRestore restores to the latest point, to a point in time, and
// from the object store after the source cluster is gone.
func TestBackupAndRestore(t *testing.T) {
	e := newEnv(t)
	e.createStore("store")
	e.run("cluster", "create", "src", "--image", pgNew, "--backup", "plugin", "--object-store", "store", "--yes")
	pod := e.waitHealthy("src", 1, readyWait).Status.CurrentPrimary

	e.sql(pod, "app", "CREATE TABLE t (id int); INSERT INTO t VALUES (1)")
	e.backUp("src", "base")
	e.sql(pod, "app", "INSERT INTO t VALUES (2)")
	// Leave a gap on both sides of the target so commit times are clear of it.
	target := e.sql(pod, "app", "SELECT pg_sleep(2); SELECT to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"'); SELECT pg_sleep(2)")
	e.sql(pod, "app", "INSERT INTO t VALUES (3)")
	e.archiveWAL(pod)

	e.run("cluster", "restore", "latest", "--from", "src", "--yes")
	e.run("cluster", "restore", "pitr", "--from", "src", "--target-time", target, "--yes")
	latest := e.waitHealthy("latest", 1, readyWait).Status.CurrentPrimary
	pitr := e.waitHealthy("pitr", 1, readyWait).Status.CurrentPrimary
	e.wantSQL(latest, "app", ids, "1,2,3")
	e.wantSQL(pitr, "app", ids, "1,2")
	e.wantSQL(pod, "app", ids, "1,2,3") // the source is untouched

	// The source is gone: only the bucket is left.
	e.run("cluster", "delete", "src", "--yes")
	e.eventually("src deleted", changeWait, func() error {
		if _, err := e.getCluster("src"); !apierrors.IsNotFound(err) {
			return fmt.Errorf("still there (err %v)", err)
		}
		return nil
	})
	e.run("cluster", "restore", "rescued", "--object-store", "store", "--server-name", "src", "--storage-size", "1Gi", "--image", pgNew, "--yes")
	rescued := e.waitHealthy("rescued", 1, readyWait).Status.CurrentPrimary
	e.wantSQL(rescued, "app", ids, "1,2,3")
}
