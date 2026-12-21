package inspect

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
)

// Container is the instance pod's PostgreSQL container.
const Container = "postgres"

// StatementTimeoutMS bounds every query cnpg-admin runs.
const StatementTimeoutMS = 10000

// maxOutput bounds what one query may return.
const maxOutput = 8 << 20

// ErrDenied is returned when Kubernetes RBAC refuses the exec.
var ErrDenied = errors.New("reading PostgreSQL directly needs \"create\" on pods/exec in the cluster's namespace")

// Runner runs one of this package's read-only queries with psql inside an
// instance pod and returns what psql printed. Tests replace it.
type Runner interface {
	Run(ctx context.Context, namespace, pod, database, query string) ([]byte, error)
}

// Exec runs psql in the instance pod through the API server's pods/exec,
// the same way "kubectl cnpg psql" does. psql connects over the pod's
// local socket as the postgres user, so no password, Secret or network path
// to PostgreSQL is needed; Kubernetes RBAC on pods/exec is the permission.
//
// Every session is opened with default_transaction_read_only=on and a
// statement timeout, and only the fixed queries in this package are ever
// sent: nothing a user types reaches PostgreSQL.
type Exec struct {
	Config    *rest.Config
	Clientset kubernetes.Interface
}

// NewExec returns a Runner for a context's clients, or nil when the
// clients cannot exec (no REST config).
func NewExec(cfg *rest.Config, cs kubernetes.Interface) Runner {
	if cfg == nil || cs == nil {
		return nil
	}
	return &Exec{Config: cfg, Clientset: cs}
}

// Command is the psql command line run in the pod. It is an argument list,
// not a shell line, so the database name cannot break out of it.
func Command(database, query string) []string {
	return []string{
		"psql", "-X", "-q", "-t", "-A", "-v", "ON_ERROR_STOP=1",
		"-d", ConnInfo(database),
		"-c", query,
	}
}

// ConnInfo is the libpq connection string psql uses: the local socket (the
// pod's PGHOST), the given database, and a read-only session.
func ConnInfo(database string) string {
	opts := fmt.Sprintf("-c default_transaction_read_only=on -c statement_timeout=%d -c lock_timeout=1000", StatementTimeoutMS)
	return "dbname=" + quoteConn(database) + " application_name=cnpg-admin options=" + quoteConn(opts)
}

// quoteConn quotes a libpq connection string value.
func quoteConn(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, `'`, `\'`)
	return "'" + v + "'"
}

// Run implements Runner.
func (e *Exec) Run(ctx context.Context, namespace, pod, database, query string) ([]byte, error) {
	req := e.Clientset.CoreV1().RESTClient().Post().
		Resource("pods").Namespace(namespace).Name(pod).SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: Container,
			Command:   Command(database, query),
			Stdout:    true,
			Stderr:    true,
		}, scheme.ParameterCodec)

	ws, err := remotecommand.NewWebSocketExecutor(e.Config, "GET", req.URL().String())
	if err != nil {
		return nil, fmt.Errorf("exec in %s: %w", pod, err)
	}
	spdy, err := remotecommand.NewSPDYExecutor(e.Config, "POST", req.URL())
	if err != nil {
		return nil, fmt.Errorf("exec in %s: %w", pod, err)
	}
	ex, err := remotecommand.NewFallbackExecutor(ws, spdy, func(err error) bool {
		return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
	})
	if err != nil {
		return nil, fmt.Errorf("exec in %s: %w", pod, err)
	}
	var stdout, stderr bytes.Buffer
	err = ex.StreamWithContext(ctx, remotecommand.StreamOptions{
		Stdout: &limitWriter{w: &stdout, n: maxOutput},
		Stderr: &limitWriter{w: &stderr, n: 64 << 10},
	})
	if err != nil {
		if apierrors.IsForbidden(err) {
			return nil, fmt.Errorf("%w: %v", ErrDenied, err)
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("psql in %s: %s", pod, firstLine(msg))
		}
		return nil, fmt.Errorf("psql in %s: %w", pod, err)
	}
	return stdout.Bytes(), nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// limitWriter fails once more than n bytes are written.
type limitWriter struct {
	w io.Writer
	n int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if len(p) > l.n {
		return 0, errors.New("query output too large")
	}
	l.n -= len(p)
	return l.w.Write(p)
}
