import { useEffect, useRef, useState, type FormEvent } from 'react';

interface ComposerProps {
  onSend: (text: string) => void;
  disabled?: boolean;
  sending?: boolean;
}

export function Composer({ onSend, disabled, sending = false }: ComposerProps) {
  const [text, setText] = useState('');
  const inputRef = useRef<HTMLTextAreaElement>(null);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault();
        inputRef.current?.focus();
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, []);

  const handleSubmit = (e: FormEvent) => {
    e.preventDefault();
    const trimmed = text.trim();
    if (!trimmed || disabled) return;
    onSend(trimmed);
    setText('');
  };

  return (
    <form onSubmit={handleSubmit} className="border-t border-[var(--border-hairline)] bg-[var(--bg-canvas)] p-3">
      <div className="ds-glass-composer flex items-end gap-2 p-2.5 pl-4">
        <textarea
          ref={inputRef}
          value={text}
          onChange={(e) => setText(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Enter' && !e.shiftKey) {
              e.preventDefault();
              handleSubmit(e);
            }
          }}
          rows={2}
          placeholder="输入指令，例如：「发布 portal 到 v1.2.3」…（⌘K / Ctrl+K 聚焦，Enter 发送）"
          className="flex-1 resize-none bg-transparent px-2 py-1 text-sm text-[var(--text-ink)] placeholder:text-[var(--text-muted)] focus:outline-none"
        />
        <button
          type="submit"
          disabled={disabled || !text.trim()}
          className="ds-send shrink-0"
          aria-busy={sending}
          aria-label={sending ? '发送中' : '发送'}
          title={sending ? '发送中' : '发送（Enter）'}
        >
          {sending ? '…' : '↑'}
        </button>
      </div>
    </form>
  );
}
