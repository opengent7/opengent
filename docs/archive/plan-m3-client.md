# M3 执行计划：用户前端（T3 Code 改造版 Web 与桌面端）

> 状态：已完成
> 最后核对：2026-11-05（全部任务完成，移入 archive；有效内容在 `runtime/guide-member-client.md`、`runtime/arch-client.md`、`runtime/ops-desktop-release.md`）。此前 2026-10-26（D1、D2 当前自签名方案与 D-087：主仓库 main `3fe1e41f`；镜像 main `bc33db4c05`；其余项保留原核对记录）
> 关联代码：t3code/、server/api/openapi.yaml、server/internal/gateway/、server/internal/auth/、server/internal/oginit/、server/internal/runtimeagent/、runtime/Dockerfile、admin-web/

本文把需求文档（`prd-opengent.md` v1.31）§17.1 中的 M3 阶段拆成可执行的任务。需求与验收口径以 PRD 为准（§11 用户前端、§7.3 / §7.4 平台身份与唤醒、§6.2 / §6.5 凭据），工程约定以 `AGENTS.md` 为准；T3 Code 子模块内的修改同时遵循 `t3code/AGENTS.md` 与上游工具链（Effect 4、`vp`、pnpm）。M0 的源码调研与实测结论见 `research-t3code-poc.md`（第 3、4.7、4.8 节），M1a / M1b 的平台现状见 `docs/runtime/`。

前置阶段：M0（已完成）；联调依赖 M1a（已完成），实例管理、休眠唤醒与 Skill / MCP 依赖 M1b（已完成）。

## 〇、进度

