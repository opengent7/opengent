# 本地开发环境

> 状态：有效
> 最后核对：2026-12-24（服务端与 Go SDK 默认工具链更新为 Go 1.27.5）
> 关联代码：`Makefile`、`scripts/go-fuzz.sh`、`scripts/harness-audit.mjs`、`scripts/deadcode-report.mjs`、`.github/workflows/harness-weekly.yml`、`server/internal/provider/faulty/`、`server/internal/eval/`、`server/test/`、`server/internal/config/config.go`

## 工具链

| 组件 / 作用域 | 运行时 / 工具链要求 | 说明 |
| --- | --- | --- |
| 服务端与 Go SDK（`server/`、`sdk/go/`） | Go 1.27.5（以 `server/go.mod` 的 `toolchain` 为准，`GOTOOLCHAIN=auto` 自动下载） | `sqlc`、`goose`、`oapi-codegen`、`golangci-lint`、`buf`、`controller-gen` 均通过 `go tool` 固定版本，无需单独安装；目录导览见 [server/README.md](../../server/README.md) |
| 数据库与容器运行环境 | PostgreSQL 18、Docker ≥ 28（Engine API ≥ 1.48，含 Compose v2） | 默认路由出站模式需要固定代理默认网关；集成测试（testcontainers）、Compose 部署与端到端检查均依赖 Docker |
| 主仓前端与 TypeScript SDK（`admin-web/`、`sdk/typescript/`） | Node.js ≥ 26（与根 `package.json` `engines` 一致；建议与 `t3code/` 统一用 26.15.1）+ pnpm 11（`11.10.0`，`corepack enable`） | 仓库根目录 `pnpm install` 统一安装；详细说明见 [admin-web/README.md](../../admin-web/README.md) |
| 客户端子模块（`t3code/`） | Node.js 26.15.1 + pnpm 12.26.0（跟随 `t3code/package.json`） | pnpm 11 会按子模块 `packageManager` 自动切换；遵循 `t3code/AGENTS.md` |
| Python SDK（`sdk/python/`） | Python 3.10+ + `uv` | `make gen` / `make test` 在装有 `uv` 时自动执行生成与测试 |

- 国内网络：`go env -w GOPROXY=https://goproxy.cn,direct`；构建镜像时在 `deploy/compose/.env` 中设置同名变量。

## 常用命令

