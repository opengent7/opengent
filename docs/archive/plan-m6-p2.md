# M6 执行计划：P2 功能

> 状态：已完成
> 最后核对：2026-11-07（M6 收尾：各项已完成或有了结论，移入 archive；仍有效的结论与未做项见 `decisions.md` D-100，运行时说明在 `runtime/` 各文档；L 线的订阅账户暂缓见 D-099）。此前 2026-11-06（CI 自定义镜像完成，方案移入 archive）。此前 2026-10-29（A 完成：Qwen Code 的 A4 真实回合验收通过，修复 #353（`/etc/qwen-code` 目录权限、Qwen Code 的 ACP 模型 ID）与 #354（ACP 安装失败带 npm 错误码）；产品负责人决定 Gemini CLI / Gemini ACP 不再推进，现有代码、A1 预置 `agt_gemini` 条目、迁移、测试与模型网关 Gemini 协议全部保留）。此前 2026-10-25（第九节"待办"接收 M5 C 线未做的两项（M5 计划已完成并删除）；同日按已合并的 PR 同步进度表：L 更新到 #281（阶段 0–5、插件目录 D-082、虚拟 Key、管理开关、外部管理通道、有状态 continuation 与真实上游验收），CI 更新到 CI7 测试机验收 #263，A3 已随 t3code#39 合入）。此前 2026-10-23（自定义镜像 CI1 完成，D-081；此前同日自定义镜像改为设计中，方案见 plan-custom-images.md；同日 C17 收尾：t3code 子模块更新到 9fcb96281，成员客户端打开 IDE 按钮，真实 Runtime IDE 检查通过）。此前 2026-10-22（L：三个外部 connector 放行成员流量、Sub2API 按需部署与真实冒烟；同日 C17 IDE 联动服务端与 Runtime：code-server 4.141.0、og-init `start_ide`、`:open-ide`；同日 L 阶段 4 服务端 / Runtime：Codex `setupMode=existing` 与 managed 状态迁移、重启生效矩阵、Gateway 撤销校验与负向流程；同日 L 阶段 3 服务端：费用估算与 LLM 用量报表接口；L 阶段 2 第 2 步：New API connector；L 阶段 2 第 3 步：Sub2API connector；L 阶段 2 第 1 步：外部 connector 框架与 CLIProxyAPI connector）。此前 2026-10-21（产品负责人确认 R / M / L / 更多 Agent / 企业微信；A1、A2 实施；L 阶段 1 网关骨架、native / translate、数据模型与管理接口、route 与 `/m/` 接线、1e 实例使用模型网关、调用前持久 attempt；L 阶段 2 New API connector）
> 关联代码：server/、admin-web/、t3code/

本文把需求文档 §17.1 中 M6（P2 功能，依赖"按需"）拆成可执行的任务。M5 只剩需要测试机的验收（G、D2、Rocky 9）和等待产品负责人决定的事项（T3 原有界面全量翻译、移动端），因此按"先做不依赖测试机、改动集中的功能"开始 M6。这个开工决定与排序记录在 `用户待确认下.md`，可以随时调整。需求与验收口径以 PRD 为准，工程约定以 `AGENTS.md` 为准。

## 〇、进度

