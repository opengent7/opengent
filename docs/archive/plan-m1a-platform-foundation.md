# M1a 执行计划：平台基础

> 状态：已完成
> 最后核对：2026-10-12（提交 3cb808c）
> 关联代码：server/、deploy/、scripts/e2e-m1a.sh

**M1a 已于 2026-10-11 完成**：全部任务完成，`make e2e-m1a` 在 CI 中通过，真实 T3 Web 与模型的对话已在测试主机验收。本文只供追溯，不再维护。仍然有效的内容已迁移到运行时文档：

| 内容 | 现在的位置 |
| --- | --- |
| 组件、通信路径、隧道、实例容器、模型供应商、认证与数据；M1a 的范围边界（当前限制） | `docs/runtime/arch-platform.md` |
| Gateway 路由、两层鉴权、转发规则、Cookie 写请求的同源例外 | `docs/runtime/arch-gateway-auth.md` |
| 角色与权限、审计、凭据与日志、生产模式启动检查、负向验收（安全矩阵） | `docs/runtime/spec-access-control.md` |
| 实例状态机、生命周期操作、调度、配额 | `docs/runtime/spec-instance-state-machine.md` |
| 错误码 | `docs/runtime/spec-api-errors.md` |
| 本地开发、单机部署与端到端检查 | `docs/runtime/ops-local-dev.md`、`docs/runtime/ops-deploy-compose.md` |
| 技术决策的理由 | `docs/design/decisions.md`（D-013 至 D-023） |

本文把需求文档（`prd-opengent.md` v1.19）§17.1 中的 M1a 阶段拆成可执行的任务。需求与验收口径以 PRD 为准，工程约定以 `AGENTS.md` 为准；接口与数据模型的初版设计见 `plan-api-and-data-model.md`，执行层设计见 `plan-execution-runtime.md`；M0 结论见 `research-t3code-poc.md`。

## 〇、进度

