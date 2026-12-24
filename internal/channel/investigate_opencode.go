package channel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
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
	SessionID  string `json:"sessionID,omitempty"`
	Permission string `json:"permission"`
	Type       string `json:"type,omitempty"`
	Resource   string `json:"resource,omitempty"`
}

func (o *OpencodeInvestigator) watchPermissionEvents(ctx context.Context, sessionID string, ready chan<- struct{}, onPerm func(opencodePermissionReq)) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.baseURL()+"/event", nil)
	if err != nil {
		close(ready)
		return
	}
	req.Header.Set("Accept", "text/event-stream")
	o.applyAuth(req)

	// 复用 Transport，但不继承固定 Timeout，改为由 ctx 取消控制 SSE 生命周期。
	streamClient := &http.Client{Transport: o.client.Transport}
	resp, err := streamClient.Do(req)
	close(ready)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		raw := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if raw == "" || raw == "[DONE]" {
			continue
		}
		for _, perm := range extractPermissionsFromEvent([]byte(raw), sessionID) {
			onPerm(perm)
		}
	}
}

func extractPermissionsFromEvent(raw []byte, targetSessionID string) []opencodePermissionReq {
	var ev struct {
		Type        string                  `json:"type"`
		ID          string                  `json:"id"`
		SessionID   string                  `json:"sessionID"`
		Permission  string                  `json:"permission"`
		Resource    string                  `json:"resource"`
		Permissions []opencodePermissionReq `json:"permissions"`
		Properties  struct {
			ID         string `json:"id"`
			SessionID  string `json:"sessionID"`
			Type       string `json:"type"`
			Permission string `json:"permission"`
			Resource   string `json:"resource"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &ev); err != nil {
		return nil
	}

	var out []opencodePermissionReq
	add := func(p opencodePermissionReq) {
		if p.ID == "" {
			return
		}
		if p.SessionID != "" && targetSessionID != "" && p.SessionID != targetSessionID {
			return
		}
		if p.Permission == "" {
			p.Permission = p.Type
		}
		out = append(out, p)
	}

	if ev.Type == "permission.updated" || ev.Type == "permission.asked" || strings.HasPrefix(ev.Type, "permission.") {
		if ev.Properties.ID != "" {
			add(opencodePermissionReq{
				ID:         ev.Properties.ID,
				SessionID:  ev.Properties.SessionID,
				Permission: ev.Properties.Permission,
				Type:       ev.Properties.Type,
				Resource:   ev.Properties.Resource,
			})
		} else if ev.ID != "" {
			add(opencodePermissionReq{
				ID:         ev.ID,
				SessionID:  ev.SessionID,
				Permission: ev.Permission,
				Resource:   ev.Resource,
			})
		}
	}
	for _, p := range ev.Permissions {
		add(p)
	}
	return out
}

func (o *OpencodeInvestigator) Investigate(ctx context.Context, question string) (Report, error) {
	sessionID, err := o.createSession(ctx)
	if err != nil {
		return Report{Mode: "opencode"}, err
	}
	defer o.deleteSession(sessionID)

	var evMu sync.Mutex
	denied := make(map[string]bool)
	var evidence []string

	recordAndDeny := func(perm opencodePermissionReq) {
		if perm.ID == "" {
			return
		}
		evMu.Lock()
		if denied[perm.ID] {
			evMu.Unlock()
			return
		}
		denied[perm.ID] = true
		evMu.Unlock()

		_ = o.denyPermission(sessionID, perm.ID)
		permType := perm.Permission
		if permType == "" {
			permType = perm.Type
		}
		desc := fmt.Sprintf("auto-denied permission id=%s type=%s", perm.ID, permType)
		if perm.Resource != "" {
			desc += " resource=" + perm.Resource
		}
		evMu.Lock()
		evidence = append(evidence, o.scrubber.Scrub(desc))
		evMu.Unlock()
	}

	// 在发送排查请求前订阅 /event，确保排查期间后续到达的 permission 询问也会被自动 deny。
	streamCtx, streamCancel := context.WithCancel(ctx)
	ready := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		o.watchPermissionEvents(streamCtx, sessionID, ready, recordAndDeny)
	}()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
	}
	defer func() {
		streamCancel()
		wg.Wait()
	}()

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

	// 响应首包里附带的 permission 询问同样自动 deny（按 ID 去重）
	for _, perm := range parsed.Permissions {
		recordAndDeny(perm)
	}

	streamCancel()
	wg.Wait()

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
	evMu.Lock()
	evidence = append(evidence, cleanSummary)
	finalEvidence := append([]string(nil), evidence...)
	evMu.Unlock()

	return Report{
		Mode:     "opencode",
		Summary:  cleanSummary,
		Evidence: finalEvidence,
	}, nil
}
