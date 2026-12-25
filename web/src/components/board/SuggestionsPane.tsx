import { useMemo, useState } from 'react';
import type { Suggestion } from '../../api/types';
import { FilterChip } from '../../mose/FilterChip';

interface SuggestionsPaneProps {
  suggestions: Suggestion[];
  busy?: boolean;
  onDismiss: (id: string) => void;
  onCreatePlan: (id: string) => void;
}

const KIND_LABELS: Record<string, string> = {
  unreachable: '连不上',
  unhealthy: '不健康',
  disk_high: '磁盘告警',
  version_drift: '版本不一致',
  old_releases: '旧版本目录',
};

const STATUS_LABELS: Record<string, string> = {
  open: '待处理',
  planned: '已出计划',
  dismissed: '已忽略',
  resolved: '已恢复',
};

const SEVERITY_DOT: Record<string, string> = {
  error: 'bg-[#c64545]',
  warning: 'bg-[#d4a017]',
  info: 'bg-[#5db8a6]',
};

const SEVERITY_LABELS: Record<string, string> = {
  error: '错误',
  warning: '警告',
  info: '提示',
};

export function SuggestionsPane({ suggestions, busy = false, onDismiss, onCreatePlan }: SuggestionsPaneProps) {
  const [kindFilter, setKindFilter] = useState<string[]>([]);
  const [statusFilter, setStatusFilter] = useState<string[]>([]);

  const kindOptions = useMemo(
    () => Array.from(new Set(suggestions.map((s) => KIND_LABELS[s.kind] ?? s.kind))),
    [suggestions],
  );
  const statusOptions = useMemo(
    () => Array.from(new Set(suggestions.map((s) => STATUS_LABELS[s.status] ?? s.status))),
    [suggestions],
  );

  const visible = suggestions.filter((s) => {
    const kind = KIND_LABELS[s.kind] ?? s.kind;
    const status = STATUS_LABELS[s.status] ?? s.status;
    if (kindFilter.length && !kindFilter.includes(kind)) return false;
    if (statusFilter.length && !statusFilter.includes(status)) return false;
    return true;
  });

  if (suggestions.length === 0) {
    return (
      <div className="claude-card p-6 text-center text-sm text-[var(--text-muted)]">
        当前没有维护建议，定时巡检将在后台持续监测节点状态。
      </div>
    );
  }

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center gap-2">
        <FilterChip label="类型" options={kindOptions} selected={kindFilter} onChange={setKindFilter} />
        <FilterChip label="状态" options={statusOptions} selected={statusFilter} onChange={setStatusFilter} />
        <span className="text-xs text-[var(--text-muted)]">显示 {visible.length} / {suggestions.length}</span>
      </div>
      {visible.length === 0 && (
        <div className="claude-card p-4 text-center text-sm text-[var(--text-muted)]">没有符合当前筛选的建议。</div>
      )}
      {visible.map((s) => {
        const isOpen = s.status === 'open';
        return (
          <article key={s.id} className="claude-card p-4">
            <header className="flex flex-wrap items-start justify-between gap-2">
              <div className="min-w-0 flex-1">
                <div className="flex flex-wrap items-center gap-2 text-xs text-[var(--text-muted)]">
                  <span
                    className={`inline-block h-2 w-2 rounded-full ${SEVERITY_DOT[s.severity] ?? 'bg-[#8e8b82]'}`}
                    aria-hidden="true"
                  />
                  <span>{SEVERITY_LABELS[s.severity] ?? s.severity}</span>
                  <span className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-1.5 py-0.5 font-medium text-[var(--text-ink)]">
                    {KIND_LABELS[s.kind] ?? s.kind}
                  </span>
                  <span className="font-code">{s.project}</span>
                  {s.server && <span className="font-code">@ {s.server}</span>}
                  <span>累计 {s.count} 次</span>
                  <span className="rounded-[4px] border border-[var(--border-hairline)] px-1.5 py-0.5">
                    {STATUS_LABELS[s.status] ?? s.status}
                  </span>
                </div>
                <h3 className="mt-1.5 text-sm font-medium text-[var(--text-ink)]">{s.title}</h3>
                {s.detail && <p className="mt-1 text-xs leading-relaxed text-[var(--text-body)]">{s.detail}</p>}
              </div>

              {isOpen && (
                <div className="flex shrink-0 items-center gap-2">
                  <button
                    type="button"
                    disabled={busy}
                    onClick={() => onDismiss(s.id)}
                    className="btn-hairline px-3 py-1.5 text-xs"
                  >
                    忽略
                  </button>
                  <button
                    type="button"
                    disabled={busy}
                    onClick={() => onCreatePlan(s.id)}
                    className="btn-coral px-3 py-1.5 text-xs"
                  >
                    据此出计划
                  </button>
                </div>
              )}
            </header>

            {s.evidence && s.evidence.length > 0 && (
              <div className="claude-terminal mt-3 overflow-hidden">
                <div className="claude-terminal-bar flex items-center justify-between px-3 py-1.5 text-[11px]">
                  <span>排查证据（只读）</span>
                  <span className="font-code">{s.evidence.length} 条</span>
                </div>
                <pre className="claude-terminal-inner m-0 overflow-x-auto px-3 py-2 text-[11px] leading-relaxed text-[#faf9f5]">
                  {s.evidence.join('\n')}
                </pre>
              </div>
            )}
          </article>
        );
      })}
    </div>
  );
}
