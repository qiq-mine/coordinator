# coordinator 技术方案

本文是 [需求与设计结论](requirements.md) 的实现方案，重点是第一阶段（正式环境多机多系统的发布与巡检），第二、三阶段只给出接入点。
标「验证项」的地方是依赖外部框架行为、需要在动手前用最小原型确认的点，见第 14 节。

## 1. 总体架构

```mermaid
flowchart LR
  subgraph Browser["浏览器"]
    Chat["对话"]
    Board["看板（A2UI 渲染）"]
  end

  subgraph Coord["协调端（内网一台机，单个 Go 进程）"]
    API["HTTP API + SSE"]
    Root["总管智能体"]
    Planner["规划智能体"]
    Diag["诊断智能体"]
    Patrol["巡检智能体"]
    Judge["验证判定智能体"]
    Exec["执行器（程序）"]
    Policy["计划校验（程序）"]
    Store[("SQLite：计划 / 执行日志 / 会话 / 建议")]
    Repo[("清单仓库本地克隆")]
    Ch["通道层"]
  end

  subgraph Targets["目标机器"]
    OC["内部机：opencode serve"]
    SSH["外部机：sshd"]
  end

  GitLab[("GitLab：清单仓库 / 项目仓库")]

  Chat --> API --> Root
  Board --> API
  Root --> Planner & Diag & Patrol
  Planner --> Policy --> Store
  API -- "人批准" --> Exec
  Exec --> Judge
  Exec --> Diag
  Planner & Diag & Patrol & Exec --> Ch
  Ch --> OC & SSH
  Repo <--> GitLab
  Planner & Patrol & Exec --> Repo
```

核心思路：

1. **推理交给 ADK，动手交给程序。** 智能体可以读、可以想、可以出计划，但没有任何能改动机器的工具。改动机器只有一条路：人批准计划之后，由执行器按锁定的命令执行。
2. **计划是数据，不是对话。** 计划先按固定结构生成，再经过程序校验，然后存库、锁定哈希。看板上的计划卡片由程序根据计划数据生成，不让模型自由发挥，保证你看到的就是将要执行的。
3. **知识在清单仓库里。** 清单、部署手册、经验都是 GitLab 仓库里的文件，人和智能体都通过提交来改。

## 2. 技术栈

| 项 | 选型 | 说明 |
| --- | --- | --- |
| 语言 | Go（跟随 ADK 要求，当前为 1.26） | 单个二进制，部署简单 |
| 智能体框架 | `google.golang.org/adk/v2`（当前 v2.11.0） | 用 `llmagent`、`workflow`、`tool/functiontool`、`session/database`、`runner` |
| 模型 | 待定；接入路径为 `model/openaimodel` 的 Chat Completions 模式 | 国内模型和 vLLM 都提供 OpenAI 兼容接口。该包是实验特性 |
| 存储 | SQLite（`github.com/glebarez/sqlite`，纯 Go，ADK 自身也依赖它） | 计划、执行日志、建议、对话，以及 ADK 会话 |
| SSH | `golang.org/x/crypto/ssh` | |
| Git | 调用系统 `git` 命令操作清单仓库的本地克隆 | 比纯 Go 实现更省心，凭据用 GitLab 令牌 |
| 前端 | A2UI 官方 Web 渲染器，加少量普通页面组件 | 见第 10 节 |

## 3. 代码结构

```text
cmd/coordinator/        入口：读配置、组装依赖、启动 HTTP 和定时任务
internal/config/        配置（环境变量）
internal/inventory/     清单仓库：拉取、解析、校验、回写观测字段、提交推送
internal/channel/       通道层：SSH、opencode 执行、opencode 现场排查
internal/probe/         只读探测：版本、健康、磁盘、进程
internal/plan/          计划结构、校验器、哈希锁定、状态机、存储
internal/executor/      执行器：逐步执行、超时监控、回滚、执行日志
internal/agents/        ADK 智能体定义：总管、规划、诊断、巡检、验证判定
internal/tools/         给智能体用的只读工具（全部 functiontool）
internal/knowledge/     经验和部署手册的读写
internal/suggest/       维护建议
internal/web/           HTTP API、SSE、A2UI 消息生成、静态文件
web/                    前端
```

