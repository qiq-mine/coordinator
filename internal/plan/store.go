package plan

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/qiq-mine/coordinator/internal/auth"
)

var (
	ErrNotFound     = errors.New("plan not found")
	ErrHashMismatch = errors.New("plan hash mismatch")
	ErrInvalidState = errors.New("plan status transition not allowed")
)

// Store 持久化计划及其锁定状态机（SQLite 原子条件更新）。
type Store struct {
	db *sql.DB
}

// NewStore 创建计划 Store。
func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

// CreateDraft 保存一份 draft 计划。
func (s *Store) CreateDraft(ctx context.Context, p *Plan) error {
	if p.Hash == "" {
		h, err := ComputeHash(p)
		if err != nil {
			return err
		}
		p.Hash = h
	}
	p.Status = StatusDraft
	now := time.Now().UTC()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	p.UpdatedAt = now
	payload, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
INSERT INTO plans(id, title, request, revision, parent_id, project, ref, version, status, hash, payload_json, created_at, updated_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.Title, p.Request, p.Revision, p.ParentID, p.Project, p.Ref, p.Version, string(p.Status), p.Hash, string(payload),
		p.CreatedAt.Format(time.RFC3339Nano), p.UpdatedAt.Format(time.RFC3339Nano),
	)
	return err
}

// MarkPendingApproval 将 draft 计划置为 pending_approval。
func (s *Store) MarkPendingApproval(ctx context.Context, planID string) error {
	return s.transition(ctx, planID, StatusDraft, StatusPendingApproval)
}

// MarkBlocked 将 draft 计划置为 blocked。
func (s *Store) MarkBlocked(ctx context.Context, planID string) error {
	return s.transition(ctx, planID, StatusDraft, StatusBlocked)
}

// Supersede 将 pending_approval 或 blocked 计划置为 superseded。
func (s *Store) Supersede(ctx context.Context, planID string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx,
		`UPDATE plans SET status = ?, updated_at = ? WHERE id = ? AND status IN (?, ?)`,
		string(StatusSuperseded), now, planID, string(StatusPendingApproval), string(StatusBlocked),
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrInvalidState
	}
	return nil
}

// ApprovePlan 强制校验已认证 Principal 与锁定哈希，原子条件更新状态为 approved。
func (s *Store) ApprovePlan(ctx context.Context, planID, hash string) error {
	principal, err := auth.RequireAuthenticated(ctx)
	if err != nil {
		return err
	}
	if hash == "" {
		return ErrHashMismatch
	}
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339Nano)
	actor := principal.DisplayActor()

	res, err := s.db.ExecContext(ctx, `
UPDATE plans
SET status = ?, approved_by = ?, approved_at = ?, updated_at = ?
WHERE id = ? AND status = ? AND hash = ?`,
		string(StatusApproved), actor, nowStr, nowStr,
		planID, string(StatusPendingApproval), hash,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 1 {
		return nil
	}

	// 区分错误原因
	p, getErr := s.Get(ctx, planID)
	if getErr != nil {
		return getErr
	}
	if p.Status != StatusPendingApproval {
		return fmt.Errorf("%w: current status is %s", ErrInvalidState, p.Status)
	}
	if p.Hash != hash {
		return ErrHashMismatch
	}
	return ErrInvalidState
}

// RejectPlan 驳回待批准计划（需认证）。
func (s *Store) RejectPlan(ctx context.Context, planID, reason string) error {
	if _, err := auth.RequireAuthenticated(ctx); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx,
		`UPDATE plans SET status = ?, resolution_note = ?, updated_at = ? WHERE id = ? AND status = ?`,
		string(StatusRejected), reason, now, planID, string(StatusPendingApproval),
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrInvalidState
	}
	return nil
}

// CancelApproved 撤回已批准但尚未执行的计划（需认证）。
func (s *Store) CancelApproved(ctx context.Context, planID string) error {
	if _, err := auth.RequireAuthenticated(ctx); err != nil {
		return err
	}
	return s.transition(ctx, planID, StatusApproved, StatusCancelled)
}

// ResolveFailed 对回滚也失败的计划执行人工闭环并记录备注（需认证）。
func (s *Store) ResolveFailed(ctx context.Context, planID, note string) error {
	if _, err := auth.RequireAuthenticated(ctx); err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx,
		`UPDATE plans SET status = ?, resolution_note = ?, updated_at = ? WHERE id = ? AND status = ?`,
		string(StatusResolved), note, now, planID, string(StatusFailed),
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrInvalidState
	}
	return nil
}

// SetStatusUnsafe 供执行器内部在已持锁前提下更新状态（如 approved->running->succeeded/halted/failed）。
func (s *Store) SetStatus(ctx context.Context, planID string, fromStatuses []PlanStatus, toStatus PlanStatus) error {
	if len(fromStatuses) == 0 {
		return ErrInvalidState
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	query := `UPDATE plans SET status = ?, updated_at = ? WHERE id = ? AND status IN (`
	args := []any{string(toStatus), now, planID}
	for i, fs := range fromStatuses {
		if i > 0 {
			query += ","
		}
		query += "?"
		args = append(args, string(fs))
	}
	query += ")"
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrInvalidState
	}
	return nil
}

func (s *Store) transition(ctx context.Context, planID string, from, to PlanStatus) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx,
		`UPDATE plans SET status = ?, updated_at = ? WHERE id = ? AND status = ?`,
		string(to), now, planID, string(from),
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrInvalidState
	}
	return nil
}

// Get 查询单份计划。
func (s *Store) Get(ctx context.Context, planID string) (*Plan, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT payload_json, status, hash, approved_by, approved_at, resolution_note, updated_at
FROM plans WHERE id = ?`, planID)
	var payload, status, hash, approvedBy, approvedAt, note, updatedAt string
	if err := row.Scan(&payload, &status, &hash, &approvedBy, &approvedAt, &note, &updatedAt); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var p Plan
	if err := json.Unmarshal([]byte(payload), &p); err != nil {
		return nil, err
	}
	p.Status = PlanStatus(status)
	p.Hash = hash
	p.ApprovedBy = approvedBy
	if approvedAt != "" {
		p.ApprovedAt, _ = time.Parse(time.RFC3339Nano, approvedAt)
	}
	p.ResolutionNote = note
	p.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedAt)
	return &p, nil
}

// List 按创建时间倒序返回计划列表。
func (s *Store) List(ctx context.Context, limit int) ([]*Plan, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT payload_json, status, hash, approved_by, approved_at, resolution_note, updated_at
FROM plans ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Plan
	for rows.Next() {
		var payload, status, hash, approvedBy, approvedAt, note, updatedAt string
		if err := rows.Scan(&payload, &status, &hash, &approvedBy, &approvedAt, &note, &updatedAt); err != nil {
			return nil, err
		}
		var p Plan
		if err := json.Unmarshal([]byte(payload), &p); err != nil {
			return nil, err
		}
		p.Status = PlanStatus(status)
		p.Hash = hash
		p.ApprovedBy = approvedBy
		if approvedAt != "" {
			p.ApprovedAt, _ = time.Parse(time.RFC3339Nano, approvedAt)
		}
		p.ResolutionNote = note
		p.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedAt)
		out = append(out, &p)
	}
	return out, rows.Err()
}
