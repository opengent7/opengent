# 访问控制、审计与安全矩阵

> 状态：有效
> 最后核对：2026-12-15（收口 AUTH-01 登录反枚举与 `(IP, 邮箱)` 锁定、AUTH-02 全公开认证接口限流与 OIDC 回调匿名审计防刷写）
> 关联代码：`server/internal/authz/`、`server/internal/audit/`、`server/internal/gateway/`、`server/internal/http/`、`server/internal/service/`、`server/internal/ratelimit/`、`admin-web/src/features/access/`

需求来源为 PRD §3.2、§6.7、§6.8；安全红线见仓库根目录 `AGENTS.md`「Non-Enforceable Security & Isolation Red Lines」，可配置治理开关边界见 [spec-opt-in-switches.md](spec-opt-in-switches.md)。Gateway 上的实例访问鉴权见 [arch-gateway-auth.md](arch-gateway-auth.md)。

## 角色

| 角色 | 范围 | 来源 |
| --- | --- | --- |
| 超级管理员 | 全平台；在任一租户中按租户管理员处理 | `users.is_super_admin` |
| 租户管理员 | 当前租户的全部项目、成员、机器、模型供应商、SSO | `memberships.role = tenant_admin` |
| 成员 / 审计员 | 当前租户；只能看到自己所属的项目 | `memberships.role = member / auditor`（审计员另可查看审计日志） |
| 项目管理员 / 项目成员 | 指定项目 | `project_members.role` |

## 判定规则

- 不是租户成员（且不是超级管理员）、看不到的项目或实例：`404 NOT_FOUND`，不泄露资源是否存在。跨租户访问（包括用 ID 猜测）一律如此。
- 能看到资源但角色不足：`403 PERMISSION_DENIED`。维护接口与读取接口按同一可见范围判断：例如租户公用 Skill / MCP 对看不到它的成员（不在下发它的任何项目中）读取与修改都是 `404`，能看到但不能维护时修改为 `403`。
- 全接口授权矩阵 `server/test/authz_matrix_integration_test.go` 从 `openapi.yaml` 枚举全部接口，逐一验证未认证 `401`、其他租户 `404`（带着本租户资源 ID 的响应与随机 ID 完全一致，响应中不出现其他租户的资源 ID 与密钥明文）、平台接口对租户管理员 `403`、同租户低权限 `403` / `404`、只读 Token 对写接口 `403`，以及管理员与 Token 不能进入他人实例。新增接口自动纳入。
- 租户级出站规则对不能管理它的成员：默认删除为 `403`（同租户内权限不足），按项目列出时包含租户级规则；租户安全策略 `hide_tenant_egress_rules`（默认关闭）开启后删除为 `404`（与不存在的规则响应一致），按项目列出时不含租户级规则；同时提交申请不再返回 `409 covered`，申请列表与到期提醒不带租户级规则的 ID。
- 机器详情与列表的 `project_ids`：租户管理员（能查看全部机器）看到全部指定项目，其他调用者只看到其中自己所属的项目。`GET /lifecycle-policies:effective?project_id=&target_id=` 要求机器对该项目可见（与调度器、机器列表同一个可见范围查询 `ListVisibleTargets`），否则 `404`（与不存在的机器相同）。审计员没有查看全部机器的权限，开关开启且不属于任何项目时看不到机器。
- 平台级资源（套餐、租户列表、系统设置、跨租户的项目 / 用户 / 审计列表、Agent 目录与 Runtime 版本的写操作）只允许超级管理员；它们的存在不是秘密，非超级管理员返回 403。
- 租户内资源一律用请求头 `X-OpenGent-Tenant`（ID 或 slug）指定租户，租户管理接口用路径参数；租户 ID 只取自已校验的上下文，不取自请求体。
- 数据库层兜底：租户表启用 RLS（FORCE），应用以 `opengent_app` 角色查询并在事务内设置作用域；未设置作用域时读不到租户数据。

### 租户级动作