## 4. 清单仓库

独立的 GitLab 仓库（例如 `ops/coordinator-inventory`），协调端在本地保留一份克隆。

```text
inventory.yaml              服务器、项目、部署格子（人填 + 智能体回写 observed）
runbooks/<project>.md       部署手册（智能体维护，经批准后提交）
knowledge/projects/<name>.md  项目经验
knowledge/servers/<name>.md   机器经验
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
    build: npm ci && npm run build      # 构建命令，或写 artifact: <产物地址模板>
    verify: pre-release-e2e      # pre-release-e2e | canary-then-prod | smoke
    rollback: 用发布前备份还原    # 人话即可，部署手册里会落成具体命令
    healthUrl: http://127.0.0.1:8080/healthz   # 可选
    dependsOn: [api]
    notes: 发布后 CDN 要等 5 分钟才刷新，别急着判失败

deployments:
  - project: portal
    server: gz-prod-1
    dir: /srv/portal
    port: 8080
    service: portal
    observed:                    # 智能体回写，人不填
      version: v1.4.2
      status: healthy            # healthy | unhealthy | unreachable | unknown
      checkedAt: 2026-12-24T13:00:00Z
```

- **凭据**只写引用：`env:变量名` 或 `file:路径`，实际值在协调端机器上，不进仓库，也不进模型上下文。
- **校验**：加载时检查引用完整性（格子引用的服务器和项目都存在）、必填字段、枚举值。出错时拒绝加载，并在看板上提示具体是哪一行。

### 4.2 写入规则

| 内容 | 谁写 | 怎么写 |
| --- | --- | --- |
| 人填字段 | 人 | 人自己提交。智能体永远不改，觉得有问题时只提维护建议 |
| `observed` | 智能体 | 只在版本或状态发生变化时提交，避免每次巡检都产生提交；提交信息写明原因 |
| 经验 | 智能体 / 人 | 执行结束、诊断结束或人说「记一下」时追加并提交 |
| 部署手册 | 智能体 | 随计划一起批准；执行成功后才提交。执行失败时，修订版随下一份计划再批 |

提交前先 `git pull --rebase`。遇到冲突时放弃本次回写并重新拉取，不覆盖人的改动。

## 5. 部署手册

每个项目一份 Markdown 文件，前面是给人看的说明，后面是一个机器可读的步骤块。

````markdown
# portal 部署手册

适用：Linux，on-target 构建。最后修订：2026-12-24，计划 plan-xxxx。

## 说明
- 服务由 systemd 管理，单元名 portal。
- 构建产物在 dist/，nginx 直接读这个目录。
- 坑：npm ci 在 gz-prod-1 上需要走内网镜像（见经验）。

## 步骤
```yaml
precheck:
  - name: 磁盘余量大于 10%
    run: df -P {{dir}} | awk 'NR==2 { exit ($5+0 > 90) }'
deploy:
  - name: 备份
    run: rm -rf {{dir}}.bak && cp -a {{dir}} {{dir}}.bak
  - name: 切到目标版本
    run: cd {{dir}} && git fetch --tags --force && git checkout -f --detach {{ref}}
  - name: 构建
    run: cd {{dir}} && npm ci && npm run build
  - name: 重启
    run: sudo systemctl restart {{service}}
verify:
  - name: 健康检查
    run: curl -fsS -o /dev/null -w '%{http_code}' {{healthUrl}}
rollback:
  - name: 还原备份
    run: rm -rf {{dir}} && mv {{dir}}.bak {{dir}} && sudo systemctl restart {{service}}
```
````

