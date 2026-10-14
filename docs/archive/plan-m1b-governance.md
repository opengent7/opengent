# M1b 执行计划：治理能力与 Admin Web

> 状态：已完成
> 最后核对：2026-10-14（提交 9d6bb40）
> 关联代码：server/、admin-web/、sdk/typescript/、runtime/、deploy/、scripts/e2e-m1a.sh

**M1b 已于 2026-10-14 完成**：全部任务完成，`make e2e-m1b` 在 CI 中通过，测试主机上用真实 Runtime 镜像完成出站、休眠唤醒性能与 Admin Web 验收（E2）。本文只供追溯，不再维护。仍然有效的内容已迁移：

| 内容 | 现在的位置 |
| --- | --- |
| 组件（出站代理、Admin Web）与 M1b 的范围边界（第二节中推迟到后续阶段的能力） | `docs/runtime/arch-platform.md` 的"当前范围与限制" |
| 出站代理、Docker 接入、规则下发、项目申请审批、拦截记录 | `docs/runtime/arch-egress.md` |
| 生命周期策略合并与写入规则、空闲判定、唤醒、性能结果 | `docs/runtime/spec-lifecycle-policy.md` |
| 负向验收（第一节） | `docs/runtime/spec-access-control.md` 的"安全矩阵" |
| 用量计量 | `docs/runtime/spec-usage-metering.md` |
| `make e2e-m1b` 的检查范围、测试主机验收与性能复测方法 | `docs/runtime/ops-deploy-compose.md` 的"端到端检查" |
| Admin Web 的使用 | `docs/runtime/guide-admin-tenant.md`、`docs/runtime/guide-admin-platform.md` |
| 实现决策 | `docs/design/decisions.md`（D-024 至 D-034、D-036） |

本文把需求文档（`prd-opengent.md` v1.21）§17.1 中的 M1b 阶段拆成可执行的任务。需求与验收口径以 PRD 为准，工程约定以 `AGENTS.md` 为准；M1a 已完成的平台现状见 `docs/runtime/`（`arch-platform.md` 的"当前范围与限制"一节列出了 M1b 要替换的简化实现）。

第六节的事项已于 2026-10-12 确认。

## 〇、进度

