package restore

import (
	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// AuditEntry describes the restore for the audit log. The target is the new
// cluster, so its Event lands where the restore happens. source may be empty.
func (p *Plan) AuditEntry(source string) audit.Entry {
	title := "Restore into new cluster " + p.Cluster.Name
	if source != "" {
		title = "Restore " + source + " into new cluster " + p.Cluster.Name
	}
	return audit.Entry{
		Action: "cluster.restore", Namespace: p.Cluster.Namespace, Cluster: p.Cluster.Name, Title: title,
		Details: []change.Detail{{Label: "From", Value: p.From}, {Label: "Base backup", Value: p.Base}, {Label: "Stop at", Value: p.Target}},
		Steps:   []audit.Step{{Verb: "create", Kind: "Cluster", Namespace: p.Cluster.Namespace, Name: p.Cluster.Name}},
	}
}
