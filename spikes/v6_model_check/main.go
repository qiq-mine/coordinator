package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/qiq-mine/coordinator/internal/agents"
	"github.com/qiq-mine/coordinator/internal/redact"
)

func main() {
	os.Exit(run(os.Getenv, os.Stderr))
}

func run(getenv func(string) string, stderr interface{ Write([]byte) (int, error) }) int {
	cfg, err := LoadModelConfig(getenv)
	if err != nil {
		fmt.Fprintln(stderr, err.Error())
		return 2
	}
	scrubber := redact.NewScrubber()
	scrubber.Register(cfg.APIKey)
	model := &agents.OpenAICompatModel{
		BaseURL:  cfg.BaseURL,
		APIKey:   cfg.APIKey,
		Model:    cfg.Name,
		Thinking: cfg.Thinking,
		Scrubber: scrubber,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err := CheckToolCallStability(ctx, cfg, toolCallRounds); err != nil {
		fmt.Fprintln(stderr, scrubber.Scrub("V6 工具调用检查失败: "+err.Error()))
		return 1
	}
	if err := CheckIntentStability(ctx, model, intentStabilityRounds); err != nil {
		fmt.Fprintln(stderr, scrubber.Scrub("V6 结构化意图检查失败: "+err.Error()))
		return 1
	}
	if err := CheckRunbookDraft(ctx, model, "linux"); err != nil {
		fmt.Fprintln(stderr, scrubber.Scrub("V6 手册起草检查失败: "+err.Error()))
		return 1
	}
	fmt.Fprintf(stderr, "v6_model_check: %s；连续 %d 次工具调用 read_inventory；连续 %d 次结构化意图可解析；手册可通过 Parse 与 LintSafety\n", cfg.PublicSummary(), toolCallRounds, intentStabilityRounds)
	return 0
}