| 动作 | 租户管理员 | 成员 / 审计员 |
| --- | --- | --- |
| 读取租户、成员目录 | ✓ | ✓ |
| 修改租户、管理成员与邀请、管理 SSO、管理机器与节点、管理模型供应商、维护租户级密钥、维护租户公用 Skill / MCP 与 Agent 插件（含确认发布、拉黑）、查看与修改租户的 Agent 启用与固定版本（`/tenant-agents`，表 `tenant_agents` 带 RLS）、维护模型网关的供应商配置 / 外部连接 / 账户 / 模型目录（`/model-gateway/providers…`，`model_gateway.manage`）与路由组（`/model-route-groups…`，`model_route_group.manage`；项目管理员只读已发布路由组待确认，暂为 403） | ✓ | 403 |
| 维护自己的成员级密钥（只有本人可见，租户管理员也是 404） | ✓ | ✓ |
| 看到全部项目 / 全部机器 / 全部实例 | ✓ | 只看到所属项目与可用的机器、自己的实例（项目管理员还能看到所管理项目的实例）。可用的机器 = 全租户可见 + 指定给所属项目，不属于任何项目的成员也能看到全租户可见的机器；租户安全策略 `targets_require_project_membership`（默认关闭）开启后，他们的机器列表为空，机器详情与节点 `404` |
| 新建项目 | ✓ | 403 |
| 查看审计日志（`GET /audit-logs`） | ✓ | 成员 403，审计员 ✓ |
| 停用 / 恢复租户、修改套餐 | 仅超级管理员 | 403 |

### 项目级动作

| 动作 | 项目管理员 | 项目成员 | 非项目成员（租户成员） |
| --- | --- | --- | --- |
| 读取项目、在项目中创建实例 | ✓ | ✓ | 404 |
| 修改项目、管理项目成员、维护项目级密钥、维护项目自用 Skill / MCP 与本项目的下发方式 | ✓ | 403 | 404 |
| 归档 / 恢复 / 删除项目 | 403（仅租户管理员） | 403 | 404 |

项目列表与项目详情返回 `my_role`（调用者在该项目中的角色，不是项目成员时缺省）。Admin Web 据此决定项目管理员可见的项目（需求文档 §10.1）；`/me` 不返回项目角色，因为 `project_members` 的 RLS 只在租户作用域内可读。

Admin Web 的菜单与按钮显隐集中在 `admin-web/src/features/access/permissions.ts`（只影响界面，鉴权以本文为准）：
- **租户管理员 / 以租户视图进入的超级管理员**：看到租户区全部模块；超级管理员进入自己不是租户管理员的租户时调用 `enterTenantView`（同一浏览器会话每个租户一次），顶栏常驻提示。
- **项目管理员**：看到所管理项目的「项目（`projects.view` / `project.manage`）」、「自定义镜像（`custom_images.view` / `custom_image.manage`，限项目范围）」与「资源与模型用量（`usage.view` / `resource_usage.view`，限所管理项目）」。
- **审计员 (`auditor`)**：看到「审计日志（`audit.view`）」、「模型用量只读（`usage.view`）」与「模型网关策略只读（`model_gateway_policy.read`）」。
- **普通项目成员**：无租户管理模块权限，看到「无管理权限」引导页。

### 实例

| 动作 | 所有者（仍是项目成员） | 项目管理员 / 租户管理员 | 其他人 |
| --- | --- | --- | --- |
| 查看、生命周期操作（启动、停止、删除、撤销删除、重试） | ✓ | ✓ | 404 |
| 立即删除（`?force=true`）、`unavailable` 时删除 | 403 | ✓ | 404 |
| `:connect`、签发 Gateway 票据 | ✓ | 403 | 404 |
| 查看与设置绑定的密钥（`/instances/{id}/secret-bindings`）、Skill / MCP / 插件开关（`/instances/{id}/capabilities`） | ✓ | 403 | 404 |
| 经 Gateway 进入实例 | ✓ | 404 | 404 |

**成员私有**：管理员可以管理他人实例的生命周期与资源，但不能进入他人实例、读取会话或 Workspace，除非经过受控访问（见下文）。所有者被移出项目或停用后，自己也不能再操作该实例（管理员可以），其实例转为 `stopped`。

