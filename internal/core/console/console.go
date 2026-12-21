// Package console runs one read-only SQL statement that a person typed
// against a database of a CNPG cluster, and returns the rows.
//
// Read-only is enforced by PostgreSQL, in layers, not by inspecting the SQL:
//
//   - The statement runs as a dedicated login role (DefaultRole) that is not
//     a superuser and only has pg_read_all_data and pg_read_all_stats, so it
//     can read every table but owns nothing and cannot write anything.
//     SetupPlan declares it in the Cluster's spec.managed.roles with a
//     generated password in a Secret; the operator creates it.
//   - The session is opened with default_transaction_read_only=on and the
//     statement runs inside BEGIN READ ONLY, then the transaction is rolled
//     back.
//   - It is sent with the extended query protocol, which accepts exactly one
//     statement, so nothing can follow it to undo those settings.
//   - By default it runs on a replica, where PostgreSQL refuses every write
//     anyway; the primary is used only when there is no replica.
//
// Each query is recorded in the audit log by the interface that runs it.
package console

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/database"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/role"
)

// DefaultRole is the read-only role the console logs in as.
const DefaultRole = database.ConsoleRole

// SecretName is the Secret holding DefaultRole's password for a cluster.
func SecretName(cluster string) string { return cluster + "-cnpg-admin-readonly" }

// ErrNotSetUp is returned when the cluster has no console Secret.
var ErrNotSetUp = errors.New("the query console is not set up")

// Limits.
const (
	DefaultMaxRows = 200
	MaxRows        = 5000
	DefaultTimeout = 30 * time.Second
	MaxTimeout     = 5 * time.Minute
	maxCell        = 4 << 10
	maxSQL         = 64 << 10
)

// SetupPlan declares the read-only role on a cluster: a Secret with a
// generated password, the role in spec.managed.roles and, on CNPG 1.31 and
// later, a CONNECT grant on each database. On a cluster that has the role it
// plans only the grants that are missing. It writes nothing.
func SetupPlan(ctx context.Context, c client.Reader, namespace, cluster string) (*change.Plan, error) {
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: cluster}, &cl); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("cluster %s/%s not found", namespace, cluster)
		}
		return nil, fmt.Errorf("reading cluster %s/%s: %w", namespace, cluster, err)
	}
	if m := cl.Spec.Managed; m != nil {
		for _, r := range m.Roles {
			if r.Name == DefaultRole && r.Ensure != cnpgv1.EnsureAbsent {
				return grantsPlan(ctx, c, &cl)
			}
		}
	}
	limit := int64(5)
	p, err := role.PlanCreate(ctx, c, role.CreateRequest{
		Namespace: namespace, Cluster: cluster, Name: DefaultRole, InClusterSpec: true,
		Login: true, InRoles: []string{"pg_read_all_data", "pg_read_all_stats"},
		ConnectionLimit: &limit, PasswordSecret: SecretName(cluster),
		Comment: "cnpg-admin read-only query console",
	})
	if err != nil {
		return nil, err
	}
	p.Action = "console.setup"
	p.Title = fmt.Sprintf("Set up the read-only query console on cluster %s/%s", namespace, cluster)
	// role.PlanCreate warns that the Secret does not exist yet; this plan
	// creates it.
	var warnings []string
	for _, w := range p.Warnings {
		if !strings.Contains(w, "does not exist yet") {
			warnings = append(warnings, w)
		}
	}
	p.Warnings = warnings

	var sec corev1.Secret
	switch err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: SecretName(cluster)}, &sec); {
	case apierrors.IsNotFound(err):
		pw, err := password()
		if err != nil {
			return nil, err
		}
		s := &corev1.Secret{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: SecretName(cluster), Labels: map[string]string{
				"app.kubernetes.io/managed-by": "cnpg-admin", "cnpg.io/cluster": cluster, "cnpg.io/reload": "true",
			}},
			Type:       corev1.SecretTypeBasicAuth,
			StringData: map[string]string{corev1.BasicAuthUsernameKey: DefaultRole, corev1.BasicAuthPasswordKey: pw},
		}
		p.Steps = append([]change.Step{{Verb: change.Create, Kind: "Secret", Object: s, Why: "a generated password for " + DefaultRole}}, p.Steps...)
		p.Add("Password", "generated, kept in Secret "+s.Name)
	case err == nil:
		if string(sec.Data[corev1.BasicAuthUsernameKey]) != DefaultRole {
			return nil, fmt.Errorf("Secret %s already exists and is not for role %s", sec.Name, DefaultRole)
		}
		p.Add("Password", "already in Secret "+sec.Name)
	default:
		return nil, fmt.Errorf("checking Secret %s: %w", SecretName(cluster), err)
	}
	p.Add("Can", "read every table and statistics view; cannot write, own or create anything")
	p.Warnings = append(p.Warnings, "pg_read_all_data lets the console read every row of every table, including personal data; Kubernetes RBAC on the Secret and on pods/portforward decides who may use it")
	if _, err := database.AddConsoleGrants(ctx, c, &cl, p); err != nil {
		return nil, err
	}
	// The Secret holds the password: never print it as a manifest.
	p.Manifests = nil
	return p, nil
}

