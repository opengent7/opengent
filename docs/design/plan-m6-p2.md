# M6 执行计划：P2 功能

> 状态：进行中
> 最后核对：2026-10-23（自定义镜像 CI1 完成，D-081；此前同日自定义镜像改为设计中，方案见 plan-custom-images.md；同日 C17 收尾：t3code 子模块更新到 9fcb96281，成员客户端打开 IDE 按钮，真实 Runtime IDE 检查通过）。此前 2026-10-22（L：三个外部 connector 放行成员流量、Sub2API 按需部署与真实冒烟；同日 C17 IDE 联动服务端与 Runtime：code-server 4.141.0、og-init `start_ide`、`:open-ide`；同日 L 阶段 4 服务端 / Runtime：Codex `setupMode=existing` 与 managed 状态迁移、重启生效矩阵、Gateway 撤销校验与负向流程；同日 L 阶段 3 服务端：费用估算与 LLM 用量报表接口；同日 L 阶段 2 第 2 步：New API connector；同日第 3 步：Sub2API connector）。此前同日（L 阶段 2 第 1 步：外部 connector 框架与 CLIProxyAPI connector）。此前 2026-10-21（产品负责人确认 R / M / L / 更多 Agent / 企业微信；A1、A2 实施；L 阶段 1 网关骨架、native / translate、数据模型与管理接口、route 与 `/m/` 接线、1e 实例使用模型网关、调用前持久 attempt；L 阶段 2 New API connector）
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
| L | 进行中 | #169、#178、#180、#181、阶段 1 网关骨架 PR、1e 实例使用模型网关 PR | LLM 代理：方案按当前代码核对（#169）；D-076 / D-077 已确认（#178）；Magpie POC 与包对照表（#180）；请求级账本（#181）：代换端点每个请求写一条无正文的元数据事件（成功、失败、拒绝、中止），按小时汇总，事件保留 30 天、汇总 13 个月，两表 RLS。阶段 1 网关骨架：`server/internal/modelgateway` 契约包（`og-model-gateway-plugin-v1`）、`wire`（协议常量、SSE、请求体上限、按协议写错误）与 `meter`（迁入 Magpie usage 提取，只读 D-076 白名单），代换监听上的 `/m/{protocol}/…` 前缀与开关 `model_gateway.enabled`（默认关闭，关闭 404、开启 501），账本路径类别 `model_gateway`。阶段 1 native / translate PR：`modelgateway/native`（同协议直通，单一认证头，上游错误只在内存中分类、不回显）与 `modelgateway/translate`（迁入 Magpie IR 与三种协议编解码，两两互转，流式与非流式），`/m/` 仍返回 501。数据模型与管理接口（#185）：供应商配置 / 外部连接（同类型可多条）、账户（Key 存为 `purpose` 区分的模型网关密钥，只写不读）、模型目录、路由组与不可变发布版本六张 FORCE RLS 表，`/model-gateway/providers…` 与 `/model-route-groups…` 接口，`model_gateway.manage` / `model_route_group.manage` / `model_usage.read` 只授予租户管理员。阶段 1 route 与 `/m/` 接线：`modelgateway/route`（迁入 Magpie 的 order / weighted 排序、沉底、冷却、并发与每分钟请求数、首字节前有界切换、会话粘连，状态按租户隔离、只在内存中），`/m/` 开启时按 `model` 解析已发布路由组版本（项目不允许或跨租户 404），每次尝试才解密账户 Key，经 native 调用（必要时协议转换），账本填连接、账户、路由组、版本、模型与 Token，小时汇总补 Token 合计（迁移 `20261021200000_llm_usage_tokens.sql`）。实例使用模型网关（1e）：租户安全策略 `instance_model_gateway`（默认关闭）+ 部署开关 + Runtime 报告 `model_gateway` 时，实例配置按协议下发网关条目（Claude Code `/m/anthropic`、Codex `/m/responses`、Qwen Code `/m/chat`，模型列表为项目可用的已发布路由组，实例证书 + 占位凭据），有网关条目的协议优先于模型供应商、其余协议回退供应商；`runtimeagent.Expand` 按 T3 Provider 实例展开；托管模型时 `domain/secret.go` 绑定校验与 `Expand` 合并两处保护模型变量（直接注入保留自带 Key）。调用前持久 attempt：`llm_attempts`（迁移 `20261021220000_llm_attempts.sql`，FORCE RLS，30 天保留并接入现有清理），每次调用上游前写 `dispatching`（写入失败拒绝调用，503），切换为同一 `request_id` 下的新尝试，结束写 `succeeded` / `failed` / `aborted`（最后一条与请求终态同一事务），`usage_rollup` 周期任务把超过 1 小时仍为 `dispatching` 的标为 `unknown`。阶段 2 第 1 步（外部 connector 框架 + CLIProxyAPI）：`modelgateway/connector`（三个外部 connector 共用的数据通道、错误分类、取消 / 期限与请求 / 尝试关联头，未实现的管理能力为 unsupported）与 `connector/cliproxyapi`（按 v8.0.36 源码，推理 Key 只以 Bearer 发出，管理凭据从不用于推理），`plugin_key=cliproxyapi` 的外部连接成为 `/m/` 的候选（凭据在连接上、没有账户），混合路由组（自有 + CLIProxyAPI）首字节之前双向切换；第一组外部 fixture `cliproxyapitest`；真实 CLIProxyAPI v8.0.36 镜像冒烟（假上游、无真实 Key）通过，发现其 warn 日志会写上游错误正文（plan §2.4，待确认）。阶段 2 第 3 步（Sub2API）：`connector/sub2api`（按 0.2.16 源码，三种协议，推理 Key 只以 Bearer 发出，API Key / group / account、订阅窗口、费用与成员归集在 manifest 中为 unsupported），`plugin_key=sub2api` 的外部连接成为 `/m/` 候选，混合路由组（自有 + Sub2API）首字节之前双向切换、槽位等待后的流内失败不切换；fixture `sub2apitest`；正文日志复核：0.2.16 无条件把上游错误正文写入 error 日志并落到它自己的 `ops_system_logs`，标为 BLOCKED（plan §2.4，待确认）；真实镜像已启动，但管理接口要求管理员的合规承诺确认，未代为确认，冒烟 NOT RUN。New API connector（#195）：`plugin_key=new-api`，只用推理接口（Chat / Messages / Responses），真实 v1.0.0-rc.44 镜像冒烟通过；关闭 DEBUG 后标准输出仍写上游错误正文，标为 `BLOCKED`（`用户待确认下.md` 第 17 条）。阶段 3 服务端（LLM 用量与费用）：目录条目 `price`，`/m/` 终态事件按请求时的价格快照估算内部成本（`estimated` / `unpriced`，不当 0），小时汇总加路由组与费用口径维度、整小时重算（迁移 `20261022090000_llm_usage_cost.sql`），`getLlmUsageOverview` / `getLlmUsageReport` / `exportLlmUsageReport` / `getMyLlmUsage`（tag `llm-usage`），按 §11 第 5、7 项：租户管理员看全部与费用，审计员只读全租户聚合，项目管理员只看所管理项目，成员只看自己（2026-10-23 起各角色在可见范围内都返回费用与请求 / 服务模型，LLM 与资源用量报表游标分页、合计按全量计算）。阶段 4 服务端 / Runtime：平台写入的 Codex Provider 固定 `setupMode=existing`，`ACCESS_TOKEN` / `T3CODE_CODEX_LAUNCH_ARGS` 不进入 T3 环境；og-init 在启动 T3 前删除残留的 T3 自有 ChatGPT 凭据与 shadow home `auth.json`（有残留时先停 T3，失败则不启动，无残留为空操作，会话与工作区保留）；`/p/` 与 `/m/` 每次请求校验所有者的账号 / 租户成员 / 项目成员 / 项目状态（修复成员停用、移出项目后排空期间仍可调用），负向流程集成测试 `TestModelGatewayRevocation`；配置类变更在下一次启动类操作生效、Gateway 侧立即生效（arch-gateway-auth.md）。待做：t3code descriptor `opengent` 能力对象与平台模式回归测试、运行中实例模型列表热更新；Admin Web LLM 用量看板；尝试级用量事件与对账；New API connector 与外部管理通道（阶段 2）；Sub2API 真实冒烟（合规确认后）；连接测试接口 `:test`；OAuth / 设备码账户；测试机上各跑一次 Claude Code 与 Codex 回合核对账本。2026-10-22 晚：产品负责人接受三个外部后端把上游错误文本写入其日志的已知情况，三者放行成员流量；Sub2API 由运维方按需部署（Compose profile `sub2api` / Helm `sub2api.enabled`，平台 PostgreSQL 上的独立数据库与专用角色），合规确认后真实冒烟通过（plan-model-gateway-plugins §2.4、§6.4）。 |
| R | 已完成 | #163、#165、#166、#168 | 平台资源池服务端：保留系统租户 `platform-pool`、`target_pool_grants`（租户 / 套餐）、只读 RLS 策略、跨租户容量函数与咨询锁、先自有机器后资源池的调度、强制 gVisor、只允许代换、`/pool-grants` 接口、节点上报按租户处理（D-072）。真实验收（2026-10-20，办公室测试机，`E2E_POOL=1`）：资源池 Docker 机器分配给租户、实例以 runsc 运行、M1a 全流程与出站检查通过；顺带修复 gVisor 实例无法解析域名（Docker 内置 DNS 在 runsc 下不可用）。用量按 `target_scope` 区分资源池（与快照存储计量同一 PR）。Admin Web（#168）：平台区资源池页面（接入、分配、详情维护），租户区机器列表显示只读的资源池机器。三处规则保持现状（产品负责人 2026-10-20 确认）：撤销分配后已有实例不能再唤醒到该机器，需重建；先用自有机器再用资源池，租户不能选择优先资源池；资源池用量只做统计、不单独计价 |
| M | 已完成 | #172、#174 | MCP 端点，方案 A（D-073，第七节）。服务端（#172）：`allow_mcp_endpoint` 策略（省略保持、变更通知全员）、Runtime 能力 `mcp_assertion`、`:mcp-connection` 签发 `opengent-mcp+jwt` 断言、启动配置注入 `T3CODE_MCP_ENDPOINT`、Gateway 只在策略开启时放行 `/mcp` 与兑换端点（只限所有者，`/mcp` 接受个人 API Token，`/oauth/mcp/*` 一律 404）、Admin Web 策略开关。t3code#38（断言兑换端点）、#40（实例详情中的"MCP 连接"）；子模块更新到 1e3c93638（#174）。真实 Runtime 验证（2026-10-21，`TestRealRuntimeMCPEndpoint`）：断言兑换为 mcp-client 会话，MCP 客户端 `initialize` 与 `tools/list`（返回 83 个工具）成功，重放与连接断言被拒绝。登记 Runtime 版本时声明 `trusted_issuer` 与 `mcp_assertion` |
| A | 进行中 | #173、#175 | 更多 Agent：只上架经审核、能用 API Key 的 ACP Agent（D-074，第八节）。平台按固定版本与摘要安装，以 `source: "local"` 写入 T3 设置；先 Qwen Code（复用 `openai` 供应商），再 Gemini（新增 `gemini` 供应商类型）；拆为 A1–A4。A1（服务端目录与接口、Admin Web）已实现：迁移 `20261020130000_acp_agents`（`kind` / `acp` 列、预置 `qwen-code` 与 `gemini`、`tenant_agents` 与 RLS）、版本制品 `packages` 校验（npm 精确规格 + `dist.integrity`，或 binary https + sha256）、`listTenantAgents` / `updateTenantAgent`、平台区登记制品、租户区启用与固定版本。A2（下发与 Runtime Agent，Qwen Code）已实现：迁移 `20261021090000_runtime_feature_acp`（Runtime 能力 `acp:qwen-code`、实例事件 `instance.warning`）、`service.ACPDelivery` 按启用 / Runtime 能力 / 生效版本 / 供应商类型下发、og-init `install-acp`（npm integrity 校验后 `--ignore-scripts` 安装，binary sha256；回执幂等，保留两个版本）、`adapter/qwencode` 写入 `providerInstances["qwen-code"]`、包装脚本 `runtime/bin/qwen` 与系统级设置 `/etc/qwen-code/settings.json`、`agent_packages` 预设（npm 源取 `agents.npm_registry`）、清理 `.qwen/oauth_creds.json`。与本节的出入：凭据变量加 `OPENGENT_QWEN_` 前缀由包装脚本映射；不写 `~/.qwen/settings.json`，改由系统级设置强制认证方式；npm 镜像暂为部署配置而非系统设置界面。剩余 A3、A4。A4（Gemini 供应商类型与各 Agent 的真实回合验收）按产品负责人 2026-10-21 决定暂缓，作为最后的扩展再做 |
| W | 已完成 | #170 | 企业微信取不到邮箱（D-075）：企业微信客户端内打开登录页（UA 含 `wxwork`）时改用 `snsapi_privateinfo` 网页授权，经 `user_ticket` 读取邮箱；扫码登录取不到邮箱时提示在企业微信内打开（`sso_error=wecom_open_in_app`）。开放平台地址可配置 `idp.wecom_open_url`。真实应用验收需要测试应用 |
| C17 | 已完成 | #205、t3code#44、子模块更新 PR | IDE 联动（按 `用户待确认下.md` 第 27 条的默认做法，第九节）：服务端与 Runtime 已实现——Runtime 镜像带 code-server 4.141.0（官方发布包，两种架构校验 sha256），Runtime 能力 `ide:code-server`（迁移 `20261022120000_runtime_feature_ide`）；og-init `start_ide` 以 agent 身份在 `127.0.0.1:13337` 按需启动（`--auth none`，工作区 `/workspace`，数据在 `~/.opengent/code-server`，30 分钟无连接自动退出，重复调用幂等）；Runtime Agent `POST /v1/ide`（只接受平台组件证书）；`POST /instances/{id}:open-ide`（只限所有者的登录会话，复用端口预览的票据与地址，审计 `openInstanceIde`）。成员客户端（t3code#44）：实例详情中"在浏览器中打开 IDE"按钮，调用 `openInstanceIde` 打开返回的预览地址（Web 预留标签页、桌面端 `openExternal`），Runtime 不支持时提示重启 / 升级，实例停止时禁用。t3code 子模块更新到 9fcb96281（含 t3code#43、#44），两种架构的制品已发布；真实 Runtime 回归（2026-10-23）：`TestRealRuntimeIDE`（code-server 首页 200）、`TestRealRuntimeImage`、`TestRealRuntimeMCPEndpoint` 全部通过 |
| S1 | 已完成 | #151 | 只读分享：`kind=share` 授权、所有者创建、项目成员校验、Gateway 要求被分享人仍在项目中、分享标签吊销、通知；成员客户端 t3code#36（分享管理与"分享给我"） |
| CI | 进行中 | CI1 | 自定义镜像（PRD §9.6，产品负责人 2026-10-23 决定提前实施，D-081）：方案见 [plan-custom-images.md](plan-custom-images.md)。CI1（数据模型、规范校验与渲染、镜像 / 修订 / 构建记录接口、开关 `image_build.enabled`）已完成——平台构建机上的一次性 BuildKit 构建、内置仓库按租户鉴权、Trivy 扫描、复用 D-070 自检，分 CI1–CI7 实施；待确认事项见 `用户待确认下.md` 第 37–45 项 |

