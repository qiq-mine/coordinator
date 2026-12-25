/* Adapted from Mose Toast Stack (MIT, Motion Kit contributors). Host-driven notifications. */
(() => {
  const tag = 'motion-toast-stack';
  if (customElements.get(tag)) return;

  const ICONS = {
    success: 'M5 12l4 4 10-10',
    error: 'M12 4q2-4 4 0l7 13q1 3-2 3H3q-3 0-2-3z',
    info: 'M12 8h.01M11 12h1v5h1',
  };

  class ToastStack extends HTMLElement {
    static get observedAttributes() {
      return ['messages'];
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
    parseMessages() {
      try {
        const raw = JSON.parse(this.getAttribute('messages') || '[]');
        return Array.isArray(raw) ? raw.slice(0, 4) : [];
      } catch {
        return [];
      }
    }
    render() {
      const dark = Boolean(this.closest('[data-theme="dark"]'));
      const items = this.parseMessages();
      const bg = dark ? '#252320' : '#faf9f5';
      const fg = dark ? '#faf9f5' : '#141413';
      const muted = dark ? '#a09d96' : '#6c6a64';
      const bd = dark ? '#34312d' : '#e6dfd8';
      this.shadowRoot.innerHTML = `<style>
        :host { display:block; width:min(100%, 340px); }
        .stack { display:flex; flex-direction:column; gap:8px; }
        .card {
          display:flex; align-items:flex-start; gap:10px;
          padding:10px 10px 10px 12px; border-radius:12px;
          background:${bg}; color:${fg}; border:1px solid ${bd};
          animation: show .28s ease both;
        }
        .ico {
          width:22px; height:22px; border-radius:8px; display:grid; place-items:center; flex:none;
        }
        strong { display:block; font:500 13px/1.3 Inter, sans-serif; }
        span { display:block; margin-top:2px; font:400 12px/1.4 Inter, sans-serif; color:${muted}; }
        button {
          margin-left:auto; width:28px; height:28px; border:0; border-radius:8px;
          background:transparent; color:${muted}; cursor:pointer;
        }
        button:focus-visible { outline:2px solid #cc785c; outline-offset:2px; }
        @keyframes show { from { opacity:0; transform:translateY(8px); } }
        @media (prefers-reduced-motion: reduce) {
          *, *::before, *::after { animation:none !important; transition:none !important; }
        }
      </style>
      <div class="stack" aria-live="polite"></div>`;
      const stack = this.shadowRoot.querySelector('.stack');
      items.forEach((item, index) => {
        const kind = item.kind === 'success' || item.kind === 'error' ? item.kind : 'info';
        const tint = kind === 'success' ? '#5db872' : kind === 'error' ? '#c64545' : '#cc785c';
        const card = document.createElement('div');
        card.className = 'card';
        card.dataset.kind = kind;
        card.innerHTML = `<div class="ico" style="background:${tint}22;color:${tint}">
            <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true"><path d="${ICONS[kind]}"/></svg>
          </div>
          <div><strong></strong><span></span></div>
          <button type="button" aria-label="关闭通知">×</button>`;
        card.querySelector('strong').textContent = item.title || '';
        card.querySelector('span').textContent = item.body || '';
        card.querySelector('button').addEventListener('click', () => {
          this.dispatchEvent(new CustomEvent('toast-dismiss', { bubbles: true, composed: true, detail: { index, id: item.id } }));
        });
        stack.append(card);
      });
    }
  }
  customElements.define(tag, ToastStack);
})();
