package agents

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

const defaultSessionID = "default"
const maxSessionMessages = 20

// SessionMessage 是一条持久化对话消息。
type SessionMessage struct {
	Role    string
	Content string
}

// SessionStore 把对话历史存进 adk_sessions.db。
type SessionStore struct {
	db *sql.DB
}

// NewSessionStore 创建会话存储。
func NewSessionStore(db *sql.DB) *SessionStore {
	return &SessionStore{db: db}
}

func normalizeSessionID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return defaultSessionID
	}
	return id
}

// Append 追加一条会话消息，必要时创建会话行。
func (s *SessionStore) Append(ctx context.Context, sessionID, role, content string) error {
	if s == nil || s.db == nil {
		return nil
	}
	sessionID = normalizeSessionID(sessionID)
	role = strings.TrimSpace(role)
	if role == "" {
		return fmt.Errorf("session role is required")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO chat_sessions(id, created_at, updated_at) VALUES(?, ?, ?)
ON CONFLICT(id) DO UPDATE SET updated_at=excluded.updated_at
`, sessionID, now, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO chat_messages(session_id, role, content, created_at) VALUES(?, ?, ?, ?)
`, sessionID, role, content, now); err != nil {
		return err
	}
	return tx.Commit()
}

// Recent 返回会话最近 limit 条消息（按时间正序）。
func (s *SessionStore) Recent(ctx context.Context, sessionID string, limit int) ([]SessionMessage, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = maxSessionMessages
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT role, content FROM chat_messages
WHERE session_id = ?
ORDER BY id DESC
LIMIT ?
`, normalizeSessionID(sessionID), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rev []SessionMessage
	for rows.Next() {
		var m SessionMessage
		if err := rows.Scan(&m.Role, &m.Content); err != nil {
			return nil, err
		}
		rev = append(rev, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev, nil
}