| 任务 | 状态 | 提交 | 备注 |
| --- | --- | --- | --- |
| G1 | 已完成 | 见 git log | `instance_classes`（RLS）、`/instance-classes` CRUD（租户管理员；成员按项目查询）、按项目限定、唯一默认规格（必须对全部项目可用、不能删除）、沙箱等级校验（不低于租户最低等级；允许 Docker 的规格只能是 standard）；已有租户第一次读取时补齐默认规格，新租户创建时写入；实例记录规格的沙箱等级，调度取规格与目标最低等级中较强者 |
| G3 | 已完成 | 见 git log | 三级配额统一配额键（实例数、运行数、CPU、内存、存储）；租户管理员设置成员默认配额与单个成员覆盖（`tenants.member_quota_defaults`、`memberships.quota_overrides`）、项目配额；`/quotas`、`/projects/{project}/quota`、`/tenants/{tenant}/members/{user}/quota` 返回上限与用量；写操作审计 |
| G5 | 已完成 | 见 git log | `GET /audit-logs`（租户管理员、审计员；时间、操作者、动作、资源、结果筛选，倒序游标分页）与 `GET /platform/audit-logs`（超级管理员，可按租户筛选）；超级管理员以租户视图或跨租户的查询本身写审计；新增查询索引 |
| G6 | 已完成 | 见 git log | 租户品牌（显示名、主色、浅色 / 深色 Logo）与品牌素材（PostgreSQL 存储，≤ 256 KiB，公开读取，D-024）；租户安全策略（最低沙箱等级，新实例取规格与租户最低等级中较强者；是否允许成员自行添加 Skill / MCP）；`PATCH /me` 个人资料与界面偏好；系统设置（平台品牌、默认语言与时区）、公开品牌、编辑套餐、跨租户项目与用户列表、`enterTenantView` 审计标记；API 请求体上限 1 MiB（`PAYLOAD_TOO_LARGE`） |
| K1 | 已完成 | 见 git log | `sdk/typescript`（`@opengent/sdk`）：openapi-typescript 生成层 + 命名空间方法表生成；封装层（令牌刷新、租户头、`OpenGentApiError`、`ErrorCodes`、幂等重试、分页、等待操作、事件流重连，D-028）；Vitest 单元测试；`sdk/testdata/contract.json` 契约用例在 CI e2e 中对 Compose 环境运行；`make gen` / `make sdk` 与 CI `sdk-typescript` 任务 |
| K2 | 已完成 | 见 git log | `GET /events/stream`（SSE）：触发器写 `instance_events` 并 NOTIFY，`pubsub.Bus`（PostgreSQL LISTEN）分发；`scope=mine` / `tenant` 可见范围与实例列表一致；`Last-Event-ID` 续传、24 小时保留、`resync`、心跳（D-026） |
| L1 | 已完成 | 见 git log | `:hibernate`、`:wake`、`:restart`（复用停止 / 启动阶段，D-025）、`:keep-awake`（≤ 49 小时，休眠中同时唤醒）、`:pin` / `:unpin`（暂限管理员）；补充三条失败边；休眠实例的停止同步完成；唤醒检查运行配额；Docker 集成测试覆盖休眠、唤醒、重启 |
| N1 | 已完成 | 见 git log | `opengent-egress`（Go）：DNS 引流（UDP / TCP，AAAA 为空）、SNI / Host 透明转发、HTTP CONNECT 端口（非 HTTP 协议，D-027）；拒绝优先、元数据永不放行、私有地址需显式 CIDR、解析结果二次判定；策略文件热加载；拦截记录写日志；镜像 target `egress` |
| N2 | 已完成 | 见 git log | Docker 实例改为每个实例一个内部网络 `og-{实例}-net`（/28，`.14` 为代理；icc=false 会挡住到代理的流量）、每节点 `opengent-egress` 容器、实例 DNS 指向代理；Node Agent 写策略文件（宿主机目录或共用卷）；开放模式只用于开发；Compose 与 e2e 改为代理模式，e2e 在实例内验证 DNS 引流与直连拦截（D-031）；宿主机侧 nftables 补充防线（表 `inet opengent`：只放行实例与其代理，实例不能主动连接宿主机），e2e 验证实例连不上宿主机端口 |
| N3 | 已完成 | 见 git log | `egress_rules`、`egress_preset_settings`（RLS）；`/egress-rules`、`/egress-presets`；项目管理员超出租户白名单返回 `EGRESS_APPROVAL_REQUIRED`；按节点生成 `EgressPolicy`（内容摘要版本），变更立即 + 每 30 秒下发。Agent 服务端点预设暂时为 `opengent.com`（2026-10-12 确认） |
| N4 | 已完成 | 见 git log | `egress_rule_requests`（RLS）；提交（理由必填、元数据不受理、已覆盖的返回冲突）、批准（可收窄或升级为租户级）、拒绝（原因必填）；租户管理员与申请人的站内信与邮件；临时规则到期前 1 天提醒；全过程审计 |
| N5 | 已完成 | 见 git log | 代理日志 → Node Agent 合并上报（新的隧道消息 `EgressBlocks`，10 秒一批）→ 控制面只接受本节点实例的记录 → `egress_blocks`（RLS，7 天清理）；`GET /egress-blocks` 按角色可见、按实例 / 目标 / 时间筛选；e2e 验证真实链路 |
| G2 | 已完成 | 见 git log | `lifecycle_policies`（RLS）五层保存、按字段合并并记录来源（32 种层级组合的表驱动测试）；写入者规则（租户管理员任意值、项目管理员不超过租户值、实例层不超过上级且需可调，D-029）；`/lifecycle-policies` 增删改查与 `:effective` 预览；保持唤醒上限、成员钉住、删除宽限期按策略生效 |
| L2 | 已完成 | 见 git log | Gateway 按请求与 WebSocket 连接更新 `last_active_at`（30 秒节流）；Runtime Agent `GET /v1/activity`：经 og-init 签发只读会话读取 T3 `/api/orchestration/shell`（进行中的回合、待处理确认），扫描 `/proc` 统计终端前台进程，读取失败按活跃处理（D-030） |
| L3 | 已完成 | 见 git log | River 周期任务（选主节点，默认每分钟）按生效存活时间筛选空闲实例，查询 Runtime Agent 活跃度（回合、终端、待处理确认按策略、未知按活跃）后发起系统休眠并审计；修改策略从修改时刻重新计时；`:effective` 返回 `hibernate_at`；集成测试用注入时间推进 |
| L4 | 已完成 | 见 git log | 所有者经 Gateway 访问或 `:connect` 休眠的实例时发起唤醒（鉴权之后、行锁内，并发只唤醒一次），返回 `503 INSTANCE_WAKING`；唤醒被拒绝或失败返回新错误码 `INSTANCE_WAKE_FAILED`（含原因）；Gateway 使用只写入的队列，控制面执行 |
| G7 | 已完成 | 见 git log | 触发器记录运行区间（进入 / 离开 running，带规格快照）与成功唤醒；Node Agent 每 30 分钟上报卷用量（新的隧道消息 `VolumeUsage`，只接受本节点实例）；River 周期任务按小时幂等汇总到 `usage_records`（运行秒数、vCPU 秒、内存 GiB 秒、存储 GiB 小时、唤醒次数），重算最近 2 小时；原始 30 天、汇总 13 个月；集成测试对账与跨小时拆分（`spec-usage-metering.md`） |
| L5 | 已完成 | 见 git log | 2026-10-12 在测试主机（4 核 6G，Docker 26.1）上用真实 Runtime 镜像（T3 0.0.46 nightly）采样，每种触发方式 20 次：休眠 P95 2.2 秒；访问唤醒（经 Gateway 首个请求到 Runtime 响应）P95 5.3 秒；`:wake` P95 5.3 秒，其中排队 0.1 秒、容器启动到就绪 5.1 秒、Runtime 首个响应 0.2 秒。满足 G5（< 15 秒）。复测：`E2E_RUNTIME_IMAGE=… E2E_BENCH=20 E2E_BENCH_PATH=/ scripts/e2e-m1a.sh`（`ogctl e2e-m1a bench`） |
| G4 | 已完成 | 见 git log | `secrets` 与 `instance_secret_bindings`（RLS）；`/secrets` 增删改查（只写不读、轮换、撤销），租户 / 项目 / 成员三作用域的维护权限与按可用性的可见范围（成员级只有本人）；实例所有者绑定（新建时 `secret_ids` 或 `/instances/{id}/secret-bindings`），下发配置时重新判定可用性并审计；Runtime Agent → og-init 以 agent 身份写入 tmpfs `/run/opengent/secrets`（Docker 挂载归 agent 所有的 tmpfs），`env` 类型同时注入环境变量；模型供应商改为引用租户级 `api_key` 密钥并可限定项目，旧 Key 启动时迁移（D-032） |
| S1 | 已完成 | 见 git log | `skills`、`skill_versions`、`mcp_servers`、`agent_plugins`、`agent_plugin_versions`、`capability_assignments`、`instance_capabilities`（RLS）；`/skills`、`/mcp-servers`、`/agent-plugins`（含版本、上传 zip 或 Git 来源、按插件市场名称选择、`:approve`）、`/capability-assignments`、`/instances/{id}/capabilities`；包校验与确定性 SHA-256、SSRF 防护的 Git 拉取（go-git）、Claude Code / Codex 插件审查摘要；可见与启用规则的全组合表驱动测试；上传接口的请求体上限由契约声明（D-033）。拉黑用 `status=blocked`（只有租户管理员），不另设 `:block` |
| S2 | 已完成 | 见 git log | 启动时随 `PUT /v1/config` 下发启用的条目（包、MCP 配置、解密后的密钥，`useCapabilitySecrets` 审计），变更后 River `capability_sync` 经 `PUT /v1/capabilities` 推送（不重启 T3，缺环境变量时 `restart_required`）；og-init `write-capabilities` 以 agent 身份写入：Claude Code（`~/.claude/skills`、`~/.claude.json` 托管 `mcpServers`、本地市场 + `claude plugin` 安装 / 更新 / 卸载）与 Codex（`~/.codex/skills`、`config.toml` 托管段含平台供应商与 `mcp_servers`、本地市场 + `codex plugin add / remove`）；成员的条目保留；用真实 claude / codex 命令验证（`-tags=agentcli`），e2e 在真实容器中验证 Skill 与 MCP 的写入与移除（D-034） |
| S3 | 已完成 | 见 git log | 远程 MCP（地址的域名与端口）与插件审查摘要中的域名：响应中的 `uncovered_domains` 提示未放行的域名；`GET …/egress` 返回 `allowed / pending / missing / denied`（拒绝规则优先，预设与本项目规则计入）；`POST …/egress:allow` 或发布插件时的 `allow_domains` 由管理员确认后才放行：租户公用 → 租户级规则，项目自用 MCP → 租户管理员加项目级规则、项目管理员提交放行申请；规则来源 `capability`（迁移 00030），全程审计 |
| W1 | 已完成 | 见 git log | `admin-web/`：Vite+（挂在 `/admin/`，开发时 `/api` 代理到控制面）、React 19 + React Compiler、TanStack Router（文件路由，`routeTree.gen.ts` 入库）/ Query / Table、Tailwind v4、shadcn base-mira（Base UI，组件用 CLI 加入 `components/ui`，`@coss` 注册表同 t3code）；令牌命名与 t3code 一致；明暗 × 6 个色彩主题（与 `UserPreferences.color_theme` 一致）、首屏内联脚本防闪烁、租户主色与背景对比度不足 3:1 时回退；i18next + ICU（zh-CN / en-US，`scripts/check-i18n.mjs` 检查键一致）；`@opengent/sdk` 直接引用源码；lint 与 t3code 一致（含 `@shadcn/lint`）；Vitest 组件测试与 Playwright 冒烟测试，`make lint` / `make test` / `make fmt` / `make e2e` 与 CI `admin-web` 任务 |
| W2 | 已完成 | 见 git log | 登录（账号密码、租户 OIDC 跳转）与首次登录强制改密（会话靠 `__Host-og_refresh` Cookie 恢复，Access Token 只在内存）；`/_app` 壳层：可折叠侧边栏、顶栏（租户切换保留页面类型、⌘K 命令面板、语言与主题、通知、用户菜单）；`permissions.ts` 的 `can` / `useCan` 与路由守卫，四种角色加审计员的菜单表驱动测试；项目列表与详情新增 `my_role`（项目管理员只看到自己管理的项目）；超级管理员平台区（独立导航与标识）与租户视图提示条（`enterTenantView` 审计）；登录后偏好以账号为准并写回；W3 / W4 页面先放占位页。Playwright 用模拟 API 覆盖登录、改密、各角色菜单、租户视图、切换租户、命令面板、通知、偏好写回、退出；另在本机对真实控制面走通登录、改密、刷新恢复会话与租户视图 |
| W3 | 已完成 | 见 git log | W3a：通用组件（`DataTable`：游标分页、列显示配置、加载 / 空 / 错误三态；`StatusBadge` 与集中的状态映射 `lib/status.ts`；`ConfirmDialog` 含输入资源名确认；`useApiMutation` 统一提示与缓存失效）；用户页（成员列表、邀请并在未发邮件时显示一次性邀请链接、修改租户角色、停用 / 恢复、撤销邀请）；项目页（搜索与状态筛选同步到 URL、创建、归档 / 恢复、删除；详情的概要与成员标签页）。接口暂无的列（项目的成员数、实例数，用户的所属项目、最后登录）未显示，待后端补充。W3b：机器（列表、Docker 接入向导：类型 → 基本信息 → 可见范围 → 安装命令并等待节点注册；机器详情：节点封锁 / 解除 / 排空 / 移除、可见范围、设置与删除）、节点页（全部机器的节点）、实例（项目 / 状态 / 所有者 / 机器筛选与名称搜索，后端 `listInstances` 新增对应参数；批量休眠 / 停止 / 删除；详情按状态启用操作，202 操作以 toast 跟踪进度；无"进入实例"）；项目详情加入可用机器（可调整指定关系）与实例标签页。W3c：配置（实例规格：资源、沙箱等级与机器类型校验、可用项目、默认规格；生命周期策略：租户层逐字段设置或继承并显示平台默认值、项目 / 机器 / 规格层覆盖、生效策略预览与来源；配额：租户上限与用量、成员默认配额、项目配额、成员单独配额；模型供应商与租户级密钥：只写不读、末 4 位、可用项目与模型；网络出站：规则（私有地址段风险提示）、内置预设开关、申请审批（可收窄或升级为租户级、拒绝须填原因）、拦截记录）。W3d-1：概览（指标卡、近 7 天运行时长（后端新增 `GET /usage/daily`）、各机器容量、告警：节点离线 / 容量 > 85% / 失败实例 / 待删除 / 待审批出站申请；平均唤醒耗时待后端提供）、审计日志（时间 / 操作者 / 动作 / 资源 / 结果筛选，详情抽屉）、租户设置（基本信息、品牌：主色在浅色 / 深色背景的对比度检查与预览、Logo 上传；单点登录：角色映射与连接测试；安全策略；套餐与用量）、Agent 版本（只读目录）、项目详情的配额、生命周期（项目管理员只能设置 3 个字段）、项目级密钥、出站规则与放行申请。W3d-2：Skill、MCP 与插件（租户公用条目：上传 zip（application/zip）或 Git 来源、版本历史与 SHA-256、下发方式、停用 / 拉黑 / 删除；MCP 的 stdio 与远程配置，环境变量与请求头引用平台密钥；远程域名确认放行；插件上传后审查清单——命令、子 Agent、钩子、Skill、MCP、环境变量与域名——为环境变量选择密钥并确认域名后发布）与项目详情的 Skill / MCP / 插件（租户公用条目的项目覆盖、项目自用 Skill 与 MCP）。租户区不再有占位页 |
| W4 | 已完成 | 见 git log | 平台区：概览（租户数、默认 Runtime、Agent 数与告警：未设默认 Runtime、已暂停租户；不调用会写审计的跨租户列表）；租户管理（创建租户并指定首个管理员，新建账号时一次性显示初始密码；默认语言沿用平台设置，默认时区预选 Asia/Shanghai；调整套餐与按租户覆盖配额；输入租户标识确认后暂停、恢复；进入租户视图）；全部项目与全部用户（搜索防抖后写入 URL，因为每次查询都写审计；项目可按租户筛选）；套餐定义（名称、项目数上限与默认配额）；Agent 目录（新租户默认启用开关；添加版本、验证、发布到稳定 / Beta 渠道、弃用、填写原因后拉黑）；Runtime 版本（镜像必须带 sha256 摘要；发布、设为默认、弃用、拉黑；默认版本不能弃用或拉黑）；跨租户审计（复用租户审计页，增加租户列与租户筛选，操作者按 ID 筛选）；系统设置（控制台地址与实例域名只读，二者相同或互为子域名时提示风险；平台品牌、默认语言与时区）。品牌表单抽成 `BrandingFields` 供租户与平台共用；占位页组件已删除 |
| E1 | 已完成 | 见 git log | `make e2e-m1b`（`E2E_M1B=1 scripts/e2e-m1a.sh`，CI 由 e2e-m1a 改为运行这一项）：在 M1a 流程（含成员密钥、Skill / MCP 下发、出站代理）之上检查 Gateway 提供的 Admin Web 与 CSP、项目管理员不能管理其他项目、项目级与成员级密钥的作用域、进入租户视图写审计、租户规则 60 秒内生效与撤回、元数据地址规则被拒、项目申请审批前不生效、伪造 SNI / Host 被拦截并记录、休眠与访问唤醒（匿名不唤醒、并发只唤醒一次）与 `:wake`，最后用 Playwright（`admin-web/e2e-live`）以租户管理员与超级管理员走查全部页面。同时：Gateway 在 `/admin/` 下提供 Admin Web（镜像内构建，`/` 跳转），平台 CSP 不放宽（首屏脚本改为同源文件、图表颜色改为 CSS 变量，D-036）；根目录 `.dockerignore`。进行中的回合不被打断由集成测试覆盖；插件安装由适配器命令行测试覆盖 |
| E2 | 已完成 | 见 git log | 2026-10-14 在测试主机（4 核 6G，Docker 26.1）上用真实 Runtime 镜像（T3 0.0.46 nightly、Claude Code 2.1.296、Codex 0.162.1）：`ogctl e2e-m1a accept` 在实例内验证 git（github.com）、npm、PyPI、Go 模块代理、Debian 源、模型供应商（Anthropic、OpenAI，未鉴权 401 即可达）均可访问，白名单外域名、直连 IP、元数据地址不可达；Admin Web 走查（经 SSH 隧道运行 `e2e:live`）通过；休眠 P95 2.2 秒、访问唤醒 P95 5.3 秒、`:wake` P95 6.3 秒（各 20 次，满足 < 15 秒）。复测：`E2E_RUNTIME_IMAGE=… E2E_ACCEPT=1 E2E_BENCH=20 E2E_BENCH_PATH=/ scripts/e2e-m1a.sh` |
| E3 | 已完成 | 见 git log | 新增 `spec-lifecycle-policy.md`、`guide-admin-tenant.md`、`guide-admin-platform.md`；更新 `arch-platform.md`（组件与"当前范围与限制"）、`arch-egress.md`、`spec-access-control.md`（M1b 负向验收）、`ops-deploy-compose.md`、`ops-local-dev.md` |