| 命令 | 作用 |
| --- | --- |
| `make gen` | `oapi-codegen` + `sqlc` + `buf` + `controller-gen`（K8s CRD）+ 模型网关插件摘要 + `server/internal/config/REFERENCE.md` + TypeScript / Python SDK 生成（CI 检查生成后无 diff） |
| `make lint` | `golangci-lint` + `admin-web` 类型检查 / `vp lint` / 格式检查 / i18n 键一致性 + 文档链接与抬头检查（`scripts/check-doc-links.mjs`）+ `actionlint` + Software Factory 规范检查（`make factory-check`） |
| `make harness-fast` | 离线秒级验证门禁（`scripts/harness-audit.mjs --mode fast`：文档链接、Skill 符号链接、`conventions`/`domain`/`doccontract`/`proptest`、`migrations.sum` 不可变与 Gateway 凭据剥离对等；可选 `BASE=<ref>` 叠加 git 迁移 diff 检查） |
| `make harness-changed` / `make harness-inventory` | 按当前变更路由到受影响双轨不变量与内循环命令（`BASE=<ref>`），或输出 Code/Product 双轨客观事实盘点（详见 `.agents/skills/opengent-harness/SKILL.md`） |
| `make harness-int PROFILE=...` | 按风险 Profile（`security` / `provider` / `recovery` / `runtime`）跑白名单集成测试并解析 `go test -json` 防零匹配假绿（`DRY_RUN=1` 仅预览；明确区分 Fake 与真实环境） |
| `make test` | 单元测试（`server` + `sdk/go` + `sdk/python` + `admin-web` Vitest + `dependency-security`） |
| `make test-race` | Go 单元测试加竞态检测（`go test -race`，server 与 sdk/go；CI 的 `go-race` 任务） |
| `make fuzz` | 逐个运行 server 的 Fuzz 目标，每个 `FUZZTIME`（默认 20s）；失败输入写入该包的 `testdata/fuzz/`，随修复一起提交 |
| `make vuln` | `govulncheck` 检查 server 与 sdk/go 中代码实际调用到的已知漏洞（CI 的 `go-vuln` 任务） |
| `make fmt` | gofumpt / goimports + admin-web `vp fmt` |
| `make ogctl` | 单独构建运维命令行工具 `bin/ogctl`（操作参考见 `.agents/skills/opengent-ops/SKILL.md`） |
| `make pr-prep` | 提交 PR 前按改动范围快速准备（仅在 `t3code` 变更且远端缺失制品时按需构建推送 `t3code:<rev>`） |
| `make publish-plan` / `make publish-changed` | 预览或按改动范围增量构建/发布受影响组件，详见 [dev-release.md](dev-release.md) |
| `make check-t3-sync` | 校验 `t3code` 子模块干净、已推送、SDK 副本一致、主仓 gitlink 与 D-140 同步台账对齐且远端存在对应 `t3code:<rev>` 制品镜像 |
| `make e2e` | admin-web Playwright 用例（构建后用 `vp preview` 运行） |
| `make test-int` | 集成测试（`-tags=integration`，testcontainers 启动 PostgreSQL、Mailpit、Dex、本地镜像仓库，部分用例使用本机 Docker） |
| `make dev` / `make down` | 单机 Compose 部署，见 [ops-deploy-compose.md](ops-deploy-compose.md) |
| `make deps` | 只启动 PostgreSQL 与 Mailpit，供 `go run` 控制面使用（需先复制 `deploy/compose/.env.example` 为 `deploy/compose/.env`） |
| `make e2e-m1a` | M1a 端到端流程 |
| `make e2e-m1b` | M1b 端到端流程（含 M1a 流程与对真实环境的 Admin Web 走查），CI 运行这一项 |
| `make runtime-image` | 构建单架构真实 Runtime 镜像（T3、预装智能体 CLI、code-server、og-init、runtime-agent，详见 [arch-capabilities.md](arch-capabilities.md)） |
| `make runtime-image-multiarch` | buildx 构建 amd64 + arm64 Runtime 镜像，`PUSH=1` 推送多架构 index（见 [ops-deploy-compose.md](ops-deploy-compose.md)） |

## Admin Web

```bash
pnpm install
pnpm -C admin-web dev          # http://localhost:5180/admin/，/api 代理到 OPENGENT_API_URL（默认 http://localhost:8080，即 make dev 的 Gateway）
pnpm -C admin-web exec playwright install chromium   # 首次运行 e2e 前
make e2e
```

- 加组件用 shadcn CLI（`pnpm dlx shadcn@latest add <组件>`，在 `admin-web/` 下执行；devDependencies 中的 `shadcn` 只用于引入 `shadcn/tailwind.css` 提供的 Base UI 状态变体，本地执行它的 CLI 会报 `ERR_PACKAGE_PATH_NOT_EXPORTED`），生成到 `src/components/ui/`，并遵循 `admin-web/README.md` 的 Base UI 组件约定。注册表的依赖声明里有一个错误的 `cn` 包，加完组件后把 `from "cn"` 改回 `from "~/lib/utils"` 并从 `package.json` 删除 `cn`。
- 路由树 `src/routeTree.gen.ts` 由构建（或 dev）生成并入库，CI 检查构建后无 diff。
- `e2e/a11y.spec.ts`（浅色）与 `e2e/a11y-dark.spec.ts`（深色）用 axe（`@axe-core/playwright`）按 WCAG 2.1 AA 检查主要页面渲染后的结果，随 `make e2e` 运行；新页面加进 `e2e/a11yPages.ts` 的 `A11Y_PAGES`。根目录 README 的界面截图由 `scripts/readme-screenshots.spec.ts` 生成（不纳入常规 `e2e/`，做法见 `admin-web/README.md`）。
- Playwright 用例用 `e2e/mockApi.ts` 模拟平台 API，不需要后端；对真实控制面调试时 `OPENGENT_API_URL=http://127.0.0.1:8081 pnpm -C admin-web dev`（开发模式控制面的初始超级管理员密码输出在日志中，首次登录强制修改）。

