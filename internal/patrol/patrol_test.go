package patrol

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiq-mine/coordinator/internal/channel"
	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/observe"
	"github.com/qiq-mine/coordinator/internal/probe"
	"github.com/qiq-mine/coordinator/internal/redact"
	"github.com/qiq-mine/coordinator/internal/store"
	"github.com/qiq-mine/coordinator/internal/suggest"
	"gopkg.in/yaml.v3"
)

type fakeChannel struct {
	output string
	err    error
	calls  atomic.Int32
}

func (f *fakeChannel) Exec(context.Context, string, time.Duration) (channel.ExecResult, error) {
	f.calls.Add(1)
	if f.err != nil {
		return channel.ExecResult{ExitCode: -1}, f.err
	}
	return channel.ExecResult{Output: f.output, ExitCode: 0}, nil
}

type fakeChannelProvider struct {
	byServer map[string]*fakeChannel
}

func (p *fakeChannelProvider) ForServer(srv inventory.Server) (channel.Channel, error) {
	if ch, ok := p.byServer[srv.Name]; ok {
		return ch, nil
	}
	return &fakeChannel{output: healthyOutput("v1.0.0", 20, "v1.0.0")}, nil
}

func healthyOutput(version string, disk int, releases ...string) string {
	return "---VERSION---\n" + version + "\n" +
		"---DISK---\n" + itoa(disk) + "%\n" +
		"---SERVICE---\nactive\n" +
		"---HEALTH---\n200\n" +
		"---RELEASES---\n" + strings.Join(releases, "\n") + "\n"
}

func unhealthyOutput(version string, disk int, releases ...string) string {
	return "---VERSION---\n" + version + "\n" +
		"---DISK---\n" + itoa(disk) + "%\n" +
		"---SERVICE---\nfailed\n" +
		"---HEALTH---\n502\n" +
		"---RELEASES---\n" + strings.Join(releases, "\n") + "\n"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

func setupTestEnv(t *testing.T, inv *inventory.Inventory, provider *fakeChannelProvider) (*inventory.Manager, *probe.Prober, *observe.Store, *suggest.Store) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "patrol.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatalf("migrate db: %v", err)
	}

	repo := inventory.NewGitRepo(t.TempDir(), "", "main", "", nil)
	raw, err := yaml.Marshal(inv)
	if err != nil {
		t.Fatalf("marshal inv: %v", err)
	}
	if err := repo.WriteFile("inventory.yaml", raw); err != nil {
		t.Fatalf("write inventory.yaml: %v", err)
	}
	mgr := inventory.NewManager(repo)
	if _, err := mgr.Load(context.Background()); err != nil {
		t.Fatalf("load inventory: %v", err)
	}
	prober := probe.NewProber(provider, 5*time.Second)
	obs := observe.NewStore(db)
	sug := suggest.NewStore(db)
	return mgr, prober, obs, sug
}

