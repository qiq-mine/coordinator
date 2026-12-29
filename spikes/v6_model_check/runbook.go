package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/qiq-mine/coordinator/internal/agents"
	"github.com/qiq-mine/coordinator/internal/runbook"
)

// SampleReadonlyProbe 是 V6 手册起草使用的只读探测样本（目录、服务、端口、进程）。
const SampleReadonlyProbe = `机器: gz-prod-1
OS: linux
部署目录: /srv/portal
目录结构:
  /srv/portal/releases/v1.2.2
  /srv/portal/current -> releases/v1.2.2
systemd: portal.service loaded active running
监听: 0.0.0.0:8080
进程: /srv/portal/current/portal
健康检查: http://127.0.0.1:8080/healthz`

const runbookSysPrompt = "你是部署手册起草助手。根据只读探测结果起草 Markdown 部署手册。\n" +
	"必须包含唯一代码块，开头必须是 ```yaml coordinator-runbook ，不能写成普通 ```yaml。\n" +
	"代码块内必须使用如下结构，os 必须是映射，不能写成 os: linux：\n" +
	"os:\n  linux:\n    deploy:\n      - name: 步骤名\n        run: 命令\n    verify:\n      - name: 步骤名\n        run: 命令\n    rollback:\n      - name: 步骤名\n        run: 命令\n" +
	"版本目录结构为 {{dir}}/releases/<version>/ 与 {{dir}}/current。\n" +
	"部署第一步记录当前版本到 previous.{{planID}}。下载产物必须校验 sha256。\n" +
	"回滚只切回 previous，禁止 rm -rf {{dir}} 或删除 releases/。\n" +
	"只输出手册 Markdown。"

// CheckRunbookDraft 要求模型根据只读探测样本起草的手册可通过 Parse 且无 LintSafety 严重问题。
func CheckRunbookDraft(ctx context.Context, model agents.ChatModel, osName string) error {
	if model == nil {
		return fmt.Errorf("model is nil")
	}
	if osName == "" {
		osName = "linux"
	}
	user := "只读探测结果：\n" + SampleReadonlyProbe + "\n请起草该机器对应项目的部署手册。"
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		reply, err := model.Complete(ctx, runbookSysPrompt, user)
		if err != nil {
			return fmt.Errorf("draft runbook: %w", err)
		}
		if err := ValidateDraftRunbook(reply, osName); err != nil {
			lastErr = err
			user += "\n\n上一稿无法通过解析或安全检查：" + err.Error() + "\n请严格按 ```yaml coordinator-runbook 与 os.linux 映射结构重新起草。"
			continue
		}
		return nil
	}
	return lastErr
}

// ValidateDraftRunbook 校验手册可被 runbook.Parse 解析、通过 LintSafety，并使用版本目录结构。
func ValidateDraftRunbook(markdown, osName string) error {
	doc, err := runbook.Parse(markdown, osName)
	if err != nil {
		return fmt.Errorf("runbook.Parse: %w", err)
	}
	if runbook.HasErrors(runbook.LintSafety(doc.Spec, osName)) {
		return fmt.Errorf("runbook.LintSafety reported blocking issues")
	}
	joined := specText(doc.Spec)
	if !strings.Contains(joined, "releases/") && !strings.Contains(joined, "{{dir}}/releases") {
		return fmt.Errorf("runbook does not use version directory layout {{dir}}/releases/<version>/")
	}
	if !strings.Contains(joined, "current") {
		return fmt.Errorf("runbook does not switch {{dir}}/current")
	}
	return nil
}

func specText(spec runbook.Spec) string {
	var b strings.Builder
	for _, list := range [][]runbook.Step{spec.Precheck, spec.Deploy, spec.Verify, spec.Rollback} {
		for _, st := range list {
			b.WriteString(st.Run)
			b.WriteByte('\n')
		}
	}
	return b.String()
}
