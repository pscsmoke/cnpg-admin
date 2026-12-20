// Package backup reads CloudNativePG Backup resources, so interfaces can show
// what a cluster can be restored from.
package backup

import (
	"context"
	"sort"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Summary is one Backup resource.
type Summary struct {
	Namespace string     `json:"namespace"`
	Name      string     `json:"name"`
	Cluster   string     `json:"cluster"`
	Method    string     `json:"method"`
	Plugin    string     `json:"plugin,omitempty"`
	Phase     string     `json:"phase"`
	BackupID  string     `json:"backupID,omitempty"`
	Started   *time.Time `json:"started,omitempty"`
	Stopped   *time.Time `json:"stopped,omitempty"`
	Error     string     `json:"error,omitempty"`
}

// Completed reports whether the backup finished and can be restored.
func (s Summary) Completed() bool { return s.Phase == string(cnpgv1.BackupPhaseCompleted) }

// Failed reports whether the backup ended without a usable result.
func (s Summary) Failed() bool {
	return s.Phase == string(cnpgv1.BackupPhaseFailed) || s.Phase == string(cnpgv1.BackupPhaseWalArchivingFailing)
}

// ListOptions narrows a list. An empty Cluster means every cluster.
type ListOptions struct {
	Namespace string
	Cluster   string
}

// List returns backups newest first.
func List(ctx context.Context, c client.Reader, opts ListOptions) ([]Summary, error) {
	var list cnpgv1.BackupList
	var lo []client.ListOption
	if opts.Namespace != "" {
		lo = append(lo, client.InNamespace(opts.Namespace))
	}
	if err := c.List(ctx, &list, lo...); err != nil {
		return nil, err
	}
	out := make([]Summary, 0, len(list.Items))
	for i := range list.Items {
		b := &list.Items[i]
		if opts.Cluster != "" && b.Spec.Cluster.Name != opts.Cluster {
			continue
		}
		out = append(out, Summarize(b))
	}
	sort.SliceStable(out, func(i, j int) bool {
		ti, tj := sortTime(out[i]), sortTime(out[j])
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func sortTime(s Summary) time.Time {
	switch {
	case s.Stopped != nil:
		return *s.Stopped
	case s.Started != nil:
		return *s.Started
	}
	return time.Time{}
}

// Summarize turns one Backup into a Summary.
func Summarize(b *cnpgv1.Backup) Summary {
	s := Summary{
		Namespace: b.Namespace,
		Name:      b.Name,
		Cluster:   b.Spec.Cluster.Name,
		Method:    string(b.Status.Method),
		Phase:     string(b.Status.Phase),
		BackupID:  b.Status.BackupID,
		Error:     b.Status.Error,
	}
	if s.Method == "" {
		s.Method = string(b.Spec.Method)
	}
	if b.Spec.PluginConfiguration != nil {
		s.Plugin = b.Spec.PluginConfiguration.Name
	}
	if t := b.Status.StartedAt; t != nil {
		v := t.Time
		s.Started = &v
	}
	if t := b.Status.StoppedAt; t != nil {
		v := t.Time
		s.Stopped = &v
	}
	return s
}
