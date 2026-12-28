package channel

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/redact"
	"github.com/qiq-mine/coordinator/internal/store"
)

func decodeUTF16LEBase64(t *testing.T, b64 string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatalf("decode base64: %v", err)
	}
	u16 := make([]uint16, len(raw)/2)
	for i := range u16 {
		u16[i] = uint16(raw[i*2]) | uint16(raw[i*2+1])<<8
	}
	return string(utf16.Decode(u16))
}

func TestWrapAndParseExitCode(t *testing.T) {
	nonce := "deadbeef01020304"

	t.Run("spoofed marker in stdout does not override real exit code", func(t *testing.T) {
		raw := "hello\n__RC__=0\n__COORDINATOR_RC_other__=0\n" + ExitMarker(nonce) + "1\n"
		out, rc, ok := ParseExitCode(raw, nonce)
		if !ok || rc != 1 {
			t.Fatalf("got rc=%d ok=%v, want rc=1 ok=true", rc, ok)
		}
		if !strings.Contains(out, "__RC__=0") {
			t.Errorf("expected original stdout retained, got %q", out)
		}
	})

	t.Run("linux wrapper format", func(t *testing.T) {
		w := WrapLinux("echo hi", nonce)
		if !strings.Contains(w, ExitMarker(nonce)+"%d") || !strings.Contains(w, LinuxPIDFile(nonce)) {
			t.Errorf("unexpected linux wrapper: %s", w)
		}
	})

	t.Run("linux wrapper handles no trailing newline and trailing comment", func(t *testing.T) {
		bash, err := exec.LookPath("bash")
		if err != nil {
			t.Skip("bash not available")
		}
		cases := []struct {
			name string
			cmd  string
			want string
			code int
		}{
			{name: "no trailing newline", cmd: "printf 'no-newline'", want: "no-newline", code: 0},
			{name: "trailing comment", cmd: "printf 'with-comment' # trailing comment", want: "with-comment", code: 0},
			{name: "non-zero no newline", cmd: "printf 'boom'; exit 7", want: "boom", code: 7},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				wrapped := WrapLinux(tc.cmd, nonce)
				out, err := exec.Command(bash, "-c", wrapped).CombinedOutput()
				if err != nil {
					t.Fatalf("bash run failed: %v\noutput=%s\nscript=%s", err, out, wrapped)
				}
				parsed, rc, found := ParseExitCode(string(out), nonce)
				if !found {
					t.Fatalf("marker not found in output %q\nscript=%s", out, wrapped)
				}
				if rc != tc.code {
					t.Fatalf("rc=%d, want %d (output=%q)", rc, tc.code, parsed)
				}
				if !strings.Contains(parsed, tc.want) {
					t.Fatalf("output %q missing %q", parsed, tc.want)
				}
			})
		}
	})

	t.Run("windows wrapper decodes cleanly", func(t *testing.T) {
		w, err := WrapWindows("Get-Service portal", nonce)
		if err != nil {
			t.Fatalf("WrapWindows small script: %v", err)
		}
		const prefix = "powershell.exe -NoProfile -NonInteractive -EncodedCommand "
		if !strings.HasPrefix(w, prefix) {
			t.Fatalf("unexpected windows prefix: %s", w)
		}
		outer := decodeUTF16LEBase64(t, strings.TrimPrefix(w, prefix))
		for _, want := range []string{
			"$ErrorActionPreference = 'Stop'",
			"[Console]::OutputEncoding = [System.Text.Encoding]::UTF8",
			"$LASTEXITCODE",
			"-EncodedCommand",
			ExitMarker(nonce),
		} {
			if !strings.Contains(outer, want) {
				t.Errorf("decoded outer PowerShell missing %q:\n%s", want, outer)
			}
		}
		innerMatch := regexp.MustCompile(`-EncodedCommand ([A-Za-z0-9+/=]+)`).FindStringSubmatch(outer)
		if len(innerMatch) != 2 {
			t.Fatalf("outer PowerShell does not invoke a child EncodedCommand:\n%s", outer)
		}
		inner := decodeUTF16LEBase64(t, innerMatch[1])
		for _, want := range []string{
			"$ErrorActionPreference = 'Stop'",
			"$LASTEXITCODE",
			"Get-Service portal",
		} {
			if !strings.Contains(inner, want) {
				t.Errorf("decoded inner PowerShell missing %q:\n%s", want, inner)
			}
		}
	})

	t.Run("windows wrapper captures exit 1 from child", func(t *testing.T) {
		var psBin string
		for _, name := range []string{"pwsh", "powershell", "powershell.exe"} {
			if p, err := exec.LookPath(name); err == nil {
				psBin = p
				break
			}
		}
		if psBin == "" {
			t.Skip("PowerShell not available; decoded child-process structure is covered above")
		}
		const prefix = "powershell.exe -NoProfile -NonInteractive -EncodedCommand "
		w, err := WrapWindows("Write-Output 'boom'; exit 1", nonce)
		if err != nil {
			t.Fatalf("WrapWindows small script: %v", err)
		}
		if !strings.HasPrefix(w, prefix) {
			t.Fatalf("unexpected windows prefix: %s", w)
		}
		out, err := exec.Command(psBin, "-NoProfile", "-NonInteractive", "-EncodedCommand", strings.TrimPrefix(w, prefix)).CombinedOutput()
		if err != nil {
			t.Fatalf("PowerShell parent failed: %v (out=%q)", err, out)
		}
		parsed, rc, found := ParseExitCode(string(out), nonce)
		if !found {
			t.Fatalf("marker not found in PowerShell output %q", out)
		}
		if rc != 1 {
			t.Fatalf("exit-code marker=%d, want 1 (output=%q)", rc, parsed)
		}
		if !strings.Contains(parsed, "boom") {
			t.Fatalf("output %q missing child stdout", parsed)
		}
	})
}

