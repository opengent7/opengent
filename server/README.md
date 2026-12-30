# OpenGent Server (`server/`)

OpenGent 控制面、Gateway / Tunnel Hub、Node Agent、K8s Operator、Runtime Agent、`og-init`、出站代理、公网中继与 `ogctl` 的 Go 单仓库模块（Go 版本见 [`go.mod`](go.mod)）。

## 组件入口（`cmd/`）

| 入口 | 职责 |
| --- | --- |
| `cmd/server` | 平台控制面 API、认证授权、多租户与生命周期控制器 |
| `cmd/gateway` | 统一入口、实例代理、模型凭据代换（`/p/`）、模型网关（`/m/`）、远程 MCP 代理（`/mcp/`）与 Tunnel Hub |
| `cmd/node` | Docker / SSH 主机 Node Agent |
| `cmd/operator` | Kubernetes / K3s CRD 调和器 |
| `cmd/runtime-agent` | 实例内配置热同步、能力适配、模型与回环配对控制 |
| `cmd/og-init` | 实例内最小 PID 1，负责启动 T3、写只读 `/etc/t3code/policy.json` 与通道 C 应急安装 |
| `cmd/egress` | DNS 引流 + SNI / Host 匹配的透明出站代理 |
| `cmd/relay` | 沙箱实例经公网接入平台的中继 |
| `cmd/ogctl` | 平台与租户运维 CLI（覆盖 `platform` / `tenant` 全部操作，详见 [`.agents/skills/opengent-ops/SKILL.md`](../.agents/skills/opengent-ops/SKILL.md) 与 `ogctl --help`） |

## 内部包分层（`internal/`）

依赖方向单向向下，禁止跨层倒挂（由单元测试守卫）：

- `internal/domain/`：纯领域模型、校验、状态机与策略计算（禁止引入 HTTP / 数据库依赖，D-086）。
- `internal/store/` + `internal/store/sqlc/`：PostgreSQL 迁移（`migrations/`）与 sqlc 查询（`queries/`）；所有租户表启用 `FORCE ROW LEVEL SECURITY`，通过 `store.WithScope` / `store.WithScopeTx` 设置作用域，跨租户查询须在 SQL 块内声明 `-- scope: <platform|user|credential|identity|public> <原因>`。
- `internal/service/`：业务编排、鉴权校验与只追加审计（所有写操作与敏感读须调用 `audit.Record(ctx, q, …)`）。
- `internal/http/`：Gin 路由与 Handler（由 `api/openapi.yaml` 生成契约类型）。
- `internal/app/*`：各二进制装配层（`apphttp`、`apppki`、`gatewayapp`、`nodeapp`、`operatorapp`、`egressapp`、`relayapp`）。
- `internal/modelgateway/`、`internal/provider/`、`internal/lifecycle/`、`internal/runtimeagent/`、`internal/egress/`、`internal/telemetry/`：领域子系统。

## 生成代码目录（禁止手改，由 `make gen` 生成并提交）

| 目录 / 文件 | 来源 |
| --- | --- |
| `server/internal/http/gen/` | `server/api/openapi.yaml`（`oapi-codegen`） |
| `server/internal/http/operations_gen.go` | `server/api/openapi.yaml`（`httpopsgen`，启动期操作与请求体上限静态表） |
| `server/internal/store/sqlc/` | `server/internal/store/migrations/` + `queries/`（`sqlc`） |
| `server/proto/gen/` | `server/proto/`（`buf`） |
| `server/internal/provider/k8s/crd/` | K8s CRD Go 类型（`controller-gen`） |
| `server/internal/modelgateway/catalog/digests_gen.go` | 模型网关内置插件 manifest 与兼容性记录（`mgdigest`） |
| `server/internal/config/REFERENCE.md` | `server/internal/config/` 结构体定义 |
| `sdk/{go,python,typescript}/` 生成文件 | `server/api/openapi.yaml` |

## 常用内循环命令

```bash
cd server && go test -short ./internal/<pkg>/...   # 快速定向单测
cd server && go tool sqlc generate                  # 仅重生成 sqlc
make gen                                            # 全量重生成并检查契约
make lint && make test                              # 提交前完整静态检查与单测
```

更多工具链与本地调试步骤见 [`docs/runtime/dev-local-dev.md`](../docs/runtime/dev-local-dev.md)，安全与隔离红线见 [`AGENTS.md`](../AGENTS.md) 与 [`docs/runtime/spec-opt-in-switches.md`](../docs/runtime/spec-opt-in-switches.md)。
