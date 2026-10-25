# OpenGent 实施设计：接口与数据模型

> 状态：进行中
> 最后核对：2026-10-25（`:fetch` 已随 Agent Package 分发实现；同日第 1 节未出现接口的取舍：已实现、已由其他接口覆盖与暂不实现；同日基线提交 a9a48d58；第 1 节与 `openapi.yaml` 对照，记录改名与未出现的接口；第 3 节 Runtime Agent 接口按代码补齐）。此前 2026-10-17（基线提交 356d02c；execution_targets 增加沙箱平台字段）
> 关联代码：server/api/、server/proto/、server/internal/store/migrations/

本文从需求设计文档 [prd-opengent.md](prd-opengent.md) 的早期版本拆出，已按当前 v1.18（含 M0 结论）核对，承载平台 API、内部协议与数据模型的初版设计。需求与验收口径以 PRD 为准；文中出现的章节号均指 PRD 章节。表中的 API 路径是相对 `/api/v1` 的简写，最终以 `server/api/openapi.yaml`、`server/proto/` 和迁移 SQL 为准，本文只保留它们表达不了的设计说明。

## 1. 平台 API（原 PRD §15.2）

> 2026-10-25 与 `openapi.yaml` 对照：以下接口实现时改了形态——租户域名为 `/tenant-domains`，租户用量为 `/usage/*`，删除租户为 `POST /tenants/{tenant}:delete`（另有 `:restore`），SSH 远程安装为 `/targets/{id}/ssh-installs`，出站拦截记录为 `/egress-blocks`，租户 Agent 设置为 `/tenant-agents`，桌面版本策略为 `/desktop-releases/policy/{channel}`。
>
> 同日补齐与取舍（本表其余接口均已在 `openapi.yaml` 中）：
>
> - 已实现：`GET /instances/{id}/events`（读取事件流保留期内（24 小时）的实例事件，可按类型筛选）；`GET /instances/{id}/logs`（返回最近至多 1000 行的 JSON，不是 SSE；经 Runtime Agent 读取 og-init 内存中的系统日志缓冲，对所有执行目标相同，没有新增 Provider `Logs`；只有项目管理员与租户管理员可以读取）；`POST /instances/{id}:revoke-sessions`（同步返回，不产生 Operation：实例运行中时立即吊销，否则下次启动前吊销）；`POST /model-providers/{id}:test`（经 Gateway 内部端点 `/internal/model-providers/test` 执行）。另外新增 `GET /instances/{id}/operations`，对应 PRD §10.2.3 的"操作记录"。
> - 已由其他接口覆盖：兼容矩阵 `/compatibility` 由 `GET /runtimes`（`agent_constraints`、`min_client_version`）与 `GET /agents/{agent}/versions`（`compatible_runtime`）提供，Admin Web 的 Runtime 与 Agent 版本页已展示这些字段。通道回滚 `/agents/{agent}/channels/{channel}:rollback` 由 `:deprecate` 实现：通道的推荐版本是该通道中最新发布的版本，弃用它即回退到上一版本。租户内回滚改 `/tenant-agents/{agent}` 的固定版本。
> - 暂不实现：`/targets/{id}:upgrade-agent`。PRD §8.7 的自更新（下载、校验签名、原子替换）需要签名的 Node Agent 发布制品与分发渠道，目前没有；Operator 走 Helm 升级（P1）。`/agents/{agent}/versions/{v}:fetch` 归 Agent Package 分发的工作（PRD §9.3、§9.7），不在本次范围内（同日已随 Agent Package 分发实现：`:fetch`、`PUT /agents/{agent}/versions/{version}/artifacts/{platform}` 与 `GET/PUT /platform/agent-package-settings`，见 `plan-execution-runtime.md` 6.1）。

**认证与用户**

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| POST | `/auth/login` | 账号密码登录 |
| POST | `/auth/refresh` | 刷新令牌 |
| POST | `/auth/logout` | 登出 |
| PUT | `/me/password` | 修改当前用户密码 |
| GET | `/auth/oidc/{provider}/authorize` | 发起 SSO |
| GET | `/auth/oidc/{provider}/callback` | SSO 回调 |
| GET | `/me` | 当前用户、所属租户列表与角色、当前租户配额用量 |
| PATCH | `/me/preferences` | 语言、时区、主题偏好 |
| GET/DELETE | `/me/sessions[/{id}]` | 登录设备管理 |
| GET/POST/DELETE | `/me/api-tokens[/{id}]` | 个人 API Token（P1） |

