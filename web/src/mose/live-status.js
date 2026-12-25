/* Adapted from Mose Live Status (MIT, Motion Kit contributors). Read-only capsule. */
(() => {
  const tag = 'motion-live-status';
  if (customElements.get(tag)) return;

  const STATES = {
    healthy: { label: '健康', icon: '●' },
    unhealthy: { label: '异常', icon: '▲' },
    unreachable: { label: '不可达', icon: '■' },
    unknown: { label: '未知', icon: '○' },
  };

  class LiveStatus extends HTMLElement {
    static get observedAttributes() {
      return ['value', 'pulse'];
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
      const raw = this.getAttribute('value') || 'unknown';
      const value = STATES[raw] ? raw : 'unknown';
      const pulse = this.getAttribute('pulse') !== 'false' && value === 'healthy';
      const meta = STATES[value];
      this.setAttribute('data-status', value);
      this.setAttribute('role', 'status');
      this.setAttribute('aria-label', meta.label);
      this.shadowRoot.innerHTML = `<style>
        :host { display:inline-flex; vertical-align:middle; }
        .pill {
          display:inline-flex; align-items:center; gap:6px;
          height:24px; padding:0 8px; border-radius:9999px;
          font:500 11px/1 Inter, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
          letter-spacing:0; border:1px solid var(--bd); background:var(--bg); color:var(--fg);
        }
        i { position:relative; width:7px; height:7px; border-radius:50%; background:var(--dot); flex:none; }
        .breathe i::after {
          content:""; position:absolute; inset:0; border-radius:50%; background:var(--dot);
          animation:pulse 1.8s ease-out infinite;
        }
        .ico { font-size:9px; line-height:1; }
        @keyframes pulse { from { transform:scale(.9); opacity:.55 } 75%,100% { transform:scale(2.2); opacity:0 } }
        @media (prefers-reduced-motion: reduce) {
          *, *::before, *::after { animation:none !important; transition:none !important; }
        }
        :host-context([data-theme="dark"]) .pill { filter:none; }
      </style>
      <span class="pill ${pulse ? 'breathe' : ''}" part="pill">
        <i aria-hidden="true"></i>
        <span class="ico" aria-hidden="true">${meta.icon}</span>
        <span>${meta.label}</span>
      </span>`;
      const pill = this.shadowRoot.querySelector('.pill');
      const palette = this.palette(value);
      pill.style.cssText = `--bg:${palette.bg};--fg:${palette.fg};--dot:${palette.dot};--bd:${palette.bd}`;
    }

    palette(value) {
      const dark = this.closest('[data-theme="dark"]');
      const light = {
        healthy: { bg: '#e7f4ea', fg: '#1f6b38', dot: '#5db872', bd: '#cfe6d4' },
        unhealthy: { bg: '#f8e8e6', fg: '#9a2f2f', dot: '#c64545', bd: '#eccfcb' },
        unreachable: { bg: '#f8efd4', fg: '#8a6808', dot: '#d4a017', bd: '#ead9a4' },
        unknown: { bg: '#efe9de', fg: '#6c6a64', dot: '#8e8b82', bd: '#e6dfd8' },
      };
      const night = {
        healthy: { bg: '#1d3324', fg: '#b7e0c2', dot: '#5db872', bd: '#2d4a36' },
        unhealthy: { bg: '#3a2220', fg: '#f0b4ae', dot: '#c64545', bd: '#5a3330' },
        unreachable: { bg: '#3a3118', fg: '#f0d48a', dot: '#d4a017', bd: '#5a4a22' },
        unknown: { bg: '#252320', fg: '#a09d96', dot: '#8e8b82', bd: '#34312d' },
      };
      return (dark ? night : light)[value];
    }
  }

  customElements.define(tag, LiveStatus);
})();
