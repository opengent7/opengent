# OpenGent

简体中文 | [English](README.en.md)

OpenGent 是一个多租户远程 Coding Agent 控制平台。它把成员的 Coding Agent 实例长期运行在受控执行目标上，并通过 Web 或桌面客户端提供持续会话；管理员统一管理租户、项目、机器、Agent Runtime、模型供应商和实例生命周期。

> 当前项目处于积极开发阶段（1.0 之前次版本可能有不兼容变更）。各能力的实现范围与限制以 [`docs/runtime/arch-platform.md`](docs/runtime/arch-platform.md)"当前范围与限制"为准。

## English

OpenGent is a multi-tenant control plane for remote coding agents. Members get private, long-running agent instances (Claude Code, Codex and other agents) on execution targets the organization controls, and use them from a web or desktop client; administrators manage tenants, projects, machines, agent runtimes, model providers and instance lifecycles.

- **Isolation:** platform → tenant → project → instance, with PostgreSQL row-level security; instances are private to their owner.
- **Execution targets:** Docker, SSH hosts, Kubernetes / K3s and sandbox platforms (OpenSandbox, E2B, CubeSandbox, SPACE, Daytona, Vercel Sandbox) behind one provider interface and one conformance suite.
- **Security:** envelope-encrypted secrets that are never readable through the API, model keys kept on the platform side, egress control, mTLS tunnels, append-only audit logs.
- **APIs and SDKs:** OpenAPI 3 contract with Go, Python and TypeScript SDKs generated from it.

Quick start (Docker with Compose v2; Go version from `server/go.mod`):

```bash
cp deploy/compose/.env.example deploy/compose/.env   # set OPENGENT_AUTH__SIGNING_KEY, OPENGENT_SECRETS__MASTER_KEY and the database password
make dev              # PostgreSQL, Mailpit, a local registry, control plane and Gateway on http://localhost:8080
make admin-password   # initial super admin password
make help             # every make target
```

Where to go next: [`CONTRIBUTING.md`](CONTRIBUTING.md) for the change workflow, [`AGENTS.md`](AGENTS.md) for engineering conventions, [`server/internal/config/REFERENCE.md`](server/internal/config/REFERENCE.md) for every setting, [`server/api/openapi.yaml`](server/api/openapi.yaml) for the API, and [`SECURITY.md`](SECURITY.md) to report vulnerabilities. OpenGent is licensed under the [GNU AGPL v3.0](LICENSE); the SDKs under `sdk/` are licensed under Apache-2.0. Design and runtime documents under [`docs/`](docs/README.md) are written in Chinese.

## 能力概览

- **多租户与项目隔离**：平台 → 租户 → 项目 → 实例，实例默认归成员私有。
- **持久化实例**：Workspace、配置和可恢复状态保存在实例持久卷中，Agent 进程可以停止后恢复。
- **统一接入**：Gateway 负责 API 入口、实例域名代理、一次性票据和隧道访问控制。
- **执行目标抽象**：Docker、SSH 主机、Kubernetes / K3s（Operator 或 API 直连）与沙箱平台（OpenSandbox、E2B、CubeSandbox、SPACE、Daytona、Vercel Sandbox）实现同一个 Provider 接口，并通过同一组一致性测试。
- **模型网关**：模型供应商的真实 Key 只留在平台侧，实例经凭据代换（`/p/`）或模型网关（`/m/`）访问模型。
- **Runtime 管理**：实例镜像包含 T3 Runtime、Runtime Agent、`og-init` 以及预置核心 CLI（Claude Code、Codex、OpenCode、Pi、Antigravity），并支持通过 `og-init` 摘要校验应急/长尾安装与声明式 `ManagedPolicy` 管控。
- **安全边界**：PostgreSQL RLS 租户隔离、成员私有、密钥信封加密、只追加的审计日志、节点 mTLS 隧道、实例出站代理与沙箱约束。
- **客户端与 SDK**：Admin Web、基于 T3 Code 的成员 Web 与桌面端；Go、Python、TypeScript SDK 由 OpenAPI 生成。

## 界面

Admin Web 的概览页（截图数据为示例数据）：

![Admin Web 概览页](.github/assets/admin-web-dashboard.zh-CN.png)

