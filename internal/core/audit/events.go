package audit

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

// Events written by cnpg-admin carry this controller name and label.
const (
	Controller   = "cnpg-admin"
	ManagedBy    = "app.kubernetes.io/managed-by"
	actionLabel  = "cnpg-admin.io/action"
	resultLabel  = "cnpg-admin.io/result"
	maxEventNote = 1024 // the API server's limit on an Event note
	// chainAnnotation holds the hash of the action's Started line in the
	// audit file: a copy of the chain's state outside the file.
	chainAnnotation = "cnpg-admin.io/audit-chain"
)

// emitEvent writes the record as an Event on its PostgreSQL cluster, so it
// shows in kubectl describe cluster and kubectl events. A failed action is
// a Warning.
func emitEvent(ctx context.Context, clients *kube.Clients, rec Record, chain string) error {
	if clients.Kubernetes == nil {
		return fmt.Errorf("no Kubernetes client")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var cl cnpgv1.Cluster
	ref := corev1.ObjectReference{APIVersion: cnpgv1.SchemeGroupVersion.String(), Kind: "Cluster", Namespace: rec.Namespace, Name: rec.Cluster}
	if err := clients.Client.Get(ctx, types.NamespacedName{Namespace: rec.Namespace, Name: rec.Cluster}, &cl); err == nil {
		ref.UID, ref.ResourceVersion = cl.UID, cl.ResourceVersion
	}
	typ := corev1.EventTypeNormal
	if rec.Result == Failed {
		typ = corev1.EventTypeWarning
	}
	note := fmt.Sprintf("%s: %s by %s via cnpg-admin %s", rec.Title, rec.Result, rec.Actor, rec.Interface)
	if rec.Error != "" {
		note += ": " + rec.Error
	}
	if len(note) > maxEventNote {
		note = note[:maxEventNote-3] + "..."
	}
	ev := &eventsv1.Event{
		ObjectMeta: metav1.ObjectMeta{
			Name:      eventName(rec),
			Namespace: rec.Namespace,
			Labels: map[string]string{
				ManagedBy:   Controller,
				actionLabel: labelValue(rec.Action),
				resultLabel: rec.Result,
			},
			Annotations: map[string]string{"cnpg-admin.io/audit-id": rec.ID, "cnpg-admin.io/actor": rec.Actor.String()},
		},
		EventTime:           metav1.NewMicroTime(rec.Time),
		ReportingController: Controller,
		ReportingInstance:   Controller + "-" + rec.Interface,
		Action:              actionName(rec.Action),
		Reason:              reason(rec),
		Regarding:           ref,
		Note:                note,
		Type:                typ,
	}
	if chain != "" {
		ev.Annotations[chainAnnotation] = chain
	}
	_, err := clients.Kubernetes.EventsV1().Events(rec.Namespace).Create(ctx, ev, metav1.CreateOptions{})
	return err
}

// eventName is unique per record, so a retried write cannot duplicate it.
func eventName(rec Record) string {
	n := rec.Cluster
	if len(n) > 200 {
		n = n[:200]
	}
	return n + ".cnpg-admin-" + rec.ID
}

// labelValue keeps an action within label value rules.
func labelValue(s string) string {
	s = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, s)
	if len(s) > 63 {
		s = s[:63]
	}
	return strings.Trim(s, ".-_")
}

// actionName is the Event action, such as "DatabaseDrop".
func actionName(action string) string {
	var b strings.Builder
	for _, part := range strings.FieldsFunc(action, func(r rune) bool { return r == '.' || r == '-' || r == '_' }) {
		b.WriteString(strings.ToUpper(part[:1]) + part[1:])
	}
	if b.Len() == 0 {
		return "Change"
	}
	return b.String()
}

// reason is the Event reason, such as "AdminDatabaseDropApplied".
func reason(rec Record) string {
	return "Admin" + actionName(rec.Action) + strings.ToUpper(rec.Result[:1]) + rec.Result[1:]
}

// ClusterEvent is an audit Event read back from Kubernetes.
type ClusterEvent struct {
	Time      time.Time `json:"time"`
	Context   string    `json:"context"`
	Namespace string    `json:"namespace"`
	Cluster   string    `json:"cluster"`
	Action    string    `json:"action"`
	Result    string    `json:"result"`
	Actor     string    `json:"actor"`
	Note      string    `json:"note"`
	ID        string    `json:"id"`
	// Chain is the hash of the action's first line in the writer's audit
	// file, for CheckAnchors.
	Chain string `json:"chain,omitempty"`
}

// Anchors turns Events into what CheckAnchors compares with a file.
func Anchors(events []ClusterEvent) []Anchor {
	out := make([]Anchor, 0, len(events))
	for _, e := range events {
		out = append(out, Anchor{ID: e.ID, Chain: e.Chain, Where: fmt.Sprintf("the Event on %s/%s at %s", e.Namespace, e.Cluster, e.Time.Format(time.RFC3339))})
	}
	return out
}

// ListEvents reads cnpg-admin audit Events in a namespace ("" = all). They
// cover what every admin did through cnpg-admin, for as long as the API
// server keeps Events (one hour by default).
func ListEvents(ctx context.Context, clients *kube.Clients, namespace string) ([]ClusterEvent, error) {
	list, err := clients.Kubernetes.EventsV1().Events(namespace).List(ctx, metav1.ListOptions{LabelSelector: ManagedBy + "=" + Controller})
	if err != nil {
		return nil, fmt.Errorf("listing events: %w", err)
	}
	out := make([]ClusterEvent, 0, len(list.Items))
	for _, e := range list.Items {
		t := e.EventTime.Time
		if t.IsZero() {
			t = e.CreationTimestamp.Time
		}
		out = append(out, ClusterEvent{
			Time: t.UTC(), Context: clients.Context, Namespace: e.Namespace, Cluster: e.Regarding.Name,
			Action: e.Labels[actionLabel], Result: e.Labels[resultLabel], Actor: e.Annotations["cnpg-admin.io/actor"],
			Note: e.Note, ID: e.Annotations["cnpg-admin.io/audit-id"], Chain: e.Annotations[chainAnnotation],
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	return out, nil
}