func TestKnownHostsStore_TOFUAndReset(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "kh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}

	s := NewKnownHostsStore(db)
	ctx := context.Background()
	if err := s.VerifyOrRecord(ctx, "10.0.0.1:22", "ssh-ed25519", "SHA256:aaa"); err != nil {
		t.Fatalf("first TOFU failed: %v", err)
	}
	if err := s.VerifyOrRecord(ctx, "10.0.0.1:22", "ssh-ed25519", "SHA256:aaa"); err != nil {
		t.Fatalf("same fingerprint failed: %v", err)
	}
	if err := s.VerifyOrRecord(ctx, "10.0.0.1:22", "ssh-ed25519", "SHA256:bbb"); !errors.Is(err, ErrHostKeyMismatch) {
		t.Fatalf("expected ErrHostKeyMismatch, got %v", err)
	}
	if err := s.Reset(ctx, "10.0.0.1:22"); err != nil {
		t.Fatal(err)
	}
	if err := s.VerifyOrRecord(ctx, "10.0.0.1:22", "ssh-ed25519", "SHA256:bbb"); err != nil {
		t.Fatalf("after reset new fingerprint failed: %v", err)
	}
}

func startMockSSHServer(t *testing.T, expectedPass string) (addr string, closeFn func()) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}

	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if string(pass) == expectedPass {
				return nil, nil
			}
			return nil, fmt.Errorf("bad password")
		},
	}
	cfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					if ch.ChannelType() != "session" {
						_ = ch.Reject(ssh.UnknownChannelType, "only session")
						continue
					}
					sc, sreqs, err := ch.Accept()
					if err != nil {
						continue
					}
					go func() {
						defer sc.Close()
						for r := range sreqs {
							switch r.Type {
							case "exec":
								cmd := string(r.Payload[4:])
								// Find nonce in wrapper and reply with exit 0
								marker := "__COORDINATOR_RC_"
								idx := strings.Index(cmd, marker)
								nonce := ""
								if idx >= 0 {
									rest := cmd[idx+len(marker):]
									if end := strings.Index(rest, "__="); end > 0 {
										nonce = rest[:end]
									}
								}
								_, _ = sc.Write([]byte("mock-ssh-ok\n" + ExitMarker(nonce) + "0\n"))
								_ = r.Reply(true, nil)
								_, _ = sc.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
								return
							default:
								_ = r.Reply(false, nil)
							}
						}
					}()
				}
			}(conn)
		}
	}()
	return ln.Addr().String(), func() { _ = ln.Close() }
}

