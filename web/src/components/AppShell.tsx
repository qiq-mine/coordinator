import type { ReactNode } from 'react';

interface AppShellProps {
  theme: 'light' | 'dark';
  onToggleTheme: () => void;
  hasToken: boolean;
  onOpenTokenModal: () => void;
  onReloadInventory?: () => void;
  activeCount: number;
  children: ReactNode;
}

/** 品牌标识。 */
function SpikeMark() {
  return (
    <svg width="20" height="20" viewBox="0 0 24 24" fill="none" aria-hidden="true">
      <g stroke="currentColor" strokeWidth="2.2" strokeLinecap="round">
        <line x1="12" y1="2.5" x2="12" y2="21.5" />
        <line x1="2.5" y1="12" x2="21.5" y2="12" />
        <line x1="5.3" y1="5.3" x2="18.7" y2="18.7" />
        <line x1="18.7" y1="5.3" x2="5.3" y2="18.7" />
      </g>
    </svg>
  );
}

export function AppShell({
  theme,
  onToggleTheme,
  hasToken,
  onOpenTokenModal,
  onReloadInventory,
  activeCount,
  children,
}: AppShellProps) {
  return (
    <div data-theme={theme} className="flex h-screen flex-col bg-[var(--bg-canvas)] text-[var(--text-ink)]">
      <header className="flex h-16 shrink-0 items-center justify-between border-b border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-5">
        <div className="flex items-center gap-3">
          <span className="text-[var(--text-ink)]">
            <SpikeMark />
          </span>
          <h1 className="font-editorial text-[26px] leading-none">coordinator</h1>
          <span className="ml-2 flex items-center gap-1.5 rounded-full border border-[var(--border-hairline)] bg-[var(--bg-card)] px-2.5 py-0.5 text-xs text-[var(--text-muted)]">
            <span
              className="inline-block h-2 w-2 rounded-full"
              style={{ backgroundColor: activeCount > 0 ? '#5db8a6' : '#5db872' }}
            />
            {activeCount > 0 ? `${activeCount} 个项目执行中` : '空闲就绪'}
          </span>
        </div>

        <div className="flex items-center gap-2">
          <button type="button" onClick={onToggleTheme} className="ds-pill px-3.5 py-1.5 text-xs">
            {theme === 'light' ? '深色控制台' : '浅色画布'}
          </button>
          <button type="button" onClick={onOpenTokenModal} className="ds-pill px-3.5 py-1.5 text-xs">
            {hasToken ? '口令已设置' : '设置操作口令'}
          </button>
          {onReloadInventory && (
            <button type="button" onClick={onReloadInventory} className="ds-pill px-3.5 py-1.5 text-xs">
              重载清单
            </button>
          )}
        </div>
      </header>

      <main className="min-h-0 flex-1 overflow-hidden">{children}</main>
    </div>
  );
}