| 任务 | 状态 | 提交 | 备注 |
| --- | --- | --- | --- |
| P1 | 已完成 | 见 git log | 桌面端登录：`/admin/native-login` 页面 + `POST /auth/native/authorizations` / `POST /auth/native/token`（授权码 + PKCE，授权码只存哈希、2 分钟、一次性，绑定 S256 挑战值与 `auth.native_redirect_uris`；不匹配即作废，重放吊销已开始的会话） |
| P3 | 已完成 | 见 git log | 实例响应增加 `hibernate_at`（运行中实例的预计休眠时间，与 `:effective` 一致）；成员读取自己的配额沿用 `GET /tenants/{tenant}/members/{user}/quota` |
| P4 | 已完成 | 主仓库 PR #29 | Gateway 本地目录下载（GET / HEAD、YAML 不缓存、安装包长期缓存）；桌面版本登记与公开通道策略 API；超级管理员在系统设置编辑推荐 / 最低版本。客户端消费与强制更新随 D3；打包安装的 0.0.45 → 0.0.46 经平台更新源自动升级已由产品负责人验证（见 E2 桌面端）。更新源已在 M2 S5 改为对象存储（主仓库 PR #84，`ops-desktop-release.md`）。当前采用 D-087 自签名方案，已有更新证据见 D3 |
| R0 + R12 | 已完成 | 镜像 `m3/step-1` | T3：`T3CODE_OPENGENT_PLATFORM=1` 时启动不签发、不打印配对凭据；og-init 启动 T3 时固定设置该变量（不可被覆盖），按行过滤保留为兜底。2026-10-14 测试主机上 `TestRealRuntimeImage`（镜像安装 R-B 的归档）通过，直接检查 T3 自身输出 |
| R-B | 已完成 | 见 git log | 制品经私有镜像仓库分发：`make t3-publish` 发布 `registry.cn-hangzhou.aliyuncs.com/opengent/t3code:<子模块提交>`，CI 用 `make t3-fetch` 按 gitlink 拉取，不需要私有源码仓库权限（2026-10-14 决定）。`make t3-runtime`（`scripts/build-t3-runtime.sh`）在构建容器中从 t3code 子模块构建 Linux CLI 归档：版本对齐（`<上游标签>.og-<提交>`）→ JS bundle → 单可执行文件（Node 26）→ resource-monitor → 归档 + 冒烟测试；需要代理时 `T3_BUILD_PROXY` 只用于许可证数据与 crates.io 下载。linux-arm64（本机）与 linux-x64（测试主机，`DOCKER_HOST=ssh://…`）均已构建；Runtime 镜像按架构安装归档，没有归档时退回 npm 上游包（`/opt/t3/SOURCE` 记录来源） |
| C0 | 已完成 | 镜像 `m3/step-1` | `OPENGENT_REMOTE=1` → `import.meta.env.VITE_OPENGENT_REMOTE`（`apps/web/src/opengent/mode.ts`）；`@opengent/sdk`（主仓库 SDK 的构建产物，`make t3code-sdk` 同步、`CHECK=1` 校验）、`@opengent/auth`（PKCE、桌面登录地址与回调解析）、`@opengent/instances`（实例状态 → 连接阶段） |
| D1 | 已完成（产品负责人确认） | [主仓库 PR #341](https://github.com/opengent7/opengent/pull/341)；[镜像 PR #64](https://github.com/opengent7/t3code/pull/64)（均已合并） | `OPENGENT_REMOTE=1` 时：electron-builder 使用 `com.opengent.desktop`、产品名 OpenGent、`opengent://`、不带上游更新源；运行时使用独立的用户数据目录、AppUserModelId、Linux 窗口类与桌面项。未签名包已构建并核对身份：macOS arm64（Info.plist：`com.opengent.desktop`、OpenGent、`opengent`）、Linux x64 AppImage / deb（`opengent.desktop`：可执行文件 `/opt/OpenGent/opengent`、`StartupWMClass=opengent`、`x-scheme-handler/opengent`）。Linux x64 AppImage 2026-10-25 在家用测试机容器（Xvfb）中启动并完成平台模式验收（修复运行时 URL 处理项缺 `opengent://`，镜像 #61）。macOS 安装后启动验证通过（2026-10-14：修复 `@cursor/sdk` 依赖的 zod@3.25.0 缺少 dist 导致内置服务端崩溃、未签名构建整体 ad-hoc 签名、内置服务端默认 T3 home 改为 `~/.opengent/desktop` 不再使用用户的 `~/.t3`，镜像 PR #2）；品牌内容已随 C13 合入。2026-10-26 打包修复已合并；主仓库子模块指向 `315cbc6b27`，该提交已包含在镜像 `main`（合并提交 `bc33db4c05`）中：恢复 Windows PFX 自签名入口、NSIS `opengent://` 注册及卸载保护、实际产品名探针与 macOS 图像生成修复；以下构建与验证基于 rebase 前镜像 `1bdb9bcbba`：114 项聚焦测试、类型检查、定向 lint 与两架构配置 schema 通过，rebase 后未重跑。Windows x64 已在真实 Windows 10 x64 主机（2026-10-26，VS Build Tools 17.14、MSVC 14.44）用 `scripts/desktop-dev-signing.ps1 Build -Arch x64` 构建出 `OpenGent-0.0.45-x64.exe`（141.4 MB），Windows 载荷校验通过，Authenticode 签名者 `OpenGent Dev Signing`、带时间戳，信任状态为预期的"根证书不受信任"；产品负责人于 2026-10-26 在该机安装并测试，反馈"没有问题"（口头确认，未逐项留存注册表、`opengent://` 回调的输出）。Windows arm64、macOS x64：成功（按产品负责人 2026-10-26 的指示确认）。本次状态以人工确认为依据，本轮未新增构建、真机运行或自动化测试记录；此前 macOS x64 的 App / ZIP 身份与 x64 架构核对、App 自签名及 `codesign --verify --deep --strict` 已有通过记录。D1 据此标记已完成。Windows 注册表项、系统浏览器登录的 `opengent://` 回调及升级 / 卸载后的注册行为仍未留存逐项输出；本次确认不新增这些测试记录。D2 当前自签名方案已完成，CI 与各平台细项执行证据独立记录，见 D-087 与桌面发布手册 |
| C13 | 已完成 | 镜像 PR #3；镜像 `b0379eb14f` | `OPENGENT_REMOTE=1` 构建的图标（`assets/opengent`，由 SVG 导出 macOS / Linux / Windows / Web 图标）、包名 `opengent`、描述 / 主页 / 作者、Linux synopsis / maintainer、`.deb` 的 AppStream metainfo（`com.opengent.desktop`）与 `/usr/share/doc/opengent/copyright`（MIT LICENSE）、macOS 权限说明文案；应用内名称、侧边栏标识，"关于"中以"基于 T3 Code（MIT）"替换 T3 的隐私政策链接。Linux arm64 包核对：控制文件与 `.desktop` 均为 OpenGent，除 metainfo 中的致谢外无上游品牌。之后补齐对话中的回复署名与桌面端首次启动向导的标识（`b0379eb14f`） |
| C3 | 已完成 | 镜像 `145a9f6a5f`、PR #15 | `@opengent/auth` 的 `PlatformSession`（单飞刷新、到期前刷新、SDK 的 401 刷新也走传输层）；Web 用 `__Host-og_refresh` Cookie（Web Locks 串行跨标签刷新）；桌面端主进程完成系统浏览器登录（P1）、Refresh Token 用 safeStorage 加密保存（无真实钥匙串时只在内存）、串行轮换、登出吊销，渲染进程只拿 Access Token。平台 Web 登录前置（密码、租户 SSO、初始密码提示、租户选择，跳过 T3 首次配对向导）；桌面端在账户菜单中可选登录。本地平台上以 Playwright 验证登录、刷新恢复、登出；可见的登出与切换账号（镜像 PR #15）。桌面端系统浏览器往返已在 E2 桌面端（开发模式）中验证，打包安装后的往返细项证据独立记录 |
| C2 / C1 / C9 | 已完成 | 镜像 `edb5829a67`、`8367ac4f5f`；主仓库 PR #28 | OpenGent 线路：实例请求附加 `X-OpenGent-Authorization`（被 Gateway 拒绝时刷新一次），WebSocket 在 T3 申请自身票据时同步取 `og_ticket`；只对 `:connect` 返回的 `{实例}.` 来源附加平台令牌。进入实例：按需唤醒 / 启动 → `:connect` → T3 自身配对 → 打开环境；登出移除该账号的实例环境。侧边栏"我的实例"（按项目分组）。本地平台 + 真实 Runtime 镜像验证：进入、刷新重连、休眠唤醒、停止后启动、登出清理。联调发现并修复 Gateway CORS（预检放行 T3 的 traceparent / b3 / 编排协议头；转发响应不再重复 `Access-Control-Allow-Origin`）。C9："我的实例"跟随平台事件流（`GET /events/stream`，轮询退为兜底），实例回到运行中时立即重连，不等退避计时器；唤醒 / 启动阶段在实例行中显示（镜像 #27） |
| C5 | 已完成 | 镜像 `2837ab6bf2`、`0403e07257`；主仓库 `38b0f01` | "我的实例"每行的操作菜单（按状态：唤醒、休眠、重启、停止、启动、重试、保持唤醒 1/4/8/24 小时或取消、删除（二次确认，可撤销）、撤销删除；升级 / 快照 / 重建 M2 前隐藏）；创建实例（名称、项目、项目可用的规格与机器，配额与冲突显示平台的本地化消息）；详情与设置（状态、规格、预计休眠时间、保持唤醒截止、最近活跃，存活时间在策略允许范围内可调）；平台模式落地页与空列表引导创建。本地平台 + 真实 Runtime 镜像以 Playwright 验证。重命名使用平台新增的 `PATCH /instances/{instance}`，重名显示平台的本地化冲突消息；实时状态随 C9，密钥与能力面板随 C18 / C19 |
| D2 | 已完成（自签名方案） | 主仓库 `m3/step-2`、PR #341；镜像 `m3/d2-dev-signing`、PR #64 | 2026-10-26 确认当前桌面交付采用自签名（D-087，取代 D-037 的临时过渡口径）。macOS 使用独立钥匙串中的稳定自签身份，Windows 使用自签证书进行 Authenticode 签名，Linux 发布 `SHA256SUMS` 与 GPG 签名。当前自签名交付范围已按产品负责人确认完成。已有构建与安装证据见 D1，自签名安装包的自动更新证据见 D3；CI 签名流水线及各平台细项执行证据独立记录，本轮未新增 CI 执行或测试结果。正式公共可信证书与公证为后续可选扩展，不再是当前前置条件；手册见 `docs/runtime/ops-desktop-release.md` |
| P2 | 已完成 | 主仓库 PR #29 | Gateway 以 `http.web_root` 提供用户 Web（`OPENGENT_REMOTE=1` 构建）：制品构建增加 `t3-web-opengent-<版本>.tar.gz`，Gateway 镜像经 `T3_ARTIFACT` 从制品镜像取出；用户 Web 的 CSP（内联脚本按哈希、`connect-src` / `frame-src` 只放行实例地址），Admin Web 与 API 保持严格 CSP；没有构建产物时首页仍跳转 `/admin/`。本地以 Playwright 验证：登录、进入实例，0 个 CSP 违规。当前子模块提交的制品 `t3code:93fa5b1b0b` 已发布；E2（Web）在测试主机上使用 Gateway 提供的用户 Web |
| P5 | 已完成 | 见 git log | 只有 `og_gw` Cookie 时只允许 GET / HEAD，写请求与 WebSocket 升级一律 403（D-038，取消 D-023 的同源例外）；Gateway 单元测试与 `TestConnectAndGatewayAuth` 集成测试覆盖实例自身来源、其他来源、缺少 Origin 与 WebSocket 升级 |
| C7 | 已完成 | 镜像 PR #17 | 平台实例的智能体设置只读（智能体、版本、模型），隐藏安装 / 升级、路径、启动参数、环境变量、自定义模型与订阅登录；Runtime 拒绝修改 `providerInstances`。2026-10-15 本地平台真实实例（Runtime `og-9b2a683993`）验证 |
| C6 / C8 | 已完成 | 镜像 PR #21、#22 | 文件夹浏览从 `/workspace` 开始，只提供 `/workspace` 与家目录，根目录外不能添加；新建工作区（空目录 / Git 克隆）；分块上传文件 / 文件夹（只在平台模式、限两个根目录、拒绝 `..` 与符号链接、单文件 100 MB、不覆盖、空闲 5 分钟回收）。2026-10-15 真实实例验证：浏览根目录、上传、重复上传被拒、新建工作区并打开 |
| C18 / C19 | 已完成 | 镜像 PR #19 | 实例能力面板（来源、方式、版本、按实例开关）；个人设置（资料、语言、时区、外观；成员密钥只写；登录设备与撤销）。平台接口缺口：无强制下发方式与插件审查摘要、无 Git 专用密钥类型、`UserPreferences` 无通知偏好与实例默认设置。2026-10-15 本地平台验证 |
| C20 / C10 | 已完成（开发模式） | 镜像 PR #16、#18、#27 | 桌面端侧边栏与设置中切换模式，不重载、不退出、不断开另一模式；实例环境按 `[平台地址, 用户]` 登记，界面按模式过滤；跨模式通知标注来源并点击切换；首次启动选择模式（`90724cb1a2`，欢迎页遮挡问题由镜像 #27 修复）。2026-10-16 开发模式下实机验收通过（见 E2 桌面端）；macOS 是否实际展示通知无法在自动化中确认，打包安装后的通知复核证据独立记录 |
| D3 | 已完成 | 镜像 PR #20 | generic 更新源，按平台策略 `setFeedURL`；空版本不限制、策略失败不阻止；低于最低版本只阻止平台模式。打包安装的 0.0.45 → 0.0.46 自动升级已验证（自签名包） |
| E3 | 已完成 | 主仓库 PR #33 | `guide-member-client.md`、`arch-client.md`（t3code a255ee691c 起有效） |
| E2（桌面端） | 已完成（开发模式） | 镜像 PR #27；主仓库 PR #40 | 2026-10-16 以开发模式从源码运行桌面端（不打包安装，开发用户数据目录 `opengent-dev`），由 Playwright Electron 驱动，对本地平台与真实模型（gpt-6-luna）验收 §11.4.4：网络中断 15 秒后约 12.5 秒恢复且回合完成；关闭后重开仍登录并看到完整结果；休眠后进入显示"唤醒中"，4–7 秒回到上次线程；重启显示"重启中"，约 5 秒恢复并可继续对话；桌面端与 Web 同时看到同一线程的流式输出；离开期间审批请求保留并发出"Approval needed"通知（是否由 macOS 实际展示无法在自动化中确认）；平台会话被吊销后引导重新登录且未发送的输入保留；侧边栏切换本地 / 平台模式不重启、不退出，平台回合继续。修复：首次启动 T3 欢迎页遮挡模式选择、桌面平台模式空实例缺少"无项目开始"、唤醒文案（镜像 #27）；开发模式来源 `t3code-dev://app` 的本地 CORS 配置（#40）。自动更新由产品负责人在打包安装的 0.0.45 → 0.0.46 上验证通过。Supervised 模式命令执行问题按 D-043 修复（镜像 #25） |
| E2（Web） | 已完成（测试主机） | 主仓库 PR #36、#37；镜像 PR #23、#24、#25 | 2026-10-15 测试主机（4 核 6 GB，Runtime `og-a255ee691c`，真实模型 gpt-6-luna 经供应商）用户 Web 验收，客户端在本机经 SSH 隧道访问（ICMP 往返约 221 ms，隧道 HTTP 往返 P50 266 ms）。通过：网络抖动 15 秒（显示"…is offline / Reconnect"，恢复后回合不中断，40/40 行）；多设备同一线程同时看到进行中状态与结果；关闭客户端 45 秒后重开看到完整结果；休眠实例进入时显示"正在连接…"，10 秒就绪；重启时显示"重启中"与"is reconnecting"，16 秒恢复且可继续对话；等待审批时离开再回来审批仍在；平台会话被吊销后 3 秒内回到登录页；空闲 17 分钟后令牌静默刷新（无登录提示）。延迟：终端回显 P50 261 ms / P95 285 ms（与网络往返持平）；浏览器标签页按键到画面更新 P50 336 ms / P95 531 ms（含 Chrome 渲染与 100 ms 帧节奏）。修复：终端 Wasm 被 CSP 拦截（#36）；Runtime 缺 Chrome 依赖、Chrome 沙箱（#37）；浏览器标签页的预览流不带 `og_ticket`（镜像 #23）。当时未通过的四项已修复：唤醒后回到上次的线程、强制重新登录保留未发送的输入、平台实例只提供并默认使用平台配置的模型（未配置的模型直接拒绝，不再重试约 6 分钟）（镜像 #24）；Codex / Cursor 在实例内不再嵌套命名空间沙箱（D-043，镜像 #25）。前两项已在 E2 桌面端（本地平台）验证。这四项 2026-10-17 先在本地平台（`og-93fa5b1b0b`）、后在测试主机（见下）随 E1 全部场景通过；系统通知在无头浏览器下无法验证。2026-10-17 测试主机升级为 Docker 29.9.1、默认路由出站（nftables），Runtime `og-93fa5b1b0b`、真实模型：E1 全部场景与 R6 / R13 / C12 单项运行全部通过；全量连续运行中新建工作区偶尔超过 60 秒（实例上积累大量工作区与线程且经约 270 ms 往返的隧道），辅助函数已输出对话框内容以便定位。修复：终端输入等 `terminal.write` 帧确认后再回车（避免焦点落在抽屉容器或输入框）；`host-firewall=off` 遗留 nftables 表挡住 internal 网络（主仓库 #48）。系统通知在无头浏览器下无法验证 |
| R8（镜像与 og-init） | 已完成 | 主仓库 `m3/step-2` | Runtime 镜像的 `/opt/opengent/bin/{claude,codex}` 包装脚本拒绝 `login` / `setup-token` / `auth login`（中英文提示），其他命令交给原始命令行；og-init 让 agent 的 PATH 以 `/opt/opengent/bin` 开头，并以 agent 身份每分钟删除订阅凭据（`~/.claude/.credentials.json`、含 ChatGPT tokens 的 `~/.codex/auth.json`，只含 API Key 的保留），日志只记文件名。T3 侧隐藏订阅登录入口已合入镜像 `main`（`15fc2097e1`，见下一行） |
| R4 / R7 / R11（含 R8 的 T3 部分） | 已完成 | 镜像 `15fc2097e1` | `T3CODE_OPENGENT_PLATFORM=1` 时：R4 只允许在 `/workspace` 与 HOME 下浏览与搜索（规范化路径、解析符号链接与 `..`），终端与 Agent 不受影响；R7 拒绝 CLI 安装 / 升级与服务端自更新，Agent 可执行文件优先从 `/opt/opengent/bin` 解析；R8 拒绝订阅登录与凭据转移，Web / 桌面 / 移动端隐藏入口；R11 只有 `T3CODE_MCP_ENDPOINT=1` 时才注册 MCP 端点。R4 已在 C6 / C8 与 `member-web.spec.ts`（浏览 `/etc/` 被拒）中验证；R7、R11 的负向验收在 `TestRealRuntimeImage` 中对真实 T3（平台模式）执行：`t3 update` 被拒绝、`/mcp` 未注册（404），2026-10-17 通过 |
| C12 | 已完成 | 镜像 `3f2d6493d2` | `OPENGENT_REMOTE=1` 构建与平台实例 Runtime 不请求 T3 自己的服务：Web 无 Clerk、T3 Connect 中继与中继追踪，欢迎向导去掉匿名使用提示；桌面端无 Clerk 桥与通行密钥，本地与 WSL 后端关闭统计；服务端在读取匿名身份前关闭 PostHog，不生成 `anonymous-id`。`member-web.spec.ts` 检查用户 Web 不请求 PostHog、Clerk、T3 Connect / relay，并记录访问过的外部域名；2026-10-17 本地平台与测试主机均通过 |
| R6 | 已完成（本地平台） | 镜像 PR #28；主仓库 PR #46 | T3 平台模式 `/api/opengent/drain`（`environment:maintain`）：排空后在派发入口拒绝发送消息与委派任务（回执重放除外），带首条消息的新建线程在创建前被拒绝，排队的回合保留在 outbox 中、恢复后启动，outbox 中无执行中 / 已到期副作用即返回（默认 20 秒，最多 60 秒），内存状态 + 15 分钟租约，重启清除；og-init `issue_drain_session`，Runtime Agent `POST /v1/drain`；控制器在停止 / 休眠 / 删除 / 重启的第一阶段 `drain_before_stop` 尽力排空，失败或超时只记 Warn 后照常停止（D-044）。2026-10-17 本地平台真实 Runtime（`og-93fa5b1b0b`）与真实模型验收（`member-runtime-sync.spec.ts`）：回合执行命令期间休眠，唤醒后回到同一线程、休眠前已显示的内容全部保留、同一线程继续新回合；连续 5 次中 4 次通过，1 次失败在等待模型开始执行命令（200 秒内未开始，非排空问题）。`TestRealRuntimeImage` 经 Runtime Agent 排空真实 T3 返回已完成；恢复意外停止的实例时跳过排空（#46） |
| R13 | 已完成（本地平台） | 镜像 PR #29；主仓库 PR #46 | og-init 热同步后计划内容（不含版本）有变化时，以 agent 身份写入 `~/.t3/opengent/provider-config-reload`；平台模式 T3 每 2 秒读取，内容变化时 Provider 会话空闲即重建（无回合立即释放，忙碌的回合结束后释放），下一回合经恢复路径续接原会话并加载新配置，进行中的回合不受影响（D-045）。单元测试覆盖空闲 / 忙碌 / 平台模式关闭；`TestRuntimeProcessesInHardenedContainer` 覆盖内容变化才写信号。2026-10-17 本地平台真实 Runtime 与真实模型验收：线程打开期间推送新 Skill，实例不重启，同一线程的下一回合使用该 Skill（`member-runtime-sync.spec.ts`） |

## 一、目标与完成标准

**目标**：成员不再使用"未改造的 T3 Web + 配对链接"，而是用 OpenGent 改造版的 Web 与桌面端登录平台、管理并进入自己的实例；桌面端同时保留上游的本地模式。M0–M3 完成即首个可用版本（PRD §17.2）。

**完成标准**（PRD §17.1）：

1. PRD §11.4.4 的断线与恢复场景全部通过（Web 与桌面端各跑一遍，在真实实例上）：

   | 场景 | 期望 |
   | --- | --- |
   | 网络抖动（< 30 秒） | 显示"重连中"，自动重连并补齐线程状态，回合不中断 |
   | 关闭浏览器 / 桌面端 | 回合在实例内继续；再次打开后看到完整结果 |
   | 实例已休眠 | 进入即显示唤醒进度，就绪后自动进入上次的线程 |
   | 实例重启 | 显示"实例正在重启"，完成后自动重连 |
   | 多设备同时打开 | 各端实时看到同一线程的流式输出与状态 |
   | 等待审批时离开 | 收到通知；回来后审批请求仍在 |
   | 平台登录过期 | 刷新令牌后静默重连；刷新失败时引导重新登录，不丢失未发送的输入 |

2. 签名的桌面安装包（macOS dmg、Windows NSIS、Linux AppImage）可以安装，并能从 OpenGent 更新源自动更新（PRD §11.9）。

用户 Web 流程固化为 `make e2e-m3`（在 `make e2e-m1b` 的 Compose 环境上运行改造版用户 Web 的 Playwright 用例），只在开发机或测试主机按需运行，不接入 GitHub Actions / CI；桌面端另用 Electron Playwright 验收。需要真实 T3 与模型的部分在测试主机验收，失败结果按实际证据记录，不因已有实现而计为通过。

**负向验收**：

| 场景 | 期望结果 |
| --- | --- |
| 平台模式下在实例内登录个人 Claude / ChatGPT 订阅 | 入口不可见；包装脚本拒绝登录子命令；凭据文件被检测并删除（R8） |
| 平台模式的线程、环境凭据在本地模式中出现，或反之 | 不可见、不迁移（§11.4.6） |
| 平台登出 | 只清除该平台账号分区的数据，本地模式不受影响 |
| 平台 Refresh Token 落在 IndexedDB、localStorage 或日志中 | 不允许；桌面端只存系统钥匙串，Web 只用 `__Host-` Cookie |
| 实例日志（stdout / stderr）中出现配对凭据、会话正文、提示词 | 不允许（R12） |
| 客户端访问实例时绕过平台层鉴权（直连实例地址、只带 T3 会话） | 失败（M1a 安全矩阵保持有效） |
| 平台模式请求上游第三方服务（PostHog、Clerk、T3 Connect） | 无此类请求（C12） |
| 客户端版本低于 Runtime 要求的最低版本 | 阻止连接并提示更新（§11.9） |
| `OPENGENT_REMOTE=0` 构建 | 行为与上游一致（用于对比回归，§11.6） |

## 二、M3 的范围边界（2026-10-14 已确认）

| 能力 | PRD 中的要求 | M3 的处理方式（建议） |
| --- | --- | --- |
| 客户端形态 | 用户 Web（P0）、桌面端（P0）、移动端（P1） | 只做用户 Web 与桌面端；移动端在 M5 |
| 用户 Web 地址 | Gateway 在 `https://{domain}/` 分发（§11.1） | Gateway 以 `http.web_root` 提供 T3 改造版 Web 的构建产物，`/` 不再跳转到 `/admin/`；Admin Web 保持在 `/admin/` |
| 实例操作（C5） | 进入、唤醒、休眠、重启、停止、升级、快照、重建、删除、保持唤醒、重命名、设置 | 已有接口的全部提供；升级、快照、重建依赖 M2，客户端先隐藏，M2 完成后打开 |
| 能力协商（C11、R10） | R10 是 P1 | 不改环境描述符；客户端版本与 Runtime 版本的兼容判断用平台接口（Runtime 版本的 `min_client_version` 与新增的客户端版本接口） |
| 受信签发方（R9） | P1 | 不做；继续使用 `:connect` 取配对凭据再兑换 T3 会话（§7.3） |
| 下载目录（C8 打包 zip） | P1 | 不做；只做"上传到 Workspace" |
| 客户端 i18n（§11.8） | P0 方案 1：只翻译 OpenGent 新增界面 | 新增包使用与 Admin Web 相同的 zh-CN / en-US 文案约定，T3 原有界面保持英文；与 `plan-t3code-i18n.md` 的进展对齐（见第六节） |
| 主题 | 沿用 T3 外观设置；新增界面用同一套设计令牌 | 同左；租户品牌主色不作用于客户端（待确认） |
| 更新源（§11.9） | 更新清单与安装包放在对象存储 | 对象存储在 M2 引入。M3 中 Gateway 从本地目录（Compose 数据卷）分发 `/downloads/desktop/{channel}/`，M2 后改为对象存储；SaaS 的 `updates.{domain}` 随 M2 部署 |
| D-023 的同源例外 | M3 前允许只有 Cookie 的实例写请求来自实例自身来源 | 客户端改用 OpenGent 线路（请求头 + 票据）后收紧为 PRD 的严格规则，记一条新决策 |

## 三、任务清单

任务编号用于提交信息与 PR 标题。每项任务都要求有对应的测试；新接口同时覆盖成功、无权限（403）与跨租户（404）。T3 子模块中的改动用构建期开关 `OPENGENT_REMOTE=1` 编入。

### P：平台侧前置（主仓库）

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| P1 | 桌面端登录：系统浏览器完成账号密码 / 租户 OIDC 登录后经 `opengent://` 深链回到应用（授权码 + PKCE，一次性、短时效，只能兑换一次），兑换得到 Access Token 与 body 方式的 Refresh Token | 授权码重放、PKCE 不匹配、过期均失败；深链参数中不出现令牌 | — |
| P2 | 用户 Web 分发：Gateway 以 `http.web_root` 提供改造版 Web（单页应用，平台 CSP），`/` 不再跳转；Gateway 镜像内构建 T3 Web（`OPENGENT_REMOTE=1`） | Admin Web 不受影响；两套前端都没有 CSP 违规 | C0 |
| P3 | 成员接口补齐：我的实例按项目分组所需字段、预计休眠时间、成员可见的配额摘要、实例的 Skill / MCP / 插件状态（已有接口核对后补齐） | 每个接口成功 / 403 / 404 | — |
| P4 | 客户端版本：`desktop_releases`（版本、通道、平台、文件、SHA-256、分批比例）、更新清单接口与 `/downloads/desktop/{channel}/` 分发；超级管理员设置各通道推荐版本与最低版本（Admin Web 系统设置） | electron-updater 能按通道取到清单；低于最低版本时客户端被阻止连接 | — |
| P5 | 收紧 D-023：平台模式客户端全部经 OpenGent 线路后，只有 Cookie 的实例写请求改为一律拒绝 | M1a 安全矩阵与新规则的集成测试 | C2 |

### R：实例内 Runtime（`t3code/apps/server` 与 Runtime 镜像）

M1a / M1b 已经在不修改 T3 的前提下完成了 R1（只监听回环）、R2（og-init 代签）、R3（目录）、R5（活跃度，D-030）与 R7 的模型列表部分；剩余：

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| R4 | 文件系统 RPC 的可浏览根目录限定为 `/workspace` 与 `HOME`（Runtime 设置项，平台模式开启） | 浏览 `/etc` 等目录被拒绝；终端不受影响 | — |
| R6 | 排空：管理接口进入排空后拒绝新的 run，等待在途事件与 outbox 提交后返回；Runtime Agent 在休眠 / 停止前调用，再发送 SIGTERM | 排空期间新 run 被拒绝；休眠后恢复的线程无丢失事件 | — |
| R7 | 补齐：禁用 Runtime 内的 CLI 安装、升级与 `t3 update` 自更新；CLI 路径指向 `/opt/opengent/bin` | 相关入口与 RPC 在平台模式下不可用 | — |
| R8 | 平台模式禁止订阅登录：Runtime 设置隐藏入口；镜像中的 Agent 包装脚本拒绝登录子命令；Runtime Agent 检测并删除订阅凭据文件 | 负向验收第一项 | — |
| R11 | MCP 端点默认关闭，由 Runtime 设置控制 | 默认不可访问 | — |
| R12 | 平台模式下跳过启动时的配对签发与打印（替代 og-init 的按行过滤） | 启动日志中没有凭据；og-init 的过滤保留为兜底 | — |
| R13 | Skill / MCP / 插件变更后，在 Provider 空闲时重建 Agent 会话加载新配置，不打断进行中的回合 | 集成测试：推送后新回合使用新配置，进行中的回合不受影响 | — |
| R0 | 平台模式开关：上述行为由一个 Runtime 设置（或环境变量）统一打开；镜像默认平台模式 | `OPENGENT_REMOTE=0` 时行为与上游一致 | — |
| R-B | Runtime 镜像改为安装从私有镜像源码构建的 `t3`：在 Linux 构建容器中按上游 `build-cli-archive.ts` 构建 linux-x64 / arm64 CLI 归档（单可执行文件、Web 客户端、resource-monitor、node-pty 等外部依赖），`runtime/Dockerfile` 从归档安装，不再用 npm 上的上游包。与 D1 共用构建流程 | 真实 Runtime 镜像集成测试通过，启动日志中没有配对凭据（R12） | R0 |

### C：客户端（`t3code/packages/opengent-*` 与 §11.7 的扩展点）

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| C0 | 骨架：新增 `packages/opengent-auth`、`packages/opengent-instances`；构建期开关 `OPENGENT_REMOTE`；`@opengent/sdk` 作为 API 客户端接入 T3 工作区；关闭时与上游构建一致 | 上游测试在开关关闭时全部通过 | — |
| C3 | 平台登录与会话：Web 用平台 Cookie（`__Host-og_refresh`）；桌面端走 P1 的系统浏览器流程，Refresh Token 存系统钥匙串（主进程）；令牌刷新、过期后静默重连；多租户选择；未分配项目的提示 | 登录过期场景通过；令牌不进入 IndexedDB / 日志 | C0、P1 |
| C2 / C9 | OpenGent 线路：在 `client-runtime` 新增线路类型，附加 `X-OpenGent-Authorization`、WS 升级前取 `og_ticket`、处理 `INSTANCE_WAKING` 等响应；连接状态增加唤醒中（进度）/ 已休眠 / 已停止 / 重启中，唤醒就绪后立即重连；首次连接调用 `:connect` 取配对凭据并兑换 T3 会话，兑换失败重新 `:connect` | 抖动、休眠、重启三个恢复场景通过 | C3 |
| C1 / C4 | 环境来源与模式分区：平台模式环境列表 = 我的实例（事件流实时更新）；IndexedDB 环境目录按模式 / 平台账号分区（独立适配层包裹 `apps/web/src/connection/storage.ts`）；两组连接同时在线，界面按模式过滤；隐藏配对、添加环境、T3 Connect、Tailscale、SSH 与 M0 列出的设置项 | 数据隔离与登出两项负向验收通过 | C2 |
| C5 | 实例管理：侧边栏"我的实例"（按项目分组）与实例管理页；创建向导（项目、规格、机器）；唤醒、休眠、重启、停止、删除（可撤销）、保持唤醒、重命名、存活时间设置（显示生效值与预计休眠时间）、密钥绑定；配额提示；状态横幅；首次登录无实例时引导创建 | 组件测试 + Playwright | C1 |
| C6 | 远程 Workspace：经 T3 文件系统 RPC 浏览 `/workspace`（R4）；新建 Workspace（空目录 / Git 克隆） | Playwright | C2、R4 |
| C7 | Provider 设置只读：显示平台安装的 Agent 与版本、平台写入的模型；隐藏安装、升级、路径、启动参数、环境变量、自定义模型与订阅登录入口；模型 Key 引导到个人设置 | 负向验收第一项（界面部分） | C1、R8 |
| C8 | 上传到 Workspace | Playwright | C6 |
| C10 | 通知：复用回合完成、等待审批通知；双模式同时有后台回合时标注来源模式 | 等待审批场景通过 | C1 |
| C12 | 遥测与第三方服务：平台模式移除 PostHog、Clerk、T3 Connect 登录、匿名使用提示与 `anonymous-id`；本地模式默认关闭遥测 | 网络请求检查（Playwright） | C0 |
| C13 | 品牌：名称、Logo、关于页；保留 MIT 版权与许可声明 | 视觉检查 | C0 |
| C18 | 实例的 Skill / MCP / 插件面板：来源与下发方式、按实例开关（平台接口）、可选插件的审查摘要、托管条目只读 | Playwright | C5、P3 |
| C19 | 个人设置（§11.4.5）：个人模型 Key（成员级密钥）、Git 凭据、实例默认设置、通知偏好、登录设备、语言与时区；与平台偏好同步（§10.4） | Playwright | C3 |
| C20 | 模式选择与切换（§11.4.1、§11.4.6、§11.10，仅桌面端）：首次启动选择模式；侧边栏与设置页切换，不重启、不退出登录；本地服务端常驻（不用 `localEnvironmentEnabled`）；按模式清除数据 | 切换不打断另一模式的回合 | C1 |

C14（终端）、C15（浏览器标签页）复用上游，只在验收中检查经 Gateway 与隧道的延迟与带宽。

### D：桌面端分发（§11.9）

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| D1 | **已完成（2026-10-26，产品负责人确认）**：打包配置：应用 ID、名称、图标、`opengent://` 协议注册；macOS arm64 / x64、Windows x64 / arm64、Linux AppImage x64；关闭上游更新地址（C11） | 三个平台都能本地打包运行 | C13 |
| D2 | **已完成（自签名方案）**：自签名交付：macOS 稳定自签身份；Windows 自签 Authenticode；Linux SHA-256 与 GPG 签名；本地材料在权限受限目录 / 独立钥匙串，CI 材料在密钥库（D-087） | 签名完整性与身份校验通过，按系统信任提示允许后可安装、启动并自动更新；CI 执行结果另行留存 | D1、构建环境与自签名材料 |
| D3 | 自动更新：electron-updater 指向 P4 的更新源，`stable` / `beta` 通道、分批比例；登录后从平台读取更新源，未登录用官方更新源，可在设置中关闭；低于最低版本时强制更新 | 完成标准第 2 项 | D1、P4 |

### E：收尾

| 编号 | 任务 | 完成标准 | 依赖 |
| --- | --- | --- | --- |
| E1 | **已完成（本地平台）**：`member-web.spec.ts` 覆盖成员 Web 核心流程与负向检查；`member-recovery.spec.ts` 覆盖 PRD §11.4.4：短时断网恢复、双客户端同线程、关闭后重开、休眠唤醒并返回最后线程、打开期间重启、审批保留并执行、会话撤销后保留草稿、终端（无 CSP 违规，记录回显 P50 / P95）、浏览器标签页（等待 T3 首次下载 headless Chrome，记录按键到画面 P50 / P95）；`E2E_M3_LONG=1` 可选验证静默刷新。2026-10-16 对本地平台（main + Runtime `og-4f89687633`、真实模型）全部通过（静默刷新为可选项未运行）；运行中发现并修复了生命周期操作冲突中止事务的问题（主仓库 #44）。只在开发机或测试主机按需运行，不进 CI。2026-10-17 在本机新建 Compose 环境跑 `make e2e-m3`（Runtime `og-93fa5b1b0b`、真实模型）：10 通过、1 跳过（可选的静默刷新）、1 失败后重跑通过（R6，见上）；修正终端用例在线程草稿抢回焦点时把命令发进输入框的问题。桌面端：`member-desktop.spec.ts`（Playwright Electron，开发模式）覆盖首次启动选择平台模式、系统浏览器原生登录、进入实例完成回合、本地 / 平台模式往返不重启不重载（C20）、关闭重开仍登录并回到上次线程、退出登录；2026-10-17 对测试主机平台（经 SSH 隧道）连续两次 5/5 通过；发现并修复平台模式下本地环境的 Agent 升级提示遮挡界面（镜像 #30）。打包桌面端：`member-desktop-gateway.spec.ts`（`E2E_DESKTOP_APP`，平台模式 + 模型网关，#309）——2026-10-25 打包桌面端真实验收 `PASS`（家用测试机 Debian 12 容器、Xvfb，`OPENGENT_REMOTE=1` 打出的 Linux x64 AppImage，Docker 目标平台按 main 构建，t3code 制品 `1e2b40397a`，真实 OpenAI 兼容供应商作为自有连接，`admin-web/e2e-live/member-desktop-gateway.spec.ts` 连续两次 4/4）：系统浏览器登录（Chromium 完成 `/admin/native-login`，`opengent://` 回调经 `gio open` 交给应用登记的 URL 处理项，第二个实例转交给已运行的应用）；实例列表；进入实例时描述符 `capabilities.opengent` 为 `{modelGateway: true, modelsManaged: true, modelGatewayStatus: "ready"}`，Codex 与 Claude 的模型选择器都列出路由组，经 `/m/` 完成真实回合（账本只有 `model_gateway` 行）；保持连接时发布第二个路由组，约 2 秒出现在模型选择器中，Electron 进程与渲染进程不变，同一线程用新模型完成回合；休眠后点击实例唤醒并回到同一线程、历史回复仍在。验收中发现 AppImage 运行时写的 URL 处理项没有登记 `opengent://`，Linux 上系统浏览器登录无法回到应用，已修复（t3code#61）。| 在开发机或测试主机以真实 Runtime / 模型通过 Web 与 Electron 场景并补齐通知证据；不在 GitHub Actions / CI 运行 | 全部 |
| E2 | 测试主机验收：真实 Runtime 镜像与模型下的 §11.4.4 全部场景、终端与浏览器标签页经隧道的延迟、签名安装包的安装与自动更新 | 结果写入本文进度表 | 全部 |
| E3 | 运行时文档：`guide-member-client.md`（成员使用指南）、`arch-client.md`（双模式、线路、存储分区、登录与令牌）、`ops-desktop-release.md`（签名、发布、更新源）；更新 `arch-gateway-auth.md`（P5）、`arch-platform.md` 的"当前范围与限制" | 文档与代码一致 | 全部 |

E1 本地验证（2026-10-16，复用 `localhost:8080`）：最后一次全量运行 **7 通过 / 2 失败 / 1 跳过，12.0 分钟**。其中审批用例原先要求模型逐字回显标记；改为验证审批前文件不存在、重新打开后审批仍在、批准后真实文件创建，定向复测 **1 通过，34.2 秒**。合并本次全量与修正后的定向证据，当前覆盖结论为 **8 项已通过 / 1 项产品问题阻塞 / 1 项长 TTL 跳过**，并非一次全量全绿。断网与双页面同步、关闭后恢复、休眠后同线程和草稿恢复、重启、重新登录后的同线程草稿及终端连接、核心成员 Web 流程均已通过；实例清理确认本次创建的资源返回 404。`typecheck`、`lint`、`fmt:check` 通过（lint 仍有既有文件中的 10 条警告）。

当时的阻塞（已被取代：2026-10-17 本机新建 Compose 环境与测试主机的 `make e2e-m3` 全量运行中浏览器标签页用例通过，见 E1、E2（Web）行）：在新工作区打开右侧 **Browser B** 后，`/api/preview-stream/ws` 的连接携带 `og_ticket`，但 60 秒内记录的两次尝试均未观察到 101 升级，并捕获 **HTTP 503**；控制消息和 JPEG 帧均为 0，地址栏保持禁用。这是实际预览流链路失败，尚未确定 Runtime / Gateway 内部根因；本轮没有修改镜像代码。终端注解为 `terminal-echo-latency: n=8 p50=6.8ms p95=8.0ms`；浏览器按键到帧无有效样本，不报告延迟通过。


## 四、推进顺序

```text
第 1 步（地基，可并行）：C0、P1、P3、R0 + R12、R-B、D1
第 2 步（三条线并行）：
  ├─ 连接线：C3 → C2/C9 → C1/C4 → C5 → C18、C6 → C8；P5（C2 之后）
  ├─ Runtime 线：R4、R6、R7、R8、R11、R13（之后 C7）
  └─ 分发线：P4 → D3；D2（当前自签名方案已完成）；P2（C0 之后）
第 3 步（体验与收尾）：C10、C12、C13、C19、C20 → E1 → E2、E3
```

**PR 策略**（沿用 M1b）：主仓库按步骤 / 开发线分别提交 PR；T3 子模块的改动在私有镜像 `opengent7/t3code` 中按同样的线提交 PR，合并到镜像 `main` 后在主仓库更新子模块指针。每个 PR 合并后，后续分支从最新的 `main` 开出。

## 五、风险

| 风险 | 应对 |
| --- | --- |
| 上游迭代快，`storage.ts`、连接层、设置页频繁变化，每月合并冲突 | 改动集中在 `packages/opengent-*` 与独立适配层；扩展点处只放薄的接入代码；`OPENGENT_REMOTE=0` 对比回归；每次合并上游后跑 E1 |
| 自签名不提供系统默认信任，安装可能出现安全提示或受组织策略限制 | 提供签名身份与安装说明，按系统提示允许；受组织策略限制时由设备管理员处理，不以免提示作为当前 D2 标准 |
| 对象存储在 M2 才引入 | 更新源先用本地目录分发，接口与目录结构按对象存储设计，M2 只换存储 |
| Effect 4 与上游工具链学习成本 | 先读 `t3code/AGENTS.md`、`docs/internals/effect-services.md`；新包沿用上游服务 / 层的写法 |
| 桌面端深链与系统浏览器登录在三个平台的差异 | P1 先在 macOS 跑通，Windows / Linux 在 D1 的打包环境中验证 |
| 唤醒耗时（P95 约 5 秒）期间的用户体验 | 唤醒进度来自事件流；就绪后立即重连，不等退避计时器（C9） |

## 六、已确认事项（更新至 2026-10-26）

1. 采用第二节的范围边界：移动端在 M5；升级、快照、重建在 M2 完成前隐藏；R9、R10 不做；更新源 M3 先由 Gateway 从本地目录分发，M2 后改为对象存储。
2. 当前桌面交付采用自签名（2026-10-26 确认，D-087，`docs/runtime/ops-desktop-release.md`）：macOS / Windows 使用稳定自签身份，Linux 使用 SHA-256 与 GPG 签名。D2 当前自签名交付范围已完成；签名、安装与更新结果按实际记录保留，CI 执行证据独立说明；正式公共可信证书与公证为未来可选扩展，不再列为当前阻塞。
3. 客户端 i18n 由另一条线按 `plan-t3code-i18n.md` 推进；M3 新增界面的文案按该计划的约定（zh-CN / en-US）实现，不负责 T3 原有界面的翻译。
4. T3 子模块的改动在镜像仓库 `opengent7/t3code` 中按开发线开 PR，合并到镜像 `main` 后在主仓库更新子模块指针。
5. 默认值（可调整）：客户端只显示平台品牌名称与 Logo，主色沿用 T3 外观设置；桌面端产品名 `OpenGent`、应用 ID `com.opengent.desktop`、深链协议 `opengent://`。
