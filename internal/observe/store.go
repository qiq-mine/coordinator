package observe

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/probe"
)

// Store 持久化部署格子的观测快照（只存 coordinator.db，不回写 Git 清单仓库）。
type Store struct {
	db *sql.DB
}

// NewStore 创建观测 Store。
func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

// Upsert 批量追加观测记录。
func (s *Store) Upsert(ctx context.Context, reports []probe.CellReport) error {
	for _, r := range reports {
		relJSON, _ := json.Marshal(r.Releases)
		weak := 0
		if r.WeakVerify {
			weak = 1
		}
		checkedAt := r.CheckedAt
		if checkedAt.IsZero() {
			checkedAt = time.Now().UTC()
		}
		if _, err := s.db.ExecContext(ctx, `
INSERT INTO observations(project, server, version, status, weak_verify, disk_used_pct, service_status, releases_json, error, checked_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.Cell.Project, r.Cell.Server, r.Version, r.Status, weak, r.DiskUsedPct, r.ServiceStatus, string(relJSON), r.Error, checkedAt.Format(time.RFC3339Nano),
		); err != nil {
			return err
		}
	}
	return nil
}

// Latest 返回每个部署格子最新的一条观测记录。
func (s *Store) Latest(ctx context.Context) (map[inventory.CellKey]probe.CellReport, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT o.project, o.server, o.version, o.status, o.weak_verify, o.disk_used_pct, o.service_status, o.releases_json, o.error, o.checked_at
FROM observations o
INNER JOIN (
	SELECT project, server, MAX(id) AS max_id
	FROM observations
	GROUP BY project, server
) latest ON o.id = latest.max_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[inventory.CellKey]probe.CellReport)
	for rows.Next() {
		r, err := scanObservation(rows)
		if err != nil {
			return nil, err
		}
		out[r.Cell] = r
	}
	return out, rows.Err()
}

// History 返回指定格子最近的 limit 条观测历史。
func (s *Store) History(ctx context.Context, cell inventory.CellKey, limit int) ([]probe.CellReport, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT project, server, version, status, weak_verify, disk_used_pct, service_status, releases_json, error, checked_at
FROM observations
WHERE project = ? AND server = ?
ORDER BY id DESC
LIMIT ?`, cell.Project, cell.Server, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []probe.CellReport
	for rows.Next() {
		r, err := scanObservation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanObservation(row rowScanner) (probe.CellReport, error) {
	var r probe.CellReport
	var weak int
	var relJSON, checkedAt string
	if err := row.Scan(
		&r.Cell.Project, &r.Cell.Server, &r.Version, &r.Status,
		&weak, &r.DiskUsedPct, &r.ServiceStatus, &relJSON, &r.Error, &checkedAt,
	); err != nil {
		return probe.CellReport{}, err
	}
	r.WeakVerify = weak != 0
	_ = json.Unmarshal([]byte(relJSON), &r.Releases)
	r.CheckedAt, _ = time.Parse(time.RFC3339Nano, checkedAt)
	return r, nil
}
