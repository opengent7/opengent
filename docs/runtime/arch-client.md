# 成员客户端原理（本云共存、云端环境连接源、登录与更新）

> 状态：有效
> 最后核对：2026-12-29（同步 §7.5 / §10 真机在线实测结论：主仓收口成员密钥/能力环境变量纵深保护、待吊销实例启动期 `await_ready` 会话吊销与 ACP 目录同步入队；标注 2 项 `t3code` 子模块待修复边界）
> 关联代码：`t3code/apps/web/src/opengent/`、`t3code/apps/desktop/src/opengent/`、`t3code/apps/server/src/opengent/`、`t3code/packages/opengent-auth/`、`t3code/packages/opengent-instances/`、`server/internal/gateway/`、`server/internal/lifecycle/`、`server/internal/runtimeagent/`

需求来源为 PRD §11；实施计划见 `archive/plan-m3-client.md`（已完成）；Gateway 侧的鉴权见 `arch-gateway-auth.md`。客户端是 T3 Code 私有镜像以 `OPENGENT_REMOTE=1` 构建的版本；关闭该开关时行为等同上游。OpenGent 代码集中在各包的 `opengent/` 目录，上游文件只有薄接入点。

## 分发形态

| 形态 | 来源 | 环境形态 |
| --- | --- | --- |
| 用户 Web | Gateway 以 `http.web_root` 在平台域名 `/` 提供（制品 `t3-web-opengent-<版本>.tar.gz`，CSP 见 `arch-gateway-auth.md`） | 纯云端环境 |
| 桌面端 | electron-builder 安装包，`com.opengent.desktop`、`opengent://`（[dev-desktop-release.md](dev-desktop-release.md)） | 本机（第一环境）+ 云端环境共存（受管纯云端包通过 `isLocalEnvironmentDisabled()` 禁用本机） |
| 实例 Runtime | 同一镜像构建的 `t3` CLI，安装在 Runtime 镜像中，`T3CODE_OPENGENT_PLATFORM=1` 启动 | — |

## 登录与令牌（C3、P1、W1）

- `@opengent/auth` 的 `PlatformSession` 持有 Access Token，到期前刷新；并发刷新只发一次（单飞），SDK 收到 401 时经同一传输层刷新后重试一次，并在接收令牌及重放请求前核对 `(sub, sid)`，收到 `409 SESSION_CHANGED` 或身份变化时立即终止旧请求并经 `opengent-auth` 广播触发同源重载。
- 用户 Web：Refresh Token 在 `__Host-og_refresh` Cookie 中；同源浏览器配置文件共享单一平台账号（以 Cookie 最后一次成功登录为准，身份变化重载同源成员 Web 与 Admin Web；并行多账号使用不同浏览器配置文件）；多标签页通过一致锁顺序（先 `runCookieAuth` 后 Web Locks `opengent:platform-refresh`）串行刷新/注销/登录，登出哨兵绑定 `loginGen`（`409 SESSION_CHANGED` 不误锁新登录）；SSO v1 经一次性 `_og_sso_nonce` 校验受控回跳，SSO v2（`auth.sso_flow_v2`）支持 `__Host-og_sso` 浏览器绑定两段提交与强制 `nonce` 校验 + `expected_sid` 防串号。
- 桌面端：主进程完成系统浏览器登录（授权码 + PKCE，`opengent://auth/callback`，最终提交纳入串行信号量），Refresh Token 与云端凭据按键独立加密保存（Electron `safeStorage`），渲染进程仅经 `window.opengentDesktop` 桥访问；离线登出先持久化清空本地会话并在写盘失败时明确上报。
- 显式登出或切换账号前弹确认框告知云本隔离及未移除本机/个人 SSH 模型 API Key 的计费归属（提供「管理 API Key」入口）：本机组织模型条目携带非敏感属主标记 `OPENGENT_MODEL_KEY_OWNER`；退出登录默认勾选（可取消）在 `session.signOut()` 前移除并尽力吊销本机条目（离线仅警告不阻断），切换账号强制清理旧账号本机条目并由 `useDropOtherAccounts` 剥离异账号残留；旧账号全部云端环境经 W1 账本与 30 天墓碑从连接目录与本地 `og1:` 分区存储清除，**桌面端本机第一环境、本机草稿与个人远程环境零影响**。

## 云端环境连接源与 OpenGent 线路（D-147、W1–W5）

