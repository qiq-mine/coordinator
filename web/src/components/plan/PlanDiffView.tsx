import type { PlanDiff } from '../../api/types';

export function PlanDiffView({ diff }: { diff: PlanDiff }) {
  if (!diff.changes || diff.changes.length === 0) return null;
  return (
    <div className="rounded-[8px] border border-[#302d29] bg-[#1f1e1b] p-3 text-xs text-[#faf9f5]">
      <div className="mb-1.5 flex items-center gap-2 text-[#a09d96]">
        <span>与上一版差异</span>
        <span className="font-code text-[#e8a55a]">
          {diff.fromId} → {diff.toId}
        </span>
      </div>
      <ul className="font-code space-y-1 overflow-x-auto whitespace-pre text-[11px] text-[#5db8a6]">
        {diff.changes.map((c, idx) => (
          <li key={idx}>~ {c}</li>
        ))}
      </ul>
    </div>
  );
}
