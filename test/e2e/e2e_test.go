//go:build e2e

// Package e2e runs the CLI against a real Kubernetes cluster with the
// CloudNativePG operator installed, such as kind in the E2E workflow
// (.github/workflows/e2e.yml). It creates, changes and deletes a cluster in
// the namespace E2E_NAMESPACE (default cnpg-admin-e2e), so never point it at
// a cluster you care about. Run with `make test-e2e`.
package e2e

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/cli"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

const (
	clusterName = "pg"
	// The cluster runs a trixie image so that extension images built on
	// trixie match its system libraries.
	image       = "ghcr.io/cloudnative-pg/postgresql:18-minimal-trixie"
	vectorImage = "ghcr.io/cloudnative-pg/pgvector:0.8.7-18-trixie"
	healthy     = "Cluster in healthy state"
)

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// run executes one cnpg-admin command in process, as a user would.
func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	cmd := cli.NewRootCommand(&out, &errOut)
	cmd.SetArgs(args)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	err := cmd.ExecuteContext(ctx)
	t.Logf("$ cnpg-admin %s\n%s%s", strings.Join(args, " "), out.String(), errOut.String())
	if err != nil {
		return out.String(), fmt.Errorf("%v: %s", err, errOut.String())
	}
	return out.String(), nil
}

func must(t *testing.T, args ...string) string {
	t.Helper()
	out, err := run(t, args...)
	if err != nil {
		t.Fatalf("cnpg-admin %s: %v", strings.Join(args, " "), err)
	}
	return out
}

// eventually retries fn every few seconds until it returns nil or the time
// runs out.
func eventually(t *testing.T, timeout time.Duration, what string, fn func() error) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var err error
	for {
		if err = fn(); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: still failing after %s: %v", what, timeout, err)
		}
		time.Sleep(5 * time.Second)
	}
}

type suite struct {
	t  *testing.T
	c  client.Client
	ns string
}

func (s *suite) cluster() (*cnpgv1.Cluster, error) {
	var cl cnpgv1.Cluster
	err := s.c.Get(context.Background(), client.ObjectKey{Namespace: s.ns, Name: clusterName}, &cl)
	return &cl, err
}

// waitHealthy waits for the cluster to be healthy with want instances ready
// and, when primary is set, that instance as the primary.
func (s *suite) waitHealthy(want int, primary string) {
	s.t.Helper()
	eventually(s.t, 15*time.Minute, "cluster healthy", func() error {
		cl, err := s.cluster()
		if err != nil {
			return err
		}
		st := cl.Status
		switch {
		case st.Phase != healthy:
			return fmt.Errorf("phase %q (%s)", st.Phase, st.PhaseReason)
		case st.ReadyInstances != want:
			return fmt.Errorf("%d of %d instances ready", st.ReadyInstances, want)
		case primary != "" && st.CurrentPrimary != primary:
			return fmt.Errorf("primary is %s, want %s", st.CurrentPrimary, primary)
		case st.CurrentPrimary != st.TargetPrimary:
			return fmt.Errorf("switching primary to %s", st.TargetPrimary)
		}
		return nil
	})
}

func newSuite(t *testing.T) *suite {
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(), nil).ClientConfig()
	if err != nil {
		t.Fatalf("kubeconfig: %v", err)
	}
	scheme, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	s := &suite{t: t, c: c, ns: env("E2E_NAMESPACE", "cnpg-admin-e2e")}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: s.ns}}
	if err := c.Create(context.Background(), ns); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatalf("namespace: %v", err)
	}
	if _, err := s.cluster(); err == nil {
		t.Fatalf("cluster %s/%s already exists; E2E_NAMESPACE must be a scratch namespace", s.ns, clusterName)
	}
	return s
}