1. **双流并集发布（`PlatformConnectionSource`）**：`apps/web/src/connection/platform.ts` 通过 `mergePlatformRegistrations(localStream, cloudStream)` 将桌面本机注册流与云端注册流求并集后再交给上游连接注册表；任一侧失败、登出或网络抖动都不影响另一侧。
2. **实例目录、W1 只读内容核验与会话冷启复用 / ENV-8（D-151）**：`@opengent/instances` 的 `InstanceDirectory` 按 `(userId, tenantId)` 合并成员自有实例、`kind=share` 有效分享与 `GET /events/stream`（断流轮询兜底）；`CloudConnectionManager` 对目录与本机缓存索引并集逐个执行只读 `GET /api/v1/instances/{id}/content-access`（带 `X-OpenGent-Content-Access: 1` 支持头；`access=share` 要求非空 `grant_id`），W1 账本读写前跨标签页合并状态。对「W1 已授权 + `running` + `environment_id_pending === false`」的云端环境：桌面端直接复用 OS 加密存储中有效的 30 天 T3 Bearer 会话（零 `:connect` 调用，距到期 ≤ 24h 时主动经 `:connect?wake=false` 刷新），Web 端云 Bearer 仅驻留内存并清理历史 `localStorage` 遗留键；连接监督器报告 `blocked(authentication)` 时触发 ENV-8 自动淘汰旧凭据重配（60s 冷却、最多 3 次，耗尽后连接设置页展示手动「重新连接」）；进入非运行态时 `setEnabled(false)` 停止重连、切到只读本机缓存历史视图，零被动唤醒（D-141；注：当前 `t3code` 子模块直达线程路由 `/$envId/$threadId` 已验证可只读展示本机缓存，根路由 `/` 与侧边栏展示休眠缓存线程列表需独立 `t3code` PR 补齐 `cacheStore.loadShell()` 消费）。控制面在转移或待吊销会话的实例启动时，于 `await_ready` 确认 T3 就绪且策略一致后、切换 `running` 之前执行会话吊销并做 `LockInstance` 竞态防线，确保旧会话在对外可达前清零。
3. **Gateway 路由与凭据**：对云端环境 origin 的 HTTP 请求由 fetch 包装附加 `X-OpenGent-Authorization`（origin 表由 `InstanceDirectory` 派生，不再单独持久化）；WebSocket 升级附加一次性 `og_ticket`（支持 owner / share / break-glass）。
4. **按需自动创建、提交前预览与 W5 幂等恢复（D-151）**：登录与启动阶段**绝不静默创建**云端环境；`AddEnvironmentDialog` 首卡显式「新建云端环境」以 `forceCreate: true` 新增独立环境（默认不传 `instance_class` 由服务端取租户默认规格）；Web 空状态一键开始、`CommandPalette` 在云端添加项目与 `BranchToolbar` 草稿切云端等按需入口在执行前展示复用（含唤醒预计秒数）或默认新建结论并支持切换团队空间/改选候选，受账号/租户/项目隔离的 W5 24 小时幂等意图账本保护，并在 `QUOTA_EXCEEDED` 时按 `details.{quota, scope}` 区分并发休眠自愈与总实例/存储配额管理引导。等待就绪或唤醒期间草稿严格保留、绝不自动发送（`useSwitchDraftToCloud` 锁定发起草稿上下文，`threadOutbox` 具备 `allowAutoSendOnReconnect` 护栏）。
5. **已连接环境告警与成员自助**：`instance.warning` 告警、旧单连接模型供应商运行时变更产生的持久 `model_restart_required_at`（连接设置页展示「模型配置重启后生效」与一键「重启」）、W2 唤醒预计耗时（`wake_estimate_seconds`）、W3 `[唤醒并继续]`（复用 `Idempotency-Key` 并跟踪 `type=rebuild`）、Agent 版本选择及 D-131 Provider 开通审批申请均基于共享 `InstanceDirectory` 与 `CloudConnectionManager` 驱动。

## 本云共存与跨信任域护栏（D-147）

- **零模式切换器**：已移除 `OpengentModeChoice`、`OpengentModeSwitcher`、`desktopMode` 与互斥 `environmentScope` 过滤。桌面端离线/未登录即可直接使用本机第一环境；登录 OpenGent 账号后云端环境并入同一工作区。合规通过服务端资源流向策略与企业纯云端构建（Web / MDM `isLocalEnvironmentDisabled()`）保障。
- **界面布局与术语**：成员端统一称**本机（第一环境）**、**云端环境**、**团队空间**与**项目**（工作目录）；完整云端环境管理行位于 `/settings/connections`（`<OpengentCloudEnvironmentRows />` 复用 `<EnvironmentRow>`），侧边栏底部保留单行轻量 `<OpengentCloudSidebarSlot />` 状态胶囊 + Popover；原生 `AddEnvironmentDialog` 通过薄插槽注入首卡云端环境创建表单。
- **四项跨信任域护栏**：
  1. 侧边栏项目分组 `logicalProjectKey` 按信任域（`unmanaged` vs `opengent:<tenantId>`）隔离，本机与云端克隆同一 Git 仓库分列显示不合并；
  2. `useDraftEnvironmentRouting` 禁止跨信任域自动负载均衡；
  3. `openPullRequestLink` 禁止跨信任域 `lendHostProject` 借用；
  4. `peerLinks`、`LinkedEnvironmentsSettings` 与 `EnvironmentsMap` 排除云端环境参与 peer-linking；输入框常驻 `<OpengentEnvironmentBadge />`（`本机` / `云端 · <团队空间>`）。
