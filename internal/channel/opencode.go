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
	"unicode/utf8"

	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/redact"
)

// TargetOpencodeVersion 是协调端锁定的 opencode 服务端版本。内部机需升级到该版本。
const TargetOpencodeVersion = "2.6.7"

// maxOpencodeJSONBytes 是读取 opencode JSON 响应的上限。命令输出可能远超展示上限，
// 必须读完整 JSON 提取输出与末尾退出码标记，再由 ParseExitCode 从尾部截断。
const maxOpencodeJSONBytes = 16 * 1024 * 1024

// maxOpencodeErrorBytes 限制错误文本进入 ExecResult.Output、error 与日志的尾部长度，
// 避免服务端把接近 16MiB 的错误响应原样扩散到上层。
const maxOpencodeErrorBytes = 4096

func (c *OpencodeChannel) tailErrorText(s string) string {
	if c.scrubber != nil {
		s = c.scrubber.Scrub(s)
	}
	if len(s) > maxOpencodeErrorBytes {
		start := len(s) - maxOpencodeErrorBytes
		for start < len(s) && !utf8.RuneStart(s[start]) {
			start++
		}
		return "...[truncated]..." + s[start:]
	}
	return s
}

func readOpencodeBody(r io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxOpencodeJSONBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxOpencodeJSONBytes {
		return nil, fmt.Errorf("opencode response exceeds %d bytes", maxOpencodeJSONBytes)
	}
	return body, nil
}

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
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL()+"/api/session", bytes.NewReader([]byte(`{"title":"coordinator-exec"}`)))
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
	id := parseOpencodeSessionID(body)
	if id == "" {
		return "", fmt.Errorf("opencode create session invalid response: %s", c.scrubber.Scrub(string(body)))
	}
	return id, nil
}

func parseOpencodeSessionID(body []byte) string {
	var wrapped struct {
		ID   string `json:"id"`
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &wrapped); err != nil {
		return ""
	}
	if wrapped.Data.ID != "" {
		return wrapped.Data.ID
	}
	return wrapped.ID
}

func (c *OpencodeChannel) interruptSession(sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL()+"/api/session/"+sessionID+"/interrupt", nil)
	if err != nil {
		return
	}
	c.applyAuth(req)
	resp, err := c.client.Do(req)
	if err == nil && resp != nil {
		_ = resp.Body.Close()
	}
}

func (c *OpencodeChannel) killShell(shellID string) {
	if shellID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.baseURL()+"/api/shell/"+shellID, nil)
	if err != nil {
		return
	}
	c.applyAuth(req)
	resp, err := c.client.Do(req)
	if err == nil && resp != nil {
		_ = resp.Body.Close()
	}
}

func (c *OpencodeChannel) stopRemote(sessionID, shellID string) {
	if shellID == "" {
		// 接口响应未返回 shellID 时才回退到 message 查询；message 接口本身失败时
		// 只能 interrupt，残余风险在 PR 描述中明确标注（interrupt 不能保证杀后台 shell）。
		shellID, _, _, _ = c.latestShell(context.Background(), sessionID)
	}
	c.killShell(shellID)
	c.interruptSession(sessionID)
}

