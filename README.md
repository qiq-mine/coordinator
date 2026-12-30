# coordinator

AI Native 的发布与维护工具：懂所有项目和机器的维护者。出计划，一次批准，执行与验证，经验沉淀。

需求与设计结论见 [docs/requirements.md](docs/requirements.md)，技术方案见 [docs/design.md](docs/design.md)，前端视觉规范见 [DESIGN.md](DESIGN.md)。

## 安装与构建

依赖：Go 1.26+、Node.js 22+、pnpm、系统 `git`。

`web/dist/` 不纳入版本控制，Go 二进制通过 `//go:embed all:dist` 内嵌前端资源。干净检出后请先构建前端：

```bash
pnpm --dir web install --frozen-lockfile
pnpm --dir web test --run
pnpm --dir web build          # 生成 web/dist/
go vet ./...
go test -race ./...
go build -o bin/coordinator ./cmd/coordinator
```

也可用 `make web-build && make test && make vet && make build`。

没有内网机器时，可用 [scripts/local-sim](scripts/local-sim/README.md) 在本机 SSH 上模拟灰度/正式两波发布。

本地试跑需要可克隆的清单仓库、操作口令和数据目录。示例：

```bash
cp .env.example .env
# 编辑 .env：至少填写 COORDINATOR_INVENTORY_REPO_URL 与 COORDINATOR_OPERATOR_TOKEN
set -a && source .env && set +a
./bin/coordinator
```

默认监听 `127.0.0.1:8080`。浏览器打开该地址可看前端；`GET /healthz` 应返回 200。

## 环境变量

完整模板见 [.env.example](.env.example)。生产环境放在 `/etc/coordinator/coordinator.env`。

| 变量 | 必填 | 默认 | 说明 |
| --- | --- | --- | --- |
| `COORDINATOR_LISTEN_ADDR` | 否 | `127.0.0.1:8080` | 监听地址，默认仅本机 |
| `COORDINATOR_DATA_DIR` | 否 | `./data` | 数据目录：`coordinator.db`、`adk_sessions.db`、清单克隆 |
| `COORDINATOR_INVENTORY_REPO_URL` | 是 | — | 清单 Git 仓库 URL |
| `COORDINATOR_GITLAB_TOKEN` | 否 | 空 | 克隆/推送清单仓库的令牌，经 `GIT_ASKPASS` 注入 |
| `COORDINATOR_OPERATOR_TOKEN` | 是 | — | 写接口与批准口令，只放请求头 |
| `COORDINATOR_SECRET_ROOT` | 否 | 空 | 清单 `file:` 凭据密钥根目录；仅允许根目录内 `0600/0400` 普通文件，留空时拒绝全部 `file:` 凭据 |
| `COORDINATOR_MODEL_BASE_URL` | 否 | 空 | OpenAI 兼容接口根路径。智谱填 `https://open.bigmodel.cn/api/paas/v4` |
| `COORDINATOR_MODEL_API_KEY` | 否 | 空 | 模型 API key |
| `COORDINATOR_MODEL_NAME` | 否 | 空 | 模型名；与 Base URL 同时配置才启用对话规划。智谱可用 `glm-5.3-flash` |
| `COORDINATOR_MODEL_THINKING` | 否 | 空 | `disabled` \| `enabled`。留空时若 Base URL 含 `bigmodel.cn` 则默认 `disabled` |
| `COORDINATOR_MODEL_TIMEOUT` | 否 | `3m` | 单次模型请求超时 |
| `COORDINATOR_ARTIFACT_STORE_URL` | 否 | 空 | 产物存储根 URL；协调端只用来读元数据 |
| `COORDINATOR_ARTIFACT_STORE_CREDENTIAL` | 否 | 空 | 产物存储凭据，或 `env:VAR` / `file:/path` 引用 |
| `COORDINATOR_INVESTIGATE_MODE` | 否 | `allowlist` | `allowlist` \| `opencode` \| `disabled`。`opencode` 仅在目标机声明 `access.readOnlyAccount: true` 时可用，否则拒绝启用 |
| `COORDINATOR_PATROL_INTERVAL` | 否 | `30m` | 巡检间隔 |
| `COORDINATOR_MIN_WATCHDOG_THRESHOLD` | 否 | `5m` | 看门狗最小阈值 |
| `COORDINATOR_STEP_DEFAULT_TIMEOUT` | 否 | `5m` | 单步默认超时 |
| `COORDINATOR_ROLLBACK_TIMEOUT` | 否 | `5m` | 回滚独立超时；修改后必须同步调整 systemd `TimeoutStopSec`（见下方 systemd 部署说明） |

清单里的通道凭据（如 `env:OC_GZ_PROD_1`）也通过环境变量提供；`file:/path` 只允许读取 `COORDINATOR_SECRET_ROOT` 内权限为 `0600/0400` 的文件。产物下载凭据预置在目标机，不写进协调端命令。

内部机 opencode 锁定 **2.6.7**（v2 API：`/api/session`、`/api/session/:id/shell`）。旧版 1.x `/session` 路径不再兼容。

未配置模型时，看板、手动探测、手动批准与确定性步骤执行仍可用；验证判定会兜底为 `doubt` 并停下回滚，因此无模型时发布不能成功。

## 清单仓库结构

独立 Git 仓库，协调端在 `COORDINATOR_DATA_DIR/inventory` 保留克隆：

