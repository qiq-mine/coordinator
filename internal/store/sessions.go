package store

import (
	"context"
	"database/sql"
	"fmt"
)

// MigrateSessions 初始化 adk_sessions.db 中的对话会话表。与 coordinator.db 业务迁移分离。
func MigrateSessions(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return fmt.Errorf("session db is nil")
	}
	_, err := db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS chat_sessions (
	id TEXT PRIMARY KEY,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS chat_messages (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	session_id TEXT NOT NULL,
	role TEXT NOT NULL,
	content TEXT NOT NULL,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_chat_messages_session_id ON chat_messages(session_id, id);
`)
	if err != nil {
		return fmt.Errorf("migrate sessions: %w", err)
	}
	return nil
}