| 编号 | 状态 | PR | 说明 |
| --- | --- | --- | --- |
| J | 已完成 | #153 | 定时任务：改为使用 T3 自带的定时任务，平台只负责到期前唤醒（og-init 只读查询下次运行时间 → 活跃度 → 休眠时记下 → 运行前 3 分钟系统唤醒；15 分钟内有任务不休眠）。与 PRD"由平台实现"的写法不同，见 `用户待确认下.md` |
| P | 已完成 | #152 | 端口预览：独立预览域名与 `og_pv` Cookie、所有者限定、ALPN / SNI 指定端口、旧版 Runtime Agent 拒绝；顺带修复受控访问 `:connect` 声明了 `Idempotency-Key` 导致一次性凭据可能被缓存重放的问题。成员客户端 t3code#37（实例详情中的端口预览）。真实环境验证（2026-10-20，办公室测试机上的 D2 平台）：实例内 `python3 -m http.server 5173` 经预览域名访问成功，无 Cookie 401，Runtime Agent 自身端口被拒绝 |
| C1 | 已完成 | #154 | t3code 子模块更新到 2d87371ee（分享与端口预览界面），制品发布，真实 Runtime 回归 |
| K | 已完成 | #161 | Kata（K8s）：平台原来只认 `kata-runtime` handler，kata-deploy 安装的集群（`kata-qemu` 等）调度不上；改为按优先级映射通用 Kata handler。真实验证：办公测试机 K3s + Kata 4.2.0，实例以 `kata-qemu` 运行，M5 检查通过 |
| B | 不需要单独实施 | — | SSH 目标 bubblewrap：D-065 之后 SSH 实例已经以 `RootDirectory=`（只读镜像 rootfs）+ 只绑定家目录与工作区运行，Agent 进程本来就看不到主机文件系统，bubblewrap 只会重复这层隔离（见第九节） |
| L | 已完成（2026-11-05，D-095：首版只支持 API Key 供应商，部署默认开启） | 阶段 0：#169、#178、#180、#181；阶段 1：#182–#191、#193；阶段 2：#192、#194–#196、#209；阶段 3：#197、#199、#215、#219；阶段 4：#198、#202、#210；阶段 5：#200、#201、#203、#204、#207、#217、#218、#237、#238；虚拟 Key #250；管理开关 #255、#264；外部管理通道 #272–#275；continuation #276、#277、#280、#281；真实上游验收 #278–#281 | LLM 代理（模型网关）。方案、逐项实施记录与验收矩阵见 [plan-model-gateway-plugins.md](plan-model-gateway-plugins.md)（§9、§10），运行时说明见 `docs/runtime/arch-model-gateway.md`。已完成：阶段 0（方案按代码核对、D-076 / D-077、Magpie POC、请求级账本）；阶段 1（`/m/` 网关骨架、native / translate 与跨协议转换 D-078、数据模型与管理接口、路由组 `order` / `weighted` 与账户限额、实例使用模型网关、调用前持久 attempt、真实模型回合）；阶段 2（外部 connector 框架与 CLIProxyAPI、Sub2API、New API 三个 connector，产品负责人 2026-10-22 接受后端日志中的上游错误文本并放行成员流量，Sub2API 按需部署）；阶段 3（费用估算与用量报表、Admin Web 用量看板、各角色在可见范围内看到费用、游标分页、请求日志）；阶段 4（每次请求校验所有者访问条件、Codex `setupMode=existing` 与 managed 状态清理、策略开启时只走模型网关）；阶段 5（连接测试 `:test`、模型发现与定期同步、协议转换位置、插件目录与 manifest 摘要 D-082、升级 / 回滚实测、Helm 与发布检查）；虚拟 Key（P1，#250）；管理员开关（D-083 / D-084）；外部管理通道（inference / self / dedicated 三个级别、对账报告、托管轮换推理 Key）；有状态 continuation（D-085，只有自有内核提供，外部连接不提供，#281）；三个外部后端的真实上游推理与 continuation 验收（2026-10-25，家用测试机）。剩余：订阅 / OAuth 账户（方案 §11 第 4 项，待产品负责人决定）；插件签名暂缓（插件随平台镜像发布，D-082）；价格对账（目录估算与供应商账单比对，需要账单）；其余 `NOT RUN` 与部分完成的格子见方案 §10 |
| R | 已完成 | #163、#165、#166、#168 | 平台资源池服务端：保留系统租户 `platform-pool`、`target_pool_grants`（租户 / 套餐）、只读 RLS 策略、跨租户容量函数与咨询锁、先自有机器后资源池的调度、强制 gVisor、只允许代换、`/pool-grants` 接口、节点上报按租户处理（D-072）。真实验收（2026-10-20，办公室测试机，`E2E_POOL=1`）：资源池 Docker 机器分配给租户、实例以 runsc 运行、M1a 全流程与出站检查通过；顺带修复 gVisor 实例无法解析域名（Docker 内置 DNS 在 runsc 下不可用）。用量按 `target_scope` 区分资源池（与快照存储计量同一 PR）。Admin Web（#168）：平台区资源池页面（接入、分配、详情维护），租户区机器列表显示只读的资源池机器。三处规则保持现状（产品负责人 2026-10-20 确认）：撤销分配后已有实例不能再唤醒到该机器，需重建；先用自有机器再用资源池，租户不能选择优先资源池；资源池用量只做统计、不单独计价 |
| M | 已完成 | #172、#174 | MCP 端点，方案 A（D-073，第七节）。服务端（#172）：`allow_mcp_endpoint` 策略（省略保持、变更通知全员）、Runtime 能力 `mcp_assertion`、`:mcp-connection` 签发 `opengent-mcp+jwt` 断言、启动配置注入 `T3CODE_MCP_ENDPOINT`、Gateway 只在策略开启时放行 `/mcp` 与兑换端点（只限所有者，`/mcp` 接受个人 API Token，`/oauth/mcp/*` 一律 404）、Admin Web 策略开关。t3code#38（断言兑换端点）、#40（实例详情中的"MCP 连接"）；子模块更新到 1e3c93638（#174）。真实 Runtime 验证（2026-10-21，`TestRealRuntimeMCPEndpoint`）：断言兑换为 mcp-client 会话，MCP 客户端 `initialize` 与 `tools/list`（返回 83 个工具）成功，重放与连接断言被拒绝。登记 Runtime 版本时声明 `trusted_issuer` 与 `mcp_assertion` |
| A | 已完成（Gemini 不推进，见第八节） | #173、#175、t3code#39（随 #174）；A4 验收修复 #353、#354 | 更多 Agent：只上架经审核、能用 API Key 的 ACP Agent（D-074，第八节）。A1（服务端目录与接口、Admin Web）、A2（Qwen Code 下发与 Runtime Agent）、A3（t3code 平台模式限制）已完成；产品负责人 2026-10-29 决定 Gemini CLI / Gemini ACP 不再推进，现有代码、A1 预置 `agt_gemini` 目录条目、迁移、测试与模型网关 Gemini 协议保留不动。A4 只对 Qwen Code 做真实回合验收，2026-10-29 通过（开发机 OrbStack Kubernetes 目标、e2e 平台、Runtime 为 t3code e7eca0defd 加 #353、真实 OpenAI 兼容供应商经凭据代换 `/p/`、Qwen Code 0.26.3 按 npm 精确版本与 `dist.integrity` 登记）：成员 Web 中流式回合写文件并在命令确认后执行命令；取消让运行中的命令停止且没有留下进程与输出；实例重启（换 Runtime）后同一线程按恢复的上下文回答；`qwen auth login` / `qwen login` 被包装脚本拒绝，`--auth-type qwen-oauth` 被强制认证方式拒绝；实例内文件与 agent 进程环境中没有真实 Key（只有 `og-ph-` 占位值）；账本记录在 `/p/` 的 chat_completions。验收发现并修复：`/etc/qwen-code` 目录被 `COPY --chmod` 设成 0644，系统级设置从未生效且 Qwen Code 0.26 拒绝启动（#353）；T3 平台模式把 customModels 中的值原样作为 ACP 的 model 选项，Qwen Code 只接受自己的 ID（#353）；首次安装偶发失败时只有 "exit status 1"（#354，原因未能确定，重启后安装成功）。观察到但没有改：Supervised 模式下写文件没有确认（命令有确认）；Qwen Code 的流式请求不带 usage，账本中这类请求没有 Token 数（代换路径不改正文，需要计量时走模型网关）；上游对少数请求返回 400，回合仍完成；模型选择器显示 Qwen Code 的原始模型 ID（t3code 的 acpRegistry 设置只接受字符串，需要 t3code 改动才能显示名称）。 |
| W | 已完成 | #170 | 企业微信取不到邮箱（D-075）：企业微信客户端内打开登录页（UA 含 `wxwork`）时改用 `snsapi_privateinfo` 网页授权，经 `user_ticket` 读取邮箱；扫码登录取不到邮箱时提示在企业微信内打开（`sso_error=wecom_open_in_app`）。开放平台地址可配置 `idp.wecom_open_url`。真实应用验收需要测试应用 |
| C17 | 已完成 | #205、t3code#44、子模块更新 PR | IDE 联动（按 `用户待确认下.md` 第 27 条的默认做法，第九节）：服务端与 Runtime 已实现——Runtime 镜像带 code-server 4.141.0（官方发布包，两种架构校验 sha256），Runtime 能力 `ide:code-server`（迁移 `20261022120000_runtime_feature_ide`）；og-init `start_ide` 以 agent 身份在 `127.0.0.1:13337` 按需启动（`--auth none`，工作区 `/workspace`，数据在 `~/.opengent/code-server`，30 分钟无连接自动退出，重复调用幂等）；Runtime Agent `POST /v1/ide`（只接受平台组件证书）；`POST /instances/{id}:open-ide`（只限所有者的登录会话，复用端口预览的票据与地址，审计 `openInstanceIde`）。成员客户端（t3code#44）：实例详情中"在浏览器中打开 IDE"按钮，调用 `openInstanceIde` 打开返回的预览地址（Web 预留标签页、桌面端 `openExternal`），Runtime 不支持时提示重启 / 升级，实例停止时禁用。t3code 子模块更新到 9fcb96281（含 t3code#43、#44），两种架构的制品已发布；真实 Runtime 回归（2026-10-23）：`TestRealRuntimeIDE`（code-server 首页 200）、`TestRealRuntimeImage`、`TestRealRuntimeMCPEndpoint` 全部通过 |
| S1 | 已完成 | #151 | 只读分享：`kind=share` 授权、所有者创建、项目成员校验、Gateway 要求被分享人仍在项目中、分享标签吊销、通知；成员客户端 t3code#36（分享管理与"分享给我"） |
| CI | 已完成（2026-11-06，方案见 `plan-custom-images.md`） | CI1 #222、CI2 #225、CI3 #226、CI4 #228、CI5 #230、CI6 #227 / #229 / #232、CI7a #231；后续 #233、#234、#236、#239、#241、#247（M7-8）、#257、#259、#263 | 自定义镜像（PRD §9.6，产品负责人 2026-10-23 决定提前实施，D-081）：方案与逐项记录见 [plan-custom-images.md](plan-custom-images.md)。CI1–CI5 已完成；CI6 Admin Web（CI6a–c）与成员客户端（t3code#46、#47、#51，子模块更新 #259）已合并；CI7：K8s / K3s 构建机（CI7a）、沙箱目标上的自定义镜像（与 M7-8 合并，离线完成）、管理开关（D-083，#257）、家用测试机验收 2026-10-24 通过（gVisor 下的 Docker 与 K3s 构建机、成员实例使用自定义镜像、Runtime 发布后自动重建并保留数据；修复 gVisor 中读不到构建产物与构建匿名卷泄漏，#263）。之后 Kata 构建机（#333）、Docker 机器上的成员实例（#338）、E2B 云与 Daytona 上的私有仓库拉取（2026-10-28 真实账号）与资源池独立构建机（#372）都已通过，全部完成 |

