package alerts

import (
	"strings"
	"testing"
)

func TestGroups(t *testing.T) {
	gs, err := Groups([]Target{{Namespace: "db", Name: "pg", Instances: 3}, {Namespace: "db", Name: "dev", Instances: 1}, {Namespace: "other", Name: "solo", Instances: 1}}, Options{Labels: map[string]string{"team": "dba"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(gs) != 2 || gs[0].Name != "cnpg-admin.db" || gs[1].Name != "cnpg-admin.other" {
		t.Fatalf("groups = %+v", gs)
	}
	if len(gs[0].Rules) != len(Catalog) || len(gs[1].Rules) != len(Catalog)-1 {
		t.Fatalf("rules: %d %d", len(gs[0].Rules), len(gs[1].Rules))
	}
	for _, g := range gs {
		for _, r := range g.Rules {
			if strings.Contains(r.Expr, "{{") || strings.Count(r.Expr, "(") != strings.Count(r.Expr, ")") || !strings.Contains(r.Expr, `"cnpg_cluster", "$1"`) {
				t.Errorf("%s: %s", r.Alert, r.Expr)
			}
			if r.Labels["team"] != "dba" || r.Labels["severity"] == "" || r.Annotations["summary"] == "" {
				t.Errorf("%s labels %v", r.Alert, r.Labels)
			}
		}
	}
	for _, r := range gs[0].Rules {
		switch r.Alert {
		case "CNPGNoStandbyStreaming":
			if !strings.Contains(r.Expr, `pod=~"(pg)-[0-9]+"`) || !strings.Contains(r.Expr, `pod=~"(dev|pg)-[0-9]+"`) {
				t.Errorf("ha selector: %s", r.Expr)
			}
		case "CNPGVolumeFull":
			if !strings.Contains(r.Expr, `persistentvolumeclaim=~"(dev|pg)-[0-9]+(-wal|-tbs-.+)?"`) || !strings.Contains(r.Expr, `"persistentvolumeclaim", "(.+)-[0-9]+(-wal|-tbs-.+)?"`) {
				t.Errorf("pvc: %s", r.Expr)
			}
		}
	}
	if _, err := Groups([]Target{{Namespace: "db", Name: "pg"}}, Options{Only: []string{"Nope"}}); err == nil {
		t.Fatal("unknown alert accepted")
	}
	gs, _ = Groups([]Target{{Namespace: "db", Name: "pg"}}, Options{Only: []string{"CNPGVolumeFull"}})
	if len(gs[0].Rules) != 1 {
		t.Fatalf("only: %+v", gs)
	}
}
