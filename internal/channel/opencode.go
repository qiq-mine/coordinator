package channel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/redact"
)

// TargetOpencodeVersion 是协调端锁定的 opencode 服务端版本。内部机需升级到该版本。
const TargetOpencodeVersion = "2.6.7"

// OpencodeChannel 把 opencode serve 当作纯命令通道使用：创建会话 → 调用 shell 接口（不经过模型）→ 解析 nonce 退出码。
type OpencodeChannel struct {
	server   inventory.Server
	password string
	client   *http.Client
	scrubber *redact.Scrubber
}

// NewOpencodeChannel 创建 opencode 命令通道。
func NewOpencodeChannel(server inventory.Server, password string, client *http.Client, scrubber *redact.Scrubber) *OpencodeChannel {
	if client == nil {
		client = &http.Client{}
	}
	if scrubber == nil {
		scrubber = redact.NewScrubber()
	}
	if password != "" {
		scrubber.Register(password)
	}
	return &OpencodeChannel{
		server:   server,
		password: password,
		client:   client,
		scrubber: scrubber,
	}
}

func (c *OpencodeChannel) baseURL() string {
	return strings.TrimRight(c.server.Access.URL, "/")
}

func (c *OpencodeChannel) applyAuth(req *http.Request) {
	if c.password != "" {
		req.SetBasicAuth("opencode", c.password)
	}
}

func (c *OpencodeChannel) createSession(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL()+"/session", bytes.NewReader([]byte(`{"title":"coordinator-exec"}`)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	c.applyAuth(req)
	resp, err := c.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("opencode create session: %s", c.scrubber.Scrub(err.Error()))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("opencode create session HTTP %d: %s", resp.StatusCode, c.scrubber.Scrub(string(body)))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.ID == "" {
		return "", fmt.Errorf("opencode create session invalid response: %s", c.scrubber.Scrub(string(body)))
	}
	return out.ID, nil
}

func (c *OpencodeChannel) abortSession(sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL()+"/session/"+sessionID+"/abort", nil)
	if err != nil {
		return
	}
	c.applyAuth(req)
	resp, err := c.client.Do(req)
	if err == nil && resp != nil {
		_ = resp.Body.Close()
	}
}

func (c *OpencodeChannel) Exec(ctx context.Context, cmd string, timeout time.Duration) (ExecResult, error) {
	start := time.Now()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	sessionID, err := c.createSession(ctx)
	if err != nil {
		return ExecResult{TimedOut: ctx.Err() == context.DeadlineExceeded, Duration: time.Since(start)}, err
	}

	nonce, err := NewNonce()
	if err != nil {
		return ExecResult{Duration: time.Since(start)}, err
	}
	wrapped := cmd
	if c.server.OS == "windows" {
		wrapped = WrapWindows(cmd, nonce)
	} else {
		wrapped = WrapLinux(cmd, nonce)
	}

	payload, _ := json.Marshal(map[string]any{
		"command": wrapped,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL()+"/session/"+sessionID+"/shell", bytes.NewReader(payload))
	if err != nil {
		return ExecResult{Duration: time.Since(start)}, err
	}
	req.Header.Set("Content-Type", "application/json")
	c.applyAuth(req)

	resp, err := c.client.Do(req)
	if err != nil {
		timedOut := ctx.Err() == context.DeadlineExceeded
		if timedOut || ctx.Err() != nil {
			// 超时或取消时主动通知 opencode 中止远端会话，降低与回滚的竞态风险。
			c.abortSession(sessionID)
		}
		return ExecResult{
			Output:   c.scrubber.Scrub(fmt.Sprintf("[session=%s] %s", sessionID, err.Error())),
			ExitCode: -1,
			TimedOut: timedOut,
			Duration: time.Since(start),
		}, fmt.Errorf("opencode shell (session %s): %s", sessionID, c.scrubber.Scrub(err.Error()))
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, MaxCapturedBytes+4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ExecResult{
			Output:   c.scrubber.Scrub(string(body)),
			ExitCode: -1,
			Duration: time.Since(start),
		}, fmt.Errorf("opencode shell HTTP %d (session %s): %s", resp.StatusCode, sessionID, c.scrubber.Scrub(string(body)))
	}

	raw := extractOpencodeOutput(body)
	raw = c.scrubber.Scrub(raw)
	out, rc, found := ParseExitCode(raw, nonce)
	if !found {
		return ExecResult{
			Output:   out,
			ExitCode: -1,
			Duration: time.Since(start),
		}, fmt.Errorf("opencode shell missing exit code marker (session %s)", sessionID)
	}
	return ExecResult{
		Output:   out,
		ExitCode: rc,
		Duration: time.Since(start),
	}, nil
}

func extractOpencodeOutput(body []byte) string {
	var structured struct {
		Output string `json:"output"`
		Stdout string `json:"stdout"`
		Stderr string `json:"stderr"`
		Parts  []struct {
			Text string `json:"text"`
		} `json:"parts"`
	}
	if err := json.Unmarshal(body, &structured); err == nil {
		if structured.Output != "" {
			return structured.Output
		}
		if structured.Stdout != "" || structured.Stderr != "" {
			return strings.TrimSpace(structured.Stdout + "\n" + structured.Stderr)
		}
		if len(structured.Parts) > 0 {
			var sb strings.Builder
			for _, p := range structured.Parts {
				sb.WriteString(p.Text)
			}
			return sb.String()
		}
	}
	return string(body)
}