## 桌面端（从源码运行）

在 `t3code/` 中以开发模式运行桌面端（`OPENGENT_REMOTE=1 pnpm dev:desktop`，见 `t3code/AGENTS.md`），不需要打包安装：它使用独立的用户数据目录 `opengent-dev`，不影响已安装的 OpenGent。开发模式的渲染进程来源是 `t3code-dev://app`（打包后是 `t3code://app`），本地平台需要在 `deploy/compose/.env` 中把它加入 `OPENGENT_ALLOWED_ORIGINS`（例如 `http://localhost:8080,t3code://app,t3code-dev://app`）后重建 Gateway，否则平台 API 与实例请求会被 CORS 拒绝。生产环境不要加入开发来源。

## 用 go run 调试控制面与 Gateway

```bash
cp -n deploy/compose/.env.example deploy/compose/.env   # 首次运行需先准备 .env
make deps
mkdir -p data
export OPENGENT_MODE=development                       # 允许临时签名密钥、生成 CA，初始密码输出到日志
export OPENGENT_DATABASE__URL='postgres://opengent:<密码>@127.0.0.1:5432/opengent?sslmode=disable'
export OPENGENT_AUTH__SIGNING_KEY=$(openssl rand -base64 32)   # 控制面与 Gateway 用同一个值
export OPENGENT_SECRETS__MASTER_KEY='<固定的主密钥>'      # 首次用 openssl rand -base64 32 生成并保存，之后不要更换
export OPENGENT_TUNNEL__CA_CERT_FILE=$PWD/data/ca.pem OPENGENT_TUNNEL__CA_KEY_FILE=$PWD/data/ca-key.pem
export OPENGENT_MAIL__SMTP_ADDR=127.0.0.1:1025 OPENGENT_MAIL__FROM='OpenGent <noreply@opengent.test>'
export OPENGENT_MAIL__REQUIRE_TLS=false                 # 仅本机 Mailpit；生产环境保持 TLS 默认值
# 控制面：HTTP 8081，注册服务 8443，经 Gateway 的 NodeControlService 下发指令
OPENGENT_HTTP__ADDR=127.0.0.1:8081 OPENGENT_HTTP__TRUSTED_PROXIES=127.0.0.1 \
OPENGENT_HTTP__ENV_SCHEME=http OPENGENT_HTTP__ENV_PORT=8080 \
OPENGENT_TUNNEL__ENROLL_LISTEN_ADDR=127.0.0.1:8443 OPENGENT_TUNNEL__CONTROL_ADDR=127.0.0.1:8445 \
  sh -c 'cd server && go run ./cmd/server'
# Gateway：HTTP 8080，Tunnel Hub 8444，NodeControlService 8445
OPENGENT_HTTP__ADDR=127.0.0.1:8080 OPENGENT_HTTP__PUBLIC_SCHEME=http \
OPENGENT_HTTP__CONTROL_PLANE_URL=http://127.0.0.1:8081 \
OPENGENT_TUNNEL__HUB_LISTEN_ADDR=127.0.0.1:8444 OPENGENT_TUNNEL__CONTROL_LISTEN_ADDR=127.0.0.1:8445 \
  sh -c 'cd server && go run ./cmd/gateway'
```

以上命令从仓库根目录执行；分别在两个终端启动控制面与 Gateway，两个终端共享同一签名密钥与 CA 路径。`make deps` 将 Mailpit SMTP 1025 仅绑定到回环地址。`data/`、PEM 与私钥文件已忽略，不可提交。

