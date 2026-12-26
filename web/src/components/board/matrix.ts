import type { MatrixCell } from '../../api/types';

/** A probe error that means a credential was never configured, not that a machine is down. */
const CREDENTIAL_ERROR_RE = /env var "([^"]+)" for credential is empty/;

export function extractCredentialName(error?: string): string | null {
  if (!error) return null;
  const match = error.match(CREDENTIAL_ERROR_RE);
  return match ? match[1] : null;
}

export function isCredentialMissing(error?: string): boolean {
  return extractCredentialName(error) !== null;
}

export function friendlyError(error: string): string {
  const cred = extractCredentialName(error);
  if (cred) return `凭据未配置（${cred}），无法探测这台机器`;
  if (/connection refused/i.test(error)) return '连接被拒绝，机器或通道未就绪';
  if (/timeout|deadline/i.test(error)) return '探测超时，机器无响应';
  return error;
}

export function checkedLabel(iso?: string, nowMs: number = Date.now()): string {
  if (!iso) return '';
  const t = new Date(iso).getTime();
  if (Number.isNaN(t)) return '';
  const mins = Math.max(0, Math.round((nowMs - t) / 60000));
  if (mins < 1) return '刚刚探测';
  if (mins < 60) return `${mins} 分钟前探测`;
  if (mins < 1440) return `${Math.round(mins / 60)} 小时前探测`;
  return `${Math.round(mins / 1440)} 天前探测`;
}

export type CellKind = 'healthy' | 'bad' | 'unconfigured' | 'unknown';

/**
 * Credential-missing is a configuration state, not a machine failure:
 * the machine was never probed, so it must not count as unhealthy/unreachable.
 */
export function cellKind(cell: Pick<MatrixCell, 'status' | 'error'>): CellKind {
  if (isCredentialMissing(cell.error)) return 'unconfigured';
  if (cell.status === 'unhealthy' || cell.status === 'unreachable') return 'bad';
  if (cell.status === 'healthy') return 'healthy';
  return 'unknown';
}

/** Sort order: real failures first, then unconfigured, then unknown, then healthy. */
export function rankCell(cell: Pick<MatrixCell, 'status' | 'error'>): number {
  const kind = cellKind(cell);
  if (kind === 'bad') return 0;
  if (kind === 'unconfigured') return 1;
  if (kind === 'unknown') return 2;
  return 3;
}
