package suggest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Status 表示维护建议的生命周期状态。
type Status string

const (
	StatusOpen      Status = "open"
	StatusDismissed Status = "dismissed"
	StatusPlanned   Status = "planned"
	StatusResolved  Status = "resolved"
)

const (
	KindUnreachable  = "unreachable"
	KindUnhealthy    = "unhealthy"
	KindDiskHigh     = "disk_high"
	KindVersionDrift = "version_drift"
	KindOldReleases  = "old_releases"
)

// ErrNotFound 表示建议记录不存在。
var ErrNotFound = errors.New("suggestion not found")

// Suggestion 表示一条持久化在 coordinator.db 的维护建议。
type Suggestion struct {
	ID            string   `json:"id"`
	DedupeKey     string   `json:"dedupeKey"`
	Kind          string   `json:"kind"`
	Project       string   `json:"project"`
	Server        string   `json:"server,omitempty"`
	Severity      string   `json:"severity"`
	Title         string   `json:"title"`
	Detail        string   `json:"detail"`
	Evidence      []string `json:"evidence"`
	Status        Status   `json:"status"`
	Count         int      `json:"count"`
	ConsecutiveOK int      `json:"consecutiveOk"`
	PlanID        string   `json:"planId,omitempty"`
	FirstSeenAt   string   `json:"firstSeenAt"`
	LastSeenAt    string   `json:"lastSeenAt"`
	ResolvedAt    string   `json:"resolvedAt,omitempty"`
	CreatedAt     string   `json:"createdAt"`
	UpdatedAt     string   `json:"updatedAt"`
}

// Input 描述巡检或诊断上报的一条维护建议输入。
type Input struct {
	Kind     string
	Project  string
	Server   string
	Severity string
	Title    string
	Detail   string
	Evidence []string
}

// Store 持久化维护建议并维护去重键与生命周期状态机。
type Store struct {
	db *sql.DB
}

// NewStore 创建建议 Store。
func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

// DedupeKey 生成确定性的去重键：sha256(kind + ":" + project + ":" + server)。
func DedupeKey(kind, project, server string) string {
	sum := sha256.Sum256([]byte(kind + ":" + project + ":" + server))
	return hex.EncodeToString(sum[:])
}

func newID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "sug-" + hex.EncodeToString(b[:])
}

// Upsert 插入或按 dedupe_key 合并建议：
// - 不存在：创建为 open，返回 created=true；
// - 已为 open：count+1、更新最新证据、重置 consecutive_ok=0，返回 created=false；
// - 已为 dismissed（未恢复）：不重开、更新最新证据、重置 consecutive_ok=0，返回 created=false；
// - 已为 planned：不回退为 open、更新最新证据、重置 consecutive_ok=0，返回 created=false；
// - 已为 resolved（先恢复后复发）：重新打开为 open、count=1、consecutive_ok=0，返回 created=true。
func (s *Store) Upsert(ctx context.Context, in Input) (bool, error) {
	if in.Kind == "" || in.Project == "" {
		return false, fmt.Errorf("suggestion kind and project are required")
	}
	severity := in.Severity
	if severity == "" {
		severity = "warning"
	}
	evidence := in.Evidence
	if evidence == nil {
		evidence = []string{}
	}
	evJSON, err := json.Marshal(evidence)
	if err != nil {
		return false, err
	}
	key := DedupeKey(in.Kind, in.Project, in.Server)
	now := time.Now().UTC().Format(time.RFC3339Nano)

	var existingID string
	var existingStatus string
	var existingCount int
	err = s.db.QueryRowContext(ctx,
		`SELECT id, status, count FROM suggestions WHERE dedupe_key = ?`, key,
	).Scan(&existingID, &existingStatus, &existingCount)
	if errors.Is(err, sql.ErrNoRows) {
		id := newID()
		_, err = s.db.ExecContext(ctx, `
INSERT INTO suggestions(
	id, dedupe_key, kind, project, server, severity, title, detail, evidence_json,
	status, count, consecutive_ok, plan_id, first_seen_at, last_seen_at, resolved_at, created_at, updated_at
) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, 0, '', ?, ?, '', ?, ?)`,
			id, key, in.Kind, in.Project, in.Server, severity, in.Title, in.Detail, string(evJSON),
			string(StatusOpen), now, now, now, now,
		)
		if err != nil {
			return false, err
		}
		return true, nil
	}
	if err != nil {
		return false, err
	}

	switch Status(existingStatus) {
	case StatusOpen:
		_, err = s.db.ExecContext(ctx, `
UPDATE suggestions
SET severity = ?, title = ?, detail = ?, evidence_json = ?,
    count = count + 1, consecutive_ok = 0, last_seen_at = ?, updated_at = ?
WHERE id = ?`,
			severity, in.Title, in.Detail, string(evJSON), now, now, existingID,
		)
		return false, err
	case StatusDismissed, StatusPlanned:
		_, err = s.db.ExecContext(ctx, `
UPDATE suggestions
SET severity = ?, title = ?, detail = ?, evidence_json = ?,
    count = count + 1, consecutive_ok = 0, last_seen_at = ?, updated_at = ?
WHERE id = ?`,
			severity, in.Title, in.Detail, string(evJSON), now, now, existingID,
		)
		return false, err
	case StatusResolved:
		_, err = s.db.ExecContext(ctx, `
UPDATE suggestions
SET severity = ?, title = ?, detail = ?, evidence_json = ?,
    status = ?, count = 1, consecutive_ok = 0, plan_id = '',
    first_seen_at = ?, last_seen_at = ?, resolved_at = '', updated_at = ?
WHERE id = ?`,
			severity, in.Title, in.Detail, string(evJSON),
			string(StatusOpen), now, now, now, existingID,
		)
		return true, err
	default:
		return false, fmt.Errorf("unknown existing suggestion status %q", existingStatus)
	}
}

