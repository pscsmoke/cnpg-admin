// Package support checks what a CNPG cluster runs on against the projects'
// support windows: the operator release, the PostgreSQL major and minor
// version, the CNPG-I plugins it loads, and its TLS certificates. Everything
// is read from Kubernetes; nothing is changed and no database is queried.
package support

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// TableDate is when the release tables below were last checked against
// postgresql.org/support/versioning and cloudnative-pg.io supported releases.
// A version newer than the table is reported as unknown, not as unsupported.
const TableDate = "2026-12-20"

// Release is one supported line of a project.
type Release struct {
	// Version is the major version (PostgreSQL "17") or minor line (CNPG "1.30").
	Version string
	// Latest is the newest patch release when the table was made.
	Latest string
	// EOL is the last day of community support; zero when not announced.
	EOL time.Time
}

func day(s string) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return t
}

// PostgresReleases are PostgreSQL majors with their final release dates
// (https://www.postgresql.org/support/versioning/).
var PostgresReleases = []Release{
	{"19", "19.0", day("2031-11-19")},
	{"18", "18.7", day("2030-11-14")},
	{"17", "17.12", day("2029-11-08")},
	{"16", "16.16", day("2028-11-09")},
	{"15", "15.20", day("2027-11-11")},
	{"14", "14.25", day("2026-11-12")},
	{"13", "13.23", day("2025-11-13")},
	{"12", "12.22", day("2024-11-21")},
	{"11", "11.22", day("2023-11-09")},
	{"10", "10.23", day("2022-11-10")},
}

// OperatorReleases are CloudNativePG minor lines with their end-of-life dates
// (https://cloudnative-pg.io/docs/supported_releases/). A zero EOL means the
// date is not announced yet.
var OperatorReleases = []Release{
	{"1.31", "1.31.0", time.Time{}},
	{"1.30", "1.30.3", day("2027-03-10")},
	{"1.29", "1.29.3", day("2026-09-29")},
	{"1.28", "1.28.4", day("2026-06-30")},
	{"1.27", "1.27.4", day("2026-03-09")},
	{"1.26", "1.26.3", day("2025-11-12")},
	{"1.25", "1.25.4", day("2025-08-22")},
	{"1.24", "1.24.4", day("2025-05-23")},
}

// Soon is how close to end of life a release gets a warning.
const Soon = 90 * 24 * time.Hour

// Status is how a running version compares with its release line.
type Status struct {
	Version string     `json:"version"`
	Line    string     `json:"line,omitempty"`
	Latest  string     `json:"latest,omitempty"`
	EOL     *time.Time `json:"eol,omitempty"`
	Level   Level      `json:"level"`
	// Text says it in words, such as "PostgreSQL 14 reached end of life on 2026-11-12".
	Text string `json:"text"`
}

// PostgresStatus grades a PostgreSQL version such as "16.4" or "17".
func PostgresStatus(version string, now time.Time) Status {
	major, _, _ := strings.Cut(version, ".")
	return grade("PostgreSQL", version, major, PostgresReleases, now)
}

// OperatorStatus grades a CloudNativePG version such as "1.30.2" or "v1.30.2".
func OperatorStatus(version string, now time.Time) Status {
	version = strings.TrimPrefix(version, "v")
	parts := strings.SplitN(version, ".", 3)
	line := version
	if len(parts) >= 2 {
		line = parts[0] + "." + parts[1]
	}
	return grade("CloudNativePG", version, line, OperatorReleases, now)
}

func grade(project, version, line string, table []Release, now time.Time) Status {
	st := Status{Version: version, Line: line, Level: Unknown}
	if version == "" {
		st.Text = project + " version not known"
		return st
	}
	for _, r := range table {
		if r.Version != line {
			continue
		}
		st.Latest = r.Latest
		if !r.EOL.IsZero() {
			eol := r.EOL
			st.EOL = &eol
		}
		switch {
		case !r.EOL.IsZero() && !now.Before(r.EOL.Add(24*time.Hour)):
			st.Level = Critical
			st.Text = fmt.Sprintf("%s %s reached end of life on %s; it gets no more fixes, security ones included", project, line, r.EOL.Format("2006-01-02"))
		case !r.EOL.IsZero() && r.EOL.Sub(now) < Soon:
			st.Level = Warning
			st.Text = fmt.Sprintf("%s %s reaches end of life on %s (in %d days); plan the upgrade", project, line, r.EOL.Format("2006-01-02"), int(r.EOL.Sub(now).Hours()/24)+1)
		case olderPatch(version, r.Latest):
			st.Level = Warning
			st.Text = fmt.Sprintf("%s %s is behind the latest patch release %s (as of %s)", project, version, r.Latest, TableDate)
		default:
			st.Level = OK
			st.Text = fmt.Sprintf("%s %s is supported", project, version)
			if st.EOL != nil {
				st.Text += " until " + st.EOL.Format("2006-01-02")
			}
		}
		return st
	}
	if newerThanTable(line, table) {
		st.Text = fmt.Sprintf("%s %s is newer than this build's release table (%s); check its support dates upstream", project, line, TableDate)
		return st
	}
	if len(table) > 0 && numeric(line) {
		st.Level = Critical
		st.Text = fmt.Sprintf("%s %s is long past end of life", project, line)
		return st
	}
	st.Text = fmt.Sprintf("%s version %q not recognised", project, version)
	return st
}

// olderPatch reports whether version names a patch release (it has the full
// number of parts) older than latest.
func olderPatch(version, latest string) bool {
	v, l := strings.Split(version, "."), strings.Split(latest, ".")
	if len(v) != len(l) {
		return false
	}
	for i := range v {
		a, err1 := strconv.Atoi(v[i])
		b, err2 := strconv.Atoi(l[i])
		if err1 != nil || err2 != nil {
			return false
		}
		if a != b {
			return a < b
		}
	}
	return false
}

func numeric(line string) bool {
	for _, p := range strings.Split(line, ".") {
		if _, err := strconv.Atoi(p); err != nil {
			return false
		}
	}
	return line != ""
}

// newerThanTable reports whether line sorts after every entry of the table.
func newerThanTable(line string, table []Release) bool {
	if !numeric(line) {
		return false
	}
	for _, r := range table {
		if !versionLess(r.Version, line) {
			return false
		}
	}
	return true
}

func versionLess(a, b string) bool {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var x, y int
		if i < len(as) {
			x, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			y, _ = strconv.Atoi(bs[i])
		}
		if x != y {
			return x < y
		}
	}
	return false
}
