package main

import (
	"context"
	"maps"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeSQLDB struct {
	execCalls   []string
	applied     map[int64]bool
	appliedSeq  []int64
	stmtsByVer  map[int64][]string
}

func (f *fakeSQLDB) BeginLockedTx(context.Context) (migrationTx, error) {
	return &fakeMigrationTx{db: f}, nil
}

type fakeMigrationTx struct {
	db *fakeSQLDB
}

func (t *fakeMigrationTx) Exec(_ context.Context, sql string, _ ...any) error {
	t.db.execCalls = append(t.db.execCalls, sql)
	return nil
}

func (t *fakeMigrationTx) QueryApplied(_ context.Context) (map[int64]bool, error) {
	out := make(map[int64]bool, len(t.db.applied))
	maps.Copy(out, t.db.applied)
	return out, nil
}

func (t *fakeMigrationTx) ApplyMigration(_ context.Context, version int64, statements []string) error {
	t.db.applied[version] = true
	t.db.appliedSeq = append(t.db.appliedSeq, version)
	t.db.stmtsByVer[version] = append([]string(nil), statements...)
	return nil
}

func (t *fakeMigrationTx) Commit(context.Context) error   { return nil }
func (t *fakeMigrationTx) Rollback(context.Context) error { return nil }

func TestParseGooseUpStatements(t *testing.T) {
	t.Run("plain and StatementBegin dollar-quoted blocks", func(t *testing.T) {
		sql := `
-- header comment
-- +goose Up
ALTER TABLE ops.test ADD COLUMN IF NOT EXISTS note TEXT;

-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'x') THEN
        CREATE ROLE x;
    END IF;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION ops.fn_test()
RETURNS TRIGGER AS $$
BEGIN
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION ops.fn_test();
`
		stmts := parseGooseUpStatements(sql)
		require.Len(t, stmts, 3)
		assert.Contains(t, stmts[0], "ALTER TABLE ops.test")
		assert.Contains(t, stmts[1], "DO $$")
		assert.Contains(t, stmts[1], "END $$;")
		assert.Contains(t, stmts[2], "CREATE OR REPLACE FUNCTION ops.fn_test()")
		for _, s := range stmts {
			assert.NotContains(t, s, "DROP FUNCTION")
		}
	})
}

func TestLoadMigrationsAndIdempotentRun(t *testing.T) {
	fsys := fstest.MapFS{
		"001-init.sql": &fstest.MapFile{
			Data: []byte("-- +goose Up\nCREATE TABLE IF NOT EXISTS public.a (id INT);"),
		},
		"002-alpha.sql": &fstest.MapFile{
			Data: []byte("-- +goose Up\nALTER TABLE public.a ADD COLUMN b INT;"),
		},
		"003-beta.sql": &fstest.MapFile{
			Data: []byte("-- +goose Up\n-- +goose StatementBegin\nDO $$\nBEGIN\n  NULL;\nEND $$;\n-- +goose StatementEnd"),
		},
		"004-gamma.sql": &fstest.MapFile{
			Data: []byte("-- +goose Up\nCREATE INDEX IF NOT EXISTS idx_a ON public.a(id);"),
		},
	}

	migrations, err := loadMigrations(fsys)
	require.NoError(t, err)
	require.Len(t, migrations, 4)

	assert.Equal(t, int64(1), migrations[0].Version)
	assert.Equal(t, int64(2), migrations[1].Version)
	assert.Equal(t, "002-alpha.sql", migrations[1].Filename)
	assert.Equal(t, int64(3), migrations[2].Version)
	assert.Equal(t, "003-beta.sql", migrations[2].Filename)
	assert.Equal(t, int64(4), migrations[3].Version)

	db := &fakeSQLDB{
		applied:    map[int64]bool{1: true},
		stmtsByVer: map[int64][]string{},
	}

	require.NoError(t, run(context.Background(), db, fsys))
	assert.Equal(t, []int64{2, 3, 4}, db.appliedSeq)
	assert.Contains(t, strings.Join(db.execCalls, "\n"), "public.goose_db_version")

	// Second run is a clean no-op
	db.appliedSeq = nil
	require.NoError(t, run(context.Background(), db, fsys))
	assert.Empty(t, db.appliedSeq)
}

func TestLoadMigrationsPinsLegacyVersions(t *testing.T) {
	files := []string{
		"001-portfolio-snapshot-daily-nav.sql",
		"002-firmware-cosign-signature.sql",
		"002-monitoring-role.sql",
		"003-transactional-outbox.sql",
		"004-tamper-evident-audit-log.sql",
	}
	fsys := fstest.MapFS{}
	for _, name := range files {
		fsys[name] = &fstest.MapFile{Data: []byte("-- +goose Up\nSELECT 1;")}
	}

	migrations, err := loadMigrations(fsys)
	require.NoError(t, err)
	require.Len(t, migrations, 5)

	// The legacy files keep the exact version IDs already recorded in
	// goose_db_version, sorted by version for application.
	want := []struct {
		filename string
		version  int64
	}{
		{"001-portfolio-snapshot-daily-nav.sql", 1},
		{"002-firmware-cosign-signature.sql", 2},
		{"002-monitoring-role.sql", 3},
		{"003-transactional-outbox.sql", 4},
		{"004-tamper-evident-audit-log.sql", 5},
	}
	for i, w := range want {
		assert.Equal(t, w.filename, migrations[i].Filename, "migration %d", i)
		assert.Equal(t, w.version, migrations[i].Version, "migration %d", i)
	}
}

func TestLoadMigrationsRejectsVersionCollision(t *testing.T) {
	fsys := fstest.MapFS{
		"002-firmware-cosign-signature.sql": {Data: []byte("-- +goose Up\nSELECT 1;")},
		"002-a-new.sql":                     {Data: []byte("-- +goose Up\nSELECT 2;")},
	}

	_, err := loadMigrations(fsys)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "version 2 is used by both")
}
