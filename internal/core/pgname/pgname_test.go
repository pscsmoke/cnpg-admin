package pgname

import (
	"strings"
	"testing"
)

func TestResourceName(t *testing.T) {
	cases := map[[2]string]string{
		{"pg-main", "orders"}:     "pg-main-orders",
		{"pg-main", "orders_app"}: "pg-main-orders-app",
		{"PG", "Sales.EU"}:        "pg-sales.eu",
		{"pg", "_x_"}:             "pg--x",
	}
	for in, want := range cases {
		got, err := ResourceName(in[0], in[1])
		if err != nil || got != want {
			t.Errorf("ResourceName(%q, %q) = %q, %v; want %q", in[0], in[1], got, err, want)
		}
	}
	if _, err := ResourceName("pg", strings.Repeat("x", 300)); err == nil {
		t.Error("a name over 253 characters should be refused")
	}
}

func TestCheck(t *testing.T) {
	if err := Check("role", strings.Repeat("a", 63)); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"", strings.Repeat("a", 64), "a\x00b"} {
		if Check("role", bad) == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
}