- **首次接入**：规划智能体用只读工具摸目标机（目录结构、`systemctl` 或 Windows 服务、监听端口、进程、已有脚本），参考同类项目的手册起草一份，随第一份计划一起交给人批准。
- **之后**：计划里的步骤由手册渲染出来；如果规划智能体认为这次需要偏离手册（比如多一步迁移），偏离的部分在计划卡片上单独标出来。
- **变量**：只能使用格子、项目、计划里已有的值（`dir`、`port`、`service`、`ref`、`version`、`healthUrl`、`previousVersion` 等）。缺值时渲染失败，计划不能进入待批准。

## 6. 智能体设计

所有智能体都用 `llmagent` 构建，挂载的工具全部是只读的。

| 智能体 | 触发 | 工具 | 输出 |
| --- | --- | --- | --- |
| 总管 | 对话消息 | 转交给子智能体；查询计划、执行、建议；`approve_plan`、`reject_plan`、`note` | 回复文字或 A2UI 卡片 |
| 规划 | 总管转交；诊断后重新出方案 | `read_inventory`、`read_runbook`、`read_knowledge`、`probe_cells`、`investigate`（现场只读排查）、`list_similar_projects` | 计划草稿（按 `ResponseSchema` 输出的固定结构） |
| 验证判定 | 执行器在每个验证步骤之后调用 | 无（输入是验证输出、计划里的验证标准、经验） | `pass` / `fail` / `doubt`，附理由 |
| 诊断 | 执行停下后 | `probe_cells`、`investigate`、`read_run_log`、`read_knowledge` | 原因、证据、可选方案；可直接交给规划智能体出新计划 |
| 巡检 | 定时 | `probe_cells`、`investigate`、`read_knowledge` | 维护建议 |

### 6.1 批准为什么不交给模型

批准有两个入口：

- 看板上的「批准」按钮，直接调用 API。
- 对话里说「批准」。总管调用 `approve_plan`，这个工具配置了 `RequireConfirmation`，对话里会弹出确认卡片，人点确认后才真正生效。

两条路最后都进入同一个程序函数 `ApprovePlan(planID, hash, by)`。这个函数会校验口令、计划状态，以及哈希与卡片上展示的版本一致。由于 ADK Go 的工具确认还是实验特性，计划的批准状态始终以我们自己的数据库为准，不依赖 ADK 会话里的确认记录（验证项 V1）。

### 6.2 计划校验器

规划智能体输出的计划草稿必须先通过程序校验，才能进入待批准。不通过时，把错误交回规划智能体修正，最多重试 2 次，仍不通过就把问题告诉人。

- 目标机器、格子都在清单里。
- 每个会改动机器的步骤所在的格子，都有验证步骤和回滚步骤。
- 带「正式」标签的机器数超过 1 台时，必须分波次；带「灰度」标签的机器（没有的话取第一台）排在第一波。
- 命令只能来自部署手册的渲染结果；偏离手册的步骤必须标为 `deviation` 并写明理由。
- 现状依据来自本次规划时的实际探测，不能只抄清单里的 `observed`。
- 时长预估、停机说明、风险与不确定这几项必须填写；风险可以写「无」，但不能留空。

## 7. 计划

### 7.1 数据结构（要点）

```go
type Plan struct {
    ID, Title, Request string
    Revision     int
    ParentID     string          // 修改或重新出方案时指向上一版
    Project      string
    Ref, Version string
    Basis        []BasisItem      // 现状依据：每个格子的版本、健康、探测时间、异常
    Waves        []Wave           // 每波：格子列表、步骤（precheck/deploy/verify）、回滚步骤、通过标准
    Untouched    []string         // 不动的格子及原因
    FailurePlan  FailurePlan      // 停在哪、回滚到什么、哪些不动
    Risks, Uncertainties []string
    Impact       Impact           // 预估时长、是否停机
    Deviations   []Deviation      // 偏离部署手册的步骤
    RunbookDraft string           // 首次接入或修订时附带的手册草稿
    Status       PlanStatus
    Hash         string           // 批准时锁定：Waves、Ref、Version、FailurePlan、RunbookDraft
    ApprovedBy   string
    ApprovedAt   time.Time
}
```