## 一、范围与顺序

| 顺序 | 编号 | 功能（PRD） | 是否需要测试机 | 说明 |
| --- | --- | --- | --- | --- |
| 1 | S | 只读分享（§2.3 非目标中的"P2 再考虑只读分享"） | 否 | 复用受控访问的授权、Gateway 放行、只读凭据与按标签吊销 |
| 2 | M | MCP 端点（§7.2、C16、R11） | 否 | 租户策略开启后，T3 的 `/mcp` 经 Gateway 放行 |
| 3 | P | 端口预览（§7.2、§13 风险表） | 否（本机可验收；正式环境需要 `*.preview.{domain}` 证书） | 独立预览域名、独立 Cookie、所有者校验 |
| 4 | J | 定时任务（§11.5） | 否 | 控制面调度、到期前唤醒、经 Runtime Agent 以成员身份发起回合 |
| 5 | R | 平台资源池（§6.8.7、§8.6.2、§10.2.17） | gVisor 验收需要 | 跨租户共享机器，强制最低 gVisor |
| 6 | L | LLM 代理（§6.5，`plan-model-gateway-plugins.md`） | 否 | 按已有模型网关方案推进 |
| 7 | 其余 | Kata、SSH bubblewrap、更多 Agent 适配器、自定义镜像（设计中，见 `plan-custom-images.md`）、IDE 联动、移动推送 | 是 / 部分 | 逐项评估后再细化 |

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

