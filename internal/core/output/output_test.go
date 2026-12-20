package output

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

type tbl struct{}

func (tbl) Headers() []string { return []string{"NAME", "HEALTH"} }
func (tbl) Rows() [][]string  { return [][]string{{"pg-main", "Healthy"}} }

func TestRenderTable(t *testing.T) {
	var b bytes.Buffer
	if err := Render(&b, Table, tbl{}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "NAME") || !strings.Contains(lines[1], "Healthy") {
		t.Fatalf("unexpected table:\n%s", b.String())
	}
}

func TestRenderJSONAndYAML(t *testing.T) {
	v := []map[string]string{{"name": "pg-main"}}
	var j, y bytes.Buffer
	if err := Render(&j, JSON, v); err != nil {
		t.Fatal(err)
	}
	if err := Render(&y, YAML, v); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(j.String(), `"name": "pg-main"`) || !strings.Contains(y.String(), "name: pg-main") {
		t.Fatalf("json:\n%s\nyaml:\n%s", j.String(), y.String())
	}
}

func TestParseFormat(t *testing.T) {
	if f, err := ParseFormat("JSON"); err != nil || f != JSON {
		t.Fatalf("got %q, %v", f, err)
	}
	if _, err := ParseFormat("xml"); err == nil {
		t.Fatal("expected error for xml")
	}
}

func TestHumanDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		30 * time.Second: "30s", 5 * time.Minute: "5m", 3 * time.Hour: "3h", 72 * time.Hour: "3d",
	} {
		if got := HumanDuration(d); got != want {
			t.Errorf("HumanDuration(%v) = %q, want %q", d, got, want)
		}
	}
}