## 一、范围与顺序

| 顺序 | 编号 | 功能（PRD） | 是否需要测试机 | 说明 |
| --- | --- | --- | --- | --- |
| 1 | S | 只读分享（§2.3 非目标中的"P2 再考虑只读分享"） | 否 | 复用受控访问的授权、Gateway 放行、只读凭据与按标签吊销 |
| 2 | M | MCP 端点（§7.2、C16、R11） | 否 | 租户策略开启后，T3 的 `/mcp` 经 Gateway 放行 |
| 3 | P | 端口预览（§7.2、§13 风险表） | 否（本机可验收；正式环境需要 `*.preview.{domain}` 证书） | 独立预览域名、独立 Cookie、所有者校验 |
| 4 | J | 定时任务（§11.5） | 否 | 控制面调度、到期前唤醒、经 Runtime Agent 以成员身份发起回合 |
| 5 | R | 平台资源池（§6.8.7、§8.6.2、§10.2.17） | gVisor 验收需要 | 跨租户共享机器，强制最低 gVisor |
| 6 | L | LLM 代理（§6.5，`plan-model-gateway-plugins.md`） | 否 | 按已有模型网关方案推进 |
| 7 | 其余 | Kata、SSH bubblewrap、更多 Agent 适配器、自定义镜像（已完成，见 `plan-custom-images.md`）、IDE 联动、移动推送 | 是 / 部分 | 逐项评估后再细化 |

