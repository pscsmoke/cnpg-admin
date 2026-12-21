//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
)

const version = "SELECT current_setting('server_version_num')::int / 10000"

// TestUpgrades goes from 17.6 to the newest 17, then to 18 in place with
// pg_upgrade, archiving to a new server name, and restores the result.
func TestUpgrades(t *testing.T) {
	e := newEnv(t)
	e.createStore("store")
	e.run("cluster", "create", "pg", "--instances", "2", "--image", pgOld, "--backup", "plugin", "--object-store", "store", "--yes")
	pod := e.waitHealthy("pg", 2, readyWait).Status.CurrentPrimary
	e.wantSQL(pod, "app", "SHOW server_version_num", "170006")
	e.sql(pod, "app", "CREATE TABLE t (id int); INSERT INTO t VALUES (1), (2)")

	onImage := func(suffix string) func(*cnpgv1.Cluster) error {
		return func(cl *cnpgv1.Cluster) error {
			if !strings.HasSuffix(cl.Status.Image, suffix) {
				return fmt.Errorf("on image %s", cl.Status.Image)
			}
			for _, p := range e.podImages("pg") {
				if !strings.HasSuffix(p, suffix) {
					return fmt.Errorf("a pod is on %s", p)
				}
			}
			return nil
		}
	}

	e.run("cluster", "upgrade", "pg", "--version", "17", "--yes")
	pod = e.waitHealthy("pg", 2, readyWait, onImage(":17-standard-trixie")).Status.CurrentPrimary
	e.wantSQL(pod, "app", "SELECT current_setting('server_version_num')::int > 170006", "t")
	e.wantSQL(pod, "app", ids, "1,2")
	e.backUp("pg", "before-major")

	e.run("cluster", "upgrade", "pg", "--version", "18", "--server-name", "pg-18", "--yes")
	pod = e.waitHealthy("pg", 2, readyWait, onImage(":18-standard-trixie"), func(cl *cnpgv1.Cluster) error {
		if i := cl.Status.PGDataImageInfo; i == nil || i.MajorVersion != 18 {
			return fmt.Errorf("data directory is %+v", i)
		}
		return nil
	}).Status.CurrentPrimary
	for p := range e.pods("pg") {
		e.eventuallySQL(p, "app", version, "18")
		e.eventuallySQL(p, "app", ids, "1,2")
	}

	// Backups of the new major go to the new server name and restore.
	e.backUp("pg", "after-major")
	e.sql(pod, "app", "INSERT INTO t VALUES (3)")
	e.archiveWAL(pod)
	e.run("cluster", "restore", "copy18", "--from", "pg", "--instances", "1", "--yes")
	copy18 := e.waitHealthy("copy18", 1, readyWait).Status.CurrentPrimary
	e.wantSQL(copy18, "app", version, "18")
	e.wantSQL(copy18, "app", ids, "1,2,3")
}
