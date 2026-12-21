// Package podlog reads the logs of a cluster's PostgreSQL instances and
// turns CNPG's JSON log lines into readable ones. Reading logs needs "get"
// on pods/log in the namespace; nothing is changed.
package podlog

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Container is the instance pod's PostgreSQL container.
const Container = "postgres"

// DefaultTail is how many lines a read returns when no tail is given.
const DefaultTail = 200

// maxLine bounds one line, so one huge statement cannot flood a screen.
const maxLine = 16 << 10

// Request picks an instance and how much of its log to read.
type Request struct {
	Namespace string
	Cluster   string
	// Instance is the pod name; empty means the current primary.
	Instance string
	// Tail is the number of lines from the end; 0 means DefaultTail and a
	// negative value means the whole log.
	Tail int64
	// Since only returns lines newer than this.
	Since time.Duration
	// Follow keeps the stream open for new lines (Open only).
	Follow bool
	// Previous reads the log of the container's previous run, after a crash.
	Previous bool
}

// Resolve checks the request against the cluster and returns the pod to
// read and the cluster's instances.
func Resolve(ctx context.Context, c client.Reader, req Request) (string, []string, error) {
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Cluster}, &cl); err != nil {
		return "", nil, fmt.Errorf("reading cluster %s/%s: %w", req.Namespace, req.Cluster, err)
	}
	names := cl.Status.InstanceNames
	pod := req.Instance
	if pod == "" {
		pod = cl.Status.CurrentPrimary
		if pod == "" {
			return "", names, fmt.Errorf("cluster %s has no primary yet; name an instance", cl.Name)
		}
	}
	var p corev1.Pod
	if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: pod}, &p); err != nil {
		return "", names, fmt.Errorf("reading pod %s: %w", pod, err)
	}
	if p.Labels["cnpg.io/cluster"] != cl.Name {
		return "", names, fmt.Errorf("pod %s is not an instance of cluster %s; instances: %s", pod, cl.Name, strings.Join(names, ", "))
	}
	return pod, names, nil
}

func options(req Request) *corev1.PodLogOptions {
	o := &corev1.PodLogOptions{Container: Container, Follow: req.Follow, Previous: req.Previous}
	tail := req.Tail
	if tail == 0 {
		tail = DefaultTail
	}
	if tail > 0 {
		o.TailLines = &tail
	}
	if req.Since > 0 {
		s := int64(math.Ceil(req.Since.Seconds()))
		o.SinceSeconds = &s
	}
	return o
}

// Open streams one instance's log. The caller closes the stream.
func Open(ctx context.Context, cs kubernetes.Interface, c client.Reader, req Request) (io.ReadCloser, string, error) {
	pod, _, err := Resolve(ctx, c, req)
	if err != nil {
		return nil, "", err
	}
	rc, err := cs.CoreV1().Pods(req.Namespace).GetLogs(pod, options(req)).Stream(ctx)
	if err != nil {
		return nil, pod, fmt.Errorf("reading the log of %s: %w", pod, err)
	}
	return rc, pod, nil
}

// Result is a finished read.
type Result struct {
	Pod       string    `json:"pod"`
	Instances []string  `json:"instances"`
	Lines     []Line    `json:"lines"`
	At        time.Time `json:"at"`
}

// Read returns the tail of one instance's log, without following it.
func Read(ctx context.Context, cs kubernetes.Interface, c client.Reader, req Request, now time.Time) (*Result, error) {
	req.Follow = false
	if req.Tail < 0 || req.Tail > 5000 {
		req.Tail = 5000 // a page, not an export: use the CLI for the whole log
	}
	pod, names, err := Resolve(ctx, c, req)
	if err != nil {
		return nil, err
	}
	rc, err := cs.CoreV1().Pods(req.Namespace).GetLogs(pod, options(req)).Stream(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the log of %s: %w", pod, err)
	}
	defer rc.Close()
	res := &Result{Pod: pod, Instances: names, Lines: []Line{}, At: now}
	err = Scan(rc, func(l Line) { res.Lines = append(res.Lines, l) })
	return res, err
}

// Scan reads lines from r and parses each one.
func Scan(r io.Reader, each func(Line)) error {
	return scanRaw(r, func(raw string) { each(Parse(raw)) })
}

func scanRaw(r io.Reader, each func(string)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		each(sc.Text())
	}
	return sc.Err()
}

// Line is one log line, parsed when it is CNPG JSON.
type Line struct {
	Time    string `json:"time,omitempty"`
	Level   string `json:"level,omitempty"`
	Logger  string `json:"logger,omitempty"`
	Message string `json:"message"`
	// Raw is the line as the container wrote it.
	Raw string `json:"raw"`
	// Pod is the instance the line came from, set when several are read.
	Pod string `json:"pod,omitempty"`
	// at is the full-precision time, for merging several instances' logs.
	at time.Time
}

