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
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.baseURL()+"/api/session", bytes.NewReader([]byte(`{"title":"coordinator-investigate","agent":"plan"}`)))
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
	id := parseOpencodeSessionID(body)
	if id == "" {
		return "", fmt.Errorf("opencode investigate create session invalid response: %s", o.scrubber.Scrub(string(body)))
	}
	return id, nil
}

func (o *OpencodeInvestigator) deleteSession(sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, o.baseURL()+"/api/session/"+sessionID, nil)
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
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.baseURL()+"/api/session/"+sessionID+"/permission/"+permID+"/reply", bytes.NewReader([]byte(`{"decision":"reject"}`)))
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
	ID         string   `json:"id"`
	SessionID  string   `json:"sessionID,omitempty"`
	Permission string   `json:"permission"`
	Type       string   `json:"type,omitempty"`
	Resource   string   `json:"resource,omitempty"`
	Action     string   `json:"action,omitempty"`
	Resources  []string `json:"resources,omitempty"`
}

func (o *OpencodeInvestigator) watchPermissionEvents(ctx context.Context, sessionID string, ready chan<- struct{}, onPerm func(opencodePermissionReq)) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.baseURL()+"/api/event", nil)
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
		Data struct {
			ID        string   `json:"id"`
			SessionID string   `json:"sessionID"`
			Action    string   `json:"action"`
			Resources []string `json:"resources"`
		} `json:"data"`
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
		if ev.Data.ID != "" {
			resource := ""
			if len(ev.Data.Resources) > 0 {
				resource = ev.Data.Resources[0]
			}
			add(opencodePermissionReq{
				ID:         ev.Data.ID,
				SessionID:  ev.Data.SessionID,
				Permission: ev.Data.Action,
				Type:       ev.Data.Action,
				Resource:   resource,
			})
		} else if ev.Properties.ID != "" {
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
		if permType == "" {
			permType = perm.Action
		}
		if perm.Resource == "" && len(perm.Resources) > 0 {
			perm.Resource = perm.Resources[0]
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
		"text": o.scrubber.Scrub(question),
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.baseURL()+"/api/session/"+sessionID+"/prompt", bytes.NewReader(payload))
	if err != nil {
		return Report{Mode: "opencode"}, err
	}
	req.Header.Set("Content-Type", "application/json")
	o.applyAuth(req)

	resp, err := o.client.Do(req)
	if err != nil {
		return Report{Mode: "opencode"}, fmt.Errorf("opencode investigate prompt (session %s): %s", sessionID, o.scrubber.Scrub(err.Error()))
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, MaxCapturedBytes+4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Report{Mode: "opencode"}, fmt.Errorf("opencode investigate HTTP %d (session %s): %s", resp.StatusCode, sessionID, o.scrubber.Scrub(string(body)))
	}

	rawSummary, err := o.waitInvestigateReply(ctx, sessionID, recordAndDeny)
	if err != nil {
		streamCancel()
		wg.Wait()
		return Report{Mode: "opencode"}, err
	}

	streamCancel()
	wg.Wait()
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

func (o *OpencodeInvestigator) waitInvestigateReply(ctx context.Context, sessionID string, onPerm func(opencodePermissionReq)) (string, error) {
	deadline := time.Now().Add(45 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	for {
		if err := ctx.Err(); err != nil {
			return "", fmt.Errorf("opencode investigate wait (session %s): %w", sessionID, err)
		}
		o.denyPendingPermissions(ctx, sessionID, onPerm)
		text, done, err := o.readAssistantText(ctx, sessionID)
		if err != nil {
			return "", err
		}
		if done && strings.TrimSpace(text) != "" {
			return text, nil
		}
		if time.Now().After(deadline) {
			if strings.TrimSpace(text) != "" {
				return text, nil
			}
			return "", fmt.Errorf("opencode investigate produced no assistant reply (session %s)", sessionID)
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("opencode investigate wait (session %s): %w", sessionID, ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (o *OpencodeInvestigator) denyPendingPermissions(ctx context.Context, sessionID string, onPerm func(opencodePermissionReq)) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.baseURL()+"/api/session/"+sessionID+"/permission", nil)
	if err != nil {
		return
	}
	o.applyAuth(req)
	resp, err := o.client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return
	}
	var parsed struct {
		Data []opencodePermissionReq `json:"data"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return
	}
	for _, perm := range parsed.Data {
		onPerm(perm)
	}
}

func (o *OpencodeInvestigator) readAssistantText(ctx context.Context, sessionID string) (string, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.baseURL()+"/api/session/"+sessionID+"/message", nil)
	if err != nil {
		return "", false, err
	}
	o.applyAuth(req)
	resp, err := o.client.Do(req)
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, MaxCapturedBytes+4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", false, fmt.Errorf("opencode investigate messages HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Data []struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Summary string `json:"summary"`
			Time    struct {
				Completed float64 `json:"completed"`
			} `json:"time"`
			Parts []struct {
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"data"`
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return extractOpencodeOutput(body), true, nil
	}
	if parsed.Summary != "" {
		return parsed.Summary, true, nil
	}
	var texts []string
	done := false
	for _, msg := range parsed.Data {
		if msg.Type == "user" || msg.Type == "shell" {
			continue
		}
		if msg.Text != "" {
			texts = append(texts, msg.Text)
		}
		if msg.Summary != "" {
			texts = append(texts, msg.Summary)
		}
		for _, p := range msg.Parts {
			if p.Text != "" {
				texts = append(texts, p.Text)
			}
		}
		if msg.Time.Completed > 0 || msg.Type == "assistant" || msg.Type == "agent" {
			done = true
		}
	}
	return strings.Join(texts, "\n"), done && len(texts) > 0, nil
}
