/* Adapted from Mose Status Badges (MIT, Motion Kit contributors). Single read-only badge. */
(() => {
  const tag = 'motion-status-badge';
  if (customElements.get(tag)) return;

  const RING = 'M12 21a9 9 0 1 1 0-18 9 9 0 0 1 0 18';
  const ICONS = {
    draft: 'M7 3h7l5 5v13H7zM14 3v5h5',
    pending_approval: 'M12 3.5 21 19.5H3L12 3.5zM12 9v5m0 3h.01',
    blocked: RING + 'M12 8v5m0 3h.01',
    approved: RING + 'M8 12.5l2.5 2.5 5.5-6',
    superseded: 'M8 7h11v11H8zM5 4h11v11',
    rejected: RING + 'M9 9l6 6m0-6-6 6',
    cancelled: RING + 'M8 12h8',
    running: 'M12 3a9 9 0 1 0 9 9',
    succeeded: RING + 'M8 12.5l2.5 2.5 5.5-6',
    halted: RING + 'M10 9v6m4-6v6',
    failed: RING + 'M9 9l6 6m0-6-6 6',
    resolved: RING + 'M8 12.5l2.5 2.5 5.5-6',
  };

  const LABELS = {
    draft: '草稿',
    pending_approval: '待批准',
    blocked: '已阻断',
    approved: '已批准',
    superseded: '已替代',
    rejected: '已驳回',
    cancelled: '已撤回',
    running: '执行中',
    succeeded: '已成功',
    halted: '已停下',
    failed: '回滚失败',
    resolved: '已闭环',
  };

  class StatusBadge extends HTMLElement {
    static get observedAttributes() {
      return ['value'];
    }
    constructor() {
      super();
      this.attachShadow({ mode: 'open' });
    }

    connectedCallback() {
      this.watchTheme();
      this.render();
    }
    disconnectedCallback() {
      this.themeObs?.disconnect();
    }
    watchTheme() {
      this.themeObs?.disconnect();
      const root = this.closest('[data-theme]') || document.documentElement;
      this.themeObs = new MutationObserver(() => this.render());
      this.themeObs.observe(root, { attributes: true, attributeFilter: ['data-theme'] });
    }

    attributeChangedCallback() {
      if (this.isConnected) this.render();
    }
    render() {
      const raw = this.getAttribute('value') || 'draft';
      const value = LABELS[raw] ? raw : 'draft';
      const label = LABELS[value] || raw;
      const dark = Boolean(this.closest('[data-theme="dark"]'));
      const pal = this.palette(value, dark);
      this.setAttribute('data-status', value);
      this.setAttribute('role', 'status');
      this.setAttribute('aria-label', label);
      this.shadowRoot.innerHTML = `<style>
        :host { display:inline-flex; vertical-align:middle; }
        .badge {
          display:inline-flex; align-items:center; gap:5px;
          height:22px; padding:0 8px; border-radius:9999px;
          font:500 11px/1 Inter, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
          border:1px solid ${pal.bd}; background:${pal.bg}; color:${pal.fg};
        }
        svg { width:13px; height:13px; flex:none; }
        .spin { animation: turn 1.4s linear infinite; }
        @keyframes turn { to { transform: rotate(360deg); } }
        @media (prefers-reduced-motion: reduce) {
          *, *::before, *::after { animation:none !important; transition:none !important; }
        }
      </style>
      <span class="badge">
        <svg class="${value === 'running' ? 'spin' : ''}" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="${ICONS[value]}"/></svg>
        <span>${label}</span>
      </span>`;
    }
    palette(value, dark) {
      const light = {
        pending_approval: { bg: '#f6e6df', fg: '#8a4330', bd: '#e4c2b4' },
        blocked: { bg: '#f8e8e6', fg: '#9a2f2f', bd: '#eccfcb' },
        running: { bg: '#e4f3f0', fg: '#1f6a5d', bd: '#c5e2db' },
        succeeded: { bg: '#e7f4ea', fg: '#1f6b38', bd: '#cfe6d4' },
        resolved: { bg: '#e7f4ea', fg: '#1f6b38', bd: '#cfe6d4' },
        failed: { bg: '#f8e8e6', fg: '#9a2f2f', bd: '#eccfcb' },
        rejected: { bg: '#f8e8e6', fg: '#9a2f2f', bd: '#eccfcb' },
        halted: { bg: '#f8efd4', fg: '#8a6808', bd: '#ead9a4' },
        approved: { bg: '#e4f3f0', fg: '#1f6a5d', bd: '#c5e2db' },
        draft: { bg: '#efe9de', fg: '#6c6a64', bd: '#e6dfd8' },
        superseded: { bg: '#efe9de', fg: '#6c6a64', bd: '#e6dfd8' },
        cancelled: { bg: '#efe9de', fg: '#6c6a64', bd: '#e6dfd8' },
      };
      const night = {
        pending_approval: { bg: '#3a2a24', fg: '#f0c2b0', bd: '#5a3d32' },
        blocked: { bg: '#3a2220', fg: '#f0b4ae', bd: '#5a3330' },
        running: { bg: '#1d3330', fg: '#b7e0d6', bd: '#2d4a44' },
        succeeded: { bg: '#1d3324', fg: '#b7e0c2', bd: '#2d4a36' },
        resolved: { bg: '#1d3324', fg: '#b7e0c2', bd: '#2d4a36' },
        failed: { bg: '#3a2220', fg: '#f0b4ae', bd: '#5a3330' },
        rejected: { bg: '#3a2220', fg: '#f0b4ae', bd: '#5a3330' },
        halted: { bg: '#3a3118', fg: '#f0d48a', bd: '#5a4a22' },
        approved: { bg: '#1d3330', fg: '#b7e0d6', bd: '#2d4a44' },
        draft: { bg: '#252320', fg: '#a09d96', bd: '#34312d' },
        superseded: { bg: '#252320', fg: '#a09d96', bd: '#34312d' },
        cancelled: { bg: '#252320', fg: '#a09d96', bd: '#34312d' },
      };
      return (dark ? night : light)[value] || (dark ? night.draft : light.draft);
    }
  }
  customElements.define(tag, StatusBadge);
})();
