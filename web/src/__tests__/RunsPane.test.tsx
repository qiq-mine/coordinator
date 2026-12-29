import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { RunsPane } from '../components/board/RunsPane';
import type { PlanCardView, StepRecord } from '../api/types';

const plan: PlanCardView = {
  id: 'plan-ccd818ee',
  title: 'portal 发布 v1.2.3',
  revision: 1,
  project: 'portal',
  ref: 'v1.2.3',
  version: 'v1.2.3',
  status: 'succeeded',
  hash: 'abc',
  shortHash: 'abc',
  waves: [],
  failurePlan: { stopAt: '当前波次', rollbackTo: '上一版' },
  risks: ['无'],
  uncertainties: ['无'],
  impact: { estimatedDuration: 60_000_000_000, downtime: false, downtimeNote: '无' },
  weakVerify: false,
  createdAt: '2026-12-29T15:57:10Z',
  updatedAt: '2026-12-29T15:57:23Z',
};

const steps: StepRecord[] = [
  {
    id: 1,
    runId: 'run-1',
    planId: 'plan-ccd818ee',
    waveIndex: 0,
    server: 'mac-canary-1',
    phase: 'deploy',
    stepName: '切换并重启',
    command: 'portalctl restart',
    deployStarted: true,
    status: 'succeeded',
    exitCode: 0,
    timedOut: false,
    output: 'ok',
    durationMs: 120,
    createdAt: '2026-12-29T15:57:20Z',
  },
];

describe('RunsPane', () => {
  it('shows persisted steps for a finished release', () => {
    render(<RunsPane plans={[plan]} liveStepsByPlan={{ 'plan-ccd818ee': steps }} />);
    expect(screen.getByText('1 steps')).toBeInTheDocument();
    expect(screen.getByText('切换并重启')).toBeInTheDocument();
  });
});
