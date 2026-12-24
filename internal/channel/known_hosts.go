package channel

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// KnownHostRecord 表示数据库 known_hosts 表中的一条主机指纹记录。
type KnownHostRecord struct {
	Host        string    `json:"host"`
	KeyType     string    `json:"keyType"`
	Fingerprint string    `json:"fingerprint"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// KnownHostsStore 使用 SQLite 实现 SSH TOFU 主机指纹存储。
type KnownHostsStore struct {
	db *sql.DB
}

// NewKnownHostsStore 创建一个 KnownHostsStore。
func NewKnownHostsStore(db *sql.DB) *KnownHostsStore {
	return &KnownHostsStore{db: db}
}

// VerifyOrRecord 实现 TOFU：首次连接记录指纹；后续连接一致放行，不一致返回 ErrHostKeyMismatch。
func (s *KnownHostsStore) VerifyOrRecord(ctx context.Context, host, keyType, fingerprint string) error {
	var existingFP, existingType string
	err := s.db.QueryRowContext(ctx,
		"SELECT key_type, fingerprint FROM known_hosts WHERE host = ?", host,
	).Scan(&existingType, &existingFP)
	if err == sql.ErrNoRows {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		_, err = s.db.ExecContext(ctx,
			"INSERT INTO known_hosts(host, key_type, fingerprint, created_at, updated_at) VALUES(?, ?, ?, ?, ?)",
			host, keyType, fingerprint, now, now,
		)
		return err
	}
	if err != nil {
		return err
	}
	if existingFP != fingerprint || existingType != keyType {
		return fmt.Errorf("%w for %s: got %s %s, want %s %s",
			ErrHostKeyMismatch, host, keyType, fingerprint, existingType, existingFP)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = s.db.ExecContext(ctx, "UPDATE known_hosts SET updated_at = ? WHERE host = ?", now, host)
	return nil
}

// Reset 删除指定主机的指纹记录（机器重装后通过受口令保护的接口调用）。
func (s *KnownHostsStore) Reset(ctx context.Context, host string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM known_hosts WHERE host = ?", host)
	return err
}

// List 返回所有已知主机指纹记录。
func (s *KnownHostsStore) List(ctx context.Context) ([]KnownHostRecord, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT host, key_type, fingerprint, created_at, updated_at FROM known_hosts ORDER BY host ASC",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KnownHostRecord
	for rows.Next() {
		var r KnownHostRecord
		var cAt, uAt string
		if err := rows.Scan(&r.Host, &r.KeyType, &r.Fingerprint, &cAt, &uAt); err != nil {
			return nil, err
		}
		r.CreatedAt, _ = time.Parse(time.RFC3339Nano, cAt)
		r.UpdatedAt, _ = time.Parse(time.RFC3339Nano, uAt)
		out = append(out, r)
	}
	return out, rows.Err()
}