| 任务 | 状态 | 提交 | 备注 |
| --- | --- | --- | --- |
| T3 | 已完成 | f572e3f | 改为私有镜像 `opengent7/t3code`（D-013），同步流程见 `docs/runtime/ops-t3code-sync.md` |
| T1 | 已完成 | 0dba609 | |
| A1 | 已完成 | 见 git log | River 推迟到 B5（首次需要异步任务时接入）；`:action` 路径对外保留冒号，生成代码与运行时统一改写为 `/_actions/` |
| A2 | 已完成 | 见 git log | 应用以 `opengent_app` 角色查询（超级用户会绕过 RLS）；审计日志靠撤销该角色的 UPDATE / DELETE 权限实现只追加 |
| A3 | 已完成 | 见 git log | Access Token 用 Ed25519（D-014）；新增 `PUT /me/password`、`/me/sessions`；首次启动生成的初始密码写入 `bootstrap.initial_password_file`（0600，已存在则拒绝覆盖，与创建账号同事务，写入失败即回滚），日志只记路径，首次登录强制修改；运行模式 `mode` 默认 `production`，此时缺少 `auth.signing_key`、或既无预置密码又无密码文件时拒绝启动，只有 `development` 允许临时签名密钥并在日志中输出初始密码；顺带建立 `audit.Recorder` |
| A4 | 已完成 | 见 git log | 认证、租户解析、审计三个中间件都从 openapi.yaml 读取规则（`security: []`、`X-OpenGent-Tenant` 头或 `{tenant}` 路径参数）；租户可用 ID 或 slug 指定；看不到的项目与跨租户一样返回 404；为验证授权提前提供了 `GET/PATCH /tenants/{tenant}`、`GET /projects`、`GET/PATCH /projects/{project}` |
| A9 | 已完成 | 见 git log | 成功由 service 在业务事务内记录，失败由中间件补记；成功的写操作没有审计时记错误日志，集成测试据此失败；审计动作名即 operationId |
| A5 | 已完成 | 见 git log | 已完成：`POST/GET /tenants`（同一事务内建租户、首个租户管理员、`default` 项目；邮箱未注册时新建账号并一次性返回初始密码，A7 / A8 就绪后可改为邀请邮件）、`:suspend` / `:resume`（同步返回 200，属于 PRD §15.1 登记的同步例外）、`PUT /tenants/{tenant}/plan`、`GET /plans`；生效配额 = 套餐默认值叠加租户覆盖，缺失的键表示不限。停用时实例转 `Stopped` 随 B5 完成 |
| B1 | 已完成 | 见 git log | 交付库而非可执行程序（D-015）：`proto/tunnel/v1`、`internal/pki`（内部 CA）、`internal/tunnel`（Hub、Agent、注册服务）；注册令牌的数据库实现在 B2，Hub 在 Gateway 中的部署在 C1。验收：Hub 重启后节点按退避自动重连（测试中约 1 秒），默认退避上限 30 秒，保证 2 分钟内恢复 |
| A7 | 已完成 | 见 git log | 已完成：项目创建（受套餐 `max_projects` 限制）/ 删除 / 归档 / 恢复、项目成员与项目管理员、租户成员目录、角色与停用（保留至少一个有效租户管理员）、邀请（已确认口径：已注册邮箱在邀请时直接加入，未注册邮箱获得 7 天一次性链接，接受时设置姓名与密码）。邀请邮件已随 A8 发送；归档、移出成员时实例转 Stopped，项目内有实例时不能删除（随 B5 完成） |
| B2 | 已完成 | 见 git log | 已完成：执行目标 CRUD（M1a 只接受 `docker`）、可见范围（租户共享 / 指定项目，机器列表与调度器共用 `ListTargetsForProjects`）、一次性注册令牌（24 小时）与安装命令（含 CA 指纹）、注册服务（控制面 gRPC，`tunnel.enroll_listen_addr`）、`NodeService`（节点连上隧道时记录能力，心跳记录用量；状态按心跳计算，宽限 2 分钟）、封锁 / 解除 / 排空、移除节点。Tunnel Hub 由 Gateway 承载（D-019）。验收：测试主机（Debian 13、Docker 26.1.5、cgroup v2、4C/6G）执行安装脚本 7 秒完成，17 秒后节点 Ready，能力上报正确。移除节点时断开在线会话需要控制面到 Hub 的通道，随 C1 / B5 |
| B3 | 已完成 | 见 git log | 已完成：`internal/provider/docker`（租户网络 `og-{tenant}`、icc=false；卷 home / workspace；容器 cap-drop ALL + SETUID/SETGID、no-new-privileges、只读根文件系统 + tmpfs、pids / CPU / 内存限制、运行时选择、unless-stopped；不发布端口、不使用 docker cp；规格摘要变化时重建容器保留卷）、`internal/nodeagent`（控制消息 → Provider，同一实例串行；连上隧道即全量对账；心跳上报运行实例与已分配资源；能力探测；状态目录保存身份与证书，证书轮换原子替换）、`opengent-node register / run`、`deploy/scripts/install-node.sh` / `uninstall-node.sh`（Docker ≥ 24、cgroup v2、磁盘、拒绝容器型 VPS）、Gateway 承载 Tunnel Hub（`tunnel.hub_listen_addr`）。端到端测试：平台经隧道下发 EnsureInstance 创建容器、数据流经隧道到达容器端口、Node Agent 重启后实例不受影响并对账。测试主机验收：安装、Ready、Node Agent 重启后实例不受影响均通过；心跳上报 Docker 数据目录所在磁盘容量，API 时间统一为 UTC。`/install/node.sh` 与二进制由 Gateway 对外提供（C1 完成） |
| B4 | 已完成 | 见 git log | `og-init`（root 只保留 SETUID / SETGID；以 og-runtime 启动 Runtime Agent、以 agent 启动 T3；init.sock 按对端 uid 只开放 start_runtime / issue_pairing / revoke_sessions / status；家目录写入与发信号以目标用户身份执行；过滤 T3 启动时打印的凭据）、`runtime-agent`（7443 mTLS 转发到回环 3773，7444 mTLS 控制 API：下发配置与密钥、代签配对凭据、吊销会话、就绪状态），D-020。容器集成测试按生产加固参数验证进程身份、T3 只监听回环、密钥不进进程参数与日志、配对凭据只经 og-init 以 agent 身份签发、agent 用户无法使用 init.sock、SIGTERM 正常退出。"上报 Ready"由控制面查询 `/v1/status` 实现，接入在 B5 |
| T2 | 已完成 | 见 git log | `runtime/Dockerfile`（T3 nightly、Codex、Claude Code、bubblewrap、libatomic1，tini → og-init）、`make runtime-image`、真实镜像冒烟测试（`OPENGENT_TEST_RUNTIME_IMAGE`）。测试主机验收：runc 下 5.1 秒、runsc（gVisor）下 5.96 秒就绪，就绪判定改为 HTTP 级探测（T3 首个请求约需 10 秒），首个请求返回 200；配对凭据 12 项成员权限；SIGTERM 退出码 0 |
| B5 | 已完成 | 见 git log | `agent_instances` 与 `operations`（RLS）、River（`InsertTx` 与业务同一事务，D-021）、`internal/lifecycle` 控制器（调度：项目可用机器 + Ready 且未封锁 / 排空的节点 + 剩余 CPU / 内存，优先原节点；EnsureInstance → 下发配置 → 等待就绪；停止；删除进入 24 小时宽限期，可撤销，到期或管理员立即删除时清除容器与卷）、状态 × 操作矩阵（domain，表驱动测试覆盖 19 个状态 × 17 个操作）、三级配额（租户 / 项目 / 成员）、Idempotency-Key、Gateway 的 NodeControlService（控制面经它下发指令、访问 Runtime Agent）。接口：`/instances`、`:start` / `:stop` / `:undelete` / `:retry`、`DELETE ?force=`、`/operations/{id}`、`/instance-classes`。停用租户、归档项目、移出成员、停用成员时实例转 Stopped；项目内有实例时不能删除。集成测试用模拟节点覆盖完整流程与失败重试，另有真实 Docker 节点 + Runtime 镜像的端到端测试 |
| B6 | 已完成 | 见 git log | 已完成：`/model-providers` CRUD（租户管理员；每种类型一条；Key 信封加密只写不读，D-022）；实例配置阶段下发解密后的供应商并写审计；Runtime Agent 适配层生成 Claude Code 环境变量、Codex `config.toml` 与 T3 `settings.json` 的模型列表（合并而非覆盖）。测试主机验收（2026-10-11，Debian 13 + Docker 26 + 真实 Runtime 镜像，控制面与 Gateway 在本机经反向隧道）：实例 6 秒内 Running；成员经 `:connect` 与一次性票据打开 `http://{id}.env.localhost` 上未改造的 T3 Web，配对兑换（同源 Cookie 写请求，D-023）与 WebSocket 均经 Gateway 成功；Codex（gpt-6-luna，OpenAI 兼容供应商）与 Claude Code（glm-5.3-flash，Anthropic 兼容供应商）各完成一轮对话；实例内 Key 只在 T3 进程环境变量中，家目录文件、进程参数、容器日志、平台日志中都没有 Key、票据、配对凭据 |
| C1 | 已完成 | 见 git log | `internal/gateway`：按 Host 区分平台域名与实例域名（`http.env_domain`）；`/api/v1/*` 反向代理到控制面（丢弃客户端的 X-Forwarded-*，由 Gateway 重新设置，控制面以 `http.trusted_proxies` 信任 Gateway）；`/install/node.sh`、`uninstall-node.sh` 与 `opengent-node-linux-{amd64,arm64}` 从 `http.install_dir` 白名单下载（B3 剩余项）；静态资源占位页或 `http.web_root`（单页应用回退）；平台域名安全头；访问日志不记录查询串。Gateway 同时承载 Tunnel Hub 与 NodeControlService |
| C2 | 已完成 | 见 git log | 已完成：`{instanceId}.{env_domain}` 路由（`http.env_domain`）、平台层鉴权（`X-OpenGent-Authorization`：会话有效、只有所有者能进入实例，管理员 404；所有者被停用 / 移出项目 403；租户停用）、按状态返回 `INSTANCE_WAKING`（503 + Retry-After）/ `INSTANCE_STOPPED` / `INSTANCE_UNAVAILABLE`、经隧道到 Runtime Agent 转发端口（Gateway 的平台组件证书 mTLS）、不改写路径与 Host、重设 X-Forwarded-*（Proto 为 `http.public_scheme`）、移除 `X-OpenGent-Authorization` / `og_ticket` / `og_gw`、WebSocket 透传（每实例 20 条上限）、CORS 预检（`http.allowed_origins`）、响应补 nosniff（M1a 中 T3 Web 由 Runtime 提供，不能对 HTML 加 sandbox）。真实 Docker 端到端测试经 Gateway 访问实例。真实 T3 Web 的配对与对话验收见 B6 |
| C3 | 已完成 | 见 git log | 已完成：`POST /instances/{id}:connect`（只有所有者；经 Runtime Agent 签发配对凭据，返回实例地址与 T3 配对链接；管理员 403）、`POST /instances/{id}/gateway-tickets`（60 秒、一次性、绑定实例与登录会话，入库只存哈希）、Gateway 的 `og_ticket`（只用于 WebSocket 升级与 `/_og/session`）、`og_gw`（host-only、HttpOnly、Secure、SameSite=None，HMAC 签名，绑定实例与会话，会话吊销立即失效，自动续期）、`/_og/session?return_to=`；只有 Cookie 的写请求只接受实例自身来源（D-023）；平台 Cookie 为 `__Host-og_refresh`。真实 T3 Web 的配对与对话验收见 B6；并行代码审查发现的 CORS / Cookie / 票据 / 超时问题已修复（TODO.md） |
| E1 | 已完成 | 见 git log | `deploy/docker/Dockerfile`（server / gateway / node 三个 distroless 镜像，非 root，数据目录属主预置）；`deploy/compose`：PostgreSQL、Mailpit、本地镜像仓库（Runtime 版本必须固定 digest）、控制面（首次启动生成平台 CA 与 0600 初始密码文件，`tunnel.ca_generate`）、Gateway（8080，Hub / 注册服务只发布到回环）、可选的同机 Node Agent（host 网络 + Docker 套接字，`make node-up`）；`make dev` / `deps` / `down` / `admin-password` / `runtime-image-push`；`.env.example` 给出签名密钥与主密钥的生成方法；实例地址 `http.env_port`。本机验证：`make dev` 后经 Gateway 访问 API 与安装脚本正常 |
| E2 | 已完成 | 见 git log | `ogctl`（`login`、`api`、`e2e-m1a prepare / verify`）与 `make e2e-m1a`（`scripts/e2e-m1a.sh`）：独立 Compose 项目启动平台 → 超级管理员首次登录改密并建两个租户 → 租户管理员建项目、邀请成员（从 Mailpit 取邀请链接，成员接受）、配置模型供应商、接入本机 Docker 机器（容器化 Node Agent）→ 超级管理员登记固定 digest 的 Runtime 版本（`deploy/e2e/runtime-test.Dockerfile`：真实 og-init / runtime-agent + T3 替身）→ 成员创建实例、`:connect`、一次性票据建立 `og_gw` 并经 Gateway 访问实例（平台凭据不进入 Runtime）→ 安全矩阵 10 项（管理员 / 超级管理员不能进入他人实例、跨租户 404、仅 Cookie 的跨源写请求被拒绝、票据不能重放、匿名访问、成员不能立即删除）→ 删除与清除。本机通过；CI 任务 `e2e-m1a` 每次推送都运行。真实 T3 与模型的对话已在测试主机验收（见 B6） |
| E3 | 已完成 | 见 git log | `docs/runtime/ops-local-dev.md`、`ops-deploy-compose.md`、`spec-instance-state-machine.md`、`spec-api-errors.md`；`make e2e-m1a` 按文档从零启动并通过 |
| B7 | 已完成 | 见 git log | `agent_definitions`（内置 Claude Code、Codex、OpenCode、Cursor CLI）、`agent_versions`（discovered → verified → published(stable/beta) → deprecated → blocked，P0 手动标记验证）、`runtime_versions`（镜像必须固定 digest，唯一默认版本，默认版本不能弃用 / 拉黑）；读取对所有登录用户开放，写操作仅超级管理员。`CatalogService.DefaultRuntime` 供 B5 创建实例时使用，"实例记录实际版本"随 B5 的实例表落地；制品拉取（`:fetch`）与租户通道指针在 M1b |
| A8 | 已完成 | 见 git log | 站内通知（`/me/notifications`、标记已读）+ SMTP 邮件（本地用 Mailpit），文案用 go-i18n（`internal/i18n`，zh-CN / en-US，测试检查两种语言键一致、每个错误码都有文案），错误 message 同时按 `Accept-Language` 本地化。邀请邮件在事务提交后同步发送，令牌只在内存中出现（D-016）；邀请响应带 `email_sent`。已注册用户被加入租户时收到邮件与站内通知 |
| A6 | 已完成 | 见 git log | 租户级 OIDC：`GET/PUT /tenants/{tenant}/sso`、`:test`，Client Secret 信封加密（`internal/secret`，主密钥 `secrets.master_key`，D-018）只写不读；`/auth/oidc/{tenant_slug}/authorize`（授权码 + PKCE S256、一次性 state / nonce、`return_to` 只接受站内路径）与 `/callback`（只信任 `email_verified`，组声明按映射顺序取角色、否则 `default_role`、否则拒绝；按邮箱关联或新建用户，每次登录同步角色但保留最后一个租户管理员）。用 Dex（mockCallback）跑通端到端登录与失败路径。桌面端 / 命令行的 SSO（回环地址或设备码）在 M3 客户端改造时提供 |

