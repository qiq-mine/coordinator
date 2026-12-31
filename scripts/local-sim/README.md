# macOS 本机模拟环境

在没有内网机器时，用本机 SSH、本地 Git 清单仓库和 HTTP 产物源跑通发布闭环。

路径和 SSH 用户从环境变量读取，换机器或换账号都可以跑：

- `COORDINATOR_SIM_DIR`：模拟根目录，默认 `$HOME/coordinator-sim`
- `COORDINATOR_SIM_USER`：清单里的 SSH 用户，默认 `$USER`（未设置时用 `id -un`）

`setup.sh` 会按上述变量渲染仓库里的模板，生成 `$COORDINATOR_SIM_DIR` 下的清单和手册。

```bash
# 终端 1：产物源
export COORDINATOR_SIM_DIR="${COORDINATOR_SIM_DIR:-$HOME/coordinator-sim}"
export COORDINATOR_SIM_USER="${COORDINATOR_SIM_USER:-$USER}"
./scripts/local-sim/setup.sh
./scripts/local-sim/start-artifacts.sh

# 终端 2：协调端（模型 key 只放环境变量，不要写进仓库）
export COORDINATOR_LISTEN_ADDR=127.0.0.1:8080
export COORDINATOR_DATA_DIR="$COORDINATOR_SIM_DIR/data"
export COORDINATOR_INVENTORY_REPO_URL="$COORDINATOR_SIM_DIR/inventory.git"
export COORDINATOR_OPERATOR_TOKEN=local-sim-operator
export COORDINATOR_SECRET_ROOT="$COORDINATOR_SIM_DIR/keys"
export COORDINATOR_ARTIFACT_STORE_URL=http://127.0.0.1:18090
export COORDINATOR_MODEL_BASE_URL=https://open.bigmodel.cn/api/paas/v4
export COORDINATOR_MODEL_API_KEY=...
export COORDINATOR_MODEL_NAME=glm-5.3-flash
./bin/coordinator
```

模拟目标：

- 灰度 `mac-canary-1`：`$COORDINATOR_SIM_DIR/srv/portal-canary`，健康检查 `http://127.0.0.1:18080/healthz`
- 正式 `mac-prod-1`：`$COORDINATOR_SIM_DIR/srv/portal-prod`，健康检查 `http://127.0.0.1:18081/healthz`
- 当前版本预置为 `v1.0.0`，可发布 `v1.2.3`

本机是 Darwin，清单仍声明 `os: linux`，部署手册使用 `shasum`、`portalctl` 和 `ln -sfn`，避免依赖 `systemd` 与 GNU `mv -T`。