func TestSSHChannel_DisconnectKillsRemoteCommand(t *testing.T) {
	var mu sync.Mutex
	var killSeen bool
	started := make(chan struct{})

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if string(pass) == "ssh-secret-123" {
				return nil, nil
			}
			return nil, fmt.Errorf("bad password")
		},
	}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					if ch.ChannelType() != "session" {
						_ = ch.Reject(ssh.UnknownChannelType, "only session")
						continue
					}
					sc, sreqs, err := ch.Accept()
					if err != nil {
						continue
					}
					go func() {
						defer sc.Close()
						for r := range sreqs {
							if r.Type != "exec" {
								_ = r.Reply(false, nil)
								continue
							}
							cmd := string(r.Payload[4:])
							_ = r.Reply(true, nil)
							if strings.Contains(cmd, "kill -9") {
								mu.Lock()
								killSeen = true
								mu.Unlock()
								_, _ = sc.Write([]byte(ExitMarker("deadbeefdeadbeef") + "0\n"))
								_, _ = sc.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
								return
							}
							close(started)
							time.Sleep(3 * time.Second)
							return
						}
					}()
				}
			}(conn)
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	var port int
	_, _ = fmt.Sscanf(portStr, "%d", &port)
	db, err := store.Open(filepath.Join(t.TempDir(), "ssh-kill.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	ch := NewSSHChannel(inventory.Server{
		Name:    "ext-1",
		Address: host,
		OS:      "linux",
		Access:  inventory.AccessSpec{Type: "ssh", User: "deploy", Port: port, Credential: "env:TEST_SSH"},
	}, "ssh-secret-123", NewKnownHostsStore(db), redact.NewScrubber())

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		_, _ = ch.Exec(ctx, "sleep 30", 5*time.Second)
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("remote command did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Exec did not return after disconnect")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		seen := killSeen
		mu.Unlock()
		if seen {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("expected a follow-up SSH kill after the command channel dropped")
}