## 一、目标与完成标准

**目标**：补齐 P0 的治理能力，并建立 Admin Web，使租户管理员不再依赖 API 与命令行。

**完成标准**（PRD §17.1）：

1. PRD §10.2 中标注 P0 的 Admin Web 页面可用（范围见第二节）；
2. 实例出站默认拒绝并按白名单放行（Docker 目标）；
3. 空闲自动休眠与访问自动唤醒可用，Docker 目标休眠唤醒 P95 < 15 秒（G5）。

以上流程固化为 `make e2e-m1b`（在 `make e2e-m1a` 基础上扩展），在 CI 中运行；Admin Web 的关键流程用 Playwright 覆盖。

**负向验收（在 M1a 安全矩阵基础上新增）**：

| 场景 | 期望结果 |
| --- | --- |
| 实例直连任意外网 IP、访问白名单外域名、伪造 SNI | 失败，并出现在拦截记录中 |
| 访问云元数据地址（`169.254.169.254` 等） | 任何规则下都失败；不接受放行申请 |
| 访问私有地址段 | 默认失败；只有租户管理员的显式规则可以放行 |
| 项目管理员添加租户白名单之外的放行规则 | 进入待审批，审批前不生效 |
| 项目级密钥、项目自用 Skill / MCP 被其他项目使用或看到；项目停用的租户公用条目（含 Agent 插件） | 不可见、不下发 |
| 成员级密钥被其他成员（包括管理员）读取 | 任何接口都不返回明文；只注入所有者自己的实例 |
| 项目管理员访问 Admin Web 中项目以外的模块、管理其他项目 | 界面隐藏，接口 403 / 404 |
| 超级管理员以租户视图操作 | 全程审计；仍不能进入实例 |
| 访问休眠实例 | 触发唤醒（并发请求只唤醒一次），返回 `INSTANCE_WAKING`，不绕过平台层鉴权 |
| 进行中的 Agent 回合 | 不会被空闲休眠打断 |

