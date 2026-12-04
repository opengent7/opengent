# AGENTS.md — OpenGent 工程约定

本文件是所有 AI 编码助手（Claude Code、Codex、Cursor 等）与人类开发者共同遵守的工程约定。
需求来源：`docs/design/prd-opengent.md`（下称"需求文档"，引用章节写作 §x.y）；实施设计：`docs/design/plan-*.md`。本文件与需求文档冲突时，**技术选型与代码规范以本文件为准，业务规则以需求文档为准**，并在 PR 中指出冲突。

---

## 1. 项目概述

OpenGent 是一个多租户的远程 Coding Agent 控制平台。层级为**平台 → 租户 → 项目 → 实例**：成员在所属项目中使用平台托管的私有常驻实例，实例内运行 Claude Code / Codex 等 Agent；客户端是基于 T3 Code 改造的 Web 与 Electron 桌面端（桌面端另有本地模式）。租户管理员统一管理机器（K8s / K3s / Docker / SSH）、项目、用户、密钥、出站策略与 Agent 版本。

| 组件 | 目录 | 技术栈 |
| --- | --- | --- |
| 控制面 Server | `server/cmd/server` | Go + Gin + PostgreSQL |
| Gateway / Tunnel Hub | `server/cmd/gateway` | Go（`net/http` + `httputil.ReverseProxy`，管理端点可用 Gin） |
| Node Agent | `server/cmd/node` | Go（Docker SDK、systemd） |
| K8s / K3s Operator | `server/cmd/operator` | Go（controller-runtime） |
| Runtime Agent | `server/cmd/runtime-agent` | Go |
| 实例 init 进程 `og-init` | `server/cmd/og-init` | Go（容器内 PID 1 之后的极小 root 进程：启动进程、代签配对凭据，需求文档 §7.3） |
| 出站代理 | `server/cmd/egress` | Go（DNS 过滤 + SNI / Host 匹配，需求文档 §8.6.7） |
| Admin Web | `admin-web/` | 与 T3 Code 相同的前端技术栈（见 §4） |
| 用户客户端 + 实例 Runtime | `t3code/`（submodule，T3 Code 私有镜像） | 沿用上游：Effect 4 / React 19 / Electron / Node.js |
| 对外 SDK | `sdk/{go,python,typescript}` | 从 `openapi.yaml` 生成 + 手写封装（见 §7） |

---

## 2. 仓库结构

```text
opengent/
├── Makefile                    # 统一命令入口（§8）
├── pnpm-workspace.yaml         # 只包含 admin-web 与 sdk/typescript（t3code 有自己的 workspace）
├── .editorconfig  .gitignore  .gitmodules
├── .github/workflows/          # CI：lint、test、生成代码一致性、镜像与客户端构建
├── server/                     # Go 单模块（go.mod 在此），所有 Go 组件共用
│   ├── cmd/
│   │   ├── server/             # 控制面 API + 生命周期控制器
│   │   ├── gateway/            # Gateway + Tunnel Hub
│   │   ├── node/               # Node Agent（Docker / SSH 主机）
│   │   ├── operator/           # K8s / K3s Operator
│   │   ├── runtime-agent/      # 实例内伴随进程（mTLS 转发端口、密钥落地、Skill / MCP / Agent 插件同步）
│   │   ├── og-init/            # 实例内 init：以对应用户启动进程，代签配对凭据
│   │   └── egress/             # 出站代理 opengent-egress
│   ├── api/openapi.yaml        # 对外 REST 契约（单一事实来源）
│   ├── proto/                  # gRPC / 隧道协议（buf）
│   ├── internal/
│   │   ├── app/                # 每个 cmd 的依赖组装与启动（手动注入，不用 DI 框架）
│   │   ├── config/             # 配置定义、默认值、校验
│   │   ├── http/               # Gin：router.go、middleware/、handler/<domain>.go
│   │   ├── domain/             # 领域模型与规则（纯 Go）：状态机、策略合并、配额计算、可见范围
│   │   ├── service/            # 用例编排，按领域分文件，负责事务边界
│   │   ├── store/              # sqlc 生成代码 + 仓储实现；migrations/、queries/
│   │   ├── auth/ authz/ tenant/ project/ quota/ secret/ audit/ notify/ usage/
│   │   ├── lifecycle/ scheduler/ snapshot/ catalog/   # catalog = Agent 目录与 Runtime 版本
│   │   ├── egress/             # 出站规则模型、审批、下发（代理本体在 cmd/egress）
│   │   ├── capability/         # Skill、MCP 与 Agent 插件：租户公用 / 项目自用条目、下发方式、实例开关、同步（需求文档 §9.8）
│   │   ├── provider/{k8s,docker,ssh}/   # Provider 接口实现（K3s 复用 k8s）；k8s 的调和逻辑同时供 Operator 模式（cmd/operator）与 API 直连模式（控制面）使用
│   │   ├── gateway/ tunnel/    # Gateway 路由 / 鉴权 / 唤醒；隧道多路复用
│   │   ├── runtimeagent/       # Runtime Agent 逻辑；adapter/<agent>/ 处理各 Agent 的 Skill、MCP、插件、认证配置差异
│   │   ├── cache/ pubsub/      # 基础设施抽象（§3.4）；任务队列由 lifecycle 封装 River
│   │   ├── i18n/locales/       # 后端文案（§5）
│   │   └── pkg/                # 与业务无关：ids、errs、pagination、crypto、clock
│   └── test/                   # 跨包集成测试、端到端测试与夹具
├── admin-web/                  # Admin Web（pnpm 包，结构见 §4.2）
├── sdk/                        # 对外 SDK（见 §7）
│   ├── go/                     # 独立 go.mod，对接方不引入 server 依赖
│   ├── python/                 # PyPI 包 opengent
│   ├── typescript/             # npm 包 @opengent/sdk，Admin Web 通过 workspace 依赖使用
│   └── testdata/               # 三种 SDK 共用的契约测试用例与夹具
├── t3code/                     # T3 Code 私有镜像（git submodule，在其仓库内修改，见 §6）
├── runtime/                    # 实例基础镜像 Dockerfile、Runtime tarball 打包（SSH 目标用）
├── packages/                   # Agent Package 构建脚本（claude-code、codex、opencode、cursor）
├── deploy/
│   ├── compose/                # docker-compose.yml、.env.example
│   ├── helm/opengent/          # 平台 Chart
│   ├── helm/opengent-operator/ # 目标集群 Operator Chart
│   └── scripts/                # Node Agent 安装 / 卸载脚本
└── docs/                       # design/ runtime/ archive/，规范见 docs/README.md
```

