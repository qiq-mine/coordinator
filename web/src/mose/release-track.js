/* Adapted from Mose Release Track (MIT, Motion Kit contributors). Console history rail. */
(() => {
  const tag = 'motion-release-track';
  if (customElements.get(tag)) return;

  class ReleaseTrack extends HTMLElement {
    static get observedAttributes() {
      return ['items', 'selected'];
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
    parseItems() {
      try {
        const raw = JSON.parse(this.getAttribute('items') || '[]');
        return Array.isArray(raw) ? raw : [];
      } catch {
        return [];
      }
    }
    render() {
      const dark = Boolean(this.closest('[data-theme="dark"]'));
      const items = this.parseItems();
      const selected = this.getAttribute('selected') || (items[0] && items[0].id) || '';
      const bg = dark ? '#252320' : '#efe9de';
      const fg = dark ? '#faf9f5' : '#141413';
      const muted = dark ? '#a09d96' : '#6c6a64';
      const bd = dark ? '#34312d' : '#e6dfd8';
      const rail = dark ? '#3a3732' : '#e6dfd8';
      this.shadowRoot.innerHTML = `<style>
        :host { display:block; }
        .paper { background:${bg}; color:${fg}; border:1px solid ${bd}; border-radius:12px; padding:12px; }
        h3 { margin:0 0 8px; font:500 13px Inter, sans-serif; }
        nav { position:relative; }
        nav:before { content:""; position:absolute; left:8px; top:10px; bottom:10px; width:2px; background:${rail}; }
        button {
          position:relative; z-index:1; display:flex; align-items:center; gap:10px; width:100%;
          height:32px; border:0; background:transparent; color:${muted}; cursor:pointer;
          font:500 12px Inter, sans-serif; text-align:left;
        }
        i { width:10px; height:10px; border-radius:50%; background:${rail}; border:2px solid ${bg}; flex:none; }
        button[aria-pressed="true"] { color:${fg}; }
        button[aria-pressed="true"] i { background:#cc785c; }
        small { margin-left:auto; font:400 11px ui-monospace, monospace; }
        button:focus-visible { outline:2px solid #cc785c; outline-offset:1px; }
        @media (prefers-reduced-motion: reduce) {
          *, *::before, *::after { animation:none !important; transition:none !important; }
        }
      </style>
      <div class="paper"><h3>发布轨迹</h3><nav></nav></div>`;
      const nav = this.shadowRoot.querySelector('nav');
      items.forEach((item) => {
        const btn = document.createElement('button');
        btn.type = 'button';
        btn.setAttribute('aria-pressed', String(item.id === selected));
        btn.innerHTML = `<i aria-hidden="true"></i><span></span><small></small>`;
        btn.querySelector('span').textContent = item.label || item.id;
        btn.querySelector('small').textContent = item.meta || '';
        btn.addEventListener('click', () => {
          this.setAttribute('selected', item.id);
          this.dispatchEvent(new CustomEvent('version-select', {
            bubbles: true, composed: true, detail: { id: item.id },
          }));
        });
        nav.append(btn);
      });
    }
  }
  customElements.define(tag, ReleaseTrack);
})();
