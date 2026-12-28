package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiq-mine/coordinator/internal/auth"
	"github.com/qiq-mine/coordinator/internal/channel"
	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/observe"
	"github.com/qiq-mine/coordinator/internal/plan"
	"github.com/qiq-mine/coordinator/internal/probe"
	"github.com/qiq-mine/coordinator/internal/redact"
	"github.com/qiq-mine/coordinator/internal/runbook"
	"github.com/qiq-mine/coordinator/internal/store"
)

const inventoryYAMLFixture = `
servers:
  - name: gz-1
    address: 10.0.0.1
    os: linux
    access:
      type: opencode
      url: http://10.0.0.1:4096
      credential: env:OC1
    tags: [灰度]
  - name: gz-2
    address: 10.0.0.2
    os: linux
    access:
      type: opencode
      url: http://10.0.0.2:4096
      credential: env:OC2
    tags: [正式]
projects:
  - name: portal
    type: web
    repo: fe/portal
    branch: main
    build:
      where: target
    verify: canary-then-prod
    healthUrl: http://127.0.0.1:8080/healthz
deployments:
  - project: portal
    server: gz-1
    dir: /srv/portal
    port: 8080
    service: portal
  - project: portal
    server: gz-2
    dir: /srv/portal
    port: 8080
    service: portal
`

type scriptChannel struct {
	mu      sync.Mutex
	server  string
	handler func(ctx context.Context, server, cmd string) (channel.ExecResult, error)
	cmds    []string
}

func (s *scriptChannel) Exec(ctx context.Context, cmd string, _ time.Duration) (channel.ExecResult, error) {
	s.mu.Lock()
	s.cmds = append(s.cmds, cmd)
	s.mu.Unlock()
	if s.handler != nil {
		return s.handler(ctx, s.server, cmd)
	}
	return channel.ExecResult{ExitCode: 0, Output: "ok"}, nil
}

type scriptProvider struct {
	mu      sync.Mutex
	chans   map[string]*scriptChannel
	fn      func(ctx context.Context, server, cmd string) (channel.ExecResult, error)
	servers []inventory.Server
}

func newScriptProvider(fn func(ctx context.Context, server, cmd string) (channel.ExecResult, error)) *scriptProvider {
	return &scriptProvider{chans: make(map[string]*scriptChannel), fn: fn}
}

func (p *scriptProvider) ForServer(srv inventory.Server) (channel.Channel, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.servers = append(p.servers, srv)
	if c, ok := p.chans[srv.Name]; ok {
		return c, nil
	}
	c := &scriptChannel{server: srv.Name, handler: p.fn}
	p.chans[srv.Name] = c
	return c, nil
}

func (p *scriptProvider) seenServers() []inventory.Server {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]inventory.Server(nil), p.servers...)
}

func setupTestEnv(t *testing.T, handler func(ctx context.Context, server, cmd string) (channel.ExecResult, error), verifier Verifier) (*Engine, *plan.Store, *inventory.Manager, *scriptProvider) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "coord.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}

	repoDir := filepath.Join(dir, "inv")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "inventory.yaml"), []byte(inventoryYAMLFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	repo := inventory.NewGitRepo(repoDir, "", "main", "", redact.NewScrubber())
	invMgr := inventory.NewManager(repo)
	if _, err := invMgr.Load(context.Background()); err != nil {
		t.Fatal(err)
	}

	cp := newScriptProvider(handler)
	prober := probe.NewProber(cp, 5*time.Second)
	obs := observe.NewStore(db)
	ps := plan.NewStore(db)
	eng := NewEngine(db, ps, invMgr, cp, prober, obs, verifier, redact.NewScrubber(), NewEventBus(), Config{
		StepDefaultTimeout:   2 * time.Second,
		MinWatchdogThreshold: 1 * time.Second,
		RollbackTimeout:      2 * time.Second,
	})
	return eng, ps, invMgr, cp
}

func newPendingPlan(t *testing.T, ps *plan.Store, id string, waves []plan.Wave, irr []plan.Irreversible) *plan.Plan {
	t.Helper()
	return newPendingPlanForProject(t, ps, id, "portal", waves, irr)
}

func newPendingPlanForProject(t *testing.T, ps *plan.Store, id, project string, waves []plan.Wave, irr []plan.Irreversible) *plan.Plan {
	t.Helper()
	now := time.Now().UTC()
	p := &plan.Plan{
		ID:      id,
		Project: project,
		Ref:     "v1.2.3",
		Version: "v1.2.3",
		Basis: []plan.BasisItem{
			{Cell: inventory.CellKey{Project: "portal", Server: "gz-1"}, Version: "v1.2.2", Status: probe.StatusHealthy, CheckedAt: now},
		},
		Waves:        waves,
		Irreversible: irr,
		Impact:       plan.Impact{EstimatedDuration: 100 * time.Millisecond},
	}
	h, err := plan.ComputeHash(p)
	if err != nil {
		t.Fatal(err)
	}
	p.Hash = h
	ctx := context.Background()
	if err := ps.CreateDraft(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := ps.MarkPendingApproval(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	return p
}

func makeApprovedPlan(t *testing.T, ps *plan.Store, id string, waves []plan.Wave, irr []plan.Irreversible) *plan.Plan {
	t.Helper()
	return makeApprovedPlanForProject(t, ps, id, "portal", waves, irr)
}

func makeApprovedPlanForProject(t *testing.T, ps *plan.Store, id, project string, waves []plan.Wave, irr []plan.Irreversible) *plan.Plan {
	t.Helper()
	p := newPendingPlanForProject(t, ps, id, project, waves, irr)
	ctx := auth.WithPrincipal(context.Background(), auth.Principal{Actor: "口令持有人", SourceIP: "10.0.0.9", Authenticated: true})
	if err := ps.ApprovePlan(ctx, p.ID, p.Hash); err != nil {
		t.Fatal(err)
	}
	return p
}

func releasePlanLock(t *testing.T, eng *Engine, planID string) {
	t.Helper()
	if _, err := eng.db.ExecContext(context.Background(), `DELETE FROM project_locks WHERE plan_id = ?`, planID); err != nil {
		t.Fatal(err)
	}
}

func probeHealthyOut(ver string) string {
	return "---VERSION---\n" + ver + "\n---DISK---\n20\n---SERVICE---\nactive\n---HEALTH---\n200\n---RELEASES---\nv1.2.2\n"
}

func TestEngine_SuccessAndMutex(t *testing.T) {
	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		}
		return channel.ExecResult{Output: "secret=sk-1234567890abcdef ok", ExitCode: 0}, nil
	}, PassThroughVerifier{})

	p := makeApprovedPlan(t, ps, "plan-ok", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d1", Run: "echo deploy"}},
			Verify:   []runbook.Step{{Name: "v1", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r1", Run: "echo rollback"}},
		}}},
		{Index: 1, Name: "正式", Targets: []plan.TargetSnapshot{{
			Server: "gz-2", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d2", Run: "echo deploy"}},
			Verify:   []runbook.Step{{Name: "v2", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r2", Run: "echo rollback"}},
		}}},
	}, nil)

	if err := eng.Execute(context.Background(), p.ID); err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusSucceeded {
		t.Fatalf("status = %s, want succeeded", got.Status)
	}
}

func TestEngine_PreflightMismatchDoesNotRollback(t *testing.T) {
	var rolledBack bool
	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v9.9.9-changed"), ExitCode: 0}, nil
		}
		if strings.Contains(cmd, "rollback") {
			rolledBack = true
		}
		return channel.ExecResult{ExitCode: 0}, nil
	}, PassThroughVerifier{})

	p := makeApprovedPlan(t, ps, "plan-preflight", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d1", Run: "echo deploy"}},
			Verify:   []runbook.Step{{Name: "v1", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r1", Run: "echo rollback"}},
		}}},
	}, nil)

	if err := eng.Execute(context.Background(), p.ID); err == nil {
		t.Fatal("expected preflight mismatch error")
	}
	if rolledBack {
		t.Fatal("preflight mismatch must NOT trigger rollback")
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusHalted {
		t.Fatalf("status = %s, want halted", got.Status)
	}
}

type failingVerifier struct{}

func (failingVerifier) Judge(context.Context, VerifyRequest) (Verdict, error) {
	return Verdict{}, errors.New("model timeout")
}

func TestEngine_RollbackOnSHA256Fail_TimeoutIndependentCtx_AndVerifierFault(t *testing.T) {
	t.Run("sha256 failure triggers rollback and halts", func(t *testing.T) {
		var rolledBack bool
		eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
			if strings.Contains(cmd, "---VERSION---") {
				return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
			}
			if strings.Contains(cmd, "sha256sum") {
				return channel.ExecResult{Output: "FAILED checksum", ExitCode: 1}, nil
			}
			if strings.Contains(cmd, "rollback") {
				rolledBack = true
				return channel.ExecResult{Output: "rolled back", ExitCode: 0}, nil
			}
			return channel.ExecResult{ExitCode: 0}, nil
		}, PassThroughVerifier{})

		p := makeApprovedPlan(t, ps, "plan-sha", []plan.Wave{
			{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
				Server: "gz-1", OS: "linux", Dir: "/srv/portal",
				Deploy:   []runbook.Step{{Name: "download", Run: "sha256sum -c -"}},
				Verify:   []runbook.Step{{Name: "v", Run: "echo v"}},
				Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
			}}},
		}, nil)

		if err := eng.Execute(context.Background(), p.ID); err == nil {
			t.Fatal("expected sha256 error")
		}
		if !rolledBack {
			t.Fatal("expected rollback after sha256 failure")
		}
		got, _ := ps.Get(context.Background(), p.ID)
		if got.Status != plan.StatusHalted {
			t.Fatalf("status = %s, want halted", got.Status)
		}
	})

	t.Run("rollback succeeds with independent ctx after parent cancelled", func(t *testing.T) {
		var rollbackCtxAlive bool
		parentCtx, cancel := context.WithCancel(context.Background())
		eng, ps, _, _ := setupTestEnv(t, func(ctx context.Context, _, cmd string) (channel.ExecResult, error) {
			if strings.Contains(cmd, "---VERSION---") {
				return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
			}
			if strings.Contains(cmd, "deploy-slow") {
				cancel()
				return channel.ExecResult{ExitCode: -1, TimedOut: true}, context.Canceled
			}
			if strings.Contains(cmd, "rollback") {
				rollbackCtxAlive = ctx.Err() == nil
				return channel.ExecResult{ExitCode: 0}, nil
			}
			return channel.ExecResult{ExitCode: 0}, nil
		}, PassThroughVerifier{})

		p := makeApprovedPlan(t, ps, "plan-ctx", []plan.Wave{
			{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
				Server: "gz-1", OS: "linux", Dir: "/srv/portal",
				Deploy:   []runbook.Step{{Name: "slow", Run: "deploy-slow"}},
				Verify:   []runbook.Step{{Name: "v", Run: "echo v"}},
				Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
			}}},
		}, nil)

		_ = eng.Execute(parentCtx, p.ID)
		if !rollbackCtxAlive {
			t.Fatal("rollback MUST use an independent alive context")
		}
	})

	t.Run("verifier fault falls back to doubt and rolls back", func(t *testing.T) {
		var rolledBack bool
		eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
			if strings.Contains(cmd, "---VERSION---") {
				return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
			}
			if strings.Contains(cmd, "rollback") {
				rolledBack = true
			}
			return channel.ExecResult{ExitCode: 0}, nil
		}, failingVerifier{})

		p := makeApprovedPlan(t, ps, "plan-doubt", []plan.Wave{
			{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
				Server: "gz-1", OS: "linux", Dir: "/srv/portal",
				Deploy:   []runbook.Step{{Name: "d", Run: "echo d"}},
				Verify:   []runbook.Step{{Name: "v", Run: "echo v"}},
				Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
			}}},
		}, nil)

		if err := eng.Execute(context.Background(), p.ID); err == nil {
			t.Fatal("expected error on verifier fault")
		}
		if !rolledBack {
			t.Fatal("expected rollback when verifier faults")
		}
	})

	t.Run("nil verifier defaults to doubt and rolls back", func(t *testing.T) {
		var rolledBack bool
		eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
			if strings.Contains(cmd, "---VERSION---") {
				return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
			}
			if strings.Contains(cmd, "rollback") {
				rolledBack = true
			}
			return channel.ExecResult{ExitCode: 0}, nil
		}, nil)

		p := makeApprovedPlan(t, ps, "plan-nil-verifier", []plan.Wave{
			{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
				Server: "gz-1", OS: "linux", Dir: "/srv/portal",
				Deploy:   []runbook.Step{{Name: "d", Run: "echo d"}},
				Verify:   []runbook.Step{{Name: "v", Run: "echo v"}},
				Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
			}}},
		}, nil)

		if err := eng.Execute(context.Background(), p.ID); err == nil {
			t.Fatal("expected error when verifier is nil (doubt)")
		}
		if !rolledBack {
			t.Fatal("expected rollback when verifier is nil")
		}
		got, _ := ps.Get(context.Background(), p.ID)
		if got.Status != plan.StatusHalted {
			t.Fatalf("status = %s, want halted", got.Status)
		}
	})

	t.Run("first deploy rollback failure enters failed status", func(t *testing.T) {
		eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
			if strings.Contains(cmd, "---VERSION---") {
				return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
			}
			if strings.Contains(cmd, "deploy") {
				return channel.ExecResult{ExitCode: 1}, nil
			}
			if strings.Contains(cmd, "rollback") {
				return channel.ExecResult{Output: "no previous release", ExitCode: 1}, nil
			}
			return channel.ExecResult{ExitCode: 0}, nil
		}, PassThroughVerifier{})

		p := makeApprovedPlan(t, ps, "plan-failed", []plan.Wave{
			{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
				Server: "gz-1", OS: "linux", Dir: "/srv/portal",
				Deploy:   []runbook.Step{{Name: "d", Run: "echo deploy"}},
				Verify:   []runbook.Step{{Name: "v", Run: "echo v"}},
				Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
			}}},
		}, nil)

		if err := eng.Execute(context.Background(), p.ID); err == nil {
			t.Fatal("expected failed execution error")
		}
		got, _ := ps.Get(context.Background(), p.ID)
		if got.Status != plan.StatusFailed {
			t.Fatalf("status = %s, want failed", got.Status)
		}
	})
}