结构规则：

- 新增 Go 组件放在 `server/cmd/<name>`，共用同一个 Go module；不新建 module。唯一例外是 `sdk/go`，它是独立 module。
- 新增业务领域时，同名出现在 `domain/`、`service/`、`http/handler/` 与 `store/queries/`，例如 `project`。
- 生成代码一律提交入库且不手改：`server/internal/store/sqlc/`、`server/internal/http/gen/`（oapi-codegen）、`server/proto/gen/`、`server/internal/provider/k8s/api/*/zz_generated.deepcopy.go` 与 `server/internal/provider/k8s/crd/`（controller-gen，副本在 `deploy/helm/opengent-operator/crds/`）、`sdk/go/gen/`、`sdk/python/opengent/_gen/`、`sdk/typescript/src/gen/`、`server/internal/modelgateway/catalog/digests_gen.go`（模型网关插件的 manifest 摘要，`mgdigest`）、`server/internal/config/REFERENCE.md`（配置参考，`config.TestReference`）。CI 检查 `make gen` 后工作区无 diff。
- 前端共享组件：现阶段 Admin Web 与 t3code 各自维护 shadcn 组件，但设计令牌命名保持一致；需要共享时再抽取 `packages/ui`（届时记一条决策）。

---

## 3. 后端约定（Go / Gin / PostgreSQL）

### 3.1 基础选型（已定，不要替换）

| 关注点 | 选型 |
| --- | --- |
| 语言 | Go ≥ 1.23（以 `go.mod` 为准） |
| Web 框架 | Gin（`github.com/gin-gonic/gin`） |
| API 契约 | OpenAPI 3（`server/api/openapi.yaml`，**spec-first**），用 `oapi-codegen` 生成 Gin strict server 接口与类型 |
| 数据库 | PostgreSQL ≥ 15，驱动 `pgx/v5` + `pgxpool` |
| SQL | `sqlc` 生成类型安全查询；**不使用 GORM 等 ORM**；复杂动态查询用 `squirrel` 或手写 SQL |
| 迁移 | `goose`（SQL 文件，`server/internal/store/migrations/`），只增不改已合并的迁移 |
| 异步任务 | `riverqueue/river`（基于 PostgreSQL） |
| 配置 | 环境变量优先（前缀 `OPENGENT_`），可选 YAML 文件；`koanf` 加载，启动时校验 |
| 日志 | 标准库 `log/slog`，JSON 输出；禁止 `fmt.Println` / `log.Printf` |
| 校验 | Gin binding（`go-playground/validator/v10`）+ 领域层二次校验 |
| 认证 | JWT（`golang-jwt/jwt/v5`）+ 不透明 Refresh Token；密码 Argon2id（`x/crypto/argon2`）；OIDC 用 `coreos/go-oidc/v3` |
| 内部 RPC | gRPC over mTLS（`proto/`，`buf` 生成） |
| 可观测 | Prometheus（`prometheus/client_golang`）：已提供 `/metrics` 的是模型网关、中继及其连接器、Operator，控制面等其余组件尚未提供。OpenTelemetry 链路追踪**尚未实现**，`otelgin`、`otelpgx` 是届时的选型而不是现状（D-105） |
| 测试 | 标准 `testing` + `testify`；集成测试用 `testcontainers-go` 起真实 PostgreSQL |
| Lint | `golangci-lint`（gofumpt、goimports、errcheck、govet、staticcheck、revive、gosec） |

### 3.2 分层规则

- `handler → service → store / provider / queue`，单向依赖；`domain` 不 import `gin`、`pgx`、`net/http`。
- handler 只做：绑定参数 → 从 context 取身份、租户、项目 → 调 service → 映射响应。业务判断不写在 handler。
- service 负责事务边界：`store.WithTx(ctx, func(q *store.Queries) error {...})`。
- 所有对外 I/O 函数第一个参数是 `ctx context.Context`，并且要尊重 ctx 的取消。
- 接口定义在**使用方**包内，保持小而专注（例如 `lifecycle` 包定义它需要的 `InstanceRepo`）。
- 禁止全局可变状态；依赖通过构造函数注入。
- 执行目标的差异只能出现在 `provider/*` 内部；上层只依赖 Provider 接口与 `Capabilities`（需求文档 §8.1）。
- 各 Agent（Claude Code、Codex、OpenCode、Cursor）的 Skill 目录、MCP 配置格式与插件安装方式差异只在 Runtime Agent 的适配层处理（`server/internal/runtimeagent/adapter/<agent>`）；控制面只处理与 Agent 无关的条目与下发方式。

### 3.3 API 规则（对应需求文档 §15.1）

- 前缀 `/api/v1`；JSON；字段 `snake_case`；时间 RFC 3339 UTC。
- ID 带类型前缀 + ULID，统一由 `internal/pkg/ids` 生成，数据库列类型 `text`。前缀：`tnt_` 租户、`prj_` 项目、`usr_` 用户、`tgt_` 执行目标、`nod_` 节点、`ins_` 实例、`snp_` 快照、`sec_` 密钥、`pln_` 套餐、`sa_` 服务账号、`skl_` Skill、`skv_` Skill 版本、`plg_` Agent 插件、`plv_` 插件版本、`mcp_` MCP Server、`agt_` Agent、`op_` 操作。新增类型时在 `ids` 中登记。
- 租户指定方式：租户管理类接口（`/tenants/{tenant}/…`）用路径参数；租户内资源（项目、机器、实例、密钥等）一律用 `X-OpenGent-Tenant` 头，不在路径中重复租户。
- 分页：`?page_size=&page_token=`，返回 `next_page_token`（游标分页，不用 offset）；可选 `include_total=true`。
- 错误统一格式，`code` 为大写下划线常量，集中定义在 `internal/pkg/errs`：
  ```json
  { "error": { "code": "QUOTA_EXCEEDED", "message": "运行中实例已达上限 2", "details": { "limit": 2 } } }
  ```
  `message` 按请求的 `Accept-Language` 本地化（见 §5）；前端以 `code` 为准做逻辑判断，不解析 `message`。