**端口预览（`{port}-{instanceId}.{preview_domain}`）**：仅实例所有者可访问（受控访问与只读分享持有人返回 `404`）。凭 `og_pv` Cookie 访问时，由于不同实例与端口的预览子域同属一个站点，`SameSite=Lax` 不能阻断跨子域请求：
- **跨源状态变更 HTTP 请求**（非 `GET` / `HEAD` / `OPTIONS`）：根据 `Sec-Fetch-Site` 与 `Origin` 校验同源（主机与端口一致），跨源请求直接返回 `403 PERMISSION_DENIED`。
- **WebSocket 握手**：凭 `og_pv` 发起的升级同样要求同源并校验实例归属与登录会话，跨源升级返回 `403 PERMISSION_DENIED`。
- **已建立的预览 WebSocket**：Gateway 每 30 秒重新校验平台登录会话与实例所有权；登出、移出项目、实例转移或停用后立即取消请求上下文并关闭上下游连接。

## 邮箱域名与租户 SSO（M5 T3）

租户管理员通过 DNS TXT 证明邮箱域名所有权，管理权限复用 `SSOManage`。未验证域名不能开启登录策略；同一域名可以有多个待验证声明，但只能由一个租户验证成功。域名按完整名称匹配，不把子域名自动视为已验证。

公开登录路由按邮箱域名返回启用中的租户 SSO 入口，按客户端 IP 限流。开启 `require_sso` 需租户 SSO 已启用；密码登录在锁定检查之前返回 `SSO_REQUIRED` 和 `tenant_slug`（对不存在邮箱与已锁定账号一致，超级管理员豁免）。SSO 被禁用或租户不再有效时，不提供公开登录路由；已经生效的强制 SSO 标志仍阻止密码登录，需管理员显式关闭或删除域名。

开启 `auto_join` 后，仅当本租户已验证该邮箱域名、IdP 邮箱声明有效且平台中没有该邮箱账号时，首次 SSO 登录可以直接创建账号、绑定身份并同步成员关系，无需验证邮件。已有平台账号仍须独立邮件确认，租户控制的 IdP 不能凭邮箱声明接管已有账号。自动加入的身份、成员关系、会话和 `autoJoinTenantDomain` 审计在同一事务内提交。

## 个人 API Token

- 成员在 `/me/api-tokens` 创建个人 Token（`ogt_` 前缀），明文只在创建响应中出现一次；平台只保存哈希，列表只返回前缀与末 4 位。
- 个人 Token 与服务账号 Key 的创建响应不进入幂等缓存，已有缓存也不会被重放。重复请求会重新执行并生成新凭据，客户端不得自动重试这些创建接口。
- scope 只有 `read`、`write` 两种：只有 `read` 时写操作返回 `403`。权限不超过本人角色，判定规则与登录会话相同。
- 过期时间必填，范围 1–365 天；每人最多 50 个有效 Token。过期、吊销或用户停用后返回 `401`；用户修改密码时同时吊销本账号全部有效个人 API Token。
- Token 不能管理或查看本人 Token 与会话，也不能改密码、登出、签发桌面端授权、变更租户成员角色、配置租户 SSO/安全策略或修改平台全局设置/套餐/创建删除租户（`sessionOnlyOperations`），这些操作必须使用登录会话。
- Token 访问实例的边界（仅一处显式例外）：
  - **常规交互与会话入口一律拒绝**：Gateway 普通实例入口只接受登录会话的 Access Token / `og_gw`；`:connect`、`:mcp-connection`、`:open-ide`、签发 Gateway 票据（`/gateway-tickets`）、端口预览（`/previews`）与 `/api/opengent/mcp-client-session` 兑换都只接受登录会话，以个人 API Token 调用返回 `403`（在 Gateway `/api/opengent/mcp-client-session` 返回 `401`）。
  - **外部 MCP 端点例外（`/{instance}` 域名下 `/mcp`）**：当租户开启 `allow_mcp_endpoint=true` 且 Runtime 支持 `mcp_assertion` 时，实例所有者可使用具备 `write` scope 的个人 API Token（`ogt_`）调用本实例的 `/mcp` JSON-RPC 端点（禁止 WebSocket 升级，禁止受控访问/只读分享持有人，禁止服务账号 Key，禁止只读 Token）。
- 经 Token 执行的操作，审计参数中带 `api_token_id`；`last_used_at` 最多每分钟更新一次。

## 服务账号

