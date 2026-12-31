import { useEffect, useState } from 'react';
import type { PlanCardView, StepRecord } from '../../api/types';
import { ReleaseTrack } from '../../mose/ReleaseTrack';
import { PlanCard } from '../plan/PlanCard';
import { RunTerminal } from './RunTerminal';

interface RunsPaneProps {
  plans: PlanCardView[];
  liveStepsByPlan: Record<string, StepRecord[]>;
  onNeedSteps?: (planId: string) => void;
  onCancel?: (id: string) => void;
  onStart?: (id: string) => void;
  onResolve?: (id: string, note: string) => void;
  onDispose?: (id: string, action: 'rollback' | 'continue') => void;
}

export function RunsPane({ plans, liveStepsByPlan, onNeedSteps, onCancel, onStart, onResolve, onDispose }: RunsPaneProps) {
  const [selectedPlanId, setSelectedPlanId] = useState<string>('');
  const historyPlans = plans.filter((p) =>
    ['approved', 'running', 'succeeded', 'halted', 'failed', 'resolved', 'cancelled', 'rejected'].includes(p.status),
  );

  const activeId = selectedPlanId || historyPlans[0]?.id || '';
  const activeSteps = liveStepsByPlan[activeId] ?? [];

  useEffect(() => {
    if (activeId && liveStepsByPlan[activeId] === undefined) {
      onNeedSteps?.(activeId);
    }
  }, [activeId, liveStepsByPlan, onNeedSteps]);

  if (historyPlans.length === 0) {
    return (
      <div className="claude-card p-6 text-center text-sm text-[var(--text-muted)]">
        暂无执行记录。批准计划后，这里将实时滚动深色终端输出与验证判定结果。
      </div>
    );
  }

  const STATUS_LABELS: Record<string, string> = {
    approved: '已批准',
    running: '执行中',
    succeeded: '已成功',
    halted: '已停下',
    failed: '回滚失败',
    resolved: '已闭环',
    cancelled: '已撤回',
    rejected: '已驳回',
  };

  const running = historyPlans.find((p) => p.id === activeId && p.status === 'running');
  const progress = running
    ? Math.min(100, Math.round(((liveStepsByPlan[running.id] ?? []).filter((s) => s.status === 'succeeded').length /
        Math.max(1, (liveStepsByPlan[running.id] ?? []).length)) * 100))
    : 0;

  return (
    <div className="space-y-4">
      <ReleaseTrack
        items={historyPlans.map((p) => ({
          id: p.id,
          label: `${p.project} ${p.version}`,
          meta: STATUS_LABELS[p.status] ?? p.status,
        }))}
        selected={activeId}
        onSelect={setSelectedPlanId}
      />
      {running && (
        <div className="claude-card p-3" data-testid="run-progress">
          <div className="mb-1 flex items-center justify-between text-xs">
            <span>执行进度 · {running.id}</span>
            <span className="font-code">{(liveStepsByPlan[running.id] ?? []).length === 0 ? '等待步骤回报' : `${progress}%`}</span>
          </div>
          <div className="h-1.5 overflow-hidden rounded-full bg-[var(--bg-soft)]" role="progressbar" aria-valuenow={progress} aria-valuemin={0} aria-valuemax={100} aria-label="执行进度">
            <div className="h-full bg-[#4176e6]" style={{ width: `${progress}%` }} />
          </div>
        </div>
      )}
      {activeId && <RunTerminal title={`RUN STREAM · ${activeId}`} steps={activeSteps} />}
      <div className="space-y-3">
        {historyPlans.map((p) => (
          <div key={p.id} onClick={() => setSelectedPlanId(p.id)} className="cursor-pointer">
            <PlanCard plan={p} onCancel={onCancel} onStart={onStart} onResolve={onResolve} onDispose={onDispose} />
          </div>
        ))}
      </div>
    </div>
  );
}
