package cli

import "github.com/pscsmoke/cnpg-admin/internal/core/output"

// renderable returns the table view for table output and the plain data
// for JSON and YAML, so machine formats never carry table-only fields.
func renderable(f output.Format, t clusterTable) any {
	if f == output.Table {
		return t
	}
	if t.items == nil {
		return []any{}
	}
	return t.items
}