**租户与成员**

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET/POST | `/tenants` | 超级管理员 |
| GET/POST | `/tenants/{tenant}/members` | 成员列表 / 邀请 |
| PATCH/DELETE | `/tenants/{tenant}/members/{user}` | 修改角色 / 停用 |
| GET/PATCH | `/tenants/{tenant}` | 租户详情 / 修改（名称、品牌、默认语言与时区、安全策略） |
| POST | `/tenants/{tenant}:suspend` / `:resume` | 停用 / 恢复（超级管理员） |
| DELETE | `/tenants/{tenant}` | 删除，进入宽限期（超级管理员，P1） |
| GET/PUT | `/tenants/{tenant}/sso` | 租户 OIDC 配置 |
| POST | `/tenants/{tenant}/sso:test` | 测试租户 OIDC |
| GET/POST/DELETE | `/tenants/{tenant}/domains[/{domain}]` | 域名验证（P1） |
| GET | `/tenants/{tenant}/usage` | 租户用量（P1 报表） |
| PUT | `/tenants/{tenant}/plan` | 绑定套餐与配额覆盖（超级管理员） |
| CRUD | `/plans` | 套餐定义（超级管理员） |

**项目**

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET/POST | `/projects` | 当前租户的项目列表 / 创建（成员只能看到自己所属的项目） |
| GET/PATCH/DELETE | `/projects/{project}` | 详情 / 修改（名称、配额、策略覆盖、可用规格） / 删除（要求无实例） |
| POST | `/projects/{project}:archive` / `:unarchive` | 归档 / 恢复 |
| GET/POST | `/projects/{project}/members` | 项目成员列表 / 添加 |
| PATCH/DELETE | `/projects/{project}/members/{user}` | 修改项目内角色 / 移出 |

**平台管理（超级管理员）**

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/platform/projects` | 跨租户项目列表 |
| GET | `/platform/users` | 跨租户用户列表 |

**执行目标与节点**

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET/POST | `/targets` | 列表 / 新建（成员只能看到所属项目可用的机器） |
| PUT | `/targets/{id}/visibility` | 设置可见范围：`{ "mode": "tenant" }` 或 `{ "mode": "projects", "project_ids": [...] }` |
| GET/PATCH/DELETE | `/targets/{id}` | 详情 / 修改 / 删除 |
| POST | `/targets/{id}/registration-tokens` | 生成注册令牌与安装命令 |
| GET | `/targets/{id}/nodes` | 节点列表 |
| POST | `/targets/{id}/nodes/{node}:cordon` / `:uncordon` / `:drain` | 节点运维 |
| POST | `/targets/{id}/ssh-hosts` | SSH 目标添加主机并远程安装（P1） |
| POST | `/targets/{id}:upgrade-agent` | 升级 Node Agent / Operator（暂不实现，见本节开头） |

**实例**

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/instances` | 成员看自己的；租户管理员可 `?scope=tenant`；支持 `?project_id=` 过滤 |
| POST | `/instances` | 创建 |
| GET/PATCH | `/instances/{id}` | 详情 / 修改（名称、策略覆盖、Agent 版本、密钥绑定） |
| DELETE | `/instances/{id}` | 删除（进入宽限期；管理员 `?force=true`） |
| POST | `/instances/{id}:start` / `:stop` / `:hibernate` / `:wake` / `:restart` | 生命周期 |
| POST | `/instances/{id}:upgrade` | 升级到指定或推荐版本 |
| POST | `/instances/{id}:keep-awake` | `{ "hours": 4 }` |
| POST | `/instances/{id}:undelete` | 撤销删除 |
| POST | `/instances/{id}:retry` | 重试 `Failed` 的实例（重新调度） |
| POST | `/instances/{id}:pin` / `:unpin` | 豁免回收 |
| POST | `/instances/{id}:restore` | 从归档恢复（P1） |
| POST | `/instances/{id}:connect` | 取得 T3 一次性配对凭据与环境地址（见 7.3）；实例未运行时返回 `INSTANCE_WAKING` 并触发唤醒 |
| POST | `/instances/{id}/gateway-tickets` | 签发 WebSocket 升级用的一次性 Gateway 票据（60 秒） |
| POST | `/instances/{id}:revoke-sessions` | 吊销该实例内当前用户（或管理员指定用户）的全部 T3 会话 |
| GET | `/instances/{id}/events` | 事件（保留期内，可按类型筛选） |
| GET | `/instances/{id}/operations` | 操作记录 |
| GET | `/instances/{id}/logs` | Runtime 系统日志（最近 N 行，JSON；只有管理员） |
| GET/POST | `/instances/{id}/snapshots` | 快照列表 / 手动创建快照 |
| DELETE | `/instances/{id}/snapshots/{snapshot}` | 删除快照 |
| POST | `/instances/{id}:rebuild` | 销毁并重建实例，从快照恢复：`{ "snapshot_id": "snp_x", "target_id": "tgt_y" }`，两项都可以省略（默认最近一份快照、原机器） |
| GET | `/instances/{id}/egress-denials` | 被拦截的出站连接记录 |
| GET | `/operations/{id}` | 操作进度 |
| GET | `/events/stream` | 当前用户的实例状态 SSE 推送 |

