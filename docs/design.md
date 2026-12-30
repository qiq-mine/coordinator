# coordinator 技术方案

本文是 [需求与设计结论](requirements.md) 的实现方案，重点是第一阶段（正式环境多机多系统的发布与巡检），第二、三阶段只给出接入点。
标「验证项」的地方是依赖外部框架行为、需要在动手前用最小原型确认的点，见第 14 节。

## 1. 总体架构

```mermaid
flowchart LR
  subgraph Browser["浏览器（React 19 + HeroUI v3）"]
    Chat["流式对话（内联探测轨迹 / 计划卡片）"]
    Board["看板（确定性 JSON）"]
  end

  subgraph Coord["协调端（内网一台机，单个 Go 进程）"]
    API["HTTP API + SSE\n（写接口口令鉴权）"]
    Root["总管智能体"]
    Planner["规划智能体"]
    Diag["诊断智能体"]
    Patrol["巡检智能体"]
    Judge["验证判定智能体"]
    Exec["执行器（纯 Go 状态机）"]
    Policy["渲染与校验（程序）"]
    Store[("coordinator.db\n计划 / 执行日志 / 观测 / 建议 / known_hosts")]
    SessionDB[("adk_sessions.db\nADK 会话")]
    Repo[("清单仓库本地克隆\n（进程内 Mutex 串行）")]
    Ch["通道层"]
  end

  subgraph Targets["目标机器"]
    OC["内部机：opencode serve"]
    SSH["外部机：sshd"]
  end

  GitLab[("GitLab：清单仓库\n（第一阶段不克隆项目仓库）")]
  Artifacts[("产物存储\n（Electron：RustFS；其他待定）")]

  Chat --> API --> Root
  Board --> API
  Root --> Planner & Diag & Patrol
  Root -.-> SessionDB
  Planner --> Policy --> Store
  API -- "人批准（ctx 鉴权）" --> Exec
  Exec --> Judge
  Exec --> Diag
  Planner & Diag & Patrol & Exec --> Ch
  Ch --> OC & SSH
  Repo <--> GitLab
  Planner & Patrol & Exec --> Repo
  OC & SSH -. "执行锁定的下载命令，自取产物" .-> Artifacts
```

核心思路：

1. **推理交给 ADK，动手交给程序。** 智能体可以读、可以想、可以出规划意图，但没有任何能改动机器的工具。改动机器只有一条路：人批准计划之后，由纯 Go 执行器按锁定的命令执行。
2. **计划是数据，意图与渲染分离。** 规划智能体只产出结构化意图（目标格子、版本、偏离项、风险与预估），标准步骤和回滚命令由程序从部署手册安全渲染，经校验后存库并锁定规范化 SHA-256 哈希。看板上的计划卡片由程序根据锁定数据生成，不让模型自由发挥，保证看到的就是将要执行的。
3. **知识在清单仓库里，观测在数据库里。** 清单、部署手册、经验都是 GitLab 仓库里的文件，人和智能体都通过提交来改；版本、健康这类变化频繁的观测数据存 `coordinator.db`，不写回 Git。
4. **产物靠拉取，不靠推送。** 内部机不能 SSH，协调端也不往目标机推文件：构建一次，产物进产物存储；执行器经通道下发锁定的下载命令，目标机自己拉取并校验 sha256。大文件不经过协调端和 opencode 通道（见 9.1）。

## 2. 技术栈

| 项 | 选型 | 说明 |
| --- | --- | --- |
| 语言 | Go（跟随 ADK 要求，当前为 1.26） | 单个二进制，部署简单 |
| 智能体框架 | 第一阶段不引入 Google ADK | 手写 OpenAI 兼容 Chat Completions（含 SSE 流式）；会话落在 `adk_sessions.db` 的自有表。决定见 §6.4 |
| 模型 | 待定；接入路径为 `model/openaimodel` 的 Chat Completions 模式 | 国内模型和 vLLM 都提供 OpenAI 兼容接口。该包是实验特性 |
| 存储 | SQLite（`github.com/glebarez/sqlite`，纯 Go，ADK 自身也依赖它） | 分库：`coordinator.db`（业务数据）与 `adk_sessions.db`（ADK 会话），避免框架升级影响核心表；开启 `WAL` 与 `_busy_timeout=5000` |
| SSH | `golang.org/x/crypto/ssh` | TOFU 主机指纹存于 `coordinator.db` 的 `known_hosts` 表 |
| Git | 调用系统 `git` 命令操作清单仓库的本地克隆 | 凭据通过 `GIT_ASKPASS` / `http.extraHeader` 注入，不进 URL 和 `.git/config` |
| 产物存储 | Electron 安装包：RustFS（兼容 S3）；其他产物待定（见 V7） | 协调端只记元数据（地址、sha256、大小），不中转文件 |
| 前端 | `Vite + React 19 + TypeScript + Tailwind CSS v4 + HeroUI v3` | 构建产物 `web/dist` 经 `go:embed` 打包进单个 Go 二进制；视觉遵循根目录 [DESIGN.md](../DESIGN.md)（Claude Code 风格），不引入 A2UI（见第 10 节） |

## 3. 代码结构

```text
cmd/coordinator/        入口：读配置、注册脱敏、启动恢复、组装依赖、优雅停机
internal/config/        配置（环境变量）
internal/redact/        全局脱敏器（凭据原值 + 常见令牌/私钥正则 + 尾部截断）
internal/auth/          写操作口令恒定时间比对与 context Principal
internal/store/         SQLite 打开（WAL/busy_timeout）与版本化迁移
internal/inventory/     清单仓库：串行 git、解析、校验、提交推送（不含观测数据）
internal/observe/       观测数据（版本、健康、磁盘、服务状态）存取，供看板和计划依据
internal/knowledge/     经验沉淀读写（脱敏、条数上限）
internal/channel/       通道层：SSH、opencode 执行、跨 OS 包装、可插拔现场排查
internal/probe/         只读探测：版本、健康、端口/进程兜底、磁盘、服务、旧备份
internal/suggest/       维护建议存储、去重键与生命周期状态机
internal/patrol/        定时巡检调度（跳过 running 项目）
internal/runbook/       部署手册解析（OS 分节）、安全模板渲染、回滚安全 lint
internal/artifact/      产物元数据、下载命令渲染（断点续传 + sha256 校验）
internal/plan/          计划结构、规范化哈希、意图渲染构建、校验器、diff、状态机
internal/executor/      纯 Go 执行器：互斥、复核、看门狗、独立 ctx 回滚、启动恢复
internal/tools/         给智能体用的只读工具与受鉴权动作工具（含探测缓存）
internal/agents/        ADK 智能体定义：总管、规划、诊断、巡检、验证判定
internal/web/           HTTP API、写鉴权/限流中间件、SSE（对话与看板事件流）、确定性卡片 JSON、静态资源托管
web/                    Vite + React 19 + Tailwind CSS v4 + HeroUI v3 前端工程（遵循 DESIGN.md，dist 由 embed 打包）
deploy/                 systemd 单元模板
```

