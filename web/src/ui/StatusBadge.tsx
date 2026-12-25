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

const ICONS: Record<string, string> = {
  draft: 'M5 5h14v14H5z',
  pending_approval: 'M12 4q2-4 4 0l7 13q1 3-2 3H3q-3 0-2-3z',
  blocked: 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zm0 5v5m0 3h.01',
  approved: 'M5 12l4 4 10-10',
  superseded: 'M7 7h10v10H7z',
  rejected: 'M7 7l10 10M17 7L7 17',
  cancelled: 'M6 12h12',
  running: 'M12 3a9 9 0 1 0 9 9',
  succeeded: 'M5 12l4 4 10-10',
  halted: 'M8 6v12M16 6v12',
  failed: 'M7 7l10 10M17 7L7 17',
  resolved: 'M5 12l4 4 10-10',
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
