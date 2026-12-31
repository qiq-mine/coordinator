import { useCallback, useEffect, useState } from 'react';
import { Tabs } from '@heroui/react';
import { api, AuthRequiredError, getOperatorToken, setOperatorToken } from './api/client';
import { streamChat, subscribeEvents } from './api/sse';
import type { MatrixCell, PlanCardView, StepRecord, Suggestion } from './api/types';
import { historyPlansForRunPrefetch } from './refreshRuns';
import { AppShell } from './components/AppShell';
import { DeployMatrix } from './components/board/DeployMatrix';
import { Placeholders } from './components/board/Placeholders';
import { RunsPane } from './components/board/RunsPane';
import { SuggestionsPane } from './components/board/SuggestionsPane';
import { ChatPane, type ChatMessage } from './components/chat/ChatPane';
import { PlanCard } from './components/plan/PlanCard';
import { ToastStack, type ToastMessage } from './mose/ToastStack';

export function App() {
  const [theme, setTheme] = useState<'light' | 'dark'>('light');
  const [cells, setCells] = useState<MatrixCell[]>([]);
  const [plans, setPlans] = useState<PlanCardView[]>([]);
  const [suggestions, setSuggestions] = useState<Suggestion[]>([]);
  const [activeProjects, setActiveProjects] = useState<Record<string, boolean>>({});
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [liveStepsByPlan, setLiveStepsByPlan] = useState<Record<string, StepRecord[]>>({});
  const [busy, setBusy] = useState(false);
  const [sending, setSending] = useState(false);

  const [tokenModalOpen, setTokenModalOpen] = useState(false);
  const [tokenDraft, setTokenDraft] = useState('');
  const [hasToken, setHasToken] = useState(Boolean(getOperatorToken()));
  const [toasts, setToasts] = useState<ToastMessage[]>([]);

  const pushToast = (kind: ToastMessage['kind'], title: string, body?: string) => {
    const id = `toast-${Date.now()}-${Math.random().toString(16).slice(2)}`;
    setToasts((prev) => [...prev.slice(-3), { id, kind, title, body }]);
  };

  const mergePlanSteps = useCallback((planId: string, steps: StepRecord[]) => {
    setLiveStepsByPlan((prev) => {
      if (steps.length >= (prev[planId]?.length ?? 0)) {
        return { ...prev, [planId]: steps };
      }
      return prev[planId] ? prev : { ...prev, [planId]: steps };
    });
  }, []);

  const loadPlanSteps = useCallback(
    async (planId: string) => {
      try {
        const runs = await api.planRuns(planId);
        const last = (runs.runs ?? []).at(-1);
        if (!last) {
          mergePlanSteps(planId, []);
          return;
        }
        const steps = await api.runSteps(last.id);
        mergePlanSteps(planId, steps.steps ?? []);
      } catch {
        mergePlanSteps(planId, []);
      }
    },
    [mergePlanSteps],
  );

  const refresh = useCallback(async () => {
    try {
      const [hz, mx, pl, sg] = await Promise.all([api.healthz(), api.matrix(), api.plans(), api.suggestions()]);
      setActiveProjects(hz.activeProjects ?? {});
      setCells(mx.cells ?? []);
      setPlans(pl.plans ?? []);
      setSuggestions(sg.suggestions ?? []);
      // 只预取最近若干条历史计划的 runs+steps，避免每次刷新对全部计划做 N+1。
      const history = historyPlansForRunPrefetch(pl.plans ?? []);
      await Promise.all(history.map((p) => loadPlanSteps(p.id)));
    } catch {
      // 保持当前视图
    }
  }, [loadPlanSteps]);

  useEffect(() => {
    void refresh();
    const unsub = subscribeEvents((ev) => {
      if (ev.type === 'step' && ev.planId) {
        setLiveStepsByPlan((prev) => {
          const list = prev[ev.planId] ?? [];
          const next: StepRecord = {
            id: Date.now() + list.length,
            runId: ev.runId ?? '',
            planId: ev.planId,
            waveIndex: ev.waveIndex ?? 0,
            server: ev.server ?? '',
            phase: ev.phase ?? '',
            stepName: ev.stepName ?? '',
            command: '',
            deployStarted: ev.phase === 'deploy',
            status: ev.status ?? '',
            exitCode: ev.exitCode ?? 0,
            timedOut: false,
            output: ev.output ?? '',
            durationMs: 0,
            createdAt: ev.timestamp,
          };
          return { ...prev, [ev.planId]: [...list, next] };
        });
      }
      if (ev.type.startsWith('plan_') || ev.type === 'run_started' || ev.type === 'patrol_updated') {
        void refresh();
      }
    });
    return unsub;
  }, [refresh]);

  const handleActionError = (err: unknown) => {
    if (err instanceof AuthRequiredError) {
      setTokenModalOpen(true);
      pushToast('info', '需要操作口令', '请先设置操作口令后再执行写操作');
      return;
    }
    pushToast('error', '操作失败', err instanceof Error ? err.message : String(err));
  };

  const handleSend = async (text: string) => {
    const userMsg: ChatMessage = { id: `u-${Date.now()}`, role: 'user', text };
    const assistantId = `a-${Date.now()}`;
    const assistantMsg: ChatMessage = { id: assistantId, role: 'assistant', traces: [], text: '' };
    setMessages((prev) => [...prev, userMsg, assistantMsg]);
    setBusy(true);
    setSending(true);
    try {
      await streamChat(text, {
        onTrace: (trace) => {
          setMessages((prev) =>
            prev.map((m) => (m.id === assistantId ? { ...m, traces: [...(m.traces ?? []), trace] } : m)),
          );
        },
        onText: (chunk) => {
          setMessages((prev) =>
            prev.map((m) => (m.id === assistantId ? { ...m, text: (m.text ?? '') + chunk } : m)),
          );
        },
        onPlanCard: (card) => {
          setMessages((prev) => prev.map((m) => (m.id === assistantId ? { ...m, planCard: card } : m)));
          void refresh();
        },
        onError: (err) => {
          setMessages((prev) => prev.map((m) => (m.id === assistantId ? { ...m, error: err } : m)));
        },
      });
    } catch (err) {
      handleActionError(err);
      setMessages((prev) =>
        prev.map((m) => (m.id === assistantId ? { ...m, error: err instanceof Error ? err.message : String(err) } : m)),
      );
    } finally {
      setBusy(false);
      setSending(false);
    }
  };

  const handleApprove = async (id: string, hash: string) => {
    setBusy(true);
    try {
      await api.approvePlan(id, hash);
      pushToast('success', '计划已批准', '执行器将按锁定快照开始发布');
      await refresh();
    } catch (err) {
      handleActionError(err);
    } finally {
      setBusy(false);
    }
  };

  const handleReject = async (id: string, reason: string) => {
    setBusy(true);
    try {
      await api.rejectPlan(id, reason);
      await refresh();
    } catch (err) {
      handleActionError(err);
    } finally {
      setBusy(false);
    }
  };

  const handleCancel = async (id: string) => {
    setBusy(true);
    try {
      await api.cancelPlan(id);
      await refresh();
    } catch (err) {
      handleActionError(err);
    } finally {
      setBusy(false);
    }
  };

  const handleStart = async (id: string) => {
    setBusy(true);
    try {
      await api.startPlan(id);
      pushToast('success', '已启动批准计划', '执行器将按锁定快照开始发布');
      await refresh();
    } catch (err) {
      handleActionError(err);
    } finally {
      setBusy(false);
    }
  };

  const handleDispose = async (id: string, action: 'rollback' | 'continue') => {
    setBusy(true);
    try {
      await api.disposePlan(id, action);
      await refresh();
    } catch (err) {
      handleActionError(err);
    } finally {
      setBusy(false);
    }
  };

  const handleResolve = async (id: string, note: string) => {
    setBusy(true);
    try {
      await api.resolvePlan(id, note);
      await refresh();
    } catch (err) {
      handleActionError(err);
    } finally {
      setBusy(false);
    }
  };

  const handleDismissSuggestion = async (id: string) => {
    setBusy(true);
    try {
      await api.dismissSuggestion(id);
      await refresh();
    } catch (err) {
      handleActionError(err);
    } finally {
      setBusy(false);
    }
  };

  const handleReloadInventory = async () => {
    setBusy(true);
    try {
      const res = await api.reloadInventory();
      await refresh();
      pushToast('success', '清单已重载', `${res.servers} 台机器 · ${res.deployments} 个格子`);
    } catch (err) {
      handleActionError(err);
    } finally {
      setBusy(false);
    }
  };

  const handlePlanSuggestion = async (id: string) => {
    setBusy(true);
    try {
      const res = await api.planSuggestion(id);
      await refresh();
      if (res.plan) {
        pushToast('success', '已生成待批准计划', `${res.plan.id}（建议已标记为 planned）`);
      }
    } catch (err) {
      handleActionError(err);
      await refresh();
    } finally {
      setBusy(false);
    }
  };

  const pendingPlans = plans.filter((p) => p.status === 'pending_approval' || p.status === 'blocked');
  const openSuggestionsCount = suggestions.filter((s) => s.status === 'open').length;

  return (
    <AppShell
      theme={theme}
      onToggleTheme={() => setTheme((t) => (t === 'light' ? 'dark' : 'light'))}
      hasToken={hasToken}
      onOpenTokenModal={() => setTokenModalOpen(true)}
      onReloadInventory={() => void handleReloadInventory()}
      activeCount={Object.keys(activeProjects).length}
    >
      <div className="grid h-full min-h-0 grid-cols-1 lg:grid-cols-12">
        <div className="min-h-0 lg:col-span-5">
          <ChatPane
            messages={messages}
            busy={busy}
            sending={sending}
            onSend={(t) => void handleSend(t)}
            onApprove={(id, h) => void handleApprove(id, h)}
            onReject={(id, r) => void handleReject(id, r)}
            onCancel={(id) => void handleCancel(id)}
            onStart={(id) => void handleStart(id)}
            onResolve={(id, n) => void handleResolve(id, n)}
            onDispose={(id, action) => void handleDispose(id, action)}
          />
        </div>

        <aside className="flex min-h-0 flex-col overflow-y-auto bg-[var(--bg-soft)]/50 p-4 lg:col-span-7">
          <Tabs defaultSelectedKey="matrix" className="ds-board-tabs w-full">
            <Tabs.ListContainer>
              <Tabs.List aria-label="看板视图" className="mb-4 flex flex-wrap gap-2 pb-1">
                <Tabs.Tab id="matrix" className="ds-tab">
                  部署矩阵 ({cells.length})
                </Tabs.Tab>
                <Tabs.Tab id="pending" className="ds-tab">
                  待批计划 ({pendingPlans.length})
                </Tabs.Tab>
                <Tabs.Tab id="runs" className="ds-tab">
                  发布结果
                </Tabs.Tab>
                <Tabs.Tab id="more" className="ds-tab">
                  维护建议 ({openSuggestionsCount})
                </Tabs.Tab>
              </Tabs.List>
            </Tabs.ListContainer>

            <Tabs.Panel id="matrix">
              <DeployMatrix cells={cells} />
            </Tabs.Panel>

            <Tabs.Panel id="pending" className="space-y-3">
              {pendingPlans.length === 0 ? (
                <div className="claude-card p-6 text-center text-sm text-[var(--text-muted)]">
                  <p className="font-medium text-[var(--text-ink)]">当前没有待批准的计划</p>
                  <p className="mx-auto mt-1.5 max-w-sm text-xs leading-relaxed">
                    在左侧发一条发布或维护指令，智能体探测后生成的计划会出现在这里，等你批准才会执行。
                  </p>
                </div>
              ) : (
                pendingPlans.map((p) => (
                  <PlanCard
                    key={p.id}
                    plan={p}
                    busy={busy}
                    onApprove={(id, h) => void handleApprove(id, h)}
                    onReject={(id, r) => void handleReject(id, r)}
                    onCancel={(id) => void handleCancel(id)}
                    onStart={(id) => void handleStart(id)}
                    onResolve={(id, n) => void handleResolve(id, n)}
                    onDispose={(id, action) => void handleDispose(id, action)}
                    onReviseRequest={(id, inst) => void handleSend(`修改计划 ${id}：${inst}`)}
                  />
                ))
              )}
            </Tabs.Panel>

            <Tabs.Panel id="runs">
              <RunsPane
                plans={plans}
                liveStepsByPlan={liveStepsByPlan}
                onNeedSteps={(id) => void loadPlanSteps(id)}
                onCancel={(id) => void handleCancel(id)}
                onStart={(id) => void handleStart(id)}
                onResolve={(id, n) => void handleResolve(id, n)}
                onDispose={(id, action) => void handleDispose(id, action)}
              />
            </Tabs.Panel>

            <Tabs.Panel id="more" className="space-y-3">
              <SuggestionsPane
                suggestions={suggestions}
                busy={busy}
                onDismiss={(id) => void handleDismissSuggestion(id)}
                onCreatePlan={(id) => void handlePlanSuggestion(id)}
              />
              <Placeholders section="reviews" />
            </Tabs.Panel>
          </Tabs>
        </aside>
      </div>

      <ToastStack messages={toasts} onDismiss={(id) => setToasts((prev) => prev.filter((t) => t.id !== id))} />

      {tokenModalOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4">
          <div className="claude-card w-full max-w-md p-5">
            <h2 className="font-editorial text-2xl">设置操作口令</h2>
            <p className="mt-1 text-xs text-[var(--text-muted)]">
              口令仅保存在当前浏览器内存，并通过 Authorization 请求头发送，绝不会进入 URL 或模型上下文。
            </p>
            <input
              type="password"
              value={tokenDraft}
              onChange={(e) => setTokenDraft(e.target.value)}
              placeholder="输入 COORDINATOR_OPERATOR_TOKEN"
              className="mt-4 w-full border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3 py-2 text-sm focus:border-[#4176e6] focus:outline-none"
            />
            <div className="mt-4 flex justify-end gap-2">
              <button type="button" onClick={() => setTokenModalOpen(false)} className="btn-hairline px-4 py-2 text-xs">
                取消
              </button>
              <button
                type="button"
                onClick={() => {
                  setOperatorToken(tokenDraft);
                  setHasToken(Boolean(tokenDraft.trim()));
                  setTokenDraft('');
                  setTokenModalOpen(false);
                }}
                className="btn-coral px-4 py-2 text-xs"
              >
                保存口令
              </button>
            </div>
          </div>
        </div>
      )}
    </AppShell>
  );
}