`OPENGENT_SECRETS__MASTER_KEY`（配置项 `secrets.master_key`）是密钥信封加密的主密钥：三作用域密钥、模型供应商的 API Key、SSO Client Secret 都用它包装后存入数据库。值必须是标准 Base64、解码后正好 32 字节，否则控制面启动时校验失败；留空时控制面可以启动，但保存这类密钥的接口返回 `UNAVAILABLE`。目前没有主密钥轮换工具，更换或丢失主密钥后，已保存的密钥都无法解密，需要重新录入。

配置项与默认值见 `server/internal/config/config.go`；环境变量用 `OPENGENT_` 前缀，层级之间用双下划线。

## 集成测试注意事项

- 租户网络使用固定地址池（测试中 `10.213.0.0/16`、`10.214.0.0/16`），避免 Docker 默认地址池与开发机网段冲突；Node Agent 用 `--subnet-pool` 指定。
- 需要从宿主机直接访问容器地址的用例（Docker Provider、Node Agent、Runtime 容器、真实 Docker 上的实例生命周期）依赖宿主机到容器网络的路由。macOS 上的 OrbStack / Docker Desktop 偶尔不提供该路由，此时这些用例失败而其他用例正常；CI（Linux）中稳定运行。`make e2e-m1a` 的 Node Agent 在容器内使用宿主机网络，不受影响。
- 真实 Runtime 镜像的冒烟测试默认跳过：`cd server && OPENGENT_TEST_RUNTIME_IMAGE=<镜像> go test -tags=integration -run TestRealRuntimeImage ./test/`。
- 插件安装与配置合并用真实的 Agent 命令验证（本机需安装 Claude Code 与 Codex，HOME / CODEX_HOME 指向临时目录，不影响本机配置）：`cd server && go test -tags=agentcli ./internal/runtimeagent/adapter/...`。Agent 升级后先跑这组测试（PRD 9.4 版本验证门禁）。
- 测试与日志检查约定：每个成功的写操作都必须写审计（集成测试检查审计中间件的告警），日志中不得出现密码、令牌、配对凭据、API Key。

## 系统代理

本机若设置了 `http_proxy` / `https_proxy`，`curl` 等工具访问 `localhost` 与 `*.localhost` 时可能经过代理；使用 `curl --noproxy '*'`。Playwright 的 `webServer` 检查同样会经过代理而超时，运行 `make e2e` 时去掉这两个变量（`env -u http_proxy -u https_proxy make e2e`）。shadcn CLI 不支持 `all_proxy` 中的 SOCKS 代理，运行时去掉 `all_proxy` 并设置 `HTTPS_PROXY`。`ogctl` 访问实例时把请求发往 Gateway 地址并只改写 `Host`，不受影响。

## 7 层验证与周期深度巡检（D-144）

- **快速内循环**：`make harness-fast`（离线秒级门禁，零假绿，支持 `BASE=main` 叠加 git 迁移不可变性核验）、`make harness-changed`（按变更面路由到双轨不变量与验证命令）、`make harness-inventory`（双轨客观事实盘点，不打主观分）。
- **风险分片集成测试**：`make harness-int PROFILE=security|provider|recovery|runtime`（基于白名单锚定正则与 `go test -json` 终态校验，显式区分 `[real-pg]` / `[real-docker]` / `[fake]`）。
- **Track C3 跨组件故障模型（`-race`）**：
  - `cd server && go test -race -count=1 ./internal/provider/faulty -run '^TestLifecycleDrainToStopFencingModel$'`
  - `cd server && go test -race -count=1 ./internal/tunnel -run '^TestTunnelSessionHandoffFaultModel$'`
  - `cd server && go test -race -count=1 ./internal/gateway -run '^TestModelGatewayAttemptLedgerDifferentialModel$'`
- **周期深度巡检**：`.github/workflows/harness-weekly.yml`（每周一 04:17 北京时间与手动触发，不进入 PR `ci-ok`），执行限时 `make fuzz FUZZTIME=15s`、Track C3 故障模型与诊断模式 `make harness-deadcode`（仅产出事实报告，工具缺失报 `BLOCKED` 而非假绿）。