- 租户管理员在 `/service-accounts` 管理服务账号（D-066）。创建、修改与 Key 的生成、轮换、吊销都必须使用登录会话；查看可以使用 Token。
- 角色取 `tenant_admin`、`project_admin`、`project_member` 之一；项目角色必须限定项目，`tenant_admin` 不能限定项目。scope 与个人 Token 相同（`read` / `write`）。修改角色、项目与 scope 对已有 Key 立即生效。
- 权限修改与 Key 创建按服务账号行锁串行执行：并发生成的 Key 要么被本次 scope 修改覆盖，要么读取修改后的 scope；只改名称等其他字段的请求也不会恢复旧权限。
- API Key 前缀 `ogsa_`，只在创建响应中出现一次，过期时间必填（1–365 天）。每个服务账号最多 10 个有效 Key，每个租户最多 100 个服务账号。轮换时旧 Key 在重叠期（默认 24 小时，0–168）后失效。停用服务账号后其 Key 立即失效（`403 ACCOUNT_DISABLED`），恢复后未过期的 Key 重新可用。
- 服务账号不能进入实例（`:connect` 返回 `403`，Gateway 不接受 Key）。以服务账号创建实例时必须给出 `owner_id`：须是本人就能在该项目中创建实例的有效成员，配额按归属成员计算，不能绑定该成员的个人密钥。用户创建实例时 `owner_id` 只能省略或填本人。
- 审计主体为 `service_account`，`actor_id` 是服务账号 ID，参数带 `api_token_id`。
- 每个服务账号按 `auth.service_account_rate_limit`（默认每分钟 600 次）单独限流，超过后返回 `429 RATE_LIMITED` 与 `Retry-After`。多副本时各副本独立计数。
- 服务账号不出现在成员列表、项目成员列表与平台用户列表中，不计入"至少保留一个租户管理员"，也不能通过成员接口修改。
- 服务账号不能通过成员邀请加入租户；接受旧邀请时也会检查账号类型。服务账号请求只能进入其创建时的所属租户，即使旧版本已留下其他租户的错误成员关系，跨租户请求仍返回 `404`。

## 受控访问（Break-glass）

- **谁能申请：** 租户管理员，或实例所在项目的项目管理员；所有者本人不需要。
- **申请内容：** 原因（10–500 字）与时长（15–240 分钟，默认 60），可选只读查看文件。同一申请人对同一实例同时只能有一个待审批或生效中的授权。
- **审批方式：** 租户安全策略 `break_glass_approval`。
  - `notify`（默认）：立即生效，通知所有者。
  - `owner_approval`：所有者在 30 分钟内批准后生效，超时自动拒绝。
  - 修改审批方式时，通知租户全体成员（站内信与邮件）。
- **使用：** 只有申请人能用授权。`:connect` 签发只读配对凭据，Gateway 按授权放行。
- **结束：** 所有者、申请人或租户管理员可以随时吊销。到期或吊销后 Gateway 立即拒绝，实例内的受控访问会话随后被吊销（每分钟检查一次）。
- **通知：** 所有者在申请（或待审批）时收到通知；申请人在批准、拒绝、吊销、到期与审批超时时收到通知。
- **限制：** 服务账号与 API Token 都不能申请、审批或使用受控访问，这些操作只能以登录会话进行。所有操作都写审计。

## 只读分享（M6 S1）

- **发起：** 只有实例所有者能把实例只读分享给同项目的有效成员（`POST /instances/{id}/shares`）。时长 15 分钟–7 天（默认 1 天），备注可选，立即生效，被分享人收到站内信与邮件。
  - 不能分享给自己、服务账号或不在该项目中的成员；
  - 同一成员对同一实例同时只能有一个生效中的授权（包括受控访问）。
- **使用：** 被分享人用 `:connect` 进入，权限与受控访问相同（`orchestration:read`，可选 `filesystem:read`），会话标签为 `opengent-share-<授权 ID>`。Gateway 每次请求都校验分享仍生效且被分享人仍是该项目成员，离开项目后立即拒绝。
- **结束：** 所有者、被分享人或租户管理员可以收回；到期或收回后的处理与受控访问相同。
- **限制：** 管理员不能代所有者创建分享，进入他人实例仍只走受控访问。分享以 `kind=share` 记录在受控访问的授权中，审计动作为 `createInstanceShare`。

## 平台资源池（M6 R）

