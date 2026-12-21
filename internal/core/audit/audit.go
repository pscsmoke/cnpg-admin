// Package audit records what cnpg-admin does: every change it applies and
// every password it reveals, from the CLI, the TUI and the web dashboard.
//
// Each record goes to a JSON Lines file on the machine that runs cnpg-admin.
// Every line carries the SHA-256 of the line before it, so an edited or
// deleted line breaks the chain and Verify finds it. Optionally the record
// also becomes a Kubernetes Event on the PostgreSQL cluster, so other admins
// see it with kubectl describe; Events expire, so the file is the record.
package audit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

// Interfaces that write records.
const (
	CLI = "cli"
	TUI = "tui"
	Web = "web"
)

// Results of an action.
const (
	Applied  = "applied"
	Failed   = "failed"
	Revealed = "revealed"
	// Queried is a read-only console statement that ran.
	Queried = "queried"
)

// EnvPath names the audit log file, or "off" to turn the log off.
const EnvPath = "CNPG_ADMIN_AUDIT_LOG"

// Off as the path turns the audit log off.
const Off = "off"

// Actor is who performed an action.
type Actor struct {
	// KubeUser is the user name as the Kubernetes API server authenticated
	// it, from a SelfSubjectReview; it is what Kubernetes audit logs show.
	KubeUser string `json:"kubeUser,omitempty"`
	// Groups are the person's groups, when the interface knows them (team
	// mode with OIDC).
	Groups []string `json:"groups,omitempty"`
	// Source says where the identity came from: "kubeconfig" (the default,
	// single-user) or "oidc" (team mode).
	Source string `json:"source,omitempty"`
	// OSUser and Host are the account and machine running cnpg-admin.
	OSUser string `json:"osUser,omitempty"`
	Host   string `json:"host,omitempty"`
	// Remote is the browser's address, for the web dashboard.
	Remote string `json:"remote,omitempty"`
}

// String is the short form: the Kubernetes user, else the local account.
func (a Actor) String() string {
	switch {
	case a.KubeUser != "":
		return a.KubeUser
	case a.OSUser != "" && a.Host != "":
		return a.OSUser + "@" + a.Host
	}
	return a.OSUser
}