func extractOpencodeShellID(body []byte) string {
	var wrapped struct {
		ShellID string `json:"shellID"`
		Data    struct {
			ShellID string `json:"shellID"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &wrapped); err != nil {
		return ""
	}
	if wrapped.ShellID != "" {
		return wrapped.ShellID
	}
	return wrapped.Data.ShellID
}

func (c *OpencodeChannel) latestShell(ctx context.Context, sessionID string) (shellID, output, status string, err error) {
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.baseURL()+"/api/session/"+sessionID+"/message", nil)
	if err != nil {
		return "", "", "", err
	}
	c.applyAuth(req)
	resp, err := c.client.Do(req)
	if err != nil {
		return "", "", "", err
	}
	defer resp.Body.Close()
	body, err := readOpencodeBody(resp.Body)
	if err != nil {
		return "", "", "", fmt.Errorf("opencode list messages read: %s", c.tailErrorText(err.Error()))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", "", fmt.Errorf("opencode list messages HTTP %d: %s", resp.StatusCode, c.tailErrorText(string(body)))
	}
	var parsed struct {
		Data []struct {
			Type    string `json:"type"`
			ShellID string `json:"shellID"`
			Status  string `json:"status"`
			Output  struct {
				Output string `json:"output"`
			} `json:"output"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", c.tailErrorText(extractOpencodeOutput(body)), "", nil
	}
	for _, msg := range parsed.Data {
		if msg.Type == "shell" || msg.ShellID != "" {
			return msg.ShellID, msg.Output.Output, msg.Status, nil
		}
	}
	return "", c.tailErrorText(extractOpencodeOutput(body)), "", nil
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
		wrapped, err = WrapWindows(cmd, nonce)
		if err != nil {
			c.stopRemote(sessionID, "")
			return ExecResult{Duration: time.Since(start)}, err
		}
	} else {
		wrapped = WrapLinux(cmd, nonce)
	}

	payload, _ := json.Marshal(map[string]any{
		"command": wrapped,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL()+"/api/session/"+sessionID+"/shell", bytes.NewReader(payload))
	if err != nil {
		return ExecResult{Duration: time.Since(start)}, err
	}
	req.Header.Set("Content-Type", "application/json")
	c.applyAuth(req)

	// 一旦发起 shell 请求，命令就可能已在远端启动。除成功取回带 nonce 的退出码外，
	// 所有错误路径（连接错误、读 body 错误/超限、非 2xx、latestShell 失败、缺失标记）
	// 都先停止远端 shell/session，避免遗留孤儿进程。
	shellID := ""
	cleanupRemote := true
	defer func() {
		if cleanupRemote {
			c.stopRemote(sessionID, shellID)
		}
	}()

	resp, err := c.client.Do(req)
	if err != nil {
		timedOut := ctx.Err() == context.DeadlineExceeded
		msg := c.tailErrorText(err.Error())
		return ExecResult{
			Output:   c.scrubber.Scrub(fmt.Sprintf("[session=%s] %s", sessionID, msg)),
			ExitCode: -1,
			TimedOut: timedOut,
			Duration: time.Since(start),
		}, fmt.Errorf("opencode shell (session %s): %s", sessionID, msg)
	}
	defer resp.Body.Close()

	body, readErr := readOpencodeBody(resp.Body)
	if readErr != nil {
		msg := c.tailErrorText(readErr.Error())
		return ExecResult{
			Output:   msg,
			ExitCode: -1,
			Duration: time.Since(start),
		}, fmt.Errorf("opencode shell response (session %s): %s", sessionID, msg)
	}
	shellID = extractOpencodeShellID(body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := c.tailErrorText(string(body))
		return ExecResult{
			Output:   msg,
			ExitCode: -1,
			Duration: time.Since(start),
		}, fmt.Errorf("opencode shell HTTP %d (session %s): %s", resp.StatusCode, sessionID, msg)
	}

	raw := extractOpencodeOutput(body)
	if strings.TrimSpace(raw) == "" || resp.StatusCode == http.StatusNoContent {
		msgShellID, msgOut, _, msgErr := c.latestShell(ctx, sessionID)
		if msgErr != nil {
			msg := c.tailErrorText(msgErr.Error())
			return ExecResult{Duration: time.Since(start), ExitCode: -1}, fmt.Errorf("opencode shell output (session %s): %s", sessionID, msg)
		}
		if msgShellID != "" {
			shellID = msgShellID
		}
		if msgOut != "" {
			raw = msgOut
		}
	}
	raw = c.scrubber.Scrub(raw)
	out, rc, found := ParseExitCode(raw, nonce)
	if !found {
		return ExecResult{
			Output:   out,
			ExitCode: -1,
			Duration: time.Since(start),
		}, fmt.Errorf("opencode shell missing exit code marker (session %s)", sessionID)
	}
	cleanupRemote = false
	return ExecResult{
		Output:   out,
		ExitCode: rc,
		Duration: time.Since(start),
	}, nil
}

func extractOpencodeOutput(body []byte) string {
	var structured struct {
		Output  string `json:"output"`
		ShellID string `json:"shellID"`
		Stdout  string `json:"stdout"`
		Stderr  string `json:"stderr"`
		Data    struct {
			Output  json.RawMessage `json:"output"`
			ShellID string          `json:"shellID"`
		} `json:"data"`
		Parts []struct {
			Text  string `json:"text"`
			State struct {
				Output string `json:"output"`
			} `json:"state"`
		} `json:"parts"`
	}
	if err := json.Unmarshal(body, &structured); err == nil {
		if structured.Output != "" {
			return structured.Output
		}
		if structured.Stdout != "" || structured.Stderr != "" {
			return strings.TrimSpace(structured.Stdout + "\n" + structured.Stderr)
		}
		if len(structured.Data.Output) > 0 {
			var nested struct {
				Output string `json:"output"`
			}
			if json.Unmarshal(structured.Data.Output, &nested) == nil && nested.Output != "" {
				return nested.Output
			}
			var asString string
			if json.Unmarshal(structured.Data.Output, &asString) == nil && asString != "" {
				return asString
			}
		}
		if len(structured.Parts) > 0 {
			var sb strings.Builder
			for _, p := range structured.Parts {
				if p.State.Output != "" {
					sb.WriteString(p.State.Output)
					continue
				}
				sb.WriteString(p.Text)
			}
			return sb.String()
		}
		// shell 创建响应可能只返回 shellID 与空 output，是正常空输出，不是原始文本。
		if structured.ShellID != "" || structured.Data.ShellID != "" {
			return ""
		}
	}
	return string(body)
}
