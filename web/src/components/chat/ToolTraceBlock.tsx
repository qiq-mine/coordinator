import { useState } from 'react';
import type { ToolTraceEvent } from '../../api/types';

interface ToolTraceBlockProps {
  trace: ToolTraceEvent;
  defaultOpen?: boolean;
}

export function ToolTraceBlock({ trace, defaultOpen = false }: ToolTraceBlockProps) {
  const [open, setOpen] = useState(defaultOpen);

  return (
    <div className="my-2 overflow-hidden rounded-[12px] border border-[var(--border-hairline)] bg-[#181715] text-[#faf9f5]">
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        aria-expanded={open}
        className="flex w-full items-center justify-between gap-3 bg-[#252320] px-3 py-2 text-left text-xs hover:bg-[#2c2a26]"
      >
        <div className="flex min-w-0 items-center gap-2">
          <span className="inline-block h-2 w-2 shrink-0 rounded-full bg-[#5db8a6]" />
          <span className="font-code shrink-0 font-medium text-[#e8a55a]">{trace.toolName}</span>
          <span className="truncate text-[#a09d96]">{trace.summary}</span>
        </div>
        <div className="flex shrink-0 items-center gap-2 font-code text-[11px] text-[#a09d96]">
          <span>{trace.durationMs}ms</span>
          <span>{open ? '收起' : '展开'}</span>
        </div>
      </button>
      {open && (
        <pre className="font-code max-h-64 overflow-x-auto overflow-y-auto whitespace-pre bg-[#1f1e1b] p-3 text-xs leading-relaxed text-[#faf9f5]">
          {trace.output || '(无输出)'}
        </pre>
      )}
    </div>
  );
}