创建实例请求示例：

```json
{
  "name": "my-backend-dev",
  "project_id": "prj_payments",
  "instance_class": "standard-2c4g",
  "target_id": "tgt_k8s_sh01",
  "agents": [
    { "agent": "claude-code", "channel": "stable" },
    { "agent": "codex", "version": "0.150.2" }
  ],
  "workspaces": [
    { "name": "api", "source": { "type": "git", "url": "https://git.example.com/team/api.git", "secret_id": "sec_git_xxx" } }
  ],
  "secret_bindings": ["sec_tnt_anthropic", "sec_usr_openai"],
  "policy_overrides": { "idle_timeout_minutes": 120 }
}
```

**Agent 与 Runtime**

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET/POST | `/agents` | Agent 定义（本表写操作仅限超级管理员） |
| GET/PATCH | `/agents/{agent}` | |
| GET | `/agents/{agent}/versions` | 版本列表 |
| POST | `/agents/{agent}/versions` | 手动添加版本 / 上传 Package |
| POST | `/agents/{agent}/versions/{v}:fetch` / `:verify` / `:publish` / `:deprecate` / `:block` | 版本操作 |
| POST | `/agents/{agent}/channels/{channel}:rollback` | 通道回滚（由 `:deprecate` 覆盖，见本节开头） |
| GET/POST | `/runtimes` | Runtime 版本 |
| POST | `/runtimes/{v}:publish` / `:set-default` / `:block` | |
| GET | `/compatibility` | 兼容矩阵（由 `/runtimes` 与 `/agents/{agent}/versions` 的字段覆盖，见本节开头） |
| GET/PUT | `/tenant/agent-settings` | 本租户各 Agent 的默认通道或固定版本、租户内灰度（租户管理员） |

**配置类**

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| CRUD | `/instance-classes` | 实例规格 |
| CRUD | `/lifecycle-policies` | 生命周期策略 |
| GET | `/lifecycle-policies:effective?instance_id=` | 生效策略 |
| CRUD | `/quotas` | 配额 |
| CRUD | `/service-accounts` | 服务账号（租户管理员，P1） |
| POST | `/service-accounts/{id}/keys` | 生成新 Key（只返回一次） |
| DELETE | `/service-accounts/{id}/keys/{key}` | 吊销 Key |
| POST/PATCH/DELETE | `/secrets` | 仅支持创建、轮换、撤销（`scope` 取 `tenant`、`project` 或 `user`）；读取接口仅返回元数据与 `last4`，不返回明文或密文 |
| CRUD | `/model-providers` | 模型供应商 |
| CRUD | `/skills` | Skill（`scope` 取 `tenant` 或 `project`）；`POST /skills/{id}/versions` 上传新版本 |
| CRUD | `/mcp-servers` | MCP Server（`scope` 同上） |
| CRUD | `/agent-plugins` | Agent 插件（只有租户公用，租户管理员维护）；`POST /agent-plugins/{id}/versions` 上传新版本（zip 或 Git 仓库 + 提交），返回解析出的审查摘要；`POST /agent-plugins/{id}/versions/{v}:approve` 确认发布（同时选择所需环境变量对应的密钥、确认远程域名加入出站白名单） |
| GET/PUT | `/capability-assignments` | Skill / MCP / Agent 插件的下发方式（`scope` 取 `tenant` 或 `project`；`mode` 取 `default` / `optional` / `disabled`，`disabled` 只能在项目层对租户公用条目设置；Agent 插件默认 `optional`） |
| GET/PATCH | `/instances/{id}/capabilities` | 实例可见的 Skill / MCP / Agent 插件及成员对每个条目的开关 |
| PATCH | `/skills/{id}` / `/mcp-servers/{id}` / `/agent-plugins/{id}` 的 `status=blocked` | 拉黑（只有租户管理员；实现见 S1，不另设 `:block`） |
| CRUD | `/egress-rules` | 出站规则（`scope` 取 `tenant` 或 `project`；项目管理员只能直接创建被租户白名单覆盖的放行规则和拒绝规则） |
| GET/POST | `/egress-rule-requests` | 项目级放行申请列表 / 提交申请 |
| POST | `/egress-rule-requests/{id}:approve` / `:reject` | 租户管理员审批；批准时可以修改范围或升级为租户级规则 |
| GET/PATCH | `/egress-presets` | 内置预设及其启用状态 |
| GET/PUT | `/desktop-releases` | 桌面端版本、各通道推荐版本与最低版本（超级管理员） |
| POST | `/model-providers/{id}:test` | 连通性测试 |
| GET | `/audit-logs` | 审计 |
| GET/PUT | `/settings` | 系统设置 |

