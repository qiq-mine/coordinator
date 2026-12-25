import type { PlanCardView, ToolTraceEvent } from '../../api/types';
import { PlanCard } from '../plan/PlanCard';
import { Composer } from './Composer';
import { ToolTraceBlock } from './ToolTraceBlock';

export interface ChatMessage {
  id: string;
  role: 'user' | 'assistant';
  text?: string;
  traces?: ToolTraceEvent[];
  planCard?: PlanCardView;
  error?: string;
}

interface ChatPaneProps {
  messages: ChatMessage[];
  busy: boolean;
  sending?: boolean;
  onSend: (text: string) => void;
  onApprove: (id: string, hash: string) => void;
  onReject: (id: string, reason: string) => void;
  onCancel: (id: string) => void;
  onResolve: (id: string, note: string) => void;
}

export function ChatPane({
  messages,
  busy,
  sending = false,
  onSend,
  onApprove,
  onReject,
  onCancel,
  onResolve,
}: ChatPaneProps) {
  return (
    <section className="flex h-full min-h-0 flex-col border-r border-[var(--border-hairline)] bg-[var(--bg-canvas)]">
      <div className="flex-1 space-y-4 overflow-y-auto p-4">
        {messages.length === 0 && (
          <div className="py-10 text-center">
            <h2 className="font-editorial text-3xl text-[var(--text-ink)]">发布与维护工作台</h2>
            <p className="mx-auto mt-2 max-w-md text-sm text-[var(--text-muted)]">
              智能体只读探测与规划；改动目标机器必须经你批准锁定快照后，由纯 Go 执行器执行。
            </p>
            <p className="mx-auto mt-3 max-w-md text-xs text-[var(--text-muted)]">当前没有对话。发送指令后，探测轨迹和计划卡会出现在这里。</p>
          </div>
        )}
        {messages.map((m) => (
          <div key={m.id} className={m.role === 'user' ? 'flex justify-end' : 'space-y-2'}>
            {m.role === 'user' ? (
              <div className="max-w-[85%] rounded-[12px] border border-[var(--border-hairline)] bg-[var(--bg-card)] px-3.5 py-2.5 text-sm text-[var(--text-ink)]">
                {m.text}
              </div>
            ) : (
              <div className="space-y-2">
                {m.traces?.map((tr, idx) => (
                  <ToolTraceBlock key={idx} trace={tr} />
                ))}
                {m.text && <div className="text-sm leading-relaxed text-[var(--text-body)] whitespace-pre-wrap">{m.text}</div>}
                {m.error && (
                  <div className="rounded-[8px] border border-[#c64545]/50 bg-[#c64545]/10 px-3 py-2 text-xs text-[#c64545]">
                    {m.error}
                  </div>
                )}
                {m.planCard && (
                  <PlanCard
                    plan={m.planCard}
                    onApprove={onApprove}
                    onReject={onReject}
                    onCancel={onCancel}
                    onResolve={onResolve}
                  />
                )}
              </div>
            )}
          </div>
        ))}
      </div>
      <Composer onSend={onSend} disabled={busy} sending={sending} />
    </section>
  );
}
