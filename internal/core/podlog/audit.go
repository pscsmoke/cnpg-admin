package podlog

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// AuditEntry is one pgaudit line from an instance log. CNPG writes them as
// {"logger":"pgaudit","msg":"record","record":{...,"audit":{...}}}.
type AuditEntry struct {
	Time     string `json:"time"`
	Pod      string `json:"pod"`
	User     string `json:"user"`
	Database string `json:"database"`
	Client   string `json:"client,omitempty"`
	// AuditType is SESSION or OBJECT.
	AuditType      string `json:"auditType"`
	StatementID    string `json:"statementId"`
	SubstatementID string `json:"substatementId"`
	// Class is pgaudit's class, such as DDL, ROLE, READ or WRITE.
	Class      string `json:"class"`
	Command    string `json:"command"`
	ObjectType string `json:"objectType,omitempty"`
	ObjectName string `json:"objectName,omitempty"`
	Statement  string `json:"statement"`
	Parameter  string `json:"parameter,omitempty"`
}

// ParseAudit reads one pgaudit line; ok is false for any other line.
func ParseAudit(raw string) (AuditEntry, bool) {
	if !strings.Contains(raw, `"pgaudit"`) {
		return AuditEntry{}, false
	}
	var v struct {
		Logger string `json:"logger"`
		Pod    string `json:"logging_pod"`
		Record *struct {
			LogTime  string                     `json:"log_time"`
			User     string                     `json:"user_name"`
			Database string                     `json:"database_name"`
			From     string                     `json:"connection_from"`
			Audit    map[string]json.RawMessage `json:"audit"`
		} `json:"record"`
	}
	if json.Unmarshal([]byte(raw), &v) != nil || v.Logger != "pgaudit" || v.Record == nil || v.Record.Audit == nil {
		return AuditEntry{}, false
	}
	r, a := v.Record, v.Record.Audit
	e := AuditEntry{
		Time: r.LogTime, Pod: v.Pod, User: r.User, Database: r.Database, Client: r.From,
		AuditType: str(a["audit_type"]), StatementID: str(a["statement_id"]), SubstatementID: str(a["substatement_id"]),
		Class: str(a["class"]), Command: str(a["command"]), ObjectType: str(a["object_type"]), ObjectName: str(a["object_name"]),
		Statement: str(a["statement"]), Parameter: str(a["parameter"]),
	}
	for _, f := range []*string{&e.Time, &e.Pod, &e.User, &e.Database, &e.Client, &e.AuditType, &e.StatementID, &e.SubstatementID,
		&e.Class, &e.Command, &e.ObjectType, &e.ObjectName, &e.Statement, &e.Parameter} {
		*f = Clean(*f)
	}
	if len(e.Statement) > maxLine {
		e.Statement = e.Statement[:maxLine] + "…"
	}
	return e, true
}

// str reads a JSON string or number as text.
func str(m json.RawMessage) string {
	if len(m) == 0 || string(m) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(m, &s) == nil {
		return s
	}
	return string(m)
}

// AuditFilter picks entries. Text fields match case-insensitively; Class
// and Command match whole values, Contains any part of the statement.
type AuditFilter struct {
	User     string `json:"user,omitempty"`
	Database string `json:"database,omitempty"`
	Class    string `json:"class,omitempty"`
	Command  string `json:"command,omitempty"`
	Contains string `json:"contains,omitempty"`
}

// Match reports whether an entry passes the filter.
func (f AuditFilter) Match(e AuditEntry) bool {
	eq := func(want, got string) bool { return want == "" || strings.EqualFold(want, got) }
	return eq(f.User, e.User) && eq(f.Database, e.Database) && eq(f.Class, e.Class) && eq(f.Command, e.Command) &&
		(f.Contains == "" || strings.Contains(strings.ToLower(e.Statement+" "+e.ObjectName), strings.ToLower(f.Contains)))
}