// TestLifecycle walks one cluster through the day-to-day operations against
// the real operator: create, databases and roles, read-only inspection,
// switchover, scale, config, restart, hibernation and delete.
func TestLifecycle(t *testing.T) {
	s := newSuite(t)
	n := []string{"-n", s.ns}
	with := func(args ...string) []string { return append(args, n...) }

	t.Run("create", func(t *testing.T) {
		must(t, with("cluster", "create", clusterName, "--preset", "dev", "--instances", "2", "--image", image, "--storage-size", "1Gi", "--yes")...)
		s.waitHealthy(2, "")
		out := must(t, with("cluster", "list")...)
		if !strings.Contains(out, clusterName) || !strings.Contains(out, "Healthy") {
			t.Fatalf("cluster list does not show %s as Healthy:\n%s", clusterName, out)
		}
		must(t, with("cluster", "check", clusterName)...)
		must(t, with("cluster", "replication", clusterName)...)
	})
	if t.Failed() {
		t.FailNow()
	}

	t.Run("roles and databases", func(t *testing.T) {
		must(t, with("role", "create", "shop_owner", "-c", clusterName, "--login", "--yes")...)
		must(t, with("database", "create", "shop", "-c", clusterName, "--owner", "shop_owner", "--yes")...)
		eventually(t, 3*time.Minute, "database applied", func() error {
			var db cnpgv1.Database
			if err := s.c.Get(context.Background(), client.ObjectKey{Namespace: s.ns, Name: clusterName + "-shop"}, &db); err != nil {
				return err
			}
			if db.Status.Applied == nil || !*db.Status.Applied {
				return fmt.Errorf("not applied yet: %s", db.Status.Message)
			}
			return nil
		})
		eventually(t, 2*time.Minute, "database inspect", func() error {
			out, err := run(t, with("database", "inspect", "-c", clusterName)...)
			if err == nil && !strings.Contains(out, "shop") {
				err = fmt.Errorf("shop not listed")
			}
			return err
		})
		must(t, with("database", "drift", "-c", clusterName)...)
		must(t, with("database", "list", "-c", clusterName)...)
		must(t, with("role", "list", "-c", clusterName)...)
	})

	t.Run("activity", func(t *testing.T) {
		must(t, with("cluster", "sessions", clusterName, "--idle")...)
		// pg_stat_statements is not set up yet: the command explains how.
		must(t, with("cluster", "statements", clusterName)...)
		must(t, with("metrics", clusterName)...)
		must(t, with("cluster", "tune", clusterName)...)
		must(t, with("cluster", "logs", clusterName, "--tail", "20")...)
	})

	t.Run("config", func(t *testing.T) {
		must(t, with("cluster", "config", "set", clusterName, "pg_stat_statements.max=2000", "log_min_duration_statement=1000", "--yes")...)
		eventually(t, 10*time.Minute, "pg_stat_statements available", func() error {
			out, err := run(t, with("cluster", "statements", clusterName, "-o", "json")...)
			if err == nil && !strings.Contains(out, `"available": true`) {
				err = fmt.Errorf("not available yet")
			}
			return err
		})
		s.waitHealthy(2, "")
		must(t, with("cluster", "config", "show", clusterName)...)
	})

	t.Run("switchover", func(t *testing.T) {
		cl, err := s.cluster()
		if err != nil {
			t.Fatal(err)
		}
		target := clusterName + "-2"
		if cl.Status.CurrentPrimary == target {
			target = clusterName + "-1"
		}
		must(t, with("cluster", "switchover", clusterName, "--to", target, "--yes")...)
		s.waitHealthy(2, target)
	})

	t.Run("scale", func(t *testing.T) {
		must(t, with("cluster", "scale", clusterName, "--instances", "3", "--yes")...)
		s.waitHealthy(3, "")
		must(t, with("cluster", "replication", clusterName)...)
		must(t, with("cluster", "scale", clusterName, "--instances", "2", "--yes")...)
		s.waitHealthy(2, "")
	})

	t.Run("restart", func(t *testing.T) {
		before, err := s.cluster()
		if err != nil {
			t.Fatal(err)
		}
		must(t, with("cluster", "restart", clusterName, "--yes")...)
		eventually(t, 10*time.Minute, "rolling restart", func() error {
			cl, err := s.cluster()
			if err != nil {
				return err
			}
			if cl.Status.Phase != healthy || cl.Status.ReadyInstances != 2 {
				return fmt.Errorf("phase %q, %d ready", cl.Status.Phase, cl.Status.ReadyInstances)
			}
			if cl.Annotations["kubectl.kubernetes.io/restartedAt"] == before.Annotations["kubectl.kubernetes.io/restartedAt"] {
				return fmt.Errorf("restart annotation not set")
			}
			return nil
		})
	})

	t.Run("extension from image", func(t *testing.T) {
		must(t, with("cluster", "extension", "add", clusterName, "vector", "--image", vectorImage, "--database", "shop", "--yes")...)
		eventually(t, 10*time.Minute, "vector extension created", func() error {
			out, err := run(t, with("cluster", "extension", "list", clusterName, "-o", "json")...)
			if err == nil && !strings.Contains(out, vectorImage) {
				err = fmt.Errorf("image not listed")
			}
			if err != nil {
				return err
			}
			var db cnpgv1.Database
			if err := s.c.Get(context.Background(), client.ObjectKey{Namespace: s.ns, Name: clusterName + "-shop"}, &db); err != nil {
				return err
			}
			for _, e := range db.Status.Extensions {
				if e.Name == "vector" {
					if !e.Applied {
						return fmt.Errorf("vector not applied: %s", e.Message)
					}
					return nil
				}
			}
			return fmt.Errorf("vector not in the Database status yet")
		})
		s.waitHealthy(2, "")
	})

	t.Run("hibernate and wake", func(t *testing.T) {
		must(t, with("cluster", "hibernate", clusterName, "--yes")...)
		eventually(t, 5*time.Minute, "pods gone", func() error {
			var pods corev1.PodList
			if err := s.c.List(context.Background(), &pods, client.InNamespace(s.ns), client.MatchingLabels{"cnpg.io/cluster": clusterName}); err != nil {
				return err
			}
			if len(pods.Items) > 0 {
				return fmt.Errorf("%d pods left", len(pods.Items))
			}
			return nil
		})
		must(t, with("cluster", "wake", clusterName, "--yes")...)
		s.waitHealthy(2, "")
	})

	t.Run("report", func(t *testing.T) {
		out := must(t, with("cluster", "report", clusterName)...)
		if !strings.Contains(out, clusterName) {
			t.Fatalf("report does not name the cluster:\n%s", out)
		}
	})

	t.Run("delete", func(t *testing.T) {
		must(t, with("cluster", "delete", clusterName, "--yes")...)
		eventually(t, 5*time.Minute, "cluster deleted", func() error {
			if _, err := s.cluster(); !apierrors.IsNotFound(err) {
				return fmt.Errorf("still there (%v)", err)
			}
			return nil
		})
	})
}
