package channel

import (
	"context"
	"errors"
	"time"
)

// ErrHostKeyMismatch 表示 SSH 主机指纹与 known_hosts 记录不一致，拒绝连接。
var ErrHostKeyMismatch = errors.New("ssh host key mismatch")

// ErrInvestigateDisabled 表示当前配置禁用了现场排查。
var ErrInvestigateDisabled = errors.New("investigate mode disabled")

// ExecResult 描述一次远端命令执行结果。
type ExecResult struct {
	Output   string        `json:"output"`
	ExitCode int           `json:"exitCode"`
	TimedOut bool          `json:"timedOut"`
	Duration time.Duration `json:"duration"`
}

// Channel 抽象执行固定命令的通道（SSH / opencode）。
type Channel interface {
	Exec(ctx context.Context, cmd string, timeout time.Duration) (ExecResult, error)
}

// Report 描述一次只读现场排查的回报结果。
type Report struct {
	Summary  string   `json:"summary"`
	Evidence []string `json:"evidence"`
	Mode     string   `json:"mode"`
}

// Investigator 抽象可插拔的现场只读排查能力。
type Investigator interface {
	Investigate(ctx context.Context, question string) (Report, error)
}

// DisabledInvestigator 在排查关闭时返回明确错误。
type DisabledInvestigator struct{}

func (DisabledInvestigator) Investigate(context.Context, string) (Report, error) {
	return Report{Mode: "disabled"}, ErrInvestigateDisabled
}
