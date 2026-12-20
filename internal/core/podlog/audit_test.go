package podlog

import (
	"strings"
	"testing"
)

const auditLine = `{"level":"info","ts":"2026-12-20T14:30:00.123Z","logger":"pgaudit","msg":"record","logging_pod":"pg-1","record":{"log_time":"2026-12-20 14:30:00.123 UTC","user_name":"app","database_name":"orders","connection_from":"10.0.0.7:5555","audit":{"audit_type":"SESSION","statement_id":"7","substatement_id":"1","class":"DDL","command":"DROP TABLE","object_type":"TABLE","object_name":"public.invoices","statement":"DROP TABLE invoices;","parameter":"<not logged>"}}}`

func TestParseAudit(t *testing.T) {
	e, ok := ParseAudit(auditLine)
	if !ok {
		t.Fatal("not parsed")
	}
	if e.User != "app" || e.Database != "orders" || e.Class != "DDL" || e.Command != "DROP TABLE" || e.ObjectName != "public.invoices" || e.Pod != "pg-1" || e.StatementID != "7" {
		t.Fatalf("entry = %+v", e)
	}
	if _, ok := ParseAudit(`{"logger":"postgres","msg":"record","record":{"message":"pgaudit"}}`); ok {
		t.Fatal("a postgres line is not an audit entry")
	}
	if _, ok := ParseAudit(`{"logger":"pgaudit","msg":"record","record":{"audit":{"statement_id":7,"class":"READ"}}}`); !ok {
		t.Fatal("numeric ids should parse")
	}
	l := Parse(auditLine)
	if l.Level != "AUDIT" || !strings.Contains(l.Message, "app@orders: DDL DROP TABLE: DROP TABLE invoices;") {
		t.Fatalf("line = %+v", l)
	}
	for f, want := range map[AuditFilter]bool{
		{}:                      true,
		{Class: "ddl"}:          true,
		{Class: "read"}:         false,
		{User: "APP"}:           true,
		{Command: "drop table"}: true,
		{Contains: "invoices"}:  true,
		{Contains: "customers"}: false,
		{Database: "other"}:     false,
	} {
		if f.Match(e) != want {
			t.Errorf("filter %+v: want %v", f, want)
		}
	}
}
