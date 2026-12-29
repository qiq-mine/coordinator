package executor

import (
	"context"
	"errors"
	"time"

	"github.com/qiq-mine/coordinator/internal/plan"
)

// ErrProjectBusy 表示同一项目已有正在运行的执行或已批准占位。
var ErrProjectBusy = plan.ErrProjectBusy

// ErrShuttingDown 表示协调端正在优雅停机，不再接收新的执行。
var ErrShuttingDown = errors.New("coordinator is shutting down")

const (
	VerdictPass  = "pass"
	VerdictFail  = "fail"
	VerdictDoubt = "doubt"
)

// Verdict 描述验证判定智能体的结论。
type Verdict struct {
	Status      string `json:"status"`
	Reason      string `json:"reason"`
	RawEvidence string `json:"rawEvidence,omitempty"`
}

// VerifyRequest 传递给判定智能体的脱敏验证请求。
type VerifyRequest struct {
	PlanID   string
	Project  string
	WaveName string
	Server   string
	Criteria string
	Output   string
	ExitCode int
}

// Verifier 是验证判定智能体的接口；错误或超时一律兜底为 doubt。
type Verifier interface {
	Judge(ctx context.Context, req VerifyRequest) (Verdict, error)
}

// DoubtVerifier 在未配置判定模型时一律返回 doubt，触发停下与回滚（生产默认安全兜底）。
type DoubtVerifier struct{}

func (DoubtVerifier) Judge(context.Context, VerifyRequest) (Verdict, error) {
	return Verdict{Status: VerdictDoubt, Reason: "验证判定模型未配置，按安全策略兜底为 doubt"}, nil
}

// PassThroughVerifier 在无模型配置时对已通过硬门控的步骤返回 pass（仅用于显式测试替身，严禁作为生产默认）。
type PassThroughVerifier struct{}

func (PassThroughVerifier) Judge(context.Context, VerifyRequest) (Verdict, error) {
	return Verdict{Status: VerdictPass, Reason: "硬门控通过"}, nil
}

// RunRecord 描述一次执行记录（plan_runs 表）。
type RunRecord struct {
	ID         string    `json:"id"`
	PlanID     string    `json:"planId"`
	Project    string    `json:"project"`
	Status     string    `json:"status"`
	Phase      string    `json:"phase"`
	Error      string    `json:"error,omitempty"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt,omitempty"`
	DurationMs int64     `json:"durationMs"`
}

// StepRecord 描述单步执行日志（run_steps 表）。
type StepRecord struct {
	ID            int64     `json:"id"`
	RunID         string    `json:"runId"`
	PlanID        string    `json:"planId"`
	WaveIndex     int       `json:"waveIndex"`
	Server        string    `json:"server"`
	Phase         string    `json:"phase"`
	StepName      string    `json:"stepName"`
	Command       string    `json:"command"`
	DeployStarted bool      `json:"deployStarted"`
	Irreversible  bool      `json:"irreversible,omitempty"`
	Status        string    `json:"status"`
	ExitCode      int       `json:"exitCode"`
	TimedOut      bool      `json:"timedOut"`
	Output        string    `json:"output"`
	Verdict       string    `json:"verdict,omitempty"`
	VerdictReason string    `json:"verdictReason,omitempty"`
	DurationMs    int64     `json:"durationMs"`
	CreatedAt     time.Time `json:"createdAt"`
}

// Hooks 允许 B 段（经验沉淀、诊断等）订阅执行生命周期而无需反向依赖。
type Hooks struct {
	OnHalted           func(ctx context.Context, p *plan.Plan, phase, reason string)
	OnSucceeded        func(ctx context.Context, p *plan.Plan, duration time.Duration)
	OnFailed           func(ctx context.Context, p *plan.Plan, phase, reason string)
	OnRestartRecovered func(ctx context.Context, plans []*plan.Plan)
}