## 二、S：只读分享

**目标**：实例所有者把自己的实例限时只读分享给同项目的其他成员，例如请同事帮忙查看会话。

**模型**：`break_glass_grants` 增加 `kind`（`break_glass` / `share`），不新建表。原因是授权有效期、Gateway 放行、只读配对或断言、到期回收、按标签吊销都完全相同。

| 字段 | 受控访问 | 只读分享 |
| --- | --- | --- |
| 发起人 | 管理员（`requester_id`） | 所有者；`requester_id` 是被分享人 |
| 原因 | 必填，10–500 字 | 可选的备注（≤ 500 字） |
| 时长 | 15–240 分钟 | 15 分钟–7 天 |
| 审批 | 仅通知 / 需所有者审批 | 无（所有者本人发起，立即生效） |
| 权限 | `orchestration:read`，可选 `filesystem:read` | 相同 |
| 会话标签 | `opengent-break-glass-<id>` | `opengent-share-<id>` |
| 通知 | 所有者 | 被分享人（站内信 + 邮件） |

**规则**：

- 被分享人必须是该项目的有效成员（项目成员或项目管理员），不能是所有者本人；同一被分享人对同一实例同时只能有一个生效的分享。
- 所有者随时可以吊销；被分享人离开项目、实例转移或删除时，分享立即失效（Gateway 每次请求都校验）。
- 管理员不能代所有者创建分享；管理员进入他人实例仍然只走受控访问。

**接口**：

- `POST /instances/{id}/shares`（所有者）创建；结果是 `kind=share` 的授权。
- 列表复用 `GET /break-glass-grants?kind=share`（可见范围不变：被分享人、所有者、项目管理员、租户管理员）。
- 收回与进入复用 `POST /break-glass-grants/{id}:revoke`（所有者）与 `:connect`（被分享人）。

**客户端**：

- 所有者在实例详情中管理分享。
- 被分享人在实例列表中看到"分享给我"分组，打开时复用 `/break-glass/$grantId` 的只读进入流程（路由改名为通用的只读入口，旧路由保留跳转）。
- Admin Web 的受控访问列表增加类型筛选，用于审计查看。

**验收**：集成测试覆盖所有者创建与吊销、非项目成员 403、跨租户 404、被分享人离开项目后 Gateway 拒绝、到期回收；`ogctl e2e-m1a m5` 增加分享的真实 Runtime 只读检查。

## 三、M：MCP 端点

- 租户安全策略增加 `allow_mcp_endpoint`（默认关闭，变更通知全员并审计，与受控访问审批方式的处理相同）。
- 开启后，实例启动配置注入 `T3CODE_MCP_ENDPOINT=1`，T3 注册 `/mcp`（R11）。关闭时 Gateway 对 `/mcp` 一律返回 404，作为纵深防御。
- 外部 Agent 的平台层凭据：MCP 客户端一般只能配置请求头，用所有者的个人 API Token（A1，需要 `instances:operate` 范围）放在 `X-OpenGent-Authorization` 中。Runtime 层的凭据按第七节（方案 A）由平台签发，不走 T3 的浏览器 OAuth。
- 验收：集成测试（策略开关、Gateway 拒绝、启动配置）；真实 Runtime 上用 MCP 客户端完成一次 `tools/list`。

## 四、P：端口预览

- 地址：`https://{port}-{instanceId}.preview.{domain}/`，端口范围 1024–65535，排除 T3 与平台内部端口。
- 鉴权：预览域名使用独立的 host-only Cookie `og_pv`（绑定实例、端口与登录会话，15 分钟有效、自动续期），由 `POST /instances/{id}/previews` 返回的带一次性票据的地址建立。只有实例所有者可以访问，受控访问与只读分享不放行。
- 转发：Gateway → Runtime Agent 的 7443 转发端口，以 ALPN `opengent-preview` 与 SNI 指定端口，Runtime Agent 转到 `127.0.0.1:{port}`。
- 配置：`http.preview_domain` 为空时关闭预览。正式环境需要泛域名证书 `*.preview.{domain}`（运维文档说明）。

## 五、J：定时任务

- T3 已经自带定时任务（`scheduled_tasks`，在 T3 界面中创建，由 T3 的调度器执行）。PRD 写作时 T3 还没有这项能力，所以写成"由平台实现"；现在改为直接使用 T3 的定时任务，平台不另建任务模型，也不保存提示词。
- 平台只解决"实例休眠时调度器不运行"的问题：Runtime Agent 上报最早的下次运行时间，休眠时记下，到期前 3 分钟由系统唤醒；15 分钟内有任务时不休眠。规则见 `spec-lifecycle-policy.md`。

