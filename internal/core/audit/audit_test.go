package audit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

func newRecorder(t *testing.T) (*Recorder, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sub", "audit.jsonl")
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	n := 0
	return &Recorder{Log: &File{Path: path}, Interface: CLI, Now: func() time.Time {
		n++
		return t0.Add(time.Duration(n) * time.Minute)
	}}, path
}

func TestDoWritesChainedRecords(t *testing.T) {
	r, path := newRecorder(t)
	ctx := context.Background()
	actor := Actor{OSUser: "erik", Host: "laptop"}
	e := Entry{Action: "database.drop", Namespace: "db", Cluster: "pg", Title: "Drop database orders"}
	if err := r.Do(ctx, nil, actor, e, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("forbidden")
	if err := r.Do(ctx, nil, actor, Entry{Action: "cluster.scale", Namespace: "db", Cluster: "pg", Title: "Scale"}, func(context.Context) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if err := r.Do(ctx, nil, actor, Entry{Action: "credentials.reveal", Namespace: "db", Cluster: "other", Title: "Show"}, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	all, err := Read(path, Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || all[0].Result != Revealed || all[1].Result != Failed || all[1].Error != "forbidden" || all[2].Prev != "" {
		t.Fatalf("records = %+v", all)
	}
	if all[2].Actor.String() != "erik@laptop" {
		t.Errorf("actor = %q", all[2].Actor)
	}
	for _, c := range []struct {
		f    Filter
		want int
	}{
		{Filter{Action: "database"}, 1},
		{Filter{Action: "data"}, 0},
		{Filter{Cluster: "pg"}, 2},
		{Filter{Result: Failed}, 1},
		{Filter{Actor: "ERIK"}, 3},
		{Filter{Since: time.Date(2026, 12, 20, 12, 2, 30, 0, time.UTC)}, 2},
		{Filter{Limit: 1}, 1},
	} {
		got, _ := Read(path, c.f)
		if len(got) != c.want {
			t.Errorf("filter %+v: %d records, want %d", c.f, len(got), c.want)
		}
	}
	rep, last, err := Verify(path)
	if err != nil || len(rep.Problems) != 0 || rep.Records != 3 || last == "" {
		t.Fatalf("verify = %+v %q %v", rep, last, err)
	}

	// Edit the middle line: the next line no longer follows it.
	b, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	lines[1] = strings.Replace(lines[1], "forbidden", "fine", 1)
	os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
	rep, _, _ = Verify(path)
	if len(rep.Problems) != 1 || !strings.Contains(rep.Problems[0], "line 3") {
		t.Fatalf("problems = %v", rep.Problems)
	}
}

func TestAppendAfterCutLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.jsonl")
	f := &File{Path: path}
	os.WriteFile(path, []byte(`{"id":"x","prev":""`), 0o600) // crash mid-write
	if err := f.Append(&Record{ID: "y"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if strings.Count(string(b), "\n") != 2 {
		t.Fatalf("file = %q", b)
	}
	rep, _, _ := Verify(path)
	if len(rep.Problems) != 1 || !strings.Contains(rep.Problems[0], "line 1") {
		t.Fatalf("problems = %v", rep.Problems)
	}
}

func TestLongLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.jsonl")
	f := &File{Path: path}
	for i := 0; i < 5; i++ {
		if err := f.Append(&Record{ID: strings.Repeat("z", 9000+i)}); err != nil {
			t.Fatal(err)
		}
	}
	rep, _, _ := Verify(path)
	if len(rep.Problems) != 0 || rep.Records != 5 {
		t.Fatalf("verify = %+v", rep)
	}
}

func TestReadyRefusesUnwritableLog(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	os.WriteFile(blocker, nil, 0o600)
	r := &Recorder{Log: &File{Path: filepath.Join(blocker, "audit.jsonl")}}
	ran := false
	err := r.Do(context.Background(), nil, Actor{}, Entry{}, func(context.Context) error { ran = true; return nil })
	if err == nil || ran {
		t.Fatalf("err = %v, ran = %v", err, ran)
	}
	var nilRec *Recorder
	if err := nilRec.Do(context.Background(), nil, Actor{}, Entry{}, func(context.Context) error { ran = true; return nil }); err != nil || !ran {
		t.Fatal("nil recorder should just run")
	}
}

func TestEntryOfAndNames(t *testing.T) {
	p := &change.Plan{Action: "cluster.fence", Target: change.Target{Namespace: "n", Cluster: "c"}, Title: "Fence"}
	e := EntryOf(p)
	if e.Action != "cluster.fence" || e.Cluster != "c" {
		t.Fatalf("entry = %+v", e)
	}
	if got := reason(Record{Entry: Entry{Action: "cluster.query-audit"}, Result: Applied}); got != "AdminClusterQueryAuditApplied" {
		t.Errorf("reason = %q", got)
	}
}

func TestResolvePath(t *testing.T) {
	t.Setenv(EnvPath, "")
	t.Setenv("XDG_STATE_HOME", "/state")
	if p, _ := ResolvePath(""); p != "/state/cnpg-admin/audit.jsonl" {
		t.Errorf("default = %q", p)
	}
	t.Setenv(EnvPath, "OFF")
	if p, _ := ResolvePath(""); p != "" {
		t.Errorf("off = %q", p)
	}
	if p, _ := ResolvePath("/x.jsonl"); p != "/x.jsonl" {
		t.Errorf("flag = %q", p)
	}
}
