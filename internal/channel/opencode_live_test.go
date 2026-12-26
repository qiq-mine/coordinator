package channel

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/redact"
)

func TestOpencodeChannel_LiveV267(t *testing.T) {
	bin := findOpencodeBin()
	if bin == "" {
		t.Skip("real opencode binary not found; set OPENCODE_BIN to run the live contract test")
	}
	verOut, err := exec.Command(bin, "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("opencode --version: %v (%s)", err, verOut)
	}
	if !strings.Contains(string(verOut), TargetOpencodeVersion) {
		t.Fatalf("live opencode version %q does not match locked %s", strings.TrimSpace(string(verOut)), TargetOpencodeVersion)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	work := t.TempDir()
	pass := "live-oc-pass"
	cmd := exec.Command(bin, "serve", "--hostname", "127.0.0.1", "--port", fmt.Sprintf("%d", port))
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "OPENCODE_SERVER_PASSWORD="+pass)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	deadline := time.Now().Add(15 * time.Second)
	for {
		req, _ := http.NewRequest(http.MethodGet, base+"/api/info", nil)
		req.SetBasicAuth("opencode", pass)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for real opencode serve")
		}
		time.Sleep(100 * time.Millisecond)
	}

	ch := NewOpencodeChannel(inventory.Server{
		Name:   "live-1",
		OS:     "linux",
		Access: inventory.AccessSpec{Type: "opencode", URL: base, Credential: "env:OC"},
	}, pass, &http.Client{}, redact.NewScrubber())

	res, err := ch.Exec(context.Background(), "echo live-ok", 10*time.Second)
	if err != nil {
		t.Fatalf("live Exec: %v", err)
	}
	if res.ExitCode != 0 || !strings.Contains(res.Output, "live-ok") {
		t.Fatalf("unexpected live result: %+v", res)
	}

	marker := filepath.Join(work, "should-not-exist")
	res, err = ch.Exec(context.Background(), "sleep 3; echo leaked > "+marker, 400*time.Millisecond)
	if err == nil || !res.TimedOut {
		t.Fatalf("expected live timeout, got res=%+v err=%v", res, err)
	}
	time.Sleep(3500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("remote sleep continued after timeout; shell was not killed")
	}
}

func TestOpencodeInvestigator_LiveV267Paths(t *testing.T) {
	bin := findOpencodeBin()
	if bin == "" {
		t.Skip("real opencode binary not found; set OPENCODE_BIN to run the live contract test")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	work := t.TempDir()
	pass := "live-oc-pass"
	cmd := exec.Command(bin, "serve", "--hostname", "127.0.0.1", "--port", fmt.Sprintf("%d", port))
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "OPENCODE_SERVER_PASSWORD="+pass)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	deadline := time.Now().Add(15 * time.Second)
	for {
		req, _ := http.NewRequest(http.MethodGet, base+"/api/info", nil)
		req.SetBasicAuth("opencode", pass)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for real opencode serve")
		}
		time.Sleep(100 * time.Millisecond)
	}

	inv, err := NewOpencodeInvestigator(inventory.Server{
		Name: "live-1",
		OS:   "linux",
		Access: inventory.AccessSpec{
			Type:            "opencode",
			URL:             base,
			Credential:      "env:OC",
			ReadOnlyAccount: true,
		},
	}, pass, &http.Client{}, redact.NewScrubber())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err = inv.Investigate(ctx, "只读查看当前目录")
	if err == nil {
		t.Fatal("live investigate without a model should not report success")
	}
	if !strings.Contains(err.Error(), "no assistant reply") && !strings.Contains(err.Error(), "context deadline exceeded") && !strings.Contains(err.Error(), "investigate wait") {
		t.Fatalf("unexpected live investigate error: %v", err)
	}
}

func findOpencodeBin() string {
	if p := strings.TrimSpace(os.Getenv("OPENCODE_BIN")); p != "" {
		return p
	}
	if p, err := exec.LookPath("opencode"); err == nil {
		return p
	}
	for _, p := range []string{"/tmp/opencode-v2.6.7/opencode"} {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}
