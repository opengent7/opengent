# 本地开发环境

> 状态：有效
> 最后核对：2026-12-03（基线提交 89901416；Go 默认工具链升级为 go1.27.4，修复 GO-2026-6859 / GO-2026-6809）。此前 2026-11-19（本地 Node.js 改为 26；`make test-race`、`make fuzz`、`make vuln`，D-105；Admin Web 的 axe 检查与 README 截图，D-106）。此前 2026-10-25（`make runtime-image-multiarch`）。此前 2026-10-16（桌面端开发模式的来源）
> 关联代码：Makefile、scripts/go-fuzz.sh、server/go.mod、admin-web/、deploy/compose/、server/test/、server/internal/config/config.go

## 工具链

- Go：版本以 `server/go.mod` 的 `toolchain` 为准（当前 go1.27.4，`GOTOOLCHAIN=auto` 自动下载）。sqlc、goose、oapi-codegen、golangci-lint、buf 都以 Go `tool` 指令固定版本，不需要单独安装。
- Docker ≥ 28（Engine API ≥ 1.48，含 Compose v2）：默认路由出站模式需要固定代理的默认网关；集成测试（testcontainers）、Compose 部署与端到端检查都需要 Docker。
- Node.js 26（可以使用 `nvm use v26.13.1`；`package.json` 的 `engines` 与 CI 一致）+ pnpm 11（`corepack enable`；`package.json` 的 `packageManager` 固定版本）：Admin Web 与 TypeScript SDK。仓库根目录 `pnpm install` 安装两者。
- 国内网络：`go env -w GOPROXY=https://goproxy.cn,direct`；构建镜像时在 `deploy/compose/.env` 中设置同名变量。

## 常用命令

| 命令 | 作用 |
| --- | --- |
| `make gen` | oapi-codegen + sqlc + buf 生成代码（CI 检查生成后工作区无 diff） |
| `make lint` | golangci-lint；有 pnpm 时加上 admin-web 类型检查、`vp lint`、格式检查与 i18n 键一致性 |
| `make test` | 单元测试（Go + admin-web Vitest） |
| `make test-race` | Go 单元测试加竞态检测（`go test -race`，server 与 sdk/go；CI 的 `go-race` 任务） |
| `make fuzz` | 逐个运行 server 的 Fuzz 目标，每个 `FUZZTIME`（默认 20s）；失败输入写入该包的 `testdata/fuzz/`，随修复一起提交 |
| `make vuln` | `govulncheck` 检查 server 与 sdk/go 中代码实际调用到的已知漏洞（CI 的 `go-vuln` 任务） |
| `make fmt` | gofumpt / goimports + admin-web `vp fmt` |
| `make e2e` | admin-web Playwright 用例（构建后用 `vp preview` 运行） |
| `make test-int` | 集成测试（`-tags=integration`，testcontainers 启动 PostgreSQL、Mailpit、Dex、本地镜像仓库，部分用例使用本机 Docker） |
| `make dev` / `make down` | 单机 Compose 部署，见 `ops-deploy-compose.md` |
| `make deps` | 只启动 PostgreSQL 与 Mailpit，供 `go run` 控制面使用 |
| `make e2e-m1a` | M1a 端到端流程 |
| `make e2e-m1b` | M1b 端到端流程（含 M1a 流程与对真实环境的 Admin Web 走查），CI 运行这一项 |
| `make runtime-image` | 构建真实 Runtime 镜像（T3、Codex、Claude Code、og-init、runtime-agent） |
| `make runtime-image-multiarch` | buildx 构建 amd64 + arm64 Runtime 镜像，`PUSH=1` 推送多架构 index（`ops-deploy-compose.md`） |

## Admin Web

```bash
pnpm install
pnpm -C admin-web dev          # http://localhost:5180/admin/，/api 代理到 OPENGENT_API_URL（默认 http://localhost:8080，即 make dev 的 Gateway）
pnpm -C admin-web exec playwright install chromium   # 首次运行 e2e 前
make e2e
```

- 加组件用 shadcn CLI（`pnpm dlx shadcn@latest add <组件>`，在 `admin-web/` 下执行；devDependencies 中的 `shadcn` 只用于引入 `shadcn/tailwind.css` 提供的 Base UI 状态变体，本地执行它的 CLI 会报 `ERR_PACKAGE_PATH_NOT_EXPORTED`），生成到 `src/components/ui/`；参考 `.agents/skills/shadcn`。注册表的依赖声明里有一个错误的 `cn` 包，加完组件后把 `from "cn"` 改回 `from "~/lib/utils"` 并从 `package.json` 删除 `cn`。
- 路由树 `src/routeTree.gen.ts` 由构建（或 dev）生成并入库，CI 检查构建后无 diff。
- `e2e/a11y.spec.ts` 用 axe（`@axe-core/playwright`）按 WCAG 2.1 AA 检查主要页面渲染后的结果，浅色与深色各一次，随 `make e2e` 运行；新页面加进它的 `PAGES`。根目录 README 的界面截图由 `e2e/readme-screenshots.spec.ts` 生成（默认跳过，做法见 `admin-web/README.md`）。
- Playwright 用例用 `e2e/mockApi.ts` 模拟平台 API，不需要后端；对真实控制面调试时 `OPENGENT_API_URL=http://127.0.0.1:8081 pnpm -C admin-web dev`（开发模式控制面的初始超级管理员密码输出在日志中，首次登录强制修改）。

## 桌面端（从源码运行）

在 `t3code/` 中以开发模式运行桌面端（`OPENGENT_REMOTE=1 pnpm dev:desktop`，见 `t3code/AGENTS.md`），不需要打包安装：它使用独立的用户数据目录 `opengent-dev`，不影响已安装的 OpenGent。开发模式的渲染进程来源是 `t3code-dev://app`（打包后是 `t3code://app`），本地平台需要在 `deploy/compose/.env` 中把它加入 `OPENGENT_ALLOWED_ORIGINS`（例如 `http://localhost:8080,t3code://app,t3code-dev://app`）后重建 Gateway，否则平台 API 与实例请求会被 CORS 拒绝。生产环境不要加入开发来源。

## 用 go run 调试控制面与 Gateway

```bash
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
