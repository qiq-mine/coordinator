import type { PlanCardView } from './api/types';

export const HISTORY_PLAN_STATUSES = [
  'approved',
  'running',
  'succeeded',
  'halted',
  'failed',
  'resolved',
  'cancelled',
  'rejected',
] as const;

/** Cap per-refresh runs+steps fetches. Plans are listed newest-first. */
export const RUN_STEPS_PREFETCH_LIMIT = 10;

export function isHistoryPlan(plan: PlanCardView): boolean {
  return (HISTORY_PLAN_STATUSES as readonly string[]).includes(plan.status);
}

/** Prefetch the newest N history plans, plus any approved/running plans outside that window. */
export function historyPlansForRunPrefetch(
  plans: PlanCardView[],
  limit = RUN_STEPS_PREFETCH_LIMIT,
): PlanCardView[] {
  const history = plans.filter(isHistoryPlan);
  const selected = history.slice(0, Math.max(0, limit));
  const seen = new Set(selected.map((p) => p.id));
  for (const plan of history) {
    if ((plan.status === 'running' || plan.status === 'approved') && !seen.has(plan.id)) {
      selected.push(plan);
      seen.add(plan.id);
    }
  }
  return selected;
}
