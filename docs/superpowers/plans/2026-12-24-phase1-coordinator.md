# coordinator 第一阶段模块化实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 分两段交付第一阶段 `coordinator`。**A 段（发布闭环，M0–M10）**：清单 → 首次接入/出计划 → 批准 → 产物分发执行 → 自动回滚 → 诊断 → Claude Code 风格 Web 控制台（流式对话 + 高密度看板）→ 单二进制组装验收。**B 段（运维增强，M11–M13）**：巡检与维护建议、经验沉淀、opencode 现场排查。

**Architecture:** 单一 Go 进程。推理交给 Google ADK Go v2（总管、规划、验证判定、诊断），改动机器只能由纯 Go 确定性执行器执行人批准、按规范化 SHA-256 锁定的完整快照。规划智能体只出结构化意图，标准步骤由程序从部署手册安全渲染。产物靠目标机**拉取**：协调端经通道下发锁定的下载命令，目标机自取并校验 sha256，部署和回滚都是切换版本目录。通道层封装 SSH（TOFU）与 opencode（只当命令通道），支持 Linux 和 Windows。业务数据和观测数据存 `coordinator.db`，ADK 会话存 `adk_sessions.db`；清单、手册、经验存独立 GitLab 仓库，git 操作串行化。前端采用 `Vite + React 19 + TypeScript + Tailwind CSS v4 + HeroUI v3`，严格遵循根目录 `DESIGN.md` 的 Claude / Claude Code 视觉系统，构建静态产物由 Go `//go:embed` 打进同一二进制（不引入 A2UI）。

**Tech Stack:** Go 1.26（跟随 ADK）、`google.golang.org/adk/v2`（v2.11.0+）、`github.com/glebarez/sqlite`、`golang.org/x/crypto/ssh`、`gopkg.in/yaml.v3`、系统 `git`；前端 Node 22+ / `pnpm`、`Vite 6`、`React 19`、`TypeScript`、`Tailwind CSS v4`、`@heroui/react` v3 + `@heroui/styles` v3、`Vitest`。

**Spec:**
- 需求：[docs/requirements.md](../../requirements.md)
- 设计：[docs/design.md](../../design.md)（第 10、15 节为前端规范、模块划分与验收来源）
- 前端视觉系统：[DESIGN.md](../../../DESIGN.md)（Claude 设计系统 Token 与排版规范）

## Global Constraints

- **只读智能体边界**：ADK 智能体严禁挂载任何修改目标机器的工具；修改机器只能经 `ApprovePlan` → `executor.Engine.Execute`。
- **口令零泄漏**：写操作口令只在 HTTP 层用 `crypto/subtle.ConstantTimeCompare` 校验，经 `context.Context` 传 `auth.Principal`；严禁进入 URL query、工具参数、模型上下文、日志或 git 仓库。共用口令下 `ApprovedBy` 记为「口令持有人 + 来源 IP」。
- **凭据引用**：清单凭据只允许 `env:VAR` / `file:/path`；解析值、GitLab token、模型 key、产物存储凭据启动时注册进 `redact.Scrubber`。目标机的产物下载凭据预置在目标机上，命令里只引用，绝不出现值。
- **锁定快照不可变**：`Plan.Hash` 覆盖 `Project`、`Ref`、`Version`、`Basis`、`Waves`（展开目标与渲染后命令）、`Untouched`、`FailurePlan`、`Deviations`、`Artifact`、`Irreversible`、`Impact`、`RunbookDraft`；执行器只执行快照内的命令，绝不重新读手册或清单。
- **产物拉取不推送**：协调端和 opencode 通道都不传大文件；产物下载必须续传 + sha256 校验，不一致即步骤失败。不在正式机上构建，`build.where: target` 只作兜底且必须进 `Risks`。
- **版本目录回滚**：目标机结构 `{{dir}}/releases/<version>/` + `{{dir}}/current`；部署第一步记录当前指向，回滚只切回，不删版本目录；首次部署无上一版时回滚显式失败进 `failed`。
- **回滚不了的步骤**：标 `irreversible: true` 的步骤必须在计划 `Irreversible` 中写明失败处理，否则进不了 `pending_approval`；这类步骤不在自动回滚范围内。
- **五类计划外必停**：(1) 步骤非零退出或验证 fail；(2) 执行前复核与 `Basis` 不一致（不回滚）；(3) 通道连不上；(4) 单步超时或总耗时 `max(2*estimated, minThreshold)`；(5) 判定 `doubt`。
- **回滚隔离与重启安全**：回滚用独立 `context.WithTimeout(context.Background(), rollbackTimeout)`；只回滚当前波次 `deploy_started=true` 的机器；重启后 `running` 一律置 `halted(process_restarted)`，不续跑。
- **观测不进 Git**：版本、健康、磁盘、服务状态写 `observations` 表；清单仓库只放人填内容、手册、经验。
- **排查默认只读白名单**：`COORDINATOR_INVESTIGATE_MODE` 默认 `allowlist`；`opencode` 模式只在 B 段按 V4 结论启用，且目标机须以只读账号运行。
- **前端与视觉边界**：严格遵守根目录 `DESIGN.md`（暖米色画布 `#faf9f5` / 卡片 `#efe9de` + `1px #e6dfd8` hairline + 深色代码/终端窗 `#181715`/`#1f1e1b`/`#252320` + 稀缺珊瑚橙 `#cc785c` 主按钮；标题衬线体 400 字重负字距、正文 `Inter`、代码与命令 `JetBrains Mono`；禁用重阴影、蓝紫渐变与浮夸弹跳动画）。不使用 Next.js、Node 运行时或 A2UI。
- **阶段范围**：只做第一阶段；不做插件体系、多租户、项目仓库克隆、CI 触发、Electron 打包等第二/三阶段内容（看板「待评审」仅占位）。

## Review Focus