## 一、目标与完成标准

**目标**：认证、租户、项目、Docker 实例端到端跑通。

**完成标准**（PRD §17.1）：在 Docker Compose 环境中跑通"超级管理员建租户 → 租户管理员建项目、接入 Docker 机器、邀请成员 → 成员创建实例并通过 T3 Web 对话"。该流程以脚本形式固化为 `make e2e-m1a`，在 CI 中可重复执行。

**负向验收（安全矩阵）**：正向流程之外，`make e2e-m1a` 与集成测试还必须证明以下请求被拒绝，任何一项不通过都不算 M1a 完成：

| 场景 | 期望结果 |
| --- | --- |
| 跨租户读写项目、成员、实例、机器（含用 ID 猜测） | `404`，不泄露资源是否存在 |
| 同租户非项目成员访问项目资源；项目成员执行管理操作 | 不可见的资源 `404`，可见但无权限 `403` |
| 租户管理员 / 超级管理员对他人实例调用 `:connect`、经 Gateway 访问他人实例 | 拒绝（成员私有，Break-glass 为 P1） |
| Gateway 转发到实例的请求 | 已剥离 `X-OpenGent-Authorization`、`og_ticket`、`og_gw`；`og_ticket` 重放、跨实例使用被拒绝；状态变更请求仅凭 Cookie 被拒绝 |
| 所有写操作与敏感读操作 | 成功与失败都有审计记录；`audit_logs` 无法被应用角色修改或删除 |
| 日志、错误响应、审计参数 | 不出现密码、令牌、配对凭据、邀请令牌、初始密码（生产模式） |
| 生产模式缺少签名密钥或初始密码交付方式 | 拒绝启动 |