## 二、M1b 的范围边界（2026-10-12 已确认）

M1b 的交付清单与 P0 清单（PRD §17.2）有交叉，部分能力依赖 M2 才有的基础设施（对象存储、快照、K8s）。按下表处理：

| 能力 | PRD 中的要求 | M1b 的处理方式（建议） |
| --- | --- | --- |
| Admin Web 页面 | §10.2 全部 P0 页面 | 全部 P0 页面在 M1b 提供；与 M2 能力相关的部分（K8s 接入向导与 API 直连、快照列表与重建按钮、对象存储与镜像仓库设置）在 M2 补上，M1b 中隐藏 |
| 实例操作 | P0：创建、启动、停止、休眠、唤醒、重启、删除、保持唤醒、钉住 | M1b 补齐休眠、唤醒、重启、保持唤醒、钉住 / 取消钉住；快照与重建在 M2 |
| 空闲判定 | §5.3.1 的 7 个条件 | M1b 实现条件 1（Gateway 的 WebSocket 连接数）、2（进行中的 Agent 回合，Runtime Agent 以 `orchestration:read` 读取）、4（终端前台进程）、6（保持唤醒）；条件 3（待处理审批）按策略处理；5（浏览器标签页）与 7（CPU 阈值）先保守地按"活跃"处理并在 M2 细化 |
| 生命周期策略 | §5.3.6 六级合并 | 实现 平台默认 < 租户 < 项目 < 执行目标 < 实例规格 < 实例 的合并与成员可调范围；平台默认值按 PRD v1.21：存活时间 120 分钟；租户管理员可设 10 分钟 – 30 天的任意时长（时长输入支持分钟、小时、天）；成员可调整自己实例的存活时间，最高不超过上级生效值；保持唤醒上限 49 小时；回收相关参数（`reclaim_after` 等）先存储与展示，回收本身在 M4 |
| 实例规格 | §10.2.6，含沙箱等级 | 租户自定义规格（替换 M1a 的内置规格），保留沙箱等级字段与调度过滤；Docker 上的 gVisor 为 P1（M5），M1b 中 Docker 目标只接受 `standard` |
| 三作用域密钥 | §6.5 | 租户 / 项目 / 成员三级密钥、实例绑定、注入 tmpfs；模型供应商增加"可用项目范围"并改为引用密钥；热加载为 P1 |
| 出站策略 | §8.6.7 | Docker 目标全部实现（Go 版 `opengent-egress`、内部网络、DNS 引流、SNI / Host 判定、IP / CIDR + 端口、预设、项目申请与审批、拦截记录 7 天、60 秒内生效）；K8s 在 M2 |
| Skill 与 MCP | §9.8 | 两级条目、下发方式、版本与 SHA-256、拉黑、成员按实例开关、Runtime Agent 同步（Claude Code、Codex 两个适配器）。Skill 包存在 PostgreSQL 中（单个包上限 10 MB），M2 迁移到对象存储 |
| Agent 插件 | §9.8（v1.22） | 只有租户公用一级（租户管理员）；登记版本时解析清单生成审查摘要，管理员确认后发布；新插件默认"可选"，项目可调整或停用，成员按实例选择；首批做 Claude Code 与 Codex 插件适配器，OpenCode 与 Cursor 在 S 系列开发期间调研（PRD 18.2 第 22、23 项）。插件包与 Skill 一样存在 PostgreSQL 中（上限 10 MB） |
| Agent 版本拉取与升级 | P0 第 6 项 | **不在 M1b**：Agent Package 分发依赖对象存储，与快照一起放在 M2；M1b 继续使用 Runtime 镜像预装的 CLI |
| 用量计量 | §6.9 采集为 P0 | 采集 `instance_running_seconds`、`vcpu_seconds`、`memory_gib_seconds`、`storage_gib_hours`、`wake_count`，按小时汇总；快照存储量在 M2；报表为 P1 |
| 审计 | §6.7 | 审计查询接口与页面（筛选、详情抽屉、跨租户审计）；导出为 P1 |
| i18n 与主题 | §10.4 | Admin Web 的 i18next 框架、zh-CN / en-US、明暗与 5 个色彩主题、租户品牌主色与对比度回退；用户偏好存入账号 |
| 事件流 | API `GET /events/stream` | 实现当前用户的实例状态 SSE，供唤醒进度、Admin Web 与 M3 客户端使用 |
| Admin Web 入口 | §7.2 | Gateway 在平台域名的 `/admin/` 下提供 Admin Web；M3 的用户 Web 上线前，`/` 跳转到 `/admin/` |
| SDK | §15.5（P1） | 为 Admin Web 生成 TypeScript SDK（`sdk/typescript`，`@opengent/sdk`，AGENTS.md §4.1 要求 Admin Web 通过它调用 API）；Go / Python SDK 仍在 M5 |