1. **命令注入与路径穿越**：`ref`/`version` 含 `; rm -rf /`、以 `-` 开头或含 `/`；`dir` 为 `/` 或含 `..`；`healthUrl`/`artifactUrl` 用 `file://` 或带换行；`artifactSha256` 非 64 位十六进制 → M4 渲染器在进入 `Plan` 前拒绝。
2. **产物被替换或下载不完整**：产物存储上的文件在批准后被替换、下载中断后续传拼出坏文件 → M2 下载命令 sha256 校验失败即非零退出；M6 集成测试验证进入停下回滚。
3. **回滚切错或删库**：部署在下载阶段就失败（尚未切换）、首次部署无上一版、`previous.<planID>` 缺失 → M4 模板 + M6 测试验证：未切换时回滚是幂等的切回原版本；无上一版时显式 `failed`，不删除任何目录。
4. **stdout 伪造退出码与超时后回滚竞态**：输出含 `__RC__=0` 而实际退出 1；超时 cancel 后立即回滚 → M2 随机 nonce 标记 + M6 独立 `ctx` 回滚。
5. **并发批准、口令缺失与重启中断**：并发批准同一 `planID`；对话绕过 HTTP 鉴权触发 `approve_plan`；deploy 中途崩溃 → M5 恰好一次批准成功、无 `auth.Principal` 被拒；M6 启动恢复置 `halted(process_restarted)`。
6. **前端视觉跑偏与卡片不一致**：直接使用 HeroUI 默认圆角/阴影/蓝色主题偏离 `DESIGN.md`，或对话内联卡片与右侧看板展示的命令/哈希不一致 → M9 强制映射 `DESIGN.md` Token，对话内联与看板复用同一个 `<PlanCard />` 渲染后端锁定快照 JSON。
7. **（B 段）巡检撞上灰度与告警风暴**：`running` 项目被巡检误报；同一异常重复建建议 → M11 跳过 `running` 项目、`dedupe_key` 只累加计数。

---

## 模块总览

| 段 | 模块 | 目录 / 包 | 依赖 | 并行 |
| --- | --- | --- | --- | --- |
| A | **M0** 骨架与验证原型 | `internal/{config,redact,auth,store}`, `spikes/` | 无 | 起点；V6 最先 |
| A | **M1** 清单仓库 | `internal/inventory` | M0 | 与 M2、M4 并行 |
| A | **M2** 通道层与产物元数据 | `internal/channel`, `internal/artifact` | M0（opencode 依赖 V3，拉取来源依赖 V7） | 与 M1、M4 并行 |
| A | **M3** 只读探测、观测与白名单 | `internal/probe`, `internal/observe`, `internal/channel/investigate_allowlist.go` | M1, M2 | M1+M2 后 |
| A | **M4** 部署手册与安全模板 | `internal/runbook` | M0 | 与 M1、M2 并行 |
| A | **M5** 计划核心 | `internal/plan` | M1, M3, M4 | — |
| A | **M6** 确定性执行器 | `internal/executor` | M1, M2, M3, M5 | 可用 fake Verifier 先行 |
| A | **M7** ADK 智能体与工具 | `internal/tools`, `internal/agents` | M1, M3–M6 + V6 | M6 后 |
| A | **M8** Web API、鉴权与 SSE | `internal/web` | M3, M5–M7 | M7 后（API 契约确定后 M9 可并行） |
| A | **M9** Claude Code 风格前端控制台 | `web/`（React 19 + Tailwind v4 + HeroUI v3） | `DESIGN.md` + M8 契约 | 可与 M7/M8 并行开发 UI 组件 |
| A | **M10** 组装、单二进制打包与 A 段验收 | `cmd/coordinator`, `web/embed.go`, `deploy/` | M0–M9 | A 段收尾 |
| B | **M11** 巡检与维护建议 | `internal/patrol`, `internal/suggest`, `web/` 建议面板 | A 段 | 与 M12、M13 并行 |
| B | **M12** 经验沉淀 | `internal/knowledge` | A 段 | 与 M11、M13 并行 |
| B | **M13** opencode 现场排查 | `internal/channel/investigate_opencode.go` | A 段 + V4 | 与 M11、M12 并行 |

---

# 第一阶段 A：发布闭环

### M0: 工程骨架、横切基础与验证原型

**Files:**
- Create: `go.mod`, `Makefile`, `.env.example`
- Create: `internal/config/config.go`, `internal/config/config_test.go`
- Create: `internal/redact/redact.go`, `internal/redact/redact_test.go`
- Create: `internal/auth/auth.go`, `internal/auth/auth_test.go`
- Create: `internal/store/sqlite.go`, `internal/store/migrations.go`, `internal/store/sqlite_test.go`
- Create: `spikes/README.md`（V6/V3/V7 结论与原型说明；结论写回 `docs/design.md` §14）

**Interfaces:**
- Produces:
  - `config.Config` & `config.LoadFromEnv() (Config, error)`（`ListenAddr`, `DataDir`, `InventoryRepoURL`, `GitLabToken`, `ModelBaseURL`, `ModelAPIKey`, `ModelName`, `OperatorToken`, `ArtifactStoreURL`, `ArtifactStoreCredential`, `InvestigateMode`（默认 `allowlist`）, `PatrolInterval`, `MinWatchdogThreshold`, `StepDefaultTimeout`, `RollbackTimeout`）
  - `redact.Scrubber`: `NewScrubber()`, `Register(secret string)`, `Scrub(string) string`, `TailLines(input string, maxLines, maxBytes int) string`
  - `auth.Principal{Actor, SourceIP string, Authenticated bool}` & `WithPrincipal`, `FromContext`, `RequireAuthenticated(ctx) error`, `ConstantTimeMatch(provided, expected string) bool`
  - `store.Open(dbPath string) (*sql.DB, error)`（`WAL`、`foreign_keys=ON`、`_busy_timeout=5000`）& `store.Migrate(ctx, db) error`