**前置**：M0 已完成（`research-t3code-poc.md`）。

## 二、M1a 的范围边界（2026-10-10 已确认）

M1a 完成标准中的端到端流程，用到了 PRD 排在后续阶段的能力。为了让 M1a 能独立完成，建议按下表处理：

| 流程中的环节 | PRD 中所在阶段 | M1a 的处理方式（建议） |
| --- | --- | --- |
| 超级管理员 / 租户管理员的操作界面 | Admin Web 在 M1b | M1a 通过平台 API 完成管理操作，提供 `ogctl` 命令行工具与脚本；Admin Web 在 M1b 建立 |
| 成员登录 T3 Web | T3 平台模式登录（C3）在 M3 | M1a 使用**未改造的** T3 Web：成员调用 `:connect` 取得配对凭据后，打开经 Gateway 的配对链接（M0 已验证可行） |
| 实例使用的模型 API Key | 密钥管理在 M1b | M1a 只做最小注入：租户级"模型供应商"一条记录（Base URL + Key，信封加密），实例启动时注入；完整的三作用域密钥在 M1b |
| Agent CLI 安装到实例 | Agent Package 分发（PRD §9.7）需要对象存储 | M1a 把 Codex、Claude Code 预装进 Runtime 镜像，Agent 目录只记录版本；Package 分发与对象存储在 M1b / M2 |
| 实例出站 | 出站白名单在 M1b | M1a 仅在本地开发/测试使用普通 bridge 网络；生产部署必须阻止该配置，切换到内部网络 + 出站代理后才可运行 |
| 空闲休眠 / 访问唤醒 | M1b | M1a 只做创建、启动、停止、删除（含宽限与撤销） |

