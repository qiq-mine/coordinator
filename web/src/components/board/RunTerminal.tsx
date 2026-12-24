import type { StepRecord } from '../../api/types';

interface RunTerminalProps {
  title: string;
  steps: StepRecord[];
}

export function RunTerminal({ title, steps }: RunTerminalProps) {
  return (
    <div className="claude-terminal overflow-hidden">
      <div className="claude-terminal-bar flex items-center justify-between px-3 py-2 text-xs">
        <div className="flex items-center gap-2">
          <span className="h-2 w-2 rounded-full bg-[#5db8a6]" />
          <span className="font-code text-[#faf9f5]">{title}</span>
        </div>
        <span className="font-code text-[11px]">{steps.length} steps</span>
      </div>
      <div className="max-h-96 space-y-2 overflow-y-auto p-3 text-xs">
        {steps.length === 0 ? (
          <div className="font-code text-[#a09d96]">等待执行步骤输出…</div>
        ) : (
          steps.map((st, idx) => {
            const ok = st.status === 'succeeded' || st.status === 'started';
            return (
              <div key={`${st.id}-${idx}`} className="claude-terminal-inner rounded-[8px] border border-[#2d2b27] p-2.5">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <span className="font-code text-[11px] text-[#e8a55a]">[{st.phase}]</span>
                    <span className="font-medium text-[#faf9f5]">{st.stepName}</span>
                    <span className="font-code text-[11px] text-[#a09d96]">@{st.server}</span>
                  </div>
                  <span className="font-code text-[11px]" style={{ color: ok ? '#5db872' : '#c64545' }}>
                    rc={st.exitCode} · {st.durationMs}ms
                  </span>
                </div>
                {st.verdict && (
                  <div className="mt-1 text-[11px] text-[#5db8a6]">
                    判定：{st.verdict} {st.verdictReason ? `— ${st.verdictReason}` : ''}
                  </div>
                )}
                {st.output && (
                  <pre className="font-code mt-1.5 overflow-x-auto whitespace-pre text-[11px] leading-relaxed text-[#faf9f5]">
                    {st.output}
                  </pre>
                )}
              </div>
            );
          })
        )}
      </div>
    </div>
  );
}