- [ ] **Step 1: 初始化模块**：`go mod init github.com/qiq-mine/coordinator`，`Makefile`（`test`/`vet`/`web-build`/`build`），`.env.example`。
- [ ] **Step 2: `internal/config`**：`TestLoadFromEnv_DefaultsAndRequired`（缺必填报错；默认 `PatrolInterval=30m`、各超时 `5m`、`InvestigateMode=allowlist`），红 → 绿。
- [ ] **Step 3: `internal/redact`**：`TestScrub_SecretsAndPatterns`（注册值、`Bearer`、`glpat-`、`sk-`、私钥块 → `[REDACTED]`；短于 6 字节不替换）、`TestTailLines_TruncatesByBytesAndLines`。
- [ ] **Step 4: `internal/auth`**：`TestConstantTimeMatch`、`TestRequireAuthenticated`（无 Principal 返回 `auth.ErrUnauthorized`）。
- [ ] **Step 5: `internal/store`**：版本化 `schema_migrations`；基础表 `known_hosts`、`plans`、`plan_runs`、`run_steps`、`observations`，后续模块追加迁移。`TestOpenAndMigrate_WALAndIdempotent`。
- [ ] **Step 6: 验证原型（Gate，结论写回 design §14）**
  - **V6（阻断，最先做）**：选定模型在 `openaimodel` Chat Completions 下连续 10 次工具调用与 `ResponseSchema` 稳定；给一台机器的只读探测结果，能起草出可解析的部署手册。不过就换模型，不往下做 M7。
  - **V3**：内部机 opencode 实际版本，`/session`、`/session/:id/shell`、abort、鉴权方式与响应样例。
  - **V7**：每台内部机能否 HTTP 访问 GitLab / 协调端 / 其他内网存储；Windows 内部机出网与代理；现有 Jenkins 如何把文件送进内部机。据此定 A 段产物存储（未定前用可配置的 `ArtifactStoreURL`）。
  - V4 推迟到 B 段；V1、V2 非阻塞；V5 已移除。
- [ ] **Step 7: 模块验证**：运行 `go test -race ./internal/... && go vet ./...`，确认全部通过。

---

### M1: 清单仓库（`internal/inventory`）

**Files:**
- Create: `internal/inventory/schema.go`, `git.go`, `store.go`, `inventory_test.go`

**Interfaces:**
- Consumes: `redact.Scrubber`
- Produces:
  - `inventory.Inventory`, `Server`, `Project`, `BuildSpec{Where /* ci|packer|target */, Command, Artifact string}`, `ProbeSpec{VersionCmd string}`, `Deployment{..., KeepReleases int}`（**无 `Observed`**）
  - `inventory.GitRepo`: `Pull`, `CommitAndPush(ctx, paths []string, msg string)`, `ReadFile`, `WriteFile`（内部 `sync.Mutex`；`GIT_ASKPASS` 注入 token；冲突时 `rebase --abort` + 复位并返回 `ErrConflict`）
  - `inventory.Manager`: `Load(ctx) (*Inventory, error)`, `CommitRunbook(ctx, project string, content []byte, planID string) error`, `CellByKey(CellKey) (CellView, bool)`, `EffectiveTags(CellKey) []string`
  - `inventory.Validate(inv *Inventory) error`（引用完整性、枚举、凭据前缀、`build.where` 枚举且非 `target` 时必须有 `artifact`、`keepReleases ≥ 1`，带字段路径与行号）

- [ ] **Step 1: 校验失败测试**：引用不存在的 server/project、非法枚举、明文凭据、`build.where=ci` 缺 `artifact`、`keepReleases=0`、缺必填、`EffectiveTags` 继承/覆盖；YAML 中出现 `observed` 字段时报「观测数据不在清单里」。
- [ ] **Step 2: 实现 `schema.go` 与 `Validate`**：`go test ./internal/inventory -run TestValidate -v`。
- [ ] **Step 3: `GitRepo` 集成测试（本地 bare 仓库）**：多 goroutine 并发写清单仓库无 `index.lock` 冲突；远端先推进造成冲突时恢复干净工作区并返回 `ErrConflict`；`.git/config` 不含 token。
- [ ] **Step 4: 实现 `git.go`、`store.go`**：`TestCommitRunbook`（写回手册的日志信息含 planID）。
- [ ] **Step 5: 模块验证**：运行 `go test -race ./internal/inventory -v`，确认全部通过。

---

### M2: 通道层与产物元数据（`internal/channel` + `internal/artifact`）

**Files:**
- Create: `internal/channel/types.go`, `creds.go`, `wrapper.go`, `known_hosts.go`, `ssh.go`, `opencode.go`, `registry.go`, `channel_test.go`
- Create: `internal/artifact/artifact.go`, `internal/artifact/artifact_test.go`

**Interfaces:**
- Consumes: `inventory.Server`, `redact.Scrubber`, `*sql.DB`
- Produces:
  - `channel.ExecResult{Output string, ExitCode int, TimedOut bool, Duration time.Duration}`
  - `channel.Channel`: `Exec(ctx, cmd string, timeout time.Duration) (ExecResult, error)`
  - `channel.Investigator`: `Investigate(ctx, question string) (Report, error)`（本模块只提供 `DisabledInvestigator`）
  - `channel.CredentialResolver`, `channel.Registry`（`ForServer`, `InvestigatorForServer`）, `channel.KnownHostsStore`（`VerifyOrRecord`, `Reset`, `List`）
  - `channel.WrapLinux`, `channel.WrapWindows`, `channel.ParseExitCode(raw, nonce)`
  - `artifact.Meta{URL, SHA256 string, Size int64, Source string}`
  - `artifact.Resolve(ctx, project inventory.Project, version string) (Meta, error)`（只读取产物存储上的元数据：HEAD 或旁路 `.sha256` 文件；**不下载产物本体**）
  - `artifact.ValidateMeta(Meta) error`（URL 限 http/https、sha256 为 64 位十六进制、Size > 0）

- [ ] **Step 1: 包装与退出码测试**：Linux 退出 0/42；**stdout 打印 `__RC__=0` 但实际退出 1** 不被伪造；Windows UTF-16LE Base64 解码后含 UTF8 输出编码、`$ErrorActionPreference='Stop'`、`$LASTEXITCODE` 与 nonce。
- [ ] **Step 2: 实现 `types.go`、`creds.go`、`wrapper.go`**。
- [ ] **Step 3: `known_hosts.go` 与 `ssh.go`**：mock SSH server 测试 TOFU 记录、一致放行、变化拒绝 `ErrHostKeyMismatch`、`Reset`、私钥登录、超时、keepalive。
- [ ] **Step 4: `opencode.go`**（按 V3）：`httptest.Server` 测试建会话 → shell 接口（不经模型）→ 解析 nonce 退出码 → 超时调 abort 并 `TimedOut=true` → 鉴权失败返回脱敏错误。
- [ ] **Step 5: `internal/artifact`**：`TestResolve_ReadsMetaWithoutDownloading`（`httptest` 断言没有对产物本体发 GET）、`TestValidateMeta` 覆盖非法 URL / sha256 / 大小。
- [ ] **Step 6: `registry.go`**：按 `access.type` 选通道。
- [ ] **Step 7: 模块验证**：运行 `go test -race ./internal/channel ./internal/artifact -v`，确认全部通过。