| 实例列表（深色模式） | 用量 |
| --- | --- |
| ![Admin Web 实例列表](.github/assets/admin-web-instances.zh-CN.png) | ![Admin Web 用量页](.github/assets/admin-web-usage.zh-CN.png) |

## 架构

```text
Web / Desktop Client
          │
          ▼
       Gateway ─────────── Tunnel Hub ─────────── Node Agent ─── Instance
          │                                (Docker / SSH 主机)
          │
          ├──────────────── K8s / K3s Operator ─── Instance
          ├──────────────── 沙箱平台驱动 ───────── Instance
          ▼
      Control Plane ───────── PostgreSQL
```

仓库中的主要组件：

| 组件 | 路径 | 作用 |
| --- | --- | --- |
| Control Plane | `server/cmd/server` | API、认证授权、租户 / 项目 / 实例、生命周期和节点注册 |
| Gateway / Tunnel Hub | `server/cmd/gateway` | 统一入口、实例代理、平台到节点的隧道 |
| Node Agent | `server/cmd/node` | 在 Docker 主机或 SSH 主机（systemd）上创建和管理实例 |
| Operator | `server/cmd/operator` | Kubernetes / K3s 执行目标的调和器（模式 B；模式 A 由控制面直连 API） |
| Runtime Agent | `server/cmd/runtime-agent` | 实例内端口转发、配置下发和 Runtime 控制 |
| `og-init` | `server/cmd/og-init` | 实例内最小 init 进程，负责启动 Runtime 并代签配对凭据 |
| 出站代理 | `server/cmd/egress` | DNS 过滤与 SNI / Host 匹配的实例出站代理 |
| 公网中继 | `server/cmd/relay` | 沙箱平台实例经公网接入平台的中继 |
| `ogctl` | `server/cmd/ogctl` | 登录、API 调用和端到端检查的命令行工具 |
| Admin Web | `admin-web/` | 超级管理员与租户管理员的控制台 |
| SDK | `sdk/{go,python,typescript}` | 由 `server/api/openapi.yaml` 生成的客户端与封装 |
| T3 Code 镜像 | `t3code/` | 用户客户端与实例 Runtime 的私有镜像子模块 |

## 快速开始

### 前置条件

- Docker 28+（Engine API 1.48+），含 Compose v2；默认路由出站模式需要固定代理的默认网关。
- Go 版本以 [`server/go.mod`](server/go.mod) 的 `toolchain` 为准；`GOTOOLCHAIN=auto` 可自动下载
- macOS 可使用 OrbStack 或 Docker Desktop；完整集成测试和端到端流程需要 Docker

### 启动单机环境

```bash
cp deploy/compose/.env.example deploy/compose/.env
# 编辑 deploy/compose/.env，至少设置 OPENGENT_AUTH__SIGNING_KEY、OPENGENT_SECRETS__MASTER_KEY 和数据库密码
make dev
make admin-password
```

`make dev` 会启动 PostgreSQL、Mailpit、本地镜像仓库、控制面和 Gateway。默认入口是 <http://localhost:8080>，跳转到 Admin Web（`/admin/`）；也可以使用平台 API 或 `ogctl`。

将本机注册为 Docker 执行目标：

```bash
install -m 600 /dev/null /安全路径/node.token
printf '%s' '<TOKEN>' > /安全路径/node.token
make node-up TOKEN_FILE=/安全路径/node.token ARGS='--enroll 127.0.0.1:8443 --hub 127.0.0.1:8444 --server-name localhost --ca-fingerprint <HEX>'
rm /安全路径/node.token
```

完整的首次启动、Runtime 镜像、实例访问和端到端流程见 [`docs/runtime/ops-deploy-compose.md`](docs/runtime/ops-deploy-compose.md)。

## 常用命令

`make help` 列出全部目标。

