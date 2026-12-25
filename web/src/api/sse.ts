import { AuthRequiredError, getChatSessionId, getOperatorToken } from './client';
import type { ExecutorEvent, PlanCardView, ToolTraceEvent } from './types';

export interface ChatSSEHandlers {
  onTrace?: (trace: ToolTraceEvent) => void;
  onText?: (text: string) => void;
  onPlanCard?: (card: PlanCardView) => void;
  onError?: (err: string) => void;
  onDone?: () => void;
}

export async function streamChat(message: string, handlers: ChatSSEHandlers, signal?: AbortSignal): Promise<void> {
  const token = getOperatorToken();
  const resp = await fetch('/api/chat', {
    method: 'POST',
    headers: {
      'Content-Type': 'application/json',
      ...(token ? { Authorization: `Bearer ${token}` } : {}),
    },
    body: JSON.stringify({ message, sessionId: getChatSessionId() }),
    signal,
  });

  if (resp.status === 401) {
    throw new AuthRequiredError();
  }
  if (!resp.ok || !resp.body) {
    throw new Error(`chat stream failed: HTTP ${resp.status}`);
  }

  const reader = resp.body.getReader();
  const decoder = new TextDecoder();
  let buffer = '';

  while (true) {
    const { done, value } = await reader.read();
    if (done) break;
    buffer += decoder.decode(value, { stream: true });

    const blocks = buffer.split('\n\n');
    buffer = blocks.pop() ?? '';

    for (const block of blocks) {
      let evName = 'message';
      let dataLine = '';
      for (const line of block.split('\n')) {
        if (line.startsWith('event:')) evName = line.slice(6).trim();
        if (line.startsWith('data:')) dataLine += line.slice(5).trim();
      }
      if (!dataLine) continue;
      try {
        const payload = JSON.parse(dataLine);
        if (evName === 'tool_trace' && payload.trace) handlers.onTrace?.(payload.trace);
        else if (evName === 'text' && payload.text) handlers.onText?.(payload.text);
        else if (evName === 'plan_card') handlers.onPlanCard?.(payload as PlanCardView);
        else if (evName === 'error') handlers.onError?.(payload.error || 'unknown error');
        else if (evName === 'done') handlers.onDone?.();
      } catch {
        // ignore malformed chunk
      }
    }
  }
}

export function subscribeEvents(onEvent: (ev: ExecutorEvent) => void): () => void {
  const es = new EventSource('/api/events');
  const handle = (e: MessageEvent) => {
    try {
      onEvent(JSON.parse(e.data) as ExecutorEvent);
    } catch {
      // ignore
    }
  };
  for (const name of ['step', 'run_started', 'plan_succeeded', 'plan_halted', 'plan_failed', 'patrol_updated']) {
    es.addEventListener(name, handle);
  }
  return () => es.close();
}