## 三、任务清单

任务编号用于提交信息与 PR 标题（例如 `feat(server): A3 local account login`）。每项任务的完成标准都要求有对应的测试。

### T：准备

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| T1 | 代码生成与工具链：用 Go `tool` 指令固定 sqlc、goose、oapi-codegen、golangci-lint 版本；`make gen`、`make migrate`、`make lint` 可用 | CI 校验 `make gen` 后无 diff | — |
| T2 | Runtime 镜像：把 `poc/m0/runtime` 整理到 `runtime/`，包含 T3 nightly、Codex、Claude Code、bubblewrap、`libatomic1`；入口改为 `og-init` | 镜像可在 runc / runsc 下启动，T3 只监听回环 | B4 |
| T3 | T3 Code 私有镜像仓库：同步到 `opengent7/t3code`，以 submodule 引入并锁定 nightly 标签 | submodule 指向 `v0.0.46-nightly.20261010.2922` | — |

### A：控制面核心（`server/cmd/server`）

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| A1 | 基础框架：配置（koanf）、slog、pgxpool、goose 迁移、River、`errs` / `ids` / 分页、Gin 路由（含 `:action` 改写）、request id、OpenAPI strict server 接线、`/healthz` | `server` 启动后迁移自动执行，`/api/v1/healthz` 返回 200 | T1 |
| A2 | 数据模型 v1：tenants、plans、users、memberships、projects、project_members、auth_sessions、tenant_invitations、audit_logs、notifications；RLS 策略；`store.WithTx` / `WithTenant` / `WithPlatformScope` | RLS 测试：未设置 `app.tenant_id` 时读不到租户数据 | A1 |
| A3 | 认证：本地账号（Argon2id）、登录 / 刷新 / 登出、JWT + 不透明 Refresh Token、登录限流；首次启动创建超级管理员 | 集成测试覆盖登录、刷新轮换、吊销 | A2 |
| A4 | 授权：四种角色、`authz` 包、租户中间件（`X-OpenGent-Tenant`）、项目授权；跨租户返回 404 | 每个接口有成功 / 无权限 / 跨租户三类用例 | A3 |
| A5 | 租户与套餐：创建（同时指定首个租户管理员、自动创建 `default` 项目）、停用 / 恢复、默认套餐与配额覆盖 | 停用后成员无法访问租户、实例转 `Stopped` | A4 |
| A6 | 租户 OIDC：租户级 OIDC 配置、授权码 + PKCE 登录、组声明到角色映射 | 用测试 IdP（如 Dex）跑通登录 | A3、A5 |
| A7 | 项目与成员、邀请：项目 CRUD / 归档、项目成员与项目管理员、邮件邀请链接 | 被邀请人接受后进入租户与指定项目 | A5 |
| A8 | 通知：站内信 + SMTP 邮件（本地用 Mailpit），中英文模板 | 邀请邮件可在 Mailpit 中收到 | A2 |
| A9 | 审计：`audit.Record`、写操作中间件、`audit_logs` 只追加（撤销 UPDATE / DELETE 权限） | 审计记录包含主体类型、租户、动作、结果 | A2 |

