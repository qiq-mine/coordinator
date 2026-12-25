import { afterEach, describe, expect, it, vi } from 'vitest';
import { getChatSessionId } from '../api/client';
import { streamChat } from '../api/sse';

describe('chat session id', () => {
  afterEach(() => {
    localStorage.clear();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('reuses the same session id from localStorage', () => {
    const first = getChatSessionId();
    const second = getChatSessionId();
    expect(first).toBeTruthy();
    expect(second).toBe(first);
    expect(localStorage.getItem('coordinator.chatSessionId')).toBe(first);
  });

  it('sends sessionId with chat messages', async () => {
    const fetchMock = vi.fn().mockResolvedValue({
      status: 200,
      ok: true,
      body: {
        getReader: () => ({
          read: vi
            .fn()
            .mockResolvedValueOnce({
              done: false,
              value: new TextEncoder().encode('event: done\ndata: {}\n\n'),
            })
            .mockResolvedValueOnce({ done: true, value: undefined }),
        }),
      },
    });
    vi.stubGlobal('fetch', fetchMock);

    await streamChat('你好', {});

    expect(fetchMock).toHaveBeenCalledTimes(1);
    const init = fetchMock.mock.calls[0][1] as RequestInit;
    const body = JSON.parse(String(init.body)) as { message: string; sessionId: string };
    expect(body.message).toBe('你好');
    expect(body.sessionId).toBe(getChatSessionId());
  });
});
