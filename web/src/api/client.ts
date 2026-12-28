import type { MatrixCell, PlanCardView, RunRecord, StepRecord, Suggestion } from './types';

let memoryToken = '';

const chatSessionStorageKey = 'coordinator.chatSessionId';

export function setOperatorToken(tok: string): void {
  memoryToken = tok.trim();
}

export function getOperatorToken(): string {
  return memoryToken;
}

export function getChatSessionId(): string {
  try {
    const existing = localStorage.getItem(chatSessionStorageKey)?.trim();
    if (existing) {
      return existing;
    }
  } catch {
    // 隐私模式等场景下 localStorage 可能不可用
  }
  const id =
    typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function'
      ? crypto.randomUUID()
      : `sess-${Date.now()}-${Math.random().toString(16).slice(2)}`;
  try {
    localStorage.setItem(chatSessionStorageKey, id);
  } catch {
    // ignore
  }
  return id;
}

export class AuthRequiredError extends Error {
  constructor() {
    super('需要输入操作口令');
    this.name = 'AuthRequiredError';
  }
}

async function request<T>(path: string, init?: RequestInit, requireAuth = false): Promise<T> {
  const headers = new Headers(init?.headers);
  if (init?.body && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }
  if (requireAuth || memoryToken) {
    if (memoryToken) {
      // 口令只放请求头，绝不拼入 URL query
      headers.set('Authorization', `Bearer ${memoryToken}`);
    }
  }
  const resp = await fetch(path, { ...init, headers });
  if (resp.status === 401) {
    throw new AuthRequiredError();
  }
  if (!resp.ok) {
    const text = await resp.text();
    throw new Error(text || `HTTP ${resp.status}`);
  }
  return resp.json() as Promise<T>;
}

export const api = {
  healthz: () =>
    request<{ status: string; inventoryLoaded: boolean; activeProjects: Record<string, boolean>; lastPatrolAt?: string }>(
      '/healthz',
    ),
  matrix: () => request<{ cells: MatrixCell[] }>('/api/matrix'),
  plans: () => request<{ plans: PlanCardView[] }>('/api/plans'),
  suggestions: (status?: string) =>
    request<{ suggestions: Suggestion[] }>(
      status ? `/api/suggestions?status=${encodeURIComponent(status)}` : '/api/suggestions',
    ),
  dismissSuggestion: (id: string) =>
    request<Suggestion>(`/api/suggestions/${encodeURIComponent(id)}/dismiss`, {
      method: 'POST',
    }, true),
  planSuggestion: (id: string, planId?: string) =>
    request<{ suggestion: Suggestion; plan?: PlanCardView; prompt: string }>(`/api/suggestions/${encodeURIComponent(id)}/plan`, {
      method: 'POST',
      body: JSON.stringify(planId ? { planId } : {}),
    }, true),
  getPlan: (id: string) => request<PlanCardView>(`/api/plans/${encodeURIComponent(id)}`),
  planRuns: (id: string) => request<{ runs: RunRecord[] }>(`/api/plans/${encodeURIComponent(id)}/runs`),
  runSteps: (runId: string) => request<{ steps: StepRecord[] }>(`/api/runs/${encodeURIComponent(runId)}/steps`),
  approvePlan: (id: string, hash: string) =>
    request<PlanCardView>(`/api/plans/${encodeURIComponent(id)}/approve`, {
      method: 'POST',
      body: JSON.stringify({ hash }),
    }, true),
  startPlan: (id: string) =>
    request<PlanCardView>(`/api/plans/${encodeURIComponent(id)}/start`, {
      method: 'POST',
    }, true),
  rejectPlan: (id: string, reason: string) =>
    request<PlanCardView>(`/api/plans/${encodeURIComponent(id)}/reject`, {
      method: 'POST',
      body: JSON.stringify({ reason }),
    }, true),
  cancelPlan: (id: string) =>
    request<PlanCardView>(`/api/plans/${encodeURIComponent(id)}/cancel`, {
      method: 'POST',
    }, true),
  resolvePlan: (id: string, note: string) =>
    request<PlanCardView>(`/api/plans/${encodeURIComponent(id)}/resolve`, {
      method: 'POST',
      body: JSON.stringify({ note }),
    }, true),
  reloadInventory: () =>
    request<{ status: string; servers: number; projects: number; deployments: number }>(
      '/api/inventory/reload',
      { method: 'POST' },
      true,
    ),
  disposePlan: (id: string, action: 'rollback' | 'continue') =>
    request<PlanCardView>(`/api/plans/${encodeURIComponent(id)}/dispose`, {
      method: 'POST',
      body: JSON.stringify({ action }),
    }, true),
};
