//go:build e2e

// Package e2e runs the cnpg-admin binary against a live CloudNativePG
// operator in kind. Run with `make test-e2e`.
//
// Tests drive changes through the CLI but never trust it for the outcome:
// they read the Kubernetes API and run SQL in the instance pods themselves.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

const (
	// up.sh pulls these onto the nodes first; keep E2E_IMAGES in the Makefile
	// in step. TestDatabases uses the operator's default image instead.
	pgOld      = "ghcr.io/cloudnative-pg/postgresql:17.6-standard-trixie"
	pgNew      = "ghcr.io/cloudnative-pg/postgresql:18-standard-trixie"
	readyWait  = 6 * time.Minute // includes pulling images on a cold cluster
	changeWait = 4 * time.Minute
)

var (
	binary     string
	kubeconfig string
	k8s        client.Client
)

func TestMain(m *testing.M) {
	code, err := setup(m)
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e setup:", err)
		code = 1
	}
	os.Exit(code)
}

func setup(m *testing.M) (int, error) {
	binary, kubeconfig = os.Getenv("E2E_BINARY"), os.Getenv("E2E_KUBECONFIG")
	if binary == "" || kubeconfig == "" {
		return 1, errors.New("E2E_BINARY and E2E_KUBECONFIG are not set; run `make test-e2e`")
	}
	cfg, err := clientcmd.LoadFromFile(kubeconfig)
	if err != nil {
		return 1, err
	}
	// These tests delete clusters and data, so refuse anything but kind.
	if !strings.HasPrefix(cfg.CurrentContext, "kind-") {
		return 1, fmt.Errorf("context %q in %s is not a kind cluster", cfg.CurrentContext, kubeconfig)
	}
	rest, err := clientcmd.NewDefaultClientConfig(*cfg, nil).ClientConfig()
	if err != nil {
		return 1, err
	}
	rest.QPS, rest.Burst = 50, 100
	scheme, err := kube.Scheme()
	if err != nil {
		return 1, err
	}
	if k8s, err = client.New(rest, client.Options{Scheme: scheme}); err != nil {
		return 1, err
	}
	dir, err := os.MkdirTemp("", "cnpg-admin-e2e")
	if err != nil {
		return 1, err
	}
	defer os.RemoveAll(dir)
	os.Setenv(audit.EnvPath, filepath.Join(dir, "audit.jsonl"))
	return m.Run(), nil
}

// env is one test's namespace.
type env struct {
	t  *testing.T
	ns string
}

// newEnv makes a namespace for the test and lets it run beside the others.
// E2E_KEEP=1 leaves the namespaces of failed tests for a look.
func newEnv(t *testing.T) *env {
	t.Helper()
	t.Parallel()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "e2e-"}}
	if err := k8s.Create(context.Background(), ns); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, ns: ns.Name}
	t.Logf("namespace %s", ns.Name)
	t.Cleanup(func() {
		if t.Failed() {
			e.dump()
			if os.Getenv("E2E_KEEP") != "" {
				return
			}
		}
		_ = k8s.Delete(context.Background(), ns)
	})
	return e
}

// dump logs what a failure usually needs.
func (e *env) dump() {
	for _, args := range [][]string{
		{"get", "clusters,backups,databases,pods,jobs,pvc", "-o", "wide"},
		{"get", "events", "--sort-by=.lastTimestamp"},
	} {
		out, _ := e.kubectl(args...).CombinedOutput()
		lines := strings.Split(string(out), "\n")
		if len(lines) > 60 {
			lines = lines[len(lines)-60:]
		}
		e.t.Logf("kubectl %s\n%s", strings.Join(args, " "), strings.Join(lines, "\n"))
	}
}

func (e *env) kubectl(args ...string) *exec.Cmd {
	return exec.Command("kubectl", append([]string{"--kubeconfig", kubeconfig, "-n", e.ns}, args...)...)
}

// try runs the cnpg-admin binary in the test's namespace and returns its
// output and exit status.
func (e *env) try(args ...string) (stdout, stderr string, code int) {
	e.t.Helper()
	return e.tryEnv(nil, args...)
}

func (e *env) tryEnv(extra []string, args ...string) (stdout, stderr string, code int) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, append([]string{"--kubeconfig", kubeconfig, "-n", e.ns}, args...)...)
	cmd.Env = append(os.Environ(), extra...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			e.t.Fatalf("cnpg-admin %s: %v", strings.Join(args, " "), err)
		}
		code = ee.ExitCode()
	}
	return out.String(), errOut.String(), code
}

// run is try for commands that must succeed.
func (e *env) run(args ...string) string {
	e.t.Helper()
	out, errOut, code := e.try(args...)
	if code != 0 {
		e.t.Fatalf("cnpg-admin %s: exit %d\n%s%s", strings.Join(args, " "), code, out, errOut)
	}
	return out
}

// createLogin creates a login role, without a password where the operator
// cannot generate one (before CNPG 1.31).
func (e *env) createLogin(cluster, name string) {
	e.t.Helper()
	args := []string{"role", "create", name, "--cluster", cluster, "--login", "--yes"}
	_, errOut, code := e.try(args...)
	switch {
	case code == 0:
	case strings.Contains(errOut, "cannot generate role passwords (CNPG 1.31+ can)"):
		e.run(append(args, "--no-password")...)
	default:
		e.t.Fatalf("role create %s: exit %d\n%s", name, code, errOut)
	}
}

