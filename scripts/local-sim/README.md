# macOS 本机模拟环境

在没有内网机器时，用本机 SSH、本地 Git 清单仓库和 HTTP 产物源跑通发布闭环。

```bash
# 终端 1：产物源
./scripts/local-sim/setup.sh
./scripts/local-sim/start-artifacts.sh

# 终端 2：协调端（模型 key 只放环境变量，不要写进仓库）
export COORDINATOR_LISTEN_ADDR=127.0.0.1:8080
export COORDINATOR_DATA_DIR=/Users/lume/coordinator-sim/data
export COORDINATOR_INVENTORY_REPO_URL=/Users/lume/coordinator-sim/inventory.git
export COORDINATOR_OPERATOR_TOKEN=local-sim-operator
export COORDINATOR_SECRET_ROOT=/Users/lume/coordinator-sim/keys
export COORDINATOR_ARTIFACT_STORE_URL=http://127.0.0.1:18090
export COORDINATOR_MODEL_BASE_URL=https://open.bigmodel.cn/api/paas/v4
export COORDINATOR_MODEL_API_KEY=...
export COORDINATOR_MODEL_NAME=glm-5.3-flash
./bin/coordinator
```

模拟目标：

- 灰度 `mac-canary-1`：`/Users/lume/coordinator-sim/srv/portal-canary`，健康检查 `http://127.0.0.1:18080/healthz`
- 正式 `mac-prod-1`：`/Users/lume/coordinator-sim/srv/portal-prod`，健康检查 `http://127.0.0.1:18081/healthz`
- 当前版本预置为 `v1.0.0`，可发布 `v1.2.3`

本机是 Darwin，清单仍声明 `os: linux`，部署手册使用 `shasum`、`portalctl` 和 `ln -sfn`，避免依赖 `systemd` 与 GNU `mv -T`。
