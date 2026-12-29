import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import type { PlanCardView } from '../api/types';
import { PlanCard } from '../components/plan/PlanCard';

const samplePlan: PlanCardView = {
  id: 'plan-101',
  title: '发布 portal v1.2.3',
  revision: 2,
  parentId: 'plan-100',
  project: 'portal',
  ref: 'v1.2.3',
  version: 'v1.2.3',
  status: 'pending_approval',
  hash: 'abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789',
  shortHash: 'abcdef012345',
  failurePlan: { stopAt: '当前波次', rollbackTo: 'v1.2.2' },
  risks: ['无'],
  uncertainties: ['无'],
  impact: { estimatedDuration: 180e9, downtime: false, downtimeNote: '无停机' },
  weakVerify: true,
  irreversible: [{ step: 'db-migrate', failureHandling: '手工执行反向迁移 SQL' }],
  artifact: {
    url: 'https://artifacts.internal/portal/v1.2.3.tar.gz',
    sha256: '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef',
    size: 4096,
    source: 'ci',
  },
  diff: { fromId: 'plan-100', toId: 'plan-101', changes: ['version: v1.2.2 -> v1.2.3'] },
  createdAt: '2026-12-24T10:00:00Z',
  updatedAt: '2026-12-24T10:00:00Z',
};

describe('PlanCard', () => {
  it('renders locked snapshot metadata, irreversible warning, weak verify, and calls onApprove with hash', () => {
    const onApprove = vi.fn();
    render(<PlanCard plan={samplePlan} onApprove={onApprove} />);

    expect(screen.getByText('sha:abcdef012345')).toBeInTheDocument();
    expect(screen.getByText(/验证依据较弱/)).toBeInTheDocument();
    expect(screen.getByText(/不可逆步骤/)).toBeInTheDocument();
    expect(screen.getByText(/手工执行反向迁移 SQL/)).toBeInTheDocument();
    expect(screen.getByText(/version: v1.2.2 -> v1.2.3/)).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: '批准计划' }));
    expect(onApprove).toHaveBeenCalledWith('plan-101', samplePlan.hash);
    const badge = screen.getByTestId('status-badge-pending_approval');
    expect(badge.shadowRoot?.textContent).toContain('待批准');
    expect(badge.shadowRoot?.querySelector('path')?.getAttribute('d')).toContain('M12 9v5');
  });

  it('renders all 12 plan statuses as read-only badges with text', () => {
    const cases: Array<[PlanCardView['status'], string]> = [
      ['draft', '草稿'],
      ['pending_approval', '待批准'],
      ['blocked', '已阻断'],
      ['approved', '已批准'],
      ['superseded', '已替代'],
      ['rejected', '已驳回'],
      ['cancelled', '已撤回'],
      ['running', '执行中'],
      ['succeeded', '已成功'],
      ['halted', '已停下'],
      ['failed', '回滚失败'],
      ['resolved', '已闭环'],
    ];
    for (const [status, label] of cases) {
      const { unmount } = render(<PlanCard plan={{ ...samplePlan, status }} />);
      expect(screen.getByTestId(`status-badge-${status}`).shadowRoot?.textContent).toContain(label);
      unmount();
    }
  });

  it('offers manual start for approved plans and keeps cancel available', () => {
    const onStart = vi.fn();
    const onCancel = vi.fn();
    render(<PlanCard plan={{ ...samplePlan, status: 'approved' }} onStart={onStart} onCancel={onCancel} />);
    fireEvent.click(screen.getByRole('button', { name: '启动已批准计划' }));
    fireEvent.click(screen.getByRole('button', { name: '撤回已批准计划' }));
    expect(onStart).toHaveBeenCalledWith('plan-101');
    expect(onCancel).toHaveBeenCalledWith('plan-101');
  });

  it('offers rollback and continue actions for a halted plan', () => {
    const onDispose = vi.fn();
    render(<PlanCard plan={{ ...samplePlan, status: 'halted' }} onDispose={onDispose} />);
    fireEvent.click(screen.getByRole('button', { name: '回滚到上一版本' }));
    fireEvent.click(screen.getByRole('button', { name: '版本未变时继续' }));
    expect(onDispose).toHaveBeenNthCalledWith(1, 'plan-101', 'rollback');
    expect(onDispose).toHaveBeenNthCalledWith(2, 'plan-101', 'continue');
  });

  it('shows explicit busy text on approve and reject while a write is in flight', () => {
    render(<PlanCard plan={samplePlan} busy onApprove={() => {}} onReject={() => {}} />);
    expect(screen.getByRole('button', { name: '正在提交批准…' })).toBeDisabled();
    expect(screen.getByRole('button', { name: '正在提交…' })).toBeDisabled();
    expect(screen.getByText(/不可逆步骤/)).toBeInTheDocument();
  });
});