// runJSON decodes a command's -o json output into v.
func (e *env) runJSON(v any, args ...string) {
	e.t.Helper()
	out := e.run(append(args, "-o", "json")...)
	if err := json.Unmarshal([]byte(out), v); err != nil {
		e.t.Fatalf("cnpg-admin %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// eventually polls until check returns nil.
func (e *env) eventually(what string, timeout time.Duration, check func() error) {
	e.t.Helper()
	start := time.Now()
	for {
		err := check()
		if err == nil {
			e.t.Logf("%s: %s", what, time.Since(start).Round(time.Second))
			return
		}
		if time.Since(start) > timeout {
			e.t.Fatalf("%s: not after %s: %v", what, timeout, err)
		}
		time.Sleep(time.Second)
	}
}

func (e *env) cluster(name string) *cnpgv1.Cluster {
	e.t.Helper()
	cl, err := e.getCluster(name)
	if err != nil {
		e.t.Fatal(err)
	}
	return cl
}

func (e *env) getCluster(name string) (*cnpgv1.Cluster, error) {
	var cl cnpgv1.Cluster
	err := k8s.Get(context.Background(), types.NamespacedName{Namespace: e.ns, Name: name}, &cl)
	return &cl, err
}

// waitHealthy waits for a cluster to be healthy with n ready instances and
// for the extra conditions. After a change, pass a condition only the change
// can meet: the old status stays "healthy" until the operator reacts.
func (e *env) waitHealthy(name string, n int, timeout time.Duration, extra ...func(*cnpgv1.Cluster) error) *cnpgv1.Cluster {
	e.t.Helper()
	var cl *cnpgv1.Cluster
	e.eventually(fmt.Sprintf("%s healthy with %d", name, n), timeout, func() (err error) {
		if cl, err = e.getCluster(name); err != nil {
			return err
		}
		if cl.Status.Phase != cnpgv1.PhaseHealthy || cl.Status.ReadyInstances != n || cl.Status.Instances != n {
			return fmt.Errorf("phase %q (%s), %d of %d ready", cl.Status.Phase, cl.Status.PhaseReason, cl.Status.ReadyInstances, cl.Status.Instances)
		}
		if cl.Status.CurrentPrimary != cl.Status.TargetPrimary {
			return fmt.Errorf("primary moving from %s to %s", cl.Status.CurrentPrimary, cl.Status.TargetPrimary)
		}
		for _, f := range extra {
			if err := f(cl); err != nil {
				return err
			}
		}
		return nil
	})
	return cl
}

// pods returns the UIDs of a cluster's instance pods by name.
func (e *env) pods(cluster string) map[string]types.UID {
	e.t.Helper()
	var list corev1.PodList
	if err := k8s.List(context.Background(), &list, client.InNamespace(e.ns),
		client.MatchingLabels{"cnpg.io/cluster": cluster, "cnpg.io/podRole": "instance"}); err != nil {
		e.t.Fatal(err)
	}
	out := map[string]types.UID{}
	for _, p := range list.Items {
		out[p.Name] = p.UID
	}
	return out
}

// volumes counts the PersistentVolumeClaims in the namespace.
func (e *env) volumes() int {
	e.t.Helper()
	var pvcs corev1.PersistentVolumeClaimList
	if err := k8s.List(context.Background(), &pvcs, client.InNamespace(e.ns)); err != nil {
		e.t.Fatal(err)
	}
	return len(pvcs.Items)
}

// podImages returns the PostgreSQL image of each instance pod.
func (e *env) podImages(cluster string) []string {
	e.t.Helper()
	var list corev1.PodList
	if err := k8s.List(context.Background(), &list, client.InNamespace(e.ns),
		client.MatchingLabels{"cnpg.io/cluster": cluster, "cnpg.io/podRole": "instance"}); err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, p := range list.Items {
		for _, c := range p.Spec.Containers {
			if c.Name == "postgres" {
				out = append(out, c.Image)
			}
		}
	}
	return out
}

// trySQL runs SQL as postgres in an instance pod.
func (e *env) trySQL(pod, db, sql string) (string, error) {
	cmd := e.kubectl("exec", "-i", pod, "-c", "postgres", "--", "psql", "-qAtX", "-v", "ON_ERROR_STOP=1", "-d", db)
	cmd.Stdin = strings.NewReader(sql)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("psql on %s: %w: %s", pod, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func (e *env) sql(pod, db, sql string) string {
	e.t.Helper()
	out, err := e.trySQL(pod, db, sql)
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

// wantSQL checks a query's result now.
func (e *env) wantSQL(pod, db, sql, want string) {
	e.t.Helper()
	if got := e.sql(pod, db, sql); got != want {
		e.t.Fatalf("%s on %s: got %q, want %q", sql, pod, got, want)
	}
}

// eventuallySQL waits for a query's result, for what the operator or
// replication does in its own time.
func (e *env) eventuallySQL(pod, db, sql, want string) {
	e.t.Helper()
	e.eventually(sql, changeWait, func() error {
		got, err := e.trySQL(pod, db, sql)
		if err == nil && got != want {
			err = fmt.Errorf("got %q, want %q", got, want)
		}
		return err
	})
}

func has(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Fatalf("no %q in:\n%s", w, out)
		}
	}
}