// grantsPlan lets the role of a console that is already set up connect to
// the databases it cannot reach yet.
func grantsPlan(ctx context.Context, c client.Reader, cl *cnpgv1.Cluster) (*change.Plan, error) {
	p := &change.Plan{
		Action: "console.setup",
		Target: change.Target{Namespace: cl.Namespace, Cluster: cl.Name},
		Title:  fmt.Sprintf("Let the read-only query console connect to the databases of cluster %s/%s", cl.Namespace, cl.Name),
	}
	p.Add("Cluster", cl.Namespace+"/"+cl.Name)
	p.Add("Role", DefaultRole)
	n, err := database.AddConsoleGrants(ctx, c, cl, p)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, fmt.Errorf("the query console is already set up on cluster %s (role %s in spec.managed.roles)", cl.Name, DefaultRole)
	}
	return p, nil
}

func password() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Request is one statement to run.
type Request struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
	Database  string `json:"database"`
	SQL       string `json:"sql"`
	// Instance is the pod to run on; empty picks a replica, else the primary.
	Instance string `json:"instance,omitempty"`
	// MaxRows caps the rows returned; 0 means DefaultMaxRows.
	MaxRows int `json:"maxRows,omitempty"`
	// Timeout is the statement timeout; 0 means DefaultTimeout.
	Timeout time.Duration `json:"-"`
}

// Result is what the statement returned.
type Result struct {
	Instance   string      `json:"instance"`
	Primary    bool        `json:"primary"`
	Database   string      `json:"database"`
	Role       string      `json:"role"`
	Columns    []Column    `json:"columns"`
	Rows       [][]*string `json:"rows"`
	Truncated  bool        `json:"truncated"`
	Command    string      `json:"command"`
	DurationMS int64       `json:"durationMs"`
}

// Column is one result column.
type Column struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// Check validates a request before anything runs.
func (r *Request) Check() error {
	r.SQL = strings.TrimSpace(r.SQL)
	switch {
	case r.Namespace == "" || r.Cluster == "":
		return errors.New("namespace and cluster are required")
	case r.Database == "":
		return errors.New("a database is required")
	case r.SQL == "":
		return errors.New("no SQL to run")
	case len(r.SQL) > maxSQL:
		return fmt.Errorf("the statement is longer than %d KiB", maxSQL>>10)
	case !utf8.ValidString(r.SQL):
		return errors.New("the statement is not valid UTF-8")
	}
	if r.MaxRows == 0 {
		r.MaxRows = DefaultMaxRows
	}
	if r.MaxRows < 1 || r.MaxRows > MaxRows {
		return fmt.Errorf("max rows must be 1 to %d", MaxRows)
	}
	if r.Timeout == 0 {
		r.Timeout = DefaultTimeout
	}
	if r.Timeout < 0 || r.Timeout > MaxTimeout {
		return fmt.Errorf("timeout must be at most %s", MaxTimeout)
	}
	return nil
}

