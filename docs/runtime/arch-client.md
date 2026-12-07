# 成员客户端原理（双模式、OpenGent 线路、登录与更新）

> 状态：有效
> 最后核对：2026-12-07（R11 明确为默认拒绝外部 MCP 客户端认证与断言兑换，`/mcp` 保持挂载供实例内 Agent 使用每线程凭据）。此前 2026-12-02（基线提交 13de2009；补充共享实例目录 `InstanceDirectory`、环境别名作用域、桌面本地模式 T3 Connect / SSH 智能体自动安装、遥测默认关闭与统一语言设置）。此前 2026-11-06（D-098：本地模式经模型 API Key 使用平台模型）。此前 2026-11-05（M3 计划归档后更新引用）。此前 2026-10-26（第 5、6 项在测试机上以真实实例验收：制品退回镜像 CLI 的提示、模型变更需要重启的提示与“重启实例”、成员选择 Agent 版本后重启生效，见 plan-execution-runtime.md 6.1）。此前同日（t3code#63：成员在实例详情中为自己的实例选择 Agent 版本（租户打开“允许成员选择版本”时），确认事项 249、321–326）。此前 2026-10-25（t3code#62：已连接实例的警告——Agent 制品退回镜像 CLI、ACP Agent 未加入、组织模型变更需要重启——显示为输入框上方可关闭的提示，确认事项 271、299）。此前同日（t3code#60：网关专用模式尚无可用模型时，输入框不再显示上游的“启用 Provider”，改为组织模型的提示）。此前同日（t3code#59：描述符 `capabilities.opengent` 的 `modelsManaged` / `modelGatewayStatus`、“模型由组织管理”提示与模型列表热更新）。此前 2026-10-21（M6 A2：Qwen Code 包装脚本；t3code 93fa5b1b0b：R6 排空）
> 关联代码：t3code/apps/web/src/opengent/、t3code/apps/desktop/src/opengent/、t3code/apps/server/src/opengent/、t3code/packages/opengent-auth/、t3code/packages/opengent-instances/、t3code/packages/opengent-sdk/、server/internal/gateway/

需求来源为 PRD §11；实施计划见 `archive/plan-m3-client.md`（已完成）；Gateway 侧的鉴权见 `arch-gateway-auth.md`。客户端是 T3 Code 私有镜像以 `OPENGENT_REMOTE=1` 构建的版本；关闭该开关时行为等同上游。OpenGent 代码集中在各包的 `opengent/` 目录，上游文件只有薄接入点。

## 分发形态

| 形态 | 来源 | 模式 |
| --- | --- | --- |
| 用户 Web | Gateway 以 `http.web_root` 在平台域名 `/` 提供（制品 `t3-web-opengent-<版本>.tar.gz`，CSP 见 `arch-gateway-auth.md`） | 只有平台模式 |
| 桌面端 | electron-builder 安装包，`com.opengent.desktop`、`opengent://`（`ops-desktop-release.md`） | 平台模式 + 本地模式 |
| 实例 Runtime | 同一镜像构建的 `t3` CLI，安装在 Runtime 镜像中，`T3CODE_OPENGENT_PLATFORM=1` 启动 | — |

## 登录与令牌（C3、P1）

- `@opengent/auth` 的 `PlatformSession` 持有 Access Token，到期前刷新；并发刷新只发一次（单飞），SDK 收到 401 时经同一传输层刷新后重试一次。
- 用户 Web：Refresh Token 在 `__Host-og_refresh` Cookie 中；多个标签页用 Web Locks 串行刷新。
- 桌面端：主进程完成系统浏览器登录（授权码 + PKCE，`opengent://auth/callback`），Refresh Token 用 Electron `safeStorage` 加密保存，渲染进程只经 `window.opengentDesktop` 桥取得 Access Token。
- 登录新账号时移除其他账号留下的实例环境；退出时先结束平台会话，再移除本账号的实例环境与 Gateway 路由。

## OpenGent 线路（C2、C1、P5）