func TestEngine_RecoverOnStartup(t *testing.T) {
	eng, ps, _, _ := setupTestEnv(t, nil, PassThroughVerifier{})
	p := makeApprovedPlan(t, ps, "plan-restart", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d", Run: "echo d"}},
			Verify:   []runbook.Step{{Name: "v", Run: "echo v"}},
			Rollback: []runbook.Step{{Name: "r", Run: "echo r"}},
		}}},
	}, nil)
	if err := ps.SetStatus(context.Background(), p.ID, []plan.PlanStatus{plan.StatusApproved}, plan.StatusRunning); err != nil {
		t.Fatal(err)
	}

	var haltedPhase string
	eng.SetHooks(Hooks{
		OnHalted: func(_ context.Context, _ *plan.Plan, phase, _ string) {
			haltedPhase = phase
		},
	})

	ids, err := eng.RecoverOnStartup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != p.ID {
		t.Fatalf("expected recovered id %s, got %v", p.ID, ids)
	}
	if haltedPhase != "process_restarted" {
		t.Fatalf("haltedPhase = %q, want process_restarted", haltedPhase)
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusHalted {
		t.Fatalf("status = %s, want halted", got.Status)
	}
}

func TestEngine_RecoverOnStartup_ReconcileAlertsVersionDrift(t *testing.T) {
	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.3"), ExitCode: 0}, nil
		}
		return channel.ExecResult{ExitCode: 0}, nil
	}, PassThroughVerifier{})
	p := makeApprovedPlan(t, ps, "plan-reconcile", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d", Run: "echo d"}},
			Verify:   []runbook.Step{{Name: "v", Run: "echo v"}},
			Rollback: []runbook.Step{{Name: "r", Run: "echo r"}},
		}}},
	}, nil)
	if err := ps.SetStatus(context.Background(), p.ID, []plan.PlanStatus{plan.StatusApproved}, plan.StatusRunning); err != nil {
		t.Fatal(err)
	}
	ch, cancel := eng.Events().Subscribe()
	defer cancel()
	if _, err := eng.RecoverOnStartup(context.Background()); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Type == "reconcile_alert" && strings.Contains(ev.Message, "v1.2.3") {
				got, _ := ps.Get(context.Background(), p.ID)
				if got.Status != plan.StatusHalted {
					t.Fatalf("status = %s, want halted", got.Status)
				}
				return
			}
		case <-deadline:
			t.Fatal("expected reconcile_alert after restart when actual version drifted")
		}
	}
}

func TestEngine_PreflightMismatchTriggersOnHalted(t *testing.T) {
	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		// 模拟批准后人为改了线上版本：v1.2.2 -> v9.9.9
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v9.9.9"), ExitCode: 0}, nil
		}
		return channel.ExecResult{ExitCode: 0}, nil
	}, PassThroughVerifier{})

	p := makeApprovedPlan(t, ps, "plan-preflight-halt", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d", Run: "echo d"}},
			Verify:   []runbook.Step{{Name: "v", Run: "echo v"}},
			Rollback: []runbook.Step{{Name: "r", Run: "echo r"}},
		}}},
	}, nil)

	var haltedCalled bool
	var haltedPhase, haltedReason string
	eng.SetHooks(Hooks{
		OnHalted: func(_ context.Context, gotPlan *plan.Plan, phase, reason string) {
			haltedCalled = true
			haltedPhase = phase
			haltedReason = reason
			if gotPlan.ID != p.ID {
				t.Errorf("OnHalted plan id = %s, want %s", gotPlan.ID, p.ID)
			}
		},
	})

	if err := eng.Execute(context.Background(), p.ID); err == nil {
		t.Fatal("expected preflight mismatch error")
	}
	if !haltedCalled {
		t.Fatal("expected OnHalted hook to be called on preflight mismatch")
	}
	if haltedPhase != "preflight" {
		t.Fatalf("haltedPhase = %q, want preflight", haltedPhase)
	}
	if !strings.Contains(haltedReason, "v9.9.9") {
		t.Fatalf("expected version change in haltedReason, got %q", haltedReason)
	}
}

func TestEngine_RecoverOnStartup_BatchesRestartRecoveryHook(t *testing.T) {
	eng, ps, _, _ := setupTestEnv(t, nil, PassThroughVerifier{})
	wave := []plan.Wave{{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
		Server: "gz-1", OS: "linux", Dir: "/srv/portal",
		Deploy:   []runbook.Step{{Name: "d", Run: "echo d"}},
		Verify:   []runbook.Step{{Name: "v", Run: "echo v"}},
		Rollback: []runbook.Step{{Name: "r", Run: "echo r"}},
	}}}}
	p1 := makeApprovedPlan(t, ps, "plan-r1", wave, nil)
	p2 := makeApprovedPlanForProject(t, ps, "plan-r2", "api", wave, nil)
	for _, p := range []*plan.Plan{p1, p2} {
		if err := ps.SetStatus(context.Background(), p.ID, []plan.PlanStatus{plan.StatusApproved}, plan.StatusRunning); err != nil {
			t.Fatal(err)
		}
	}

	var haltedCalls, batchCalls int
	var batchLen int
	eng.SetHooks(Hooks{
		OnHalted: func(context.Context, *plan.Plan, string, string) {
			haltedCalls++
		},
		OnRestartRecovered: func(_ context.Context, plans []*plan.Plan) {
			batchCalls++
			batchLen = len(plans)
		},
	})

	ids, err := eng.RecoverOnStartup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 {
		t.Fatalf("expected 2 recovered ids, got %v", ids)
	}
	if batchCalls != 1 || batchLen != 2 {
		t.Fatalf("expected OnRestartRecovered called once with 2 plans, got calls=%d len=%d", batchCalls, batchLen)
	}
	if haltedCalls != 0 {
		t.Fatalf("expected 0 per-plan OnHalted calls when OnRestartRecovered is set, got %d", haltedCalls)
	}
}

func TestEngine_UsesLockedTargetSnapshotNotLiveInventory(t *testing.T) {
	eng, ps, invMgr, cp := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		}
		return channel.ExecResult{ExitCode: 0, Output: "ok"}, nil
	}, PassThroughVerifier{})

	target := plan.TargetSnapshot{
		Server:     "gz-1",
		Address:    "10.0.0.99",
		OS:         "linux",
		AccessType: "opencode",
		AccessURL:  "http://10.0.0.99:4096",
		Credential: "env:OC-SNAP",
		Dir:        "/srv/portal",
		Deploy:     []runbook.Step{{Name: "d", Run: "echo deploy"}},
		Verify:     []runbook.Step{{Name: "v", Run: "echo verify"}},
		Rollback:   []runbook.Step{{Name: "r", Run: "echo rollback"}},
	}
	p := makeApprovedPlan(t, ps, "plan-snapshot-exec", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{target}},
	}, nil)

	// 批准后修改实时清单：地址、URL、凭据全部变化。
	changed := strings.ReplaceAll(inventoryYAMLFixture, "10.0.0.1", "10.0.0.77")
	changed = strings.ReplaceAll(changed, "http://10.0.0.77:4096", "http://10.0.0.77:4097")
	changed = strings.ReplaceAll(changed, "env:OC1", "env:OC-NEW")
	if err := invMgr.Repo().WriteFile("inventory.yaml", []byte(changed)); err != nil {
		t.Fatal(err)
	}
	if _, err := invMgr.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}

	if err := eng.Execute(context.Background(), p.ID); err != nil {
		t.Fatalf("execution must use locked snapshot and ignore live inventory change: %v", err)
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusSucceeded {
		t.Fatalf("status = %s, want succeeded", got.Status)
	}
	sawSnapshot := false
	for _, srv := range cp.seenServers() {
		if srv.Name == "gz-1" && srv.Address == "10.0.0.99" && srv.Access.URL == "http://10.0.0.99:4096" && srv.Access.Credential == "env:OC-SNAP" {
			sawSnapshot = true
			break
		}
	}
	if !sawSnapshot {
		t.Fatalf("channel provider never received locked target snapshot: %+v", cp.seenServers())
	}
}

func TestEngine_RollbackUsesLockedSnapshotAfterInventoryChange(t *testing.T) {
	var rolledBack bool
	eng, ps, invMgr, cp := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		}
		if strings.Contains(cmd, "echo rollback") {
			rolledBack = true
			return channel.ExecResult{ExitCode: 0}, nil
		}
		if strings.Contains(cmd, "echo deploy") {
			return channel.ExecResult{ExitCode: 1}, nil
		}
		return channel.ExecResult{ExitCode: 0}, nil
	}, PassThroughVerifier{})

	target := plan.TargetSnapshot{
		Server:     "gz-1",
		Address:    "10.0.0.88",
		OS:         "linux",
		AccessType: "opencode",
		AccessURL:  "http://10.0.0.88:4096",
		Credential: "env:OC-SNAP",
		Dir:        "/srv/portal",
		Deploy:     []runbook.Step{{Name: "d", Run: "echo deploy"}},
		Verify:     []runbook.Step{{Name: "v", Run: "echo verify"}},
		Rollback:   []runbook.Step{{Name: "r", Run: "echo rollback"}},
	}
	p := makeApprovedPlan(t, ps, "plan-snapshot-rollback", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{target}},
	}, nil)

	changed := strings.ReplaceAll(inventoryYAMLFixture, "10.0.0.1", "10.0.0.77")
	if err := invMgr.Repo().WriteFile("inventory.yaml", []byte(changed)); err != nil {
		t.Fatal(err)
	}
	if _, err := invMgr.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}

	if err := eng.Execute(context.Background(), p.ID); err == nil {
		t.Fatal("expected deploy failure")
	}
	if !rolledBack {
		t.Fatal("rollback must still run using locked target snapshot after inventory changed")
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusHalted {
		t.Fatalf("status = %s, want halted after successful rollback", got.Status)
	}
	sawSnapshot := false
	for _, srv := range cp.seenServers() {
		if srv.Name == "gz-1" && srv.Address == "10.0.0.88" && srv.Access.URL == "http://10.0.0.88:4096" {
			sawSnapshot = true
			break
		}
	}
	if !sawSnapshot {
		t.Fatalf("rollback/provider never received locked target snapshot: %+v", cp.seenServers())
	}
}

