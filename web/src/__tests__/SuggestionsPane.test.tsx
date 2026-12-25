import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import type { Suggestion } from '../api/types';
import { SuggestionsPane } from '../components/board/SuggestionsPane';

const sample: Suggestion = {
  id: 'sug-1',
  dedupeKey: 'abc',
  kind: 'unhealthy',
  project: 'portal',
  server: 'gz-prod-1',
  severity: 'error',
  title: 'portal 在 gz-prod-1 健康检查异常',
  detail: 'HTTP 502',
  evidence: ['status=unhealthy version=v1.0.0', 'systemctl: failed'],
  status: 'open',
  count: 3,
  consecutiveOk: 0,
  firstSeenAt: '2026-12-25T00:00:00Z',
  lastSeenAt: '2026-12-25T01:00:00Z',
  createdAt: '2026-12-25T00:00:00Z',
  updatedAt: '2026-12-25T01:00:00Z',
};

describe('SuggestionsPane', () => {
  it('renders empty state when there are no suggestions', () => {
    render(<SuggestionsPane suggestions={[]} onDismiss={() => {}} onCreatePlan={() => {}} />);
    expect(screen.getByText(/当前没有维护建议/)).toBeInTheDocument();
  });

  it('renders dark evidence block and handles dismiss / create-plan actions', () => {
    const onDismiss = vi.fn();
    const onCreatePlan = vi.fn();
    render(<SuggestionsPane suggestions={[sample]} onDismiss={onDismiss} onCreatePlan={onCreatePlan} />);

    expect(screen.getByText('portal 在 gz-prod-1 健康检查异常')).toBeInTheDocument();
    expect(screen.getByText(/累计 3 次/)).toBeInTheDocument();
    expect(screen.getByText(/systemctl: failed/)).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: '忽略' }));
    expect(onDismiss).toHaveBeenCalledWith('sug-1');

    fireEvent.click(screen.getByRole('button', { name: '据此出计划' }));
    expect(onCreatePlan).toHaveBeenCalledWith('sug-1');
  });

  it('hides action buttons for non-open suggestions', () => {
    render(
      <SuggestionsPane
        suggestions={[{ ...sample, status: 'dismissed' }]}
        onDismiss={() => {}}
        onCreatePlan={() => {}}
      />,
    );
    expect(screen.getByText('已忽略')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: '忽略' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: '据此出计划' })).not.toBeInTheDocument();
  });

  it('renders filter chips for triage without hiding open suggestion actions by default', () => {
    render(<SuggestionsPane suggestions={[sample]} onDismiss={() => {}} onCreatePlan={() => {}} />);
    expect(screen.getByTestId('filter-chip-类型')).toBeInTheDocument();
    expect(screen.getByTestId('filter-chip-状态')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: '忽略' })).toBeInTheDocument();
  });
});