## 三、任务清单

任务编号用于提交信息与 PR 标题。每项任务都要求有对应的测试；新接口同时覆盖成功、无权限（403）与跨租户（404）。

### K：前置

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| K1 | TypeScript SDK：`openapi-typescript` + `openapi-fetch` 生成层、封装层（认证与令牌刷新、租户头、错误类型 `OpenGentApiError`、分页迭代、等待操作完成），纳入 `make gen` 与 CI 一致性检查 | Vitest 单元测试；对 `make dev` 环境的契约测试跑通登录与实例列表 | — |
| K2 | `GET /events/stream`：当前用户可见实例的状态变化（PostgreSQL LISTEN/NOTIFY 广播，AGENTS.md §3.4），支持断线续传 | 集成测试：状态变化在 1 秒内推送；跨租户事件不可见 | — |

### G：治理后端

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| G1 | 实例规格：租户自定义规格（CPU、内存、磁盘、沙箱等级、允许的目标类型、可用项目、默认规格），新租户写入默认规格 `standard-2c4g`；调度按沙箱等级过滤 | 等级低于租户最低沙箱等级时拒绝保存；实例创建只能选可用规格 | — |
| G2 | 生命周期策略：`lifecycle_policies` 六级合并（domain 层，表驱动测试）与成员可调范围；"生效策略预览"接口 | 合并规则覆盖全部层级组合 | G1 |
| G3 | 三级配额管理：租户成员默认配额与默认规格、项目配额、单个成员配额的读写接口；用量查询 | 修改后立即影响创建 / 启动的配额检查 | — |
| G4 | 三作用域密钥：`secrets`（租户 / 项目 / 成员，信封加密，只写不读）、实例绑定、Runtime Agent 注入 tmpfs 与环境变量；模型供应商增加可用项目范围并改为引用密钥 | 项目级与成员级密钥只注入有权的实例；明文不出现在接口、日志、审计中 | — |
| G5 | 审计查询：`GET /audit-logs`（时间、操作者、资源类型、动作、结果筛选，游标分页）与跨租户审计（超级管理员） | 只能看到本租户审计；超级管理员的跨租户查询本身被审计 | — |
| G6 | 租户设置与平台设置：租户品牌、默认语言与时区、安全策略（最低沙箱等级、是否允许成员自行添加 Skill / MCP）；用户偏好（语言、时区、主题）；平台管理（跨租户项目与用户列表、编辑套餐、系统设置的 P0 部分）；超级管理员"进入租户视图"的审计标记 | 每个接口有成功 / 403 / 404 用例 | — |
| G7 | 用量计量：状态变化事件与节点上报的卷用量写入原始事件，按小时汇总到 `usage_records`（原始 30 天、汇总 13 个月） | 与实例运行时长对账误差 < 1 分钟 | L1 |

