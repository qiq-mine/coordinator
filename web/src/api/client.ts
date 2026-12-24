import type { MatrixCell, PlanCardView, RunRecord, StepRecord } from './types';

let memoryToken = '';

export function setOperatorToken(tok: string): void {
  memoryToken = tok.trim();
}

export function getOperatorToken(): string {
  return memoryToken;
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
  healthz: () => request<{ status: string; inventoryLoaded: boolean; activeProjects: Record<string, boolean> }>('/healthz'),
  matrix: () => request<{ cells: MatrixCell[] }>('/api/matrix'),
  plans: () => request<{ plans: PlanCardView[] }>('/api/plans'),
  getPlan: (id: string) => request<PlanCardView>(`/api/plans/${encodeURIComponent(id)}`),
  planRuns: (id: string) => request<{ runs: RunRecord[] }>(`/api/plans/${encodeURIComponent(id)}/runs`),
  runSteps: (runId: string) => request<{ steps: StepRecord[] }>(`/api/runs/${encodeURIComponent(runId)}/steps`),
  approvePlan: (id: string, hash: string) =>
    request<PlanCardView>(`/api/plans/${encodeURIComponent(id)}/approve`, {
      method: 'POST',
      body: JSON.stringify({ hash }),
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
};
