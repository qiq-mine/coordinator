import type { PlanStatus } from '../api/types';
import './status.css';

const LABELS: Record<string, string> = {
  draft: '草稿',
  pending_approval: '待批准',
  blocked: '已阻断',
  approved: '已批准',
  superseded: '已替代',
  rejected: '已驳回',
  cancelled: '已撤回',
  running: '执行中',
  succeeded: '已成功',
  halted: '已停下',
  failed: '回滚失败',
  resolved: '已闭环',
};

const RING = 'M12 21a9 9 0 1 1 0-18 9 9 0 0 1 0 18';

const ICONS: Record<string, string> = {
  draft: 'M7 3h7l5 5v13H7zM14 3v5h5',
  pending_approval: 'M12 3.5 21 19.5H3L12 3.5zM12 9v5m0 3h.01',
  blocked: `${RING}M12 8v5m0 3h.01`,
  approved: `${RING}M8 12.5l2.5 2.5 5.5-6`,
  superseded: 'M8 7h11v11H8zM5 4h11v11',
  rejected: `${RING}M9 9l6 6m0-6-6 6`,
  cancelled: `${RING}M8 12h8`,
  running: 'M12 3a9 9 0 1 0 9 9',
  succeeded: `${RING}M8 12.5l2.5 2.5 5.5-6`,
  halted: `${RING}M10 9v6m4-6v6`,
  failed: `${RING}M9 9l6 6m0-6-6 6`,
  resolved: `${RING}M8 12.5l2.5 2.5 5.5-6`,
};

export function StatusBadge({ status }: { status: PlanStatus | string }) {
  const value = LABELS[status] ? status : 'draft';
  const label = LABELS[value];
  return (
    <span
      className={`status-badge status-badge-${value}`}
      role="status"
      aria-label={label}
      data-testid={`status-badge-${value}`}
    >
      <svg
        className={value === 'running' ? 'status-badge-spin' : undefined}
        viewBox="0 0 24 24"
        fill="none"
        stroke="currentColor"
        strokeWidth="2"
        strokeLinecap="round"
        strokeLinejoin="round"
        aria-hidden="true"
      >
        <path d={ICONS[value]} />
      </svg>
      <span>{label}</span>
    </span>
  );
}
