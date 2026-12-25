import type { PlanStatus } from '../api/types';
import './status-badge.js';

export function StatusBadge({ status }: { status: PlanStatus | string }) {
  return <motion-status-badge value={status} data-testid={`status-badge-${status}`} />;
}