## 六、R：平台资源池（服务端已实施，D-072）

PRD：§6.8.7、§8.6.2、§10.2.17；用量见 §6.7（单独标记）。

- **归属：** 资源池机器由超级管理员接入，记在一个保留的平台租户（`tnt_platform`，不能登录、不出现在租户列表）名下。这样目标、节点、隧道、Provider 与 Node Agent 的全部机制原样复用，不新建一套表。
- **分配：** 新表 `target_pool_grants(target_id, tenant_id | plan_id)`。租户可用的资源池机器 = 直接分配给该租户的，加上分配给其当前套餐的。
  - 项目可用机器的查询（§6.8.7 的同一个函数）在租户共享 / 指定项目之外，加上这部分。
  - 租户与成员只能看到"资源池"标记、名称与状态，看不到节点地址、凭据与其他租户的实例。
- **RLS：** `targets` / `target_nodes` 的策略改为"本租户的行，或分配给当前租户的资源池行（只读）"。写操作仍只允许平台作用域。实例表不变，实例的 `tenant_id` 是使用者的租户，`target_id` 指向资源池机器。
- **隔离：**
  - 调度到资源池时，实际沙箱等级取 `max(规格等级, gvisor)`，Kata 规格保持 Kata。
  - 只允许 Docker 与 K8s 类型，SSH 与只支持 L1 的节点不能加入。
  - Docker 每租户独立网络、K8s 每租户独立命名空间的现有规则不变。
  - 模型凭据只允许代换（§6.5），租户策略中的"直接注入"在资源池实例上不生效。
- **用量：** 用量事件带 `pool=true`，用量报表增加"资源池"维度，作为将来计费的依据。
- **界面：** 平台区新增"资源池"（接入流程同机器接入，加分配给租户 / 套餐）；租户区机器列表显示可用的资源池机器（只读）。
- **验收：** 集成测试覆盖分配与可见范围、跨租户不可见、强制 gVisor、只允许代换。真实主机验收用办公室测试机（已装 gVisor）。
- **工作量估计：** 服务端 2–3 个 PR，Admin Web 1 个 PR。

## 七、M：MCP 端点（方案 A，D-073）

- 所有者在客户端的实例详情中点"生成 MCP 连接"，平台返回连接配置：MCP 地址 `https://{实例}.{env_domain}/mcp`、平台层请求头（个人 API Token，`write` 范围，可在页面中直接创建）与 T3 层 Bearer。
- **T3 层凭据：** 控制面签发 `aud` 为实例、`purpose=mcp` 的连接断言（R9 的同一把密钥）。t3code 增加一个只在平台模式启用的兑换路径，把这种断言换成 T3 的 `mcp-client` 会话（有效期与范围由断言决定，默认 30 天，可吊销），不经过浏览器授权。
- **Gateway：**
  - `/mcp` 只在租户策略 `allow_mcp_endpoint` 开启时放行，并且只允许所有者访问，受控访问与分享的持有人不行；
  - `/mcp` 路径上接受个人 API Token；
  - `/oauth/mcp/*` 一律拒绝，避免绕过。
- **启动配置：** 策略开启的租户，实例启动时注入 `T3CODE_MCP_ENDPOINT=1`。
- **工作量估计：** 服务端 1 个 PR，t3code 1 个 PR，客户端界面 1 个 PR。

## 八、更多 Agent：经审核的 ACP Agent（D-074；Gemini 不推进，现有代码保留）

PRD：§9.1–9.2（P2：Gemini CLI、Qwen Code 等）、§6.5、R8。产品负责人 2026-10-29 决定 Gemini CLI / Gemini ACP 不再推进；现有 Gemini 相关代码与目录条目保留。本节实施范围只包含 Qwen Code，A4 真实回合验收已于 2026-10-29 通过（见进度表 A 行）。

**现状（2026-10-20 按代码核对）**

- **目录：** `agent_definitions` / `agent_versions`（迁移 00005）是平台级表，只有四个内置预设，接口只有查询、`updateAgent` 与版本操作，没有新建 Agent 的接口。`enabled_by_default` 没有被任何下发逻辑使用。租户区"Agent 版本"页只读，租户不能启用 Agent 或固定版本（§9.5 的"租户默认"尚未实现）。
- **下发：** Claude Code 与 Codex 在 Runtime 镜像构建时按固定版本 `npm install -g`。Agent Package 分发（§9.3）没有实现，也没有 `packages/` 目录。Runtime Agent 的 `Expand` 只认 `anthropic` / `openai` 两类供应商（`model_providers.type` 的 CHECK 也只有这两种，每个租户每种一条），并且整体重写 T3 设置的 `providerInstances`。
- **R8：** `/opt/opengent/bin/{claude,codex}` 包装脚本拒绝登录子命令；og-init `scrub-subscriptions` 删除 `.claude/.credentials.json` 与 ChatGPT 登录写入的 `.codex/auth.json`；T3 平台模式拒绝 ACP 认证、ACP 安装与 Provider 设置修改（`providerPolicy.ts`、`providerSettings.ts`）。
- **T3 的 ACP 注册表：**
  - 索引来自 `cdn.agentclientprotocol.com/registry/v1/latest/registry.json`，每个 Agent 只有一个"最新"版本；npx / uvx 分发要求写精确版本，但不校验包摘要；binary 分发的 `sha256` 是可选的。安装位置是 `~/.t3/tools/<id>/<version>`。
  - 平台模式下 `allowInstall=false`，只能用已缓存的索引与已装好的包。
  - `acpRegistry` 驱动还支持 `source: "local"`：直接按 `commandPath` + `commandArgs` 启动 ACP 进程，不访问注册表。
  - 认证：会话遇到 `auth_required` 时按 `authMethodId` 调 `authenticate`；没有配置时自动选第一个由 Agent 管理的方法（通常是浏览器 OAuth）；`env_var` / `terminal` 类型的方法在无头会话中直接报错。