// AuditRequest reads pgaudit lines from one instance or all of them.
type AuditRequest struct {
	Namespace string
	Cluster   string
	// Instance is one pod; empty reads every instance, since replicas see
	// read-only queries too.
	Instance string
	// Tail is how many log lines to scan per instance (not how many audit
	// entries to return); 0 means DefaultAuditTail.
	Tail int64
	// Since only scans lines newer than this.
	Since  time.Duration
	Filter AuditFilter
	// Limit keeps the newest entries; 0 keeps all.
	Limit int
}

// DefaultAuditTail is how many log lines are scanned per instance.
const DefaultAuditTail = 5000

// maxAuditTail bounds a scan per instance.
const maxAuditTail = 50000

// AuditResult is a finished read, newest entry first.
type AuditResult struct {
	Instances []string     `json:"instances"`
	Entries   []AuditEntry `json:"entries"`
	// Scanned is how many log lines were read across instances.
	Scanned int `json:"scanned"`
	// Errors are instances that could not be read; the others still are.
	Errors []string  `json:"errors"`
	At     time.Time `json:"at"`
}

// ReadAudit reads pgaudit entries from the instances' logs.
func ReadAudit(ctx context.Context, cs kubernetes.Interface, c client.Reader, req AuditRequest, now time.Time) (*AuditResult, error) {
	var cl cnpgv1.Cluster
	if err := c.Get(ctx, types.NamespacedName{Namespace: req.Namespace, Name: req.Cluster}, &cl); err != nil {
		return nil, fmt.Errorf("reading cluster %s/%s: %w", req.Namespace, req.Cluster, err)
	}
	pods := cl.Status.InstanceNames
	if req.Instance != "" {
		pod, _, err := Resolve(ctx, c, Request{Namespace: req.Namespace, Cluster: req.Cluster, Instance: req.Instance})
		if err != nil {
			return nil, err
		}
		pods = []string{pod}
	}
	if len(pods) == 0 {
		return nil, fmt.Errorf("cluster %s has no instances yet", cl.Name)
	}
	tail := req.Tail
	if tail <= 0 {
		tail = DefaultAuditTail
	}
	tail = min(tail, maxAuditTail)
	res := &AuditResult{Instances: cl.Status.InstanceNames, Entries: []AuditEntry{}, Errors: []string{}, At: now}
	for _, pod := range pods {
		o := options(Request{Tail: tail, Since: req.Since})
		rc, err := cs.CoreV1().Pods(req.Namespace).GetLogs(pod, o).Stream(ctx)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", pod, err))
			continue
		}
		err = scanRaw(rc, func(raw string) {
			res.Scanned++
			if e, ok := ParseAudit(raw); ok {
				if e.Pod == "" {
					e.Pod = pod
				}
				if req.Filter.Match(e) {
					res.Entries = append(res.Entries, e)
				}
			}
		})
		rc.Close()
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", pod, err))
		}
	}
	sort.SliceStable(res.Entries, func(i, j int) bool { return auditTime(res.Entries[i]).After(auditTime(res.Entries[j])) })
	if req.Limit > 0 && len(res.Entries) > req.Limit {
		res.Entries = res.Entries[:req.Limit]
	}
	return res, nil
}

// auditTime parses PostgreSQL's log_time, such as "2026-12-20 14:30:00.123 UTC".
func auditTime(e AuditEntry) time.Time {
	for _, layout := range []string{"2006-01-02 15:04:05.999999 MST", "2006-01-02 15:04:05 MST", time.RFC3339Nano} {
		if t, err := time.Parse(layout, e.Time); err == nil {
			return t
		}
	}
	return time.Time{}
}

// String is the readable form of an entry.
func (e AuditEntry) String() string {
	s := fmt.Sprintf("%s %s %s@%s %s %s", e.Time, e.Pod, e.User, e.Database, e.Class, e.Command)
	if e.ObjectName != "" {
		s += " " + e.ObjectName
	}
	s += ": " + e.Statement
	if e.Parameter != "" && e.Parameter != "<none>" && e.Parameter != "<not logged>" {
		s += " · params: " + e.Parameter
	}
	return s
}
