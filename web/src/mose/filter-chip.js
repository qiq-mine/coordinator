/* Adapted from Mose Filter Chip (MIT / Kubai Icons contributors). Compact console filter. */
(() => {
  const tag = 'motion-filter-chip';
  if (customElements.get(tag)) return;

  class FilterChip extends HTMLElement {
    static get observedAttributes() {
      return ['label', 'options', 'selected'];
    }
    constructor() {
      super();
      this.attachShadow({ mode: 'open' });
      this.open = false;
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
    selectedSet() {
      return new Set((this.getAttribute('selected') || '').split(',').map((s) => s.trim()).filter(Boolean));
    }
    optionList() {
      return (this.getAttribute('options') || '').split(',').map((s) => s.trim()).filter(Boolean);
    }
    emit(selected) {
      this.dispatchEvent(new CustomEvent('filter-change', {
        bubbles: true,
        composed: true,
        detail: { selected, count: selected.length },
      }));
    }
    render() {
      const dark = Boolean(this.closest('[data-theme="dark"]'));
      const bg = dark ? '#252320' : '#faf9f5';
      const fg = dark ? '#faf9f5' : '#141413';
      const muted = dark ? '#a09d96' : '#6c6a64';
      const bd = dark ? '#34312d' : '#e6dfd8';
      const selected = this.selectedSet();
      const options = this.optionList();
      const label = this.getAttribute('label') || '筛选';
      this.shadowRoot.innerHTML = `<style>
        :host { display:inline-block; position:relative; }
        .chip {
          display:flex; align-items:center; height:28px; border-radius:9999px;
          border:1px solid ${bd}; background:${bg}; color:${fg};
        }
        button { border:0; background:transparent; color:inherit; cursor:pointer; font:500 12px Inter, sans-serif; }
        .main { display:flex; align-items:center; gap:6px; padding:0 10px; height:100%; }
        b { min-width:16px; height:16px; border-radius:9999px; background:${dark ? '#1f1e1b' : '#efe9de'}; color:${muted}; font-size:10px; display:grid; place-items:center; padding:0 4px; }
        .reset { width:26px; height:100%; color:${muted}; border-left:1px solid ${bd}; }
        .panel {
          position:absolute; top:calc(100% + 6px); left:0; z-index:5; min-width:160px;
          background:${bg}; border:1px solid ${bd}; border-radius:8px; padding:4px;
        }
        .panel button { width:100%; display:flex; justify-content:space-between; padding:6px 8px; border-radius:6px; }
        .panel button[aria-pressed="true"] { background:${dark ? '#1f1e1b' : '#efe9de'}; }
        button:focus-visible { outline:2px solid #cc785c; outline-offset:1px; }
        @media (prefers-reduced-motion: reduce) {
          *, *::before, *::after { animation:none !important; transition:none !important; }
        }
      </style>
      <div class="chip">
        <button class="main" type="button" aria-expanded="${this.open}" aria-haspopup="listbox">
          <span>${label}</span>${selected.size ? `<b>${selected.size}</b>` : ''}
        </button>
        ${selected.size ? '<button class="reset" type="button" aria-label="清空筛选">×</button>' : ''}
      </div>
      <div class="panel" ${this.open ? '' : 'hidden'} role="listbox"></div>`;
      const panel = this.shadowRoot.querySelector('.panel');
      options.forEach((opt) => {
        const btn = document.createElement('button');
        btn.type = 'button';
        btn.setAttribute('aria-pressed', String(selected.has(opt)));
        btn.textContent = opt;
        btn.addEventListener('click', () => {
          const next = this.selectedSet();
          if (next.has(opt)) next.delete(opt); else next.add(opt);
          this.setAttribute('selected', Array.from(next).join(','));
          this.emit(Array.from(next));
        });
        panel.append(btn);
      });
      this.shadowRoot.querySelector('.main').addEventListener('click', () => {
        this.open = !this.open;
        this.render();
      });
      this.shadowRoot.querySelector('.reset')?.addEventListener('click', () => {
        this.setAttribute('selected', '');
        this.emit([]);
      });
    }
  }
  customElements.define(tag, FilterChip);
})();
