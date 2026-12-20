//go:build integration

package integration

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
)

// TestMain keeps the CLI's audit log out of the home directory.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "cnpg-admin-audit")
	if err != nil {
		panic(err)
	}
	os.Setenv(audit.EnvPath, filepath.Join(dir, "audit.jsonl"))
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