- **归属：** 资源池机器记在保留的系统租户 `platform-pool`（`ids.PoolTenant`，迁移中的 `app_pool_tenant()`）名下。系统租户没有成员与项目，不出现在租户列表中；只有超级管理员能进入，并且只开放机器与节点接口（`internal/http/scope.go` 的白名单），其他接口返回 404。
- **分配：** 超级管理员用 `/pool-grants` 把资源池机器分配给租户或套餐。租户可用的资源池机器 = 直接分配给它的 + 分配给其当前套餐的；它们加入 `ListVisibleTargets`（项目可用机器与调度器共用），对租户内全部项目可用。
- **可见性：** 使用资源池的租户只看到资源池标记（`pool=true`）、名称与状态，看不到节点、标签与其他租户的实例；不能修改或删除。
- **RLS：** `execution_targets` 与 `target_nodes` 增加只读策略，放行"分配给当前租户、或当前租户仍有实例在上面"的资源池行（`app_pool_target_readable`）。`target_nodes` 的 `FOR UPDATE` 策略只为 `FOR SHARE` 行锁，`WITH CHECK (false)` 拒绝任何写入。写操作仍只在资源池租户或平台作用域。
- **跨租户容量：** 调度器在使用者租户的作用域内，经 `app_pool_node_claimed`（保留 `app_pool_node_allocated` 兼容滚动升级中的上一版本副本）汇总资源池节点上全部租户已取得容量的实例资源（函数内临时打开平台作用域，只返回汇总数字，排除仍在 `schedule` 阶段等待容量的操作），并对资源池目标加事务级咨询锁，避免并发超卖（D-072）。
- **节点上报：** 资源池节点承载多个租户的实例，状态与对账按节点上实例所属的租户逐个处理；资源池租户中排空、移除节点在平台作用域执行，能看到使用者租户的实例。防火墙失效通知发给超级管理员。
- **隔离：** 调度到资源池时实际沙箱等级至少 gVisor（Kata 保持 Kata）；资源池目标只能是 Agent 模式的 Docker 或 K8s，最低沙箱等级不能低于 gVisor。资源池中的自定义镜像构建机（`role=builder`）同样独立强制沙箱隔离（不受部署级 `require_sandboxed_builders` 关闭影响）。资源池实例的模型凭据只允许代换，租户策略中的"直接注入"不生效。
- **顺序：** 调度先用租户自有的机器，没有容量时用资源池，再不够时用沙箱平台。撤销分配后已有实例继续运行，但休眠后不能再唤醒到这台机器。

## 审计

- 每个成功的写操作在业务事务内写一条审计，动作名为 OpenAPI 的 `operationId`；失败由中间件补记（`result = failure`；`/me` 下针对当前用户的写接口自动以操作者用户 ID 作为 `resource_id`）。成功的写操作没有审计时记错误日志，集成测试据此失败。
- 公开或高频认证边界的防刷写规则：
  - 账号密码登录（`POST /auth/login`）采用三层防护（来源 IP 限流、`(IP, 归一化邮箱)` 失败锁定与全局归一化邮箱失败上限），不存在邮箱、密码错误及锁定期间均走等时长 Argon2id（`VerifyDummy`）并统一返回 `401 INVALID_CREDENTIALS`，不暴露 `ACCOUNT_LOCKED` 或 `Retry-After`，消除账号枚举与单 IP 定向锁定 DoS；
  - 公开的查看邀请（`POST /invitations:preview`）与接受邀请（`POST /invitations:accept`）均先按来源 IP 限流（预览另按令牌失败次数限流），接受邀请在校验邀请令牌有效且需要新建本地账号后才执行 Argon2id 哈希，无效令牌的匿名失败不写审计；
  - 公开 OIDC 回调（`GET /auth/oidc/{tenant_slug}/callback`）、两段完成（`POST /auth/oidc:complete`）、邮箱验证（`POST /auth/oidc:verification-info` / `POST /auth/oidc:verify`）、注册验证（`POST /auth/signup:verify`）、远程 MCP OAuth 回调（`GET /mcp-oauth/callback`）、登出（`POST /auth/logout`）与镜像仓库令牌签发（`GET /registry/token`，含每 IP 总限流与每 IP / 每凭据鉴权失败限流）均实施限流并返回 `429 RATE_LIMITED` + `Retry-After`；其中 OIDC 回调与完成接口仅对命中真实服务端 state / 待完成记录的可归属失败写入审计，未命中 state 的匿名失败不写 `audit_logs`；
  - 桌面端原生令牌兑换（`POST /auth/native/token`）只对可归属的已知授权码记录成功或失败审计，未知授权码、格式错误与限流拒绝不写审计；
  - 修改密码（`PUT /me/password`）先检查账号锁定并按用户 ID 限流（沿用 `auth.login_rate_limit`），当前密码错误计入数据库锁定计数并记录审计，锁定期间返回 `403 ACCOUNT_LOCKED`，而 `ACCOUNT_LOCKED` 与 `RATE_LIMITED` 短路拒绝（含幂等重放）不再重复写入失败审计；
  - 多副本控制面与 Gateway 可经 `cache.driver=redis` 共用 Redis / Valkey 原子限流窗口（瞬断自动降级为本地内存窗口）。