- **结论：** 不使用 T3 自己的注册表安装（只能装最新版、没有摘要校验、需要放行 CDN）。由平台安装固定版本，再以 `source: "local"` 的 Provider 实例写入 T3 设置。

**候选 Agent**（依据本地源码与上游文档，以真实验收为准）

| Agent | 分发 | API Key 认证 | 自定义 Base URL（代换） | 个人登录 | 结论 |
| --- | --- | --- | --- | --- | --- |
| Qwen Code | npx `@qwen-code/qwen-code`，ACP 参数以注册表条目为准（`--acp`） | `openai` 方式：`OPENAI_API_KEY`、`OPENAI_BASE_URL`、`OPENAI_MODEL`；`~/.qwen/settings.json` 的 `security.auth.selectedType=openai` | 支持（OpenAI 兼容的 Chat Completions） | Qwen OAuth（`~/.qwen/oauth_creds.json`） | 第一个上架，复用现有 `openai` 供应商 |
| Gemini CLI | 注册表 id `gemini`，npx `@google/gemini-cli`（T3 测试夹具为 0.56.0） | `gemini-api-key`：`GEMINI_API_KEY`，`selectedType=gemini-api-key` | `GOOGLE_GEMINI_BASE_URL`（需验收确认）；认证头是 `x-goog-api-key`，接口不是 OpenAI 兼容 | Google 账号登录（`~/.gemini/oauth_creds.json`、`google_accounts.json`） | 第二个上架，需要新增 `gemini` 供应商类型 |
| GitHub Copilot、Devin、Auggie | — | 只能账号登录 | — | — | 不上架 |
| Kimi CLI、Mistral Vibe、Goose 等 | — | 文档称支持 API Key，本地未核实 | 逐个确认 | — | 以后按同一流程评估 |
| Claude Code、Codex、OpenCode 的 ACP 版 | — | — | — | — | 已有原生 Provider，不重复上架 |

**设计**

1. **数据模型：** 在现有目录上加 `kind`，不新建目录表。
   - `agent_definitions` 增加 `kind text not null default 'builtin'`（CHECK `builtin` / `acp`）与 `acp jsonb`（注册表 id、ACP 启动参数、`auth_method_id`、需要的供应商类型 `model_provider_type`、包装脚本名）。ACP 条目的 `t3_provider` 固定为 `acpRegistry`。
   - 条目由迁移预置（`qwen-code`、`gemini`），不开放任意新建：每个 ACP Agent 都需要适配器、包装脚本与订阅凭据检测，没有代码支持的条目上架了也跑不起来。超级管理员"从注册表挑选"落在版本上（第 2 条）。
   - 新增租户表 `tenant_agents(tenant_id, agent_id, enabled, pinned_version_id)`，RLS 与其他租户表相同。没有记录时内置 Agent 视为启用，ACP Agent 视为未启用。这张表也是 §9.5"租户默认"的落脚点，本期只实现启用与固定版本；成员自选版本不做。
2. **版本固定：** 制品记在 `agent_versions.packages`。
   - npm 分发：`{"npm": "@qwen-code/qwen-code@0.x.y", "integrity": "sha512-…"}`，`integrity` 取 npm registry 的 `dist.integrity`。
   - binary 分发：按 `linux-x64` / `linux-arm64` 记录下载地址、`sha256`（必填，注册表中可选）与命令路径。
   - 添加版本时控制面可以按注册表与 npm 元数据预填，由超级管理员确认；之后沿用 verify → publish（stable / beta）→ block 的现有流程。
3. **安装位置：** 实例启动时由 og-init 以 agent 身份安装（新子命令 `install-acp`，写配置之后、启动 T3 之前执行）。
   - 安装到持久卷 `~/.opengent/acp/<key>/<version>/`，回执一致就跳过，只在首次与升级时下载；保留当前与上一版本，其余清理。
   - npm：先 `npm pack <pkg>@<ver>` 并校验 `integrity`，再 `npm install --prefix <dir> --ignore-scripts --no-audit --no-fund <tarball>`。传递依赖由包自带的 shrinkwrap 或打包方式决定；验收时确认包没有未锁定的运行时依赖，否则不上架。binary：下载、校验 `sha256`、解压。
   - 包装脚本 `/opt/opengent/bin/{qwen,gemini}` 与适配器一起随 Runtime 镜像发布（§9.2"新增 Provider 属于 Runtime 版本变更"），执行 `~/.opengent/acp/<key>/current` 下的命令。Runtime 版本的 `features` 增加 `acp:<key>`，控制面只给声明了该能力的 Runtime 下发。
   - 安装失败（下载、校验、超过 5 分钟）不阻塞实例启动：该 Agent 不写入 T3 设置，Runtime Agent 上报警告，实例事件中可见。
   - 不选镜像构建时预装：每个 ACP 版本都要发一次 Runtime 版本，不使用的租户镜像也变大。不选 T3 安装器：原因见现状。
