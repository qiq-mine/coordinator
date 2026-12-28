package channel

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/redact"
)

// SSHChannel 通过 golang.org/x/crypto/ssh 执行固定命令，强制 TOFU 主机指纹校验。
type SSHChannel struct {
	server     inventory.Server
	secret     string
	knownHosts *KnownHostsStore
	scrubber   *redact.Scrubber
}

// NewSSHChannel 创建 SSH 通道。
func NewSSHChannel(server inventory.Server, secret string, knownHosts *KnownHostsStore, scrubber *redact.Scrubber) *SSHChannel {
	if scrubber == nil {
		scrubber = redact.NewScrubber()
	}
	return &SSHChannel{
		server:     server,
		secret:     secret,
		knownHosts: knownHosts,
		scrubber:   scrubber,
	}
}

func (c *SSHChannel) Exec(ctx context.Context, cmd string, timeout time.Duration) (ExecResult, error) {
	return c.exec(ctx, cmd, timeout, true)
}

func (c *SSHChannel) exec(ctx context.Context, cmd string, timeout time.Duration, recoverKill bool) (ExecResult, error) {
	start := time.Now()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	port := c.server.Access.Port
	if port <= 0 {
		port = 22
	}
	addr := net.JoinHostPort(c.server.Address, fmt.Sprintf("%d", port))

	authMethods, err := buildSSHAuth(c.secret)
	if err != nil {
		return ExecResult{Duration: time.Since(start)}, err
	}

	cfg := &ssh.ClientConfig{
		User:    c.server.Access.User,
		Auth:    authMethods,
		Timeout: 15 * time.Second,
		HostKeyCallback: func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			if c.knownHosts == nil {
				return fmt.Errorf("known_hosts store not configured")
			}
			fp := ssh.FingerprintSHA256(key)
			return c.knownHosts.VerifyOrRecord(ctx, addr, key.Type(), fp)
		},
	}

	dialer := net.Dialer{Timeout: 15 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		timedOut := ctx.Err() == context.DeadlineExceeded
		return ExecResult{TimedOut: timedOut, Duration: time.Since(start)}, fmt.Errorf("ssh dial %s: %s", addr, c.scrubber.Scrub(err.Error()))
	}
	sshConn, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		_ = conn.Close()
		return ExecResult{Duration: time.Since(start)}, fmt.Errorf("ssh handshake %s: %w", addr, err)
	}
	client := ssh.NewClient(sshConn, chans, reqs)
	defer client.Close()

	// keepalive goroutine
	stopKA := make(chan struct{})
	defer close(stopKA)
	go func() {
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stopKA:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				_, _, _ = client.SendRequest("keepalive@coordinator", true, nil)
			}
		}
	}()

	sess, err := client.NewSession()
	if err != nil {
		return ExecResult{Duration: time.Since(start)}, fmt.Errorf("ssh new session: %w", err)
	}
	defer sess.Close()

	nonce, err := NewNonce()
	if err != nil {
		return ExecResult{Duration: time.Since(start)}, err
	}
	wrapped := cmd
	if c.server.OS == "windows" {
		wrapped, err = WrapWindows(cmd, nonce)
		if err != nil {
			return ExecResult{Duration: time.Since(start)}, err
		}
	} else {
		wrapped = WrapLinux(cmd, nonce)
	}

	buf := &safeBuffer{}
	sess.Stdout = buf
	sess.Stderr = buf

	done := make(chan error, 1)
	go func() {
		done <- sess.Run(wrapped)
	}()

	var runErr error
	timedOut := false
	select {
	case runErr = <-done:
	case <-ctx.Done():
		timedOut = ctx.Err() == context.DeadlineExceeded
		_ = sess.Signal(ssh.SIGKILL)
		_ = sess.Close()
		runErr = ctx.Err()
	}

	raw := c.scrubber.Scrub(buf.String())
	out, rc, found := ParseExitCode(raw, nonce)
	if !found && recoverKill {
		_ = sess.Signal(ssh.SIGKILL)
		_ = sess.Close()
		c.killRemoteByNonce(nonce)
	}
	if timedOut {
		return ExecResult{
			Output:   out,
			ExitCode: -1,
			TimedOut: true,
			Duration: time.Since(start),
		}, runErr
	}
	if !found {
		if runErr != nil {
			return ExecResult{Output: out, ExitCode: -1, Duration: time.Since(start)}, runErr
		}
		return ExecResult{Output: out, ExitCode: -1, Duration: time.Since(start)}, fmt.Errorf("missing exit code marker from %s", addr)
	}
	return ExecResult{
		Output:   out,
		ExitCode: rc,
		Duration: time.Since(start),
	}, nil
}

type safeBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	// 流式保留末尾，避免大输出导致 OOM
	limit := MaxCapturedBytes + 4096
	if len(b.buf) > limit {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-limit:]...)
	}
	return len(p), nil
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

func (c *SSHChannel) killRemoteByNonce(nonce string) {
	if c.server.OS == "windows" || nonce == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_, _ = c.exec(ctx, LinuxKillByNonce(nonce), 8*time.Second, false)
}

func buildSSHAuth(secret string) ([]ssh.AuthMethod, error) {
	trimmed := strings.TrimSpace(secret)
	if trimmed == "" {
		return nil, fmt.Errorf("empty ssh credential")
	}
	if strings.Contains(trimmed, "PRIVATE KEY") {
		signer, err := ssh.ParsePrivateKey([]byte(secret))
		if err != nil {
			return nil, fmt.Errorf("parse ssh private key: %w", err)
		}
		return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil
	}
	return []ssh.AuthMethod{ssh.Password(trimmed)}, nil
}
