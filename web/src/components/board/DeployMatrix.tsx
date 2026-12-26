import type { MatrixCell } from '../../api/types';
import { LiveStatus } from '../../mose/LiveStatus';

function friendlyError(error: string): string {
  const cred = error.match(/env var "([^"]+)" for credential is empty/);
  if (cred) return `凭据未配置（${cred[1]}），无法探测这台机器`;
  if (/connection refused/i.test(error)) return '连接被拒绝，机器或通道未就绪';
  if (/timeout|deadline/i.test(error)) return '探测超时，机器无响应';
  return error;
}

export function DeployMatrix({ cells }: { cells: MatrixCell[] }) {
  if (cells.length === 0) {
    return (
      <div className="claude-card p-6 text-center text-sm text-[var(--text-muted)]">
        清单尚未加载部署格子。加载清单仓库后，这里将展示「项目 × 机器」实时观测矩阵。
      </div>
    );
  }

  const rank = (c: MatrixCell) => (c.status === 'unhealthy' || c.status === 'unreachable' ? 0 : c.status === 'healthy' ? 2 : 1);
  const projects = [...new Set(cells.map((c) => c.project))].sort((a, b) => {
    const badA = cells.some((c) => c.project === a && rank(c) === 0) ? 0 : 1;
    const badB = cells.some((c) => c.project === b && rank(c) === 0) ? 0 : 1;
    return badA - badB || a.localeCompare(b);
  });
  const checkedLabel = (iso?: string) => {
    if (!iso) return '';
    const t = new Date(iso).getTime();
    if (Number.isNaN(t)) return '';
    const mins = Math.max(0, Math.round((Date.now() - t) / 60000));
    if (mins < 1) return '刚刚探测';
    if (mins < 60) return `${mins} 分钟前探测`;
    if (mins < 1440) return `${Math.round(mins / 60)} 小时前探测`;
    return `${Math.round(mins / 1440)} 天前探测`;
  };

  const counts = {
    healthy: cells.filter((c) => c.status === 'healthy').length,
    bad: cells.filter((c) => c.status === 'unhealthy' || c.status === 'unreachable').length,
    unknown: cells.filter((c) => c.status !== 'healthy' && c.status !== 'unhealthy' && c.status !== 'unreachable').length,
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
              {cells.some((c) => c.project === project && rank(c) === 0) &&
                ` · ${cells.filter((c) => c.project === project && rank(c) === 0).length} 台异常`}
            </span>
          </div>
          <div className="grid grid-cols-1 gap-2.5 lg:grid-cols-2">
            {cells
              .filter((c) => c.project === project)
              .sort((a, b) => rank(a) - rank(b) || a.server.localeCompare(b.server))
              .map((cell) => {
          const isBad = cell.status === 'unhealthy' || cell.status === 'unreachable';
          return (
            <div
              key={`${cell.project}@${cell.server}`}
              data-testid={`matrix-cell-${cell.project}-${cell.server}`}
              className={`claude-card p-3 text-xs ${isBad ? 'border-l-2 border-l-[#c64545]/70' : ''}`}
            >
              <div className="flex items-center justify-between gap-2">
                <div className="flex min-w-0 items-center gap-2">
                  <LiveStatus status={cell.status} />
                  <span className="font-code truncate font-medium text-[var(--text-ink)]">{cell.server}</span>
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
                <div className="mt-1.5 text-[11px] text-[#c64545]" title={cell.error}>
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