## 八、更多 Agent：经审核的 ACP Agent（D-074）

PRD：§9.1–9.2（P2：Gemini CLI、Qwen Code 等）、§6.5、R8。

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
| A4 Gemini 与真实验收 | `gemini` 供应商类型（放宽 CHECK、Gateway `x-goog-api-key`、本地端点）；`adapter/gemini`、系统级设置、包装脚本；两个 Agent 的真实回合验收 | `store/migrations`、`gateway/credential.go`、`runtimeagent/model.go`、`runtimeagent/adapter/gemini`、`runtime/` | 1 个：放宽 `model_providers.type` | 代换端点的认证头改写、占位值校验 | 每个 Agent 在代换方式下：流式回合、读写文件、执行命令与权限确认、取消、重启后恢复线程；尝试个人登录被拦截；实例内看不到真实 Key |

**待确认（附建议默认）**

- D-074 写的是"超级管理员从 ACP 注册表中挑选"。建议改为迁移预置有适配器的条目，挑选只落在版本上（理由见设计第 1 条）；默认按此执行并修订 D-074 的措辞。
- 首批范围：建议先上 Qwen Code；Gemini 视 Base URL 的验收结果决定是否上架。
- 不放行 npm 的内网租户：本期只支持配置 npm 镜像；平台托管制品（§9.3 制品化，经隧道下载）以后再做。