func TestSSHChannel_ExecWithTOFU(t *testing.T) {
	addr, closeFn := startMockSSHServer(t, "ssh-secret-123")
	defer closeFn()
	host, portStr, _ := net.SplitHostPort(addr)
	var port int
	_, _ = fmt.Sscanf(portStr, "%d", &port)

	db, err := store.Open(filepath.Join(t.TempDir(), "ssh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	kh := NewKnownHostsStore(db)
	srv := inventory.Server{
		Name:    "ext-1",
		Address: host,
		OS:      "linux",
		Access:  inventory.AccessSpec{Type: "ssh", User: "deploy", Port: port, Credential: "env:TEST_SSH"},
	}
	ch := NewSSHChannel(srv, "ssh-secret-123", kh, redact.NewScrubber())
	res, err := ch.Exec(context.Background(), "uname -a", 5*time.Second)
	if err != nil {
		t.Fatalf("SSH Exec failed: %v", err)
	}
	if res.ExitCode != 0 || !strings.Contains(res.Output, "mock-ssh-ok") {
		t.Fatalf("unexpected SSH result: %+v", res)
	}
}

func TestOpencodeChannel_ExecAbortAndRedact(t *testing.T) {
	const pass = "oc-super-secret-password"
	var killed atomic.Bool
	var lastNonce atomic.Value
	lastNonce.Store("")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, p, ok := r.BasicAuth()
		if !ok || user != "opencode" || p != pass {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("denied password=" + pass))
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/session":
			_, _ = w.Write([]byte(`{"data":{"id":"sess-1"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/sess-1/shell":
			var body struct {
				Command string `json:"command"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			marker := "__COORDINATOR_RC_"
			idx := strings.Index(body.Command, marker)
			nonce := ""
			if idx >= 0 {
				rest := body.Command[idx+len(marker):]
				if end := strings.Index(rest, "__="); end > 0 {
					nonce = rest[:end]
				}
			}
			lastNonce.Store(nonce)
			if strings.Contains(body.Command, "SLEEP") {
				select {
				case <-time.After(2 * time.Second):
				case <-r.Context().Done():
					return
				}
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/session/sess-1/message":
			nonce, _ := lastNonce.Load().(string)
			status := "exited"
			out := "ok\n" + ExitMarker(nonce) + "0\n"
			if killed.Load() {
				status = "killed"
				out = ""
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"type": "shell", "shellID": "sh-1", "status": status, "output": map[string]string{"output": out}},
				},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/shell/sh-1":
			killed.Store(true)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/sess-1/interrupt":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"interrupted":false}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	scrubber := redact.NewScrubber()
	server := inventory.Server{
		Name:   "gz-1",
		OS:     "linux",
		Access: inventory.AccessSpec{Type: "opencode", URL: srv.URL, Credential: "env:OC"},
	}

	ch := NewOpencodeChannel(server, pass, srv.Client(), scrubber)
	res, err := ch.Exec(context.Background(), "echo ok", 5*time.Second)
	if err != nil {
		t.Fatalf("Exec failed: %v", err)
	}
	if res.ExitCode != 0 || res.Output != "ok" {
		t.Fatalf("unexpected opencode result: %+v", res)
	}

	res, err = ch.Exec(context.Background(), "SLEEP", 150*time.Millisecond)
	if err == nil || !res.TimedOut {
		t.Fatalf("expected timeout result, got res=%+v err=%v", res, err)
	}
	if !killed.Load() {
		t.Fatal("expected DELETE /api/shell/:id to kill the remote shell on timeout")
	}

	badCh := NewOpencodeChannel(server, "wrong-password-123", srv.Client(), scrubber)
	_, err = badCh.Exec(context.Background(), "echo hi", 2*time.Second)
	if err == nil || strings.Contains(err.Error(), pass) {
		t.Fatalf("expected redacted auth error, got: %v", err)
	}
}

func TestOpencodeChannel_LargeOutputKeepsTailMarker(t *testing.T) {
	const pass = "test-pass"
	for _, mode := range []string{"direct", "fallback"} {
		t.Run(mode, func(t *testing.T) {
			var markerLine atomic.Value
			markerLine.Store("")
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				user, p, ok := r.BasicAuth()
				if !ok || user != "opencode" || p != pass {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/api/session":
					_, _ = w.Write([]byte(`{"data":{"id":"sess-big"}}`))
				case r.Method == http.MethodPost && r.URL.Path == "/api/session/sess-big/shell":
					var body struct {
						Command string `json:"command"`
					}
					_ = json.NewDecoder(r.Body).Decode(&body)
					const prefix = "__COORDINATOR_RC_"
					idx := strings.Index(body.Command, prefix)
					nonce := ""
					if idx >= 0 {
						rest := body.Command[idx+len(prefix):]
						if end := strings.Index(rest, "__="); end > 0 {
							nonce = rest[:end]
						}
					}
					big := "HEAD-SENTINEL\n" + strings.Repeat("A", 350*1024) + "\nTAIL-SENTINEL\n" + ExitMarker(nonce) + "0\n"
					markerLine.Store(big)
					if mode == "direct" {
						w.Header().Set("Content-Type", "application/json")
						_ = json.NewEncoder(w).Encode(map[string]any{"output": big})
						return
					}
					w.WriteHeader(http.StatusNoContent)
				case r.Method == http.MethodGet && r.URL.Path == "/api/session/sess-big/message":
					big, _ := markerLine.Load().(string)
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"data": []map[string]any{
							{"type": "shell", "shellID": "sh-big", "status": "exited", "output": map[string]string{"output": big}},
						},
					})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			ch := NewOpencodeChannel(inventory.Server{
				Name:   "big-1",
				OS:     "linux",
				Access: inventory.AccessSpec{Type: "opencode", URL: srv.URL, Credential: "env:OC"},
			}, pass, srv.Client(), redact.NewScrubber())
			res, err := ch.Exec(context.Background(), "big-output", 5*time.Second)
			if err != nil {
				t.Fatalf("Exec failed on >300KB output: %v", err)
			}
			if res.ExitCode != 0 {
				t.Fatalf("ExitCode=%d, want 0", res.ExitCode)
			}
			if len(res.Output) > MaxCapturedBytes {
				t.Fatalf("output length=%d exceeds tail cap %d", len(res.Output), MaxCapturedBytes)
			}
			if !strings.Contains(res.Output, "TAIL-SENTINEL") {
				t.Fatalf("tail output was lost")
			}
			if strings.Contains(res.Output, "HEAD-SENTINEL") {
				t.Fatalf("head should have been tail-truncated")
			}
		})
	}
}

func TestOpencodeChannel_ErrorPathsStopRemoteAndTailTruncate(t *testing.T) {
	cases := []struct {
		name          string
		shell         func(w http.ResponseWriter, r *http.Request)
		messageMode   string // "normal" or "error"
		wantDelete    int32
		wantInterrupt int32
		wantTailInErr string
		secretInBody  bool
	}{
		{name: "shell body read error", shell: func(w http.ResponseWriter, r *http.Request) {
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "no hijack", http.StatusInternalServerError)
				return
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				return
			}
			_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 4096\r\n\r\n{\"output\":\"short"))
			_ = conn.Close()
		}, messageMode: "normal", wantDelete: 1, wantInterrupt: 1},
		{name: "shell response exceeds 16MiB", shell: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprintf("%d", maxOpencodeJSONBytes+1024))
			chunk := []byte(strings.Repeat("A", 64*1024))
			for written := 0; written < maxOpencodeJSONBytes+1024; written += len(chunk) {
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
		}, messageMode: "normal", wantDelete: 1, wantInterrupt: 1},
		{name: "shell non-2xx with huge body", shell: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("HEAD-SENTINEL " + strings.Repeat("E", 2*maxOpencodeErrorBytes) + " TAIL-SENTINEL pass=" + "test-pass"))
		}, messageMode: "normal", wantDelete: 1, wantInterrupt: 1, wantTailInErr: "TAIL-SENTINEL", secretInBody: true},
		{name: "latestShell error with huge body and no shellID only interrupts", shell: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}, messageMode: "error", wantDelete: 0, wantInterrupt: 1, wantTailInErr: "MSG-TAIL", secretInBody: true},
		{name: "shell response carries shellID so message failure still deletes shell", shell: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"shellID":"sh-stop","output":""}`))
		}, messageMode: "error", wantDelete: 1, wantInterrupt: 1, wantTailInErr: "MSG-TAIL", secretInBody: true},
		{name: "missing exit code marker", shell: func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}, messageMode: "missing-marker", wantDelete: 1, wantInterrupt: 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const pass = "test-pass"
			var deleteCalls, interruptCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				user, p, ok := r.BasicAuth()
				if !ok || user != "opencode" || p != pass {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/api/session":
					_, _ = w.Write([]byte(`{"data":{"id":"sess-stop"}}`))
				case r.Method == http.MethodPost && r.URL.Path == "/api/session/sess-stop/shell":
					tc.shell(w, r)
				case r.Method == http.MethodGet && r.URL.Path == "/api/session/sess-stop/message":
					switch tc.messageMode {
					case "error":
						w.WriteHeader(http.StatusInternalServerError)
						_, _ = w.Write([]byte("MSG-HEAD " + strings.Repeat("M", 2*maxOpencodeErrorBytes) + " MSG-TAIL pass=" + pass))
					case "missing-marker":
						_, _ = w.Write([]byte(`{"data":[{"type":"shell","shellID":"sh-stop","status":"exited","output":{"output":"no marker here"}}]}`))
					default:
						_, _ = w.Write([]byte(`{"data":[{"type":"shell","shellID":"sh-stop","status":"running","output":{"output":""}}]}`))
					}
				case r.Method == http.MethodDelete && r.URL.Path == "/api/shell/sh-stop":
					deleteCalls.Add(1)
					w.WriteHeader(http.StatusNoContent)
				case r.Method == http.MethodPost && r.URL.Path == "/api/session/sess-stop/interrupt":
					interruptCalls.Add(1)
					w.WriteHeader(http.StatusOK)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			ch := NewOpencodeChannel(inventory.Server{
				Name:   "stop-1",
				OS:     "linux",
				Access: inventory.AccessSpec{Type: "opencode", URL: srv.URL, Credential: "env:OC"},
			}, pass, srv.Client(), redact.NewScrubber())
			res, err := ch.Exec(context.Background(), "some-command", 5*time.Second)
			if err == nil {
				t.Fatalf("expected error, got result %+v", res)
			}
			if got := deleteCalls.Load(); got != tc.wantDelete {
				t.Fatalf("remote kill DELETE calls = %d, want exactly %d", got, tc.wantDelete)
			}
			if got := interruptCalls.Load(); got != tc.wantInterrupt {
				t.Fatalf("remote interrupt calls = %d, want exactly %d", got, tc.wantInterrupt)
			}
			if len(res.Output) > maxOpencodeErrorBytes+128 {
				t.Fatalf("ExecResult.Output length = %d, want tail-truncated", len(res.Output))
			}
			if len(err.Error()) > maxOpencodeErrorBytes*2+256 {
				t.Fatalf("error length = %d, want tail-truncated: %q", len(err.Error()), err.Error())
			}
			if tc.wantTailInErr != "" && !strings.Contains(err.Error(), tc.wantTailInErr) {
				t.Fatalf("error missing tail sentinel %q: %v", tc.wantTailInErr, err)
			}
			if strings.Contains(err.Error(), "HEAD-SENTINEL") || strings.Contains(err.Error(), "MSG-HEAD") {
				t.Fatalf("error embedded head of huge body instead of tail: %v", err)
			}
			if tc.secretInBody {
				if strings.Contains(err.Error(), pass) || strings.Contains(res.Output, pass) {
					t.Fatalf("error/output leaked password: err=%v output=%q", err, res.Output)
				}
			}
			if strings.Contains(res.Output, strings.Repeat("A", 1024)) {
				t.Fatal("ExecResult.Output embedded over-limit raw body")
			}
		})
	}
}

func TestOpencodeChannel_TailErrorTruncatesOnUTF8Boundary(t *testing.T) {
	ch := NewOpencodeChannel(inventory.Server{Name: "utf8", OS: "linux"}, "", nil, redact.NewScrubber())
	// 构造尾部窗口边界恰好落在多字节中文字符内部，确保不会切坏 UTF-8。
	prefix := strings.Repeat("a", 16)
	body := prefix + strings.Repeat("中", maxOpencodeErrorBytes/3+10)
	got := ch.tailErrorText(body)
	if !utf8.ValidString(got) {
		t.Fatalf("tail-truncated error text is not valid UTF-8: %q", got)
	}
	if !strings.HasPrefix(got, "...[truncated]...") {
		t.Fatal("expected truncation marker")
	}
}

func TestWrapWindows_RejectsOverlongNestedBase64Command(t *testing.T) {
	nonce, err := NewNonce()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := WrapWindows("Get-Service portal", nonce); err != nil {
		t.Fatalf("small script should fit Windows command limit: %v", err)
	}
	longScript := "Write-Output '" + strings.Repeat("A", 4000) + "'"
	if _, err := WrapWindows(longScript, nonce); err == nil {
		t.Fatal("expected explicit error for overlong Windows nested Base64 command")
	} else if !strings.Contains(err.Error(), "exceeds limit") || !strings.Contains(err.Error(), "3.6x") {
		t.Fatalf("overlong error should state limit and expansion cause, got %v", err)
	}
}
