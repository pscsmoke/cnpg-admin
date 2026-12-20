package restore

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
)

// Target says where WAL replay stops. The zero Target replays every WAL file
// in the archive (CNPG's "latest"). At most one of Time, LSN, XID, Name and
// Immediate may be set.
type Target struct {
	// Time is a timestamp: RFC 3339, or "YYYY-MM-DD HH:MM:SS[.ffffff][±HH[:MM]]".
	// A time without a zone is read as UTC, as PostgreSQL would.
	Time string `json:"time,omitempty"`
	// LSN is a write-ahead log location such as 0/3000060.
	LSN string `json:"lsn,omitempty"`
	// XID is a transaction ID.
	XID string `json:"xid,omitempty"`
	// Name is a restore point made with pg_create_restore_point().
	Name string `json:"name,omitempty"`
	// Immediate stops as soon as the base backup is consistent.
	Immediate bool `json:"immediate,omitempty"`
	// Exclusive stops just before the target instead of just after it.
	Exclusive bool `json:"exclusive,omitempty"`
	// TLI is the timeline to follow: "latest", "current" or a number.
	TLI string `json:"tli,omitempty"`
	// BackupID picks the base backup in the object store. Empty lets the
	// operator choose the closest backup before Time or LSN, or the latest.
	BackupID string `json:"backupID,omitempty"`
}

// PointInTime reports whether replay stops before the end of the archive.
func (t Target) PointInTime() bool {
	return t.Time != "" || t.LSN != "" || t.XID != "" || t.Name != "" || t.Immediate
}

// needsBackupID reports whether CNPG cannot pick the base backup itself.
func (t Target) needsBackupID() bool { return t.XID != "" || t.Name != "" || t.Immediate }

var (
	lsnRE = regexp.MustCompile(`^[0-9A-Fa-f]{1,8}/[0-9A-Fa-f]{1,8}$`)

	zonedLayouts = []string{
		time.RFC3339Nano,
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999Z07",
		"2006-01-02 15:04:05.999999999 Z07:00",
	}
	naiveLayouts = []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02 15:04:05.999999999",
	}
)

// ParseTime reads a recovery target time. naive is true when the input had
// no zone and was read as UTC.
func ParseTime(s string) (t time.Time, naive bool, err error) {
	s = strings.TrimSpace(s)
	if trimmed, ok := strings.CutSuffix(s, " UTC"); ok {
		s = trimmed + "Z"
	}
	for _, l := range zonedLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, false, nil
		}
	}
	for _, l := range naiveLayouts {
		if t, err := time.ParseInLocation(l, s, time.UTC); err == nil {
			return t, true, nil
		}
	}
	return time.Time{}, false, fmt.Errorf("target time %q: use RFC 3339, such as 2026-12-20T14:30:00Z or 2026-12-20 14:30:00+01", s)
}

// validate checks the target on its own and returns it in CNPG form.
func (t Target) validate(now time.Time) (*cnpgv1.RecoveryTarget, *time.Time, []string, error) {
	var set []string
	for name, v := range map[string]bool{
		"time": t.Time != "", "lsn": t.LSN != "", "xid": t.XID != "", "name": t.Name != "", "immediate": t.Immediate,
	} {
		if v {
			set = append(set, name)
		}
	}
	if len(set) > 1 {
		return nil, nil, nil, fmt.Errorf("pick one recovery target, not %d (%s)", len(set), strings.Join(slices.Sorted(slices.Values(set)), ", "))
	}
	if t.Exclusive && t.Time == "" && t.LSN == "" && t.XID == "" {
		return nil, nil, nil, fmt.Errorf("exclusive needs a target time, LSN or XID")
	}
	if !t.PointInTime() && t.TLI == "" && t.BackupID == "" {
		return nil, nil, nil, nil
	}
	rt := &cnpgv1.RecoveryTarget{
		TargetLSN:  t.LSN,
		TargetXID:  t.XID,
		TargetName: t.Name,
		TargetTLI:  t.TLI,
		BackupID:   t.BackupID,
	}
	var warnings []string
	var at *time.Time
	if t.Time != "" {
		ts, naive, err := ParseTime(t.Time)
		if err != nil {
			return nil, nil, nil, err
		}
		if ts.After(now) {
			return nil, nil, nil, fmt.Errorf("target time %s is in the future", ts.UTC().Format(time.RFC3339))
		}
		if naive {
			warnings = append(warnings, fmt.Sprintf("target time %q has no time zone, so it is read as UTC", t.Time))
		}
		rt.TargetTime = ts.UTC().Format(time.RFC3339Nano)
		at = &ts
	}
	if t.LSN != "" && !lsnRE.MatchString(t.LSN) {
		return nil, nil, nil, fmt.Errorf("target LSN %q: want the form 0/3000060", t.LSN)
	}
	if t.XID != "" {
		if _, err := strconv.ParseUint(t.XID, 10, 64); err != nil {
			return nil, nil, nil, fmt.Errorf("target XID %q: want a transaction number", t.XID)
		}
	}
	if t.TLI != "" && t.TLI != "latest" && t.TLI != "current" {
		if _, err := strconv.ParseUint(t.TLI, 10, 32); err != nil {
			return nil, nil, nil, fmt.Errorf("target timeline %q: want latest, current or a number", t.TLI)
		}
	}
	if t.Immediate {
		rt.TargetImmediate = ptr(true)
	}
	if t.Exclusive {
		rt.Exclusive = ptr(true)
	}
	return rt, at, warnings, nil
}

// Describe says in words where replay stops.
func (t Target) Describe() string {
	var s string
	switch {
	case t.Time != "":
		if ts, _, err := ParseTime(t.Time); err == nil {
			s = "time " + ts.UTC().Format(time.RFC3339Nano)
		} else {
			s = "time " + t.Time
		}
	case t.LSN != "":
		s = "LSN " + t.LSN
	case t.XID != "":
		s = "transaction " + t.XID
	case t.Name != "":
		s = "restore point " + strconv.Quote(t.Name)
	case t.Immediate:
		return "end of the base backup (first consistent point)"
	default:
		return "latest (replay every archived WAL file)"
	}
	if t.Exclusive {
		return s + ", exclusive"
	}
	return s + ", inclusive"
}

func ptr[T any](v T) *T { return &v }