## 4. 清单仓库

独立的 GitLab 仓库（例如 `ops/coordinator-inventory`），协调端在本地保留一份克隆。

```text
inventory.yaml                 服务器、项目、部署格子（只放人填的内容）
runbooks/<project>.md          部署手册（智能体维护，经批准且执行成功后提交）
knowledge/projects/<name>.md   项目经验
knowledge/servers/<name>.md    机器经验
```

### 4.1 inventory.yaml 字段

```yaml
servers:
  - name: gz-prod-1
    address: 10.10.0.11
    os: linux                    # linux | windows
    access:
      type: opencode             # opencode | ssh
      url: http://10.10.0.11:4096
      credential: env:OC_GZ_PROD_1
    tags: [正式]

  - name: hk-ext-1
    address: 203.0.113.5
    os: linux
    access:
      type: ssh
      user: deploy
      port: 22
      credential: file:/etc/coordinator/keys/hk-ext-1
    tags: [正式, 外部]

projects:
  - name: portal
    type: web                    # web | electron | service | other
    repo: frontend/portal
    branch: main
    build:
      where: ci                  # ci | packer（打包机）| target（目标机现场构建，仅兜底，计划须标风险）
      command: npm ci && npm run build
      artifact: https://artifacts.internal/portal/{{version}}.tar.gz   # where 不是 target 时必填
    verify: pre-release-e2e      # pre-release-e2e | canary-then-prod | smoke
    rollback: 用发布前备份还原    # 人话即可，部署手册里会落成具体命令
    healthUrl: http://127.0.0.1:8080/healthz   # 可选；不填则回退检查端口和进程，并标弱验证
    probe:                       # 可选；探测版本来源
      versionCmd: git describe --tags --always --dirty
    dependsOn: [api]
    notes: 发布后 CDN 要等 5 分钟才刷新，别急着判失败

deployments:
  - project: portal
    server: gz-prod-1
    dir: /srv/portal
    port: 8080
    service: portal
    tags: [正式]                 # 可选；默认继承 server.tags，用于同机混合部署（一灰度一正式）
    keepReleases: 3              # 可选；目标机保留的版本目录数，默认 3
    healthUrl: http://127.0.0.1:8080/healthz   # 可选；覆盖项目级 healthUrl，用于同项目不同端口
```

- **观测数据不在这里**：版本、健康、磁盘、服务状态、检查时间由探测写入 `coordinator.db` 的 `observations` 表（`status`：healthy | unhealthy | unreachable | unknown），看板和计划依据都从数据库读。
- **下载凭据**：产物存储的只读凭据预先放在目标机上（Linux 如 `~/.netrc`，Windows 如 `%USERPROFILE%\_netrc`），下载命令只引用，不把值写进命令，避免进入计划哈希、日志和模型上下文。

- **凭据**只写引用：`env:变量名` 或 `file:路径`。解析后的实际值在启动时自动注册进全局 `redact.Scrubber`，不进仓库、不进日志、不进模型上下文。
- **版本探测规则**：优先使用 `probe.versionCmd`；其次读 `{{dir}}/current` 指向的版本目录名；再次，若部署目录是 git 仓库（现场构建兜底）则尝试 `git describe --tags --always`（退回 `git rev-parse --short HEAD`）；均不可得时显式标为 `unknown`，并在计划风险/不确定中注明，绝不猜测。
- **校验**：加载时检查引用完整性（格子引用的服务器和项目都存在）、必填字段、枚举值、凭据前缀、`build.where` 不是 `target` 时必须有 `artifact`。出错时拒绝加载，并在看板上提示具体字段路径与行号。

### 4.2 写入规则与并发控制

| 内容 | 谁写 | 怎么写 |
| --- | --- | --- |
| 人填字段 | 人 | 人自己提交。智能体永远不改，觉得有问题时只提维护建议 |
| 观测数据 | 智能体 | 写 `coordinator.db`，不提交 Git |
| 经验 | 智能体 / 人 | 按第 12 节触发规则追加并提交 |
| 部署手册 | 智能体 | 随计划一起批准；执行成功后才提交。执行失败时，修订版随下一份计划再批 |

- **串行化与冲突恢复**：`inventory.GitRepo` 内置 `sync.Mutex`，串行化所有写操作（防止巡检、并行执行器、写经验撞 `.git/index.lock`）。每次提交前执行 `git pull --rebase`；遇到冲突或推送失败时，自动执行 `git rebase --abort`（如处于 rebase 中）并复位工作区到 `origin/<branch>`，放弃本次回写并返回冲突错误，绝不留下 dirty 状态或覆盖人的改动。
- **Git 凭据**：通过 `GIT_ASKPASS`（或环境变量注入的 `http.extraHeader`）提供 GitLab 令牌，禁止拼入 remote URL 或写入 `.git/config`。

## 5. 部署手册