- 跨租户或无权访问的资源一律返回 `404`（不泄露资源是否存在）；同租户内权限不足返回 `403`。
- 生命周期操作：`POST /resource/{id}:action`，返回 `202` + Operation；同一实例同时只允许一个变更类操作，冲突返回 `409`。状态与操作的合法组合以需求文档 §5.2.1 的矩阵为准，判断逻辑集中在 `domain`。
  - 注意：Gin 不支持 `{id}:action` 这种段内冒号后缀，`POST /instances/ins_x:start` 会整体匹配到 `:id`。统一在 `internal/http/router.go` 中用一个中间件把 `/{id}:{action}` 改写为内部路径 `/{id}/_actions/{action}` 后再路由；handler 不要自己解析冒号。
- 写操作支持 `Idempotency-Key` 头（存 PG，24h 过期）。
- 改接口的顺序：先改 `openapi.yaml` → `make gen` 生成服务端代码与三种 SDK → 再写实现。禁止出现 spec 里没有的路由。
- `openapi.yaml` 是 SDK 的来源，书写要求：每个接口有稳定的 `operationId`（camelCase 动词 + 资源，如 `createInstance`、`listProjects`），`tags` 按资源分组（决定 SDK 中的资源命名空间），请求 / 响应都有示例，列出可能的错误码；已发布的 `operationId` 不改名。

### 3.4 Redis 与 MQ：按需引入

PostgreSQL 是**唯一必需**的有状态依赖；Redis 和 MQ 都通过接口隔离，按部署规模启用。

| 能力 | 默认实现（单机 / Compose） | 规模化实现（Helm 多副本） |
| --- | --- | --- |
| 异步任务 / 操作队列（§6.4） | River（PG 表 + `SELECT … FOR UPDATE SKIP LOCKED`） | 保持 River；只有在出现跨服务事件扇出需求时才引入 MQ |
| 事件广播（SSE 推送、实例状态变化） | PG `LISTEN/NOTIFY` | Redis Pub/Sub 或 NATS |
| 分布式锁 / 选主 | PG advisory lock | 保持 PG；Operator 用 K8s Lease |
| 缓存（路由表、会话、限流计数） | 进程内 LRU（`hashicorp/golang-lru/v2`） | Redis 7（`redis/go-redis/v9`） |
| Gateway 隧道归属 `node_id → gateway_pod`（§7.5） | 单副本时用内存 | **必须** Redis |
| 消息队列（如果真需要） | — | **NATS JetStream**（Go 原生、单二进制、易部署）；不引入 Kafka / RabbitMQ |

规则：
- 业务代码只依赖 `cache.Cache`、`pubsub.Bus` 接口与 `lifecycle` 中封装 River 的队列，不直接 import `go-redis`、`river`、`nats.go`；`server/.golangci.yml` 的 depguard 规则检查这一点。分布式锁直接使用 PG advisory lock（写在 `store/queries` 中），Operator 选主用 K8s Lease，没有单独的锁抽象。
- 缓存通过 `cache.driver`（`OPENGENT_CACHE__DRIVER=memory|redis`）切换。事件广播目前只有 PostgreSQL 实现（`pubsub.NewPostgres`，多副本共用同一个数据库即可广播）；确有需要时在 `pubsub` 中新增 Redis / NATS 实现并增加对应的配置项。
- 引入新的基础设施依赖前先在 PR 描述里说明理由，并在 `docs/design/decisions.md` 记一条决策。

### 3.5 多租户与项目（后端）

层级为 **平台 → 租户（Tenant）→ 项目（Project）→ 实例**（需求文档 §3.1、§6.8）。多租户 SaaS 为主；私有化部署开启 `single_tenant_mode`，即租户数为 1。角色：超级管理员（`super_admin`，全平台）、租户管理员（`tenant_admin`，当前租户）、项目管理员（`project_admin`，指定项目）、项目成员（`project_member`，所属项目）；审计员（`auditor`）为 P1。