func TestEngine_DisposeRollbackUsesLockedSnapshotAfterInventoryChange(t *testing.T) {
	var rollbackCalls atomic.Int32
	eng, ps, invMgr, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		}
		if cmd == "echo deploy-fail" {
			return channel.ExecResult{ExitCode: 1}, nil
		}
		if strings.Contains(cmd, "echo rollback") {
			rollbackCalls.Add(1)
		}
		return channel.ExecResult{ExitCode: 0, Output: "ok"}, nil
	}, PassThroughVerifier{})
	p := makeApprovedPlan(t, ps, "plan-dispose-snapshot", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server:     "gz-1",
			Address:    "10.0.0.66",
			OS:         "linux",
			AccessType: "opencode",
			AccessURL:  "http://10.0.0.66:4096",
			Credential: "env:OC-SNAP",
			Dir:        "/srv/portal",
			Deploy:     []runbook.Step{{Name: "d1", Run: "echo deploy-fail"}},
			Verify:     []runbook.Step{{Name: "v1", Run: "echo verify"}},
			Rollback:   []runbook.Step{{Name: "r1", Run: "echo rollback"}},
		}}},
	}, nil)
	if err := eng.Execute(context.Background(), p.ID); err == nil {
		t.Fatal("expected setup deploy failure to produce halted state")
	}
	if got, _ := ps.Get(context.Background(), p.ID); got.Status != plan.StatusHalted {
		t.Fatalf("setup status = %s, want halted", got.Status)
	}
	beforeDispose := rollbackCalls.Load()

	// 清单中移除 gz-1 整个服务器；Dispose 回滚仍须使用锁定快照成功。
	removed := `servers: []
projects:
  - name: portal
    type: web
    repo: fe/portal
    branch: main
    build:
      where: target
    verify: canary-then-prod
    healthUrl: http://127.0.0.1:8080/healthz
deployments: []
`
	if err := invMgr.Repo().WriteFile("inventory.yaml", []byte(removed)); err != nil {
		t.Fatal(err)
	}
	if _, err := invMgr.Reload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := eng.Dispose(context.Background(), p.ID, "rollback"); err != nil {
		t.Fatalf("dispose rollback must use locked snapshot: %v", err)
	}
	if rollbackCalls.Load() <= beforeDispose {
		t.Fatal("expected dispose rollback to execute using snapshot")
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusResolved {
		t.Fatalf("status = %s, want resolved", got.Status)
	}
}

func TestEngine_ShutdownHaltsRunningPlanAndRejectsNew(t *testing.T) {
	started := make(chan struct{})
	eng, ps, _, _ := setupTestEnv(t, func(ctx context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		}
		if strings.Contains(cmd, "deploy-block") {
			close(started)
			<-ctx.Done()
			return channel.ExecResult{ExitCode: -1, TimedOut: true}, ctx.Err()
		}
		return channel.ExecResult{ExitCode: 0}, nil
	}, PassThroughVerifier{})

	p := makeApprovedPlan(t, ps, "plan-shutdown", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "block", Run: "deploy-block"}},
			Verify:   []runbook.Step{{Name: "v", Run: "echo v"}},
			Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
		}}},
	}, nil)

	execDone := make(chan error, 1)
	go func() {
		execDone <- eng.Execute(context.Background(), p.ID)
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for deploy to start")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := eng.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown failed: %v", err)
	}
	<-execDone

	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusHalted {
		t.Fatalf("status after shutdown = %s, want halted", got.Status)
	}

	// 停机后新执行必须被拒绝
	if err := eng.Execute(context.Background(), p.ID); !errors.Is(err, ErrShuttingDown) {
		t.Fatalf("expected ErrShuttingDown, got %v", err)
	}
}

func TestEngine_DBProjectLockAcrossInstancesAndRecoveryProbe(t *testing.T) {
	eng, ps, invMgr, cp := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		}
		return channel.ExecResult{ExitCode: 0}, nil
	}, PassThroughVerifier{})

	eng2 := NewEngine(eng.db, ps, invMgr, cp, eng.prober, eng.obs, PassThroughVerifier{}, redact.NewScrubber(), NewEventBus(), Config{
		StepDefaultTimeout:   2 * time.Second,
		MinWatchdogThreshold: 1 * time.Second,
		RollbackTimeout:      2 * time.Second,
	})

	p := makeApprovedPlan(t, ps, "plan-busy-db", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d", Run: "echo d"}},
			Verify:   []runbook.Step{{Name: "v", Run: "echo v"}},
			Rollback: []runbook.Step{{Name: "r", Run: "echo r"}},
		}}},
	}, nil)
	// 模拟另一个进程/实例已通过数据库持有 portal 的锁
	releasePlanLock(t, eng, p.ID)
	if !eng.acquireProjectLockDB(context.Background(), "portal", "plan-other-instance") {
		t.Fatal("failed to seed project lock")
	}

	busy, err := eng2.IsProjectBusy(context.Background(), "portal")
	if err != nil || !busy {
		t.Fatalf("expected eng2 to see portal as busy via DB lock, got busy=%v err=%v", busy, err)
	}

	if err := eng2.Execute(context.Background(), p.ID); !errors.Is(err, ErrProjectBusy) {
		t.Fatalf("expected ErrProjectBusy from DB lock, got %v", err)
	}

	// 将 plan-busy-db 置为 running 并模拟其持有锁，然后执行重启恢复
	eng.releaseProjectLockDB("portal", "plan-other-instance")
	eng.acquireProjectLockDB(context.Background(), "portal", p.ID)
	if err := ps.SetStatus(context.Background(), p.ID, []plan.PlanStatus{plan.StatusApproved}, plan.StatusRunning); err != nil {
		t.Fatal(err)
	}

	var diagCalled bool
	eng2.SetHooks(Hooks{
		OnHalted: func(_ context.Context, _ *plan.Plan, phase, _ string) {
			if phase == "process_restarted" {
				diagCalled = true
			}
		},
	})
	if _, err := eng2.RecoverOnStartup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !diagCalled {
		t.Fatal("expected OnHalted (diagnosis hook) to be called on recovery")
	}
	busy, err = eng2.IsProjectBusy(context.Background(), "portal")
	if err != nil || busy {
		t.Fatalf("expected stale DB lock cleared after recovery, got busy=%v err=%v", busy, err)
	}
}

func TestEngine_DisposeRollbackAndContinueGate(t *testing.T) {
	var rolledBack bool
	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		}
		if cmd == "echo deploy-fail" {
			return channel.ExecResult{ExitCode: 1}, nil
		}
		if strings.Contains(cmd, "echo rollback") {
			rolledBack = true
		}
		return channel.ExecResult{ExitCode: 0, Output: "ok"}, nil
	}, PassThroughVerifier{})
	p := makeApprovedPlan(t, ps, "plan-dispose", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d1", Run: "echo deploy-fail"}},
			Verify:   []runbook.Step{{Name: "v1", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r1", Run: "echo rollback"}},
		}}},
	}, nil)
	if err := eng.Execute(context.Background(), p.ID); err == nil {
		t.Fatal("expected setup deploy failure to produce halted state")
	}
	rolledBack = false
	if err := eng.Dispose(context.Background(), p.ID, "rollback"); err != nil {
		t.Fatalf("rollback dispose: %v", err)
	}
	if !rolledBack {
		t.Fatal("expected dispose rollback to run locked rollback steps")
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusResolved {
		t.Fatalf("status = %s, want resolved", got.Status)
	}

	p2 := makeApprovedPlan(t, ps, "plan-dispose-continue", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d1", Run: "echo deploy"}},
			Verify:   []runbook.Step{{Name: "v1", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r1", Run: "echo rollback"}},
		}}},
	}, nil)
	if err := ps.SetStatus(context.Background(), p2.ID, []plan.PlanStatus{plan.StatusApproved}, plan.StatusHalted); err != nil {
		t.Fatal(err)
	}
	if err := eng.Dispose(context.Background(), p2.ID, "continue"); err != nil {
		t.Fatalf("continue with unchanged versions should resume: %v", err)
	}

	engDrift, psDrift, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.3"), ExitCode: 0}, nil
		}
		return channel.ExecResult{ExitCode: 0}, nil
	}, PassThroughVerifier{})
	p3 := makeApprovedPlan(t, psDrift, "plan-dispose-drift", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d1", Run: "echo deploy"}},
			Verify:   []runbook.Step{{Name: "v1", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r1", Run: "echo rollback"}},
		}}},
	}, nil)
	if err := psDrift.SetStatus(context.Background(), p3.ID, []plan.PlanStatus{plan.StatusApproved}, plan.StatusHalted); err != nil {
		t.Fatal(err)
	}
	if err := engDrift.Dispose(context.Background(), p3.ID, "continue"); err == nil {
		t.Fatal("continue must refuse when actual versions drifted")
	}
}

func TestEngine_RecordsInFlightStepBeforeCompletion(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		}
		if strings.Contains(cmd, "echo deploy") {
			close(started)
			<-release
		}
		return channel.ExecResult{ExitCode: 0, Output: "ok"}, nil
	}, PassThroughVerifier{})

	p := makeApprovedPlan(t, ps, "plan-inflight", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d1", Run: "echo deploy"}},
			Verify:   []runbook.Step{{Name: "v1", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r1", Run: "echo rollback"}},
		}}},
	}, nil)

	done := make(chan error, 1)
	go func() { done <- eng.Execute(context.Background(), p.ID) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("deploy step did not start")
	}

	runs, err := eng.ListRuns(context.Background(), p.ID)
	if err != nil || len(runs) == 0 {
		t.Fatalf("expected in-flight run, err=%v runs=%v", err, runs)
	}
	steps, err := eng.ListSteps(context.Background(), runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, st := range steps {
		if st.StepName == "d1" && st.Status == "started" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected started deploy step while command is in flight, got %+v", steps)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("Execute: %v", err)
	}
}

func TestEngine_ShutdownTimeoutReleasesProjectLocks(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		}
		if strings.Contains(cmd, "block-ignore-cancel") {
			once.Do(func() { close(started) })
			<-release
		}
		return channel.ExecResult{ExitCode: 0}, nil
	}, PassThroughVerifier{})

	p := makeApprovedPlan(t, ps, "plan-shutdown-timeout-lock", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "block", Run: "block-ignore-cancel"}},
			Verify:   []runbook.Step{{Name: "v", Run: "echo v"}},
			Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
		}}},
	}, nil)

	execDone := make(chan error, 1)
	go func() { execDone <- eng.Execute(context.Background(), p.ID) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for deploy to start")
	}

	var locks int
	if err := eng.db.QueryRow(`SELECT COUNT(1) FROM project_locks WHERE project = 'portal'`).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 1 {
		t.Fatalf("expected project lock before shutdown timeout, got %d", locks)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := eng.Shutdown(shutdownCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown error = %v, want DeadlineExceeded", err)
	}

	if err := eng.db.QueryRow(`SELECT COUNT(1) FROM project_locks WHERE project = 'portal'`).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 0 {
		t.Fatalf("project_locks left behind after forced shutdown timeout: %d", locks)
	}

	close(release)
	select {
	case <-execDone:
	case <-time.After(3 * time.Second):
		t.Fatal("execution did not unwind after release")
	}
}

