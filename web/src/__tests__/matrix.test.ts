import { describe, expect, it } from 'vitest';
import {
  cellKind,
  checkedLabel,
  extractCredentialName,
  friendlyError,
  isCredentialMissing,
  rankCell,
} from '../components/board/matrix';

describe('friendlyError', () => {
  it('translates a missing credential', () => {
    const error = 'probe failed: env var "DEMO_SSH_KEY" for credential is empty';
    expect(friendlyError(error)).toBe('凭据未配置（DEMO_SSH_KEY），无法探测这台机器');
    expect(extractCredentialName(error)).toBe('DEMO_SSH_KEY');
    expect(isCredentialMissing(error)).toBe(true);
  });

  it('translates connection refused and timeout', () => {
    expect(friendlyError('dial tcp: connection refused')).toBe('连接被拒绝，机器或通道未就绪');
    expect(friendlyError('probe deadline exceeded')).toBe('探测超时，机器无响应');
  });

  it('passes unknown errors through unchanged', () => {
    expect(friendlyError('something odd happened')).toBe('something odd happened');
    expect(isCredentialMissing('something odd happened')).toBe(false);
  });
});

describe('checkedLabel', () => {
  const now = new Date('2026-12-26T10:00:00Z').getTime();

  it('labels recent, hourly and daily probes', () => {
    expect(checkedLabel('2026-12-26T09:59:40Z', now)).toBe('刚刚探测');
    expect(checkedLabel('2026-12-26T09:45:00Z', now)).toBe('15 分钟前探测');
    expect(checkedLabel('2026-12-26T08:00:00Z', now)).toBe('2 小时前探测');
    expect(checkedLabel('2026-12-24T10:00:00Z', now)).toBe('2 天前探测');
  });

  it('returns empty for missing or invalid timestamps', () => {
    expect(checkedLabel(undefined, now)).toBe('');
    expect(checkedLabel('not-a-date', now)).toBe('');
  });
});

describe('cellKind / rankCell', () => {
  it('treats a missing credential as unconfigured, not a machine failure', () => {
    const cell = {
      status: 'unreachable',
      error: 'env var "DEMO_SSH_KEY" for credential is empty',
    };
    expect(cellKind(cell)).toBe('unconfigured');
    expect(rankCell(cell)).toBeGreaterThan(rankCell({ status: 'unhealthy' }));
    expect(rankCell(cell)).toBeLessThan(rankCell({ status: 'unknown' }));
  });

  it('keeps real failures first and healthy last', () => {
    expect(rankCell({ status: 'unhealthy' })).toBe(0);
    expect(rankCell({ status: 'healthy' })).toBe(3);
    expect(cellKind({ status: 'healthy' })).toBe('healthy');
    expect(cellKind({ status: 'unknown' })).toBe('unknown');
  });
});