- 敏感读与系统动作也写审计：`:connect`（只记配对 ID）、实例启动时使用模型供应商 Key（`useModelProviderKeys`）与绑定的密钥（`useInstanceSecrets`，含因不再可用而跳过的密钥）、宽限期到期清除实例（`purgeInstance`，主体为系统）、Idempotency-Key 重放。
- `audit_logs` 只追加：迁移撤销了应用角色的 UPDATE / DELETE 权限。
- 查询：`GET /audit-logs` 返回当前租户的记录（时间范围、操作者、动作、资源类型 / ID、结果筛选，按时间倒序游标分页）；`GET /platform/audit-logs` 只允许超级管理员，可按租户筛选，不属于任何租户的记录（如登录失败）只在这里可见。超级管理员的查询本身写审计：以租户视图查询记为 `listAuditLogs`，跨租户查询记为 `listPlatformAuditLogs`（筛选了租户时记在该租户下，该租户管理员可见）；即使同时是该租户的管理员，审计角色仍为 `super_admin`，查询仍被记录。普通租户管理员与审计员的查询不写审计。

## 凭据与日志

- 日志、错误响应、审计参数、队列参数中不得出现：密码、Access / Refresh Token、配对凭据、邀请令牌、Gateway 票据、`og_gw`、模型供应商 Key、密钥的值、生产模式下的初始密码。Gateway 访问日志不记录查询串。
- 密钥类配置（三作用域密钥、模型供应商引用的 `api_key` 密钥、模型网关的账户与外部连接凭据、SSO Client Secret）用主密钥信封加密，只写不读，接口只返回末 4 位。模型网关凭据是 `secrets.purpose` 为 `upstream_credential` / `backend_inference` / `backend_management` 的租户级 `api_key` 密钥，只经模型网关接口维护：`/secrets` 看不到（单条读取、修改、删除均 404），模型供应商的 `secret_id`、实例绑定、Skill / MCP / 插件都不能引用；推理与管理凭据分开保存。实例密钥只由所有者绑定，项目级与成员级密钥只注入有权的实例（D-032）。
- 实例内：Key 只进入 T3 进程环境变量，不写入家目录文件、进程参数与容器日志；平台自身凭据（Runtime Agent 证书）只有 og-runtime 用户可读。

## 生产模式启动检查

`mode=production`（默认）时，以下情况拒绝启动：缺少 `auth.signing_key`；既没有预置超级管理员密码，也没有初始密码文件；控制面或 Gateway 的 `database.app_role` 为空（防止以迁移所用的表所有者连接绕过 PostgreSQL RLS）；启用自定义镜像构建（`image_build.enabled=true`）但同时关闭了 `image_build.require_sandboxed_builders` 且未显式开启单租户自建开关 `image_build.allow_tenant_builders`（注意该配置项本身不自动校验库内租户数量）；Gateway 启用实例代理但缺少签名密钥或平台 CA。development 模式才允许临时签名密钥并在日志中输出初始密码。

## 安全矩阵

M1a 的负向验收。每一项都有自动化测试，任何一项失败都视为阻塞问题：