### 7.2 状态机

```mermaid
stateDiagram-v2
  [*] --> draft: 规划智能体出草稿
  draft --> pending_approval: 通过校验
  draft --> blocked: 校验失败或缺信息
  pending_approval --> approved: 人批准
  pending_approval --> superseded: 人一句话修改，生成新版本
  pending_approval --> rejected: 人驳回
  approved --> running: 执行器开跑
  running --> succeeded: 全部波次通过
  running --> halted: 计划外，已按预案回滚
  running --> failed: 回滚也失败，需要人工
  halted --> [*]: 诊断给出新计划（新的 draft，ParentID 指向它）
```

第二阶段 Web 项目会在 `draft` 和 `pending_approval` 之间加一个 `testing` 状态：测试不过就进入 `blocked`，不进待批准。

### 7.3 修改

人说「别动 gz-prod-2」「先发 2 台」这类话时，总管把原计划和这句话一起交给规划智能体，生成第 N+1 版；原版本标为 `superseded`。卡片上会显示与上一版的差异。

## 8. 执行器

执行器是程序，不是模型。实现上用 ADK `workflow` 的 `DynamicNode` 编排：执行步骤用函数节点，验证判定用智能体节点。步骤日志写进我们自己的表，作为唯一的事实来源（验证项 V2）。

```mermaid
flowchart TD
  A[批准] --> B[校验哈希与状态]
  B --> C[执行前复核现状]
  C -- 与依据不一致 --> H
  C -- 一致 --> W{下一波次}
  W -- 有 --> S[逐台逐步执行]
  S -- 步骤失败 / 连不上 / 超时 --> H
  S --> V[验证步骤输出交给判定智能体]
  V -- pass --> W
  V -- fail / doubt --> H
  W -- 没有 --> OK[成功：探测回写、记经验、提交手册]
  H[停下] --> R[按失败预案回滚当前波次已改动的机器]
  R --> D[诊断智能体：原因、证据、方案]
  D --> N[通知人；方案可直接转成新计划]
```

要点：

- **同一项目同时只允许一个执行**；不同项目之间可以并行。
- **波次内逐台执行**，不并发，便于在第一台失败时就停下。
- **计划外的五种情况**都会进入「停下」：
  1. 步骤退出码非 0；
  2. 执行前复核时，版本或健康与依据不一致；
  3. 通道连不上；
  4. 总耗时超过预估的 2 倍（看门狗定时检查）；
  5. 判定智能体给出 `fail` 或 `doubt`。
- **回滚范围**：只回滚当前波次里已经执行过部署步骤的机器；已通过的波次和未开始的波次不动。回滚本身失败时进入 `failed`，看板上标红，需要人工处理。
- **进程重启**：执行中的计划一律视为「被中断」，进入 `halted`，不会自动续跑（续跑可能重复执行有副作用的步骤）。随后先摸一遍现状，再交给诊断智能体。
- **输出处理**：命令输出写日志前做脱敏（凭据引用解析出的值、常见令牌格式），交给模型的只是尾部若干行。

## 9. 通道层

```go
type Channel interface {
    Exec(ctx context.Context, cmd string, timeout time.Duration) (ExecResult, error)
}
type Investigator interface {   // 仅 opencode 实现
    Investigate(ctx context.Context, question string) (Report, error)
}
```

- **命令包装**：所有通道执行的都是同一种包装后的脚本，输出末尾打印退出码标记。这样只能拿回文本的通道（opencode）也能拿到可靠的退出码。
  - Linux：`( 命令 ) 2>&1; echo "__RC__=$?"`
  - Windows：PowerShell 脚本，用 `-EncodedCommand` 传入，避免引号和编码问题。
