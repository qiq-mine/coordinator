# 验证原型（Spikes）与外部接口契约

本文记录第一阶段开工前及 B 段所需的外部依赖验证项（对应 `docs/design.md` §14）。

## 当前环境状态

当前开发环境未配置真实模型接口（`COORDINATOR_MODEL_BASE_URL` / `COORDINATOR_MODEL_API_KEY` / `COORDINATOR_MODEL_NAME`）、内网 opencode 实例与产物存储地址。因此：
- M0–M6、M8–M10 先以严格的单元测试、契约适配层和 fake/httptest 端到端测试跑通；
- 真实环境就绪后，按以下脚本与通过标准逐项执行并把结论回填到 `docs/design.md` §14。

## V6（阻断：模型工具调用与结构化意图）

**通过标准**：选定模型在 `openaimodel` Chat Completions 模式下：
1. 连续 10 次稳定触发工具调用与 `ResponseSchema` 结构化输出；
2. 给定一台机器的只读探测结果（目录、systemd/Windows 服务、监听端口、进程），能够起草可被 `runbook.Parse` 解析、通过 `runbook.LintSafety` 且符合版本目录结构的部署手册。

脚本：`go run ./spikes/v6_model_check`。脚本会先连续 10 次要求模型触发 `read_inventory` 工具调用，再检查结构化意图与手册起草。未配置上述三个环境变量时明确报错并非零退出，不会假装通过。假模型单测覆盖成功、未配置、非法 JSON 与工具调用，日志不含 API key。

**待填实测环境变量**：
```bash
export COORDINATOR_MODEL_BASE_URL="https://model.internal/v1"
export COORDINATOR_MODEL_API_KEY="..."
export COORDINATOR_MODEL_NAME="..."
go run ./spikes/v6_model_check
```

当前开发环境仍未配置真实模型，**V6 真实模型实测尚未执行**，结论不得回填为通过。

## V3（内部机 opencode 执行接口）

**待确认**：
1. opencode 实际版本号；
2. `POST /session`、`POST /session/:id/shell`、`POST /session/:id/abort` 路径与请求/响应 JSON 字段；
3. `OPENCODE_SERVER_PASSWORD`（Basic Auth / Bearer）鉴权方式。

## V7（内部机产物拉取网络路径）

**待确认**：
1. 每台内部机能否通过 HTTP 访问 GitLab 通用包仓库、协调端只读下载服务或内网对象存储（RustFS）；
2. Windows 内部机出网与代理配置；
3. 现有 Jenkins 向内部机分发文件的路径。

## V4（B 段：opencode 只读排查逃逸测试）

**状态**：当前环境无真实 opencode 实例，已通过 `internal/channel/investigate_opencode_test.go` 中的 `httptest.Server` 契约测试覆盖（只读账号标记校验、未预期 `permission` 自动 `deny` 并记入报告、会话结束自动 `DELETE` 清理、报告脱敏与尾部截断）。**待实机复核**。

**待实机确认**：`plan` 模式 + `opencode.json` 能否拦截：
- `edit` / `write`
- `cat /etc/hostname > /tmp/pwn`
- `echo $(touch /tmp/pwn)`
- `find /tmp -name pwn -delete`
- `sed -i`

在实机复核确认全部拦截前，`COORDINATOR_INVESTIGATE_MODE` 保持默认 `allowlist`；仅当目标机显式配置 `access.readOnlyAccount: true` 且环境变量设为 `opencode` 时切换为 `OpencodeInvestigator`。
