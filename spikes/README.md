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

**2026-12-29 实测（macOS 本机）**：`COORDINATOR_MODEL_BASE_URL=https://open.bigmodel.cn/api/paas/v4`，`COORDINATOR_MODEL_NAME=glm-5.3-flash`，thinking disabled。`go run ./spikes/v6_model_check` 通过：连续 10 次 `read_inventory` 工具调用、连续 10 次结构化意图可解析、手册可通过 Parse 与 LintSafety。该 Key 请求 `glm-4.5` 时响应模型名也是 `glm-5.3-flash`。

## V3（内部机 opencode 执行接口）

**锁定版本**：opencode **2.6.7**（`opencode serve` 提供 v2 API）。1.19.6 与 v2.5.1 的旧契约不再作为适配目标。

**本机对真实 2.6.7 已确认**：
1. `GET /api/info` 返回 `version: "2.6.7"`；未带 Basic Auth 时返回 401。
2. `POST /api/session` 返回 `{data:{id}}`；旧路径 `POST /session` 返回 405。
3. `POST /api/session/:id/shell` 请求体只需 `{command}`，阻塞到命令结束并返回 204；输出在随后的 `GET /api/session/:id/message` 的 `output.output`。
4. 客户端取消 shell 请求后，远端 `sleep` 仍继续跑；`POST /api/session/:id/interrupt` 返回 `interrupted:false` 且杀不掉后台 shell；`DELETE /api/shell/:shellID` 可以杀掉。
5. 鉴权为 HTTP Basic，用户名 `opencode`，密码来自 `OPENCODE_SERVER_PASSWORD`。

内网机器上的实际版本与网络路径仍待按 #25 复核。

## V7（内部机产物拉取网络路径）

**待确认**：
1. 每台内部机能否通过 HTTP 访问 GitLab 通用包仓库、协调端只读下载服务或内网对象存储（RustFS）；
2. Windows 内部机出网与代理配置；
3. 现有 Jenkins 向内部机分发文件的路径。

## V4（B 段：opencode 只读排查逃逸测试）

**实测结论（issue #31，2026-12-27）**：
- opencode **1.19.6**：plan agent 下 shell 端点执行 `touch`、重定向、命令替换全部成功，未形成有效拦截。
- opencode **v2.5.1**：plan agent + edit deny + bash allowlist 下，`cat /etc/hostname > 文件` 重定向建文件、`find -delete` 删文件均无 permission 询问直接执行。

因此 **V4 未通过**。`COORDINATOR_INVESTIGATE_MODE` 保持默认 `allowlist`。启用 `opencode` 排查模式前必须同时满足：目标机 `access.readOnlyAccount: true`，以及上述五条逃逸命令重测全部拦截。只读账号未确认时，代码拒绝启用 `OpencodeInvestigator`，不会静默回落到 allowlist 假装已开启。

httptest 契约测试仍只覆盖客户端行为（只读账号门禁、未预期 `permission` 自动拒绝、会话清理、脱敏截断），不能替代上述实机逃逸结论。