func TestEngine_RecoverOnStartup_CleansPreflightApprovedOrphanLockAndRun(t *testing.T) {
	eng, ps, _, _ := setupTestEnv(t, nil, PassThroughVerifier{})
	p := makeApprovedPlan(t, ps, "plan-preflight-crash", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d", Run: "echo d"}},
			Verify:   []runbook.Step{{Name: "v", Run: "echo v"}},
			Rollback: []runbook.Step{{Name: "r", Run: "echo r"}},
		}}},
	}, nil)
	// 模拟旧版本/异常遗留的 preflight 崩溃状态：真实批准占位 + 已存在 running run。
	if _, err := eng.db.ExecContext(context.Background(), `
INSERT INTO plan_runs(id, plan_id, project, status, phase, started_at)
VALUES(?, ?, ?, ?, ?, ?)`,
		"run-preflight-crash", p.ID, p.Project, string(plan.StatusRunning), "preflight", time.Now().UTC().Format(time.RFC3339Nano),
	); err != nil {
		t.Fatal(err)
	}
	// 无主历史锁（模拟旧版本遗留）也必须在恢复时清理，同时不能误删空闲 approved 的批准占位锁。
	if !eng.acquireProjectLockDB(context.Background(), "stale-project", "plan-gone") {
		t.Fatal("failed to seed stale orphan project lock")
	}

	var haltedPhase string
	eng.SetHooks(Hooks{OnHalted: func(_ context.Context, got *plan.Plan, phase, _ string) {
		if got.ID == p.ID {
			haltedPhase = phase
		}
	}})

	ids, err := eng.RecoverOnStartup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != p.ID {
		t.Fatalf("recovered ids = %v, want [%s]", ids, p.ID)
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusHalted {
		t.Fatalf("preflight-crash approved plan status = %s, want halted", got.Status)
	}
	if haltedPhase != "process_restarted" {
		t.Fatalf("halted phase = %q, want process_restarted", haltedPhase)
	}
	var locks int
	if err := eng.db.QueryRow(`SELECT COUNT(1) FROM project_locks`).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 0 {
		t.Fatalf("leftover project_locks = %d, want 0", locks)
	}
	var runningRuns int
	if err := eng.db.QueryRow(`SELECT COUNT(1) FROM plan_runs WHERE status = 'running'`).Scan(&runningRuns); err != nil {
		t.Fatal(err)
	}
	if runningRuns != 0 {
		t.Fatalf("leftover running plan_runs = %d, want 0", runningRuns)
	}
	var runStatus, runPhase, runErr string
	if err := eng.db.QueryRow(`SELECT status, phase, error FROM plan_runs WHERE id = 'run-preflight-crash'`).Scan(&runStatus, &runPhase, &runErr); err != nil {
		t.Fatal(err)
	}
	if runStatus != string(plan.StatusHalted) || runPhase != "process_restarted" || runErr == "" {
		t.Fatalf("recovered run = (%s,%s,%q), want halted/process_restarted/error", runStatus, runPhase, runErr)
	}
}

func TestEngine_RecoverOnStartup_PreservesIdleApprovedReservationAndHaltsLockless(t *testing.T) {
	eng, ps, _, _ := setupTestEnv(t, nil, PassThroughVerifier{})
	wave := []plan.Wave{{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
		Server: "gz-1", OS: "linux", Dir: "/srv/portal",
		Deploy:   []runbook.Step{{Name: "d", Run: "echo d"}},
		Verify:   []runbook.Step{{Name: "v", Run: "echo v"}},
		Rollback: []runbook.Step{{Name: "r", Run: "echo r"}},
	}}}}

	idle := makeApprovedPlan(t, ps, "plan-approved-idle", wave, nil)
	ids, err := eng.RecoverOnStartup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 0 {
		t.Fatalf("idle approved reservation must not be recovered/halted, got ids=%v", ids)
	}
	got, _ := ps.Get(context.Background(), idle.ID)
	if got.Status != plan.StatusApproved {
		t.Fatalf("idle approved status = %s, want approved", got.Status)
	}
	var owner string
	if err := eng.db.QueryRow(`SELECT plan_id FROM project_locks WHERE project = ?`, idle.Project).Scan(&owner); err != nil {
		t.Fatalf("idle approved approval reservation lock was lost: %v", err)
	}
	if owner != idle.ID {
		t.Fatalf("idle approved lock owner = %s, want %s", owner, idle.ID)
	}

	// 模拟强停删光锁后重启：approved 无锁必须恢复为 halted(process_restarted)。
	releasePlanLock(t, eng, idle.ID)
	var haltedPhase string
	eng.SetHooks(Hooks{OnHalted: func(_ context.Context, got *plan.Plan, phase, _ string) {
		if got.ID == idle.ID {
			haltedPhase = phase
		}
	}})
	ids, err = eng.RecoverOnStartup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != idle.ID {
		t.Fatalf("lockless approved recovery ids = %v, want [%s]", ids, idle.ID)
	}
	got, _ = ps.Get(context.Background(), idle.ID)
	if got.Status != plan.StatusHalted {
		t.Fatalf("lockless approved status = %s, want halted", got.Status)
	}
	if haltedPhase != "process_restarted" {
		t.Fatalf("lockless approved phase = %q, want process_restarted", haltedPhase)
	}
	var runningRuns int
	if err := eng.db.QueryRow(`SELECT COUNT(1) FROM plan_runs WHERE plan_id = ? AND status = 'running'`, idle.ID).Scan(&runningRuns); err != nil {
		t.Fatal(err)
	}
	if runningRuns != 0 {
		t.Fatalf("lockless approved left %d running run(s)", runningRuns)
	}
}

func TestEngine_ExecuteAdoptsApprovalReservationAndReleases(t *testing.T) {
	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		}
		return channel.ExecResult{ExitCode: 0}, nil
	}, PassThroughVerifier{})
	p := makeApprovedPlan(t, ps, "plan-reservation", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d", Run: "echo deploy"}},
			Verify:   []runbook.Step{{Name: "v", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
		}}},
	}, nil)
	var owner string
	if err := eng.db.QueryRow(`SELECT plan_id FROM project_locks WHERE project = 'portal'`).Scan(&owner); err != nil {
		t.Fatalf("approval must reserve project lock: %v", err)
	}
	if owner != p.ID {
		t.Fatalf("lock owner = %q, want %q", owner, p.ID)
	}
	if err := eng.Execute(context.Background(), p.ID); err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	var locks int
	if err := eng.db.QueryRow(`SELECT COUNT(1) FROM project_locks WHERE project = 'portal'`).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 0 {
		t.Fatalf("reservation lock left behind after execution: %d", locks)
	}
}

func TestEngine_IrreversibleStepPersistsMarkerBeforeRunAndSkipsRollback(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var rollbackRan bool
	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		}
		if cmd == "migrate-schema" {
			close(started)
			<-release
			return channel.ExecResult{ExitCode: 1}, nil
		}
		if strings.Contains(cmd, "echo rollback") {
			rollbackRan = true
		}
		return channel.ExecResult{ExitCode: 0}, nil
	}, PassThroughVerifier{})

	p := makeApprovedPlan(t, ps, "plan-irrev-persist", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy: []runbook.Step{
				{Name: "prep", Run: "echo deploy"},
				{Name: "migrate", Run: "migrate-schema", Irreversible: true},
			},
			Verify:   []runbook.Step{{Name: "v", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
		}}},
	}, []plan.Irreversible{{Step: "migrate", Server: "gz-1", FailureHandling: "人工从备份恢复数据库并核对迁移版本"}})

	var haltReason string
	eng.SetHooks(Hooks{OnHalted: func(_ context.Context, _ *plan.Plan, _, reason string) {
		haltReason = reason
	}})

	done := make(chan error, 1)
	go func() { done <- eng.Execute(context.Background(), p.ID) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("irreversible step did not start")
	}

	// 命令尚未返回/失败前，数据库里必须已经有 irreversible=1 的 started 标记。
	runs, err := eng.ListRuns(context.Background(), p.ID)
	if err != nil || len(runs) == 0 {
		t.Fatalf("expected run record, err=%v runs=%v", err, runs)
	}
	steps, err := eng.ListSteps(context.Background(), runs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	foundMarker := false
	for _, st := range steps {
		if st.StepName == "migrate" && st.Irreversible && st.Status == "started" {
			foundMarker = true
			break
		}
	}
	if !foundMarker {
		t.Fatalf("irreversible marker must be persisted before step execution, got steps=%+v", steps)
	}

	close(release)
	if err := <-done; err == nil {
		t.Fatal("expected irreversible step failure")
	}
	if rollbackRan {
		t.Fatal("target with executed irreversible step must be excluded from automatic rollback")
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusHalted {
		t.Fatalf("status = %s, want halted with manual handling required", got.Status)
	}
	if !strings.Contains(haltReason, "人工从备份恢复数据库") || !strings.Contains(haltReason, "不可逆") {
		t.Fatalf("halt reason missing explicit manual handling guidance: %q", haltReason)
	}
}

func TestEngine_NormalFailureBeforeIrreversibleStepStillRollsBack(t *testing.T) {
	var rollbackRan bool
	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		}
		if cmd == "echo fail-before-irreversible" {
			return channel.ExecResult{ExitCode: 1}, nil
		}
		if strings.Contains(cmd, "echo rollback") {
			rollbackRan = true
		}
		return channel.ExecResult{ExitCode: 0}, nil
	}, PassThroughVerifier{})

	p := makeApprovedPlan(t, ps, "plan-irrev-not-entered", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy: []runbook.Step{
				{Name: "prep", Run: "echo fail-before-irreversible"},
				{Name: "migrate", Run: "migrate-schema", Irreversible: true},
			},
			Verify:   []runbook.Step{{Name: "v", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
		}}},
	}, []plan.Irreversible{{Step: "migrate", Server: "gz-1", FailureHandling: "人工处理"}})

	if err := eng.Execute(context.Background(), p.ID); err == nil {
		t.Fatal("expected failure before irreversible step")
	}
	if !rollbackRan {
		t.Fatal("rollback must run when irreversible step was never entered")
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusHalted {
		t.Fatalf("status = %s, want halted", got.Status)
	}
}