4. **安装所需的出站：**
   - 默认来源 `registry.npmjs.org`，可在系统设置中改为 npm 镜像（§9.3）；binary 来源是制品中的下载地址。
   - 新增动态预设 `agent_packages`：按本租户已启用 ACP Agent 的来源域名生成（与 `model_providers` 预设同一机制），不依赖租户是否开启 `package_managers`。npm 经实例的出站代理访问（`npm_config_https_proxy`）。
   - 运行时：模型调用经代换，不需要出站；Agent 的遥测（如 Gemini 的 `play.googleapis.com`）不放行，并在 Agent 配置中关闭（`privacy.usageStatisticsEnabled=false` 等）。
5. **凭据：** 只走模型供应商，不新增 Agent 专属密钥。条目的 `model_provider_type` 决定使用哪个供应商；租户没有该类型的可用供应商时，实例中不出现这个 Agent，Admin Web 启用时给出提示。
   - Qwen Code：使用 `openai` 供应商。`OPENAI_BASE_URL` 指向本地模型端点 `/p/<供应商>`，`OPENAI_API_KEY` 为占位值，`OPENAI_MODEL` 为默认模型。与 Codex 共用同一个 OpenAI 兼容供应商，该供应商需要同时支持 Chat Completions。
   - Gemini：新增供应商类型 `gemini`（迁移放宽 `model_providers.type` 的 CHECK）；Gateway 代换端点对它写入 `x-goog-api-key`，Runtime Agent 的本地端点也在这个头中校验占位值。`GOOGLE_GEMINI_BASE_URL` 指向本地端点，`GEMINI_API_KEY` 为占位值。如果验收发现 Base URL 不生效，Gemini 只能直接注入，按 D-074 不上架（资源池与禁止直接注入的租户也无法使用）。
   - 适配器放在 `runtimeagent/adapter/{qwencode,gemini}`：生成环境变量与 Agent 自己的设置文件（`~/.qwen/settings.json`、`~/.gemini/settings.json` 中的 `security.auth.selectedType`），只合并托管键，保留成员的其他设置。
6. **T3 只显示已启用的 ACP Agent：** Runtime Agent 为每个已启用并安装成功的 ACP Agent 在 `providerInstances` 中写一项，例如：

   ```json
   "acp_qwen-code": {
     "driver": "acpRegistry",
     "displayName": "Qwen Code",
     "config": { "source": "local", "agentId": "qwen-code", "commandPath": "/opt/opengent/bin/qwen",
                 "commandArgs": ["--acp"], "authMethodId": "openai", "customModels": ["qwen3-coder-plus"] }
   }
   ```

   - `acpRegistry` 的 `customModels` 是字符串数组，与 Claude / Codex 的对象数组不同。
   - 平台已经整体管理 `providerInstances`，成员经 T3 改不了；停用的条目在下次启动时移除。因此白名单就是平台写入的这份设置，不需要再下发环境变量或单独的设置文件。启用变更按 `on-next-start` 生效。
   - t3code 在平台模式下补三处：会话遇到 `auth_required` 时只使用配置的 `authMethodId`，不自动选择其他（OAuth）方法；ACP 注册表不联网刷新、搜索返回空，避免出站被拒后等待 30 秒超时；设置界面隐藏"添加 Provider / 从 ACP 注册表添加"。
   - ACP 实例不支持 T3 的文本生成（提交信息、PR 标题等），这些功能仍使用 Claude / Codex。
7. **R8（禁止个人登录）：**
   - 在 Agent 配置中限定 API Key 方式（`selectedType`）。Gemini 另外在镜像中写系统级设置 `/etc/gemini-cli/settings.json`（`security.auth.enforcedType=gemini-api-key`），root 所有，成员改不了；Qwen Code 如果支持同样的系统级设置也一并写入，验收时确认。
   - 这两个 CLI 的登录在交互界面中（`/auth`），不是子命令，所以包装脚本只负责固定版本与参数，拦截主要依赖上面的强制认证方式。
   - og-init `scrub-subscriptions` 增加 `.qwen/oauth_creds.json`、`.gemini/oauth_creds.json`、`.gemini/google_accounts.json`，沿用"删除、审计、通知"。
   - T3 平台模式已经拒绝 ACP 认证入口；加上第 6 条的限制后，会话不会触发浏览器登录。

**PR 拆分**（A3 可与 A1、A2 并行；A4 依赖前三个）

