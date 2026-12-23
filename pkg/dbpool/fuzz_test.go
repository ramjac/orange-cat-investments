package dbpool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func FuzzResolveDSN(f *testing.F) {
	f.Add("postgres://oci:catnip@localhost:5432/oci?sslmode=disable", "postgres://fileuser:filepass@db.internal:5432/oci?sslmode=require")
	f.Add("", "")
	f.Add("   ", "   ")
	f.Add("postgres://env@host/db", "")
	f.Add("", "postgres://fromfile@host/db")

	f.Fuzz(func(t *testing.T, envURL, credContent string) {
		path := filepath.Join(t.TempDir(), "creds")
		if err := os.WriteFile(path, []byte(credContent), 0o600); err != nil {
			t.Fatalf("write cred file: %v", err)
		}
		dsn, err := ResolveDSN(envURL, path)
		if err != nil {
			return
		}
		if strings.TrimSpace(dsn) == "" {
			t.Fatalf("ResolveDSN returned empty DSN with nil error (env=%q cred=%q)", envURL, credContent)
		}
		// File content wins over env when non-empty; otherwise env wins.
		want := strings.TrimSpace(credContent)
		if want == "" {
			want = strings.TrimSpace(envURL)
		}
		if dsn != want {
			t.Fatalf("ResolveDSN = %q, want %q", dsn, want)
		}
	})
}

func FuzzBuildRoleCreationSQL(f *testing.F) {
	for _, schema := range []string{"workforce", "facilities", "core_invest", "ops"} {
		f.Add(schema)
	}
	f.Add("public")
	f.Add("workforce; DROP TABLE users")
	f.Add("")
	f.Add("WORKFORCE")

	f.Fuzz(func(t *testing.T, schema string) {
		stmts, err := BuildRoleCreationSQL(schema)
		if err != nil {
			return
		}
		if len(stmts) == 0 {
			t.Fatalf("BuildRoleCreationSQL(%q) returned no statements with nil error", schema)
		}
		// One CREATE ROLE plus one statement per allowed schema (revokes
		// for the other schemas, grants for the target).
		if len(stmts) != 9 {
			t.Fatalf("BuildRoleCreationSQL(%q) returned %d statements, want 9", schema, len(stmts))
		}
		for _, stmt := range stmts {
			if !strings.Contains(stmt, "SCHEMA") && !strings.Contains(stmt, "CREATE ROLE") {
				t.Fatalf("unexpected statement for %q: %s", schema, stmt)
			}
		}
	})
}