## 2. Gateway 实例代理（原 PRD §15.3）

| 方法 | 主机 / 路径 | 说明 |
| --- | --- | --- |
| ANY | `{instanceId}.env.{domain}/*` | 原样转发到实例内 T3 Runtime（HTTP RPC、环境描述符、签名资源 URL），不改写路径与 `Host` |
| GET (Upgrade) | `{instanceId}.env.{domain}/*` | WebSocket 原样转发（T3 RPC、终端、浏览器标签页流），平台层凭据用 `og_ticket` |
| GET | `{instanceId}.env.{domain}/_og/session` | Gateway 自有端点：建立 `og_gw` Cookie，不转发 |
| OPTIONS | `{instanceId}.env.{domain}/*` | Gateway 处理 CORS 预检 |
| ANY | `{instanceId}.env.{domain}/mcp` | 默认拒绝（P2 策略开启） |
| ANY | `{port}-{instanceId}.preview.{domain}/*`（P2） | 端口预览 |

实例请求到达 Runtime 前，Gateway 必须移除 `X-OpenGent-Authorization`、`og_ticket` 与 `og_gw`，只向 Runtime 透传实例自身所需的 `Authorization` 等请求信息；平台凭据不得进入实例日志或应用层。

## 3. 隧道与内部协议（原 PRD §15.4）

```protobuf
service TunnelService {
  // Node Agent / Operator 发起，双向流
  rpc Connect(stream AgentMessage) returns (stream ControlMessage);
}

message AgentMessage {
  oneof payload {
    Hello hello;                 // 身份、版本、能力
    Heartbeat heartbeat;         // 资源用量
    InstanceStatus status;       // 实例实际状态
    OperationResult result;      // 指令执行结果
    ActivityReport activity;     // 活跃度（来自 Runtime Agent 汇总）
    ReconcileReport reconcile;   // 全量对账
  }
}

message ControlMessage {
  oneof payload {
    EnsureInstance ensure;
    StopInstance stop;
    DeleteInstance delete;
    SnapshotInstance snapshot;
    RestoreInstance restore;     // 从快照恢复卷（:rebuild）
    ApplyEgressPolicy egress;    // 下发出站规则（8.6.7）
    OpenStream open_stream;      // 打开到实例端口的数据流（承载 HTTP/WS）
    UpgradeSelf upgrade_self;
  }
}
```

**控制面 → Runtime Agent（经 Gateway 的 NodeControlService 与节点隧道，平台推送模型，D-020 / D-021）**

| 接口 | 说明 |
| --- | --- |
| `PUT /v1/config` | 下发期望配置（环境变量、模型供应商、T3 设置文件）并（重新）启动 T3 Runtime；密钥只进入 og-init 内存与 T3 进程环境 |
| `GET /v1/status` | 就绪状态：T3 Runtime 已能响应 HTTP 请求时 `ready=true`，控制器据此把实例置为 Running |
| `POST /v1/pairing` | 经 `og-init` 以 `agent` 身份执行 `t3 auth pairing create`，返回一次性配对凭据（12 项成员权限，见 PRD 7.3）；凭据不写日志 |
| `POST /v1/sessions:revoke` | 吊销实例内的 T3 会话 |
| `GET /v1/logs?tail=` | 实例系统日志缓冲中最近的行（og-init、Runtime Agent、T3 的标准输出，R12，不含会话内容） |
| `GET /v1/activity` | 活跃度（空闲休眠，D-030） |
| `POST /v1/drain` | 停止 / 休眠前排空 T3 Runtime（D-044） |
| `PUT /v1/capabilities` | Skill / MCP / Agent 插件同步 |
| `GET /v1/selfcheck`、`POST /v1/ide`、`POST`/`GET /v1/snapshot`、`POST`/`GET /v1/restore` | 自检、打开 code-server、实例侧快照与恢复（`spec-snapshots.md`） |

