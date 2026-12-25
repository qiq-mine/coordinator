package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/qiq-mine/coordinator/internal/agents"
	"github.com/qiq-mine/coordinator/internal/plan"
)

const intentStabilityRounds = 10

const intentSysPrompt = `你是 coordinator 规划智能体。只输出 JSON，不要 Markdown。格式：
{"action":"plan","project":"portal","version":"v1.2.3","intent":{"title":"...","request":"...","project":"portal","ref":"v1.2.3","version":"v1.2.3","waves":[{"name":"灰度","servers":["gz-prod-1"],"criteria":"健康检查通过"}],"failurePlan":{"stopAt":"当前波次","rollbackTo":"上一版本目录"},"risks":["无"],"uncertainties":["无"],"impact":{"estimatedDuration":60000000000,"downtime":false,"downtimeNote":"无"}}}`

const intentUserPrompt = `请为项目 portal 发布 v1.2.3 到灰度机 gz-prod-1、正式机 gz-prod-2。正式机必须放在第二波。只输出结构化规划意图 JSON。`

type chatPlanAction struct {
	Action  string      `json:"action"`
	Project string      `json:"project"`
	Version string      `json:"version"`
	Intent  plan.Intent `json:"intent"`
}

// ParseStructuredIntent 解析模型输出的结构化规划意图；字段不齐或非法 JSON 返回错误。
func ParseStructuredIntent(raw string) (chatPlanAction, error) {
	candidate := extractJSONObject(raw)
	if !strings.HasPrefix(strings.TrimSpace(candidate), "{") {
		return chatPlanAction{}, fmt.Errorf("structured intent is not a JSON object")
	}
	var act chatPlanAction
	if err := json.Unmarshal([]byte(candidate), &act); err != nil {
		return chatPlanAction{}, fmt.Errorf("structured intent JSON: %w", err)
	}
	if act.Action != "plan" && act.Action != "revise" {
		return chatPlanAction{}, fmt.Errorf("structured intent action %q is not plan|revise", act.Action)
	}
	if act.Project == "" {
		act.Project = act.Intent.Project
	}
	if act.Version == "" {
		act.Version = act.Intent.Version
	}
	if act.Project == "" || act.Version == "" {
		return chatPlanAction{}, fmt.Errorf("structured intent missing project or version")
	}
	if len(act.Intent.Waves) == 0 {
		return chatPlanAction{}, fmt.Errorf("structured intent missing waves")
	}
	return act, nil
}

// CheckIntentStability 连续 rounds 次请求结构化规划意图并要求每次可解析。
func CheckIntentStability(ctx context.Context, model agents.ChatModel, rounds int) error {
	if model == nil {
		return fmt.Errorf("model is nil")
	}
	if rounds <= 0 {
		rounds = intentStabilityRounds
	}
	for i := 1; i <= rounds; i++ {
		reply, err := model.Complete(ctx, intentSysPrompt, intentUserPrompt)
		if err != nil {
			return fmt.Errorf("intent round %d: %w", i, err)
		}
		if _, err := ParseStructuredIntent(reply); err != nil {
			return fmt.Errorf("intent round %d: %w", i, err)
		}
	}
	return nil
}

func extractJSONObject(s string) string {
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start >= 0 && end > start {
		return s[start : end+1]
	}
	return s
}