// Step is one API call of an action.
type Step struct {
	Verb      string `json:"verb"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// Entry is what an action is, before it runs.
type Entry struct {
	Action    string          `json:"action"`
	Namespace string          `json:"namespace,omitempty"`
	Cluster   string          `json:"cluster,omitempty"`
	Title     string          `json:"title"`
	Details   []change.Detail `json:"details,omitempty"`
	// Diff is each field the change edits, before and after.
	Diff  []change.FieldChange `json:"diff,omitempty"`
	Steps []Step               `json:"steps,omitempty"`
}

// EntryOf describes a change plan.
func EntryOf(p *change.Plan) Entry {
	e := Entry{Action: p.Action, Namespace: p.Target.Namespace, Cluster: p.Target.Cluster, Title: p.Title, Details: p.Details, Diff: p.Diff}
	if e.Action == "" {
		e.Action = "change"
	}
	for _, s := range p.Steps {
		e.Steps = append(e.Steps, Step{Verb: string(s.Verb), Kind: s.Kind, Namespace: s.Object.GetNamespace(), Name: s.Object.GetName()})
	}
	return e
}

// Record is one line of the audit log.
type Record struct {
	ID        string    `json:"id"`
	Time      time.Time `json:"time"`
	Interface string    `json:"interface"`
	Actor     Actor     `json:"actor"`
	Context   string    `json:"context"`
	Entry
	Result     string `json:"result"`
	Error      string `json:"error,omitempty"`
	DurationMS int64  `json:"durationMs"`
	// Event says whether a Kubernetes Event was written, or why not.
	Event string `json:"event,omitempty"`
	// Prev is the SHA-256 of the previous line, empty for the first.
	Prev string `json:"prev"`
}

// Recorder writes audit records for one interface. A nil Recorder records
// nothing, so callers need no checks.
type Recorder struct {
	// Log is the file; nil means no file (the log is off).
	Log *File
	// Events turns on Kubernetes Events on the cluster.
	Events bool
	// Interface is CLI, TUI or Web.
	Interface string
	// Warn receives problems that do not stop an action, such as an Event
	// that could not be written. Nil drops them.
	Warn func(error)
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	mu    sync.Mutex
	users map[string]string // context -> Kubernetes user
}

// DefaultPath is where the log goes when no path is given:
// $XDG_STATE_HOME/cnpg-admin/audit.jsonl, ~/.local/state/... by default.
func DefaultPath() (string, error) {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("finding the home directory for the audit log: %w", err)
		}
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "cnpg-admin", "audit.jsonl"), nil
}

// ResolvePath picks the log path: the flag, else $CNPG_ADMIN_AUDIT_LOG, else
// DefaultPath. It returns "" when the log is turned off.
func ResolvePath(flag string) (string, error) {
	p := flag
	if p == "" {
		p = os.Getenv(EnvPath)
	}
	if strings.EqualFold(p, Off) {
		return "", nil
	}
	if p == "" {
		return DefaultPath()
	}
	return p, nil
}

func (r *Recorder) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Recorder) warn(err error) {
	if r.Warn != nil && err != nil {
		r.Warn(err)
	}
}

// Ready checks that the log can be written, so an action is refused before
// it runs rather than left unrecorded.
func (r *Recorder) Ready() error {
	if r == nil || r.Log == nil {
		return nil
	}
	if err := r.Log.Check(); err != nil {
		return fmt.Errorf("the audit log cannot be written, so nothing was changed (set --audit-log to another file, or to %q to turn it off): %w", Off, err)
	}
	return nil
}

// Do runs an action and records it. The log must be writable first; if it
// is not, the action does not run. A failed action is recorded too.
func (r *Recorder) Do(ctx context.Context, clients *kube.Clients, actor Actor, e Entry, run func(context.Context) error) error {
	if r == nil {
		return run(ctx)
	}
	if err := r.Ready(); err != nil {
		return err
	}
	start := r.now()
	err := run(ctx)
	result := Applied
	switch e.Action {
	case "credentials.reveal":
		result = Revealed
	case "console.query":
		result = Queried
	}
	if err != nil {
		result = Failed
	}
	r.write(ctx, clients, actor, e, start, result, err)
	return err
}

func (r *Recorder) write(ctx context.Context, clients *kube.Clients, actor Actor, e Entry, start time.Time, result string, runErr error) {
	if actor.OSUser == "" {
		actor.OSUser, actor.Host = localUser()
	}
	if clients != nil && actor.KubeUser == "" {
		actor.KubeUser = r.kubeUser(ctx, clients)
	}
	if actor.Source == "" {
		actor.Source = "kubeconfig"
	}
	rec := Record{
		ID: newID(), Time: start.UTC(), Interface: r.Interface, Actor: actor, Entry: e,
		Result: result, DurationMS: r.now().Sub(start).Milliseconds(),
	}
	if clients != nil {
		rec.Context = clients.Context
	}
	if runErr != nil {
		rec.Error = runErr.Error()
	}
	if r.Events && clients != nil && e.Cluster != "" {
		if err := emitEvent(context.WithoutCancel(ctx), clients, rec); err != nil {
			rec.Event = "not written: " + err.Error()
			r.warn(fmt.Errorf("audit: Kubernetes Event not written (the file has the record): %w", err))
		} else {
			rec.Event = "written"
		}
	}
	if r.Log != nil {
		if err := r.Log.Append(&rec); err != nil {
			r.warn(fmt.Errorf("audit: %s %s but the record was not written to %s: %w", e.Title, result, r.Log.Path, err))
		}
	}
}

// kubeUser asks the API server who we are, once per context.
func (r *Recorder) kubeUser(ctx context.Context, clients *kube.Clients) string {
	r.mu.Lock()
	u, ok := r.users[clients.Context]
	r.mu.Unlock()
	if ok {
		return u
	}
	u = WhoAmI(ctx, clients)
	r.mu.Lock()
	if r.users == nil {
		r.users = map[string]string{}
	}
	r.users[clients.Context] = u
	r.mu.Unlock()
	return u
}

func localUser() (string, string) {
	name := ""
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	host, _ := os.Hostname()
	return name, host
}

func newID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// ErrBroken is returned by Verify when the chain does not hold.
var ErrBroken = errors.New("audit log chain is broken")
