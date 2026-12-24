import type { MatrixCell } from '../../api/types';

const dotColors: Record<string, string> = {
  healthy: '#5db872',
  unhealthy: '#c64545',
  unreachable: '#d4a017',
  unknown: '#8e8b82',
};

export function DeployMatrix({ cells }: { cells: MatrixCell[] }) {
  if (cells.length === 0) {
    return (
      <div className="claude-card p-6 text-center text-sm text-[var(--text-muted)]">
        清单尚未加载部署格子。加载清单仓库后，这里将展示「项目 × 机器」实时观测矩阵。
      </div>
    );
  }

  return (
    <div className="grid grid-cols-1 gap-2.5 lg:grid-cols-2">
      {cells.map((cell) => {
        const isBad = cell.status === 'unhealthy' || cell.status === 'unreachable';
        const dot = dotColors[cell.status] ?? dotColors.unknown;
        return (
          <div
            key={`${cell.project}@${cell.server}`}
            data-testid={`matrix-cell-${cell.project}-${cell.server}`}
            className={`claude-card p-3 text-xs ${isBad ? 'border-[#c64545]/70' : ''}`}
          >
            <div className="flex items-center justify-between gap-2">
              <div className="flex min-w-0 items-center gap-2">
                <span className="h-2.5 w-2.5 shrink-0 rounded-full" style={{ backgroundColor: dot }} />
                <span className="truncate font-medium text-[var(--text-ink)]">{cell.project}</span>
                <span className="text-[var(--text-muted)]">@</span>
                <span className="font-code truncate text-[var(--text-body)]">{cell.server}</span>
              </div>
              <span className="font-code shrink-0 rounded-[4px] bg-[var(--bg-soft)] px-1.5 py-0.5 text-[11px] text-[var(--text-ink)]">
                {cell.version || 'unknown'}
              </span>
            </div>
            <div className="mt-2 flex flex-wrap items-center gap-2 font-code text-[11px] text-[var(--text-muted)]">
              <span>{cell.os}</span>
              <span>·</span>
              <span>{cell.accessType}</span>
              <span>·</span>
              <span>磁盘 {cell.diskUsedPct}%</span>
              {cell.weakVerify && <span className="rounded-[4px] bg-[#d4a017]/20 px-1 text-[#d4a017]">弱验证</span>}
              {cell.tags?.map((t) => (
                <span key={t} className="rounded-full bg-[var(--bg-soft)] px-1.5 py-0.5">
                  {t}
                </span>
              ))}
            </div>
            {cell.error && <div className="mt-1.5 font-code text-[11px] text-[#c64545]">{cell.error}</div>}
          </div>
        );
      })}
    </div>
  );
}
