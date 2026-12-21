package inspect

import (
	"context"
	"fmt"
	"sort"

	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Detail is one database looked at closely.
type Detail struct {
	Context   string     `json:"context,omitempty"`
	Namespace string     `json:"namespace"`
	Cluster   string     `json:"cluster"`
	Instance  string     `json:"instance"`
	Database  Database   `json:"database"`
	Drift     []Drift    `json:"drift"`
	Sessions  []Sessions `json:"sessions"`
	// The rest is read inside the database and is empty when it does not
	// exist or does not allow connections.
	Extensions []Extension `json:"extensions"`
	Schemas    []Schema    `json:"schemas"`
	Tables     []Table     `json:"tables"`
	Stats      *Stats      `json:"stats,omitempty"`
	Warnings   []string    `json:"warnings,omitempty"`
}

// Sessions is a group of client connections to the database on one
// instance.
type Sessions struct {
	Instance          string  `json:"instance"`
	User              string  `json:"user"`
	Application       string  `json:"application"`
	State             string  `json:"state"`
	Count             int     `json:"count"`
	WaitingOnLock     int     `json:"waitingOnLock"`
	OldestXactSeconds float64 `json:"oldestXactSeconds"`
}

// Table is one of the largest tables.
type Table struct {
	Schema        string `json:"schema"`
	Name          string `json:"name"`
	TotalBytes    int64  `json:"totalBytes"`
	TableBytes    int64  `json:"tableBytes"`
	EstimatedRows int64  `json:"estimatedRows"`
}

// Stats are the database's counters from pg_stat_database on the instance
// that was read.
type Stats struct {
	Commits    int64   `json:"commits"`
	Rollbacks  int64   `json:"rollbacks"`
	BlocksHit  int64   `json:"blocksHit"`
	BlocksRead int64   `json:"blocksRead"`
	Deadlocks  int64   `json:"deadlocks"`
	TempBytes  int64   `json:"tempBytes"`
	StatsReset *string `json:"statsReset"`
}

// CacheHitRatio is the share of block reads served from shared buffers,
// or -1 when nothing was read yet.
func (s *Stats) CacheHitRatio() float64 {
	if s == nil || s.BlocksHit+s.BlocksRead == 0 {
		return -1
	}
	return float64(s.BlocksHit) / float64(s.BlocksHit+s.BlocksRead)
}

// DatabaseDetail reads one database: what Inventory knows about it, who is
// connected, its extensions, schemas, largest tables and statistics.
func DatabaseDetail(ctx context.Context, c client.Reader, run Runner, opts Options, name string) (*Detail, error) {
	rep, sessions, t, err := inventory(ctx, c, run, opts)
	if err != nil {
		return nil, err
	}
	var db *Database
	for i := range rep.Databases {
		if rep.Databases[i].Name == name {
			db = &rep.Databases[i]
		}
	}
	if db == nil {
		return nil, fmt.Errorf("no database %q on cluster %s/%s", name, opts.Namespace, opts.Cluster)
	}
	out := &Detail{
		Namespace: rep.Namespace, Cluster: rep.Cluster, Instance: rep.Instance, Database: *db,
		Drift: []Drift{}, Sessions: []Sessions{}, Extensions: []Extension{}, Schemas: []Schema{}, Tables: []Table{},
		Warnings: rep.Warnings,
	}
	for _, d := range rep.Drift {
		if (d.Kind == "database" && d.Name == name) || d.Database == name {
			out.Drift = append(out.Drift, d)
		}
	}
	for _, s := range sessions {
		if s.Database == name {
			out.Sessions = append(out.Sessions, Sessions{Instance: s.Instance, User: s.User, Application: s.Application, State: s.State, Count: s.Count, WaitingOnLock: s.WaitingOnLock, OldestXactSeconds: s.OldestXactSeconds})
		}
	}
	sort.Slice(out.Sessions, func(i, j int) bool { return out.Sessions[i].Count > out.Sessions[j].Count })
	if !db.Exists || !db.AllowConnections {
		return out, nil
	}
	var r struct {
		Objects
		Tables []Table `json:"tables"`
		Stats  *Stats  `json:"stats"`
	}
	if err := t.query(ctx, t.pod, name, detailQuery, &r); err != nil {
		out.Warnings = append(out.Warnings, fmt.Sprintf("could not read inside %s: %v", name, err))
		return out, nil
	}
	if r.Extensions != nil {
		out.Extensions = r.Extensions
	}
	if r.Schemas != nil {
		out.Schemas = r.Schemas
	}
	if r.Tables != nil {
		out.Tables = r.Tables
	}
	out.Stats = r.Stats
	return out, nil
}