### L：生命周期

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| L1 | 新操作：`:hibernate`、`:wake`、`:restart`、`:keep-awake`、`:pin` / `:unpin`；控制器的休眠（排空后停止）与唤醒（启动 + 就绪）阶段 | 状态矩阵测试已覆盖；集成测试覆盖每个操作 | — |
| L2 | 活跃度：Gateway 统计每实例 WebSocket 连接数；Runtime Agent 以只读会话读取 T3 编排状态（进行中的回合、终端前台进程），经控制面查询或上报 | 进行中的回合期间实例判定为活跃 | L1 |
| L3 | 空闲休眠：按生效的存活时间判定并发起休眠；修改存活时间对运行中实例立即生效；成员可见预计休眠时间 | 集成测试：空闲达到存活时间后休眠（测试中把租户策略的存活时间设为最小值 10 分钟，并用可注入时钟推进）；有回合时不休眠 | L2、G2 |
| L4 | 访问唤醒：Gateway 对 `hibernated` 实例触发唤醒（去重）并返回 `503 INSTANCE_WAKING` + 状态；唤醒失败返回 `INSTANCE_WAKE_FAILED` | 并发访问只唤醒一次；平台层鉴权不被绕过 | L1、K2 |
| L5 | G5 性能验收：测试主机上休眠唤醒 P95 | Docker < 15 秒（20 次以上采样） | L3、L4 |

