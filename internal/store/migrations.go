package store

import (
	"context"
	"database/sql"
	"fmt"
)

type migration struct {
	version int
	name    string
	sql     string
}

var migrations = []migration{
	{
		version: 1,
		name:    "init_core_tables",
		sql: `
CREATE TABLE IF NOT EXISTS known_hosts (
	host TEXT PRIMARY KEY,
	key_type TEXT NOT NULL,
	fingerprint TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS plans (
	id TEXT PRIMARY KEY,
	title TEXT NOT NULL DEFAULT '',
	request TEXT NOT NULL DEFAULT '',
	revision INTEGER NOT NULL DEFAULT 1,
	parent_id TEXT NOT NULL DEFAULT '',
	project TEXT NOT NULL,
	ref TEXT NOT NULL DEFAULT '',
	version TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	hash TEXT NOT NULL DEFAULT '',
	payload_json TEXT NOT NULL,
	approved_by TEXT NOT NULL DEFAULT '',
	approved_at TEXT NOT NULL DEFAULT '',
	resolution_note TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_plans_project_status ON plans(project, status);

CREATE TABLE IF NOT EXISTS plan_runs (
	id TEXT PRIMARY KEY,
	plan_id TEXT NOT NULL REFERENCES plans(id),
	project TEXT NOT NULL,
	status TEXT NOT NULL,
	phase TEXT NOT NULL DEFAULT '',
	error TEXT NOT NULL DEFAULT '',
	started_at TEXT NOT NULL,
	finished_at TEXT NOT NULL DEFAULT '',
	duration_ms INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_plan_runs_plan_id ON plan_runs(plan_id);

CREATE TABLE IF NOT EXISTS run_steps (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	run_id TEXT NOT NULL REFERENCES plan_runs(id),
	plan_id TEXT NOT NULL REFERENCES plans(id),
	wave_index INTEGER NOT NULL,
	server TEXT NOT NULL,
	phase TEXT NOT NULL,
	step_name TEXT NOT NULL,
	command TEXT NOT NULL,
	deploy_started INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL,
	exit_code INTEGER NOT NULL DEFAULT 0,
	timed_out INTEGER NOT NULL DEFAULT 0,
	output TEXT NOT NULL DEFAULT '',
	verdict TEXT NOT NULL DEFAULT '',
	verdict_reason TEXT NOT NULL DEFAULT '',
	duration_ms INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_run_steps_run_id ON run_steps(run_id);

CREATE TABLE IF NOT EXISTS observations (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	project TEXT NOT NULL,
	server TEXT NOT NULL,
	version TEXT NOT NULL DEFAULT 'unknown',
	status TEXT NOT NULL,
	weak_verify INTEGER NOT NULL DEFAULT 0,
	disk_used_pct INTEGER NOT NULL DEFAULT 0,
	service_status TEXT NOT NULL DEFAULT '',
	releases_json TEXT NOT NULL DEFAULT '[]',
	error TEXT NOT NULL DEFAULT '',
	checked_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_observations_cell_time ON observations(project, server, checked_at DESC);
`,
	},
	{
		version: 2,
		name:    "add_suggestions_table",
		sql: `
CREATE TABLE IF NOT EXISTS suggestions (
	id TEXT PRIMARY KEY,
	dedupe_key TEXT NOT NULL UNIQUE,
	kind TEXT NOT NULL,
	project TEXT NOT NULL,
	server TEXT NOT NULL DEFAULT '',
	severity TEXT NOT NULL DEFAULT 'warning',
	title TEXT NOT NULL,
	detail TEXT NOT NULL DEFAULT '',
	evidence_json TEXT NOT NULL DEFAULT '[]',
	status TEXT NOT NULL,
	count INTEGER NOT NULL DEFAULT 1,
	consecutive_ok INTEGER NOT NULL DEFAULT 0,
	plan_id TEXT NOT NULL DEFAULT '',
	first_seen_at TEXT NOT NULL,
	last_seen_at TEXT NOT NULL,
	resolved_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_suggestions_status_updated ON suggestions(status, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_suggestions_dedupe_key ON suggestions(dedupe_key);
`,
	},
	{
		version: 3,
		name:    "add_project_locks_table",
		sql: `
CREATE TABLE IF NOT EXISTS project_locks (
	project TEXT PRIMARY KEY,
	plan_id TEXT NOT NULL,
	acquired_at TEXT NOT NULL
);
`,
	},
	{
		version: 4,
		name:    "add_step_irreversible_marker",
		sql: `
ALTER TABLE run_steps ADD COLUMN irreversible INTEGER NOT NULL DEFAULT 0;
`,
	},
}

// Migrate 按版本号顺序执行未应用的 SQLite 迁移。
func Migrate(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS schema_migrations (
	version INTEGER PRIMARY KEY,
	name TEXT NOT NULL,
	applied_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	for _, m := range migrations {
		var exists int
		err := db.QueryRowContext(ctx, "SELECT COUNT(1) FROM schema_migrations WHERE version = ?", m.version).Scan(&exists)
		if err != nil {
			return fmt.Errorf("check migration %d: %w", m.version, err)
		}
		if exists > 0 {
			continue
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %d: %w", m.version, err)
		}
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("exec migration %d (%s): %w", m.version, m.name, err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations(version, name) VALUES(?, ?)", m.version, m.name); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record migration %d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %d: %w", m.version, err)
		}
	}
	return nil
}
