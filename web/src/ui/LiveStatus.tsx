import './status.css';

const LABELS: Record<string, string> = {
  healthy: '健康',
  unhealthy: '异常',
  unreachable: '不可达',
  unknown: '未知',
};

export function LiveStatus({ status }: { status: string }) {
  const value = LABELS[status] ? status : 'unknown';
  const label = LABELS[value];
  return (
    <span
      className={`live-status live-status-${value}`}
      role="status"
      aria-label={label}
      data-testid={`live-status-${value}`}
    >
      <i aria-hidden="true" />
      <span>{label}</span>
    </span>
  );
}
