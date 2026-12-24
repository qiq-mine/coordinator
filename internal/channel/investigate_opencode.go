package channel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/redact"
)

// ErrReadOnlyAccountRequired 表示目标机未显式声明只读账号标记，拒绝启用 opencode 排查模式。
var ErrReadOnlyAccountRequired = errors.New("opencode investigator requires access.readOnlyAccount=true")

const (
	maxInvestigateReportBytes = 8192
	maxInvestigateReportLines = 120
)

// OpencodeInvestigator 通过目标机上的 opencode 只读账号执行现场排查。
// 安全边界：
// 1. 强制要求目标机配置 access.type=opencode 且 access.readOnlyAccount=true；
// 2. 遇到未预期的 permission 询问一律自动 deny 并记录到报告证据；
// 3. 排查结束时无论成功或失败都清理临时会话；
// 4. 全部输出经 redact.Scrubber 脱敏与尾部截断。
type OpencodeInvestigator struct {
	server   inventory.Server
	password string
	client   *http.Client
	scrubber *redact.Scrubber
}

// NewOpencodeInvestigator 创建 opencode 现场排查器；不满足只读账号前置条件时返回 ErrReadOnlyAccountRequired。
func NewOpencodeInvestigator(server inventory.Server, password string, client *http.Client, scrubber *redact.Scrubber) (*OpencodeInvestigator, error) {
	if server.Access.Type != "opencode" || !server.Access.ReadOnlyAccount {
		return nil, fmt.Errorf("%w (server=%s)", ErrReadOnlyAccountRequired, server.Name)
	}
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	if scrubber == nil {
		scrubber = redact.NewScrubber()
	}
	if password != "" {
		scrubber.Register(password)
	}
	return &OpencodeInvestigator{
		server:   server,
		password: password,
		client:   client,
		scrubber: scrubber,
	}, nil
}

func (o *OpencodeInvestigator) baseURL() string {
	return strings.TrimRight(o.server.Access.URL, "/")
}

func (o *OpencodeInvestigator) applyAuth(req *http.Request) {
	if o.password != "" {
		req.SetBasicAuth("opencode", o.password)
	}
}

func (o *OpencodeInvestigator) createSession(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.baseURL()+"/session", bytes.NewReader([]byte(`{"title":"coordinator-investigate"}`)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	o.applyAuth(req)
	resp, err := o.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("opencode investigate create session: %s", o.scrubber.Scrub(err.Error()))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("opencode investigate create session HTTP %d: %s", resp.StatusCode, o.scrubber.Scrub(string(body)))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.ID == "" {
		return "", fmt.Errorf("opencode investigate create session invalid response: %s", o.scrubber.Scrub(string(body)))
	}
	return out.ID, nil
}

func (o *OpencodeInvestigator) deleteSession(sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, o.baseURL()+"/session/"+sessionID, nil)
	if err != nil {
		return
	}
	o.applyAuth(req)
	resp, err := o.client.Do(req)
	if err == nil && resp != nil {
		_ = resp.Body.Close()
	}
}

func (o *OpencodeInvestigator) denyPermission(sessionID, permID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.baseURL()+"/session/"+sessionID+"/permissions/"+permID, bytes.NewReader([]byte(`{"response":"deny"}`)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	o.applyAuth(req)
	resp, err := o.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("deny permission HTTP %d", resp.StatusCode)
	}
	return nil
}

type opencodePermissionReq struct {
	ID         string `json:"id"`
	Permission string `json:"permission"`
	Resource   string `json:"resource,omitempty"`
}

func (o *OpencodeInvestigator) Investigate(ctx context.Context, question string) (Report, error) {
	sessionID, err := o.createSession(ctx)
	if err != nil {
		return Report{Mode: "opencode"}, err
	}
	defer o.deleteSession(sessionID)

	payload, _ := json.Marshal(map[string]any{
		"agent": "plan",
		"parts": []map[string]string{
			{"type": "text", "text": o.scrubber.Scrub(question)},
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.baseURL()+"/session/"+sessionID+"/message", bytes.NewReader(payload))
	if err != nil {
		return Report{Mode: "opencode"}, err
	}
	req.Header.Set("Content-Type", "application/json")
	o.applyAuth(req)

	resp, err := o.client.Do(req)
	if err != nil {
		return Report{Mode: "opencode"}, fmt.Errorf("opencode investigate message (session %s): %s", sessionID, o.scrubber.Scrub(err.Error()))
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, MaxCapturedBytes+4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Report{Mode: "opencode"}, fmt.Errorf("opencode investigate HTTP %d (session %s): %s", resp.StatusCode, sessionID, o.scrubber.Scrub(string(body)))
	}

	var parsed struct {
		Summary     string                  `json:"summary"`
		Output      string                  `json:"output"`
		Parts       []struct{ Text string } `json:"parts"`
		Permissions []opencodePermissionReq `json:"permissions"`
	}
	_ = json.Unmarshal(body, &parsed)

	var evidence []string
	// 未预期的 permission 询问一律自动 deny 并记录
	for _, perm := range parsed.Permissions {
		_ = o.denyPermission(sessionID, perm.ID)
		desc := fmt.Sprintf("auto-denied permission id=%s type=%s", perm.ID, perm.Permission)
		if perm.Resource != "" {
			desc += " resource=" + perm.Resource
		}
		evidence = append(evidence, o.scrubber.Scrub(desc))
	}

	rawSummary := parsed.Summary
	if rawSummary == "" {
		rawSummary = parsed.Output
	}
	if rawSummary == "" && len(parsed.Parts) > 0 {
		var sb strings.Builder
		for _, p := range parsed.Parts {
			sb.WriteString(p.Text)
		}
		rawSummary = sb.String()
	}
	if rawSummary == "" {
		rawSummary = string(body)
	}
	cleanSummary := redact.TailLines(o.scrubber.Scrub(rawSummary), maxInvestigateReportLines, maxInvestigateReportBytes)
	evidence = append(evidence, cleanSummary)

	return Report{
		Mode:     "opencode",
		Summary:  cleanSummary,
		Evidence: evidence,
	}, nil
}
