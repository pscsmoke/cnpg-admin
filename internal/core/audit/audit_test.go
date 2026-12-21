package audit

import (
	"context"
	"encoding/json"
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
	if len(all) != 3 || all[0].Result != Revealed || all[1].Result != Failed || all[1].Error != "forbidden" || all[2].Result != Applied {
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
	rep, last, err := Verify(path, nil)
	if err != nil || len(rep.Problems) != 0 || rep.Records != 6 || last == "" {
		t.Fatalf("verify = %+v %q %v", rep, last, err)
	}

	// Edit the middle line: the next line no longer follows it.
	b, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	lines[3] = strings.Replace(lines[3], "forbidden", "fine", 1)
	os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
	rep, _, _ = Verify(path, nil)
	if len(rep.Problems) != 1 || !strings.Contains(rep.Problems[0], "line 5") {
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
	rep, _, _ := Verify(path, nil)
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
	rep, _, _ := Verify(path, nil)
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

// The record of what is about to happen is written before the action runs,
// so an action cannot take effect with no trace, and one that cannot be
// recorded does not run.
func TestDoRecordsIntentBeforeTheAction(t *testing.T) {
	r, path := newRecorder(t)
	e := Entry{Action: "database.drop", Namespace: "db", Cluster: "pg", Title: "Drop database orders"}
	var during []Record
	err := r.Do(context.Background(), nil, Actor{OSUser: "erik"}, e, func(context.Context) error {
		during, _ = Read(path, Filter{})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(during) != 1 || during[0].Result != Started || during[0].Title != e.Title {
		t.Fatalf("while the action ran, the log held %+v", during)
	}
	after, _ := Read(path, Filter{})
	if len(after) != 1 || after[0].Result != Applied || after[0].ID != during[0].ID {
		t.Fatalf("after the action, the log held %+v", after)
	}
	rep, _, err := Verify(path, nil)
	if err != nil || rep.Records != 2 || len(rep.Problems) != 0 || len(rep.Unfinished) != 0 {
		t.Fatalf("verify = %+v, %v", rep, err)
	}

	// cnpg-admin dies during the next action: its start stays on record.
	func() {
		defer func() { _ = recover() }()
		_ = r.Do(context.Background(), nil, Actor{OSUser: "erik"}, Entry{Action: "cluster.delete", Title: "Delete cluster pg"}, func(context.Context) error { panic("killed") })
	}()
	recs, _ := Read(path, Filter{})
	if len(recs) != 2 || recs[0].Result != Started || recs[0].Action != "cluster.delete" {
		t.Fatalf("after a crash, the log held %+v", recs)
	}
	if got, _ := Read(path, Filter{Result: Started}); len(got) != 1 {
		t.Errorf("filter on started found %d", len(got))
	}
	rep, _, _ = Verify(path, nil)
	if len(rep.Unfinished) != 1 || !strings.Contains(rep.Unfinished[0], "Delete cluster pg") || len(rep.Problems) != 0 {
		t.Errorf("verify after a crash = %+v", rep)
	}

	// A log that cannot be written stops the action.
	blocked := &Recorder{Log: &File{Path: filepath.Join(path, "under-a-file", "audit.jsonl")}, Interface: CLI}
	ran := false
	if err := blocked.Do(context.Background(), nil, Actor{}, e, func(context.Context) error { ran = true; return nil }); err == nil || ran {
		t.Errorf("unwritable log: err %v, ran %v", err, ran)
	}
}

// With a key, a record cannot be changed, forged or stripped of its
// signature by someone who can write the file but does not hold the key,
// even if they recompute the whole hash chain.
func TestSignedLogDetectsARecomputedChain(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	r := &Recorder{Log: &File{Path: path, Key: key}, Interface: CLI}
	for _, title := range []string{"Drop database orders", "Scale to 3", "Delete cluster pg"} {
		if err := r.Do(context.Background(), nil, Actor{OSUser: "erik"}, Entry{Action: "x", Title: title}, func(context.Context) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	rep, _, err := Verify(path, key)
	if err != nil || len(rep.Problems) != 0 || rep.Signed != 6 || rep.Records != 6 {
		t.Fatalf("clean log: %+v, %v", rep, err)
	}
	if rep, _, _ := Verify(path, nil); len(rep.Problems) != 0 || len(rep.Notes) == 0 {
		t.Errorf("without the key: %+v, want no problems and a note that signatures were not checked", rep)
	}
	if rep, _, _ := Verify(path, []byte("another key, 16+ bytes long")); len(rep.Problems) != 6 {
		t.Errorf("wrong key: %d problems, want 6", len(rep.Problems))
	}

	// The attacker rewrites one record and recomputes every hash after it,
	// re-signing with a key of their own.
	original, _ := os.ReadFile(path)
	rewrite := func(signWith []byte) {
		t.Helper()
		lines := strings.Split(strings.TrimSpace(string(original)), "\n")
		var out []string
		prev := ""
		for i, l := range lines {
			body, _, ok := signature([]byte(l))
			if !ok {
				t.Fatalf("line %d is not signed", i+1)
			}
			var rec Record
			if err := json.Unmarshal(body, &rec); err != nil {
				t.Fatal(err)
			}
			if rec.Title == "Drop database orders" {
				rec.Title = "Nothing to see"
			}
			rec.Prev = prev
			b, _ := json.Marshal(rec)
			if signWith != nil {
				b = sign(b, signWith)
			}
			out = append(out, string(b))
			prev = Hash(b)
		}
		if err := os.WriteFile(path, []byte(strings.Join(out, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rewrite(nil)
	if rep, _, _ := Verify(path, nil); len(rep.Problems) != 0 {
		t.Fatalf("the test's rewrite should leave the bare chain intact: %+v", rep.Problems)
	}
	rewrite([]byte("attacker's own key, long enough"))
	if rep, _, _ := Verify(path, key); len(rep.Problems) == 0 {
		t.Error("a log re-signed with another key verified")
	}
	// Stripping the signatures does not help either, once an honest
	// signed record follows.
	rewrite(nil)
	if err := r.Do(context.Background(), nil, Actor{OSUser: "erik"}, Entry{Action: "x", Title: "Later"}, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	rep, _, _ = Verify(path, key)
	if rep.Signed != 2 || len(rep.Problems) != 0 || len(rep.Notes) == 0 {
		t.Errorf("unsigned lines before the first signed one are noted, not failed: %+v", rep)
	}
	// An unsigned line after signing began is a problem.
	plain := &Recorder{Log: &File{Path: path}, Interface: CLI}
	_ = plain.Do(context.Background(), nil, Actor{OSUser: "eve"}, Entry{Action: "x", Title: "Slipped in"}, func(context.Context) error { return nil })
	if rep, _, _ := Verify(path, key); len(rep.Problems) != 2 || !strings.Contains(rep.Problems[0], "not signed") {
		t.Errorf("unsigned lines after signed ones: %+v", rep.Problems)
	}
}

// Events hold a hash of the file as it stood at each action. A file that
// was rewritten or cut no longer agrees with them.
func TestCheckAnchors(t *testing.T) {
	r, path := newRecorder(t)
	var ids, chains []string
	for _, title := range []string{"one", "two", "three"} {
		_ = r.Do(context.Background(), nil, Actor{OSUser: "erik"}, Entry{Action: "x", Title: title}, func(context.Context) error { return nil })
	}
	raw, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	for i := 0; i < len(lines); i += 2 {
		var rec Record
		_ = json.Unmarshal([]byte(lines[i]), &rec)
		ids, chains = append(ids, rec.ID), append(chains, Hash([]byte(lines[i])))
	}
	anchors := []Anchor{{ID: ids[0], Chain: chains[0], Where: "event 1"}, {ID: ids[2], Chain: chains[2], Where: "event 3"}, {Where: "an older event"}}
	if p, n, err := CheckAnchors(path, anchors); err != nil || len(p) != 0 || n != 2 {
		t.Fatalf("intact file: %v, %d matched, %v", p, n, err)
	}
	// Cut the last action from the end: the chain still verifies.
	if err := os.WriteFile(path, []byte(strings.Join(lines[:4], "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rep, _, _ := Verify(path, nil); len(rep.Problems) != 0 {
		t.Fatalf("a cut tail should pass the chain check: %+v", rep.Problems)
	}
	if p, n, _ := CheckAnchors(path, anchors); len(p) != 1 || n != 1 || !strings.Contains(p[0], "event 3") {
		t.Errorf("cut file: %v, %d matched", p, n)
	}
	// Rewrite the first action: its Started line no longer has that hash.
	if err := os.WriteFile(path, []byte(strings.Replace(string(raw), `"title":"one"`, `"title":"uno"`, 2)), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, _, _ := CheckAnchors(path, anchors); len(p) != 1 || !strings.Contains(p[0], "event 1") {
		t.Errorf("rewritten file: %v", p)
	}
}

func TestResolveKey(t *testing.T) {
	t.Setenv(EnvKey, "")
	t.Setenv(EnvKeyFile, "")
	if k, err := ResolveKey(""); k != nil || err != nil {
		t.Errorf("no key set: %q, %v", k, err)
	}
	t.Setenv(EnvKey, "short")
	if _, err := ResolveKey(""); err == nil {
		t.Error("a 5 byte key was accepted")
	}
	t.Setenv(EnvKey, "0123456789abcdef")
	if k, err := ResolveKey(""); string(k) != "0123456789abcdef" || err != nil {
		t.Errorf("key from the environment: %q, %v", k, err)
	}
	file := filepath.Join(t.TempDir(), "key")
	_ = os.WriteFile(file, []byte("fedcba9876543210fedcba\n"), 0o600)
	if k, err := ResolveKey(file); string(k) != "fedcba9876543210fedcba" || err != nil {
		t.Errorf("key from a file: %q, %v", k, err)
	}
}