- **SSH**：`golang.org/x/crypto/ssh`，私钥或密码来自凭据引用；首次连接记录主机指纹，之后指纹变化就拒绝连接。
- **opencode 执行**：创建会话，调用会话的 shell 接口执行包装后的命令，不经过模型；从返回值或消息列表里解析退出码标记。opencode 的服务端接口变化较快，因此在内部机上统一锁定一个版本，适配代码只针对这个版本（验证项 V3）。
- **opencode 现场排查**：向机器上的 opencode 发起一次提问（例如「portal 健康检查返回 502，查原因」），使用只读的 agent：内置的 plan 模式加 `opencode.json` 权限配置，禁止编辑，bash 只放行白名单里的只读命令（`cat`、`tail`、`journalctl`、`systemctl status`、`ss`、`ps`、`Get-Content`、`Get-Service` 等）。拿回的报告作为证据交给诊断或巡检智能体（验证项 V4）。
- **选择规则**：按服务器的 `access.type` 选择通道；计划步骤本身不含通道信息。

## 10. Web 与 A2UI

- **后端**：同一个 Go 进程提供 HTTP API、SSE（看板实时刷新）和前端静态文件。
- **A2UI 的使用边界**：
  - 计划卡片、批准确认、诊断报告：由程序根据数据库里的数据生成 A2UI 消息，不经过模型，保证卡片内容与锁定的计划一致。
  - 对话中的临时展示（比如「看看 api 的现状」返回一张表）：允许模型生成 A2UI，用 `go.alis.build/adk/a2ui` 做格式校验（验证项 V5）。
- **看板**（第一阶段）：
  - 部署矩阵：项目 × 机器，每格显示版本、健康、检查时间；异常高亮。
  - 待批准计划：计划卡片，带批准、驳回和「一句话修改」输入框。
  - 发布结果：执行历史，展开可看逐步日志、判定理由、回滚记录和诊断。
  - 维护建议：巡检和执行产生的建议，可以忽略，也可以「据此出计划」。
- **访问**：读接口不需要鉴权（仅限内网）；对话、批准、驳回、忽略建议需要请求头带上口令。口令在协调端以环境变量配置。

## 11. 巡检

- 默认每 30 分钟一次，可配置。对所有格子做只读探测：版本、健康、磁盘、服务状态。
- 发现以下情况时生成维护建议，同类建议自动合并、不重复提：
  - 连不上；
  - 不健康；
  - 磁盘超过 90%；
  - 同一项目多台机器版本不一致（且不在灰度中）；
  - 残留的旧备份占用空间。
- 对「不健康」和「连不上以外的异常」，巡检智能体可以调用 opencode 现场排查，把证据附在建议里。
- 巡检只提建议，永远不动手。人点「据此出计划」时才转给规划智能体。

## 12. 经验沉淀

- 存放在清单仓库的 `knowledge/` 目录下，一条一行，带日期和来源（计划编号或「手动」）。
- 写入时机：
  - 执行成功：记一条（实际用时与预估的差距）；
  - 执行停下：记原因和处置结果；
  - 诊断有了结论：记到相关的项目和机器上；
  - 人说「记一下」：按原话记。
- 读取：规划、诊断、验证判定时，带上相关项目最近若干条和涉及机器的经验。条目多了以后再考虑用 ADK 的 memory 做检索，第一阶段不需要。

## 13. 配置与部署

- 单个二进制，以 systemd 服务方式运行在内网那台机器上。
- 配置全部来自环境变量：
  - 监听地址；
  - 数据目录（SQLite、清单仓库克隆）；
  - 清单仓库地址和 GitLab 令牌；
  - 模型地址、密钥、名称；
  - 口令；
  - 巡检间隔；
  - 各通道的凭据变量。
- 自身的发布：第一阶段手动更新；稳定后可以把协调端自己也写进清单，由它出计划更新自己（需要特别处理「执行到一半重启自己」的问题，暂不做）。