1. 进入实例：按需唤醒 / 启动 → `POST /instances/{id}:connect` 取得 `environment_url` 与配对链接 → T3 的 `connectPairing` 完成配对 → 设为当前环境。
2. 之后对 `{实例}.{env_domain}` 的 HTTP 请求由 fetch 包装附加 `X-OpenGent-Authorization`（只对 `:connect` 登记过的来源附加，被拒绝时刷新令牌重试一次）；WebSocket 升级在 T3 申请自身票据时同步取一次性 `og_ticket` 附加到 URL。
3. 客户端不依赖 `og_gw` Cookie；Gateway 对只有 Cookie 的写请求与 WebSocket 升级返回 403（D-038）。
4. 实例列表、平台项目与实时事件由 `@opengent/instances` 的 `InstanceDirectory` 按 `(userId, tenantId)` 会话共享（#483）：合并 `GET /events/stream`（SSE）与定时轮询（稳定态 60 秒、过渡态 10 秒，流断开时靠轮询兜底；每次列表刷新分配单调请求序号，`resync` 或更新的刷新发起后自动丢弃更早的在途列表响应，防止已转移实例被旧响应放回目录）；侧边栏、实例详情与警告提示共用同一目录，事件流与轮询观察到实例变为运行中时触发 T3 的重连唤醒，不等待退避计时。
5. 已连接实例的警告（确认事项 271、299，t3code#62）：控制面只以 `instance.warning` 事件报告、不保存在实例上的 `agent_package_unavailable`（内置 Agent 没有用上制品，使用镜像中的 CLI）、`acp_agent_unavailable` / `acp_install_failed`（ACP Agent 没有加入实例）与 `model_restart_required`（组织的模型变更需要重启），在平台模式下显示为输入框上方提示栈中的 warning 提示，不阻塞发送。客户端由当前环境反查配对的实例，用成员已有的平台令牌读取该实例最近的事件（`GET /instances/{id}/events?type=instance.updated&type=instance.warning`，只有所有者与管理员可读；他人共享给自己的实例读不到，不显示），再跟随实例列表已经打开的事件流（同一进程内转发，不另开连接）。只显示当前这次运行的警告：实例进入启动类状态（`pending` / `provisioning` / `starting` / `waking` / `restarting` / `rebuilding`）时清空之前的提示，同一 Agent 再次报告时替换。只用代码、原因代码与 Agent / 版本名组织中英文文案，不显示事件中的自由文本 `message`。提示可关闭（本次应用会话内按事件序号记住，之后再次报告会重新出现）；`model_restart_required` 带“重启实例”，确认后调用 `:restart`，就绪事件触发重连。`no_model_route` 不在这里重复：输入框已按描述符的 `modelGatewayStatus` 提示没有可用模型。本地模式没有 Gateway，不读取也不显示。
6. 成员选择 Agent 版本（确认事项 249、321–326，t3code#63）：租户的 Agent 制品策略打开 `member_version_choice` 时，所有者的实例详情中出现“Agent 版本”，每个可以改用制品的内置 Agent（Claude Code、Codex）一个选择框。数据来自成员可读的 `GET /instances/{id}/agent-versions`（`getInstanceAgentVersions`，所有者、项目管理员与租户管理员可读）：开关、选择是否对这个实例起作用（`applies` / `not_applied_reason`：镜像 CLI 或没有对象存储、Runtime 不支持制品、机器不是 Docker / SSH）、每个 Agent 的当前选择、“组织默认”解析到的版本，以及已发布并与实例下次启动的 Runtime（有待生效的 Runtime 版本时取它）兼容的版本（`ready` 表示已有就绪制品）。开关关闭、旧平台或无权读取时不显示。保存时整体替换（`PUT /instances/{id}/agent-versions`），“组织默认”即不选择；之后不再提供的已保存选择仍显示并标“已不再提供”。选择在实例下次启动、唤醒或重启时生效；运行中的实例保存后提供“重启实例”（与 `model_restart_required` 提示相同的确认与 `:restart`）。选择不起作用时面板说明原因，仍允许保存。创建实例对话框不提供选择（创建前不知道实例的 Runtime），创建后在详情中选择再重启。本地模式没有这个面板。

## 双模式与数据分区（C20、C10）

- 桌面端始终运行本地服务端，不使用上游 `localEnvironmentEnabled`。模式保存在本地存储中，切换只改变显示：不重载、不退出登录、不断开另一模式的连接，另一模式的回合继续运行。
- 实例环境配对时登记归属 `[平台地址, 用户 ID]`。`visibleEnvironmentCatalogAtom` 只过滤界面使用的环境目录：本地模式显示未登记的环境，平台模式只显示当前账号的环境；连接目录与订阅本身不受影响。
- 通知复用上游的回合完成与等待审批通知；来自当前未显示模式的通知标注来源模式，点击时先切换模式再打开线程。
- 系统设置（主题、语言、快捷键等）两种模式共享：语言统一在"设置 → 通用 → 显示"中配置，本地与平台模式共用同一 i18n 运行时（`zh-CN` / `en-US`，D-113）。
- 环境别名按本地模式与平台账号隔离存储在本地客户端，同一环境的多条连接线路共用别名。
- 桌面端本地模式临时开放 T3 Connect（浏览器与平台模式及实例 Runtime 仍关闭，D-108）；桌面端本地模式在已连接且具备环境管理权限的 SSH 环境上选择 Claude Code 或 Codex 时，若检测到 CLI 缺失或 Codex 架构包损坏，自动触发远程用户态安装并复检（自定义 CLI 路径除外）。
- 遥测（D-112、D-113）：OpenGent 构建默认关闭遥测（`opengentTelemetryEnabled=false`，未开启前不写匿名安装 ID），仅桌面端内置本机环境可在"设置 → 通用 → 隐私"中主动开启；平台实例无论设置如何始终不发送遥测，Web 中继追踪与移动端崩溃报告在 OpenGent 构建中关闭。
- 本地模式使用平台模型（D-098）：桌面端已登录平台时，本地模式 Providers 设置中的"使用 OpenGent 模型"为所选环境（本机或 SSH 环境）签发模型 API Key，写入 `opengent-claude` / `opengent-codex` 两个 Provider 实例（`t3code/apps/web/src/opengent/localPlatformModels.ts`）：Claude Code 用 `ANTHROPIC_BASE_URL`、`ANTHROPIC_AUTH_TOKEN`（敏感变量，由本地服务端存入密钥存储）与 `ANTHROPIC_MODEL`；Codex 用 `setupMode=existing` 与 `-c model_providers.opengent.*` 启动参数，Key 在 `OPENGENT_API_KEY`。Key 的 ID 存在明文变量 `OPENGENT_MODEL_KEY_ID`，再次应用或移除时据此吊销旧 Key。模型列表来自 `GET /me/model-keys/models`。环境本身不受平台管理。

