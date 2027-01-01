package db

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"strings"
)

// Fork migration track. This repository is a fork: upstream appends to
// migrations/ and numbers its files without knowing about ours, so a fork
// migration in that directory collides with upstream's next number. The fork's
// DDL lives in migrations_fork/ instead, numbered from 0001 on its own and
// recorded in fork_schema_migrations. Open applies upstream's track first, then
// this one, with the same fail-closed rules (applyForkMigrations). A fork
// migration may therefore rely on every upstream migration this binary ships,
// and never the other way round.
//
//go:embed migrations_fork/*.sql
var embeddedForkMigrationFiles embed.FS

func forkMigrationsFS() fs.FS {
	sub, err := fs.Sub(embeddedForkMigrationFiles, "migrations_fork")
	if err != nil {
		panic(err) // the embed pattern guarantees the directory exists
	}
	return sub
}

const forkSchemaMigrationsTable = `
CREATE TABLE IF NOT EXISTS fork_schema_migrations (
    version    INTEGER PRIMARY KEY,
    name       TEXT,
    checksum   TEXT,
    applied_at TIMESTAMPTZ DEFAULT now()
);
`

// loadForkMigrations is loadMigrations for the fork track, where the number in
// the file name is always the recorded version.
func loadForkMigrations(fsys fs.FS) ([]migration, error) {
	ms, err := loadMigrations(fsys)
	if err != nil {
		return nil, err
	}
	for _, m := range ms {
		if !strings.HasPrefix(m.name, fmt.Sprintf("%04d_", m.version)) {
			return nil, fmt.Errorf("fork migration %s: name must be NNNN_slug.sql with the next free number", m.name)
		}
	}
	return ms, nil
}

// applyForkMigrations is applyMigrations for the fork track.
func applyForkMigrations(ctx context.Context, conn *sql.Conn, fsys fs.FS) error {
	migrations, err := loadForkMigrations(fsys)
	if err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, forkSchemaMigrationsTable); err != nil {
		return fmt.Errorf("create fork_schema_migrations: %w", err)
	}
	rows, err := conn.QueryContext(ctx, `SELECT version, COALESCE(name,''), COALESCE(checksum,'') FROM fork_schema_migrations ORDER BY version`)
	if err != nil {
		return fmt.Errorf("read fork_schema_migrations: %w", err)
	}
	defer rows.Close()
	var history []migration
	for rows.Next() {
		var r migration
		if err := rows.Scan(&r.version, &r.name, &r.checksum); err != nil {
			return fmt.Errorf("read fork_schema_migrations: %w", err)
		}
		history = append(history, r)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read fork_schema_migrations: %w", err)
	}
	pending, err := pendingMigrations(migrations, history)
	if err != nil {
		return err
	}
	for _, m := range pending {
		if err := applyForkMigration(ctx, conn, m); err != nil {
			return fmt.Errorf("migration %04d (%s): %w", m.version, m.name, err)
		}
	}
	return nil
}

func applyForkMigration(ctx context.Context, conn *sql.Conn, m migration) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	if _, err := tx.ExecContext(ctx, m.sql); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO fork_schema_migrations(version, name, checksum) VALUES ($1, $2, $3)`, m.version, m.name, m.checksum); err != nil {
		return fmt.Errorf("record: %w", err)
	}
	return tx.Commit()
}

// legacyForkMigrations are the fork migrations that were first published inside
// upstream's number space. A database that applied them there has their rows in
// schema_migrations under the old version and file name; the files now live in
// the fork track with unchanged content, so the checksum carries over.
var legacyForkMigrations = []struct {
	oldVersion int
	oldName    string
	newVersion int
	newName    string
}{
	{30, "0030_claude_oauth_profiles.sql", 1, "0001_claude_oauth_profiles.sql"},
	{31, "0031_task_llm_waits.sql", 2, "0002_task_llm_waits.sql"},
}

// adoptLegacyForkMigrations moves the rows of legacyForkMigrations from
// schema_migrations to fork_schema_migrations, once, in one transaction. A row
// is moved only when both its version and its file name match, so an upstream
// migration that later takes number 30 or 31 is left alone. The checksum is
// copied as recorded; the fork track then verifies it against the moved file
// like any applied migration. A database that never applied them is untouched
// and gets them from the fork track.
func adoptLegacyForkMigrations(ctx context.Context, conn *sql.Conn) error {
	if _, err := conn.ExecContext(ctx, schemaMigrationsTable); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	if _, err := conn.ExecContext(ctx, forkSchemaMigrationsTable); err != nil {
		return fmt.Errorf("create fork_schema_migrations: %w", err)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	for _, m := range legacyForkMigrations {
		if _, err := tx.ExecContext(ctx, `WITH moved AS (
  DELETE FROM schema_migrations WHERE version=$1 AND name=$2 RETURNING checksum, applied_at
)
INSERT INTO fork_schema_migrations(version, name, checksum, applied_at)
SELECT $3::int, $4::text, checksum, applied_at FROM moved
ON CONFLICT (version) DO NOTHING`, m.oldVersion, m.oldName, m.newVersion, m.newName); err != nil {
			return fmt.Errorf("move %s: %w", m.oldName, err)
		}
	}
	return tx.Commit()
}
