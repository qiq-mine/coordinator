import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { ToastStack } from '../mose/ToastStack';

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

    const host = screen.getByTestId('toast-stack');
    const text = host.shadowRoot?.textContent ?? '';
    expect(text).toContain('计划已批准');
    expect(text).toContain('操作失败');
    expect(text).toContain('需要操作口令');
    const paths = [...(host.shadowRoot?.querySelectorAll('path') ?? [])].map((node) => node.getAttribute('d') ?? '');
    expect(paths.some((d) => d.includes('M8 12.5l2.5 2.5'))).toBe(true);
    expect(paths.some((d) => d.includes('M12 9v5'))).toBe(true);
    expect(paths.some((d) => d.includes('M12 11v5'))).toBe(true);
  });
});
