package podlog

import (
	"context"
	"strings"
	"testing"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
)

func TestParse(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{
			`{"level":"info","ts":"2026-12-20T10:00:00.123456Z","logger":"postgres","msg":"record","logging_pod":"pg-1","record":{"log_time":"2026-12-20 10:00:00.123 UTC","user_name":"app","database_name":"app","error_severity":"ERROR","message":"relation \"x\" does not exist","query":"select * from x"}}`,
			`2026-12-20T10:00:00Z ERROR postgres  app@app: relation "x" does not exist · QUERY: select * from x`,
		},
		{
			`{"level":"info","ts":1797760800.5,"logger":"wal-archive","msg":"Archived WAL file","walName":"000000010000000000000003"}`,
			`2026-12-20T10:00:00Z info wal-archive  Archived WAL file`,
		},
		{
			`{"level":"error","ts":"2026-12-20T10:00:00Z","msg":"cannot connect","error":"dial tcp: refused"}`,
			`2026-12-20T10:00:00Z error  cannot connect: dial tcp: refused`,
		},
		{`plain text from an init container`, `plain text from an init container`},
		{`{not json`, `{not json`},
	} {
		if got := Parse(tc.raw).String(); got != tc.want {
			t.Errorf("Parse(%s)\n got %q\nwant %q", tc.raw, got, tc.want)
		}
	}
	if l := Parse(strings.Repeat("x", maxLine+10)); len(l.Raw) > maxLine+4 {
		t.Errorf("long line kept %d bytes", len(l.Raw))
	}
}

func TestReadChecksTheInstance(t *testing.T) {
	ctx := context.Background()
	s, err := kube.Scheme()
	if err != nil {
		t.Fatal(err)
	}
	pod := func(name, cluster string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name, Labels: map[string]string{"cnpg.io/cluster": cluster}}}
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(
		&cnpgv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: "pg"},
			Status:     cnpgv1.ClusterStatus{CurrentPrimary: "pg-1", InstanceNames: []string{"pg-1", "pg-2"}},
		},
		pod("pg-1", "pg"), pod("pg-2", "pg"), pod("other-1", "other"),
	).Build()
	cs := k8sfake.NewClientset()

	res, err := Read(ctx, cs, c, Request{Namespace: "db", Cluster: "pg"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if res.Pod != "pg-1" || len(res.Instances) != 2 || len(res.Lines) != 1 || res.Lines[0].Message != "fake logs" {
		t.Fatalf("result = %+v", res)
	}
	if _, err := Read(ctx, cs, c, Request{Namespace: "db", Cluster: "pg", Instance: "other-1"}, time.Now()); err == nil || !strings.Contains(err.Error(), "not an instance") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseStripsTerminalControls(t *testing.T) {
	// A JSON log line decodes \u001b into a real escape character.
	raw := `{"level":"info","ts":"2026-01-02T03:04:05Z","logger":"postgres","msg":"record","record":{"error_severity":"ERROR","user_name":"app","database_name":"db","message":"syntax error \u001b]0;owned\u0007\u001b[2J\r\u009b31m","query":"select 1\n\tfrom t"}}`
	l := Parse(raw)
	for _, r := range l.String() {
		if r == 0x1b || r == 0x07 || r == '\r' || r == 0x9b {
			t.Fatalf("control character %U left in %q", r, l.String())
		}
	}
	if !strings.Contains(l.Message, "select 1\n\tfrom t") {
		t.Errorf("tabs and newlines must stay: %q", l.Message)
	}
	if got := Parse("plain \x1b[31mred"); strings.ContainsRune(got.Message, 0x1b) {
		t.Errorf("plain line kept an escape: %q", got.Message)
	}
	a := `{"logger":"pgaudit","msg":"record","record":{"user_name":"a\u001bpp","database_name":"db","audit":{"class":"DDL","command":"CREATE TABLE","statement":"create table x\u001b[2J()"}}}`
	e, ok := ParseAudit(a)
	if !ok || strings.ContainsRune(e.Statement+e.User, 0x1b) {
		t.Errorf("pgaudit entry kept an escape: %+v ok=%v", e, ok)
	}
}
