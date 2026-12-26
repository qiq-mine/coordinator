import './status.css';

export interface ToastMessage {
  id: string;
  kind: 'success' | 'error' | 'info';
  title: string;
  body?: string;
}

const RING = 'M12 21a9 9 0 1 1 0-18 9 9 0 0 1 0 18';

const ICONS = {
  success: `${RING}M8 12.5l2.5 2.5 5.5-6`,
  error: 'M12 3.5 21 19.5H3L12 3.5zM12 9v5m0 3h.01',
  info: `${RING}M12 11v5m0-8h.01`,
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
            <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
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