- 所有租户内资源表必须有 `tenant_id text not null`，并在 `(tenant_id, …)` 上建索引；唯一约束带上 `tenant_id`。项目作用域的表（实例、项目成员、项目级密钥、快照、项目级出站规则等）**同时**带 `tenant_id` 与 `project_id`，冗余 `tenant_id` 是为了让 RLS 和索引保持简单。
- 租户解析：`middleware/tenant` 从路径或 `X-OpenGent-Tenant` 头取当前租户，校验成员关系后写入 `ctx`（`tenant.FromContext(ctx)`）。service / store 一律从 ctx 取 `tenant_id`，**禁止从请求体取 tenant_id**。
- 项目授权：涉及项目资源的操作（创建实例、读取项目级密钥、选择机器、提交出站申请等）必须校验调用者是该项目成员 / 项目管理员，或者是租户管理员 / 超级管理员；校验封装在 `authz`，不要在 handler 里手写。
- 机器可见范围：项目可用的机器 = 本租户 `visibility=tenant` 的机器 + 通过 `target_project_assignments` 指定给该项目的机器。调度器和机器列表接口都调用同一个查询函数。
- sqlc 查询凡涉及租户表，`WHERE` 必须带 `tenant_id = $1`。code review 中缺少该条件视为阻塞问题。确需不按租户过滤的查询（平台后台任务、按用户、按凭据摘要或证书身份定位、公开读取）在 `-- name:` 下一行以 `-- scope: <platform|user|credential|identity|public> <原因>` 写明；`store.TestTenantQueriesFilterByTenant` 检查两者必居其一。
- 纵深防御：租户表开启 PostgreSQL **Row Level Security**（`FORCE`），策略读取事务级设置 `app.tenant_id`、`app.user_id`、`app.platform_scope`；一律通过 `store.WithScope` / `WithTenant` / `WithPlatformScope` 设置，未设置作用域时读不到任何租户数据。超级管理员的跨租户操作走显式审计的 `store.WithPlatformScope`。
- **超级用户会绕过 RLS**：应用连接后切换到无登录权限的角色 `opengent_app`（配置项 `database.app_role`，由迁移创建）再查询；迁移以表所有者身份单独连接执行。因此启动顺序是先迁移、再打开连接池。新增租户表时必须同时写 RLS 策略，并在集成测试中验证跨租户读写被拒绝。
- 成员私有（需求文档 §3.2 关键约束）：实例访问除了要在同一租户内，还要校验 `owner_id`；管理员默认**不能**进入他人实例（Break-glass 除外）。
- 策略按 `平台默认 < 租户 < 项目 < 执行目标 < 实例规格 < 实例` 的层级合并（§5.3.6）；配额是租户、项目、成员三级同时校验（§6.6）；密钥分租户、项目、成员三个作用域（§6.5）。合并逻辑集中在 `domain`，并且要有单元测试。

### 3.6 安全红线

- 密钥：信封加密存储（`internal/secret`），API **只写不读**，只返回 `last4`；日志、错误、审计参数里不得出现明文。
- 模型供应商 Key 默认以凭据代换方式使用（需求文档 §6.5，D-057）：实例内只有占位凭据，真实 Key 只在 Gateway 凭据代换端点的内存中使用；代换端点只改写认证头与目标地址，请求与响应正文只流式转发，不记录、不保存、不解析。唯一例外是模型网关路径（`/m/…`，D-076、D-078、D-122）：可以在内存中解析与改写正文，用途限于跨协议转换、供应商兼容改写、上游错误分类与首字节前伪 200/空回复判定、受限流中断续写，以及租户显式开启的循环检测、基于内容的路由（规则/决策模型）与纯内存规则 PII 脱敏回填；会话粘连与冷却等内存状态按租户隔离并设上限，不落盘。Gateway 不注入工具、不代执行工具调用、不发起客户端请求之外的任意外部网络调用（租户显式开启的决策模型除外）。正文及其派生内容不记录、不保存、不回显，账本与日志中只允许出现 D-076 / D-122 白名单中的元数据（请求的 `model`、`stream`；响应的 `id`、`model`、`usage` 各 Token 计数、`usage.server_tool_use.web_search_requests`、`stop_reason` / `finish_reason` 以及上游响应头 `request-id` / `x-request-id`）。
- 平台不保存会话正文、提示词、Workspace 文件的**明文**，也不解析其内容（需求文档 §4.2、§13.2）。唯一例外是快照：只以实例级数据密钥信封加密的密文形式存放在对象存储，加解密在实例侧完成，控制面只保存被封装的数据密钥、不解包快照（需求文档 §5.3.7，D-017）。控制面数据库、Runtime 系统日志、审计参数、队列参数中都不能出现这些内容。
- Gateway 转发到实例前必须剥离 `X-OpenGent-Authorization`、`og_ticket`、`og_gw`（§7.6）；平台 Cookie 使用 `__Host-` 前缀，`og_gw` 为 host-only 并绑定实例（§7.7）。
- 出站：云元数据地址（`169.254.169.254` 等）在任何规则下都不能放行；私有地址段默认拒绝（§8.6.7）。
- Skill / MCP / Agent 插件写入实例时，所需的密钥只以环境变量引用的形式出现在配置文件中，明文只存在于 tmpfs；托管条目带来源标记；Skill / 插件内容只读。MCP 与个人条目共用配置文件时保持文件可编辑，平台条目由同步恢复，个人条目保留；Agent 插件未经租户管理员确认的版本不得下发（§9.8）。
- 平台模式下实例内禁止个人订阅登录；相关检测与拦截只在 Runtime Agent 与包装脚本中实现（§6.5、R8）。
- 所有写操作和敏感读操作都要写审计（`audit.Record(ctx, …)`），`audit_logs` 只追加。
- 控制器和 Provider 操作必须**幂等**（声明式 + 调和，§4.2）。
- SQL 一律参数化；禁止拼接用户输入。
- 仓库中不得提交任何凭据：`.env`、证书、私钥、签名材料、kubeconfig；只提交 `.env.example`。

### 3.7 Go 代码规范

**格式与命名**

- 格式化：gofumpt + goimports；import 分三组：标准库 / 第三方 / 本仓库（`github.com/opengent7/opengent/...`）。服务端模块路径为 `github.com/opengent7/opengent/server`。
- 包名单数、小写、短词（`project`、`quota`），不用 `util`、`common`、`helpers`；文件名 `snake_case.go`。
- 缩写保持全大写：`ID`、`URL`、`HTTP`、`API`（`InstanceID`，不写 `InstanceId`）。
- 构造函数 `NewXxx`；接口按行为命名（`Scheduler`、`InstanceRepo`），不加 `I` 前缀。
- 新增导出符号写 doc comment，不复述代码。

**错误**

- 用 `fmt.Errorf("load instance %s: %w", id, err)` 逐层包装；可判定的错误定义为哨兵错误或类型错误，用 `errors.Is / As` 判断。
- 领域错误到 `errs.Code`（HTTP 状态 + 错误码）的映射只在 http 层的一个位置完成。
- 错误要么记录、要么返回，不要两者都做；不吞错误；不用 `panic` 处理业务错误。

**日志**