### N：出站网络（Docker）

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| N1 | `opengent-egress`（`server/cmd/egress`）：DNS（只应答白名单域名，应答地址为代理自身，AAAA 返回空）、TLS SNI / HTTP Host 判定后转发、IP / CIDR + 端口规则；云元数据地址永不放行；私有地址段默认拒绝；拦截记录上报 | 单元与集成测试覆盖白名单内外域名、直连 IP、伪造 SNI、元数据地址 | — |
| N2 | Docker 网络改造：租户网络改为 `--internal`，每个节点一个出站代理容器同时接入租户网络与外网，实例 resolv.conf 指向代理；主机侧 nftables 作为补充的默认拒绝；本地开发的 bridge 模式在生产模式下拒绝启动 | 实例除经代理外无法出站；平台隧道不受影响 | N1 |
| N3 | 规则模型与下发：租户级 / 项目级规则（域名通配、CIDR、端口、允许 / 拒绝、有效期）、内置预设（模型供应商、Agent 端点、Git、包管理器、系统源）、60 秒内下发到节点 | 规则变更 60 秒内生效，不重启实例 | N1 |
| N4 | 项目申请与审批：项目管理员申请、租户管理员批准（可收窄或升级为租户级）/ 拒绝（必填原因）、站内信与邮件通知、到期前 1 天提醒、私有地址段风险提示 | 审批前不生效；全过程审计 | N3 |
| N5 | 拦截记录：保存 7 天，成员看自己实例的、管理员看本租户的 | 可按实例、域名、时间查询 | N1 |

### S：Skill、MCP 与 Agent 插件

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| S1 | 数据模型与接口：Skill（上传 zip / Git 仓库 + 提交，版本与 SHA-256）、MCP（stdio / 远程，配置版本）、Agent 插件（租户公用，上传 zip / Git 仓库 + 提交，版本与 SHA-256，清单解析出的审查摘要与发布确认，所需环境变量绑定租户级密钥）、租户公用与项目自用两级、下发方式（默认启用 / 可选 / 项目停用；插件默认可选）、状态（启用 / 停用 / 拉黑）、实例开关 | 两级可见性与下发方式的合并有表驱动测试；插件未确认的版本不下发 | — |
| S2 | 下发与同步：实例启动与变更时推送到 Runtime Agent；Claude Code 与 Codex 适配器写入 Skill 目录（只读、来源标记）与 MCP 配置托管段落（保留成员自行添加的条目）；Claude Code 与 Codex 适配器把选中的插件安装为平台托管的本地插件源并启用（不影响成员自行安装的插件）；调研 OpenCode 与 Cursor 的插件机制并记录结论；密钥只以环境变量引用出现 | 集成测试：启用、关闭、拉黑后实例内配置正确（含插件） | S1、G4 |
| S3 | 远程 MCP 与出站联动：启用远程 MCP，或发布声明了远程域名的 Agent 插件时，提示并由租户管理员确认加入白名单 | — | S1、N3 |