- **独立本机开关与本机组织模型**：桌面个人环境的 T3 Connect 改为独立显式开关（默认关闭，云端环境与 `isLocalEnvironmentDisabled()` 强制关闭，D-147 修订 D-108）；D-098“使用 OpenGent 模型”在本机/个人环境直接可用，无需切模式，并与云端 `PlatformProviderSettings` 共用 `OpengentOrgModelSummary` 统一展示组织模型。
- **非阻塞更新提示**：当客户端版本低于平台最低要求时，`OpengentUpdateGate` 仅挂起 `opengentCloudBridge` 云端连接源并展示内联/浮动更新条，**绝不全屏锁死桌面本机第一环境**。
- 遥测（D-112、D-113）：OpenGent 构建默认关闭遥测（`opengentTelemetryEnabled=false`，未开启前不写匿名安装 ID），仅桌面端内置本机环境可在"设置 → 通用 → 隐私"中主动开启；平台实例无论设置如何始终不发送遥测，Web 中继追踪与移动端崩溃报告在 OpenGent 构建中关闭。

## 实例内的平台模式限制（R4、R6、R7、R8、R11、C7）

Runtime 在平台模式（`T3CODE_OPENGENT_PLATFORM=1`）下通过环境描述符的 `capabilities.opengentPlatform` 告知客户端，并在服务端执行限制，客户端隐藏入口只是体验。描述符另带 `capabilities.opengent`（只在平台模式出现，不含 Key、路由组与后端字段）：`modelsManaged`（模型列表由组织管理）、`modelGatewayStatus`（`ready` 经模型网关、`pending` 网关专用但暂无可用模型、`off` 来自模型供应商，取自 `T3CODE_OPENGENT_MODEL_GATEWAY`）与兼容旧客户端的布尔 `modelGateway`；客户端据此在模型选择器底部显示“模型由组织管理”、在智能体设置中说明模型变更何时生效、`pending` 时在输入框提示暂无可用模型（实例没有任何可用 Provider 时，输入框的提示按钮与占位文字也改为组织模型的说明，不显示上游的“启用 Provider”）。运行中平台改写的模型列表经设置文件监视推送给已连接的客户端，不需要重连。

| 限制 | 服务端 | 客户端 |
| --- | --- | --- |
| 目录浏览只允许 `/workspace` 与家目录（R4） | 浏览 RPC 解析符号链接后校验根目录，返回 `roots` | 浏览从 `/workspace` 开始 |
| 不安装 / 升级 CLI、不自更新（R7） | 相关 RPC 拒绝 | 隐藏入口 |
| 个人订阅登录默认拒绝，支持按白名单显式开启（R8 / D-129 / D-131） | 默认拒绝所有个人订阅认证 RPC、包装脚本拒绝 `login`/`auth` 并由 `og-init` 定期清理凭据；当平台与租户双层开关均启用并下发 `OPENGENT_PERSONAL_LOGIN_DRIVERS` 保留环境变量时，仅对白名单内驱动放行个人订阅登录（见 [spec-opt-in-switches.md](spec-opt-in-switches.md)） | 未放行驱动隐藏入口；已放行驱动显示个人登录入口 |
| 外部 MCP 客户端默认拒绝（R11） | `/mcp` 保持挂载供实例内 Agent 使用每线程凭据；`T3CODE_MCP_ENDPOINT=1` 才启用外部 MCP 客户端认证与断言兑换 | — |
| 休眠 / 停止前排空（R6） | 只在平台模式注册 `/api/opengent/drain`（`environment:maintain`）：排空期间在派发入口拒绝发送消息与委派任务（已有回执的重放除外），带首条消息的新建线程在创建线程前即被拒绝；排队的回合不在排空期间启动（outbox 中的 `provider-turn.start` 保持待执行，恢复后按原顺序启动）；等 outbox 中执行中与已到期的副作用完成后返回；15 分钟租约，重启清除 | 发送失败时显示服务端消息（"This instance is stopping. Send the message again after it resumes."） |
| 智能体设置只读（C7） | 拒绝修改 `providerInstances`（Runtime Agent 直接写 `settings.json`，不受影响） | 只读展示智能体、版本与模型 |
| Workspace 上传（C8） | `projects.writeFile` 的分块上传：只在平台模式、限于两个根目录、拒绝 `..` 与符号链接、单文件 100 MB、`link(2)` 发布不覆盖、空闲 5 分钟回收 | 上传文件 / 文件夹 |

## 桌面端更新（D3、P4）

- 构建时 OpenGent 安装包写入 generic 更新源（占位地址），electron-builder 照常生成 `latest*.yml` 与 blockmap，不检查 GitHub。
- 主进程在知道平台地址后读取公开的 `GET /api/v1/desktop-releases/policy`（启动、每小时、唤醒时），按通道（默认 stable，上游的 nightly 对应 beta）`setFeedURL` 到策略中的 `update_url`（相对地址按平台地址解析）。
- 推荐 / 最低版本为空表示不限制；读取失败或未加载时不阻止任何请求。低于最低版本时，仅挂起云端连接源并显示非阻塞更新提示，桌面端本机第一环境始终照常工作。