- 用 `slog` 并从 ctx 带出公共字段：`request_id`、`tenant_id`、`project_id`、`user_id`、`instance_id`。
- 级别：`Debug` 排障细节，`Info` 状态变化，`Warn` 可自动恢复的异常，`Error` 需要人工关注的失败。
- 禁止记录密钥、令牌、配对凭据、提示词、会话正文与文件内容。

**context、并发与时间**

- 不把 ctx 存进结构体；所有外部调用（数据库、隧道、HTTP、K8s API）都有超时。
- 并发用 `errgroup`；每个 goroutine 都有基于 ctx 的退出路径，不留泄漏；共享状态用互斥锁或 channel 保护。
- 时间一律 UTC；需要"当前时间"的逻辑通过 `pkg/clock` 注入，便于测试空闲、回收、宽限期等定时逻辑。

**配置与依赖**

- 配置项集中在 `config` 包定义，带默认值与校验；业务代码不直接读 `os.Getenv`。
- 新增第三方依赖要在 PR 中说明理由，优先使用标准库。

**测试**

- 测试文件与源文件同目录，表驱动；集成测试加 build tag `//go:build integration`，放在包内或 `server/test/`。
- 依赖替身优先手写 fake（放在 `xxxtest` 包），确有必要时才用 `go.uber.org/mock`。
- `domain`、`authz`、`quota` 中的规则必须有单元测试；每个接口至少覆盖成功、无权限、跨租户三类用例（跨租户返回 `404`）。
- 状态机、策略合并、可见范围计算用表驱动测试覆盖需求文档中的全部组合。

### 3.8 数据库规范

- 表名复数 `snake_case`，列名 `snake_case`；主键 `id text`（带前缀 ULID）。
- 时间列 `timestamptz`；业务表都有 `created_at`、`updated_at`（`not null default now()`）。
- 外键列必须建索引；租户表的 `(tenant_id, …)` 索引与 RLS 策略在同一个迁移中创建。
- 枚举用 `text` + `CHECK` 约束，不用 PostgreSQL enum 类型（便于迁移）。
- JSONB 只放结构不固定的配置；会出现在查询条件里的字段必须是独立列。
- 不使用通用软删除；需要保留期的资源（实例 `DeletePending`、租户删除宽限）用显式状态列 + `delete_after`。
- `audit_logs` 只追加：迁移中撤销应用账号对该表的 `UPDATE` / `DELETE` 权限。
- 迁移文件由 goose 生成（`YYYYMMDDHHMMSS_描述.sql`；已发布的历史 `00001`–`00030` 保留原版本号，不能重命名），同时写 up 与 down；破坏性变更分两步（先兼容、后清理），保证"数据库迁移向前兼容一个版本"（需求文档 §14）。

---

## 4. 前端约定（Admin Web，与 T3 Code 同栈）

Admin Web 与用户客户端（T3 Code 私有镜像）保持**同一套技术栈与设计令牌**，方便共享组件，视觉上也统一。上游基准：`pingdotgg/t3code` 的 `apps/web`。

### 4.1 技术栈（已定）

| 关注点 | 选型（版本跟随 t3code 的 pnpm catalog） |
| --- | --- |
| 包管理 / 运行时 | 主仓 workspace（`admin-web`、`sdk/typescript`）使用 pnpm 11（`11.10.0`）；`t3code/` 子模块使用 pnpm 12（`12.14.0`）；Node.js 26（`nvm use v26.13.1`） |
| 构建 / 开发 / 测试 / Lint / 格式化 | **Vite+**（`vp dev` / `vp build` / `vp test` / `vp lint` / `vp fmt`），底层 Vite + Vitest + Oxlint |
| 语言 | TypeScript（strict），React 19 + React Compiler（`babel-plugin-react-compiler`） |
| 样式 | Tailwind CSS v4（`@tailwindcss/vite`，CSS-first 配置，无 `tailwind.config.js`） |
| 组件 | shadcn/ui，style `base-mira`，底层 **Base UI**（`@base-ui/react`），registry `@coss`；`class-variance-authority` + `tailwind-merge`（`cn()`） |
| 图标 | `lucide-react` |
| 路由 | TanStack Router（文件路由，`@tanstack/router-plugin`） |
| 客户端状态 | Zustand |
| 服务端状态 | TanStack Query（Admin 是 REST CRUD 场景；T3 内部使用 Effect atom，Admin 不强制使用 Effect） |
| API 客户端 | 使用仓库内的 TypeScript SDK `@opengent/sdk`（`sdk/typescript`，workspace 依赖），不在 Admin Web 中另行生成客户端 |
| 表格 | TanStack Table（服务端分页/排序/筛选，筛选状态同步到 URL search params） |
| 表单 | `react-hook-form` + `zod` |
| 图表 | Recharts（shadcn chart 封装） |
| 国际化 | `i18next` + `react-i18next` + ICU（见 §5） |
| 单元 / 组件测试 | Vitest + Testing Library |
| E2E | Playwright |

不要引入 Ant Design、MUI、Element 之类的组件库，也不要用 CSS-in-JS、Redux 或 axios。

### 4.2 目录结构

```text
admin-web/
├── package.json  vite.config.ts  tsconfig.json  components.json
├── e2e/                         # Playwright 用例
└── src/
    ├── routes/                  # TanStack Router 文件路由
    │   ├── __root.tsx
    │   ├── login.tsx
    │   ├── _app.tsx             # 已登录壳层（侧边栏 + 顶栏）
    │   ├── _app/t/$tenantSlug/… # 租户作用域页面（项目、用户、机器、实例、Agent 版本、配置、审计、租户设置）
    │   └── _app/platform/…      # 超级管理员页面（租户、全部项目 / 用户、套餐、Agent 目录、Runtime、系统设置）
    ├── components/ui/           # shadcn 生成的基础组件（尽量不改，必要时通过 variant 扩展）
    ├── components/              # 业务通用组件（DataTable、PageHeader、StatusBadge、ConfirmDialog…）
    ├── features/<domain>/       # 按领域拆分：api.ts（query hooks 与 key 工厂）、components/、schema.ts
    ├── api/                     # SDK 客户端实例（注入租户头与令牌刷新）、错误映射
    ├── i18n/                    # i18next 初始化 + locales/{zh-CN,en-US}/*.json
    ├── theme/                   # 主题令牌、ThemeProvider、租户品牌覆盖
    ├── stores/                  # Zustand
    ├── lib/                     # utils（cn、format 等）
    └── index.css                # Tailwind 入口 + CSS 变量令牌
```

