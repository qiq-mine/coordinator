package probe

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/qiq-mine/coordinator/internal/channel"
	"github.com/qiq-mine/coordinator/internal/inventory"
)

type fakeChannel struct {
	out string
	err error
}

func (f fakeChannel) Exec(context.Context, string, time.Duration) (channel.ExecResult, error) {
	if f.err != nil {
		return channel.ExecResult{ExitCode: -1}, f.err
	}
	return channel.ExecResult{Output: f.out, ExitCode: 0}, nil
}

type fakeProvider struct{ ch channel.Channel }

func (f fakeProvider) ForServer(inventory.Server) (channel.Channel, error) { return f.ch, nil }

func TestProbeCell_HealthAndWeakFallback(t *testing.T) {
	t.Run("with healthUrl healthy", func(t *testing.T) {
		p := NewProber(fakeProvider{ch: fakeChannel{out: `---VERSION---
v1.2.3
---DISK---
92
---SERVICE---
active
---HEALTH---
200
---RELEASES---
v1.2.2
v1.2.3
v1.2.3.tar.gz.part
`}}, 5*time.Second)

		cell := inventory.CellView{
			Key:        inventory.CellKey{Project: "portal", Server: "gz-1"},
			Project:    inventory.Project{Name: "portal", HealthURL: "http://127.0.0.1:8080/healthz"},
			Server:     inventory.Server{Name: "gz-1", OS: "linux"},
			Deployment: inventory.Deployment{Project: "portal", Server: "gz-1", Dir: "/srv/portal", Port: 8080, Service: "portal"},
		}
		r := p.ProbeCell(context.Background(), cell)
		if r.Status != StatusHealthy || r.WeakVerify || r.Version != "v1.2.3" || r.DiskUsedPct != 92 {
			t.Fatalf("unexpected report: %+v", r)
		}
		if len(r.Releases) != 2 {
			t.Fatalf("expected 2 clean releases (excluding .part), got %v", r.Releases)
		}
	})

	t.Run("releases ignore artifact archives", func(t *testing.T) {
		p := NewProber(fakeProvider{ch: fakeChannel{out: `---VERSION---
v1.2.3
---DISK---
10
---SERVICE---
active
---HEALTH---
PORT_UP
---RELEASES---
v1.2.2
v1.2.3
v1.2.3.tar.gz
portal-v1.2.3.zip
`}}, 5*time.Second)
		cell := inventory.CellView{
			Key:        inventory.CellKey{Project: "portal", Server: "gz-1"},
			Project:    inventory.Project{Name: "portal"},
			Server:     inventory.Server{Name: "gz-1", OS: "linux"},
			Deployment: inventory.Deployment{Project: "portal", Server: "gz-1", Dir: "/srv/portal", Port: 8080},
		}
		r := p.ProbeCell(context.Background(), cell)
		if len(r.Releases) != 2 {
			t.Fatalf("expected only version directories, got %v", r.Releases)
		}
		script := buildProbeScript(cell)
		if !strings.Contains(script, "-type d") {
			t.Fatalf("linux releases listing must keep directories only, script:\n%s", script)
		}
	})

	t.Run("deployment healthUrl overrides project default", func(t *testing.T) {
		cell := inventory.CellView{
			Key:        inventory.CellKey{Project: "portal", Server: "gz-1"},
			Project:    inventory.Project{Name: "portal", HealthURL: "http://127.0.0.1:8080/healthz"},
			Server:     inventory.Server{Name: "gz-1", OS: "linux"},
			Deployment: inventory.Deployment{Project: "portal", Server: "gz-1", Dir: "/srv/portal", HealthURL: "http://127.0.0.1:18080/healthz"},
		}
		script := buildProbeScript(cell)
		if !strings.Contains(script, "http://127.0.0.1:18080/healthz") {
			t.Fatalf("expected deployment healthUrl in script:\n%s", script)
		}
		if strings.Contains(script, "http://127.0.0.1:8080/healthz") {
			t.Fatalf("project healthUrl should be overridden:\n%s", script)
		}
	})

	t.Run("without healthUrl sets WeakVerify", func(t *testing.T) {
		p := NewProber(fakeProvider{ch: fakeChannel{out: `---VERSION---
unknown
---DISK---
40
---SERVICE---
active
---HEALTH---
PORT_UP
---RELEASES---
`}}, 5*time.Second)

		cell := inventory.CellView{
			Key:        inventory.CellKey{Project: "worker", Server: "gz-2"},
			Project:    inventory.Project{Name: "worker"},
			Server:     inventory.Server{Name: "gz-2", OS: "linux"},
			Deployment: inventory.Deployment{Project: "worker", Server: "gz-2", Dir: "/srv/worker", Port: 9000, Service: "worker"},
		}
		r := p.ProbeCell(context.Background(), cell)
		if !r.WeakVerify || r.Status != StatusHealthy || r.Version != StatusUnknown {
			t.Fatalf("unexpected weak report: %+v", r)
		}
	})

	t.Run("linux curl status glued to RELEASES marker still healthy", func(t *testing.T) {
		p := NewProber(fakeProvider{ch: fakeChannel{out: "---VERSION---\nv1.2.3\n---DISK---\n40\n---SERVICE---\nactive\n---HEALTH---\n200---RELEASES---\nv1.2.2\nv1.2.3\n"}}, 5*time.Second)
		cell := inventory.CellView{
			Key:        inventory.CellKey{Project: "portal", Server: "gz-1"},
			Project:    inventory.Project{Name: "portal", HealthURL: "http://127.0.0.1:8080/healthz"},
			Server:     inventory.Server{Name: "gz-1", OS: "linux"},
			Deployment: inventory.Deployment{Project: "portal", Server: "gz-1", Dir: "/srv/portal", Port: 8080, Service: "portal"},
		}
		r := p.ProbeCell(context.Background(), cell)
		if r.Status != StatusHealthy || r.WeakVerify {
			t.Fatalf("glued curl output should still parse healthy, got %+v", r)
		}
		if len(r.Releases) != 2 {
			t.Fatalf("RELEASES section swallowed, got %v", r.Releases)
		}
	})

	t.Run("linux curl status glued and unhealthy", func(t *testing.T) {
		p := NewProber(fakeProvider{ch: fakeChannel{out: "---VERSION---\nv1.2.3\n---DISK---\n40\n---SERVICE---\nactive\n---HEALTH---\n503---RELEASES---\nv1.2.3\n"}}, 5*time.Second)
		cell := inventory.CellView{
			Key:        inventory.CellKey{Project: "portal", Server: "gz-1"},
			Project:    inventory.Project{Name: "portal", HealthURL: "http://127.0.0.1:8080/healthz"},
			Server:     inventory.Server{Name: "gz-1", OS: "linux"},
			Deployment: inventory.Deployment{Project: "portal", Server: "gz-1", Dir: "/srv/portal"},
		}
		r := p.ProbeCell(context.Background(), cell)
		if r.Status != StatusUnhealthy {
			t.Fatalf("expected unhealthy for 503, got %+v", r)
		}
		if len(r.Releases) != 1 || r.Releases[0] != "v1.2.3" {
			t.Fatalf("expected releases preserved, got %v", r.Releases)
		}
	})

	t.Run("linux probe script writes newline after http_code", func(t *testing.T) {
		cell := inventory.CellView{
			Project:    inventory.Project{Name: "portal", HealthURL: "http://127.0.0.1:8080/healthz"},
			Server:     inventory.Server{Name: "gz-1", OS: "linux"},
			Deployment: inventory.Deployment{Dir: "/srv/portal"},
		}
		script := buildProbeScript(cell)
		if !strings.Contains(script, `%{http_code}\n`) {
			t.Fatalf("linux health curl must emit trailing newline, script:\n%s", script)
		}
	})

	t.Run("linux probe script treats missing systemd as unknown", func(t *testing.T) {
		cell := inventory.CellView{
			Project:    inventory.Project{Name: "portal"},
			Server:     inventory.Server{Name: "gz-1", OS: "linux"},
			Deployment: inventory.Deployment{Dir: "/srv/portal", Service: "portal", Port: 8080},
		}
		script := buildProbeScript(cell)
		if !strings.Contains(script, "command -v systemctl") || !strings.Contains(script, "/run/systemd/system") {
			t.Fatalf("expected systemd presence guard, script:\n%s", script)
		}
		if strings.Contains(script, "echo inactive") {
			t.Fatalf("missing systemd must not hardcode inactive:\n%s", script)
		}
	})

	t.Run("unknown service without healthUrl is not forced unhealthy", func(t *testing.T) {
		p := NewProber(fakeProvider{ch: fakeChannel{out: `---VERSION---
v1.0.0
---DISK---
10
---SERVICE---
unknown
---HEALTH---
PORT_UP
---RELEASES---
v1.0.0
`}}, 5*time.Second)
		cell := inventory.CellView{
			Key:        inventory.CellKey{Project: "portal", Server: "gz-1"},
			Project:    inventory.Project{Name: "portal"},
			Server:     inventory.Server{Name: "gz-1", OS: "linux"},
			Deployment: inventory.Deployment{Project: "portal", Server: "gz-1", Dir: "/srv/portal", Port: 8080, Service: "portal"},
		}
		r := p.ProbeCell(context.Background(), cell)
		if r.ServiceStatus != "unknown" {
			t.Fatalf("service status = %q, want unknown", r.ServiceStatus)
		}
		if r.Status != StatusHealthy {
			t.Fatalf("PORT_UP with unknown service should stay healthy via weak verify, got %+v", r)
		}
	})

	t.Run("channel error marks unreachable", func(t *testing.T) {
		p := NewProber(fakeProvider{ch: fakeChannel{err: errors.New("dial timeout")}}, 5*time.Second)
		cell := inventory.CellView{
			Key:    inventory.CellKey{Project: "portal", Server: "gz-1"},
			Server: inventory.Server{Name: "gz-1", OS: "linux"},
		}
		r := p.ProbeCell(context.Background(), cell)
		if r.Status != StatusUnreachable {
			t.Fatalf("expected unreachable, got %s", r.Status)
		}
	})

	t.Run("malicious versionCmd blocked before exec", func(t *testing.T) {
		called := false
		p := NewProber(fakeProvider{ch: funcChannel(func(context.Context, string, time.Duration) (channel.ExecResult, error) {
			called = true
			return channel.ExecResult{ExitCode: 0}, nil
		})}, 5*time.Second)
		badCmds := []string{
			"cat VERSION; rm -rf /",
			"cat VERSION && whoami",
			"cat VERSION || id",
			"cat VERSION | sh",
			"echo $(id)",
			"echo `whoami`",
			"echo hi > /tmp/pwn",
			"cat VERSION\nwhoami",
			"cat VERSION)",
			"cat VERSION( )",
			"echo hi)",
			"echo hi(",
			"echo {id}",
			"echo }",
			"cat ${HOME}/.ssh/id_rsa",
			"cat VERSION && echo }",
			"rm -rf /",
		}
		for _, cmd := range badCmds {
			cell := inventory.CellView{
				Key:     inventory.CellKey{Project: "portal", Server: "gz-1"},
				Project: inventory.Project{Name: "portal", Probe: inventory.ProbeSpec{VersionCmd: cmd}},
				Server:  inventory.Server{Name: "gz-1", OS: "linux"},
			}
			r := p.ProbeCell(context.Background(), cell)
			if r.Status != StatusUnknown || r.Error == "" {
				t.Errorf("versionCmd %q: expected StatusUnknown with error, got %+v", cmd, r)
			}
			if called {
				t.Fatalf("versionCmd %q should not have executed channel.Exec", cmd)
			}
		}
	})
}

type funcChannel func(context.Context, string, time.Duration) (channel.ExecResult, error)

func (f funcChannel) Exec(ctx context.Context, cmd string, timeout time.Duration) (channel.ExecResult, error) {
	return f(ctx, cmd, timeout)
}