// String is the readable form: time, level, logger and message.
func (l Line) String() string {
	if l.Logger == "" && l.Level == "" {
		return l.Message
	}
	var parts []string
	for _, p := range []string{l.Time, l.Level, l.Logger} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, " ") + "  " + l.Message
}

// Parse reads one line of CNPG instance-manager JSON. PostgreSQL's own log
// lines come wrapped as {"logger":"postgres","msg":"record","record":{...}};
// they show as severity, user@database and message. Anything else is kept
// as it is.
func Parse(raw string) (l Line) {
	if len(raw) > maxLine {
		raw = raw[:maxLine] + "…"
	}
	l = Line{Message: Clean(raw), Raw: raw}
	if !strings.HasPrefix(strings.TrimSpace(raw), "{") {
		return l
	}
	defer func() {
		l.Time, l.Level, l.Logger, l.Message = Clean(l.Time), Clean(l.Level), Clean(l.Logger), Clean(l.Message)
	}()
	var v struct {
		Level  string          `json:"level"`
		TS     json.RawMessage `json:"ts"`
		Logger string          `json:"logger"`
		Msg    string          `json:"msg"`
		Error  string          `json:"error"`
		Record *struct {
			LogTime  string `json:"log_time"`
			User     string `json:"user_name"`
			Database string `json:"database_name"`
			Severity string `json:"error_severity"`
			Message  string `json:"message"`
			Detail   string `json:"detail"`
			Hint     string `json:"hint"`
			Query    string `json:"query"`
		} `json:"record"`
	}
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return l
	}
	l.at = instant(v.TS)
	if v.Logger == "pgaudit" {
		if e, ok := ParseAudit(raw); ok {
			l.Time, l.Level, l.Logger = timestamp(v.TS), "AUDIT", v.Logger
			l.Message = fmt.Sprintf("%s@%s: %s %s: %s", e.User, e.Database, e.Class, e.Command, e.Statement)
			return l
		}
	}
	l.Time, l.Level, l.Logger, l.Message = timestamp(v.TS), v.Level, v.Logger, v.Msg
	if r := v.Record; r != nil && r.Message != "" {
		if r.Severity != "" {
			l.Level = r.Severity
		}
		msg := r.Message
		if r.User != "" || r.Database != "" {
			msg = r.User + "@" + r.Database + ": " + msg
		}
		for _, extra := range []struct{ k, v string }{{"DETAIL", r.Detail}, {"HINT", r.Hint}, {"QUERY", r.Query}} {
			if extra.v != "" {
				msg += " · " + extra.k + ": " + extra.v
			}
		}
		l.Message = msg
	} else if v.Error != "" {
		l.Message += ": " + v.Error
	}
	if l.Message == "" {
		l.Message = raw
	}
	return l
}

// Clean makes text from a log safe to print on a terminal. Log lines hold
// text that database users choose (statements, role and database names),
// and a JSON log line decodes "\u001b" into a real escape character, so
// without this anyone who can run a query could send escape sequences to
// the terminal of whoever reads the log: retitle it, hide or rewrite
// lines, or on some terminals worse. Tabs and newlines stay; every other
// control character becomes U+FFFD.
func Clean(s string) string {
	if strings.IndexFunc(s, isControl) < 0 {
		return s
	}
	return strings.Map(func(r rune) rune {
		if isControl(r) {
			return '\uFFFD'
		}
		return r
	}, s)
}

func isControl(r rune) bool {
	switch {
	case r == '\t' || r == '\n':
		return false
	case r < 0x20 || r == 0x7f:
		return true
	case r >= 0x80 && r <= 0x9f: // C1 controls, such as the one-byte CSI
		return true
	case r == 0x2028 || r == 0x2029 || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069):
		return true // line separators and bidirectional overrides
	}
	return false
}

// instant reads zap's ts at full precision; zero when absent or unreadable.
func instant(ts json.RawMessage) time.Time {
	if len(ts) == 0 {
		return time.Time{}
	}
	var s string
	if json.Unmarshal(ts, &s) == nil {
		t, _ := time.Parse(time.RFC3339Nano, s)
		return t
	}
	var f float64
	if json.Unmarshal(ts, &f) == nil {
		sec, frac := math.Modf(f)
		return time.Unix(int64(sec), int64(frac*1e9))
	}
	return time.Time{}
}

// timestamp reads zap's ts, a string or epoch seconds, as UTC to the second.
func timestamp(ts json.RawMessage) string {
	if len(ts) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(ts, &s) == nil {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC().Format("2006-01-02T15:04:05Z")
		}
		return s
	}
	var f float64
	if json.Unmarshal(ts, &f) == nil {
		sec, frac := math.Modf(f)
		return time.Unix(int64(sec), int64(frac*1e9)).UTC().Format("2006-01-02T15:04:05Z")
	}
	return ""
}