路径别名 `~/*` → `src/*`（和 t3code 的 components.json 保持一致）。

### 4.3 SaaS 管理后台风格

参考 Vercel / Linear / Stripe Dashboard / Clerk 这一类现代 SaaS 控制台：

- **布局**：左侧可折叠侧边栏（按需求文档 §10.1 的信息架构分组）+ 顶栏（租户切换器、全局搜索 `⌘K` 命令面板、语言切换、主题切换、通知、用户菜单）+ 内容区（`PageHeader` 包含标题、描述、主操作，下面是内容卡片）。
- **密度**：信息密集但留白克制；表格默认紧凑行高，支持列显示配置；数字使用 `tabular-nums`。
- **状态表达**：实例 / 节点 / 版本状态统一用 `StatusBadge`（颜色 + 图标 + 文案，不只靠颜色区分），映射表集中在一个地方维护。
- **异步操作**：202 操作以 toast 加进度展示，并可跳转到操作详情；破坏性操作使用二次确认对话框，高危操作要求输入资源名（§10.3）。
- **空状态 / 加载 / 错误**：每个列表都必须实现三态；加载用 Skeleton，不用整页 spinner。
- **响应式**：≥ 1280px 为主要设计宽度，≥ 768px 可用；移动端只保证能浏览。
- **无障碍**：键盘可达、焦点可见、对比度 ≥ WCAG AA（Base UI 已经提供 a11y 原语，不要破坏）。
- 管理员界面**不提供"进入实例"入口**（§10.2.3）。

### 4.4 多主题

- 设计令牌全部使用 CSS 变量（shadcn 约定：`--background`、`--foreground`、`--primary`、`--muted`、`--border`、`--radius`、`--chart-1..5`、`--sidebar-*` 等），颜色用 `oklch`；组件里**禁止写死颜色值**，只使用 Tailwind 语义类（`bg-background`、`text-muted-foreground`……）。
- 两个维度可以独立切换：
  1. **明暗模式**：`light` / `dark` / `system`，通过 `<html class="dark">` 切换。
  2. **色彩主题**：`zinc`（默认，与 T3 一致）/ `slate` / `blue` / `violet` / `green` / `orange` 等，通过 `<html data-theme="…">` 切换，每个主题在 `theme/themes.css` 中同时定义 light 与 dark 两组变量。
- **租户品牌**：租户可配置 Logo、产品名、主色（§10.2.13）；运行时把主色写入 `--primary` / `--ring` 覆盖，对比度不足时自动回退到默认值。
- 用户偏好保存在 localStorage（未登录时）和用户账号（登录后）中，规则见需求文档 §10.4；在 `index.html` 中加载同源 `public/boot.js` 提前设置 class（D-036），避免首屏闪烁。
- 主题令牌命名与 t3code 保持一致，便于后续抽取共享 `packages/ui`。

### 4.5 多租户与权限（前端）

- 租户作用域的路由带 `$tenantSlug`：`/admin/t/{tenantSlug}/projects/{projectId}`，链接可分享；切换租户时保留当前页面类型并跳转。项目是租户内的筛选维度（列表页的项目筛选器 + 项目详情页），不再嵌套一层路由前缀。
- API 客户端从路由读取当前租户，并统一注入 `X-OpenGent-Tenant`；TanStack Query 的 query key 必须以 `tenantKeys.all(tenant)` 开头（平台、当前用户与公开数据分别以 `"platform"`、`"me"`、`"public"` 等固定根开头），切换或删除租户时按前缀清理缓存；`src/api/queryKeys.test.ts` 检查。
- 菜单与按钮按角色控制显隐（超级管理员 / 租户管理员 / 项目管理员 / 审计员（P1），需求文档 §3.2、§10.1"按角色可见"）；项目管理员只看到自己管理的项目。权限判断封装为 `useCan(action, resource)`。前端只负责体验，真正的鉴权在后端。
- 超级管理员区域（`/admin/platform/*`）与租户区域在视觉上要有明确区分；超级管理员进入某个租户视图时，顶栏常驻"正在以超级管理员身份管理租户 X"提示（§10.2.14）。

### 4.6 TypeScript / React 代码规范

**文件与导出**

- 组件文件 `PascalCase.tsx`，hooks `useXxx.ts`，其余 `camelCase.ts`；路由文件遵循 TanStack Router 约定。
- 使用具名导出（路由文件除外）；每个文件只导出一个主组件。
- 跨目录引用使用 `~/` 别名，不写超过两级的 `../../`。

**组件与样式**

- 函数组件 + hooks；不用 class 组件。有 React Compiler 时不要手写 `useMemo` / `useCallback`，除非有实测证据。
- Props 用 `type XxxProps` 声明；样式只用 Tailwind 语义类与 `cn()`，变体用 `cva`。
- 禁止在组件中硬编码颜色和用户可见文案（文案见 §5）。

**数据与错误**

- 服务端数据只放在 TanStack Query，不复制到 Zustand；Zustand 只存 UI 状态和偏好。
- 每个领域的 query hooks 与 key 工厂（`instanceKeys` 等）放在 `features/<domain>/api.ts`；mutation 成功后精确失效相关 key。
- API 错误统一转换为带 `code` 的 `ApiError`，界面按 `code` 映射 i18n 文案；未知错误显示通用文案与 `request_id`。
- 表单的 zod schema 与生成的 API 类型保持一致，校验文案走 i18n。

**类型与测试**

- 禁止 `any` 与 `@ts-ignore`；确实需要时用 `unknown` 收窄，或用 `@ts-expect-error` 并写明原因。
- 组件交互用 Vitest + Testing Library 测试；关键流程（登录、接入向导、创建实例、出站审批、进入租户视图）用 Playwright 覆盖。