Runtime Agent 的 7444 端口只接受平台 CA 签发的客户端证书，配置、签发与吊销只允许平台组件证书。

## 4. 数据模型（原 PRD §16）

| 表 | 关键字段 |
| --- | --- |
| `tenants` | id, name, slug, status(active/suspended/deleting), plan_id, quota_overrides(jsonb), branding(jsonb: logo/logo_dark/display_name/primary_color), default_locale, default_timezone, security_policy(jsonb), settings(jsonb), delete_after, created_at |
| `plans` | id, key, name, default_quotas(jsonb), max_projects, allowed_instance_classes, features(jsonb), is_default |
| `tenant_sso_providers` | id, tenant_id, issuer, client_id, client_secret_enc, claim_role_mapping(jsonb), enabled |
| `tenant_domains`（P1） | id, tenant_id, domain, verification_token, verified_at, auto_join, enforce_sso |
| `tenant_invitations` | id, tenant_id, email, role, token_hash, expires_at, accepted_at |
| `users` | id, email, name, password_hash, status, is_super_admin, mfa_secret_enc, locale, timezone, preferences(jsonb: theme_mode/color_theme), last_tenant_id, last_login_at |
| `memberships` | tenant_id, user_id, role(tenant_admin/member/auditor), status, last_active_at |
| `projects` | id, tenant_id, name, slug, description, status(active/archived), quota_overrides(jsonb), allowed_instance_classes, created_by, created_at |
| `project_members` | project_id, tenant_id, user_id, role(project_admin/project_member), added_by, created_at |
| `auth_sessions` | id, user_id, refresh_token_hash, family_id, rotated_from, device, ip, user_agent, expires_at, revoked_at, created_at, updated_at（轮换令牌 30 秒宽限期外重放时吊销整个 family） |
| `service_accounts`（P1） | id, tenant_id, name, role(tenant_admin/project_admin/project_member), project_ids, scopes, status, created_by, created_at |
| `api_tokens` | id, owner_type(user/service_account), owner_id, tenant_id（服务账号时）, name, token_prefix, token_hash, scopes, expires_at, last_used_at, revoked_at |
| `execution_targets` | id, tenant_id（P2 平台资源池为空）, visibility(tenant/projects), connection_mode(operator/api，仅 K8s), credential_secret_id（K8s API 直连或沙箱平台凭据）, credential_expires_at, type(kubernetes/docker/ssh/sandbox), driver（sandbox 时：opensandbox/e2b/vercel/daytona，D-046）, hosting(self-hosted/saas，sandbox 时), name, min_sandbox_level, status, labels, config(jsonb), created_by |
| `target_nodes` | id, target_id, hostname, status, agent_version, arch, capacity(jsonb), allocated(jsonb), capabilities(jsonb: form_factor/kvm/sandbox_runtimes/storage), cordoned, last_heartbeat_at, cert_serial |
| `sandbox_templates` | target_id, tenant_id, runtime_version_id, template_ref（平台侧模板标识）, status(building/ready/failed), error, built_at（D-046：控制面用目标凭据按需构建）|
| `target_project_assignments` | target_id, project_id, tenant_id（visibility=projects 时生效） |
| `registration_tokens` | id, target_id, token_hash, expires_at, used_at |
| `agent_definitions` | id, key, display_name, t3_provider, source(jsonb), install_template, executable, env_requirements, auth_methods, enabled_by_default |
| `agent_versions` | id, agent_id, version, status, channel, packages(jsonb: arch/url/sha256/size), compatible_runtime, verification(jsonb), released_at, blocked_reason |
| `agent_channel_pointers` | agent_id, tenant_id(null=平台), channel, version_id, rollout(jsonb) |
| `runtime_versions` | id, version, image_digest, tarball(jsonb), min_client_version, agent_constraints(jsonb), status, is_default |
| `instance_classes` | id, tenant_id, name, cpu, memory_mb, disk_gb, gpu, sandbox_level(standard/gvisor/kata), allowed_target_types, allowed_project_ids（空 = 全部项目）, default |
| `lifecycle_policies` | id, tenant_id, scope_type, scope_id, params(jsonb), member_adjustable(jsonb) |
| `agent_instances` | id, tenant_id, project_id, owner_id, name, state, desired_state, target_id, node_id, class_id, runtime_version_id, policy_overrides(jsonb), pinned, keep_awake_until, last_active_at, hibernated_at, delete_after, reclaim_after, status_detail(jsonb), created_at |
| `instance_agents` | instance_id, agent_id, selector(channel/version), resolved_version_id, actual_version |
| `instance_workspaces` | id, instance_id, name, source(jsonb), status |
| `operations` | id, instance_id/target_id, type, status, requested_by, idempotency_key, attempts, error, started_at, finished_at |
| `instance_events` | id, instance_id, type, message, data(jsonb), created_at |
| `snapshots` | id, tenant_id, project_id, instance_id, type(manual/pre_rebuild/reclaim/scheduled), status, object_ref, size, encrypted_key_ref, runtime_version_id, created_by, expires_at |
| `egress_rules` | id, tenant_id, project_id(项目级时), type(domain/cidr), value, ports, action(allow/deny), enabled, expires_at, source_request_id, created_by, updated_at |
| `egress_rule_requests` | id, tenant_id, project_id, requested_by, type, value, ports, reason, expires_at, status(pending/approved/rejected/withdrawn), reviewed_by, review_note, reviewed_at, resulting_rule_id |
| `skills` | id, scope(tenant/project), tenant_id, project_id（项目自用时）, name, description, source(jsonb: upload/git), applicable_agents, status(active/disabled/blocked), created_by, updated_at |
| `skill_versions` | id, skill_id, tenant_id, version, object_ref, sha256, git_commit, created_by, created_at |
| `mcp_servers` | id, scope(tenant/project), tenant_id, project_id（项目自用时）, name, kind(stdio/remote), config(jsonb: command/args/install 或 url/transport), secret_refs, applicable_agents, config_version, status, created_by, updated_at |
| `agent_plugins` | id, tenant_id, name, description, agent（插件格式所属的 Agent，如 claude-code）, source(jsonb: upload/git), current_version_id（已确认发布的版本）, secret_refs（插件需要的环境变量 → 密钥）, status(active/disabled/blocked), created_by, updated_at |
| `agent_plugin_versions` | id, plugin_id, tenant_id, version, object_ref, sha256, git_commit, manifest_summary(jsonb: commands/agents/hooks/skills/mcp_servers/env/domains), approved_by, approved_at, created_by, created_at |
| `capability_assignments` | id, scope(tenant/project), tenant_id, project_id, capability_type(skill/mcp/plugin), capability_id, mode(default/optional/disabled) |
| `instance_capabilities` | instance_id, tenant_id, capability_type, capability_id, enabled, source(tenant/project/member), synced_version, synced_at |
| `egress_preset_settings` | tenant_id, preset_key, enabled |
| `egress_denials` | id, tenant_id, instance_id, host, ip, port, occurred_at（保留 7 天） |
| `secrets` | id, tenant_id, project_id(项目级时), owner_id(成员级时), name, type, ciphertext, data_key_enc, last4, allowed_project_ids（租户级时，空 = 全部项目）, updated_at |
| `secret_bindings` | instance_id, secret_id, mount(jsonb: env/file) |
| `model_providers` | id, tenant_id, type, name, base_url, secret_id, models, allowed_project_ids（空 = 全部项目） |
| `quotas` | id, tenant_id, subject_type(tenant/project/user), subject_id, limits(jsonb) |
| `usage_records` | id, tenant_id, project_id, user_id, instance_id, target_id, target_scope, instance_class_id, sandbox_level, metric, value, period_start, period_end（按小时汇总，见 6.9） |
| `audit_logs` | id, tenant_id, actor_type(user/service_account/system), actor_id, actor_role, ip, ua, action, resource_type, resource_id, params_digest, result, created_at（仅追加） |
| `notifications` | id, user_id, type, title, body, read_at |
| `break_glass_grants`（P1） | id, instance_id, admin_id, reason, expires_at, approved_by |

表格只列关键字段；所有租户作用域表必须显式包含 `tenant_id`，项目作用域表同时包含 `tenant_id` 与 `project_id`，并落实 `FORCE RLS`、租户/外键索引、`created_at`/`updated_at` 默认值和参数化查询。未在单行重复列出的作用域字段也不构成继承父表的例外，最终以迁移 SQL 为准。
