import { useEffect, useState } from 'react';
import type { MatrixCell } from '../../api/types';
import { LiveStatus } from '../../mose/LiveStatus';
import { cellKind, checkedLabel, friendlyError, rankCell } from './matrix';

export function DeployMatrix({ cells }: { cells: MatrixCell[] }) {
  // Re-render once a minute so the "x 分钟前探测" label does not go stale.
  const [, setTick] = useState(0);
  useEffect(() => {
    const id = setInterval(() => setTick((t) => t + 1), 60000);
    return () => clearInterval(id);
  }, []);

  if (cells.length === 0) {
    return (
      <div className="claude-card p-6 text-center text-sm text-[var(--text-muted)]">
        清单尚未加载部署格子。加载清单仓库后，这里将展示「项目 × 机器」实时观测矩阵。
      </div>
    );
  }

  const rank = (c: MatrixCell) => rankCell(c);
  const projects = [...new Set(cells.map((c) => c.project))].sort((a, b) => {
    const worstA = Math.min(...cells.filter((c) => c.project === a).map(rank));
    const worstB = Math.min(...cells.filter((c) => c.project === b).map(rank));
    return worstA - worstB || a.localeCompare(b);
  });

  const counts = {
    healthy: cells.filter((c) => cellKind(c) === 'healthy').length,
    bad: cells.filter((c) => cellKind(c) === 'bad').length,
    unconfigured: cells.filter((c) => cellKind(c) === 'unconfigured').length,
    unknown: cells.filter((c) => cellKind(c) === 'unknown').length,
  };

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-[var(--text-muted)]">
        <span>
          共 <span className="font-medium text-[var(--text-ink)]">{cells.length}</span> 个部署格子
        </span>
        <span className="inline-flex items-center gap-1.5">
          <span className="h-1.5 w-1.5 rounded-full bg-[#5a9e6f]" /> 健康 {counts.healthy}
        </span>
        <span className="inline-flex items-center gap-1.5">
          <span className="h-1.5 w-1.5 rounded-full bg-[#c64545]" /> 异常/不可达 {counts.bad}
        </span>
        {counts.unconfigured > 0 && (
          <span className="inline-flex items-center gap-1.5">
            <span className="h-1.5 w-1.5 rounded-full bg-[#d4a017]" /> 未配置凭据 {counts.unconfigured}
          </span>
        )}
        {counts.unknown > 0 && (
          <span className="inline-flex items-center gap-1.5">
            <span className="h-1.5 w-1.5 rounded-full bg-[#d4a017]" /> 未知 {counts.unknown}
          </span>
        )}
      </div>
      {projects.map((project) => (
        <div key={project} className="space-y-2">
          <div className="flex items-baseline gap-2 pt-1">
            <h3 className="text-sm font-medium text-[var(--text-ink)]">{project}</h3>
            <span className="text-[11px] text-[var(--text-muted)]">
              {cells.filter((c) => c.project === project).length} 台机器
              {cells.some((c) => c.project === project && cellKind(c) === 'bad') &&
                ` · ${cells.filter((c) => c.project === project && cellKind(c) === 'bad').length} 台异常`}
              {cells.some((c) => c.project === project && cellKind(c) === 'unconfigured') &&
                ` · ${cells.filter((c) => c.project === project && cellKind(c) === 'unconfigured').length} 台未配置凭据`}
            </span>
          </div>
          <div className="grid grid-cols-1 gap-2.5 lg:grid-cols-2">
            {cells
              .filter((c) => c.project === project)
              .sort((a, b) => rank(a) - rank(b) || a.server.localeCompare(b.server))
              .map((cell) => {
                const kind = cellKind(cell);
                const isBad = kind === 'bad';
                const isUnconfigured = kind === 'unconfigured';
                return (
                  <div
                    key={`${cell.project}@${cell.server}`}
                    data-testid={`matrix-cell-${cell.project}-${cell.server}`}
                    className={`claude-card p-3 text-xs ${
                      isBad
                        ? 'border-l-2 border-l-[#c64545]/70'
                        : isUnconfigured
                          ? 'border-l-2 border-l-[#d4a017]/70'
                          : ''
                    }`}
                  >
                    <div className="flex items-center justify-between gap-2">
                      <div className="flex min-w-0 items-center gap-2">
                        {/* Never probed due to a missing credential: show 未知, not 不可达. */}
                        <LiveStatus status={isUnconfigured ? 'unknown' : cell.status} />
                        <span className="font-code truncate font-medium text-[var(--text-ink)]">{cell.server}</span>
                        {isUnconfigured && (
                          <span className="shrink-0 rounded-[4px] bg-[#d4a017]/20 px-1.5 py-0.5 text-[11px] text-[#a16207]">
                            未配置
                          </span>
                        )}
                      </div>
                      {cell.version && cell.version !== 'unknown' ? (
                        <span className="font-code shrink-0 rounded-[4px] bg-[var(--bg-soft)] px-1.5 py-0.5 text-[11px] text-[var(--text-ink)]">
                          {cell.version}
                        </span>
                      ) : (
                        <span className="shrink-0 text-[11px] text-[var(--text-muted)]">版本未知</span>
                      )}
                    </div>
                    <div className="mt-2 flex flex-wrap items-center gap-2 font-code text-[11px] text-[var(--text-muted)]">
                      <span>{cell.os}</span>
                      <span>·</span>
                      <span>{cell.accessType}</span>
                      {cell.diskUsedPct > 0 && (
                        <>
                          <span>·</span>
                          <span>磁盘 {cell.diskUsedPct}%</span>
                        </>
                      )}
                      {cell.checkedAt && <span>{checkedLabel(cell.checkedAt)}</span>}
                      {cell.weakVerify && <span className="rounded-[4px] bg-[#d4a017]/20 px-1 text-[#d4a017]">弱验证</span>}
                      {cell.tags?.map((t) => (
                        <span key={t} className="rounded-full bg-[var(--bg-soft)] px-1.5 py-0.5">
                          {t}
                        </span>
                      ))}
                    </div>
                    {cell.error && (
                      <div
                        className={`mt-1.5 text-[11px] ${isUnconfigured ? 'text-[#a16207]' : 'text-[#c64545]'}`}
                        title={cell.error}
                      >
                        {friendlyError(cell.error)}
                      </div>
                    )}
                  </div>
                );
              })}
          </div>
        </div>
      ))}
    </div>
  );
}