---

## 5. 国际化（前后端共用规则）

- 支持的语言：`zh-CN` 与 `en-US`，**均为 P0**，默认 `zh-CN`；新增语言只需要添加 locale 文件。
- **前端**：所有用户可见文案通过 `t('namespace.key')` 获取，禁止在 JSX 里写死中文或英文；按 feature 拆分命名空间（`instances.json`、`targets.json`……）；复数和变量使用 ICU；日期、数字、字节大小、相对时间通过 `Intl` 封装工具（`formatDate`、`formatBytes`、`formatRelative`）显示，并跟随当前语言与用户时区。
- 语言决定顺序：用户设置 → 租户默认 → 浏览器 `navigator.language` → `zh-CN`。
- **后端**：错误 `message`、邮件、站内通知按 `Accept-Language`（或用户设置）本地化，用 `nicksnyder/go-i18n/v2`，文案放在 `server/internal/i18n/locales/*.toml`；错误 `code` 永远不翻译。
- 新增 key 时必须同时补齐 `zh-CN` 与 `en-US`；CI 检查 key 一致性。
- 用户客户端（t3code）已接入上游与 OpenGent 共用的 i18n（`zh-CN` / `en-US`），语言设置在"设置 → 通用 → 显示"与平台账号设置中同步生效（需求文档 §11.8、D-113）。

---

## 6. T3 Code 私有镜像（`t3code/`）

- 这是独立的私有仓库 `opengent7/t3code`（上游镜像加 OpenGent 改动，不是 GitHub Fork），以 submodule 方式引入，并锁定上游提交；同步上游用 `scripts/sync-t3code-upstream.sh`，流程见 `docs/runtime/ops-t3code-sync.md`；**遵循上游自身的 AGENTS.md / 工具链**（Effect 4、`vp`、pnpm）。修改在 t3code 仓库内提交，主仓库只更新 submodule 指针。
- OpenGent 的改动优先放在新增包 `packages/opengent-*` 和需求文档 §11.7 列出的扩展点；不要零散修改上游业务组件。构建期开关 `OPENGENT_REMOTE=1` 控制是否编入平台模式，关闭时行为等同上游，用于对比回归。
- **双模式**（需求文档 §11.4.6、§11.10）：本地模式保持上游行为，不得引入对平台的依赖；平台模式代码只放在 OpenGent 新增包与扩展点中；两种模式的数据按模式分区，系统设置共享。
- 客户端 ↔ Runtime 之间的 RPC 协议保持不变；平台的能力只通过 Gateway、OpenGent 线路和环境描述符的 `opengent` 能力字段接入。
- 服务端（Runtime）改造限定在需求文档 §11.3 的 R 系列；平台模式禁止订阅登录在 Runtime 设置与包装脚本中实现，不修改 Agent CLI。
- 桌面端当前采用自签名（需求文档 §11.9，D-087）：本地签名材料保存在权限受限的专用目录或独立钥匙串，CI 使用密钥库；私钥、含私钥的证书容器与口令不得入库、写入日志或随构建产物分发。公证是可选扩展，采用时所需凭据保存在 CI 密钥库。
- 保留 MIT LICENSE 与版权声明；品牌替换时不得暗示上游背书。

---

## 7. SDK（`sdk/`）

需求见需求文档 §15.5。三种 SDK 都是"生成层 + 手写封装层"：生成层来自 `server/api/openapi.yaml`，不手改；封装层只依赖生成层，提供认证、重试与幂等、分页迭代、等待操作完成、事件流重连。

| 语言 | 目录 | 生成工具 | 包名 | 工具链 |
| --- | --- | --- | --- | --- |
| Go | `sdk/go`（独立 module） | `oapi-codegen`（client 模式） | `github.com/opengent7/opengent/sdk/go` | gofumpt、golangci-lint、`go test` |
| Python | `sdk/python` | `openapi-python-client`（基于 httpx，同步 + 异步） | PyPI `opengent` | uv、ruff、pyright、pytest |
| TypeScript | `sdk/typescript` | `openapi-typescript` + `openapi-fetch` | npm `@opengent/sdk` | Vite+ 库模式（输出 ESM、CJS 与类型声明）、`vp test` |

约定：

- **接口形态一致**：按 `tags` 分资源命名空间，方法名来自 `operationId`，各语言按自身习惯命名：Go `client.Instances.Create(ctx, …)`，Python `client.instances.create(…)`，TypeScript `client.instances.create(…)`。
- **错误类型**：Go `*opengent.APIError`、Python `opengent.APIError`、TypeScript `OpenGentApiError`，都包含 HTTP 状态、`code`、`message`、`details`、`request_id`；错误码常量从 OpenAPI 生成。
- **不复制业务规则**：SDK 不内置状态矩阵、配额等业务判断，以服务端返回为准。
- **配置**：默认从环境变量 `OPENGENT_BASE_URL`、`OPENGENT_API_KEY`、`OPENGENT_TENANT` 读取，也可显式传入；User-Agent 带 SDK 名称与版本。
- **版本**：三种 SDK 与平台使用同一个版本号、同时发布，遵循 SemVer；版本号跟随 t3code 子模块的基线版本（D-101，规则见 `docs/runtime/ops-release.md`）。1.0 之前接口路径仍为 `/api/v1`，次版本可能有不兼容变更，在发布说明中标注。
- **测试**：`sdk/testdata/` 存放三种 SDK 共用的契约测试用例，每种 SDK 都在 CI 中对 `make dev` 起的测试环境运行；封装层（重试、分页、等待）另有离线单元测试。
- **发布**：只在 CI 中发布，发布凭据（PyPI、npm、签名）只保存在 CI 密钥库。

---

## 8. 常用命令

> 仓库初始化后由 `Makefile`（根目录）统一入口；下面是约定的目标名，实现时保持一致。