## 实例内的平台模式限制（R4、R6、R7、R8、R11、C7）

Runtime 在平台模式（`T3CODE_OPENGENT_PLATFORM=1`）下通过环境描述符的 `capabilities.opengentPlatform` 告知客户端，并在服务端执行限制，客户端隐藏入口只是体验。描述符另带 `capabilities.opengent`（只在平台模式出现，不含 Key、路由组与后端字段）：`modelsManaged`（模型列表由组织管理）、`modelGatewayStatus`（`ready` 经模型网关、`pending` 网关专用但暂无可用模型、`off` 来自模型供应商，取自 `T3CODE_OPENGENT_MODEL_GATEWAY`）与兼容旧客户端的布尔 `modelGateway`；客户端据此在模型选择器底部显示“模型由组织管理”、在智能体设置中说明模型变更何时生效、`pending` 时在输入框提示暂无可用模型（实例没有任何可用 Provider 时，输入框的提示按钮与占位文字也改为组织模型的说明，不显示上游的“启用 Provider”）。运行中平台改写的模型列表经设置文件监视推送给已连接的客户端，不需要重连。

| 限制 | 服务端 | 客户端 |
| --- | --- | --- |
| 目录浏览只允许 `/workspace` 与家目录（R4） | 浏览 RPC 解析符号链接后校验根目录，返回 `roots` | 浏览从 `/workspace` 开始 |
| 不安装 / 升级 CLI、不自更新（R7） | 相关 RPC 拒绝 | 隐藏入口 |
| 不允许个人订阅登录（R8） | 认证 RPC 拒绝；镜像中的包装脚本拒绝 `login`（`runtime/bin/`；Qwen Code 另拒绝 `auth`，并由系统级设置强制 API Key 方式），og-init 定期清理凭据文件 | 隐藏入口 |
| 外部 MCP 客户端默认拒绝（R11） | `/mcp` 保持挂载供实例内 Agent 使用每线程凭据；`T3CODE_MCP_ENDPOINT=1` 才启用外部 MCP 客户端认证与断言兑换 | — |
| 休眠 / 停止前排空（R6） | 只在平台模式注册 `/api/opengent/drain`（`environment:maintain`）：排空期间在派发入口拒绝发送消息与委派任务（已有回执的重放除外），带首条消息的新建线程在创建线程前即被拒绝；排队的回合不在排空期间启动（outbox 中的 `provider-turn.start` 保持待执行，恢复后按原顺序启动）；等 outbox 中执行中与已到期的副作用完成后返回；15 分钟租约，重启清除 | 发送失败时显示服务端消息（"This instance is stopping. Send the message again after it resumes."） |
| 智能体设置只读（C7） | 拒绝修改 `providerInstances`（Runtime Agent 直接写 `settings.json`，不受影响） | 只读展示智能体、版本与模型 |
| Workspace 上传（C8） | `projects.writeFile` 的分块上传：只在平台模式、限于两个根目录、拒绝 `..` 与符号链接、单文件 100 MB、`link(2)` 发布不覆盖、空闲 5 分钟回收 | 上传文件 / 文件夹 |

## 桌面端更新（D3、P4）

- 构建时 OpenGent 安装包写入 generic 更新源（占位地址），electron-builder 照常生成 `latest*.yml` 与 blockmap，不检查 GitHub。
- 主进程在知道平台地址后读取公开的 `GET /api/v1/desktop-releases/policy`（启动、每小时、唤醒时），按通道（默认 stable，上游的 nightly 对应 beta）`setFeedURL` 到策略中的 `update_url`（相对地址按平台地址解析）。
- 推荐 / 最低版本为空表示不限制；读取失败或未加载时不阻止任何请求。低于最低版本时，平台请求与实例连接被拒绝并显示强制更新界面；本地模式不受影响。
