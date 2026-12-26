import { useEffect, useRef } from 'react';
import './release-track.js';

export interface ReleaseTrackItem {
  id: string;
  label: string;
  meta?: string;
}

export function ReleaseTrack({
  items,
  selected,
  onSelect,
}: {
  items: ReleaseTrackItem[];
  selected: string;
  onSelect: (id: string) => void;
}) {
  const ref = useRef<HTMLElement | null>(null);

  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    const handler = (ev: Event) => {
      const id = (ev as CustomEvent<{ id: string }>).detail?.id;
      if (id) onSelect(id);
    };
    el.addEventListener('version-select', handler);
    return () => el.removeEventListener('version-select', handler);
  }, [onSelect]);

  if (items.length === 0) return null;

  return (
    <motion-release-track
      ref={ref as never}
      data-testid="release-track"
      items={JSON.stringify(items)}
      selected={selected}
    />
  );
}
