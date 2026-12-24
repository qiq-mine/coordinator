package patrol

import (
	"context"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/observe"
	"github.com/qiq-mine/coordinator/internal/probe"
	"github.com/qiq-mine/coordinator/internal/redact"
	"github.com/qiq-mine/coordinator/internal/suggest"
)

// EnrichFunc 在非断连异常（如 unhealthy）时可选附加现场只读排查证据。
type EnrichFunc func(ctx context.Context, cell inventory.CellView, report probe.CellReport) []string

// Summary 描述单次巡检的统计摘要。
type Summary struct {
	StartedAt       time.Time `json:"startedAt"`
	FinishedAt      time.Time `json:"finishedAt"`
	ProbedCells     int       `json:"probedCells"`
	SkippedProjects int       `json:"skippedProjects"`
	Created         int       `json:"created"`
	Resolved        int       `json:"resolved"`
}

// Config 汇总巡检器依赖。
type Config struct {
	Interval       time.Duration
	Inventory      *inventory.Manager
	Prober         *probe.Prober
	Observe        *observe.Store
	Suggest        *suggest.Store
	ActiveProjects func() map[string]bool
	Enrich         EnrichFunc
	OnUpdated      func(Summary)
	Scrubber       *redact.Scrubber
}

// Patrol 负责定时只读巡检与维护建议生成（严禁执行任何修改目标机器的操作）。
type Patrol struct {
	cfg     Config
	runMu   sync.Mutex
	mu      sync.Mutex
	lastRun time.Time
}

// New 创建 Patrol 调度器。
func New(cfg Config) *Patrol {
	if cfg.Interval <= 0 {
		cfg.Interval = 30 * time.Minute
	}
	if cfg.Scrubber == nil {
		cfg.Scrubber = redact.NewScrubber()
	}
	return &Patrol{cfg: cfg}
}

// LastRun 返回最近一次巡检完成时间。
func (p *Patrol) LastRun() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastRun
}

// Start 启动后立即执行一次巡检，然后按 Interval 定时运行，直到 ctx 取消。
// 同一时刻仅允许一轮巡检执行，单轮失败会记录脱敏日志而不会静默丢弃。
func (p *Patrol) Start(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	p.runAndLog(ctx)

	ticker := time.NewTicker(p.cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.runAndLog(ctx)
		}
	}
}

func (p *Patrol) runAndLog(ctx context.Context) {
	if _, err := p.RunOnce(ctx); err != nil {
		log.Printf("patrol run failed: %s", p.cfg.Scrubber.Scrub(err.Error()))
	}
}