## 九、其余项的判断

- **SSH 目标 bubblewrap（§8.5）：** PRD 写于 D-065 之前，当时 SSH 实例与主机共用文件系统。现在每个实例都是 systemd 单元：
  - 根目录是只读的 Runtime 镜像 rootfs，只绑定实例自己的家目录与工作区，并且有 `ProtectSystem=strict`、`PrivateDevices` 与独立网络命名空间（`ops-ssh-target.md`）；
  - 再用 bubblewrap 包一层，得到的隔离与现在相同，反而会和 T3、Agent 自带的沙箱设置冲突（平台模式已关闭 Codex 的 bubblewrap）。
  - 结论是不单独实施。如需更强隔离，应该用 Docker / K8s 目标的 gVisor 或 Kata。
- **自定义镜像（§9.6）：** 进行中（CI1 已完成，D-081）。产品负责人 2026-10-23 决定提前实施；构建服务、镜像仓库配额、构建日志与安全扫描的方案与 PR 拆分见 [plan-custom-images.md](plan-custom-images.md)（进度表 CI）。
- **IDE 联动（C17）：** 两个方向（已按 code-server 实施服务端与 Runtime，见进度表 C17 与 `arch-gateway-auth.md`「IDE」一节）：
  - code-server：在实例中运行，经端口预览访问，已具备基础；
  - VS Code Remote Tunnels：需要微软账号，与平台身份体系冲突。
  - 建议优先做 code-server。
- **移动推送（C10）：** 随移动端一起评估。
- **待办（产品负责人 2026-10-20：暂保持现状，保留为待办）：**
  - 客户端多语言：目前只翻译 OpenGent 新增界面；T3 原有界面全量翻译（`plan-t3code-i18n.md` 方案 3）与向上游提交 i18n 提案暂不做。
  - 移动端：等上游稳定后再评估。

## 十、待确认事项

见 `用户待确认下.md` 中 M6 的条目。已确认（2026-10-20）：R 三处规则保持现状；M 采用方案 A；L 方案通过；更多 Agent 按第八节；定时任务保持 T3 自带方式（J）；客户端多语言与移动端保持现状并保留为待办；企业微信邮箱按 D-075。
