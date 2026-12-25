import './status.css';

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
  if (items.length === 0) return null;

  return (
    <div className="release-track" data-testid="release-track">
      <h3>发布轨迹</h3>
      <nav>
        {items.map((item) => (
          <button
            key={item.id}
            type="button"
            aria-pressed={item.id === selected}
            onClick={() => onSelect(item.id)}
          >
            <i aria-hidden="true" />
            <span>{item.label}</span>
            <small>{item.meta}</small>
          </button>
        ))}
      </nav>
    </div>
  );
}