func TestEngine_RollbackExcludesOnlyIrreversibleTargets(t *testing.T) {
	var mu sync.Mutex
	rollbackServers := map[string]bool{}
	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, server, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		}
		if cmd == "migrate-schema" {
			return channel.ExecResult{ExitCode: 0}, nil
		}
		if cmd == "fail-prod" {
			return channel.ExecResult{ExitCode: 1}, nil
		}
		if strings.Contains(cmd, "echo rollback") {
			mu.Lock()
			rollbackServers[server] = true
			mu.Unlock()
		}
		return channel.ExecResult{ExitCode: 0}, nil
	}, PassThroughVerifier{})

	p := makeApprovedPlan(t, ps, "plan-irrev-multi", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{
			{
				Server: "gz-1", OS: "linux", Dir: "/srv/portal",
				Deploy: []runbook.Step{
					{Name: "migrate", Run: "migrate-schema", Irreversible: true},
				},
				Verify:   []runbook.Step{{Name: "v1", Run: "echo verify"}},
				Rollback: []runbook.Step{{Name: "r1", Run: "echo rollback"}},
			},
			{
				Server: "gz-2", OS: "linux", Dir: "/srv/portal",
				Deploy: []runbook.Step{
					{Name: "d2", Run: "fail-prod"},
				},
				Verify:   []runbook.Step{{Name: "v2", Run: "echo verify"}},
				Rollback: []runbook.Step{{Name: "r2", Run: "echo rollback"}},
			},
		}},
	}, []plan.Irreversible{{Step: "migrate", Server: "gz-1", FailureHandling: "人工修复灰度数据库"}})

	var haltReason string
	eng.SetHooks(Hooks{OnHalted: func(_ context.Context, _ *plan.Plan, _, reason string) {
		haltReason = reason
	}})
	if err := eng.Execute(context.Background(), p.ID); err == nil {
		t.Fatal("expected prod deploy failure")
	}
	mu.Lock()
	defer mu.Unlock()
	if rollbackServers["gz-1"] {
		t.Fatal("irreversible target gz-1 must NOT be auto-rolled back")
	}
	if !rollbackServers["gz-2"] {
		t.Fatal("normal target gz-2 in failing wave must still be rolled back")
	}
	if !strings.Contains(haltReason, "人工修复灰度数据库") {
		t.Fatalf("halt reason missing gz-1 manual guidance: %q", haltReason)
	}
}

func TestEngine_DisposeRollbackRejectsIrreversibleTarget(t *testing.T) {
	var rollbackRan atomic.Bool
	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		}
		if cmd == "echo verify" {
			return channel.ExecResult{ExitCode: 1}, nil
		}
		if strings.Contains(cmd, "echo rollback") {
			rollbackRan.Store(true)
		}
		return channel.ExecResult{ExitCode: 0}, nil
	}, PassThroughVerifier{})
	p := makeApprovedPlan(t, ps, "plan-dispose-irrev", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "migrate", Run: "migrate-schema", Irreversible: true}},
			Verify:   []runbook.Step{{Name: "v", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
		}}},
	}, []plan.Irreversible{{Step: "migrate", Server: "gz-1", FailureHandling: "人工恢复数据"}})
	if err := eng.Execute(context.Background(), p.ID); err == nil {
		t.Fatal("expected verify failure after irreversible deploy")
	}
	if got, _ := ps.Get(context.Background(), p.ID); got.Status != plan.StatusHalted {
		t.Fatalf("setup status = %s, want halted", got.Status)
	}

	err := eng.Dispose(context.Background(), p.ID, "rollback")
	if err == nil || !strings.Contains(err.Error(), "人工恢复数据") {
		t.Fatalf("dispose rollback must reject irreversible target with guidance, got %v", err)
	}
	if rollbackRan.Load() {
		t.Fatal("dispose rollback must not execute rollback steps for irreversible target")
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusFailed {
		t.Fatalf("status after rejected dispose rollback = %s, want failed", got.Status)
	}
}

func TestEngine_AtomicClaimBeforePreflightPreventsCancelRace(t *testing.T) {
	preflightStarted := make(chan struct{})
	releasePreflight := make(chan struct{})
	var blockOnce sync.Once
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releasePreflight) }) }
	defer release()

	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			blockOnce.Do(func() {
				close(preflightStarted)
				<-releasePreflight
			})
			return channel.ExecResult{Output: probeHealthyOut("v9.9.9"), ExitCode: 0}, nil
		}
		return channel.ExecResult{ExitCode: 0}, nil
	}, PassThroughVerifier{})

	p := makeApprovedPlan(t, ps, "plan-preflight-race", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d", Run: "echo deploy"}},
			Verify:   []runbook.Step{{Name: "v", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
		}}},
	}, nil)

	done := make(chan error, 1)
	go func() { done <- eng.Execute(context.Background(), p.ID) }()
	select {
	case <-preflightStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("preflight did not start")
	}

	// 进入 preflight 前必须已原子认领为 running 并创建 running run，
	// 此时 CancelApproved 必须失败，不能出现 plans=cancelled 与 plan_runs=halted 分裂。
	got, err := ps.Get(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != plan.StatusRunning {
		t.Fatalf("plan status during preflight = %s, want running", got.Status)
	}
	runs, err := eng.ListRuns(context.Background(), p.ID)
	if err != nil || len(runs) != 1 {
		t.Fatalf("expected exactly one in-flight run during preflight, err=%v runs=%+v", err, runs)
	}
	if runs[0].Status != string(plan.StatusRunning) || runs[0].Phase != "preflight" {
		t.Fatalf("run during preflight = (%s,%s), want running/preflight", runs[0].Status, runs[0].Phase)
	}

	authCtx := auth.WithPrincipal(context.Background(), auth.Principal{Actor: "口令持有人", SourceIP: "10.0.0.9", Authenticated: true})
	if err := ps.CancelApproved(authCtx, p.ID); !errors.Is(err, plan.ErrInvalidState) {
		t.Fatalf("CancelApproved during preflight = %v, want ErrInvalidState", err)
	}

	release()
	if err := <-done; err == nil || !strings.Contains(err.Error(), "preflight mismatch") {
		t.Fatalf("Execute error = %v, want preflight mismatch", err)
	}

	got, err = ps.Get(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != plan.StatusHalted {
		t.Fatalf("plan status after preflight mismatch = %s, want halted (never cancelled)", got.Status)
	}
	runs, err = eng.ListRuns(context.Background(), p.ID)
	if err != nil || len(runs) == 0 {
		t.Fatalf("expected halted run after preflight mismatch, err=%v runs=%+v", err, runs)
	}
	if runs[0].Status != string(plan.StatusHalted) || runs[0].Phase != "preflight" {
		t.Fatalf("run after preflight mismatch = (%s,%s), want halted/preflight", runs[0].Status, runs[0].Phase)
	}
	var cancelledPlans int
	if err := eng.db.QueryRow(`SELECT COUNT(1) FROM plans WHERE id = ? AND status = 'cancelled'`, p.ID).Scan(&cancelledPlans); err != nil {
		t.Fatal(err)
	}
	if cancelledPlans != 0 {
		t.Fatal("plan must not be cancelled after execution claimed it")
	}
}

func TestEngine_ClaimRejectsCancelledPlanWithoutRunOrLock(t *testing.T) {
	eng, ps, _, _ := setupTestEnv(t, nil, PassThroughVerifier{})
	p := makeApprovedPlan(t, ps, "plan-claim-lost", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d", Run: "echo deploy"}},
			Verify:   []runbook.Step{{Name: "v", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
		}}},
	}, nil)

	authCtx := auth.WithPrincipal(context.Background(), auth.Principal{Actor: "口令持有人", SourceIP: "10.0.0.9", Authenticated: true})
	if err := ps.CancelApproved(authCtx, p.ID); err != nil {
		t.Fatalf("CancelApproved: %v", err)
	}
	// 模拟 Execute 已读到 approved 快照后、认领前被 CancelApproved 抢先提交。
	if err := eng.claimApprovedForExecution(context.Background(), p, "run-claim-lost", time.Now()); !errors.Is(err, plan.ErrInvalidState) {
		t.Fatalf("claim after cancel = %v, want ErrInvalidState", err)
	}

	got, err := ps.Get(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != plan.StatusCancelled {
		t.Fatalf("plan status = %s, want cancelled", got.Status)
	}
	var runs, locks int
	if err := eng.db.QueryRow(`SELECT COUNT(1) FROM plan_runs WHERE plan_id = ?`, p.ID).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if err := eng.db.QueryRow(`SELECT COUNT(1) FROM project_locks WHERE plan_id = ?`, p.ID).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if runs != 0 || locks != 0 {
		t.Fatalf("lost claim must not create run or lock: runs=%d locks=%d", runs, locks)
	}
}

func TestEngine_DisposeLeaseBlocksApproveAndConcurrentDispose(t *testing.T) {
	var rbCount atomic.Int32
	rollbackStarted := make(chan struct{})
	releaseRollback := make(chan struct{})
	var startedOnce sync.Once

	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		switch {
		case strings.Contains(cmd, "---VERSION---"):
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		case cmd == "echo deploy-fail":
			return channel.ExecResult{ExitCode: 1}, nil
		case cmd == "echo rollback":
			if rbCount.Add(1) == 2 {
				startedOnce.Do(func() { close(rollbackStarted) })
				<-releaseRollback
			}
			return channel.ExecResult{ExitCode: 0}, nil
		default:
			return channel.ExecResult{ExitCode: 0}, nil
		}
	}, PassThroughVerifier{})

	makeWave := func() []plan.Wave {
		return []plan.Wave{{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "fail", Run: "echo deploy-fail"}},
			Verify:   []runbook.Step{{Name: "v", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
		}}}}
	}
	p1 := makeApprovedPlan(t, ps, "plan-dispose-lease", makeWave(), nil)
	if err := eng.Execute(context.Background(), p1.ID); err == nil {
		t.Fatal("expected setup execution failure")
	}
	p2 := newPendingPlan(t, ps, "plan-dispose-approve", makeWave(), nil)

	done := make(chan error, 1)
	go func() { done <- eng.Dispose(context.Background(), p1.ID, "rollback") }()
	select {
	case <-rollbackStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("dispose rollback did not start")
	}
	if !eng.ActiveProjects()["portal"] {
		t.Fatal("Dispose must register activeProjects while running")
	}
	authCtx := auth.WithPrincipal(context.Background(), auth.Principal{Actor: "口令持有人", SourceIP: "10.0.0.9", Authenticated: true})
	if err := ps.ApprovePlan(authCtx, p2.ID, p2.Hash); !errors.Is(err, plan.ErrProjectBusy) {
		t.Fatalf("approve during Dispose rollback = %v, want ErrProjectBusy", err)
	}
	if got, _ := ps.Get(context.Background(), p2.ID); got.Status != plan.StatusPendingApproval {
		t.Fatalf("busy approval changed p2 status to %s", got.Status)
	}
	close(releaseRollback)
	if err := <-done; err != nil {
		t.Fatalf("Dispose rollback failed: %v", err)
	}
	if len(eng.ActiveProjects()) != 0 {
		t.Fatalf("Dispose left activeProjects=%v", eng.ActiveProjects())
	}
	var locks int
	if err := eng.db.QueryRow(`SELECT COUNT(1) FROM project_locks`).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 0 {
		t.Fatalf("Dispose left %d project lock(s)", locks)
	}
	if err := ps.ApprovePlan(authCtx, p2.ID, p2.Hash); err != nil {
		t.Fatalf("approve after Dispose release should succeed: %v", err)
	}
}