```bash
make dev            # docker compose 启动 postgres(+redis/minio 可选) 并运行 server + gateway + admin-web
make gen            # oapi-codegen + sqlc + buf + 三种 SDK 的生成代码
make migrate        # goose up
make test           # go test ./... + admin-web vp test
make test-race      # go test -race ./...（server 与 sdk/go 的单元测试加竞态检测）
make test-int       # go test -tags=integration ./...（testcontainers）
make fuzz           # 逐个运行 server 的 Fuzz 目标（FUZZTIME=20s）
make vuln           # govulncheck（server 与 sdk/go）
make e2e            # admin-web Playwright 用例
make sdk            # 生成并测试三种 SDK（含契约测试）
make lint           # golangci-lint run + admin-web vp lint + i18n key 检查
make fmt            # gofumpt/goimports + vp fmt
```

admin-web 单独使用：`pnpm -C admin-web dev | build | test | lint | typecheck`。t3code 的命令见其仓库内的 README / AGENTS.md。

---

## 9. 工作流程与代码审查

**推进方式**

- 工作按需求文档 §17.1 推进计划的阶段进行；优先级以需求文档为准（P0 / P1 / P2 / P3），实现后续阶段的功能前确认前置阶段已完成。
- 需求文档 §18.2 出现新的待决问题时，不要擅自决定，在 PR 或对话里提出来。

**简洁性与防御性代码（前后端通用）**

- 不为推测性或极低概率的并发、安全边界问题悄悄增加复杂度。确需扩展时，先说明具体失败场景、发生可能性及判断依据、实现与维护代价，取得用户同意后再做。已有明确需求、已授权范围内的必要修复及本文件规定的安全、并发、幂等要求照常执行，不因此重复请示。
- 未知数据在所属信任边界校验一次，再向内部传递已验证的类型；不重复检查已由 schema、构造函数或内部类型保证的格式、字段存在性与空值约束。HTTP 输入、插件返回值、模型生成的 JSON 都是独立的外部输入，类型断言不能代替校验。入口格式校验不替代领域规则校验、资源授权和 RLS 等各自职责内的检查（§3.1、§3.5–3.6）。
- 简单且只使用一次的逻辑优先写在调用处；有实际复用、需要封装复杂边界，或独立命名能显著改善可读性时再抽取函数。保持函数职责清晰，避免把直线逻辑拆成一串零碎辅助函数；仍遵守既有分层与适配层边界（§3.2），不把业务逻辑塞进 handler。
- 避免没有恢复、清理或错误转换意义的 `try/catch`，让错误沿既定路径传播；保留 Go 必需的 `err` 检查与错误包装、资源清理和事务回滚，不以减少代码为由忽略错误。
- 外部调用失败时，按已有的有界重试或降级策略处理；没有此类策略时明确返回失败，保留必要的错误上下文和可接管状态，并遵守敏感信息限制（§3.6–3.7）。禁止吞掉异常后用默认空值继续执行，或将未处理的失败标记为成功。

**提交与 PR**

- 分支命名 `feat/<scope>-<描述>`、`fix/<scope>-<描述>`；提交信息遵循 Conventional Commits：`feat(server): …`、`fix(admin-web): …`、`chore(deploy): …`。
- PR 保持小而单一；提交前必须通过 `make gen`（工作区无 diff）、`make lint`、`make test`。
- 涉及接口的改动：先改 `openapi.yaml`，PR 中附接口变更摘要。
- 涉及数据模型的改动：迁移与 sqlc 查询一起改；表结构以迁移 SQL 为准，需要文字说明的语义写在 `docs/runtime/spec-*.md`；实施前的初版设计见 `docs/design/plan-api-and-data-model.md`。

**代码审查清单**

- 租户表查询带 `tenant_id` 条件，RLS 策略齐全；项目资源做了项目授权；跨租户返回 `404`。
- 写操作和敏感读操作写了审计；日志与错误里没有密钥、令牌、会话内容。
- 新增错误码已登记在 `errs`，并有中英文文案；新增文案 key 中英齐全。
- 前端没有硬编码颜色与文案；列表有空 / 加载 / 错误三态。
- 迁移有 down，并且向前兼容一个版本。
- 运行时文档已同步更新（见 §10）。
- 接口变更已通过 `make gen` 更新三种 SDK；破坏性变更已在变更说明中标注。

**通用约定**

- 文件编码 UTF-8、换行 LF、文件末尾保留换行（由 `.editorconfig` 约束）。
- 代码标识符、日志、提交信息用英文；面向用户的文案走 i18n；代码注释与文档可以用中文。

---

## 10. 文档约定

完整规范见 [`docs/README.md`](docs/README.md)，这里只列必须遵守的要点：

- **少写文档**：接口、协议、表结构以 `openapi.yaml`、`proto/`、迁移 SQL 为准，不在 `docs/` 里重复。执行日志写在 PR 描述和提交信息里，不写成文档。一个主题只有一篇文档，直接修改，不新增"v2 / 补充"文件。
- **只分两类**：
  - `docs/design/` 是设计期文档（`prd-` 需求、`plan-` 方案、`research-` 调研、`decisions.md` 决策日志），允许领先于代码。
  - `docs/runtime/` 是运行时文档（`spec-` 契约语义、`arch-` 原理、`ops-` 运维、`guide-` 使用指南），必须和代码一致。
  - `docs/archive/` 只放少量需要追溯的旧方案。
- **三行抬头**：H1 下面写 `状态`、`最后核对`、`关联代码`。状态只能取 `草稿 / 进行中 / 有效 / 已完成 / 已废弃`。
- **同 PR 更新**：改动了 `runtime/` 文档描述的代码时，在同一个 PR 里更新对应文档和它的"最后核对"日期。
- **技术决策**：新增依赖、替换选型、改变分层时，在 `docs/design/decisions.md` 顶部追加一条 `D-xxx`。不要为每个决策单独建文件。
- **方案完成**：`plan-*` 实施完成后，把仍然有效的内容合并进 `runtime/`，然后删除方案文件（或者在确有追溯价值时移入 `archive/`）。