func TestPatrol_SkipsRunningProjects(t *testing.T) {
	inv := &inventory.Inventory{
		Servers: []inventory.Server{
			{Name: "srv-1", Address: "10.0.0.1", OS: "linux", Access: inventory.AccessSpec{Type: "ssh", User: "deploy", Credential: "env:K"}, Tags: []string{"正式"}},
		},
		Projects: []inventory.Project{
			{Name: "portal", Type: "web", Repo: "r/portal", Branch: "main", Build: inventory.BuildSpec{Where: "ci", Artifact: "https://a/{{version}}"}, Verify: "smoke", HealthURL: "http://127.0.0.1:8080/healthz"},
			{Name: "api", Type: "service", Repo: "r/api", Branch: "main", Build: inventory.BuildSpec{Where: "ci", Artifact: "https://a/{{version}}"}, Verify: "smoke", HealthURL: "http://127.0.0.1:8081/healthz"},
		},
		Deployments: []inventory.Deployment{
			{Project: "portal", Server: "srv-1", Dir: "/srv/portal", Port: 8080, Service: "portal", KeepReleases: 3},
			{Project: "api", Server: "srv-1", Dir: "/srv/api", Port: 8081, Service: "api", KeepReleases: 3},
		},
	}

	ch := &fakeChannel{output: unhealthyOutput("v1.0.0", 95, "v1", "v2", "v3", "v4")}
	provider := &fakeChannelProvider{byServer: map[string]*fakeChannel{"srv-1": ch}}
	mgr, prober, obs, sug := setupTestEnv(t, inv, provider)

	p := New(Config{
		Interval: 30 * time.Minute,
		Inventory: mgr,
		Prober:    prober,
		Observe:   obs,
		Suggest:   sug,
		ActiveProjects: func() map[string]bool {
			return map[string]bool{"portal": true}
		},
	})

	sum, err := p.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	if sum.SkippedProjects != 1 {
		t.Fatalf("expected 1 skipped project, got %d", sum.SkippedProjects)
	}
	if sum.ProbedCells != 1 {
		t.Fatalf("expected 1 probed cell (api only), got %d", sum.ProbedCells)
	}

	latest, _ := obs.Latest(context.Background())
	if _, hasPortal := latest[inventory.CellKey{Project: "portal", Server: "srv-1"}]; hasPortal {
		t.Fatalf("expected no observation written for running project portal")
	}
	if _, hasAPI := latest[inventory.CellKey{Project: "api", Server: "srv-1"}]; !hasAPI {
		t.Fatalf("expected observation written for non-running project api")
	}

	list, _ := sug.List(context.Background(), suggest.StatusOpen, 50)
	for _, s := range list {
		if s.Project == "portal" {
			t.Fatalf("expected no suggestions for running project portal, got %+v", s)
		}
	}
}

func TestPatrol_DetectsIssues_ExcludesCanaryDrift_NeverDeletesReleases(t *testing.T) {
	inv := &inventory.Inventory{
		Servers: []inventory.Server{
			{Name: "canary-1", Address: "10.0.0.1", OS: "linux", Access: inventory.AccessSpec{Type: "ssh", User: "deploy", Credential: "env:K"}, Tags: []string{"灰度"}},
			{Name: "prod-1", Address: "10.0.0.2", OS: "linux", Access: inventory.AccessSpec{Type: "ssh", User: "deploy", Credential: "env:K"}, Tags: []string{"正式"}},
			{Name: "prod-2", Address: "10.0.0.3", OS: "linux", Access: inventory.AccessSpec{Type: "ssh", User: "deploy", Credential: "env:K"}, Tags: []string{"正式"}},
		},
		Projects: []inventory.Project{
			{Name: "portal", Type: "web", Repo: "r/portal", Branch: "main", Build: inventory.BuildSpec{Where: "ci", Artifact: "https://a/{{version}}"}, Verify: "smoke", HealthURL: "http://127.0.0.1:8080/healthz"},
		},
		Deployments: []inventory.Deployment{
			{Project: "portal", Server: "canary-1", Dir: "/srv/portal", Port: 8080, Service: "portal", KeepReleases: 2},
			{Project: "portal", Server: "prod-1", Dir: "/srv/portal", Port: 8080, Service: "portal", KeepReleases: 2},
			{Project: "portal", Server: "prod-2", Dir: "/srv/portal", Port: 8080, Service: "portal", KeepReleases: 2},
		},
	}

	canaryCh := &fakeChannel{output: healthyOutput("v2.0.0", 30, "v1.0.0", "v2.0.0")}
	prod1Ch := &fakeChannel{output: healthyOutput("v1.0.0", 92, "v0.8.0", "v0.9.0", "v1.0.0")}
	prod2Ch := &fakeChannel{output: unhealthyOutput("v1.0.0", 40, "v1.0.0")}
	provider := &fakeChannelProvider{
		byServer: map[string]*fakeChannel{
			"canary-1": canaryCh,
			"prod-1":   prod1Ch,
			"prod-2":   prod2Ch,
		},
	}
	mgr, prober, obs, sug := setupTestEnv(t, inv, provider)

	var enrichedServers []string
	p := New(Config{
		Interval:  30 * time.Minute,
		Inventory: mgr,
		Prober:    prober,
		Observe:   obs,
		Suggest:   sug,
		Scrubber:  redact.NewScrubber(),
		Enrich: func(_ context.Context, cell inventory.CellView, _ probe.CellReport) []string {
			enrichedServers = append(enrichedServers, cell.Key.Server)
			return []string{"systemctl: active=failed, secret=sk-1234567890abcdef"}
		},
	})

	_, err := p.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce: %v", err)
	}

	// 灰度机器版本不同不应触发 version_drift（两台正式机都是 v1.0.0）
	list, _ := sug.List(context.Background(), suggest.StatusOpen, 50)
	kinds := map[string]bool{}
	for _, s := range list {
		kinds[s.Kind+":"+s.Server] = true
		if s.Kind == suggest.KindUnhealthy && s.Server == "prod-2" {
			joined := strings.Join(s.Evidence, "\n")
			if strings.Contains(joined, "sk-1234567890abcdef") {
				t.Fatalf("expected scrubbed evidence, got %q", joined)
			}
			if !strings.Contains(joined, "[REDACTED]") {
				t.Fatalf("expected [REDACTED] in evidence, got %q", joined)
			}
		}
	}
	if !kinds[suggest.KindDiskHigh+":prod-1"] {
		t.Fatalf("expected disk_high on prod-1, got %v", kinds)
	}
	if !kinds[suggest.KindOldReleases+":prod-1"] {
		t.Fatalf("expected old_releases on prod-1, got %v", kinds)
	}
	if !kinds[suggest.KindUnhealthy+":prod-2"] {
		t.Fatalf("expected unhealthy on prod-2, got %v", kinds)
	}
	if kinds[suggest.KindVersionDrift+":"] {
		t.Fatalf("expected NO version_drift when only canary differs, got %v", kinds)
	}
	if !slices.Equal(enrichedServers, []string{"prod-2"}) {
		t.Fatalf("expected Enrich called only for unhealthy prod-2, got %v", enrichedServers)
	}

	// 确认只做了探测（每台 1 次 Exec），没有执行任何删除命令
	if prod1Ch.calls.Load() != 1 || canaryCh.calls.Load() != 1 || prod2Ch.calls.Load() != 1 {
		t.Fatalf("expected exactly 1 read-only probe per server")
	}
}