| PR | 范围 | 主要文件 | 迁移 | 测试 | 验收 |
| --- | --- | --- | --- | --- | --- |
| A1 服务端目录与接口 | `kind` / `acp` 列与两个预置条目（无版本）；`tenant_agents`；租户启用与固定版本接口；版本制品校验；Admin Web 平台区填写版本制品、租户区启用开关 | `store/migrations`、`store/queries/catalog.sql`、`domain/catalog.go`、`service/catalog.go`、`http/handler/catalog.go`、`openapi.yaml`（`listTenantAgents`、`updateTenantAgent`，`createAgentVersion` 增加 `packages`）、`admin-web/src/features/agents` | 1 个：加列、新表与 RLS、预置条目 | 领域：制品校验与启用规则表驱动；集成：成功、无权限 403、跨租户 404；`make gen` 无 diff | 平台区可添加并发布 Qwen Code 版本，租户可启用 |
| A2 下发与 Runtime Agent | 实例配置带上已启用的 ACP Agent（按 Runtime `features` 与供应商类型过滤）；og-init `install-acp`；`adapter/qwencode`；`Expand` 写入 `providerInstances`；`agent_packages` 预设；新增订阅凭据文件；镜像包装脚本与 Runtime feature | `service/`（实例配置）、`runtimeagent/{agent,config}.go`、`oginit/acpinstall.go`、`runtimeagent/adapter/qwencode`、`domain/egress.go`、`runtime/Dockerfile`、`runtime/bin/qwen` | 无 | 单元：`Expand` 输出、安装回执、校验失败、scrub；集成：未启用或 Runtime 不支持时不下发 | 本地 Docker 实例中 Qwen Code 安装成功并出现在 T3 中 |
| A3 t3code 平台模式 | 第 6 条的三处限制 | `apps/server/src/opengent/providerPolicy.ts`、`packages/provider-acp`（`auth_required` 处理的选项）、`packages/provider-acp-registry`（禁止联网刷新）、`apps/web` 设置界面 | — | Vitest：平台模式不自动选 OAuth、不联网、界面隐藏；本地模式行为不变 | 子模块指针更新，制品发布 |
| A4 Qwen Code 真实回合验收 | 只对 Qwen Code 做真实测试：经凭据代换的流式回合、读写文件、执行命令与权限确认、取消、重启后恢复线程；尝试个人登录被拦截；实例内看不到真实 Key。Gemini CLI / Gemini ACP 不推进，现有代码、迁移、测试与模型网关 Gemini 协议保留 | 验收记录写入本方案；验收修复 #353（`runtime/Dockerfile`、`runtimeagent/adapter/qwencode`）、#354（`oginit/acpinstall.go`） | — | 真实 Runtime 与真实模型供应商凭据代换路径；不把离线或替身结果写成通过 | 2026-10-29 通过，结果见进度表 A 行 |

**待确认（附建议默认）**

- D-074 写的是"超级管理员从 ACP 注册表中挑选"。建议改为迁移预置有适配器的条目，挑选只落在版本上（理由见设计第 1 条）；默认按此执行并修订 D-074 的措辞。
- 首批范围：建议先上 Qwen Code；Gemini 视 Base URL 的验收结果决定是否上架。
- 不放行 npm 的内网租户：本期只支持配置 npm 镜像；平台托管制品（§9.3 制品化，经隧道下载）以后再做。

## 九、其余项的判断

- **SSH 目标 bubblewrap（§8.5）：** PRD 写于 D-065 之前，当时 SSH 实例与主机共用文件系统。现在每个实例都是 systemd 单元：
  - 根目录是只读的 Runtime 镜像 rootfs，只绑定实例自己的家目录与工作区，并且有 `ProtectSystem=strict`、`PrivateDevices` 与独立网络命名空间（`ops-ssh-target.md`）；
  - 再用 bubblewrap 包一层，得到的隔离与现在相同，反而会和 T3、Agent 自带的沙箱设置冲突（平台模式已关闭 Codex 的 bubblewrap）。
  - 结论是不单独实施。如需更强隔离，应该用 Docker / K8s 目标的 gVisor 或 Kata。
- **自定义镜像（§9.6）：** 已完成（2026-11-06：CI1–CI7 全部完成，含 Kata 构建机、E2B 云与 Daytona 上的私有仓库拉取与资源池独立构建机，D-081）。产品负责人 2026-10-23 决定提前实施；构建服务、镜像仓库配额、构建日志与安全扫描的方案与 PR 拆分见 [plan-custom-images.md](plan-custom-images.md)（进度表 CI）。
- **IDE 联动（C17）：** 两个方向（已按 code-server 实施服务端与 Runtime，见进度表 C17 与 `arch-gateway-auth.md`「IDE」一节）：
  - code-server：在实例中运行，经端口预览访问，已具备基础；
  - VS Code Remote Tunnels：需要微软账号，与平台身份体系冲突。
  - 建议优先做 code-server。
- **移动推送（C10）：** 随移动端一起评估。
- **待办（M5 C 线未做的部分；产品负责人 2026-10-20：暂保持现状，保留为待办）：** 客户端 i18n P0（OpenGent 新增界面中英文）已在 M5 完成，见 `guide-member-client.md`"界面语言"。
  - 客户端多语言：目前只翻译 OpenGent 新增界面；T3 原有界面全量翻译（`archive/plan-t3code-i18n.md` 方案 3）与向上游提交 i18n 提案暂不做。
  - 移动端：等上游稳定后再评估。

## 十、待确认事项

见 `用户待确认下.md` 中 M6 的条目。已确认（2026-10-20）：R 三处规则保持现状；M 采用方案 A；L 方案通过；更多 Agent 按第八节；定时任务保持 T3 自带方式（J）；客户端多语言与移动端保持现状并保留为待办；企业微信邮箱按 D-075。