// RunOnce 执行一次完整只读巡检：
// 1. 严格跳过 executor.ActiveProjects() 中 running 的项目（不写观测、不报异常）；
// 2. 探测结果写入 observe.Store；
// 3. 检测 unreachable、unhealthy、disk_high(>90%)、非灰度多机 version_drift、old_releases(>keepReleases)；
// 4. 对连续 2 次巡检恢复正常的建议自动置 resolved。
func (p *Patrol) RunOnce(ctx context.Context) (Summary, error) {
	p.runMu.Lock()
	defer p.runMu.Unlock()

	sum := Summary{StartedAt: time.Now().UTC()}
	defer func() {
		sum.FinishedAt = time.Now().UTC()
		p.mu.Lock()
		p.lastRun = sum.FinishedAt
		p.mu.Unlock()
	}()

	if p.cfg.Inventory == nil || p.cfg.Inventory.Current() == nil || p.cfg.Prober == nil {
		return sum, nil
	}
	inv := p.cfg.Inventory.Current()

	activeProjects := map[string]bool{}
	if p.cfg.ActiveProjects != nil {
		activeProjects = p.cfg.ActiveProjects()
	}

	skippedProjects := map[string]bool{}
	var cellsToProbe []inventory.CellView
	for _, d := range inv.Deployments {
		if activeProjects[d.Project] {
			skippedProjects[d.Project] = true
			continue
		}
		key := inventory.CellKey{Project: d.Project, Server: d.Server}
		cv, ok := p.cfg.Inventory.CellByKey(key)
		if !ok {
			continue
		}
		cellsToProbe = append(cellsToProbe, cv)
	}
	sum.SkippedProjects = len(skippedProjects)

	reports := p.cfg.Prober.ProbeCells(ctx, cellsToProbe)
	sum.ProbedCells = len(reports)

	// 脱敏报错并写入 observations
	for i := range reports {
		reports[i].Error = p.cfg.Scrubber.Scrub(reports[i].Error)
	}
	if p.cfg.Observe != nil && len(reports) > 0 {
		if err := p.cfg.Observe.Upsert(ctx, reports); err != nil {
			return sum, fmt.Errorf("patrol upsert observations: %w", err)
		}
	}

	if p.cfg.Suggest == nil {
		return sum, nil
	}

	activeKeys := make(map[string]bool)
	// 若项目本轮被跳过（正在执行），保留其已有未恢复建议的 key，避免误判为已恢复
	if len(skippedProjects) > 0 {
		if existing, err := p.cfg.Suggest.List(ctx, "", 500); err == nil {
			for _, s := range existing {
				if s.Status != suggest.StatusResolved && skippedProjects[s.Project] {
					activeKeys[s.DedupeKey] = true
				}
			}
		}
	}

	// 按项目收集非灰度机器的版本，用于多机版本不一致检测
	prodVersions := make(map[string]map[string][]string) // project -> version -> []server

	record := func(in suggest.Input) {
		in.Detail = p.cfg.Scrubber.Scrub(in.Detail)
		for i := range in.Evidence {
			in.Evidence[i] = p.cfg.Scrubber.Scrub(in.Evidence[i])
		}
		key := suggest.DedupeKey(in.Kind, in.Project, in.Server)
		activeKeys[key] = true
		created, err := p.cfg.Suggest.Upsert(ctx, in)
		if err == nil && created {
			sum.Created++
		}
	}

	for i, cv := range cellsToProbe {
		rep := reports[i]
		project := cv.Key.Project
		server := cv.Key.Server

		// 1. 连不上
		if rep.Status == probe.StatusUnreachable {
			record(suggest.Input{
				Kind:     suggest.KindUnreachable,
				Project:  project,
				Server:   server,
				Severity: "error",
				Title:    fmt.Sprintf("%s 在 %s 无法连接", project, server),
				Detail:   rep.Error,
				Evidence: nonEmptySlice(rep.Error),
			})
			continue
		}

		// 2. 不健康（非断连异常，可调用 EnrichFunc 附加排查证据）
		if rep.Status == probe.StatusUnhealthy {
			ev := []string{
				fmt.Sprintf("status=%s version=%s service=%s", rep.Status, rep.Version, rep.ServiceStatus),
			}
			if rep.Error != "" {
				ev = append(ev, rep.Error)
			}
			if p.cfg.Enrich != nil {
				ev = append(ev, p.cfg.Enrich(ctx, cv, rep)...)
			}
			record(suggest.Input{
				Kind:     suggest.KindUnhealthy,
				Project:  project,
				Server:   server,
				Severity: "error",
				Title:    fmt.Sprintf("%s 在 %s 健康检查异常", project, server),
				Detail:   fmt.Sprintf("当前状态 %s，服务状态 %s，版本 %s", rep.Status, rep.ServiceStatus, rep.Version),
				Evidence: ev,
			})
		}

		// 3. 磁盘 > 90%
		if rep.DiskUsedPct > 90 {
			record(suggest.Input{
				Kind:     suggest.KindDiskHigh,
				Project:  project,
				Server:   server,
				Severity: "warning",
				Title:    fmt.Sprintf("%s 在 %s 磁盘使用率过高（%d%%）", project, server, rep.DiskUsedPct),
				Detail:   fmt.Sprintf("目录 %s 所在分区已用 %d%%（阈值 90%%）", cv.Deployment.Dir, rep.DiskUsedPct),
				Evidence: []string{fmt.Sprintf("disk_used_pct=%d%% dir=%s", rep.DiskUsedPct, cv.Deployment.Dir)},
			})
		}

		// 4. 记录非灰度机器版本
		if !slices.Contains(cv.EffectiveTags, "灰度") && rep.Version != "" && rep.Version != probe.StatusUnknown {
			if prodVersions[project] == nil {
				prodVersions[project] = make(map[string][]string)
			}
			prodVersions[project][rep.Version] = append(prodVersions[project][rep.Version], server)
		}

		// 5. 超出 keepReleases 的多余旧版本目录（只提建议，绝不自动删除）
		keep := cv.Deployment.KeepReleases
		if keep < 1 {
			keep = 3
		}
		if len(rep.Releases) > keep {
			extra := len(rep.Releases) - keep
			record(suggest.Input{
				Kind:     suggest.KindOldReleases,
				Project:  project,
				Server:   server,
				Severity: "info",
				Title:    fmt.Sprintf("%s 在 %s 有 %d 个多余旧版本目录", project, server, extra),
				Detail:   fmt.Sprintf("保留策略 keepReleases=%d，当前共 %d 个版本目录（仅提清理建议，不会自动删除）", keep, len(rep.Releases)),
				Evidence: []string{"releases: " + strings.Join(rep.Releases, ", ")},
			})
		}
	}

	// 同项目多机版本不一致（已排除灰度标签）
	for project, byVer := range prodVersions {
		if len(byVer) <= 1 {
			continue
		}
		var parts []string
		for ver, servers := range byVer {
			sort.Strings(servers)
			parts = append(parts, fmt.Sprintf("%s: %s", ver, strings.Join(servers, ", ")))
		}
		sort.Strings(parts)
		record(suggest.Input{
			Kind:     suggest.KindVersionDrift,
			Project:  project,
			Server:   "",
			Severity: "warning",
			Title:    fmt.Sprintf("%s 多台非灰度机器版本不一致", project),
			Detail:   strings.Join(parts, "；"),
			Evidence: parts,
		})
	}

	resolved, err := p.cfg.Suggest.AutoResolveMissing(ctx, activeKeys, 2)
	if err != nil {
		return sum, fmt.Errorf("patrol auto resolve: %w", err)
	}
	sum.Resolved = resolved
	if p.cfg.OnUpdated != nil {
		p.cfg.OnUpdated(sum)
	}
	return sum, nil
}

func nonEmptySlice(s string) []string {
	if strings.TrimSpace(s) == "" {
		return []string{}
	}
	return []string{s}
}