func TestEngine_ConcurrentDisposeOnlyOneWins(t *testing.T) {
	var blockRB atomic.Bool
	var rbCount atomic.Int32
	rollbackStarted := make(chan struct{})
	releaseRollback := make(chan struct{})
	var startedOnce sync.Once
	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		switch {
		case strings.Contains(cmd, "---VERSION---"):
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		case cmd == "echo deploy-fail":
			return channel.ExecResult{ExitCode: 1}, nil
		case cmd == "echo rollback":
			rbCount.Add(1)
			if blockRB.Load() {
				startedOnce.Do(func() { close(rollbackStarted) })
				<-releaseRollback
			}
			return channel.ExecResult{ExitCode: 0}, nil
		default:
			return channel.ExecResult{ExitCode: 0}, nil
		}
	}, PassThroughVerifier{})
	wave := []plan.Wave{{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
		Server: "gz-1", OS: "linux", Dir: "/srv/portal",
		Deploy:   []runbook.Step{{Name: "fail", Run: "echo deploy-fail"}},
		Verify:   []runbook.Step{{Name: "v", Run: "echo verify"}},
		Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
	}}}}
	pA := makeApprovedPlan(t, ps, "plan-dispose-a", wave, nil)
	if err := eng.Execute(context.Background(), pA.ID); err == nil {
		t.Fatal("expected pA setup failure")
	}
	pB := makeApprovedPlan(t, ps, "plan-dispose-b", wave, nil)
	if err := eng.Execute(context.Background(), pB.ID); err == nil {
		t.Fatal("expected pB setup failure")
	}
	blockRB.Store(true)
	doneA := make(chan error, 1)
	go func() { doneA <- eng.Dispose(context.Background(), pA.ID, "rollback") }()
	select {
	case <-rollbackStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first Dispose did not start rollback")
	}
	if err := eng.Dispose(context.Background(), pB.ID, "rollback"); !errors.Is(err, ErrProjectBusy) {
		t.Fatalf("concurrent Dispose B = %v, want ErrProjectBusy", err)
	}
	if got, _ := ps.Get(context.Background(), pB.ID); got.Status != plan.StatusHalted {
		t.Fatalf("losing Dispose changed pB status to %s", got.Status)
	}
	close(releaseRollback)
	if err := <-doneA; err != nil {
		t.Fatalf("first Dispose failed: %v", err)
	}
	if err := eng.Dispose(context.Background(), pB.ID, "rollback"); err != nil {
		t.Fatalf("second Dispose should succeed after lock released: %v", err)
	}
	if got, _ := ps.Get(context.Background(), pB.ID); got.Status != plan.StatusResolved {
		t.Fatalf("pB status after retry = %s, want resolved", got.Status)
	}
}

func TestEngine_DisposeContinueBusyRemainsRetryable(t *testing.T) {
	var failDeploy atomic.Bool
	failDeploy.Store(true)
	var blockRB atomic.Bool
	rollbackStarted := make(chan struct{})
	releaseRollback := make(chan struct{})
	var startedOnce sync.Once
	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		switch {
		case strings.Contains(cmd, "---VERSION---"):
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		case cmd == "echo deploy" && failDeploy.Load():
			return channel.ExecResult{ExitCode: 1}, nil
		case cmd == "echo rollback":
			if blockRB.Load() {
				startedOnce.Do(func() { close(rollbackStarted) })
				<-releaseRollback
			}
			return channel.ExecResult{ExitCode: 0}, nil
		default:
			return channel.ExecResult{ExitCode: 0}, nil
		}
	}, PassThroughVerifier{})
	wave := []plan.Wave{{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
		Server: "gz-1", OS: "linux", Dir: "/srv/portal",
		Deploy:   []runbook.Step{{Name: "d", Run: "echo deploy"}},
		Verify:   []runbook.Step{{Name: "v", Run: "echo verify"}},
		Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
	}}}}
	pBusy := makeApprovedPlan(t, ps, "plan-continue-busy-holder", wave, nil)
	if err := eng.Execute(context.Background(), pBusy.ID); err == nil {
		t.Fatal("expected busy holder setup failure")
	}
	pCont := makeApprovedPlan(t, ps, "plan-continue-retry", wave, nil)
	if err := eng.Execute(context.Background(), pCont.ID); err == nil {
		t.Fatal("expected continue target setup failure")
	}
	blockRB.Store(true)
	done := make(chan error, 1)
	go func() { done <- eng.Dispose(context.Background(), pBusy.ID, "rollback") }()
	select {
	case <-rollbackStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("busy holder Dispose did not start")
	}
	if err := eng.Dispose(context.Background(), pCont.ID, "continue"); !errors.Is(err, ErrProjectBusy) {
		t.Fatalf("continue while busy = %v, want ErrProjectBusy", err)
	}
	got, _ := ps.Get(context.Background(), pCont.ID)
	if got.Status != plan.StatusHalted {
		t.Fatalf("busy continue must keep plan halted, got %s", got.Status)
	}
	var contLocks int
	if err := eng.db.QueryRow(`SELECT COUNT(1) FROM project_locks WHERE plan_id = ?`, pCont.ID).Scan(&contLocks); err != nil {
		t.Fatal(err)
	}
	if contLocks != 0 {
		t.Fatalf("busy continue left %d lock(s) for halted plan", contLocks)
	}
	close(releaseRollback)
	if err := <-done; err != nil {
		t.Fatalf("busy holder Dispose failed: %v", err)
	}
	failDeploy.Store(false)
	if err := eng.Dispose(context.Background(), pCont.ID, "continue"); err != nil {
		t.Fatalf("retry continue after busy should succeed: %v", err)
	}
	got, _ = ps.Get(context.Background(), pCont.ID)
	if got.Status != plan.StatusSucceeded {
		t.Fatalf("retried continue status = %s, want succeeded", got.Status)
	}
	var locks int
	if err := eng.db.QueryRow(`SELECT COUNT(1) FROM project_locks`).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 0 || len(eng.ActiveProjects()) != 0 {
		t.Fatalf("retry continue leaked lock/active: locks=%d active=%v", locks, eng.ActiveProjects())
	}
}

func TestEngine_IrreversibleScopeSpansWavesAndReportsManualNotes(t *testing.T) {
	t.Run("same server across waves not rolled back after later wave failure", func(t *testing.T) {
		var rollbackRan atomic.Bool
		eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
			switch {
			case strings.Contains(cmd, "---VERSION---"):
				return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
			case cmd == "migrate-schema":
				return channel.ExecResult{ExitCode: 0}, nil
			case cmd == "fail-later-wave":
				return channel.ExecResult{ExitCode: 1}, nil
			case strings.Contains(cmd, "echo rollback"):
				rollbackRan.Store(true)
			}
			return channel.ExecResult{ExitCode: 0}, nil
		}, PassThroughVerifier{})

		p := makeApprovedPlan(t, ps, "plan-irrev-cross-wave-same-server", []plan.Wave{
			{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
				Server: "gz-1", OS: "linux", Dir: "/srv/portal",
				Deploy:   []runbook.Step{{Name: "migrate", Run: "migrate-schema", Irreversible: true}},
				Verify:   []runbook.Step{{Name: "v1", Run: "echo verify"}},
				Rollback: []runbook.Step{{Name: "r1", Run: "echo rollback"}},
			}}},
			{Index: 1, Name: "同机后续波次", Targets: []plan.TargetSnapshot{{
				Server: "gz-1", OS: "linux", Dir: "/srv/portal",
				Deploy:   []runbook.Step{{Name: "later", Run: "fail-later-wave"}},
				Verify:   []runbook.Step{{Name: "v2", Run: "echo verify"}},
				Rollback: []runbook.Step{{Name: "r2", Run: "echo rollback"}},
			}}},
		}, []plan.Irreversible{{Step: "migrate", Server: "gz-1", FailureHandling: "人工从备份恢复数据库"}})

		var haltReason string
		eng.SetHooks(Hooks{OnHalted: func(_ context.Context, _ *plan.Plan, _, reason string) {
			haltReason = reason
		}})
		if err := eng.Execute(context.Background(), p.ID); err == nil {
			t.Fatal("expected later wave failure")
		}
		if rollbackRan.Load() {
			t.Fatal("server that entered an irreversible step in an earlier wave must not be auto-rolled back")
		}
		if !strings.Contains(haltReason, "人工从备份恢复数据库") {
			t.Fatalf("halt reason missing manual handling note: %q", haltReason)
		}
	})

	t.Run("earlier gray wave irreversible note follows later prod failure", func(t *testing.T) {
		var mu sync.Mutex
		rollbackServers := map[string]bool{}
		eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, server, cmd string) (channel.ExecResult, error) {
			switch {
			case strings.Contains(cmd, "---VERSION---"):
				return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
			case cmd == "migrate-schema":
				return channel.ExecResult{ExitCode: 0}, nil
			case cmd == "fail-prod":
				return channel.ExecResult{ExitCode: 1}, nil
			case strings.Contains(cmd, "echo rollback"):
				mu.Lock()
				rollbackServers[server] = true
				mu.Unlock()
			}
			return channel.ExecResult{ExitCode: 0}, nil
		}, PassThroughVerifier{})

		p := makeApprovedPlan(t, ps, "plan-irrev-cross-wave-gray", []plan.Wave{
			{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
				Server: "gz-1", OS: "linux", Dir: "/srv/portal",
				Deploy:   []runbook.Step{{Name: "migrate", Run: "migrate-schema", Irreversible: true}},
				Verify:   []runbook.Step{{Name: "v1", Run: "echo verify"}},
				Rollback: []runbook.Step{{Name: "r1", Run: "echo rollback"}},
			}}},
			{Index: 1, Name: "正式", Targets: []plan.TargetSnapshot{{
				Server: "gz-2", OS: "linux", Dir: "/srv/portal",
				Deploy:   []runbook.Step{{Name: "prod", Run: "fail-prod"}},
				Verify:   []runbook.Step{{Name: "v2", Run: "echo verify"}},
				Rollback: []runbook.Step{{Name: "r2", Run: "echo rollback"}},
			}}},
		}, []plan.Irreversible{{Step: "migrate", Server: "gz-1", FailureHandling: "人工恢复灰度数据库"}})

		var haltReason string
		eng.SetHooks(Hooks{OnHalted: func(_ context.Context, _ *plan.Plan, _, reason string) {
			haltReason = reason
		}})
		if err := eng.Execute(context.Background(), p.ID); err == nil {
			t.Fatal("expected prod failure")
		}
		mu.Lock()
		grayRolledBack := rollbackServers["gz-1"]
		prodRolledBack := rollbackServers["gz-2"]
		mu.Unlock()
		if grayRolledBack {
			t.Fatal("gray server with irreversible step must not be auto-rolled back")
		}
		if !prodRolledBack {
			t.Fatal("prod server in failing wave should be rolled back")
		}
		if !strings.Contains(haltReason, "人工恢复灰度数据库") {
			t.Fatalf("halt conclusion missing earlier-wave gray manual note: %q", haltReason)
		}
	})
}