| 命令 | 用途 |
| --- | --- |
| `make gen` | 生成 OpenAPI、sqlc、protobuf、K8s CRD 与三种 SDK 的代码 |
| `make build` | 构建全部 Go 组件到 `bin/` |
| `make test` | 运行单元测试（Go 与 Admin Web） |
| `make test-int` | 使用 testcontainers 运行集成测试 |
| `make test-race` | 带竞态检测运行 Go 单元测试 |
| `make fuzz` | 短时间运行全部 Go fuzz 测试（`FUZZTIME` 调整每个目标的时长） |
| `make vuln` | 用 govulncheck 检查 Go 依赖中可达的已知漏洞 |
| `make e2e-m1b` | 运行 Compose 端到端流程（含 M1a 流程与 Admin Web 走查） |
| `make e2e` | 运行 Admin Web 的 Playwright 用例 |
| `make lint` | 运行 golangci-lint 与 Admin Web 检查 |
| `make runtime-image` | 构建实例 Runtime 镜像 |
| `make runtime-image-multiarch` | 构建 amd64 + arm64 Runtime 镜像，`PUSH=1` 推送多架构 index |
| `make down` | 停止单机部署并保留数据卷 |

本地开发工具链和测试边界见 [`docs/runtime/dev-local-dev.md`](docs/runtime/dev-local-dev.md)；Go 服务端分层与生成目录见 [`server/README.md`](server/README.md)。

## 文档入口

- [`docs/README.md`](docs/README.md)：文档索引和维护约定
- [`docs/design/prd-opengent.md`](docs/design/prd-opengent.md)：当前产品需求基线
- [`docs/runtime/arch-platform.md`](docs/runtime/arch-platform.md)：已实现的平台组件与通信路径
- [`server/internal/config/REFERENCE.md`](server/internal/config/REFERENCE.md)：全部组件的配置项、环境变量与默认值（由代码生成）
- [`docs/runtime/spec-instance-state-machine.md`](docs/runtime/spec-instance-state-machine.md)：实例状态机与异步操作
- [`docs/runtime/spec-access-control.md`](docs/runtime/spec-access-control.md)：角色、租户隔离与成员私有规则
- [`docs/runtime/spec-opt-in-switches.md`](docs/runtime/spec-opt-in-switches.md)：D-129 / D-131 / D-134 平台与租户可配置开关总表与两级隐私边界
- [`docs/runtime/guide-admin-tenant.md`](docs/runtime/guide-admin-tenant.md)、[`docs/runtime/guide-admin-platform.md`](docs/runtime/guide-admin-platform.md)：Admin Web 使用指南

接口以 [`server/api/openapi.yaml`](server/api/openapi.yaml) 为准，隧道协议以 [`server/proto/`](server/proto/) 为准。设计期文档与运行时文档的边界见 `docs/README.md`。

## 参与贡献

提交流程见 [`CONTRIBUTING.md`](CONTRIBUTING.md)，工程约定见 [`AGENTS.md`](AGENTS.md)。安全问题请按 [`SECURITY.md`](SECURITY.md) 私密报告。参与讨论与贡献请遵守[行为准则](CODE_OF_CONDUCT.md)。

- 先修改 OpenAPI 契约，再生成服务端类型和客户端代码。
- 不要手改生成目录：`server/internal/store/sqlc/`、`server/internal/http/gen/`、`server/proto/gen/` 等。
- 不要提交 `.env`、证书、私钥、kubeconfig 或其他凭据。
- 默认配置下控制面与 `/m/` 模型网关不保存会话正文、提示词或上游原始错误，Workspace 与快照仅在实例侧加密；仅在平台与租户显式开启 D-129 开关后按有界脱敏与短 TTL 生效，任何情况下均严禁明文密钥落盘、入日志或回显（详见 [`docs/runtime/spec-opt-in-switches.md`](docs/runtime/spec-opt-in-switches.md)）。

## 相关项目

`t3code/` 是单独的私有镜像子模块，修改前还需要遵循其中的 `AGENTS.md` / `CLAUDE.md` 和上游工具链约定。

## 许可证

OpenGent 以 [GNU Affero General Public License v3.0](LICENSE)（`AGPL-3.0-only`）授权。以网络服务形式提供修改后的版本时，需要向其用户提供对应的源代码（AGPL 第 13 条）。

`sdk/` 下的三种 SDK（Go、Python、TypeScript）以 [Apache License 2.0](sdk/go/LICENSE)（`Apache-2.0`）授权，各自目录中有许可证文本：对接方的程序使用 SDK 不受 AGPL 约束。

`t3code/` 子模块与 `server/internal/modelgateway` 中迁入的 Magpie 代码保留各自的 MIT 许可证（见 `t3code/LICENSE` 与 [`server/internal/modelgateway/LICENSE.magpie`](server/internal/modelgateway/LICENSE.magpie)）。