每个项目一份 Markdown 文件，前面是给人看的说明，后面是**带唯一标记**的机器可读步骤块（` ```yaml coordinator-runbook `），避免把说明里的示例 YAML 块误解析。支持单 OS 或按 `os: { linux: ..., windows: ... }` 分节。

````markdown
# portal 部署手册

适用：Linux / Windows。最后修订：2026-12-24，计划 plan-xxxx。

## 说明
- Linux 服务由 systemd 管理，单元名 portal，从 {{dir}}/current 运行；产物由 CI 构建后放产物存储。
- 坑：gz-prod-1 下载产物要走内网代理（见经验）。

## 步骤
```yaml coordinator-runbook
os:
  linux:
    precheck:
      - name: 磁盘余量大于 10%
        timeout: 30s
        run: df -P {{dir}} | awk 'NR==2 { exit ($5+0 > 90) }'
    deploy:
      - name: 记录当前版本
        run: |
          set -e
          cd {{dir}}
          if [ -L current ]; then readlink current > previous.{{planID}}; else echo none > previous.{{planID}}; fi
      - name: 下载产物并校验
        timeout: 30m
        run: |
          set -e
          mkdir -p {{dir}}/releases && cd {{dir}}/releases
          curl -fSL --netrc-optional -C - --retry 3 -o {{version}}.tar.gz.part {{artifactUrl}}
          printf '%s  %s\n' {{artifactSha256}} {{version}}.tar.gz.part | sha256sum -c -
          mv {{version}}.tar.gz.part {{version}}.tar.gz
      - name: 解压到版本目录（已存在则复用）
        run: |
          set -e
          cd {{dir}}/releases
          if [ ! -d {{version}} ]; then
            rm -rf {{version}}.tmp && mkdir {{version}}.tmp
            tar -xzf {{version}}.tar.gz -C {{version}}.tmp
            mv {{version}}.tmp {{version}}
          fi
      - name: 切换并重启
        run: |
          set -e
          cd {{dir}}
          ln -sfn releases/{{version}} current.new && mv -Tf current.new current
          sudo systemctl restart {{service}}
    verify:
      - name: 健康检查
        timeout: 1m
        run: curl -fsS -o /dev/null -w '%{http_code}' {{healthUrl}}
    rollback:
      - name: 切回上一版
        run: |
          set -e
          cd {{dir}}
          prev=$(cat previous.{{planID}} 2>/dev/null || echo missing)
          case "$prev" in none|missing) echo "no previous release: $prev"; exit 1;; esac
          ln -sfn "$prev" current.new && mv -Tf current.new current
          sudo systemctl restart {{service}}
  windows:
    precheck:
      - name: 磁盘余量大于 10%
        run: |
          $d = (Get-Item {{dir}}).PSDrive
          if (($d.Free / ($d.Free + $d.Used)) -lt 0.1) { throw "low disk" }
    deploy:
      - name: 记录当前版本
        run: |
          $cur = Join-Path {{dir}} 'current'
          $prev = Join-Path {{dir}} ('previous.' + {{planID}})
          if (Test-Path $cur) { (Get-Item $cur).Target | Set-Content $prev } else { 'none' | Set-Content $prev }
      - name: 下载产物并校验
        timeout: 30m
        run: |
          $rel = Join-Path {{dir}} 'releases'; New-Item -ItemType Directory -Force $rel | Out-Null
          $part = Join-Path $rel ({{version}} + '.zip.part')
          curl.exe -fSL --netrc-optional -C - --retry 3 -o $part {{artifactUrl}}
          if ($LASTEXITCODE -ne 0) { throw "download failed" }
          if ((Get-FileHash $part -Algorithm SHA256).Hash -ne {{artifactSha256}}) { throw "sha256 mismatch" }
          Move-Item -Force $part (Join-Path $rel ({{version}} + '.zip'))
      - name: 解压到版本目录（已存在则复用）
        run: |
          $rel = Join-Path {{dir}} 'releases'; $dst = Join-Path $rel {{version}}
          if (-not (Test-Path $dst)) {
            $tmp = $dst + '.tmp'; if (Test-Path $tmp) { Remove-Item -Recurse -Force $tmp }
            Expand-Archive -Path ($dst + '.zip') -DestinationPath $tmp
            Rename-Item $tmp $dst
          }
      - name: 切换并重启
        run: |
          $cur = Join-Path {{dir}} 'current'
          if (Test-Path $cur) { (Get-Item $cur).Delete() }
          New-Item -ItemType Junction -Path $cur -Target (Join-Path {{dir}} ('releases\' + {{version}})) | Out-Null
          Restart-Service -Name {{service}}
    verify:
      - name: 健康检查
        run: |
          $r = Invoke-WebRequest -UseBasicParsing -Uri {{healthUrl}} -TimeoutSec 15
          if ($r.StatusCode -lt 200 -or $r.StatusCode -ge 400) { throw "bad status $($r.StatusCode)" }
    rollback:
      - name: 切回上一版
        run: |
          $prevFile = Join-Path {{dir}} ('previous.' + {{planID}})
          $prev = if (Test-Path $prevFile) { (Get-Content $prevFile -Raw).Trim() } else { 'missing' }
          if ($prev -in @('none', 'missing')) { throw "no previous release: $prev" }
          $cur = Join-Path {{dir}} 'current'
          if (Test-Path $cur) { (Get-Item $cur).Delete() }
          New-Item -ItemType Junction -Path $cur -Target $prev | Out-Null
          Restart-Service -Name {{service}}
```
````

- **版本目录与回滚安全**：目标机目录结构为 `{{dir}}/releases/<version>/` 加 `{{dir}}/current`（Linux 软链接，Windows junction），服务从 `current` 运行。部署第一步先记录当前指向，回滚只是切回去，不删任何版本目录，也不用重新下载；首次部署没有上一版时，回滚显式报错进入 `failed`。Windows 的 junction 切换不是原子的，有极短的空窗，计划里按停机说明处理。回滚步骤里禁止出现 `rm -rf {{dir}}` 这类模式，手册加载时执行安全 lint 告警。旧版本目录按 `keepReleases` 保留，多出来的由巡检提清理建议。
- **目标机现场构建（兜底）**：`build.where: target` 时，手册步骤沿用 `git fetch` 加现场构建，但计划 `Risks` 中必须写明「在正式机上构建，结果可能因机器而异，并占用正式机资源」。
- **回滚不了的步骤**：步骤可标 `irreversible: true`（如数据库迁移、对外接口变更），校验器据此要求计划单独写明失败处理（见 6.3）。
- **模板变量校验与防注入**：仅允许白名单变量（`dir`、`port`、`service`、`ref`、`version`、`healthUrl`、`previousVersion`、`planID`、`artifactUrl`、`artifactSha256`）。渲染前严格校验格式：`ref` 与 `version` 遵循 git ref 规则（禁 `-` 开头、禁空白、斜杠与 shell 元字符）；`artifactSha256` 为 64 位十六进制；`artifactUrl` 同 `healthUrl` 只允许 http/https；`dir` 为合法绝对路径（禁 `/`、`..`、控制字符）；`port` 为 1–65535 整数；`healthUrl` 限 `http://` 或 `https://`。渲染时按目标 OS 做 shell quoting（POSIX single-quote / PowerShell single-quote）；缺值或存在未渲染 `{{` 一律失败，计划不能进入待批准。
- **首次接入**：规划智能体用只读工具摸目标机（目录结构、`systemctl` 或 Windows 服务、监听端口、进程、已有脚本），参考同类项目手册起草一份，随第一份计划一起批准；执行成功后才提交进清单仓库。
- **之后**：标准步骤由程序直接从手册渲染填入计划；若规划智能体认为本次需要偏离手册（如增加迁移步骤），偏离项作为 `deviation` 单独标明并写清理由。

## 6. 智能体设计

智能体运行时不挂载任何修改目标机器的工具。第一阶段不使用 ADK `llmagent`，由 `internal/agents.Runtime` 编排总管、规划、判定与诊断。

| 智能体 | 触发 | 工具 | 输出 |
| --- | --- | --- | --- |
| 总管 | 对话消息 | 转交给子智能体；查询计划、执行、建议；`approve_plan`、`reject_plan`、`note`（均从 `ctx` 校验已认证操作者） | 回复文字与结构化事件（工具轨迹、确定性计划卡片 JSON） |
| 规划 | 总管转交；诊断后重新出方案 | `read_inventory`、`read_runbook`、`read_knowledge`、`probe_cells`（写入会话探测缓存）、`investigate`、`list_similar_projects` | **结构化规划意图**（项目、ref/version、波次格子、偏离项、风险、预估、手册草稿），标准命令由程序渲染 |
| 验证判定 | 执行器在硬门控通过后调用 | 无（输入是分隔符包裹的脱敏验证输出、验证标准、经验） | `pass` / `fail` / `doubt`，附理由与引用证据 |
| 诊断 | 执行停下后 | `probe_cells`、`investigate`、`read_run_log`、`read_knowledge` | 原因、证据、可选方案；可转规划智能体出新计划 |
| 巡检 | 定时（可选增强） | `probe_cells`、`investigate`、`read_knowledge` | 为异常建议补充排查证据与分析 |

### 6.1 批准边界与口令隔离

批准有两个入口：

- 看板上的「批准」按钮，直接调用 `POST /api/plans/{id}/approve`。
- 对话里说「批准」，或直接点对话流内联 `<PlanCard />` 上的「批准计划」按钮。对话说「批准」时总管调用 `approve_plan(planID)`（绑定会话最近展示的锁定快照）；点内联卡片按钮与点看板按钮一样直接调用 `POST /api/plans/{id}/approve`。

关键安全约束：

1. **口令绝不进入模型**：口令只在 HTTP 中间件用 `crypto/subtle.ConstantTimeCompare` 校验，并通过 `context.Context` 注入 `auth.Principal`。`approve_plan`、`reject_plan`、`note` 等写动作工具只从 `ctx` 校验身份，严禁在工具参数中出现口令。
2. **哈希来自锁定快照**：对话入口的 `approve_plan` 不接受模型自由填写的 `hash`，而是绑定会话最近展示的那份 `pending_approval` 计划的锁定快照（若存在多份待批计划则提示用户指明）。
3. **单一程序入口与持久化真相**：两条路最终都进入 `plan.Store.ApprovePlan(ctx, planID, hash)`，以 `coordinator.db` 的原子条件更新为准，不依赖 ADK 实验性的内存确认记录。

### 6.2 验证判定防注入与兜底

- **确定性硬门控优先**：验证步骤退出码非 0、或健康检查 HTTP 状态码非 2xx/3xx 时，执行器直接判 `fail`，不进入判定模型。
- **数据围栏防注入**：送入判定模型的命令输出先做脱敏和尾部截断，并用明确分隔符标记为不可信观测数据，防止目标机输出里出现 `"RESULT: PASS"` 等诱导文本。
- **模型故障兜底**：判定模型超时、报错或返回非法结构时，一律兜底为 `doubt`，进入停下并回滚流程，绝不静默判过或跳过。

### 6.3 意图渲染与计划校验器

将原 V6 退路升为主路径：**规划智能体只输出结构化意图（`plan.Intent`），程序从部署手册渲染出 `Waves` 并从本次规划会话的 `ProbeCache` 自动回填 `Basis`**，既消除模型抄错命令或伪造探测的风险，也显著降低对模型结构化输出的要求。

生成后的 `Plan` 必须通过校验器才能进入 `pending_approval`；失败时将错误交回规划智能体修正，最多重试 2 次，仍不通过则置为 `blocked` 并把原因告知人：

- 目标机器、格子都在清单里。
- 每个会改动机器的格子，都有 `verify` 和 `rollback` 步骤。
- 带「正式」标签的格子数超过 1 个时，必须分波次；带「灰度」标签的格子（没有则取首个）排在第一波。
- 偏离手册的步骤必须标为 `deviation` 并写明理由。
- `Basis` 来自本次规划的实际探测且时间戳新鲜（≤ 10 分钟），不得只抄数据库里的历史观测。
- 需要分发产物的计划，`Artifact` 的地址、sha256、大小必须齐全；`build.where: target` 的计划必须在 `Risks` 中写明现场构建的风险。
- 含 `irreversible` 步骤的计划，必须在 `Irreversible` 中逐条列出并写明失败时的处理方式，`FailurePlan` 不能只写自动回滚。
- 未配置 `healthUrl` 的项目，校验已回退检查端口和进程，且 `Uncertainties` 中包含「验证依据较弱」说明。
- `dependsOn` 依赖项目已探测；若依赖项目不健康，必须在 `Risks` 中明示或阻断。
- `Impact.EstimatedDuration > 0`、停机说明、`Risks`、`Uncertainties` 均已填写（风险无异常时可显式写「无」）。
- `FailurePlan` 与 `Waves` 的机器范围一致，并通过 `runbook.LintSafety` 检查（严重危险模式阻断）。

### 6.4 智能体实现偏差（issue #25）

需求原稿写 Google ADK Go。第一阶段实现选择不引入该依赖，原因与补齐范围见 [requirements.md](requirements.md)「智能体实现偏差」。设计上仍保持：智能体只读、计划由程序渲染锁定、会话库与 `coordinator.db` 分离。普通对话只注入最近观测，不在调模型前做真实探测；规划时再探测一次并复用缓存。规划提示词带上清单摘要、相关探测、已有手册和历史经验，并对清单条目、手册正文和会话原文做长度上限。无手册或缺少某一 OS 手册的项目走首次接入专用流程。

## 7. 计划

### 7.1 数据结构（要点）

```go
type Plan struct {
    ID, Title, Request string
    Revision           int
    ParentID           string          // 修改或诊断重出方案时指向上一版
    Project            string
    Ref, Version       string
    Basis              []BasisItem     // 现状依据：来自会话 ProbeCache（版本、健康、探测时间、异常）
    Waves              []Wave          // 每波：目标格子展开元数据(server/dir/port/service/os)、已渲染步骤、回滚、通过标准
    Untouched          []UntouchedItem // 不动的格子及原因
    FailurePlan        FailurePlan     // 停在哪、回滚到什么、哪些不动
    Risks              []string
    Uncertainties      []string
    Impact             Impact          // 预估时长（影响看门狗）、是否停机及说明
    Deviations         []Deviation     // 偏离部署手册的步骤与理由
    Artifact           *Artifact       // 产物：地址、sha256、大小、构建来源；执行只用这里锁定的值
    Irreversible       []Irreversible  // 回滚不了的步骤及失败处理
    RunbookDraft       string          // 首次接入或修订时附带的手册草稿
    Status             PlanStatus
    Hash               string          // 锁定完整执行快照的规范化 JSON SHA-256
    ApprovedBy         string
    ApprovedAt         time.Time
    ResolutionNote     string          // failed 人工处理后的闭环备注
}
```

- **完整哈希锁定**：`ComputeHash` 对规范化 JSON（确定性字段顺序，不含 `Title`/`ApprovedBy`/`ApprovedAt`/`Status` 等元信息）做 SHA-256，必须覆盖：`Project`、`Ref`、`Version`、`Basis`、`Waves`（含每台目标的 `server`/`dir`/`port`/`service` 与已渲染命令字符串）、`Untouched`、`FailurePlan`、`Deviations`、`Artifact`、`Irreversible`、`Impact`、`RunbookDraft`。执行器只执行快照内的命令，批准后清单修改 `dir` 等字段不会影响或篡改已批命令。
- **并发与幂等**：`ApprovePlan` 使用 SQLite 条件更新 `WHERE id = ? AND status = 'pending_approval' AND hash = ?`，保证并发重复点击最多只有一次生效。

### 7.2 状态机

```mermaid
stateDiagram-v2
  [*] --> draft: 规划智能体出意图并由程序渲染
  draft --> pending_approval: 通过校验并锁定哈希
  draft --> blocked: 校验失败或缺信息
  blocked --> superseded: 补充信息后生成新版本
  pending_approval --> approved: 人批准（原子校验状态+哈希）
  pending_approval --> superseded: 人一句话修改，生成新版本
  pending_approval --> rejected: 人驳回
  approved --> cancelled: 执行前人工撤回
  approved --> running: 执行器原子认领（项目互斥）并进入执行前复核
  running --> halted: 执行前复核不一致（不回滚，phase=preflight）
  running --> succeeded: 全部波次通过
  running --> halted: 计划外，已按预案回滚当前波次
  running --> failed: 回滚也失败，需要人工处理
  failed --> resolved: 人工处置完毕并填备注
  halted --> [*]: 诊断给出新计划（新 draft，ParentID 指向它）
```

第二阶段 Web 项目会在 `draft` 和 `pending_approval` 之间加入 `testing` 状态：测试不过进入 `blocked`，不进待批准。

### 7.3 修改

人说「别动 gz-prod-2」「先发 2 台」这类话时，总管把原计划和这句话交给规划智能体，生成第 N+1 版；原版本标为 `superseded`。卡片展示与上一版的差异（`plan.Diff`）。

## 8. 执行器

执行器是**纯 Go 确定性状态机**，不再绑定 ADK `workflow.DynamicNode`（避免实验特性与框架隐式重试导致有副作用的部署步骤被重复执行）。仅在验证判定和诊断阶段调用 ADK 智能体。步骤日志写入 `coordinator.db` 作为唯一事实来源。

```mermaid
flowchart TD
  A[批准] --> B[二次校验哈希、状态与项目互斥]
  B --> C[执行前复核现状]
  C -- 与 Basis 不一致 --> HP[halted: phase=preflight，不回滚]
  C -- 一致 --> W{下一波次}
  W -- 有 --> S[逐台落库 deploy_started=true 后逐步执行]
  S -- 步骤失败 / 连不上 / 超时 --> H
  S --> V[硬门控 + 验证判定智能体]
  V -- pass --> W
  V -- fail / doubt / 模型故障 --> H
  W -- 没有 --> OK[succeeded：探测回写、按规则记经验、提交手册]
  H[停下] --> R[独立 ctx 回滚当前波次 deploy_started=true 的机器]
  R -- 回滚失败 --> F[failed：看板标红，待人工闭环]
  R -- 回滚成功 --> D[诊断智能体：原因、证据、方案]
  HP --> D
  D --> N[通知人；方案可直接转成新计划]
```

要点：

- **项目级互斥**：同一项目同时只允许一个执行（DB 状态检查 + 进程内锁）；不同项目之间可以并行。批准时即原子占位项目锁，执行器在进入执行前复核之前先在同一事务内原子认领 `approved → running` 并创建 run 记录，杜绝复核期间被撤回造成状态分裂。
- **波次内逐台执行**：不并发，便于第一台失败时立即停下。
- **五类计划外情况**均进入停下流程：
  1. 步骤退出码非 0 或验证硬门控/判定 `fail`；
  2. 执行前复核时，版本或健康与 `Basis` 不一致（**不触发回滚**，直接标 `halted` 且 `phase=preflight`）；
  3. 通道连不上；
  4. 单步超过步骤超时（Runbook 可配，默认 5m）或总耗时超过 `max(2 * estimated, minThreshold)`（默认 `minThreshold=5m`，可配置）；
  5. 验证判定为 `doubt`（含模型超时/故障兜底）。
- **回滚隔离与范围**：
  - 进入每台机器第一个 `deploy` 步骤前先落库 `deploy_started=true`；
  - 停下时仅回滚当前波次内所有 `deploy_started=true` 且尚未确认回滚的机器（即使某台是在 deploy 中途断连或超时也必须尝试幂等回滚）；已通过的波次和未开始的波次不动；
  - **回滚必须使用独立的新 `context.WithTimeout(context.Background(), rollbackTimeout)`**，绝不复用可能已被看门狗 cancel 的执行 `ctx`；
  - 回滚本身失败时进入 `failed`，看板标红，需人工处理后调用 `resolve` 闭环。
  - 回滚就是切回部署前记录的版本目录，不重新下载，耗时可控；`Irreversible` 中的步骤不在自动回滚范围内，已执行过这类步骤时按计划写明的处理方式停下找人。
- **进程重启与优雅停机**：启动时将所有遗留 `running` 计划事务性置为 `halted(process_restarted)`，绝不自动续跑，随后做一遍只读探测并交给诊断智能体。SIGTERM 时停止接收新请求、通知运行中执行器安全中止并落库 `halted`。
- **全局脱敏**：`redact.Scrubber` 在启动时注册所有解析后的凭据、GitLab 令牌和模型密钥，并叠加正则规则（`Bearer`、`glpat-`、`sk-`、私钥块）。DB 日志、SSE 事件、报错和送往模型的尾部输出统一经脱敏器处理。

## 9. 通道层

```go
type Channel interface {
    Exec(ctx context.Context, cmd string, timeout time.Duration) (ExecResult, error)
}
type Investigator interface {
    Investigate(ctx context.Context, question string) (Report, error)
}
```

- **命令包装与防伪造退出码**：每次执行生成随机 `nonce`，在输出末尾打印唯一标记 `__COORDINATOR_RC_<nonce>__=<code>`，防止命令自身的 stdout 包含 `__RC__=0` 伪造成功。
  - Linux：`( 命令 ) 2>&1; echo "__COORDINATOR_RC_<nonce>__=$?"`
  - Windows：PowerShell 脚本以 **UTF-16LE Base64** 经 `-EncodedCommand` 传入；脚本内强制 `[Console]::OutputEncoding = [System.Text.Encoding]::UTF8` 与 `$ErrorActionPreference = 'Stop'`，同时捕获原生命令 `$LASTEXITCODE` 和 PowerShell cmdlet 异常，统一在 `finally` 中输出 nonce 退出码。大输出做流式截断（避免 OOM）。
- **SSH**：`golang.org/x/crypto/ssh`，私钥或密码来自凭据引用；配置连接超时与 keepalive。采用 TOFU 记录主机指纹到 `coordinator.db` 的 `known_hosts` 表，指纹变化立即拒绝连接；机器重装后通过受口令保护的接口重置该主机指纹。
- **opencode 执行**：锁定 opencode **2.6.7** 的 v2 API。创建 `POST /api/session`，再 `POST /api/session/:id/shell` 执行包装命令（不经过模型）；该请求阻塞到命令结束并返回 204，输出从 `GET /api/session/:id/message` 读取后解析 nonce 退出码。记录 `sessionID`。若 HTTP 调用超时，先根据会话消息找到 `shellID` 并 `DELETE /api/shell/:id` 杀掉远端进程（实测 `POST .../interrupt` 不能停止后台 shell），降低“远端进程仍在跑却开始回滚”的竞态风险。
- **现场只读排查（`Investigator`）**：
  - 接口先行解耦，支持通过环境变量 `COORDINATOR_INVESTIGATE_MODE=opencode|allowlist|disabled` 切换，**默认 `allowlist`**。
  - **安全警示**：OpenCode 的 `plan` 模式主要是提示词与默认 edit 限制，并非完整 OS 级沙箱；`opencode.json` 的 bash allowlist 对重定向（`>`、`>>`）、命令替换（`$()`）、`find -delete`、`sed -i` 等存在已知绕过风险。因此：
    1. 若使用 `opencode` 模式，目标机必须声明 `access.readOnlyAccount: true` 并以受限只读 OS 用户运行排查服务；未声明时协调端拒绝启用该模式。客户端遇到未预期的 `permission` 请求一律自动拒绝并记录，排查完成后清理临时会话。模拟实测表明 plan 模式本身不能拦住重定向与 `find -delete`，因此默认保持 `allowlist`；
    2. **默认模式**：`allowlist` 模式由协调端程序硬校验只读命令白名单（拒绝 `;`、`&&`、`||`、`>`、`>>`、`$()`、反引号及危险参数），通过执行通道逐条发送并汇总脱敏证据（验证项 V4）。
- **选择规则**：按服务器的 `access.type` 选择通道；计划步骤本身不含通道信息。

### 9.1 产物分发

- 协调端不往目标机推文件；opencode 也只当命令通道，不传大文件。
- 产物由 CI 或打包机构建后直接上传到产物存储，并回报 sha256 和大小；规划时这些元数据写进计划的 `Artifact`，纳入哈希。
- 目标机执行锁定的下载命令：断点续传（Linux `curl -C -`，Windows `curl.exe -C -`），下载完校验 sha256，不一致按步骤失败处理（触发停下和回滚）。
- 下载凭据预置在目标机上，命令只引用。
- 内部机从哪里拉取（GitLab 通用包仓库、协调端只读下载服务或其他内网存储），取决于网络情况，见 V7。Electron 安装包固定放 RustFS。
- 拉取走不通时，小文件（配置、脚本）可以经通道用 base64 分块写入，作为兜底；大文件不走这条路。

## 10. Web 前端与 Claude Code 视觉规范

- **工程与单二进制部署**：
  - 前端位于 `web/`，技术栈固定为 **`Vite + React 19 + TypeScript + Tailwind CSS v4 + HeroUI v3`**（`@heroui/react` + `@heroui/styles`，底层为 React Aria Components，无 `framer-motion` 和 `<HeroUIProvider>` 负担）。
  - 不使用 Next.js 或任何 Node 服务端运行时。`vite build` 产出静态资源到 `web/dist`，由 Go `//go:embed` 打进单一二进制，生产机器零 Node 依赖。
  - **不引入 A2UI**：计划卡片、诊断报告、逐步日志与版本 diff 全部由后端从数据库锁定快照输出确定性 JSON（不经模型拼界面），前端用统一的 React 组件在对话流内联与右侧看板同步渲染，避免 Web Components 渲染器破坏整体视觉。
- **视觉设计系统（严格遵循根目录 [DESIGN.md](../DESIGN.md)）**：
  - **三层表面节奏（Color-block first, shadow rare）**：
    1. 暖米色画布 `canvas`（`#faf9f5`，墨色字 `ink` `#141413` / 正文 `#3d3d3a`）作为工作台底色，拒绝刺眼纯白与冰冷蓝灰；
    2. 浅米色卡片 `surface-card`（`#efe9de`）配 `1px` `hairline`（`#e6dfd8`）细边框承载说明与表单，几乎不用外部阴影；
    3. **深色代码与终端表面** `surface-dark`（`#181715`，内嵌块 `#1f1e1b`，顶/底状态栏 `#252320`，文字 `#faf9f5` / `#a09d96`）——对应 `DESIGN.md` 的 `code-window-card` 与 `product-mockup-card-dark`，专门承载**只读探测折叠轨迹（Tool Call Trace）、锁定的部署手册命令预览、版本 Diff 块、逐步实时终端输出流**；同时支持一键切换全深色控制台主题。
  - **克制的强调色**：珊瑚橙 `primary`（`#cc785c`，按压态 `#a9583e`）**仅用于核心主操作**（如「批准计划」、发送指令）和关键高亮徽章，绝不大面积铺满；活跃连接与运行脉冲点使用 `accent-teal`（`#5db8a6`），语义状态使用 `success`（`#5db872`）、`warning`（`#d4a017`）、`error`（`#c64545`）。
  - **字体分工**：分区大标题使用衬线体（`Cormorant Garamond` / `Tiempos Headline` 400 字重 + 负字距，绝不加粗）；UI 标签、导航与说明使用人文无衬线（`Inter` 400/500）；所有命令、路径、版本号、sha256、退出码、耗时与日志一律使用 `JetBrains Mono` 等宽字体（水平滚动，不折断命令）。
  - **HeroUI v3 职责边界**：在 `globals.css` 中通过 Tailwind v4 `@theme` 与 `@heroui/styles` 变量覆盖默认圆角（按钮/输入 `8px`、卡片 `12px`、小徽章 `4px–6px`）并关闭浮夸动效；HeroUI v3 负责 Tabs、Modal、Drawer、Popover、Tooltip、Select、口令抽屉等无障碍交互原语；**核心业务视图**（Claude Code 式折叠探测轨迹、内联/看板共用 `<PlanCard />` 与 `<PlanDiff />`、实时终端日志窗 `<RunTerminal />`、紧凑部署矩阵 `<DeployMatrix />`）用 Tailwind v4 按 `DESIGN.md` Token 定制。
- **工作台布局与看板**（第一阶段 A 一步到位）：
  - **左栏（Claude Code 式流式对话）**：消息流中内联展示可折叠的只读工具调用轨迹（如 `probe_cells`、`read_runbook`，默认单行摘要、点击展开深色终端详情）以及确定性 `<PlanCard />`（可直接在对话流内批准、驳回或输入一句话修改）。
  - **右栏（高密度看板）**：
    - 部署矩阵：项目 × 机器，每格紧凑展示等宽版本号、健康状态点、磁盘占用、检查时间；异常高亮。
    - 待批准计划：锁定哈希徽章、产物地址与 sha256、`Irreversible` 不可逆步骤警示框、偏离手册标记、与上一版紧凑 Diff，附珊瑚橙「批准计划」主按钮及驳回/撤回/一句话修改。
    - 发布结果：执行历史与深色 `<RunTerminal />` 逐步实时输出（脱敏）、硬门控/模型判定理由、回滚记录、诊断报告与 `failed` 人工闭环备注。
    - 维护建议（第一阶段 B 启用）：巡检和执行产生的建议，可忽略，也可一键「据此出计划」。
    - 待评审 issue/MR：第一阶段提供折叠占位提示（第二阶段启用）。
- **访问与鉴权**：
  - `GET /healthz`（自身存活、DB、清单加载状态、最近巡检时间）与只读查询/SSE 不需口令（返回内容均已脱敏）。
  - 所有写接口（对话、批准、驳回、撤回、人工闭环、修改、忽略建议、据此出计划、重置 SSH 指纹）统一走 `RequireToken` 中间件：只从请求头读取口令（拒绝 URL query），使用 `crypto/subtle.ConstantTimeCompare` 校验并附简易失败限流（防暴力猜解）。
  - 口令是共用的，`ApprovedBy` 只能记为「口令持有人」加来源 IP，分不出具体是谁；需要审计到人时再加个人账号。

## 11. 巡检（第一阶段 B）

- 默认每 30 分钟一次，可配置。对所有格子做只读探测：版本、健康（无 `healthUrl` 回退端口/进程）、磁盘、服务状态、超出 `keepReleases` 的旧版本目录。
- **与执行器避让**：巡检自动跳过当前存在 `running` 计划的项目（不写观测数据、不报版本不一致或重启瞬间 `unhealthy`），防止灰度波次误报。
- **建议去重与生命周期**：
  - 定义 `dedupe_key = sha256(kind + ":" + project + ":" + server)`，状态机为 `open | dismissed | planned | resolved`；
  - 检测项：连不上、不健康、磁盘超过 90%、同一项目多机版本不一致（排除灰度标签）、多余旧版本目录（只提建议，不自动删）；
  - 同 `dedupe_key` 在 `open` 时合并累加次数并更新最新证据；连续 2 次巡检恢复正常自动置 `resolved`；`dismissed` 在未恢复期间不重复弹窗，但先恢复后复发允许重新打开。
- 对不健康等非断连异常，可调用 `Investigator` 把现场排查证据附在建议里；巡检永远不动手，人点「据此出计划」才转给规划智能体。

## 12. 经验沉淀（第一阶段 B）

- 存放在清单仓库的 `knowledge/` 目录下，一条一行，格式：`YYYY-MM-DD [planID|manual] 内容`；写入前统一经过 `redact.Scrubber` 脱敏。
- **写入时机（避免无价值噪音提交）**：
  - 执行成功但**耗时显著偏离预估**（例如偏差 > 30% 且 > 60 秒）：记一条（常规无异常成功仅记 SQLite 执行历史）；
  - 执行停下 / 回滚：记原因和处置结果；
  - 诊断有了新结论：记到相关项目和机器；
  - 人说「记一下」（需已认证 `ctx`）：按原话记。
- **读取上限**：规划、诊断、验证判定时，仅注入相关项目最近 15 条和涉及机器各最近 10 条，控制上下文长度。条目大幅增长后再评估检索。

## 13. 配置、降级与部署

- 单个二进制，以 systemd 服务方式运行在内网机器上。
- 环境变量：
  - 监听地址（默认仅内网）、数据目录（含 `coordinator.db`、`adk_sessions.db`、清单仓库克隆）；
  - 清单仓库地址与 GitLab 令牌；
  - 产物存储地址与凭据（RustFS 等兼容 S3 的存储，协调端只用来读元数据）；
  - 模型地址、密钥、名称；
  - 操作口令；
  - 巡检间隔（默认 `30m`）、单步默认超时（`5m`）、看门狗最小阈值（`5m`）、回滚超时（`5m`）；
  - `COORDINATOR_INVESTIGATE_MODE`（`opencode | allowlist | disabled`）；
  - 各通道凭据变量。
- **无模型 / 模型宕机降级**：看板、手动探测、巡检基础告警、已批准计划的回滚仍正常工作；验证判定遇到模型不可用一律兜底 `doubt` 并停下。无模型时发布不能成功，因为 verify 无法得到 `pass`。
- **优雅停机**：收到 SIGTERM/SIGINT 时停收新请求、等待当前 DB/git 写入结束、通知运行中执行器安全中止并置 `halted`。
- **自身发布**：第一阶段手动更新；稳定后再考虑纳入清单。

## 14. 验证项

动手实现主力模块前先用 `spikes/` 最小原型确认，结果写回本节后清理临时原型。

| 编号 | 要确认什么（含通过标准） | 不成立时的退路 |
| --- | --- | --- |
| V1 | *（非阻塞，主路径已改为 React 内联确定性 `<PlanCard />` 按钮与 `approve_plan` 工具）* 仅作备选了解 ADK Go `RequireConfirmation` 行为 | 直接采用对话流内联确定性计划卡片 + 持久化 `ApprovePlan` |
| V2 | *（非阻塞，主路径已定为纯 Go 状态机）* 仅作备选了解 `workflow.DynamicNode` 行为 | 直接采用纯 Go 状态机编排执行器，仅判定与诊断调智能体 |
| V3 | 内部机 opencode 实际版本与 v2 API：`POST /api/session`、`POST /api/session/:id/shell`（阻塞至结束并返回 204，输出经 `GET /api/session/:id/message`）、超时后 `DELETE /api/shell/:id`（`interrupt` 不能杀掉后台 shell）、鉴权 `OPENCODE_SERVER_PASSWORD`。目标版本锁定 **2.6.7** | 内部机统一升级并锁定 2.6.7；1.x 旧路径不再兼容 |
| V4 | opencode `plan` 模式 + `opencode.json` 能否拦截：`edit`/`write`、`cat /etc/hostname > /tmp/pwn`、`echo $(touch /tmp/pwn)`、`find /tmp -name pwn -delete`、`sed -i`。模拟实测：1.19.6 与 v2.5.1 均出现重定向/`find -delete` 等未拦截执行 | 维持默认 `allowlist`；`opencode` 模式仅在只读账号已声明且五条逃逸重测全拦后启用，未确认只读账号时拒绝启用 |
| V5 | *（已移除：前端已定为 React 19 + HeroUI v3，不引入 A2UI）* | — |
| V6 | **（阻断，第一个做）** 选定模型在 `openaimodel` Chat Completions 下工具调用与 `ResponseSchema` 连续 10 次稳定性；能否根据只读探测起草可用的部署手册。**2026-12-29 实测通过**：智谱 `glm-5.3-flash`（`https://open.bigmodel.cn/api/paas/v4`，thinking disabled） | 换模型；规划已拆为结构化意图 + 程序渲染，本身已显著降低模型负担 |
| V7 | 每台内部机能否通过 HTTP 访问 GitLab、协调端或其他内网存储；Windows 内部机能否出网、代理怎么配；现有 Jenkins 是怎么把文件送进内部机的 | 小文件经通道 base64 兜底；大文件必须先打通一条内网拉取路径，否则该机器暂不纳入产物分发，只能用现场构建兜底 |

## 15. 第一阶段模块与验收

第一阶段拆成 A、B 两段。**开工前先做 V6 把模型定下来**：模型不定，规划、诊断、首次接入都没法验证。

**第一阶段 A：发布闭环**（按依赖顺序，可并行项已标注）

- **M0** 工程骨架、横切基础（`config`/`redact`/`auth`/双 SQLite `store`）与验证原型（V6 优先，其次 V3、V7）。
- **M1** 清单仓库（`inventory`：串行 git、解析、校验；观测数据不回写 Git）。*（可与 M2、M4 并行）*
- **M2** 通道层（`channel`：SSH TOFU、opencode 执行、跨 OS nonce 包装）与产物下载命令（`artifact`：续传、sha256 校验）。
- **M3** 只读探测与观测数据（`probe`/`observe`，含 `allowlist` 只读命令校验，供规划和诊断使用）。
- **M4** 部署手册与安全模板引擎（`runbook`：OS 分节、版本目录切换、产物变量、`irreversible` 标记、白名单变量与 quoting、回滚安全 lint）。*（可与 M1、M2 并行）*
- **M5** 计划核心（`plan`：哈希锁覆盖 `Artifact`/`Irreversible`、意图构建、校验器、SQLite 原子状态机）。
- **M6** 纯 Go 确定性执行器（`executor`：互斥、复核、看门狗、独立 `ctx` 回滚、`deploy_started`、启动恢复）。
- **M7** ADK 智能体与工具（`tools`/`agents`：总管、规划（含首次接入起草手册）、验证判定、诊断；`ProbeCache` 与判定防注入）。
- **M8** Web API、鉴权/限流中间件与 SSE 事件流（`internal/web`，含对话流工具轨迹事件与确定性卡片 JSON）。
- **M9** Claude Code 风格前端控制台（`web/`：`Vite + React 19 + Tailwind CSS v4 + HeroUI v3`，严格遵循 [DESIGN.md](../DESIGN.md)）。
- **M10** 进程组装、`go:embed` 单二进制打包、systemd 与第一阶段 A 端到端验收（`cmd/coordinator`、`deploy/`）。

**第一阶段 B：运维增强**

- **M11** 定时巡检与维护建议（`patrol`/`suggest` + 前端维护建议面板）。
- **M12** 经验沉淀（`knowledge`）。
- **M13** opencode 现场只读排查（`channel/investigate*`，按 V4 决定是否启用 `opencode` 模式）。

详细任务、文件清单、接口签名与测试命令见 [第一阶段模块化实施计划](superpowers/plans/2026-12-24-phase1-coordinator.md)。

**第一阶段 A 验收**（环境：至少 1 台 opencode 内部机、1 台 SSH 外部机、1 台 Windows 机）：

1. 新项目首次接入（含无 `healthUrl` 项目）→ 摸目标机、起草部署手册并随计划批准 → 计划标注「验证依据较弱」→ 第二次发布复用手册。
2. 一句话出计划 → 一句话修改 → 批准 → 内部机经 opencode 自取产物并校验 → 两个波次成功 → 观测数据入库。
3. 产物 sha256 不一致 → 步骤失败，停下并回滚当前波次。
4. 灰度波次验证不过 → 切回上一版本目录 → 正式机不动 → 诊断带方案回来。
5. 批准后人为改动一台机器的版本 → 执行前复核拦下，且**不触发回滚**。
6. 执行中断开一台机器 → 停下并回滚当前波次已开始 deploy 的机器。
7. 耗时超过 `max(2 * estimated, minThreshold)` 或单步超时 → 看门狗触发停下，用独立 `ctx` 完成回滚。
8. 验证结果模棱两可（或判定模型不可用）→ 判 `doubt` 停下并回滚。
9. 含 `irreversible` 步骤的计划 → 卡片单独标出并写明失败处理；没写明的计划进不了待批准。

**第一阶段 B 验收**：

1. 巡检发现服务不健康 → 带现场排查证据的维护建议（跳过正在发布的项目，重复巡检不重复建建议）。
2. 执行耗时显著偏离预估、停下回滚、人说「记一下」→ 按规则写入经验并提交。
3. 旧版本目录超出 `keepReleases` → 巡检提清理建议，不自动删除。

## 16. 第二、三阶段接入点

- **GitLab 评审**：新增评审智能体，工具为读取 issue、MR、MR 变更文件。结果进看板的「待评审」；评审通过的条目可以组装进计划（计划结构里的 `Includes`）。
- **Web e2e 测试智能体**：新增测试智能体，根据计划和其中包含的需求写测试用例，在测试环境执行 e2e，报告挂在计划上。计划状态在 `draft` 和 `pending_approval` 之间加入 `testing`。
- **CI 接管（第二阶段）**：接 GitLab webhook（合并 MR、打 tag）触发构建，产物进产物存储，测试环境自动部署。完成这一项并做完第三阶段的 Electron 打包后，即可停用 Jenkins。
- **Electron 灰度验证**：作为 `canary-then-prod` 项目在灰度波次后的验证步骤，调用你已有的验证，结果交给判定智能体。
- **Electron 打包与发布（第三阶段）**：
  - 在带「打包机」标签的机器上构建、签名（macOS 包需要 macOS 机器和证书），用 S3 分片上传到 RustFS，回报 sha256 和大小；计划加入「构建」波次。
  - 发布是更新 RustFS 上的更新清单（electron-updater 的 `latest.yml` 等）：先发灰度渠道或用 `stagingPercentage` 按比例放量，再切正式渠道。
  - 回滚是把更新清单指回上一版。已经升级的客户端退不回去，计划里按 `Irreversible` 标出。
  - RustFS 里保留当前正式版、当前灰度版和最近 N 个版本，其余由巡检提清理建议。
  - 待定：用户客户端怎么访问 RustFS（存储桶匿名只读，还是前面挂下载域名；外网客户端能否访问）。
- **新项目零接入**：给出 GitLab 仓库地址后，智能体读仓库判断类型和构建方式，生成清单条目草稿（以提交的方式给人审），再走首次接入的部署手册流程。
