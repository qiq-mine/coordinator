import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { ToastStack } from '../ui/ToastStack';

describe('ToastStack', () => {
  it('renders success, error, and info toasts with text labels', () => {
    render(
      <ToastStack
        messages={[
          { id: '1', kind: 'success', title: '计划已批准', body: '执行器将按锁定快照开始发布' },
          { id: '2', kind: 'error', title: '操作失败', body: '需要输入操作口令' },
          { id: '3', kind: 'info', title: '需要操作口令', body: '请先设置操作口令后再执行写操作' },
        ]}
        onDismiss={() => {}}
      />,
    );

    expect(screen.getByText('计划已批准')).toBeInTheDocument();
    expect(screen.getByText('操作失败')).toBeInTheDocument();
    expect(screen.getByText('需要操作口令')).toBeInTheDocument();
  });
});