### B：执行层

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| B1 | 隧道协议：`proto/` 定义（Hello、Heartbeat、InstanceStatus、EnsureInstance、OpenStream 等）、平台内部 CA、注册令牌换取 mTLS 证书、多路复用（gRPC 双向流） | Node Agent 断线后指数退避重连，2 分钟内恢复；平台模式启动日志不含 Token / Pairing URL | A1 |
| B2 | 执行目标与节点 API：Docker 目标 CRUD、注册令牌与安装命令、节点心跳与能力上报（部署形态、运行时列表）、可见范围（租户共享 / 指定项目）、封锁 / 排空 | 安装脚本在测试主机上 10 分钟内完成接入 | B1、A4 |
| B3 | Node Agent（Docker 模式）：注册、心跳、对账（按容器标签）、EnsureInstance / Start / Stop / Delete、卷与网络管理；不使用 `docker cp` | Node Agent 重启后实例不受影响并自动对账 | B1 |
| B4 | 实例内进程：`og-init`（以对应用户启动进程、`init.sock` 代签配对凭据）、`runtime-agent`（mTLS 转发端口、GetDesiredConfig、写 T3 `settings.json`、注入模型 Key、ReportReady） | 实例启动后上报 Ready；配对凭据只经 `og-init` 签发 | B1 |
| B5 | 调度与生命周期：调度器（项目可用机器 + 容量）、`operations` 表与 River 任务、实例状态机（domain 层，覆盖 PRD §5.2.1 矩阵）、创建 / 启动 / 停止 / 删除（宽限期与撤销） | 状态机表驱动测试覆盖全部合法 / 非法组合 | A4、B2、B3 |
| B6 | 最小模型供应商：租户级一条记录（类型、Base URL、Key 信封加密、可用模型），实例启动时由 Runtime Agent 写入环境变量与 T3 模型列表 | 实例中 Codex / Claude Code 能使用该供应商对话 | A2、B4 |
| B7 | Agent 目录与 Runtime 版本：Agent 定义预设、版本记录、Runtime 版本（镜像 digest）、实例记录实际版本 | 创建实例时选择默认 Runtime 版本 | A2 |

