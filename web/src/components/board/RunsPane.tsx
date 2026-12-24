import { useState } from 'react';
import type { PlanCardView, StepRecord } from '../../api/types';
import { PlanCard } from '../plan/PlanCard';
import { RunTerminal } from './RunTerminal';

interface RunsPaneProps {
  plans: PlanCardView[];
  liveStepsByPlan: Record<string, StepRecord[]>;
  onCancel?: (id: string) => void;
  onResolve?: (id: string, note: string) => void;
}

export function RunsPane({ plans, liveStepsByPlan, onCancel, onResolve }: RunsPaneProps) {
  const [selectedPlanId, setSelectedPlanId] = useState<string>('');
  const historyPlans = plans.filter((p) =>
    ['approved', 'running', 'succeeded', 'halted', 'failed', 'resolved', 'cancelled', 'rejected'].includes(p.status),
  );

  const activeId = selectedPlanId || historyPlans[0]?.id || '';
  const activeSteps = liveStepsByPlan[activeId] ?? [];

  if (historyPlans.length === 0) {
    return (
      <div className="claude-card p-6 text-center text-sm text-[var(--text-muted)]">
        暂无执行记录。批准计划后，这里将实时滚动深色终端输出与验证判定结果。
      </div>
    );
  }

  return (
    <div className="space-y-4">
      {activeId && <RunTerminal title={`RUN STREAM · ${activeId}`} steps={activeSteps} />}
      <div className="space-y-3">
        {historyPlans.map((p) => (
          <div key={p.id} onClick={() => setSelectedPlanId(p.id)} className="cursor-pointer">
            <PlanCard plan={p} onCancel={onCancel} onResolve={onResolve} />
          </div>
        ))}
      </div>
    </div>
  );
}