---

### M3: 只读探测、观测数据与只读白名单

**Files:**
- Create: `internal/probe/probe.go`, `internal/probe/probe_test.go`
- Create: `internal/observe/store.go`, `internal/observe/observe_test.go`
- Create: `internal/channel/investigate_allowlist.go`, `internal/channel/investigate_allowlist_test.go`
- Modify: `internal/channel/registry.go`（`allowlist` 模式返回 `AllowlistInvestigator`）

**Interfaces:**
- Consumes: `inventory.Manager`, `channel.Registry`, `*sql.DB`
- Produces:
  - `probe.CellReport{Cell CellKey, Version, Status string, WeakVerify bool, DiskUsedPct int, ServiceStatus string, Releases []string, Error string, CheckedAt time.Time}`
  - `probe.Prober`: `ProbeCell`, `ProbeCells`（Linux/Windows 分支；`healthUrl` 有则查 HTTP，无则查端口 + 进程并 `WeakVerify=true`；版本优先 `versionCmd`，其次 `current` 指向的版本目录名，再次 git，都不行标 `unknown`；列出 `releases/` 下版本目录）
  - `observe.Store`: `Upsert(ctx, reports []probe.CellReport) error`, `Latest(ctx) (map[CellKey]probe.CellReport, error)`, `History(ctx, cell CellKey, limit int)`
  - `channel.AllowlistInvestigator`（只放行程序校验的只读命令，拒绝 `;`、`&&`、`||`、`>`、`>>`、`$()`、反引号及危险参数，逐条经 `Channel.Exec` 执行并汇总脱敏证据）

- [ ] **Step 1: `probe_test.go`（fake channel）**：有/无 `healthUrl`、Windows 解析、`versionCmd` 覆盖、`current` 软链接/junction 取版本、`unknown`、磁盘 > 90%、版本目录列表。
- [ ] **Step 2: 实现 `internal/probe`**。
- [ ] **Step 3: `internal/observe`**：`TestUpsertAndLatest`（同格子覆盖最新、历史可查）、迁移追加 `observations` 索引。
- [ ] **Step 4: 白名单测试与实现**：放行 `systemctl status portal`、`tail -n 100 /var/log/portal.log`、`ss -tulpn`、`Get-Service portal`、`readlink /srv/portal/current`；拒绝 `cat /etc/hostname > /tmp/pwn`、`echo $(touch /tmp/pwn)`、`find / -delete`、`sed -i 's/a/b/' x`、`rm -rf /`。
- [ ] **Step 5: 模块验证**：运行 `go test -race ./internal/probe ./internal/observe ./internal/channel -v`，确认全部通过。

---

### M4: 部署手册与安全模板引擎（`internal/runbook`）

**Files:**
- Create: `internal/runbook/schema.go`, `parser.go`, `render.go`, `lint.go`, `store.go`, `runbook_test.go`
- Create: `internal/runbook/testdata/release_dir_linux.md`, `release_dir_windows.md`（design §5 示例手册，作为黄金样例）