### C：Gateway（`server/cmd/gateway`）

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| C1 | 平台入口：`/api/v1` 反向代理到控制面、静态资源占位、Tunnel Hub 接入 | 经 Gateway 调用平台 API 正常 | A1、B1 |
| C2 | 实例代理：`{instanceId}.{env_domain}` 路由、经隧道 OpenStream 到实例转发端口、WebSocket 透传、转发前剥离 `X-OpenGent-Authorization`、`og_ticket`、`og_gw`、CORS（含桌面端自定义协议来源） | T3 Web 经 Gateway 完成配对与对话，Runtime 看不到平台凭据 | C1、B4 |
| C3 | 两层鉴权：`X-OpenGent-Authorization`、`og_ticket`（60 秒一次性）、`og_gw`（host-only、绑定实例）、平台 Cookie `__Host-` 前缀；`:connect` 与 `gateway-tickets` 接口 | 跨实例访问返回 403 / 404；状态变更请求仅凭 Cookie 被拒绝 | C2、A4、B4 |

### E：部署与测试

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| E1 | Compose 部署：server、gateway、postgres、mailpit；同机 Docker 目标（本机安装 Node Agent）；首次启动把超级管理员初始密码写入 0600 文件（Compose 中挂载到数据卷），首次登录强制改密；`.env.example` 给出 `OPENGENT_AUTH__SIGNING_KEY` 的生成方法 | `make dev` 后 10 分钟内可创建第一个可对话实例 | A–C |
| E2 | `ogctl` 命令行与 `make e2e-m1a`：按完成标准脚本化执行端到端流程 | CI 中端到端流程通过 | E1 |
| E3 | 运行时文档：`docs/runtime/ops-local-dev.md`、`ops-deploy-compose.md`，以及 `spec-instance-state-machine.md`、`spec-api-errors.md` | 按文档可从零搭起本地环境 | E1 |

## 四、推进顺序

```text
第 1 步（主干）：T1 → A1 → A2 → A3 → A4，同时做 A9
第 2 步（三条线并行）：
  ├─ 租户线：A5 → A6、A7 → A8
  ├─ 执行线：B1 → B2、B3 → B4（含 T2）
  └─ 目录线：B7
第 3 步（汇合）：B5、B6、C1 → C2 → C3
第 4 步（收尾）：E1 → E2、E3
```

每一步结束时更新本文档中各任务的状态。全部任务完成且 `make e2e-m1a` 通过后，M1a 完成，本文按 `docs/README.md` 的流转规则处理：有效内容沉淀到 `docs/runtime/`，本文删除或归档。

## 五、风险

| 风险 | 应对 |
| --- | --- |
| 隧道（B1）实现复杂度高，阻塞 B、C 两条线 | 先用 gRPC 双向流 + 单路数据流做最小实现，多路复用与优先级在 M2 完善；B3 / C2 可以先对接本地直连的模拟实现 |
| T3 nightly 上游变化导致 Runtime 镜像不稳定 | 镜像锁定 nightly 版本号；升级上游作为独立任务 |
| 测试主机资源有限（4 核 6G） | 端到端测试只起一个实例；性能测试放到 M2 |

## 六、已确认事项（2026-10-10）

1. 第二节"M1a 的范围边界"中的 6 条处理方式全部采用。
2. 现在就把 `pingdotgg/t3code` 同步到私有镜像 `opengent7/t3code`，以 submodule 引入（任务 T3）。
3. 开发分支推送到 GitHub。
