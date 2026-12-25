import { useState } from 'react';
import './status.css';

export function FilterChip({
  label,
  options,
  selected,
  onChange,
}: {
  label: string;
  options: string[];
  selected: string[];
  onChange: (next: string[]) => void;
}) {
  const [open, setOpen] = useState(false);

  const toggle = (opt: string) => {
    onChange(selected.includes(opt) ? selected.filter((item) => item !== opt) : [...selected, opt]);
  };

  return (
    <div className="filter-chip" data-testid={`filter-chip-${label}`}>
      <div className="filter-chip-bar">
        <button type="button" className="filter-chip-main" aria-expanded={open} aria-haspopup="listbox" onClick={() => setOpen((v) => !v)}>
          <span>{label}</span>
          {selected.length > 0 && <b>{selected.length}</b>}
        </button>
        {selected.length > 0 && (
          <button type="button" className="filter-chip-reset" aria-label="清空筛选" onClick={() => onChange([])}>
            ×
          </button>
        )}
      </div>
      {open && (
        <div className="filter-chip-panel" role="listbox">
          {options.map((opt) => (
            <button key={opt} type="button" aria-pressed={selected.includes(opt)} onClick={() => toggle(opt)}>
              {opt}
            </button>
          ))}
        </div>
      )}
    </div>
  );
}