| 场景 | 期望 | 验证 |
| --- | --- | --- |
| 跨租户读写项目、成员、实例、机器、模型供应商（含用 ID 猜测） | 404 | `server/test/authz_integration_test.go` 等各接口的跨租户用例；`make e2e-m1a` |
| 跨租户读写模型网关的连接、账户、模型目录、路由组与发布版本；引用其他租户的连接作为路由组成员 | 404 / `INVALID_ARGUMENT`；六张表 FORCE RLS | `model_gateway_integration_test.go`、`store` 集成测试 `TestModelGatewayMigration` |
| 同租户非项目成员访问项目资源；项目成员执行管理操作 | 404 / 403 | `authz` 单元测试矩阵；`project_member_integration_test.go` |
| 租户管理员 / 超级管理员对他人实例 `:connect`、经 Gateway 进入他人实例 | 403 / 404 | `gateway_auth_integration_test.go`、`instance_proxy_integration_test.go`；`make e2e-m1a` |
| 转发到实例的请求不含 `X-OpenGent-Authorization`、`og_ticket`、`og_gw` | Runtime 看不到平台凭据 | `instance_proxy_integration_test.go`；`make e2e-m1a`（T3 替身回报） |
| `og_ticket` 重放、用于其他实例 | 401 | `gateway_auth_integration_test.go`；`make e2e-m1a` |
| 只有 Cookie 的状态变更请求来自其他来源 | 403 | `gateway_auth_integration_test.go`；`make e2e-m1a` |
| 会话吊销后 `og_gw` 失效 | 401 | `gateway_auth_integration_test.go` |
| 所有写操作有审计；`audit_logs` 不能被应用角色修改或删除 | — | 集成测试的审计日志检查；`store` 集成测试 |
| 日志、错误、审计参数中不出现凭据 | — | `auth_integration_test.go`、`model_provider_integration_test.go`、`model_gateway_integration_test.go`、`secret_integration_test.go`、`runtime_container_integration_test.go` |
| 生产模式缺少签名密钥或初始密码交付方式 | 拒绝启动 | `internal/config` 与 `internal/app` 测试 |

M1b 新增的负向验收（`docs/archive/plan-m1b-governance.md` 第一节）：

| 场景 | 期望 | 验证 |
| --- | --- | --- |
| 实例直连外网 IP、访问白名单外域名、伪造 SNI / Host | 失败，并出现在拦截记录中 | `server/internal/egress` 测试；`make e2e-m1b` |
| 访问或放行云元数据地址 | 任何规则下都失败；规则与申请不受理 | `domain` 出站规则测试、`egress_integration_test.go`；`make e2e-m1b` |
| 访问私有地址段 | 默认失败，只有租户管理员的显式规则可以放行 | `server/internal/egress` 测试、`egress_integration_test.go` |
| 项目管理员添加租户白名单之外的放行规则 | `EGRESS_APPROVAL_REQUIRED`；申请审批前不生效 | `egress_integration_test.go`；`make e2e-m1b` |
| 其他项目的项目级密钥、项目自用 Skill / MCP；项目停用的租户公用条目 | 不可见、不可绑定、不下发 | `secret_integration_test.go`、`capability_integration_test.go`；`make e2e-m1b`（密钥） |
| 成员级密钥被其他成员或管理员读取 | 不可见；任何接口都不返回明文 | `secret_integration_test.go`；`make e2e-m1b` |
| 项目管理员管理其他项目、使用租户级模块 | 404 / 403，界面隐藏 | `authz` 单元测试、`project_member_integration_test.go`；`admin-web` 菜单测试；`make e2e-m1b` |
| 超级管理员进入租户视图后的操作 | 写审计（`enterTenantView`）；仍不能进入实例 | `platform_integration_test.go`；`make e2e-m1b` |
| 未鉴权或非所有者访问休眠实例；所有者被动访问休眠实例 | 匿名/非所有者 `401` / `404` 不触发唤醒；所有者普通 Gateway 被动访问与 `:connect?wake=false` 返回 `409 INSTANCE_UNAVAILABLE` 不唤醒（D-141）；所有者 `:connect`（`wake=true`）/ 预览 / `/mcp` 并发访问只唤醒一次 | `wake_integration_test.go`；`make e2e-m1b` |
| 进行中的 Agent 回合 | 不会被空闲休眠打断 | `idle_integration_test.go` |