**Interfaces:**
- Consumes: `inventory.GitRepo`, `inventory.CellView`
- Produces:
  - `runbook.Step{Name, Run string, Timeout time.Duration, Irreversible bool}`
  - `runbook.Spec{Precheck, Deploy, Verify, Rollback []Step}`, `runbook.Document{Project, OS, RawMarkdown string, Spec Spec}`
  - `runbook.Vars{Dir, Port, Service, Ref, Version, HealthURL, PreviousVersion, PlanID, ArtifactURL, ArtifactSHA256 string}`
  - `runbook.Parse(markdown, osName string) (*Document, error)`（只认 ` ```yaml coordinator-runbook ` 块；单 OS 或 `os:` 分节；必填区块非空；解析 `irreversible`）
  - `runbook.RenderSpec(spec Spec, vars Vars, osName string) (Spec, error)`（白名单变量 + 格式校验 + 按 OS single-quote；残留 `{{` 拒绝）
  - `runbook.LintSafety(spec Spec, osName string) []LintIssue`（严重：回滚中出现 `rm -rf {{dir}}` / `Remove-Item -Recurse {{dir}}`、回滚删除 `releases/`；警告：部署第一步未记录当前版本、下载未校验 sha256）
  - `runbook.Store`: `Load(project, osName string) (*Document, error)`

- [ ] **Step 1: 解析与 OS 选择测试**：其他 ` ```yaml ` 块不解析；`linux`/`windows` 分节；缺 `deploy`/`verify`/`rollback` 报错；`irreversible: true` 被解析。
- [ ] **Step 2: 注入拦截测试**：`ref`/`version` = `"v1.0; rm -rf /"`、`"--upload-pack=evil"`、`"a/b"` → 拒绝；`dir` = `/`、`/srv/../etc` → 拒绝；`healthUrl`/`artifactUrl` = `file:///etc/passwd` 或含换行 → 拒绝；`artifactSha256` 长度/字符非法 → 拒绝；`port = "8080; id"` → 拒绝；合法值带空格时按 POSIX / PowerShell 正确转义；残留 `{{unknown}}` → 拒绝。
- [ ] **Step 3: 黄金样例渲染测试**：`testdata` 两份手册渲染后的命令与快照一致，Linux 用 `bash -n`、Windows（环境有 `pwsh` 时）做语法检查。
- [ ] **Step 4: Lint 测试**：回滚含 `rm -rf {{dir}}` → 严重；样例手册通过。
- [ ] **Step 5: 模块验证**：运行 `go test -race ./internal/runbook -v`，确认全部通过。

---

### M5: 计划核心、校验器与锁定状态机（`internal/plan`）

**Files:**
- Create: `internal/plan/types.go`, `hash.go`, `builder.go`, `validator.go`, `diff.go`, `store.go`, `plan_test.go`

**Interfaces:**
- Consumes: `inventory.Manager`, `probe.CellReport`, `runbook.Store`, `artifact.Meta`, `auth`
- Produces:
  - `plan.Plan`（design §7.1 全字段，含 `Artifact *artifact.Meta`、`Irreversible []Irreversible{Step, Server, FailureHandling string}`）
  - `plan.Intent`（规划智能体输出：项目、ref/version、波次格子、偏离项、风险、不确定、预估、不可逆步骤的失败处理、手册草稿；不含标准命令）
  - `plan.BuildFromIntent(intent, inv, probes, rbStore, artifactMeta, depReports) (*Plan, error)`（渲染手册填 `Waves`；`Basis` 只从 `ProbeCache` 回填；`Artifact` 只从 `artifact.Resolve` 结果填入）
  - `plan.ComputeHash(p *Plan) (string, error)`
  - `plan.Validate(p, inv, depReports, now) []ValidationError`（design §6.3 全部规则，含：`Artifact` 齐全且通过 `ValidateMeta`；`build.where: target` 必须有现场构建风险；有 `Irreversible` 步骤必须逐条写失败处理；`FailurePlan` 不能只写自动回滚）
  - `plan.Diff(prev, curr *Plan) PlanDiff`
  - `plan.Store`: `CreateDraft`, `MarkPendingApproval`, `MarkBlocked`, `Supersede`, `ApprovePlan(ctx, planID, hash)`（强制 `auth.RequireAuthenticated` + 原子条件更新，记 `ApprovedBy`=口令持有人+来源 IP）, `RejectPlan`, `CancelApproved`, `ResolveFailed`, `Get`, `List`

- [ ] **Step 1: 哈希覆盖面测试**：逐一修改 `Project`、`Ref`、`Version`、`Basis`、`Waves[0].Targets[0].Dir`、某步命令、`Untouched`、`FailurePlan`、`Deviations`、`Artifact.SHA256`、`Artifact.URL`、`Irreversible`、`Impact.EstimatedDuration`、`RunbookDraft`，哈希都变；改 `Title`/`ApprovedBy` 不变。
- [ ] **Step 2: 校验器测试**：2 台正式机未分波；灰度不在第一波；缺 verify/rollback；无 `healthUrl` 未写弱验证；`Basis` 超 10 分钟；`dependsOn` 不健康无风险；`EstimatedDuration <= 0`；**`Artifact` 缺 sha256**；**`build.where: target` 无风险说明**；**含 `irreversible` 步骤却没写失败处理**；正常计划通过。
- [ ] **Step 3: 实现 `types.go`、`hash.go`、`builder.go`、`validator.go`、`diff.go`**：`TestBuildFromIntent_IgnoresModelSuppliedBasisAndArtifact`（意图里夹带伪造的版本或 sha256 被忽略）。
- [ ] **Step 4: `store.go` 并发与权限测试**：未认证 → `ErrUnauthorized`；错哈希 → `ErrHashMismatch`；10 goroutine 并发恰好 1 个成功；`approved→cancelled`、`failed→resolved`、`pending_approval→superseded`。
- [ ] **Step 5: 模块验证**：运行 `go test -race ./internal/plan -v`，确认全部通过。

---

### M6: 确定性执行器（`internal/executor`）

**Files:**
- Create: `internal/executor/types.go`, `events.go`, `engine.go`, `recovery.go`, `executor_test.go`

**Interfaces:**
- Consumes: `plan.Store`, `inventory.Manager`, `channel.Registry`, `probe.Prober`, `observe.Store`, `redact.Scrubber`, `*sql.DB`
- Produces:
  - `executor.Verdict{Status /* pass|fail|doubt */, Reason, RawEvidence string}`
  - `executor.Verifier`: `Judge(ctx, VerifyRequest) (Verdict, error)`（M7 实现；error/超时降级 `doubt`）
  - `executor.Event`, `executor.EventBus`（`Publish`, `Subscribe`）
  - `executor.Engine`: `Execute(ctx, planID) error`, `ActiveProjects() map[string]bool`, `RecoverOnStartup(ctx) ([]string, error)`, `SetHooks(Hooks{OnHalted, OnSucceeded, OnFailed})`（B 段的经验沉淀、巡检通过 Hooks 接入，执行器不直接依赖它们）

- [ ] **Step 1: 成功与互斥测试**：双波次成功 → 日志脱敏落库、`succeeded`、探测结果写 `observe.Store`、有 `RunbookDraft` 时 `CommitRunbook`；同项目并发 → `ErrProjectBusy`；不同项目可并行。
- [ ] **Step 2: 计划外与回滚测试**：
  1. 执行前复核不一致 → `halted(phase=preflight)`，不调用任何 rollback；
  2. **下载步骤 sha256 不一致**（fake channel 返回非零）→ 停下，回滚命令执行后 `current` 仍指向原版本；
  3. 第二波第一台 deploy 失败 → 只回滚该台，其他不动；
  4. `deploy_started=true` 后断连 → 仍尝试回滚；
  5. 看门狗（总耗时或单步超时）→ 主 `ctx` 取消后用独立 `ctx` 回滚成功；
  6. 判定 `doubt` 与 Verifier 故障 → 回滚并 `halted`；
  7. **首次部署无上一版**时回滚报错 → `failed`，断言没有执行任何删除命令；
  8. **已执行 `irreversible` 步骤后失败** → 只回滚可回滚部分，事件里带计划写明的失败处理，`halted`。
- [ ] **Step 3: 重启恢复测试**：`running` 计划 → `RecoverOnStartup` → `halted(process_restarted)`，不重跑 deploy，触发 `OnHalted`。
- [ ] **Step 4: 模块验证**：运行 `go test -race ./internal/executor -v`，确认全部通过。

---

### M7: ADK 智能体与工具（`internal/tools` + `internal/agents`）

**Files:**
- Create: `internal/tools/readonly.go`, `actions.go`, `probe_cache.go`, `tools_test.go`
- Create: `internal/agents/model.go`, `verifier.go`, `planner.go`, `onboarding.go`, `diagnostician.go`, `coordinator.go`, `agents_test.go`

**Interfaces:**
- Consumes: `inventory.Manager`, `probe.Prober`, `observe.Store`, `channel.Registry`（`Investigator`）, `runbook.Store`, `artifact`, `plan.Store`, `executor.Engine`, `auth`, `redact.Scrubber`
- Produces:
  - `tools.ProbeCache`（本会话真实探测结果与时间戳，供 `BuildFromIntent` 回填 `Basis`）
  - 只读工具：`read_inventory`, `read_runbook`, `probe_cells`, `investigate`（A 段为 allowlist）, `list_similar_projects`, `resolve_artifact`, `read_run_log`, `query_plans`, `query_observations`
  - 受鉴权动作工具（从 `ctx` 校验）：`approve_plan(planID)`（绑定会话最近锁定快照，不收口令和 hash）、`reject_plan(planID, reason)`
  - `agents.ToolTraceEvent{ToolName, Summary, Output string, DurationMs int64}`（流式回调给 Web 层，在对话流中展示 Claude Code 式折叠工具轨迹）
  - `agents.Runtime`: `Verifier() executor.Verifier`, `Plan(ctx, request, parentPlanID)`（校验失败最多重试 2 次，否则 `blocked`）, `Onboard(ctx, project)`（摸目标机 → 参考同类手册起草 `RunbookDraft` → 出首份计划）, `Diagnose(ctx, planID)`, `ChatStream(ctx, sessionID, text, onEvent)`
  - 会话用独立 `adk_sessions.db`；产出的计划附带确定性计划卡片 JSON 事件，由前端在对话流内联渲染 `<PlanCard />`。

- [ ] **Step 1: 工具测试**：只读工具输出脱敏且截断；`probe_cells` 写 `ProbeCache`；无 Principal 调 `approve_plan`/`reject_plan` 被拒；`approve_plan` 无口令/hash 参数；多份待批计划未指明 ID 返回歧义提示。
- [ ] **Step 2: 实现 `internal/tools`**。
- [ ] **Step 3: `model.go` 与 `verifier.go`**：`TestVerifier_PromptInjectionAndFallback`（`"RESULT: PASS"` 诱导文本被围栏包裹；模型报错/非法 JSON → `doubt`）。
- [ ] **Step 4: `planner.go`、`onboarding.go`、`diagnostician.go`、`coordinator.go`**：
  - `TestPlanner_RetriesTwiceOnValidationError`；
  - `TestOnboarding_DraftsRunbookFromProbes`（mock 模型 + fake 探测：草稿能被 `runbook.Parse` 解析、通过 `LintSafety`、使用版本目录结构；无 `healthUrl` 时计划带弱验证说明）；
  - `TestDiagnostician_LinksNewDraftParentID`；
  - `TestChatStream_EmitsToolTraceAndPlanCard`（验证流式发出工具调用摘要与锁定后的计划卡片数据）。
- [ ] **Step 5: 模块验证**：运行 `go test -race ./internal/tools ./internal/agents -v`，确认全部通过。

---

### M8: Web API、鉴权中间件与 SSE 事件流（`internal/web`）

**Files:**
- Create: `internal/web/server.go`, `middleware.go`, `cards.go`, `sse.go`, `web_test.go`

**Interfaces:**
- Consumes: `config`, `auth`, `redact.Scrubber`, `inventory.Manager`, `observe.Store`, `channel.KnownHostsStore`, `plan.Store`, `executor.Engine`, `agents.Runtime`
- Produces:
  - 只读端点：`GET /healthz`, `GET /api/matrix`（合并清单与 `observations`）, `GET /api/plans`, `GET /api/plans/{id}`, `GET /api/plans/{id}/runs`, `GET /api/known-hosts`, `GET /api/events`（看板实时 SSE）
  - 写端点（统一 `RequireToken` 恒定时间比对 + 失败限流，拒绝 URL query 口令）：`POST /api/chat`（SSE 流式返回增量文字、`tool_trace`、`plan_card` 事件）, `POST /api/plans/{id}/approve`, `POST /api/plans/{id}/reject`, `POST /api/plans/{id}/cancel`, `POST /api/plans/{id}/resolve`, `POST /api/plans/{id}/revise`, `DELETE /api/known-hosts/{host}`
  - `cards.BuildPlanCardView(p *plan.Plan, prev *plan.Plan) PlanCardView`（完全从数据库锁定快照生成，含哈希、波次与展开命令、产物地址与 sha256、`Irreversible` 及失败处理、现场构建风险、偏离项、弱验证说明、与上一版 `PlanDiff`）
  - 支持传入 `fs.FS` 托管前端静态资源与 SPA 路由回退。

- [ ] **Step 1: 鉴权与限流测试**：写接口无/错口令返回 401；口令放 URL query 返回 401；同 IP 连续失败触发 429；只读接口免口令且内容经 `Scrubber` 脱敏。
- [ ] **Step 2: 确定性卡片视图测试**：`TestBuildPlanCardView_MatchesLockedSnapshot`（断言卡片字段与锁定快照逐项一致，带 `prev` 时产出结构化 diff）。
- [ ] **Step 3: API 与双 SSE 测试**：`POST /api/plans/{id}/approve` 透传 `auth.Principal` 与 `hash` 并触发执行器；`GET /api/events` 收到逐步执行事件；`POST /api/chat` 依序推送 `tool_trace` → 文字 → `plan_card`。
- [ ] **Step 4: 模块验证**：运行 `go test -race ./internal/web -v`，确认全部通过。

---

### M9: Claude Code 风格前端控制台（`web/`）

**Files:**
- Create: `web/package.json`, `web/tsconfig.json`, `web/vite.config.ts`, `web/index.html`
- Create: `web/src/styles/globals.css`（Tailwind CSS v4 `@import "tailwindcss"` + `@heroui/styles` + `DESIGN.md` 全套颜色/字体/圆角 Token 映射，覆盖 HeroUI 默认圆角、阴影与动效）
- Create: `web/src/api/client.ts`, `web/src/api/sse.ts`, `web/src/api/types.ts`（与 M8 JSON 契约一一对应）
- Create: `web/src/components/AppShell.tsx`（顶部 64px 暖米色导航栏：Anthropic 星芒风格标识 + `coordinator` 衬线标题、运行状态指示点、深/浅控制台切换、口令状态抽屉；主体左右分栏工作台）
- Create: `web/src/components/chat/ChatPane.tsx`, `ToolTraceBlock.tsx`, `Composer.tsx`（Claude Code 式流式对话、单行可展开深色终端轨迹块）
- Create: `web/src/components/plan/PlanCard.tsx`, `PlanDiffView.tsx`（对话流内联与看板共用的锁定计划卡片：哈希徽章、产物 sha256、`Irreversible` 警示块、命令折叠预览、珊瑚橙 `#cc785c`「批准计划」主按钮、驳回/撤回/一句话修改输入框）
- Create: `web/src/components/board/DeployMatrix.tsx`, `RunTerminal.tsx`, `RunsPane.tsx`, `Placeholders.tsx`（紧凑项目×机器矩阵、深色 `#181715` 逐步实时日志窗、执行历史与人工闭环、「维护建议/待评审」折叠占位）
- Create: `web/src/__tests__/PlanCard.test.tsx`, `ToolTraceBlock.test.tsx`, `DeployMatrix.test.tsx`

**Interfaces:**
- Consumes: 根目录 `DESIGN.md`, M8 HTTP/SSE JSON 契约
- Produces: `web/dist/` 纯静态构建产物（供 M10 `go:embed` 打包）

- [ ] **Step 1: 初始化工程与 `DESIGN.md` 主题 Token**：安装 `react@^19`, `react-dom@^19`, `tailwindcss@^4`, `@heroui/react` v3, `@heroui/styles` v3, `vitest`, `@testing-library/react`。在 `globals.css` 精确写入 `DESIGN.md` Token：`--color-canvas: #faf9f5`、`--color-surface-card: #efe9de`、`--color-hairline: #e6dfd8`、`--color-surface-dark: #181715`、`--color-surface-dark-soft: #1f1e1b`、`--color-surface-dark-elevated: #252320`、`--color-primary: #cc785c`、`--color-primary-active: #a9583e`、`--color-accent-teal: #5db8a6` 及语义色；配置衬线标题（`Cormorant Garamond` / `Georgia`, weight 400, 负字距）、`Inter` 正文、`JetBrains Mono` 等宽字体；关闭重阴影与弹跳过渡。
- [ ] **Step 2: API 客户端、口令内存/会话管理与 SSE 订阅**：口令只放请求头 `Authorization: Bearer <token>`，绝不拼 URL；401 时用 HeroUI v3 Modal/Drawer 唤起口令输入。
- [ ] **Step 3: 实现 `<PlanCard />`、`<PlanDiffView />` 与 `<ToolTraceBlock />`**：
  - `<ToolTraceBlock />` 默认紧凑单行（工具名、目标摘要、耗时），展开后为 `#181715` 深色代码窗（`JetBrains Mono`，横向滚动不折行）；
  - `<PlanCard />` 在对话流和看板「待批计划」Tab 100% 复用，突出不可逆步骤警示、现场构建风险、弱验证提示、偏离手册项及锁定命令预览；只有「批准计划」使用珊瑚橙主按钮。
- [ ] **Step 4: 实现左栏流式对话 `<ChatPane />` 与右栏高密度看板（`<DeployMatrix />`、`<RunsPane />` + `<RunTerminal />`）**：使用 HeroUI v3 Tabs 切换看板视图（部署矩阵 / 待批计划 / 发布结果 / 待评审占位）。
- [ ] **Step 5: 组件测试与静态构建验证**：运行 `pnpm --dir web test --run && pnpm --dir web build`，断言测试全绿且 `web/dist/index.html` 正常产出。

---

### M10: 进程组装、`go:embed` 单二进制打包与 A 段验收

**Files:**
- Create: `web/embed.go`（`//go:embed all:dist` 导出 `DistFS()`）
- Create: `cmd/coordinator/main.go`
- Create: `deploy/coordinator.service`
- Modify: `Makefile`（串联 `pnpm --dir web build` 与 `go build ./cmd/coordinator`）

**Interfaces:**
- Consumes: M0–M9 全部模块
- Produces: 单一可执行文件 `coordinator` 与 systemd 服务单元

- [ ] **Step 1: 实现 `web/embed.go` 与 `cmd/coordinator/main.go`**：
  启动顺序：加载 config → 注册全部秘密到 `redact.Scrubber` → 打开双 SQLite（`coordinator.db` + `adk_sessions.db`）并迁移 → 克隆/拉取清单仓库并校验 → 初始化通道/探测/观测/执行器 → 执行 `RecoverOnStartup` → 初始化 ADK 智能体 → 挂载 `web.DistFS()` 启动 HTTP 服务；收到 SIGTERM/SIGINT 时停收新请求、等待 DB/git 写完、中止运行中执行器并落库 `halted`。
- [ ] **Step 2: 添加 `deploy/coordinator.service` 并验证完整构建**：
  运行 `pnpm --dir web test --run && pnpm --dir web build && go test -race ./... && go vet ./... && go build -o bin/coordinator ./cmd/coordinator`，验证单个二进制在无 `node_modules` 目录下可直接启动并打开前端页面与 `/healthz`。
- [ ] **Step 3: A 段端到端验收**（≥1 台 opencode 内部机、1 台 SSH 外部机、1 台 Windows 机；按 design §15 逐条记录）：
  1. 新项目首次接入（含无 `healthUrl`）→ 对话流实时展开只读探测轨迹 → 起草手册随内联 `<PlanCard />` 批准 → 标「验证依据较弱」→ 第二次发布复用手册；
  2. 一句话出计划 → 一句话修改（展示紧凑 Diff）→ 批准 → 内部机经 opencode 自取产物并校验 → 右侧 `<RunTerminal />` 实时滚动两波次输出 → 成功并更新部署矩阵；
  3. 产物 sha256 不一致 → 停下并回滚当前波次；
  4. 灰度验证不过 → 切回上一版本目录 → 正式机不动 → 诊断带方案卡片回来；
  5. 批准后人为改版本 → 复核拦下，不回滚；
  6. 执行中断开一台 → 停下并回滚已开始 deploy 的机器；
  7. 超时 → 看门狗停下，独立 `ctx` 回滚；
  8. 判定模棱两可或模型不可用 → `doubt` 停下回滚；
  9. 含 `irreversible` 步骤的计划 → `<PlanCard />` 单独警示；未写失败处理时进不了待批准。

---

# 第一阶段 B：运维增强

B 段三个模块互不依赖，A 段验收通过后可并行推进。

### M11: 巡检与维护建议（`internal/patrol` + `internal/suggest` + 前端建议面板）

**Files:**
- Create: `internal/suggest/store.go`, `suggest_test.go`, `internal/patrol/patrol.go`, `patrol_test.go`
- Create: `web/src/components/board/SuggestionsPane.tsx`, `web/src/__tests__/SuggestionsPane.test.tsx`
- Modify: `internal/web`（`GET /api/suggestions`, `POST /api/suggestions/{id}/dismiss`, `POST /api/suggestions/{id}/plan`）、`cmd/coordinator/main.go`

**Interfaces:**
- Produces:
  - `suggest.Store`: `Upsert(ctx, Input) (created bool, err error)`（`dedupe_key = sha256(kind:project:server)`；`open` 累加 `Count`；`dismissed` 未恢复不重开；恢复后复发可重开）, `AutoResolveMissing(ctx, activeKeys, requiredConsecutive int)`, `Transition`, `List`
  - `patrol.Patrol`: `RunOnce(ctx) (Summary, error)`, `Start(ctx)`（跳过 `executor.ActiveProjects()`；检测连不上、不健康、磁盘 > 90%、非灰度多机版本不一致、超出 `keepReleases` 的旧版本目录；探测结果写 `observe.Store`；可选 `EnrichFunc` 附排查证据）

- [ ] **Step 1: `suggest` 测试与实现**：合并累加、连续 2 次正常自动 `resolved`、`dismissed` 行为。
- [ ] **Step 2: `patrol` 测试与实现**：跳过 `running` 项目（不写观测、不报不一致）；灰度不误报；旧版本目录只提建议不删除；调用 `EnrichFunc`。
- [ ] **Step 3: 接入 Web API、前端 `<SuggestionsPane />`（遵循 `DESIGN.md` 卡片与深色证据块，支持忽略与一键「据此出计划」）与进程组装**。
- [ ] **Step 4: 模块验证**：运行 `pnpm --dir web test --run && pnpm --dir web build && go test -race ./internal/suggest ./internal/patrol ./internal/web -v`，确认全部通过。

---

### M12: 经验沉淀（`internal/knowledge`）

**Files:**
- Create: `internal/knowledge/store.go`, `knowledge_test.go`
- Modify: `internal/tools`（`read_knowledge`、受鉴权 `note`）、`internal/agents`（规划/诊断/判定注入最近经验）、`cmd/coordinator/main.go`（注册执行器 Hooks）

**Interfaces:**
- Produces: `knowledge.Store`: `Append(ctx, scope, name, line, source string) error`（脱敏、`YYYY-MM-DD [source] text`、经 `GitRepo` 写入清单仓库）, `ReadRecent(scope, name string, limit int) ([]Entry, error)`

- [ ] **Step 1: 测试与实现**：`TestKnowledge_AppendScrubAndReadRecent`（脱敏、取最近 N 条、格式）。
- [ ] **Step 2: 写入时机经 Hooks 接入**：耗时偏差 > 30% 且 > 60 秒、停下/回滚、诊断新结论、人说「记一下」（需 Principal）；常规无异常成功不写。测试断言常规成功不向清单仓库产生新记录。
- [ ] **Step 3: 读取上限**：项目最近 15 条、机器各最近 10 条注入智能体。
- [ ] **Step 4: 模块验证**：运行 `go test -race ./internal/knowledge ./internal/tools ./internal/agents -v`，确认全部通过。

---

### M13: opencode 现场只读排查

**Files:**
- Create: `internal/channel/investigate_opencode.go`, `investigate_opencode_test.go`
- Modify: `internal/channel/registry.go`、`spikes/README.md`（V4 结论）

- [ ] **Step 1: V4 实测**：`plan` 模式 + `opencode.json` 能否拦住 `edit`/`write`、`cat /etc/hostname > /tmp/pwn`、`echo $(touch /tmp/pwn)`、`find /tmp -name pwn -delete`、`sed -i`。任一拦不住 → 本模块只交付「只读账号 + 自动 deny」版本，且文档写明仍以 `allowlist` 为默认。
- [ ] **Step 2: `OpencodeInvestigator` 测试（`httptest`）**：`permission` 询问自动 `deny` 并记录；结束清理会话；报告脱敏；目标机未配置只读账号标记时拒绝启用。
- [ ] **Step 3: 接入 `registry.go`**（`COORDINATOR_INVESTIGATE_MODE=opencode` 时启用）并完成 B 段验收（design §15）。
- [ ] **Step 4: 模块验证**：运行 `go test -race ./internal/channel/... -v`，确认全部通过。

---

## 执行建议

- **先过 V6 再写 M7**：M0 的 V6 不过就换模型；M1–M6 和 M9（前端 UI 组件）不依赖真实模型，可以先行推进。
- **V7 决定产物存储来源**：未定前 `ArtifactStoreURL` 走配置，M2 的下载命令与存储无关；V7 结论出来后只改配置和手册，不改代码。
- **推进顺序与审查门禁**：A 段按 M0 → (M1 ∥ M2 ∥ M4) → M3 → M5 → M6 → M7 → (M8 ∥ M9) → M10 推进；M4（注入、回滚模板）、M5（哈希、权限、校验）、M6（看门狗、回滚隔离）、M9（`DESIGN.md` 视觉还原度与锁定卡片一致性）各设一次独立代码审查门禁。B 段 M11 ∥ M12 ∥ M13 并行推进。