## 14. 验证项

动手实现前先用最小原型确认以下几点，结果写回本文。

| 编号 | 要确认什么 | 不成立时的退路 |
| --- | --- | --- |
| V1 | ADK Go 的 `RequireConfirmation` 能否配合 `session/database` 使用；确认卡片在服务重启后是否还有效 | 对话里的批准改为直接返回计划卡片，人在卡片上点按钮，不走 ADK 的确认机制 |
| V2 | `workflow` 的 `DynamicNode` 能否满足「逐步执行、出错即停、调用智能体节点判定」，以及重启后的行为 | 执行器改用普通 Go 代码编排，只在判定和诊断时调用智能体 |
| V3 | 你内部机上 opencode 的版本、shell 接口的路径和返回格式、鉴权方式 | 针对实际版本写适配代码；必要时统一升级内部机的 opencode |
| V4 | opencode 只读排查的权限配置是否真的能拦住写操作 | 不用 opencode 的智能体，改由诊断智能体通过执行通道逐条发送白名单里的只读命令 |
| V5 | `go.alis.build/adk/a2ui` 与 ADK v2.11 的兼容性，以及官方 Web 渲染器的可用组件 | 自己按 A2UI 规范生成消息；看板的复杂部分用普通组件 |
| V6 | 选定的模型在 `openaimodel` Chat Completions 模式下，工具调用和固定结构输出是否稳定 | 换模型；或者把规划拆成「先选格子和版本，再由程序渲染步骤」，降低对模型的要求 |

## 15. 第一阶段交付

按依赖顺序：

1. 清单仓库读写、校验、观测字段回写。
2. 通道层：SSH、opencode 执行，附带验证项 V3。
3. 只读探测，以及巡检和维护建议（不依赖模型的部分）。
4. 计划结构、校验器、状态机、哈希锁定、存储。
5. 执行器：逐步执行、看门狗、回滚、执行日志，附带验证项 V2。
6. 智能体：规划、验证判定、诊断、巡检、总管，附带验证项 V1、V6。
7. 部署手册的起草与修订流程。
8. Web：API、SSE、看板四块、A2UI 计划卡片，附带验证项 V5。
9. opencode 现场排查，接入诊断和巡检，附带验证项 V4。

**验收标准**：用一套至少包含 1 台 opencode 内部机、1 台 SSH 外部机、1 台 Windows 机的环境，完成下列场景：

- 一句话出计划 → 一句话修改 → 批准 → 两个波次成功 → 清单回写、经验记录。
- 灰度波次验证不过 → 自动回滚灰度机 → 正式机不动 → 诊断带方案回来。
- 批准后人为改动一台机器的版本 → 执行前复核拦下。
- 执行中断开一台机器 → 停下并回滚当前波次。
- 巡检发现服务不健康 → 带现场排查证据的维护建议。
- 新项目首次接入 → 智能体起草部署手册并随计划批准 → 第二次发布复用手册。

## 16. 第二、三阶段接入点

- **GitLab 评审**：新增评审智能体，工具为读取 issue、MR、MR 变更文件。结果进看板的「待评审」；评审通过的条目可以组装进计划（计划结构里的 `Includes`）。
- **Web e2e 测试智能体**：新增测试智能体，根据计划和其中包含的需求写测试用例，在测试环境执行 e2e，报告挂在计划上。计划状态在 `draft` 和 `pending_approval` 之间加入 `testing`。
- **Electron 灰度验证**：作为 `canary-then-prod` 项目在灰度波次后的验证步骤，调用你已有的验证，结果交给判定智能体。
- **Electron 打包**：在带「打包机」标签的机器上执行构建，产物作为后续波次的输入；计划里加入「构建」波次。
- **新项目零接入**：给出 GitLab 仓库地址后，智能体读仓库判断类型和构建方式，生成清单条目草稿（以提交的方式给人审），再走首次接入的部署手册流程。
