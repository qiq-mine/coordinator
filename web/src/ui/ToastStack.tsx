import './status.css';

export interface ToastMessage {
  id: string;
  kind: 'success' | 'error' | 'info';
  title: string;
  body?: string;
}

const ICONS = {
  success: 'M5 12l4 4 10-10',
  error: 'M12 4q2-4 4 0l7 13q1 3-2 3H3q-3 0-2-3z',
  info: 'M12 8h.01M11 12h1v5h1',
};

export function ToastStack({
  messages,
  onDismiss,
}: {
  messages: ToastMessage[];
  onDismiss: (id: string) => void;
}) {
  if (messages.length === 0) return null;

  return (
    <div className="toast-stack" data-testid="toast-stack" aria-live="polite">
      {messages.slice(-4).map((item) => (
        <div key={item.id} className={`toast-card toast-${item.kind}`}>
          <span className="toast-ico" aria-hidden="true">
            <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
              <path d={ICONS[item.kind]} />
            </svg>
          </span>
          <div>
            <strong>{item.title}</strong>
            {item.body && <span>{item.body}</span>}
          </div>
          <button type="button" aria-label="关闭通知" onClick={() => onDismiss(item.id)}>
            ×
          </button>
        </div>
      ))}
    </div>
  );
}