func TestEngine_RecordStartupFailureKeepsReservationForRetryableErrors(t *testing.T) {
	eng, ps, _, _ := setupTestEnv(t, nil, PassThroughVerifier{})
	wave := []plan.Wave{{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
		Server: "gz-1", OS: "linux", Dir: "/srv/portal",
		Deploy:   []runbook.Step{{Name: "d", Run: "echo d"}},
		Verify:   []runbook.Step{{Name: "v", Run: "echo v"}},
		Rollback: []runbook.Step{{Name: "r", Run: "echo r"}},
	}}}}
	p := makeApprovedPlan(t, ps, "plan-startup-retryable", wave, nil)
	authCtx := auth.WithPrincipal(context.Background(), auth.Principal{Actor: "口令持有人", SourceIP: "10.0.0.9", Authenticated: true})

	// 构造真实 SQLite BUSY 错误（另一连接持有写锁，本连接 busy_timeout=1）。
	var seq int
	var dbName, dbPath string
	if err := eng.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &dbName, &dbPath); err != nil {
		t.Fatal(err)
	}
	other, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	txLock, err := other.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := txLock.ExecContext(context.Background(), `UPDATE plans SET updated_at = updated_at WHERE id = ?`, p.ID); err != nil {
		_ = txLock.Rollback()
		t.Fatalf("acquire sqlite write lock: %v", err)
	}
	if _, err := eng.db.ExecContext(context.Background(), `PRAGMA busy_timeout=1`); err != nil {
		_ = txLock.Rollback()
		t.Fatal(err)
	}
	_, sqliteBusyErr := eng.db.ExecContext(context.Background(), `UPDATE plans SET updated_at = updated_at WHERE id = ?`, p.ID)
	_ = txLock.Rollback()
	if _, err := eng.db.ExecContext(context.Background(), `PRAGMA busy_timeout=5000`); err != nil {
		t.Fatal(err)
	}
	if sqliteBusyErr == nil {
		t.Fatal("expected real SQLite BUSY error from concurrent writer")
	}

	// 批准期间停机、项目忙、SQLite 锁冲突等瞬时错误都不能把有效批准标为 failed 或删锁。
	for _, transient := range []error{
		ErrShuttingDown,
		fmt.Errorf("%w: portal", ErrProjectBusy),
		sqliteBusyErr,
	} {
		if err := eng.RecordStartupFailure(context.Background(), p.ID, transient); err != nil {
			t.Fatalf("RecordStartupFailure(%v) = %v, want nil", transient, err)
		}
		got, _ := ps.Get(context.Background(), p.ID)
		if got.Status != plan.StatusApproved {
			t.Fatalf("transient %v changed status to %s, want approved", transient, got.Status)
		}
		var locks int
		if err := eng.db.QueryRow(`SELECT COUNT(1) FROM project_locks WHERE project = ? AND plan_id = ?`, p.Project, p.ID).Scan(&locks); err != nil {
			t.Fatal(err)
		}
		if locks != 1 {
			t.Fatalf("transient %v changed lock count to %d, want 1", transient, locks)
		}
		var runs int
		if err := eng.db.QueryRow(`SELECT COUNT(1) FROM plan_runs WHERE plan_id = ?`, p.ID).Scan(&runs); err != nil {
			t.Fatal(err)
		}
		if runs != 0 {
			t.Fatalf("transient %v created %d startup failure run(s), want 0", transient, runs)
		}
	}
	// 同一项目另一份待批准计划仍因有效批准占位锁被拒绝，证明重复 busy 未破坏占位。
	pending := newPendingPlan(t, ps, "plan-startup-waiting", wave, nil)
	if err := ps.ApprovePlan(authCtx, pending.ID, pending.Hash); !errors.Is(err, plan.ErrProjectBusy) {
		t.Fatalf("other plan approval while reservation kept = %v, want ErrProjectBusy", err)
	}

	// 确定性启动失败（哈希不匹配）才 finalize：置 failed、删锁并记录 execute_start。
	if err := eng.RecordStartupFailure(context.Background(), p.ID, plan.ErrHashMismatch); err != nil {
		t.Fatalf("deterministic RecordStartupFailure = %v", err)
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusFailed {
		t.Fatalf("deterministic failure status = %s, want failed", got.Status)
	}
	var locks int
	if err := eng.db.QueryRow(`SELECT COUNT(1) FROM project_locks WHERE project = ?`, p.Project).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 0 {
		t.Fatalf("deterministic failure left %d lock(s), want 0", locks)
	}
	var runStatus, runPhase string
	if err := eng.db.QueryRow(`SELECT status, phase FROM plan_runs WHERE plan_id = ? ORDER BY started_at DESC LIMIT 1`, p.ID).Scan(&runStatus, &runPhase); err != nil {
		t.Fatalf("expected execute_start run record: %v", err)
	}
	if runStatus != string(plan.StatusFailed) || runPhase != "execute_start" {
		t.Fatalf("run record = (%s,%s), want failed/execute_start", runStatus, runPhase)
	}
}

func TestEngine_DisposeRollbackPreflightHaltedDoesNotRollbackAllTargets(t *testing.T) {
	var rollbackRan atomic.Bool
	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v9.9.9"), ExitCode: 0}, nil
		}
		if strings.Contains(cmd, "echo rollback") {
			rollbackRan.Store(true)
		}
		return channel.ExecResult{ExitCode: 0, Output: "ok"}, nil
	}, PassThroughVerifier{})
	p := makeApprovedPlan(t, ps, "plan-dispose-preflight-halted", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d1", Run: "echo deploy"}},
			Verify:   []runbook.Step{{Name: "v1", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r1", Run: "echo rollback"}},
		}}},
	}, nil)
	if err := eng.Execute(context.Background(), p.ID); err == nil {
		t.Fatal("expected preflight mismatch to halt before deploy")
	}
	if got, _ := ps.Get(context.Background(), p.ID); got.Status != plan.StatusHalted {
		t.Fatalf("setup status = %s, want halted", got.Status)
	}
	if err := eng.Dispose(context.Background(), p.ID, "rollback"); err != nil {
		t.Fatalf("dispose rollback with no deploy record should resolve without action: %v", err)
	}
	if rollbackRan.Load() {
		t.Fatal("preflight-halted plan without deploy record must not rollback all targets")
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusResolved {
		t.Fatalf("status = %s, want resolved", got.Status)
	}
	var runStatus, finished string
	if err := eng.db.QueryRow(`
SELECT status, finished_at FROM plan_runs WHERE plan_id = ? AND phase = 'dispose_rollback'`, p.ID).Scan(&runStatus, &finished); err != nil {
		t.Fatalf("expected dispose rollback run record: %v", err)
	}
	if runStatus != string(plan.StatusResolved) || finished == "" {
		t.Fatalf("dispose run not finalized: status=%s finished=%q", runStatus, finished)
	}
}

func TestEngine_DisposeRollbackFinalizesRunAndUsesUniqueIDs(t *testing.T) {
	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		}
		if cmd == "echo deploy-fail" || strings.Contains(cmd, "echo rollback") {
			return channel.ExecResult{ExitCode: 1}, nil
		}
		return channel.ExecResult{ExitCode: 0}, nil
	}, PassThroughVerifier{})
	p := makeApprovedPlan(t, ps, "plan-dispose-run-unique", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d1", Run: "echo deploy-fail"}},
			Verify:   []runbook.Step{{Name: "v1", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r1", Run: "echo rollback"}},
		}}},
	}, nil)
	if err := eng.Execute(context.Background(), p.ID); err == nil {
		t.Fatal("expected deploy and auto rollback failure")
	}
	if got, _ := ps.Get(context.Background(), p.ID); got.Status != plan.StatusFailed {
		t.Fatalf("setup status = %s, want failed", got.Status)
	}
	for i := 0; i < 2; i++ {
		if err := eng.Dispose(context.Background(), p.ID, "rollback"); err == nil {
			t.Fatalf("dispose rollback attempt %d should fail on rollback recipe failure", i+1)
		}
	}
	rows, err := eng.db.Query(`
SELECT id, status, finished_at FROM plan_runs
WHERE plan_id = ? AND phase = 'dispose_rollback'
ORDER BY started_at ASC, id ASC`, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	count := 0
	for rows.Next() {
		var id, status, finished string
		if err := rows.Scan(&id, &status, &finished); err != nil {
			t.Fatal(err)
		}
		if seen[id] {
			t.Fatalf("dispose rollback reused run id %q", id)
		}
		seen[id] = true
		count++
		if status != string(plan.StatusFailed) || finished == "" {
			t.Fatalf("dispose run %s not terminally failed: status=%s finished=%q", id, status, finished)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("dispose rollback run count = %d, want 2 distinct runs", count)
	}
}

func TestEngine_DisposeRollbackReportsOlderRunIrreversible(t *testing.T) {
	var pcCalls atomic.Int32
	var mu sync.Mutex
	rollbackServers := map[string]bool{}
	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, server, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		}
		switch cmd {
		case "pc":
			if pcCalls.Add(1) == 1 {
				return channel.ExecResult{ExitCode: 0}, nil
			}
			return channel.ExecResult{ExitCode: 1}, nil
		case "fail-gz3":
			return channel.ExecResult{ExitCode: 1}, nil
		}
		if strings.Contains(cmd, "echo rollback") {
			mu.Lock()
			rollbackServers[server] = true
			mu.Unlock()
		}
		return channel.ExecResult{ExitCode: 0, Output: "ok"}, nil
	}, PassThroughVerifier{})

	p := makeApprovedPlan(t, ps, "plan-dispose-older-irrev", []plan.Wave{
		{Index: 0, Name: "前置", Targets: []plan.TargetSnapshot{{
			Server: "gz-2", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d2", Run: "deploy-gz2"}},
			Verify:   []runbook.Step{{Name: "v2", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r2", Run: "echo rollback"}},
		}}},
		{Index: 1, Name: "不可逆灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Precheck: []runbook.Step{{Name: "pc", Run: "pc"}},
			Deploy:   []runbook.Step{{Name: "migrate", Run: "migrate-schema", Irreversible: true}},
			Verify:   []runbook.Step{{Name: "v1", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r1", Run: "echo rollback"}},
		}}},
		{Index: 2, Name: "后续失败", Targets: []plan.TargetSnapshot{{
			Server: "gz-3", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d3", Run: "fail-gz3"}},
			Verify:   []runbook.Step{{Name: "v3", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r3", Run: "echo rollback"}},
		}}},
	}, []plan.Irreversible{{Step: "migrate", Server: "gz-1", FailureHandling: "人工恢复灰度数据库"}})

	// 第一次 run 进入 gz-1 不可逆步骤，随后 gz-3 失败 -> halted。
	if err := eng.Execute(context.Background(), p.ID); err == nil {
		t.Fatal("expected first run failure after irreversible step")
	}
	if got, _ := ps.Get(context.Background(), p.ID); got.Status != plan.StatusHalted {
		t.Fatalf("first run status = %s, want halted", got.Status)
	}
	// continue 创建最新一次 run：gz-2 已部署，但 gz-1 在 precheck 失败，未再次触达不可逆步骤。
	if err := eng.Dispose(context.Background(), p.ID, "continue"); err == nil {
		t.Fatal("expected continue run precheck failure")
	}
	if got, _ := ps.Get(context.Background(), p.ID); got.Status != plan.StatusHalted {
		t.Fatalf("second run status = %s, want halted", got.Status)
	}

	err := eng.Dispose(context.Background(), p.ID, "rollback")
	if err == nil || !strings.Contains(err.Error(), "人工恢复灰度数据库") {
		t.Fatalf("dispose rollback must report older-run irreversible step with manual note, got %v", err)
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusFailed {
		t.Fatalf("status = %s, want failed (never silently resolved) while older irreversible step exists", got.Status)
	}
	mu.Lock()
	gz1RolledBack := rollbackServers["gz-1"]
	mu.Unlock()
	if gz1RolledBack {
		t.Fatal("gz-1 entered an irreversible step in an older run and must never be auto-rolled back")
	}
}

func TestEngine_StartupRecoveryRelaunchesRetainedApprovedPlan(t *testing.T) {
	eng, ps, invMgr, cp := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		if strings.Contains(cmd, "---VERSION---") {
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		}
		return channel.ExecResult{ExitCode: 0, Output: "ok"}, nil
	}, PassThroughVerifier{})
	p := makeApprovedPlan(t, ps, "plan-retained-relaunch", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "d", Run: "echo deploy"}},
			Verify:   []runbook.Step{{Name: "v", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
		}}},
	}, nil)

	// 模拟协调端在批准后、执行认领前重启：新引擎实例共享 DB 与依赖。
	eng2 := NewEngine(eng.db, ps, invMgr, cp, eng.prober, eng.obs, PassThroughVerifier{}, redact.NewScrubber(), NewEventBus(), Config{
		StepDefaultTimeout:   2 * time.Second,
		MinWatchdogThreshold: 1 * time.Second,
		RollbackTimeout:      2 * time.Second,
	})
	recovered, err := eng2.RecoverOnStartup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(recovered) != 0 {
		t.Fatalf("pre-claim approved plan must not be halted by recovery, got %v", recovered)
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusApproved {
		t.Fatalf("status after startup recovery = %s, want approved retained", got.Status)
	}

	relaunched, err := eng2.LaunchRetainedApprovedPlans(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(relaunched) != 1 || relaunched[0] != p.ID {
		t.Fatalf("relaunched ids = %v, want [%s]", relaunched, p.ID)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		got, _ = ps.Get(context.Background(), p.ID)
		if got != nil && got.Status == plan.StatusSucceeded {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("retained approved plan was not executed after startup: status=%v", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
	var locks int
	if err := eng2.db.QueryRow(`SELECT COUNT(1) FROM project_locks WHERE project = ?`, p.Project).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 0 {
		t.Fatalf("retained approved plan left %d project lock(s)", locks)
	}
}

func TestEngine_RecordStartupFailureDoesNotRetainDeterministicKeywordErrors(t *testing.T) {
	eng, ps, _, _ := setupTestEnv(t, nil, PassThroughVerifier{})
	p := makeApprovedPlan(t, ps, "plan-startup-keyword", []plan.Wave{{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
		Server: "gz-1", OS: "linux", Dir: "/srv/portal",
		Deploy:   []runbook.Step{{Name: "d", Run: "echo d"}},
		Verify:   []runbook.Step{{Name: "v", Run: "echo v"}},
		Rollback: []runbook.Step{{Name: "r", Run: "echo r"}},
	}}}}, nil)
	// 旧实现按 timeout/temporary/unavailable 子串误判为可重试；收窄后必须确定性失败化。
	cause := errors.New("manifest validation failed: timeout field temporary unavailable")
	if err := eng.RecordStartupFailure(context.Background(), p.ID, cause); err != nil {
		t.Fatal(err)
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusFailed {
		t.Fatalf("deterministic keyword error status = %s, want failed", got.Status)
	}
	var locks int
	if err := eng.db.QueryRow(`SELECT COUNT(1) FROM project_locks WHERE project = ?`, p.Project).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 0 {
		t.Fatalf("deterministic keyword error left %d lock(s)", locks)
	}
}

func TestEngine_DisposeRechecksPlanStateAfterAcquiringLease(t *testing.T) {
	cases := []struct {
		name         string
		newStatus    plan.PlanStatus
		resolution   string
		wantCodeCall int32
	}{
		{name: "manual resolve before lease", newStatus: plan.StatusResolved, resolution: "人工确认已上线", wantCodeCall: 0},
		{name: "continue already succeeded before lease", newStatus: plan.StatusSucceeded, wantCodeCall: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var rollbackCalls atomic.Int32
			eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
				switch {
				case strings.Contains(cmd, "---VERSION---"):
					return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
				case cmd == "echo deploy-fail":
					return channel.ExecResult{ExitCode: 1}, nil
				case strings.Contains(cmd, "echo rollback"):
					rollbackCalls.Add(1)
					return channel.ExecResult{ExitCode: 1}, nil
				default:
					return channel.ExecResult{ExitCode: 0, Output: "ok"}, nil
				}
			}, PassThroughVerifier{})
			p := makeApprovedPlan(t, ps, "plan-dispose-state-recheck-"+string(tc.newStatus), []plan.Wave{
				{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
					Server: "gz-1", OS: "linux", Dir: "/srv/portal",
					Deploy:   []runbook.Step{{Name: "fail", Run: "echo deploy-fail"}},
					Verify:   []runbook.Step{{Name: "v", Run: "echo verify"}},
					Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
				}}},
			}, nil)
			if err := eng.Execute(context.Background(), p.ID); err == nil {
				t.Fatal("expected setup deploy+rollback failure")
			}
			got, _ := ps.Get(context.Background(), p.ID)
			if got.Status != plan.StatusFailed {
				t.Fatalf("setup status = %s, want failed", got.Status)
			}
			if rollbackCalls.Load() != 1 {
				t.Fatalf("setup rollback calls = %d, want 1", rollbackCalls.Load())
			}

			// 用另一连接持有写事务，拉宽 Dispose 首次读取与拿到租约之间的时序窗口；
			// 期间计划状态被外部改为 resolved/succeeded。
			var seq int
			var dbName, dbPath string
			if err := eng.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &dbName, &dbPath); err != nil {
				t.Fatal(err)
			}
			lockDB, err := store.Open(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer lockDB.Close()
			tx, err := lockDB.BeginTx(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Format(time.RFC3339Nano)
			if _, err := tx.ExecContext(context.Background(), `UPDATE plans SET updated_at = ? WHERE id = ?`, now, p.ID); err != nil {
				_ = tx.Rollback()
				t.Fatal(err)
			}
			disposeDone := make(chan error, 1)
			go func() { disposeDone <- eng.Dispose(context.Background(), p.ID, "rollback") }()
			deadline := time.Now().Add(3 * time.Second)
			for !eng.ActiveProjects()[p.Project] {
				if time.Now().After(deadline) {
					_ = tx.Rollback()
					t.Fatal("Dispose did not reach lease acquisition / active registration")
				}
				time.Sleep(5 * time.Millisecond)
			}
			res, err := tx.ExecContext(context.Background(),
				`UPDATE plans SET status = ?, resolution_note = ?, updated_at = ? WHERE id = ? AND status = ?`,
				string(tc.newStatus), tc.resolution, now, p.ID, string(plan.StatusFailed))
			if err != nil {
				_ = tx.Rollback()
				t.Fatal(err)
			}
			if n, _ := res.RowsAffected(); n != 1 {
				_ = tx.Rollback()
				t.Fatalf("state change update affected %d rows, want 1", n)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := <-disposeDone; err == nil || !errors.Is(err, plan.ErrInvalidState) {
				t.Fatalf("Dispose after state change = %v, want ErrInvalidState", err)
			}
			if got := rollbackCalls.Load(); got != 1+tc.wantCodeCall {
				t.Fatalf("rollback command count after stale Dispose = %d, want %d (must not run rollback)", got, 1+tc.wantCodeCall)
			}
			got, _ = ps.Get(context.Background(), p.ID)
			if got.Status != tc.newStatus {
				t.Fatalf("plan status = %s, want %s", got.Status, tc.newStatus)
			}
			if len(eng.ActiveProjects()) != 0 {
				t.Fatalf("rejected Dispose left activeProjects=%v", eng.ActiveProjects())
			}
			var locks int
			if err := eng.db.QueryRow(`SELECT COUNT(1) FROM project_locks WHERE project = ?`, p.Project).Scan(&locks); err != nil {
				t.Fatal(err)
			}
			if locks != 0 {
				t.Fatalf("rejected Dispose left %d lock(s)", locks)
			}
		})
	}
}

