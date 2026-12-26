import { useEffect, useRef } from 'react';
import './filter-chip.js';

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
  const ref = useRef<HTMLElement | null>(null);

  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    const handler = (ev: Event) => {
      const detail = (ev as CustomEvent<{ selected: string[] }>).detail;
      onChange(detail?.selected ?? []);
    };
    el.addEventListener('filter-change', handler);
    return () => el.removeEventListener('filter-change', handler);
  }, [onChange]);

  return (
    <motion-filter-chip
      ref={ref as never}
      data-testid={`filter-chip-${label}`}
      label={label}
      options={options.join(',')}
      selected={selected.join(',')}
    />
  );
}
