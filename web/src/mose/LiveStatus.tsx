import './live-status.js';

const ALLOWED = new Set(['healthy', 'unhealthy', 'unreachable', 'unknown']);

export function LiveStatus({ status }: { status: string }) {
  const value = ALLOWED.has(status) ? status : 'unknown';
  return <motion-live-status value={value} data-testid={`live-status-${value}`} />;
}