// Target picks the pod to run on and reads the role's password.
type Target struct {
	Pod      string
	Primary  bool
	Password string
}

// Resolve finds the pod and the password for a request.
func Resolve(ctx context.Context, c client.Reader, req Request) (*Target, error) {
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Cluster}, &cl); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("cluster %s/%s not found", req.Namespace, req.Cluster)
		}
		return nil, fmt.Errorf("reading cluster %s/%s: %w", req.Namespace, req.Cluster, err)
	}
	var sec corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: SecretName(req.Cluster)}, &sec); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w on cluster %s: run \"cnpg-admin database console-setup --cluster %s\" (or Set up in the web Console tab)", ErrNotSetUp, req.Cluster, req.Cluster)
		}
		return nil, fmt.Errorf("reading Secret %s: %w", SecretName(req.Cluster), err)
	}
	pw := string(sec.Data[corev1.BasicAuthPasswordKey])
	if pw == "" {
		return nil, fmt.Errorf("Secret %s has no password", sec.Name)
	}
	var pods corev1.PodList
	if err := c.List(ctx, &pods, client.InNamespace(req.Namespace), client.MatchingLabels{"cnpg.io/cluster": req.Cluster}); err != nil {
		return nil, fmt.Errorf("listing instances of %s: %w", req.Cluster, err)
	}
	var running []string
	for _, p := range pods.Items {
		if p.DeletionTimestamp == nil && p.Status.Phase == corev1.PodRunning && ready(&p) && hasPostgres(&p) {
			running = append(running, p.Name)
		}
	}
	sort.Strings(running)
	primary := cl.Status.CurrentPrimary
	t := &Target{Password: pw}
	switch {
	case req.Instance != "":
		found := false
		for _, n := range running {
			found = found || n == req.Instance
		}
		if !found {
			return nil, fmt.Errorf("%s is not a ready instance of cluster %s; ready: %s", req.Instance, req.Cluster, strings.Join(running, ", "))
		}
		t.Pod = req.Instance
	default:
		for _, n := range running {
			if n != primary {
				t.Pod = n
				break
			}
		}
		if t.Pod == "" {
			for _, n := range running {
				if n == primary {
					t.Pod = n
				}
			}
		}
		if t.Pod == "" {
			return nil, fmt.Errorf("cluster %s has no ready instance", req.Cluster)
		}
	}
	t.Primary = t.Pod == primary
	return t, nil
}