func TestEngine_ShutdownWaitsForDisposeRollback(t *testing.T) {
	var blockDispose atomic.Bool
	rollbackStarted := make(chan struct{})
	releaseRollback := make(chan struct{})
	var once sync.Once
	eng, ps, _, _ := setupTestEnv(t, func(_ context.Context, _, cmd string) (channel.ExecResult, error) {
		switch {
		case strings.Contains(cmd, "---VERSION---"):
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		case cmd == "echo deploy-fail":
			return channel.ExecResult{ExitCode: 1}, nil
		case strings.Contains(cmd, "echo rollback"):
			if blockDispose.Load() {
				once.Do(func() { close(rollbackStarted) })
				<-releaseRollback
			}
			return channel.ExecResult{ExitCode: 0, Output: "rollback ok"}, nil
		default:
			return channel.ExecResult{ExitCode: 0, Output: "ok"}, nil
		}
	}, PassThroughVerifier{})
	p := makeApprovedPlan(t, ps, "plan-dispose-shutdown-wait", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "fail", Run: "echo deploy-fail"}},
			Verify:   []runbook.Step{{Name: "v", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
		}}},
	}, nil)
	if err := eng.Execute(context.Background(), p.ID); err == nil {
		t.Fatal("expected setup deploy failure")
	}
	blockDispose.Store(true)
	disposeDone := make(chan error, 1)
	go func() { disposeDone <- eng.Dispose(context.Background(), p.ID, "rollback") }()
	select {
	case <-rollbackStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("Dispose rollback did not start")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	shutdownDone := make(chan error, 1)
	go func() { shutdownDone <- eng.Shutdown(shutdownCtx) }()
	select {
	case err := <-shutdownDone:
		t.Fatalf("Shutdown returned before Dispose rollback finished: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(releaseRollback)
	if err := <-disposeDone; err != nil {
		t.Fatalf("Dispose rollback failed: %v", err)
	}
	select {
	case err := <-shutdownDone:
		if err != nil {
			t.Fatalf("Shutdown error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Shutdown did not return after Dispose rollback finished")
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusResolved {
		t.Fatalf("plan status after Dispose completion = %s, want resolved", got.Status)
	}
	var runStatus, finished string
	if err := eng.db.QueryRow(`SELECT status, finished_at FROM plan_runs WHERE plan_id = ? AND phase = 'dispose_rollback'`, p.ID).Scan(&runStatus, &finished); err != nil {
		t.Fatal(err)
	}
	if runStatus != string(plan.StatusResolved) || finished == "" {
		t.Fatalf("dispose run not finalized: status=%s finished=%q", runStatus, finished)
	}
	var locks int
	if err := eng.db.QueryRow(`SELECT COUNT(1) FROM project_locks`).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 0 || len(eng.ActiveProjects()) != 0 {
		t.Fatalf("Dispose after Shutdown leaked state: locks=%d active=%v", locks, eng.ActiveProjects())
	}
}

func TestEngine_ShutdownTimeoutCancelsDisposeRollbackWithTerminalState(t *testing.T) {
	var blockDispose atomic.Bool
	rollbackStarted := make(chan struct{})
	var once sync.Once
	eng, ps, _, _ := setupTestEnv(t, func(ctx context.Context, _, cmd string) (channel.ExecResult, error) {
		switch {
		case strings.Contains(cmd, "---VERSION---"):
			return channel.ExecResult{Output: probeHealthyOut("v1.2.2"), ExitCode: 0}, nil
		case cmd == "echo deploy-fail":
			return channel.ExecResult{ExitCode: 1}, nil
		case strings.Contains(cmd, "echo rollback"):
			if blockDispose.Load() {
				once.Do(func() { close(rollbackStarted) })
				<-ctx.Done()
				return channel.ExecResult{ExitCode: -1, TimedOut: true}, ctx.Err()
			}
			return channel.ExecResult{ExitCode: 0, Output: "rollback ok"}, nil
		default:
			return channel.ExecResult{ExitCode: 0, Output: "ok"}, nil
		}
	}, PassThroughVerifier{})
	p := makeApprovedPlan(t, ps, "plan-dispose-shutdown-cancel", []plan.Wave{
		{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "fail", Run: "echo deploy-fail"}},
			Verify:   []runbook.Step{{Name: "v", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "r", Run: "echo rollback"}},
		}}},
	}, nil)
	if err := eng.Execute(context.Background(), p.ID); err == nil {
		t.Fatal("expected setup deploy failure")
	}
	blockDispose.Store(true)
	disposeDone := make(chan error, 1)
	go func() { disposeDone <- eng.Dispose(context.Background(), p.ID, "rollback") }()
	select {
	case <-rollbackStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("Dispose rollback did not start")
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := eng.Shutdown(shutdownCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown error = %v, want DeadlineExceeded", err)
	}
	select {
	case err := <-disposeDone:
		if err == nil {
			t.Fatal("canceled Dispose rollback should return an error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Dispose rollback did not stop after shutdown timeout cancellation")
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusFailed {
		t.Fatalf("canceled Dispose plan status = %s, want failed terminal state", got.Status)
	}
	var runStatus, finished string
	if err := eng.db.QueryRow(`SELECT status, finished_at FROM plan_runs WHERE plan_id = ? AND phase = 'dispose_rollback'`, p.ID).Scan(&runStatus, &finished); err != nil {
		t.Fatal(err)
	}
	if runStatus != string(plan.StatusFailed) || finished == "" {
		t.Fatalf("canceled dispose run not finalized: status=%s finished=%q", runStatus, finished)
	}
	var locks int
	if err := eng.db.QueryRow(`SELECT COUNT(1) FROM project_locks`).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 0 || len(eng.ActiveProjects()) != 0 {
		t.Fatalf("canceled Dispose left state: locks=%d active=%v", locks, eng.ActiveProjects())
	}
}