func TestPatrol_DetectsProdVersionDrift(t *testing.T) {
	inv := &inventory.Inventory{
		Servers: []inventory.Server{
			{Name: "prod-1", Address: "10.0.0.2", OS: "linux", Access: inventory.AccessSpec{Type: "ssh", User: "deploy", Credential: "env:K"}, Tags: []string{"正式"}},
			{Name: "prod-2", Address: "10.0.0.3", OS: "linux", Access: inventory.AccessSpec{Type: "ssh", User: "deploy", Credential: "env:K"}, Tags: []string{"正式"}},
		},
		Projects: []inventory.Project{
			{Name: "portal", Type: "web", Repo: "r/portal", Branch: "main", Build: inventory.BuildSpec{Where: "ci", Artifact: "https://a/{{version}}"}, Verify: "smoke", HealthURL: "http://127.0.0.1:8080/healthz"},
		},
		Deployments: []inventory.Deployment{
			{Project: "portal", Server: "prod-1", Dir: "/srv/portal", Port: 8080, Service: "portal", KeepReleases: 3},
			{Project: "portal", Server: "prod-2", Dir: "/srv/portal", Port: 8080, Service: "portal", KeepReleases: 3},
		},
	}

	provider := &fakeChannelProvider{
		byServer: map[string]*fakeChannel{
			"prod-1": {output: healthyOutput("v1.0.0", 20, "v1.0.0")},
			"prod-2": {output: healthyOutput("v1.1.0", 20, "v1.1.0")},
		},
	}
	mgr, prober, obs, sug := setupTestEnv(t, inv, provider)
	p := New(Config{Inventory: mgr, Prober: prober, Observe: obs, Suggest: sug})

	if _, err := p.RunOnce(context.Background()); err != nil {
		t.Fatalf("RunOnce: %v", err)
	}
	list, _ := sug.List(context.Background(), suggest.StatusOpen, 10)
	if len(list) != 1 || list[0].Kind != suggest.KindVersionDrift {
		t.Fatalf("expected 1 version_drift suggestion, got %+v", list)
	}
}
