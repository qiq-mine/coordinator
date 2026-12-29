import { useState } from 'react';
import type { PlanCardView } from '../../api/types';
import { StatusBadge } from '../../mose/StatusBadge';
import { PlanDiffView } from './PlanDiffView';

interface PlanCardProps {
  plan: PlanCardView;
  onApprove?: (id: string, hash: string) => void;
  onReject?: (id: string, reason: string) => void;
  onCancel?: (id: string) => void;
  onStart?: (id: string) => void;
  onResolve?: (id: string, note: string) => void;
  onDispose?: (id: string, action: 'rollback' | 'continue') => void;
  onReviseRequest?: (planId: string, instruction: string) => void;
  busy?: boolean;
}

function formatDurationNs(ns: number): string {
  if (!ns || ns <= 0) return '-';
  const sec = Math.round(ns / 1e9);
  if (sec < 60) return `${sec}s`;
  return `${Math.floor(sec / 60)}m${sec % 60 > 0 ? `${sec % 60}s` : ''}`;
}

export function PlanCard({
  plan,
  onApprove,
  onReject,
  onCancel,
  onStart,
  onResolve,
  onDispose,
  onReviseRequest,
  busy = false,
}: PlanCardProps) {
  const [showCommands, setShowCommands] = useState(false);
  const [noteInput, setNoteInput] = useState('');
  const canApprove = plan.status === 'pending_approval';
  const canCancel = plan.status === 'approved';
  const canStart = plan.status === 'approved';
  const canResolve = plan.status === 'failed';
  const canDispose = plan.status === 'halted' || plan.status === 'failed';

  return (
    <article
      data-testid={`plan-card-${plan.id}`}
      className="claude-card flex flex-col gap-3 p-4 text-sm text-[var(--text-ink)]"
    >
      {/* Header */}
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="flex items-center gap-2">
            <h3 className="font-editorial text-xl leading-tight">{plan.title || `发布 ${plan.project}`}</h3>
            <StatusBadge status={plan.status} />
          </div>
          <div className="mt-1 flex flex-wrap items-center gap-2 font-code text-xs text-[var(--text-muted)]">
            <span>{plan.id}</span>
            <span>·</span>
            <span>rev {plan.revision}</span>
            <span>·</span>
            <span>{plan.project}</span>
            <span>·</span>
            <span className="text-[var(--text-ink)]">{plan.version}</span>
            <span
              title={plan.hash}
              className="rounded-[4px] border border-[var(--border-hairline)] bg-[var(--bg-soft)] px-1.5 py-0.5 text-[11px]"
            >
              sha:{plan.shortHash}
            </span>
          </div>
        </div>
        <div className="text-right font-code text-xs text-[var(--text-muted)]">
          <div>预估 {formatDurationNs(plan.impact?.estimatedDuration)}</div>
          <div>{plan.impact?.downtime ? '有短暂切流' : '无停机'}</div>
        </div>
      </div>

      {/* 弱验证提示 */}
      {plan.weakVerify && (
        <div className="rounded-[8px] border border-[#d4a017]/50 bg-[#d4a017]/10 px-3 py-2 text-xs text-[var(--text-ink)]">
          <strong>验证依据较弱：</strong>项目未配置 healthUrl，已回退为端口/进程检查。
        </div>
      )}

      {/* 不可逆步骤警示 */}
      {plan.irreversible && plan.irreversible.length > 0 && (
        <div className="rounded-[8px] border border-[#c64545]/60 bg-[#c64545]/10 px-3 py-2 text-xs">
          <div className="font-medium text-[#c64545]">不可逆步骤（不在自动回滚范围内）</div>
          <ul className="mt-1 space-y-1 text-[var(--text-body)]">
            {plan.irreversible.map((ir, idx) => (
              <li key={idx}>
                <span className="font-code font-medium">{ir.step}</span>：{ir.failureHandling}
              </li>
            ))}
          </ul>
        </div>
      )}

      {/* 产物元数据 */}
      {plan.artifact && (
        <div className="rounded-[8px] border border-[var(--border-hairline)] bg-[var(--bg-soft)] px-3 py-2 font-code text-xs">
          <div className="overflow-x-auto whitespace-nowrap">
            <span className="text-[var(--text-muted)]">artifact: </span>
            {plan.artifact.url}
          </div>
          <div className="mt-1 overflow-x-auto whitespace-nowrap text-[var(--text-muted)]">
            sha256: <span className="text-[var(--text-ink)]">{plan.artifact.sha256}</span> · {plan.artifact.size} B ({plan.artifact.source})
          </div>
        </div>
      )}

      {/* 偏离手册标记 */}
      {plan.deviations && plan.deviations.length > 0 && (
        <div className="rounded-[8px] border border-[#e8a55a]/60 bg-[#e8a55a]/10 px-3 py-2 text-xs">
          <span className="font-medium">偏离部署手册：</span>
          {plan.deviations.map((d) => `${d.step}（${d.reason}）`).join('；')}
        </div>
      )}

      {/* 与上一版差异 */}
      {plan.diff && <PlanDiffView diff={plan.diff} />}

      {/* 风险与不确定 */}
      <div className="grid grid-cols-1 gap-2 text-xs sm:grid-cols-2">
        <div className="rounded-[8px] border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3 py-2">
          <div className="mb-1 font-medium text-[var(--text-muted)]">风险</div>
          <div>{plan.risks?.length ? plan.risks.join('；') : '无'}</div>
        </div>
        <div className="rounded-[8px] border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3 py-2">
          <div className="mb-1 font-medium text-[var(--text-muted)]">失败预案</div>
          <div>
            停在：{plan.failurePlan?.stopAt || '当前波次'} · 回滚：{plan.failurePlan?.rollbackTo || '上一版本'}
          </div>
        </div>
      </div>

      {/* 锁定命令折叠预览（深色终端窗） */}
      {plan.waves && plan.waves.length > 0 && (
        <div>
          <button
            type="button"
            onClick={() => setShowCommands((v) => !v)}
            className="btn-hairline px-3 py-1.5 text-xs"
          >
            {showCommands ? '隐藏锁定命令' : `展开锁定命令（${plan.waves.length} 个波次）`}
          </button>
          {showCommands && (
            <div className="claude-terminal mt-2 overflow-hidden">
              <div className="claude-terminal-bar flex items-center justify-between px-3 py-1.5 text-[11px]">
                <span>LOCKED SNAPSHOT COMMANDS</span>
                <span className="font-code">sha:{plan.shortHash}</span>
              </div>
              <div className="max-h-72 space-y-3 overflow-y-auto p-3 text-xs">
                {plan.waves.map((w) => (
                  <div key={w.index}>
                    <div className="mb-1 font-medium text-[#e8a55a]">
                      波次 {w.index + 1}：{w.name}
                    </div>
                    {w.targets.map((t) => (
                      <div key={t.server} className="mb-2 rounded-[8px] bg-[#1f1e1b] p-2">
                        <div className="mb-1 text-[#5db8a6]">
                          {t.server} ({t.os}) · {t.dir}
                        </div>
                        <pre className="font-code overflow-x-auto whitespace-pre text-[11px] leading-relaxed text-[#faf9f5]">
                          {t.deploy.map((s) => `# [deploy] ${s.name}\n${s.run}`).join('\n\n')}
                        </pre>
                      </div>
                    ))}
                  </div>
                ))}
              </div>
            </div>
          )}
        </div>
      )}

      {/* 批准信息或人工闭环 */}
      {plan.approvedBy && (
        <div className="text-xs text-[var(--text-muted)]">
          已由 <span className="font-medium text-[var(--text-ink)]">{plan.approvedBy}</span> 批准
        </div>
      )}
      {plan.resolutionNote && (
        <div className="text-xs text-[var(--text-muted)]">闭环备注：{plan.resolutionNote}</div>
      )}

      {/* 操作栏 */}
      {(canApprove || canCancel || canStart || canResolve || canDispose) && (
        <div className="flex flex-wrap items-center gap-2 border-t border-[var(--border-hairline)] pt-3">
          {canApprove && (
            <>
              <button
                type="button"
                disabled={busy}
                onClick={() => onApprove?.(plan.id, plan.hash)}
                className="btn-coral px-4 py-2 text-sm"
                aria-busy={busy}
              >
                {busy ? '正在提交批准…' : '批准计划'}
              </button>
              <button
                type="button"
                disabled={busy}
                onClick={() => onReject?.(plan.id, noteInput || '人工驳回')}
                className="btn-hairline px-3 py-2 text-xs"
              >
                {busy ? '正在提交…' : '驳回'}
              </button>
              <input
                type="text"
                value={noteInput}
                onChange={(e) => setNoteInput(e.target.value)}
                placeholder="一句话修改计划或填写驳回理由…"
                className="min-w-[180px] flex-1 border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3 py-1.5 text-xs outline-none focus:border-[#4176e6]"
              />
              {onReviseRequest && noteInput.trim() && (
                <button
                  type="button"
                  disabled={busy}
                  onClick={() => {
                    onReviseRequest(plan.id, noteInput.trim());
                    setNoteInput('');
                  }}
                  className="btn-hairline px-3 py-2 text-xs"
                >
                  修改
                </button>
              )}
            </>
          )}
          {canCancel && (
            <button type="button" disabled={busy} onClick={() => onCancel?.(plan.id)} className="btn-hairline px-3 py-2 text-xs">
              撤回已批准计划
            </button>
          )}
          {canStart && (
            <button type="button" disabled={busy} onClick={() => onStart?.(plan.id)} className="btn-hairline px-3 py-2 text-xs">
              启动已批准计划
            </button>
          )}
          {canDispose && (
            <div className="flex w-full flex-wrap items-center gap-2">
              <button
                type="button"
                disabled={busy}
                onClick={() => onDispose?.(plan.id, 'rollback')}
                className="btn-hairline px-3 py-2 text-xs"
              >
                回滚到上一版本
              </button>
              {plan.status === 'halted' && (
                <button
                  type="button"
                  disabled={busy}
                  onClick={() => onDispose?.(plan.id, 'continue')}
                  className="btn-hairline px-3 py-2 text-xs"
                >
                  版本未变时继续
                </button>
              )}
            </div>
          )}
          {canResolve && (
            <div className="flex w-full items-center gap-2">
              <input
                type="text"
                value={noteInput}
                onChange={(e) => setNoteInput(e.target.value)}
                placeholder="填写人工处理闭环备注…"
                className="flex-1 border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3 py-1.5 text-xs outline-none focus:border-[#4176e6]"
              />
              <button
                type="button"
                disabled={busy || !noteInput.trim()}
                onClick={() => onResolve?.(plan.id, noteInput.trim())}
                className="btn-hairline px-3 py-2 text-xs"
              >
                标记已闭环
              </button>
            </div>
          )}
        </div>
      )}
    </article>
  );
}