func ready(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func hasPostgres(p *corev1.Pod) bool {
	for _, c := range p.Spec.Containers {
		if c.Name == "postgres" {
			return true
		}
	}
	return false
}

// Run checks the request, opens a tunnel to the chosen instance and runs
// the statement, recording it in the audit log first-class: the record
// carries the statement, the database and the instance, and whether it ran.
// A nil recorder records nothing.
func Run(ctx context.Context, c client.Reader, tun Tunnel, rec *audit.Recorder, clients *kube.Clients, actor audit.Actor, req Request) (*Result, error) {
	if err := req.Check(); err != nil {
		return nil, err
	}
	t, err := Resolve(ctx, c, req)
	if err != nil {
		return nil, err
	}
	e := audit.Entry{
		Action: "console.query", Namespace: req.Namespace, Cluster: req.Cluster,
		Title: fmt.Sprintf("Read-only query on database %s of cluster %s/%s", req.Database, req.Namespace, req.Cluster),
		Details: []change.Detail{
			{Label: "Database", Value: req.Database},
			{Label: "Instance", Value: t.Pod},
			{Label: "Role", Value: DefaultRole},
			{Label: "SQL", Value: req.SQL},
		},
	}
	var res *Result
	err = rec.Do(ctx, clients, actor, e, func(ctx context.Context) error {
		addr, closeFn, err := tun.Open(ctx, req.Namespace, t.Pod)
		if err != nil {
			return err
		}
		defer closeFn()
		res, err = Query(ctx, addr, DefaultRole, t.Password, true, req)
		return err
	})
	if err != nil {
		return nil, err
	}
	res.Instance, res.Primary = t.Pod, t.Primary
	return res, nil
}

// Query connects to addr and runs the statement read-only. requireTLS
// makes the connection use TLS (CNPG always serves it); the certificate is
// not verified because the hop it protects is inside the API server's
// authenticated tunnel.
func Query(ctx context.Context, addr, user, pass string, requireTLS bool, req Request) (*Result, error) {
	if err := req.Check(); err != nil {
		return nil, err
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	mode := "disable"
	if requireTLS {
		mode = "require"
	}
	cfg, err := pgx.ParseConfig(fmt.Sprintf("host=%s port=%s sslmode=%s connect_timeout=10", host, port, mode))
	if err != nil {
		return nil, err
	}
	cfg.User, cfg.Password, cfg.Database = user, pass, req.Database
	cfg.RuntimeParams = map[string]string{
		"application_name":                    "cnpg-admin console",
		"default_transaction_read_only":       "on",
		"statement_timeout":                   fmt.Sprint(req.Timeout.Milliseconds()),
		"lock_timeout":                        "5000",
		"idle_in_transaction_session_timeout": "60000",
	}
	// One statement per query, sent with Parse/Bind/Execute.
	cfg.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec

	cctx, cancel := context.WithTimeout(ctx, req.Timeout+15*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(cctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connecting to %s as %s: %w", req.Database, user, friendly(err))
	}
	defer conn.Close(context.WithoutCancel(ctx))

	start := time.Now()
	tx, err := conn.BeginTx(cctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, friendly(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck // read-only, always rolled back

	// Text results, as psql shows them.
	rows, err := tx.Query(cctx, req.SQL, pgx.QueryResultFormats{pgx.TextFormatCode})
	if err != nil {
		return nil, friendly(err)
	}
	defer rows.Close()
	res := &Result{Database: req.Database, Role: user, Columns: []Column{}, Rows: [][]*string{}}
	tm := conn.TypeMap()
	for _, f := range rows.FieldDescriptions() {
		name := fmt.Sprintf("oid %d", f.DataTypeOID)
		if t, ok := tm.TypeForOID(f.DataTypeOID); ok {
			name = t.Name
		}
		res.Columns = append(res.Columns, Column{Name: f.Name, Type: name})
	}
	for rows.Next() {
		if len(res.Rows) == req.MaxRows {
			res.Truncated = true
			break
		}
		raw := rows.RawValues()
		row := make([]*string, len(raw))
		for i, v := range raw {
			row[i] = format(v)
		}
		res.Rows = append(res.Rows, row)
	}
	if !res.Truncated {
		if err := rows.Err(); err != nil {
			return nil, friendly(err)
		}
	}
	rows.Close()
	res.Command = rows.CommandTag().String()
	res.DurationMS = time.Since(start).Milliseconds()
	return res, nil
}

// format turns a text-format value into a cell, nil for NULL.
func format(v []byte) *string {
	if v == nil {
		return nil
	}
	s := string(v)
	if len(s) > maxCell {
		cut := maxCell
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + "…"
	}
	return &s
}

// friendly turns PostgreSQL errors into one line with the SQLSTATE meaning
// people see most from the console.
func friendly(err error) error {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		return err
	}
	msg := pe.Message
	if pe.Detail != "" {
		msg += " (" + pe.Detail + ")"
	}
	switch pe.Code {
	case "25006":
		msg += ": the console is read-only"
	case "42601":
		if strings.Contains(pe.Message, "multiple commands") {
			msg = "the console runs one statement at a time"
		}
	case "42501":
		if strings.Contains(pe.Detail, "CONNECT privilege") {
			msg += ": CNPG 1.31 and later let only granted roles connect; run \"cnpg-admin database console-setup\" again to grant it. The postgres database cannot be granted this way"
		} else {
			msg += ": " + DefaultRole + " can only read"
		}
	case "57014":
		msg += ": the statement ran past its timeout"
	case "28P01":
		msg += ": the role's password may not be applied yet; check the cluster's managed roles status"
	}
	return fmt.Errorf("%s [%s]", msg, pe.Code)
}