### W：Admin Web（`admin-web/`）

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| W1 | 脚手架：Vite+、React 19 + React Compiler、TanStack Router / Query / Table、Tailwind v4、shadcn（base-mira，与 t3code 令牌一致）、i18next（zh-CN / en-US，CI 检查键一致）、主题（明暗 × 5 个色彩主题、租户主色与对比度回退、无首屏闪烁）、`@opengent/sdk` 客户端、`make lint` / `make test` 接入 | 组件测试与 Playwright 冒烟测试在 CI 中运行 | K1 |
| W2 | 壳层与权限：登录与首次改密、侧边栏按角色可见、租户切换、⌘K 命令面板、通知、用户菜单、`useCan`、超级管理员的平台区与"进入租户视图"提示条 | 四种角色看到的菜单符合 §10.1 | W1 |
| W3 | 租户区页面：Dashboard、项目（列表、详情的各标签页）、用户、机器（目标、节点、接入向导，Docker）、实例（列表、详情、操作，无"进入实例"）、配置（实例规格、生命周期策略、配额、模型供应商与密钥、出站策略与审批队列、拦截记录）、Skill、MCP 与插件（含插件审查摘要与发布确认）、审计日志、租户设置 | 每个列表有空 / 加载 / 错误三态；关键流程有 Playwright 用例 | W2 及对应后端 |
| W4 | 平台区页面：平台概览、租户管理、全部项目、全部用户、套餐定义、Agent 目录与 Runtime 版本、跨租户审计、系统设置 | 同上 | W2 及对应后端 |

### E：收尾

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| E1 | `make e2e-m1b`：扩展 M1a 流程，加入出站（白名单内外、元数据地址）、项目申请审批、休眠与唤醒、密钥作用域、Skill / MCP / Agent 插件下发，以及第一节的负向验收 | CI 中通过 | 全部 |
| E2 | 测试主机验收：真实 Runtime 镜像下的出站（npm、git、模型供应商、Agent 端点）、休眠唤醒 P95、Admin Web 全流程 | 结果写入本文进度表 | 全部 |
| E3 | 运行时文档：`arch-egress.md`、`spec-lifecycle-policy.md`、`guide-admin-*.md`（租户管理员使用指南），更新 `arch-platform.md` 的"当前范围与限制"与相关 `spec-*` | 文档与代码一致 | 全部 |

## 四、推进顺序

```text
第 1 步（基础，可并行）：K1、K2、G1、G3、G5、G6、L1、N1
第 2 步（四条线并行）：
  ├─ 生命周期线：G2 → L2 → L3、L4 → L5；G7
  ├─ 出站线：N2、N3 → N4、N5
  ├─ 密钥与能力线：G4 → S1 → S2 → S3
  └─ 前端线：W1 → W2 → W3、W4（页面随对应后端逐个接入）
第 3 步（收尾）：E1 → E2、E3
```

每项任务单独提交并通过 CI 后再开始下一项；每一步结束时更新本文进度表。

**PR 策略**（已确认）：不再使用一个大 PR。第 1 步一个 PR；第 2 步的四条线各一个 PR（生命周期、出站、密钥与能力、前端），线内任务依次提交；第 3 步一个 PR。每个 PR 合并到 `main` 后，后续分支从最新的 `main` 开出；PR 描述列出包含的任务、接口变更与验收证据。

## 五、风险

| 风险 | 应对 |
| --- | --- |
| Runtime Agent 读取 T3 编排状态需要了解 T3 的内部接口，上游 nightly 可能变化 | L2 先做调研与适配测试，接口写入适配层；读取失败时按"活跃"处理（不误休眠）；纳入版本验证门禁 |
| 内部网络 + DNS 引流可能与部分 Agent CLI、包管理器不兼容 | M0 已验证 Codex、npm、git；E2 在真实镜像上覆盖 Claude Code、pip、Go modules；预设按实测拦截记录补充 |
| Admin Web 页面多、工作量大 | 页面随后端逐个接入，先做列表与核心操作；不阻塞后端任务 |
| 测试主机资源有限（4 核 6G） | P95 采样逐个实例进行；其余测试只起一个实例 |
| 唤醒耗时受 T3 首个请求初始化影响（M1a 实测约 10 秒） | L5 拆分各阶段耗时；必要时在私有镜像中预热（作为单独任务提出） |

## 六、已确认事项（2026-10-12）

1. 采用第二节的范围边界。
2. Agent 版本拉取与升级推迟到 M2（与对象存储、快照一起）。
3. Skill 包在 M1b 存在 PostgreSQL 中，单个包上限 10 MB；M2 迁移到对象存储。Git 仓库仍作为 Skill 的**来源**之一（PRD §9.8：仓库 + 固定提交），平台在登记新版本时拉取该提交的内容、计算 SHA-256 并保存，实例同步时只从平台取包。这样实例不需要访问 Git 托管、也不需要 Git 凭据，拉黑与离线实例的处理也与上传的包一致；因此 Git 不替代平台侧的存储，M2 只需要决定存储介质（对象存储）。
4. 生命周期默认值按 PRD v1.21（2026-10-12 再次调整）：存活时间默认 120 分钟；租户管理员可设 10 分钟 – 30 天的任意时长（例如 60 分钟、24 小时、30 天）；成员可以调整自己实例的存活时间，最高不超过租户管理员（及项目）设置的生效值；保持唤醒上限 49 小时。
5. TypeScript SDK 提前到 M1b（K1）。
6. Admin Web 位于 `/admin/`；M3 之前 `/` 跳转到 `/admin/`。
7. 按步骤 / 开发线分别提交 PR（见第四节）。
