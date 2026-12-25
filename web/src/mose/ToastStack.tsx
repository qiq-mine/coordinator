import { useEffect, useRef } from 'react';
import './toast-stack.js';

export interface ToastMessage {
  id: string;
  kind: 'success' | 'error' | 'info';
  title: string;
  body?: string;
}

export function ToastStack({
  messages,
  onDismiss,
}: {
  messages: ToastMessage[];
  onDismiss: (id: string) => void;
}) {
  const ref = useRef<HTMLElement | null>(null);

  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    const handler = (ev: Event) => {
      const detail = (ev as CustomEvent<{ id?: string }>).detail;
      if (detail?.id) onDismiss(detail.id);
    };
    el.addEventListener('toast-dismiss', handler);
    return () => el.removeEventListener('toast-dismiss', handler);
  }, [onDismiss]);

  if (messages.length === 0) return null;

  return (
    <div className="pointer-events-none fixed right-4 bottom-4 z-40">
      <div className="pointer-events-auto">
        <motion-toast-stack
          ref={ref as never}
          data-testid="toast-stack"
          messages={JSON.stringify(messages)}
        />
      </div>
    </div>
  );
}