// AutoResolveMissing 对本轮巡检中未再出现的非 resolved 建议累加 consecutive_ok；
// 当连续恢复次数达到 requiredConsecutive（默认 2）时自动置为 resolved。
// 返回本轮新转为 resolved 的条数。
func (s *Store) AutoResolveMissing(ctx context.Context, activeKeys map[string]bool, requiredConsecutive int) (int, error) {
	if requiredConsecutive <= 0 {
		requiredConsecutive = 2
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, dedupe_key, consecutive_ok FROM suggestions WHERE status != ?`, string(StatusResolved))
	if err != nil {
		return 0, err
	}
	type candidate struct {
		id  string
		ok  int
		key string
	}
	var missing []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.key, &c.ok); err != nil {
			_ = rows.Close()
			return 0, err
		}
		if !activeKeys[c.key] {
			missing = append(missing, c)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	resolved := 0
	for _, c := range missing {
		next := c.ok + 1
		if next >= requiredConsecutive {
			if _, err := s.db.ExecContext(ctx, `
UPDATE suggestions
SET status = ?, consecutive_ok = ?, resolved_at = ?, updated_at = ?
WHERE id = ?`, string(StatusResolved), next, now, now, c.id); err != nil {
				return resolved, err
			}
			resolved++
		} else {
			if _, err := s.db.ExecContext(ctx, `
UPDATE suggestions
SET consecutive_ok = ?, updated_at = ?
WHERE id = ?`, next, now, c.id); err != nil {
				return resolved, err
			}
		}
	}
	return resolved, nil
}

// Transition 更新建议状态（支持 dismissed / planned / resolved / open）。
func (s *Store) Transition(ctx context.Context, id string, to Status, planID string) error {
	switch to {
	case StatusOpen, StatusDismissed, StatusPlanned, StatusResolved:
	default:
		return fmt.Errorf("invalid suggestion status %q", to)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var res sql.Result
	var err error
	if to == StatusResolved {
		res, err = s.db.ExecContext(ctx, `
UPDATE suggestions SET status = ?, resolved_at = ?, updated_at = ? WHERE id = ?`,
			string(to), now, now, id)
	} else if to == StatusPlanned {
		res, err = s.db.ExecContext(ctx, `
UPDATE suggestions SET status = ?, plan_id = ?, updated_at = ? WHERE id = ?`,
			string(to), planID, now, id)
	} else {
		res, err = s.db.ExecContext(ctx, `
UPDATE suggestions SET status = ?, updated_at = ? WHERE id = ?`,
			string(to), now, id)
	}
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// Get 按 ID 获取单条建议。
func (s *Store) Get(ctx context.Context, id string) (Suggestion, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT id, dedupe_key, kind, project, server, severity, title, detail, evidence_json,
       status, count, consecutive_ok, plan_id, first_seen_at, last_seen_at, resolved_at, created_at, updated_at
FROM suggestions WHERE id = ?`, id)
	out, err := scanSuggestion(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Suggestion{}, ErrNotFound
	}
	return out, err
}

// List 查询建议列表；statusFilter 为空时返回全部状态。
func (s *Store) List(ctx context.Context, statusFilter Status, limit int) ([]Suggestion, error) {
	if limit <= 0 {
		limit = 100
	}
	var (
		rows *sql.Rows
		err  error
	)
	if statusFilter != "" {
		rows, err = s.db.QueryContext(ctx, `
SELECT id, dedupe_key, kind, project, server, severity, title, detail, evidence_json,
       status, count, consecutive_ok, plan_id, first_seen_at, last_seen_at, resolved_at, created_at, updated_at
FROM suggestions
WHERE status = ?
ORDER BY updated_at DESC
LIMIT ?`, string(statusFilter), limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `
SELECT id, dedupe_key, kind, project, server, severity, title, detail, evidence_json,
       status, count, consecutive_ok, plan_id, first_seen_at, last_seen_at, resolved_at, created_at, updated_at
FROM suggestions
ORDER BY CASE status WHEN 'open' THEN 0 WHEN 'planned' THEN 1 WHEN 'dismissed' THEN 2 ELSE 3 END, updated_at DESC
LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]Suggestion, 0)
	for rows.Next() {
		item, err := scanSuggestion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSuggestion(row rowScanner) (Suggestion, error) {
	var s Suggestion
	var evJSON string
	var status string
	if err := row.Scan(
		&s.ID, &s.DedupeKey, &s.Kind, &s.Project, &s.Server, &s.Severity,
		&s.Title, &s.Detail, &evJSON, &status, &s.Count, &s.ConsecutiveOK,
		&s.PlanID, &s.FirstSeenAt, &s.LastSeenAt, &s.ResolvedAt, &s.CreatedAt, &s.UpdatedAt,
	); err != nil {
		return Suggestion{}, err
	}
	s.Status = Status(status)
	_ = json.Unmarshal([]byte(evJSON), &s.Evidence)
	if s.Evidence == nil {
		s.Evidence = []string{}
	}
	return s, nil
}
