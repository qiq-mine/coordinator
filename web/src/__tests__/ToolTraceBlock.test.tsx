import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { ToolTraceBlock } from '../components/chat/ToolTraceBlock';

describe('ToolTraceBlock', () => {
  it('is collapsed by default and toggles dark code output on click', () => {
    render(
      <ToolTraceBlock
        trace={{
          toolName: 'probe_cells',
          summary: '探测 portal 2 台节点',
          output: 'gz-1: v1.2.2 healthy\ngz-2: v1.2.2 healthy',
          durationMs: 42,
        }}
      />,
    );

    expect(screen.queryByText(/gz-1: v1.2.2 healthy/)).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole('button'));
    expect(screen.getByText(/gz-1: v1.2.2 healthy/)).toBeInTheDocument();
  });
});