```text
inventory.yaml                 服务器、项目、部署格子（只放人填的内容）
runbooks/<project>.md          部署手册
knowledge/projects/<name>.md   项目经验
knowledge/servers/<name>.md    机器经验
```

可参考 [examples/inventory.yaml](examples/inventory.yaml) 与 [examples/runbooks/](examples/runbooks/)。`inventory.yaml` 必须通过加载校验：凭据只写 `env:` / `file:`，`build.where` 不是 `target` 时必须有 `artifact`。部署手册必须包含唯一的 ` ```yaml coordinator-runbook ` 代码块，并能通过 `runbook.Parse` 与 `runbook.LintSafety`。

清单默认在启动时加载。改完远端清单后，用看板「重载清单」或 `POST /api/inventory/reload`（需操作口令）拉取并重新解析，无需重启进程。部署手册按文件现读，重载后下一次规划即使用新内容。

## systemd 部署

单元模板见 [deploy/coordinator.service](deploy/coordinator.service)。

```bash
sudo useradd --system --home /opt/coordinator --shell /usr/sbin/nologin coordinator
sudo mkdir -p /opt/coordinator /var/lib/coordinator /etc/coordinator
sudo cp bin/coordinator /opt/coordinator/coordinator
sudo cp deploy/coordinator.service /etc/systemd/system/coordinator.service
sudo cp .env.example /etc/coordinator/coordinator.env
# 编辑 coordinator.env，并把 COORDINATOR_DATA_DIR 设为 /var/lib/coordinator
sudo chown -R coordinator:coordinator /opt/coordinator /var/lib/coordinator
sudo chmod 640 /etc/coordinator/coordinator.env
sudo systemctl daemon-reload
sudo systemctl enable --now coordinator
```

服务以 `coordinator` 用户运行，读取 `EnvironmentFile=/etc/coordinator/coordinator.env`，工作目录 `/opt/coordinator`。日志：`journalctl -u coordinator -f`。

> 停机时序：`deploy/coordinator.service` 默认 `TimeoutStopSec=6min`，对应默认 `COORDINATOR_ROLLBACK_TIMEOUT=5m` + HTTP 停机 15s + 收尾余量。`COORDINATOR_ROLLBACK_TIMEOUT` 可配置，若调大该值，必须同步把 `TimeoutStopSec` 调到至少 `COORDINATOR_ROLLBACK_TIMEOUT + 45s`（建议留更多余量），否则 systemd 会在执行器回滚完成前强杀进程。

## 数据备份与恢复

需要一起备份：

- `$COORDINATOR_DATA_DIR/coordinator.db`（计划、执行日志、观测、known_hosts、建议）
- `$COORDINATOR_DATA_DIR/adk_sessions.db`（对话会话）
- `$COORDINATOR_DATA_DIR/inventory/`（清单克隆；权威副本仍在 Git 远端）
- `/etc/coordinator/coordinator.env`（含口令与令牌，按密钥管理）

SQLite 使用 WAL。备份前可 `systemctl stop coordinator`，或在停写后复制 `.db`、`.db-wal`、`.db-shm`。

恢复：停服务 → 还原上述文件并保持属主 → 启动。清单也可删掉本地克隆，让进程按 `COORDINATOR_INVENTORY_REPO_URL` 重新 clone。

## 升级与回滚 coordinator 本身

第一阶段手动更新：

1. 备份数据目录与 env 文件。
2. 构建或取得新的 `coordinator` 二进制。
3. `systemctl stop coordinator`
4. 替换 `/opt/coordinator/coordinator`
5. `systemctl start coordinator`，检查 `/healthz` 与前端页面。

回滚：停服务，换回上一份二进制，必要时还原备份的数据库，再启动。进程启动时会把遗留 `running` 计划标为 `halted(process_restarted)`，不会自动续跑。

## 故障排查

| 现象 | 处理 |
| --- | --- |
| 启动报 `missing required env vars` | 补齐 `COORDINATOR_INVENTORY_REPO_URL` 与 `COORDINATOR_OPERATOR_TOKEN` |
| 编译报 `pattern all:dist` | 先 `pnpm --dir web build` |
| `/healthz` 里 `inventoryLoaded=false` | 检查仓库 URL、令牌、网络，以及 `inventory.yaml` 校验错误日志 |
| 对话提示未配置模型 | 同时设置 `COORDINATOR_MODEL_BASE_URL` 与 `COORDINATOR_MODEL_NAME` |
| 写接口 401 | 请求头带 `Authorization: Bearer <COORDINATOR_OPERATOR_TOKEN>`，不要放 query |
| 产物元数据 401/403 | 配置 `COORDINATOR_ARTIFACT_STORE_URL` 与凭据；凭据只发给该存储的 scheme 与主机，https 配置不会降级发到 http |
| 计划校验失败 | 看计划卡片或日志中的字段错误：波次、弱验证说明、产物 sha256、现场构建风险 |
| SSH 主机指纹变化 | 机器重装后，用口令调用重置 known_hosts 接口 |
| 服务起不来 | `journalctl -u coordinator -e`；确认数据目录可写、git 可用 |

V6 模型实测脚本：`go run ./spikes/v6_model_check`。脚本先连续 10 次检查工具调用，再检查结构化意图与手册起草；未配置模型环境变量时会明确失败。真实内网验收项见 issue 与 `spikes/README.md`。
