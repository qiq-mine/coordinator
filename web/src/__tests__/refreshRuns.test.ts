import { describe, expect, it } from 'vitest';
import type { PlanCardView } from '../api/types';
import { historyPlansForRunPrefetch } from '../refreshRuns';

function plan(id: string, status: PlanCardView['status']): PlanCardView {
  return {
    id,
    title: id,
    revision: 1,
    project: 'portal',
    ref: 'v1',
    version: 'v1',
    status,
    hash: 'abc',
    shortHash: 'abc',
    failurePlan: { stopAt: '当前波次', rollbackTo: '上一版' },
    impact: { estimatedDuration: 1, downtime: false, downtimeNote: '无' },
    weakVerify: false,
    createdAt: '2026-12-29T15:57:10Z',
    updatedAt: '2026-12-29T15:57:23Z',
  };
}

describe('historyPlansForRunPrefetch', () => {
  it('caps newest history plans and still includes older running plans', () => {
    const plans = [
      plan('p1', 'succeeded'),
      plan('p2', 'succeeded'),
      plan('p3', 'pending_approval'),
      plan('p4', 'failed'),
      plan('p5', 'running'),
    ];
    expect(historyPlansForRunPrefetch(plans, 2).map((p) => p.id)).toEqual(['p1', 'p2', 'p5']);
  });
});
