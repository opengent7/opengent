# OpenGent 自有模型网关与外部插件设计及实施计划

> 状态：已完成（2026-11-05，D-095：首版只支持 API Key 供应商，Compose 与 Helm 默认开启；订阅 / OAuth 账户以后按供应商逐个开放，插件签名按 D-082 暂缓，价格对账待供应商账单）
> 最后核对：2026-11-05（发布门按 D-095 满足：New API dedicated 真实镜像与 Helm 升级 / 多副本 / 真实 Runtime 实测 `PASS`，见 §10；移入 archive，运行时说明见 `runtime/arch-model-gateway.md`）。此前 2026-10-25（阶段 3 第 3 步与 §10“用量与成本”行：第 202 项按 D-083 实施——租户安全策略 `record_backend_cost`（默认关）开启后同步外部后端的实际费用到单独的 `llm_backend_costs`（只对租户管理员，报表中冲销对应请求的估算，可选周期同步 `model_gateway.backend_cost_sync_interval`）。此前同日（阶段 4 第 1 步 ③ 与 §10“T3 平台模式”行：第 219、220、238、239 项按 D-083 实施——租户策略 `model_gateway_restart_changes`（默认 `on_next_start`）可改为提醒成员重启或空闲时自动重启，后两者立即去掉被移除协议的模型；已发布路由组改名的 Admin Web 提示）。此前同日（第 172、189、191、195 项按 D-083 做成开关 / 显示：§5.2 末尾外部连接的 `single_upstream_account`、续接模型名 `continuation_model_mismatch`，§6.1.1 防 IP 封禁的 `model_gateway.management_lockout_recovery`，§10“路由组”行的发布版本仍有效 continuation 数）。此前同日（§6.1.1 E.6 / E.7 的说明：第 179、180、182、186 项按“确认的做法为默认、另一种做法做成开关”实施——New API 对账的 QuotaPerUnit 费用比较与只读当前令牌、第一次轮换保留原 Key、删除连接时可选删除 OpenGent 新建的 Key。此前同日（§10“T3 平台模式”行：Electron 打包桌面端（Linux AppImage）平台模式真实验收 `PASS`，修复 Linux 上 `opengent://` 回调没有处理程序（t3code#61））。此前同日（§10“T3 平台模式”行与 §7 表“UI”行：描述符 `opengent` 能力对象与运行中模型列表热更新的真实 Runtime 验收 `PASS`（家用测试机 Docker 目标、成员 Web）；验收中发现网关专用模式暂无模型时输入框显示上游的“启用 Provider”，已修复（t3code#60，#302））。此前同日（阶段 3 第 1 / 5 步：尝试级用量与跨小时更正已实施，后端实际费用入账与估算冲销按 D5 不做（阶段 3 实施记录、§6.3.2 与 §10“用量与成本”行、§10 复核）。此前同日（阶段 4 的 t3code 剩余项完成：描述符 `opengent` 能力对象、运行中模型列表热更新、凭据清理复核（t3code#59）；§3.2 剩余项、§7 表、§7.1、阶段 4 第 1 步与 §10“T3 平台模式”行）。此前同日（§10“多租户”：按外部 Token / group / account 逐项的跨租户负向测试 `TestModelGatewayExternalTenantIsolation`，修复管理熔断的全局条目上限与托管对象的单列操作外键；§10 复核结论去掉该项）。此前同日（基线提交 a9a48d58；#282–#289 没有模型网关的功能变化（#288 的 `TestSecretRedLines` 另外覆盖网关账户、New API Key 与虚拟 Key 不进入日志、响应与数据库）；更正正文中已过时的说明：§1 与 §1.2 的“未实现 / fork 未建立”、§2.1 的 `NOT RUN`、阶段 0 PR 3 第 5 步、阶段 1 出口门进展、阶段 3 第 3 / 5 步、§10 发布门结论、§11 风险第 12 项）。此前同日（状态行补充摘要；§10 表头日期与“多租户”“用量与成本”两行（及 §6.3.2 同一格）中已被 #272–#275 推翻的说明更正）。此前同日（§4.4 / §5.2 / §10：外部连接上的有状态 continuation 真实上游验收——三个后端都不能保证把继续请求发回保存回复的上游账户（CLIProxyAPI 把 Responses 转成 Chat；New API 按请求选渠道、亲和只按 `prompt_cache_key` 1 小时；Sub2API 粘滞 1 小时、账户不可用时改发），按 §4.4 不发布该能力：插件能力 `responses.continuation` 只有自有内核声明，经外部连接的回复不登记绑定，此前的外部绑定继续时 `CONTINUATION_UNSUPPORTED`（`TestModelGatewayRealExternalContinuation` 30/30）；产品决定见 `用户待确认下.md` 第 195 项）。此前同日（§5.2 / §10“路由组”：有状态 continuation 的真实上游验收 `PASS`（真实 OpenAI 兼容供应商作为自有连接，`TestModelGatewayRealContinuation`；该供应商支持 `store: true` / `previous_response_id`，响应 ID 425 字符）。此前同日（§6.4 / §10“三个外部插件兼容性”：外部连接的 403 只冷却“成员 × 后端收到的协议”（确认事项 194 的默认做法，401 仍冷却整个成员，自有供应商不变），两项后端侧情况与 CLIProxyAPI 未配置模型的 400 写入兼容性记录（connector 补丁版本），Admin Web 的兼容提示改读插件目录）。此前同日（§6.4 / §10“三个外部插件兼容性”：三个外部 connector 的真实上游推理验收 `PASS`（家用测试机，锁定镜像，真实 Anthropic 与 OpenAI 兼容供应商；`TestReal<X>UpstreamInference` 与 `TestModelGatewayRealExternalUpstream`），发现 New API 与 Sub2API 各一项后端侧情况，见 §10）。此前同日（§4.4 / §5.2 / §10“路由组” / §11 第 9 项：有状态 continuation 已实施（D-085，迁移 `20261025050000_model_continuation_bindings.sql`）——Responses 的 `previous_response_id` 按数据库中的绑定（只存响应 ID 的哈希，按调用方隔离）只发往原连接、账户与发布版本，每次重新校验授权、撤销即拒绝不回退，不切换不重试；与方案的出入见 §5.2 末尾；产品决定见 `用户待确认下.md` 第 188–193 项）。此前同日（§6.1.1 / §8 / §9 阶段 2 第 6 项第 5 步 / §10“管理能力”：专属后端级别已实施（PR E.5，迁移 `20261025030000_model_gateway_dedicated_management.sql`）——平台开关、租户确认、平台自带 Sub2API 排除、跨租户唯一性检查与三个 connector 的 dedicated 读取，与方案的出入见 §6.1.1 末尾；同日 §6.1.1 / §9 阶段 2 第 6 项第 4 步 / §10“管理能力”：New API 的 self 级别读取已实施（PR E.4），与方案的出入见 §6.1.1 末尾；同日 §6.1.1 / §9 阶段 2 第 6 项第 3 步 / §10“管理能力”：管理级别与级别探测、`backend_trace_id` 已实施（PR E.3，迁移 `20261025020000_model_gateway_management_scope.sql`），与方案的出入见 §6.1.1 末尾；同日 §6.1.1 / §8 / §9 阶段 2 第 6 项第 2 步 / §10“管理能力”：管理通道框架与 inference 级别已实施——`modelgateway.ManagementPlugin`、内部端点 `/internal/model-gateway/manage`、`ModelManagementCredential`、带允许列表的管理客户端、熔断、版本门、统一能力词表（三个 connector 1.1.0）、`GET …/capabilities` 与 `…/external-quota|usage|pricing`、Admin Web“额度与用量”卡片，与方案的出入见 §6.1.1 末尾；同日 §6.1.1 / §6.4 / §6.5 / §8 / §9 阶段 2 第 6 项 / §10“管理能力”/ §11 第 8 项：外部 connector 管理通道方案——三个管理级别、统一能力词表、各 connector 的管理规则、New API scope 与级别、管理接口与 PR 拆分；产品决定见 `用户待确认下.md` 第 158–166 项，按推荐默认值推进）。此前 2026-10-24（§5.3 / §8 / §10“虚拟 Key（P1）”/ §11 第 9 项：虚拟 Key 已实施——`model_virtual_keys` / `model_virtual_key_events`（迁移 `20261024090000_model_virtual_keys.sql`）、`/me/model-keys` 签发 / 轮换 / 吊销与租户管理员列表 / 吊销、实例外推理入口 `model_gateway.public_url`、两段鉴权、租户策略默认关闭；同日§10 自有内核交付：升级 / 回滚实测，`scripts/verify-model-gateway-upgrade.sh`、`server/test/mgupgrade/`；§6.1 / §6.2 / §8 / §9 阶段 5 第 2 步 / §10“插件安全”：插件目录、manifest 摘要构建期生成与启动校验、平台允许 / 禁止与租户启停（D-082），迁移 `20261024010000_model_gateway_plugins.sql`，Admin Web“模型网关插件”页面）。此前 2026-10-23（§6.4 / §8 / §9 模型目录定期同步与上游下线自动停用：连接的 `model_sync` / `auto_disable_missing`、River 周期任务、`:sync-models` 与 `GET …/model-sync`，迁移 `20261023130000_model_gateway_model_sync.sql`；同日§6.4 协议转换位置：外部连接 `conversion = opengent | backend`，迁移 `20261023110000_model_gateway_conversion.sql`；同日§5.5 / §11 第 5、7 项：产品负责人 2026-10-22 决定费用、用量与请求模型对各角色在可见范围内都可见，LLM 用量与资源用量报表游标分页，§9 阶段 3 第 4 步与阶段 5 第 3 步同步）。此前 2026-10-22（§9 阶段 4 第 2 项：策略开启时只走模型网关、无路由组的协议不下发模型；同日三个外部 connector 放行成员流量、Sub2API 按需部署（Compose profile / Helm `sub2api.enabled`，独立数据库）与真实冒烟通过，§2.1、§2.4、§6.4、§9 阶段 2、§10；同日模型发现：`GET …/upstream-models` 经 Gateway 内部端点 `/internal/model-gateway/models`，四个插件的 `models` 能力为 supported，§6.4、§6.5、§8、§9；同日阶段 5 第 4 项：连接测试 `:test` 经 Gateway 内部端点执行，§6.4、§8、§9 阶段 5；同日阶段 5：Admin Web 的 mock Playwright 用例、`docs/runtime/arch-model-gateway.md`，§9 阶段 5 与 §10 标注当前状态；同日 阶段 4 服务端 / Runtime：Codex `setupMode=existing` 与 managed 状态迁移、重启 / 排空生效、`/p/` 与 `/m/` 每次请求校验所有者访问条件与负向流程，§7、§7.1、§9 阶段 4；同日阶段 3 服务端：目录价格与费用估算、小时汇总的路由组与费用口径维度、LLM 用量读取接口与 CSV 导出、§11 第 5、7 项按推荐默认值实施，迁移 `20261022090000_llm_usage_cost.sql`，§5.4、§5.5、§8、§9 阶段 3；同日Anthropic / Responses 流缺终止事件改为流中断、Chat 的已知限制，§6.4 New API 段落、§11 第 13 项；同日阶段 2 第 2 步 New API connector：§2.1 真实 v1.0.0-rc.44 镜像冒烟、§2.4 正文日志结论、§6.4、§6.5、§9；同日阶段 2 第 3 步：Sub2API connector、`sub2apitest` fixture、0.2.16 正文日志复核与部署条件，§2.1、§2.4、§6.4、§9 阶段 2 第 3 步）。此前同日（阶段 2 第 1 步：外部 connector 框架与 CLIProxyAPI connector、第一组外部 fixture、真实 v8.0.36 镜像冒烟，§2.4、§6.2、§6.4、§9 阶段 2 第 1 / 4 步）。此前 2026-10-21（阶段 1 调用前持久 attempt 与崩溃未知状态：迁移 `20261021220000_llm_attempts.sql`，§9 阶段 1 第 5 步与出口门；同日阶段 1 遗留：路由组开放 `weighted` 策略、账户级限额入库，迁移 `20261021210000_model_gateway_weighted_limits.sql`，§5.1、§5.2、§6.3.2、§9 阶段 1 第 5 步；同日1e 实例使用模型网关：§9 阶段 1 第 2 步的 `Expand` 与模型变量保护、阶段 4 第 2 步的路由组模型目录已完成；同日阶段 1 route 与 `/m/` 接线：§6.3.2 的 route 行已迁入，§9 阶段 1 第 5 步的实施说明；同日阶段 1 数据模型与管理接口：迁移 `20261021180000_model_gateway.sql`、§5 / §8 / §9 的实施说明；同日阶段 1 native / translate PR：§6.3.2 的 native 与 translate 行已迁入；此前同日 D-078：跨协议转换纳入阶段 1；CLIProxyAPI 锁定 v8.0.36、Sub2API 锁定 0.2.16；fork `opengent7/magpie` 已建立）。此前 2026-10-21（阶段 0 PR 3：Magpie 依赖拆分 POC、上游 HEAD 与外部镜像 digest，§2.1、§6.3、§9、§11 已更新；同日 §11 第 1–3 项已确认：D-076、D-077；网关以插件方式启用）。此前 2026-10-20（基线提交 70dd767；产品负责人 2026-10-20 确认方案后按当前代码核对：D-057/D-059 凭据代换、D-071 受信签发方、D-072 资源池只允许代换、用量 target_scope、API Token / 服务账号、t3code 平台模式现状；阶段 0 改为具体 PR 清单））
> 关联代码：server/internal/gateway/credential.go、server/internal/service/credential.go、server/internal/service/model_provider.go、server/internal/domain/egress.go、server/internal/runtimeagent/model.go、server/internal/runtimeagent/config.go、server/internal/runtimeagent/adapter/、server/internal/app/gateway.go、server/internal/authz/authz.go、server/internal/store/migrations/00012_model_providers.sql、server/internal/store/migrations/20261018090000_model_provider_credential_mode.sql、server/internal/store/queries/model_providers.sql、server/internal/store/queries/instance_tunnels.sql、server/internal/store/migrations/00027_usage.sql、server/api/openapi.yaml、admin-web/src/features/config/、admin-web/src/features/usage/、t3code/apps/server/src/opengent/、t3code/packages/contracts/src/environment.ts、server/internal/store/migrations/20261021180000_model_gateway.sql、server/internal/store/queries/model_gateway.sql、server/internal/store/queries/model_route_group.sql、server/internal/domain/model_gateway.go、server/internal/service/model_gateway.go、server/internal/service/model_route_group.go、server/internal/modelgateway/route/、server/internal/gateway/modelgateway.go、server/internal/service/model_route.go、server/internal/service/model_gateway_instance.go、server/internal/domain/secret.go、server/internal/service/secret.go、server/internal/modelgateway/connector/、server/internal/domain/llm_cost.go、server/internal/service/llm_usage.go、server/internal/service/llm_usage_report.go、server/internal/store/migrations/20261022090000_llm_usage_cost.sql、server/internal/oginit/subscriptions.go、server/internal/oginit/handler.go、server/test/model_gateway_revocation_integration_test.go、admin-web/src/features/model-gateway/、admin-web/e2e/model-gateway.spec.ts、server/internal/service/model_gateway_sync.go、server/internal/domain/model_sync.go、server/internal/store/migrations/20261023130000_model_gateway_model_sync.sql、scripts/verify-model-gateway-upgrade.sh、server/test/mgupgrade/

## 1. 目标与结论

本方案以 [Magpie](https://github.com/yetone/magpie) 为源码基础，**fork 并修改其核心，形成 OpenGent 自有的 Model Gateway Provider 能力**；[CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI)、[New API](https://github.com/QuantumNous/new-api) 和 [Sub2API](https://github.com/Wei-Shaw/sub2api) 则通过 connector 插件对接已有服务。四种能力纳入统一插件目录，但代码所有权、配置权威和交付责任不同：

| 插件 | 定位 | 代码与运维责任 |
| --- | --- | --- |
| OpenGent 自有 Provider（基于 Magpie fork） | 内置一方插件，标识 `opengent`，来源标记 `magpie` | OpenGent 维护派生源码、企业账户管理、协议处理与调度，随平台构建和发布；管理员无需另行部署原版 Magpie |
| CLIProxyAPI / New API / Sub2API | 外部服务 connector 插件 | OpenGent 维护接入、能力映射和兼容测试；原服务由企业或服务运维方部署、升级和管理 |

“Provider”在这里指管理面模型供应能力，不是 T3 的 Agent `ProviderDriver`。自有能力也按插件契约注册、启用和审计，但不能实现成仅给外部 Magpie 服务套一层 connector。满足四个产品目标：

1. 租户管理员在企业边界内管理 API Key、OAuth/订阅账户和其他已审核的 Provider；成员不接触上游凭据。
2. 租户管理员可以建立路由组，把不同后端的连接、模型或后端路由作为一个可选模型，并在允许的请求边界执行失败切换。
3. 自有 Provider 与三个外部 connector 统一按插件管理；管理员还可启用经过审核的 Provider/路由扩展。
4. 控制面提供租户总看板和按租户成员拆分的模型请求量、Token、成本与失败数据。

登录 T3Code 平台模式后，实例内的 Agent 只拿到本地模型端点与占位凭据（D-057，已实现），Runtime Agent 以实例证书经 mTLS 把请求交给 OpenGent Model Gateway；实例之外的调用方（P1，见 §5.3）才使用平台签发、受范围约束的虚拟模型 Key。T3 Runtime 不接触上游凭据；自有 Provider 的上游凭据由 OpenGent Secret 管理，外部服务的连接凭据只供 connector 使用，外部上游账户仍由对应服务管理。成员不再需要在 T3Code 中配置上游 Key，也不使用平台模式的个人订阅登录。T3 的 Agent Provider SPI 继续负责 Agent 会话与工具编排。

本方案最初只写设计和实施顺序；实施进度以抬头状态行、§9 各阶段的实施说明与 §10 为准，已实现部分的稳定语义见 `docs/runtime/arch-model-gateway.md`。

优先级说明：PRD 功能清单仍把"LLM 代理"列为 P2（§6.5 功能表、§6.9 `llm_tokens` 指标），推进计划放在 M6（§17.1）；产品负责人 2026-10-20 确认本方案作为 M6 L 线实施（`plan-m6-p2.md` 第〇节）。阶段 0 的文档 PR（§9）同步 PRD 的优先级与 §6.5 描述；实例资源用量的既有 P0 不受影响。

### 1.1 推荐的最小实现

> 2026-10-20 核对：D-057 的凭据代换最小版已实现并上线（M2 V2–V4，见 `docs/runtime/arch-gateway-auth.md`"模型凭据代换端点"）：Runtime Agent 在实例回环地址（默认 `127.0.0.1:7447`）提供 `/p/{供应商 ID}/…`，Agent 只有占位凭据 `og-ph-…`；Runtime Agent 以实例证书经 mTLS 转给 Gateway 的代换端点（`tunnel.credential_listen_addr`，Helm / Compose 端口 8446），`CredentialService.ResolveCredential` 每次请求查库、解密 Key、不缓存（D-059），`CredentialProxy` 只改写认证头后流式转发。本方案在其上演进：**实例内端点、占位凭据、实例证书身份与适配器保持不变**，平台侧把"按供应商 ID 代换"扩展为"按模型 slug 解析路由 → 自有 Provider 或外部 connector"，并增加账户池、路由组与用量。实例内不再需要虚拟 Key（实例证书已经给出租户 / 项目 / 实例 / 所有者身份，且每次请求校验当前证书序列号）；虚拟 Key 只留给实例之外的调用方（§5.3、§11）。

- 在现有代换端点之上建立 OpenGent Model Gateway：统一调用方身份（实例证书；P1 起另有虚拟 Key）、租户/项目/成员授权、路由和 LLM 用量事件；fork Magpie 的协议、供应商适配、账户调度等核心作为自有 Provider 的实现基础。
- 定义 **OpenGent Model Gateway Plugin Contract**，区分 `native` 与 `external_connector`；首批稳定 `plugin_key` 为 `opengent`、`cliproxyapi`、`new-api`、`sub2api`，数据库资源 ID 另用 `mgp_` 前缀。该契约与 T3 的 `ProviderDriver` / `ProviderAdapterV2` 分开。自有插件编译进受控 Gateway，三个 connector 通过受限通道调用外部服务。
- 首批支持 OpenAI Chat Completions、Responses 和 Anthropic Messages；每种能力只发布经过验证的协议/模型组合。自有 Provider 的路由/账户调度复用并改造 Magpie 实现，外部服务保留自身内部调度；先交付 `order` + 有界失败切换。
- 插件只能来自平台审核并签名的目录。租户可以启用和配置插件，P0 不允许租户上传任意 npm、Git 或本地代码。

这里的“插件”仍分两层：第一层是 OpenGent 自有 Provider 插件与三个外部 connector；第二层是自有内核或外部后端支持的、经平台审核允许的供应商/路由扩展。自有内核的扩展从 Magpie 机制改造而来，必须适配 OpenGent 的凭据、隔离与发布规则；P0 审核扩展随自有制品编译/打包发布，租户只启用已发布目录能力，不提供运行时下载或热安装代码。CLIProxyAPI、New API、Sub2API 不必实现 Magpie 的插件 ABI。四种能力都在首批交付范围内；“支持所有 Provider”指可持续扩展的目录，不承诺未验证的协议、订阅或任意插件代码。

首批包含两条交付线：**自有能力要完成 fork、代码改造、构建与平台部署集成**，管理员直接在 OpenGent 配置供应商、企业订阅账户和路由；**三个外部插件按已有服务接入**，管理员登记地址与受范围限制的凭据，不负责自动安装、升级外部平台及其数据库。外部管理 API 可用时提供授权后的账户/分组操作，不可用时显示“在外部平台管理”。该降级不代替自有 Provider 必须实现的管理能力。

### 1.2 Magpie fork 与代码归属

实施在 OpenGent 组织建立 Magpie 源码 fork，从固定上游提交开始，保留许可证、版权、上游 SHA、fork SHA 与本地修改记录。按 AGENTS.md 的 Go 单模块约定，推荐把所需无头核心经改造同步到 `server/internal/modelgateway/`，复用 `server/go.mod`。入口先挂在现有 `server/cmd/gateway` 的代换监听器上（`app.ServeCredentials`，同一 mTLS 与 `secrets.master_key`，D-059），是否拆出独立的 `server/cmd/model-gateway` 进程见 §11；fork 表示维护源码派生关系，不在主仓库嵌入另一套 Go module。派生核心的源修改在 fork 维护，经可复现的同步步骤进入主仓库；OpenGent 组装代码在主仓库维护，避免同一派生文件两处独立修改。

自有代码通过 OpenGent 的 service/store/Secret 接口管理数据；从上游迁入的核心只消费经过授权的配置快照和按调用授权的凭据，不能跨模块直接 import 上游 `internal/*`。不搬入桌面 GUI、个人本机管理入口和本地 JSONL 账本，不保留第二套租户、账户或路由配置权威。具体改造清单见 §6.3。

记录每次同步的上游基线、选取提交、本地补丁和兼容测试；只合入审查通过的修复/能力，禁止自动跟随上游 `main`。自有插件版本随 OpenGent 发布，保留前一配置/契约版本的兼容与回滚；三个外部 connector 则分别锁定其支持的远端版本。fork 仓库 `opengent7/magpie` 已于 2026-10-21 建立，迁入记录见 `server/internal/modelgateway/UPSTREAM.md`。

未包含的新增能力：成员自带上游订阅、提示词/会话正文存储、任意插件代码执行、支付结算和按美元余额扣款；既有实例直连仅按 §4.2 保留迁移兼容。

## 2. 自有内核来源与外部后端差异

### 2.1 调研版本

New API v1.0.0-rc.44 官方镜像（tag 与固定提交 `633b4c5b190d` 一致）以假渠道上游完成冒烟（见 §6.4）；以下是设计依据的固定源码快照，兼容性不能外推到所有版本。尚未启动服务、执行真实订阅授权或推理，运行时验收均为 `NOT RUN`（阶段 0 PR 3 只对 Magpie 派生代码跑了离线 fake 上游试迁，见 §6.3.4）。2026-10-22：CLIProxyAPI v8.0.36 官方镜像已以假上游完成 connector 冒烟（无真实 Key 与真实订阅，见 §6.4）；真实订阅授权与真实推理仍为 `NOT RUN`。Sub2API 0.2.16 官方镜像以平台 Compose 的 `sub2api` profile 启动，管理员完成合规承诺的电子确认（产品负责人授权）后，经真实 Sub2API 的 connector 冒烟通过（假上游，见 §6.4）。2026-10-25：三个外部后端的真实上游推理与管理读取冒烟 `PASS`（§10“三个外部插件兼容性”“管理能力”）；真实订阅授权仍为 `NOT RUN`（订阅账户未实现，§11 第 4 项）。

| 源码来源 / plugin_key | 固定提交 | 接入定位 |
| --- | --- | --- |
| Magpie 上游 / 自有插件 `opengent` | [`48e59c5b8908`](https://github.com/yetone/magpie/commit/48e59c5b8908aac83ac9d3b52e40a6fabe272331)，fork 起点；fork 仓库 [`opengent7/magpie`](https://github.com/opengent7/magpie)（2026-10-21 建立） | 多协议、路由组、账户与扩展的源码基础；能力须经 OpenGent 改造后重新验收 |
| CLIProxyAPI / `cliproxyapi` | tag `v8.0.36` = [`20c9095cac08`](https://github.com/router-for-me/CLIProxyAPI/commit/20c9095cac089c6a8e40554debe4dd8a19d4c14f)（产品负责人 2026-10-21 要求用最新版本） | CLI 订阅/API 凭据池和兼容协议转发 |
| New API / `new-api` | [`633b4c5b190d`](https://github.com/QuantumNous/new-api/commit/633b4c5b190dc1af99a2814391354d86948e7943)，2026-10-13 核对 | 多渠道模型网关、Token/group、配额与内部计费 |
| Sub2API / `sub2api` | tag `0.2.16` = [`01842576b3d5`](https://github.com/Wei-Shaw/sub2api/commit/01842576b3d5c1e2545b5a99ad555d36e28ed306)（产品负责人 2026-10-21 确认用正式发布版） | 多账户/订阅调度、API Key/group、用量与费用 |

2026-10-21 核对（阶段 0 PR 3）：四个固定提交都仍可从 GitHub 获取（`git fetch --depth 1 origin <sha>`）。

| 来源 | 固定提交对应版本 | 上游当前 HEAD（2026-11-04） | 官方镜像（多架构 index digest，amd64 + arm64） |
| --- | --- | --- | --- |
| Magpie | 无 tag；2026-10-12 提交，MIT | `f0b99745ed05`（2026-11-04 核对；以新同步基线为准） | 不使用上游镜像：自有插件随 OpenGent Gateway 镜像构建 |
| CLIProxyAPI | tag `v8.0.36`（2026-10-20），MIT | 同 `v8.0.36` | `docker.io/eceasy/cli-proxy-api:v8.0.36@sha256:bc25ea627f675e4e3714f48d3b1dd22643e45464dcc1c3c7c5688f51bc6b49fb`（镜像无 OCI revision 标签，以 tag 对应提交为准）。原调研的 `v8.0.27` 不再使用 |
| New API | tag `v1.0.0-rc.44`，AGPL-3.0 | `206e0fa5c600`（最新 tag `v1.0.0-rc.45`） | `docker.io/calciumion/new-api:v1.0.0-rc.44@sha256:67bf271602177ff31bbb4b34f20d5f33003d3108514bd23412cff66498c05a84`（`org.opencontainers.image.revision` 与固定提交一致） |
| Sub2API | tag `0.2.16`（原固定提交没有对应发布，已改锁），LGPL-3.0 | `8f2cbb53d9d1`（最新 tag `v0.2.17`） | 固定提交没有官方镜像。最近的发布：`docker.io/weishaw/sub2api:0.2.15@sha256:da0fd94daebf890419e21e956821fd6c2008fc666f9617f2eb917f4492245da3`（revision `f2669c8cf625`）、`0.2.16@sha256:799e9b4ee9e3164f13fe74f4df93022048cb902eda533b98fe5751c883eb1a7c`（revision `01842576b3d5`，在固定提交之后 43 个提交）。采用 `0.2.16@sha256:799e9b4ee9e3164f13fe74f4df93022048cb902eda533b98fe5751c883eb1a7c`；阶段 2 联调前按 §2.4 重新核对正文日志路径 |

镜像 digest 用 `docker buildx imagetools inspect` 经本地代理读取。外部平台是独立部署的服务，OpenGent 不链接其代码，AGPL / LGPL 只影响运维方的再分发义务（§11 风险第 1 项）。

Magpie 固定提交之后与本方案相关的上游变化（fork 时逐个评估是否合入，不整体跟随 `main`）：

- `f8214ec9`（2026-10-12）：第三方 Anthropic 兼容端点拒绝同时携带 `x-api-key` 与 `Authorization` 时，改为只发其中一个。这与首批 Anthropic API Key 供应商直接相关，**建议合入**（只取请求头选择逻辑，不取其按 401 正文学习的部分，见 §6.3.2）。
- `fa44fde4`：代理用户名与密码不出现在日志、错误与状态中。OpenGent 不迁入 `netproxy`，出站走平台出站策略；该修复只作为脱敏测试用例参考。
- `22512cde`：未知失败后不再让账户 Key 进入休息。需要新增可配置 rest-cap 语义；当前 OpenGent 只有固定错误类别与 Host 注入预算，本轮评估后暂不合入，待产品决定。
- `9916a946`、`d9ca84a2`、`7a949063`、`d182294b`、`c20bb76c`：OTel 导出插件、内置 TLS、IP 白名单、局域网 / `Origin: null` 放行规则。都属于剥离的本机入口与观测路径，不合入。
- 固定提交之后 `sniff.go` 增加了 `service_tier` 与 Chat 流尾部的读取，`upstream.go` 增加了更多上游字段。`service_tier` 不在 D-076 白名单内，不合入。
- 没有发现针对拟迁入文件的已披露安全公告（GitHub 无 security advisory；提交说明中检索 security / leak / redact / credential 等关键词）。

### 2.2 推理和管理能力

| 后端 | 已见推理入口 | 管理接入与范围 |
| --- | --- | --- |
| Magpie 上游核心 | `/v1/models`、`/v1/chat/completions`、`/v1/responses`、`/v1/messages`；`group/*` 可作为模型选择 | 这些是 fork 前的能力依据。模型、账户、路由和扩展需改接 OpenGent 控制面，替换其本机配置与凭据假设；不直接暴露原版管理入口。参考 [路由源码](https://github.com/yetone/magpie/blob/48e59c5b8908aac83ac9d3b52e40a6fabe272331/internal/gateway/gateway.go#L520-L576)、[路由组与插件说明](https://github.com/yetone/magpie/blob/48e59c5b8908aac83ac9d3b52e40a6fabe272331/README.md#routing-groups) |
| CLIProxyAPI | Chat Completions、Responses、Messages 与 Gemini 路由；Responses 另有 WebSocket | 当前快照管理面为 `/v8/management`，覆盖 config、credentials、OAuth、模型和 usage queue；管理 Key 与 `access.api-keys` 分离。参考 [推理路由](https://github.com/router-for-me/CLIProxyAPI/blob/bf9341629ef2300ac9d846a2e80fe2756f63a671/internal/api/server_routes.go#L63-L136)、[管理 API v8](https://help.router-for.me/management/apiv8) |
| New API | `/v1/models`、Chat Completions、Messages、Responses；Gemini `/v1beta/*` | `/api/*` 的 channel/model/group/token/log 能力需分别授权；推理 relay Token 与管理 PAT 分离。`countTokens` 路径存在未实现项，不能宣称全量 Anthropic 兼容。参考 [推理路由](https://github.com/QuantumNous/new-api/blob/633b4c5b190dc1af99a2814391354d86948e7943/router/relay-router.go#L15-L206)、[Responses 注册](https://github.com/QuantumNous/new-api/blob/633b4c5b190dc1af99a2814391354d86948e7943/pkg/jsplugin/routing.go#L88-L104)、[管理权限映射](https://github.com/QuantumNous/new-api/blob/633b4c5b190dc1af99a2814391354d86948e7943/middleware/access_token_routes.go) |
| Sub2API | Messages、Responses、Chat Completions、模型/用量入口及 Gemini 原生协议；按 group/platform 分派 | `/api/v1` 有 keys/groups/accounts/usage/subscriptions 管理；推理 API Key 与 admin JWT/管理 Key 分离。后端 group 是计费/账户池，不能替代 OpenGent 路由授权。参考 [网关路由](https://github.com/Wei-Shaw/sub2api/blob/ab80abc6d1f929a6864c8804fd077b509d21fda2/backend/internal/server/routes/gateway.go#L179-L239)、[服务路由](https://github.com/Wei-Shaw/sub2api/blob/ab80abc6d1f929a6864c8804fd077b509d21fda2/backend/internal/server/router.go#L119-L132)、[组合分组](https://github.com/Wei-Shaw/sub2api/blob/ab80abc6d1f929a6864c8804fd077b509d21fda2/docs/COMPOSITE_GROUPS.md) |

协议路径存在不等于 Agent 完整可用；工具调用、流式、usage、count_tokens、continuation 和取消需要各自 fixture 与真实请求验收。

### 2.3 插件需要适配的差异

- **Magpie fork**：复用并修改模型协议、供应商适配、账户调度和路由逻辑；控制面配置、Secret、成员身份与用量事件由 OpenGent 接管。本机配置及 JSONL 账本不能作为派生实现的数据权威；目录价格只能说明估算成本。社区插件和意图路由有内容访问能力，不能未经审核继承到平台。参考 [插件说明](https://github.com/yetone/magpie/blob/48e59c5b8908aac83ac9d3b52e40a6fabe272331/README.md#plugins)、[用量账本](https://github.com/yetone/magpie/blob/48e59c5b8908aac83ac9d3b52e40a6fabe272331/internal/usage/ledger.go)。
- **CLIProxyAPI**：当前配置、凭据池和管理面是进程级，设计采用租户专用实例；多个推理 Key 不构成租户 ACL。usage 默认关闭，启用后为短期内存队列，读取会消费记录，不能作为持久账本。`request-retry=0` 仅关闭额外轮次，第 0 轮仍可能换凭据，需同时限制 `max-retry-credentials`；OpenGent 只负责跨后端预算。参考 [配置说明](https://help.router-for.me/configuration/options)、[轮内尝试](https://github.com/router-for-me/CLIProxyAPI/blob/bf9341629ef2300ac9d846a2e80fe2756f63a671/sdk/cliproxy/auth/conductor_execution.go#L483-L539)。
- **New API**：管理 PAT 可按操作授权，但创建 PAT 需要控制台 session/security proof；管理员先创建后写入 OpenGent Secret，connector 不保存浏览器 session。全用户日志 `log:read` 与自身用量 `usage:read` 分开，具体范围见 §6.5；操作 scope 不构成租户隔离。`quota` 是积分，受 `QuotaPerUnit`、模型/缓存/group 倍率影响，保留原始值与估算来源，不当作供应商账单。参考 [PAT 创建](https://github.com/QuantumNous/new-api/blob/633b4c5b190dc1af99a2814391354d86948e7943/controller/access_token.go#L115-L186)、[计费计算](https://github.com/QuantumNous/new-api/blob/633b4c5b190dc1af99a2814391354d86948e7943/service/text_quota.go#L220-L479)。
- **Sub2API**：`total_cost` 为标准费用，`actual_cost` 为应用倍率后的扣除，账号成本另计；插件分别映射，不统称“实际供应商费用”。原生插件当前仅覆盖有限的 outbound transport 能力，不等同 OpenGent connector；内部账号重试/切换要纳入总预算。参考 [费用计算](https://github.com/Wei-Shaw/sub2api/blob/ab80abc6d1f929a6864c8804fd077b509d21fda2/backend/internal/service/billing_service.go#L1688-L1705)、[账号扣量](https://github.com/Wei-Shaw/sub2api/blob/ab80abc6d1f929a6864c8804fd077b509d21fda2/backend/internal/service/gateway_usage_billing.go#L150-L188)、[原生插件边界](https://github.com/Wei-Shaw/sub2api/blob/ab80abc6d1f929a6864c8804fd077b509d21fda2/docs/PLUGIN_DEVELOPMENT.md#L111-L147)。

### 2.4 正文日志的接入条件

下列是与 OpenGent 现有数据驻留规则直接相关的源码行为。满足这些条件前，只能完成开发/隔离验证，不能认定可承载平台成员流量。三个外部后端在满足推荐配置后仍会把上游错误文本写入自己的日志，产品负责人 2026-10-22 接受为已知情况并放行成员流量（见下表）。

| 后端 | 已发现行为 | OpenGent 部署条件 |
| --- | --- | --- |
| Magpie 上游 | Gateway 的 capture/archive 路径支持捕获请求/响应正文与归档 | 自有 fork 移除或替换这些链路，只保留元数据观测；验证错误、SSE 中止和 tracing 不写正文。参考 [capture](https://github.com/yetone/magpie/blob/48e59c5b8908aac83ac9d3b52e40a6fabe272331/internal/gateway/capture.go#L13-L74)、[archive](https://github.com/yetone/magpie/blob/48e59c5b8908aac83ac9d3b52e40a6fabe272331/internal/gateway/archive.go#L1-L18) |
| CLIProxyAPI | `request-log=false` 仍可能在错误路径捕获正文；`commercial-mode=true` 才跳过请求日志中间件 | 锁定该版本的 commercial mode，关闭请求/文件日志，并验证 4xx/5xx 与流式中止无正文落盘。2026-10-22 冒烟（v8.0.36 镜像，`commercial-mode: true`、`request-log: false`、`logging-to-file: false`、`debug: false`）：请求日志与日志文件都没有产生，但上游返回 4xx/5xx 时 `sdk/cliproxy/auth/conductor_execution.go` 以 warn 级别把上游错误正文写到标准输出（`upstream execution failed: … err=<上游错误正文>`），没有配置项可以关闭（只有 `debug` 开关）。产品负责人 2026-10-22 接受这一已知情况（影响不大），已放行成员流量，上述配置作为推荐部署条件保留。参考 [中间件](https://github.com/router-for-me/CLIProxyAPI/blob/bf9341629ef2300ac9d846a2e80fe2756f63a671/internal/api/middleware/request_logging.go#L30-L75)、[注册条件](https://github.com/router-for-me/CLIProxyAPI/blob/bf9341629ef2300ac9d846a2e80fe2756f63a671/internal/api/server.go#L179-L192) |
| New API | DEBUG 路径可输出请求/响应；关闭 DEBUG 后部分上游错误仍写正文片段 | 关闭 DEBUG，并使用修复错误正文日志的受控版本；仅做日志保留期或访问控制不满足“不落正文”。2026-10-22 按 v1.0.0-rc.44（`633b4c5b190d`）源码与官方镜像冒烟核对（`DEBUG`、`ERROR_LOG_ENABLED` 默认关闭，`--log-dir=` 不写日志文件，SQLite）：提示词、系统提示与回答没有出现在标准输出与数据库中；数据库日志表（`logs`）只有 Token、额度、模型、渠道等元数据，New API 没有保存请求 / 响应正文的功能。但渠道上游返回错误时，标准输出以 ERR 级别写出上游错误消息（`controller/relay.go` 的 `relay error: …`、`channel error … status_code=…`）与非 JSON 错误体（`service/error.go` 的 `bad response status code %d, body: …`，最多 2048 字节，`DEBUG` 时不截断）；`relay/channel/openai/relay-openai.go` 在流结束处理失败时写出最后一个流事件（回答片段，冒烟未触发）；没有配置项可以关掉。`ERROR_LOG_ENABLED=true` 时上游错误消息还会存入日志表，`DEBUG=true` 时整段请求正文写日志（`relay/compatible_handler.go`）。部署条件：`DEBUG=false`、`ERROR_LOG_ENABLED=false`、`--log-dir=`、`RetryTimes=0`，作为推荐配置；标准输出中的上游错误文本由产品负责人 2026-10-22 接受为已知情况，已放行成员流量。参考 [请求日志](https://github.com/QuantumNous/new-api/blob/633b4c5b190dc1af99a2814391354d86948e7943/relay/compatible_handler.go#L122-L149)、[错误路径](https://github.com/QuantumNous/new-api/blob/633b4c5b190dc1af99a2814391354d86948e7943/service/error.go#L87-L136) |
| Sub2API | Prompt Audit/调试可保存正文，非法 JSON 和部分上游错误路径也写正文片段。2026-10-22 按 0.2.16（`01842576b3d5`）源码复核：① 上游错误正文无条件写日志：`service/gateway_upstream_response.go`（不可重试的上游错误）、`gateway_forward.go`（切换 / 重试耗尽与流内 SSE 错误事件）、`gateway_anthropic_passthrough.go`、`gateway_bedrock.go` 以 `LegacyPrintf("… Body=%s")` 记录上游错误正文前 1000 字节，消息含 error 被推断为 error 级；`gateway.log_upstream_error_body`（默认 true）只控制 ops 错误详情，不控制这些日志。② warn 及以上的日志经 `OpsSystemLogSink` 写入 Sub2API 自己的 PostgreSQL 表 `ops_system_logs`（`ProvideOpsSystemLogSink` 不受 `ops.enabled` 控制，默认保留 30 天），同时输出到标准输出与默认开启的日志文件（`log.output.to_file`）。③ `ops_error_logs`（`ops.enabled` 默认 true）保存发给客户端的错误体、上游错误消息，以及 `log_upstream_error_body` 开启时上游错误正文前 2048 字节。④ Prompt Audit（`securityaudit`，`prompt_audit_events.full_prompt` 最多 65536 字符）默认关闭。⑤ 请求体解析失败（不是合法 JSON，或 `model` / `stream` 类型错误）时 `handler/request_body_parse_log.go` 无条件记录请求体首尾各 256 字节（warn，也会落 `ops_system_logs`）；OpenGent 的 `meter` 在转发前已拒绝这类请求，`/m/` 流量不会触发。⑥ 用量与请求记录 `usage_logs` 只有 Token、费用、模型、IP、User-Agent 等元数据，不含正文；`audit_logs` 只记管理面请求。 | 保持 Prompt Audit 关闭，`gateway.log_upstream_error_body: false`，`ops.enabled: false`（不写 `ops_error_logs`），`log.output.to_file: false`，并验证 4xx/5xx 与流式中止无正文落盘。即便如此 ①② 仍把上游错误正文写入标准输出与 `ops_system_logs`，没有配置项可以关闭：产品负责人 2026-10-22 接受为已知情况，由运维方选择启用 Sub2API（平台 Compose profile `sub2api` / Helm `sub2api.enabled` 按上述条件部署）后放行成员流量；上游把这些日志纳入 `log_upstream_error_body` 开关后再去掉这一说明。2026-10-22 真实冒烟核对：提示词、系统提示与回答没有出现在标准输出、数据库与 Redis 中，`ops_error_logs` 为空，没有日志文件，上游错误文本出现在标准输出与 `ops_system_logs`（见 §6.4）。参考 [Prompt Audit](https://github.com/Wei-Shaw/sub2api/blob/01842576b3d5c1e2545b5a99ad555d36e28ed306/backend/internal/securityaudit/prompt_snapshot.go#L32-L81)、[非法 JSON 日志](https://github.com/Wei-Shaw/sub2api/blob/01842576b3d5c1e2545b5a99ad555d36e28ed306/backend/internal/handler/request_body_parse_log.go#L10-L47)、[上游错误](https://github.com/Wei-Shaw/sub2api/blob/01842576b3d5c1e2545b5a99ad555d36e28ed306/backend/internal/service/gateway_upstream_response.go#L370-L400)、[日志落库](https://github.com/Wei-Shaw/sub2api/blob/01842576b3d5c1e2545b5a99ad555d36e28ed306/backend/internal/service/ops_system_log_sink.go#L150-L175) |

自有 Magpie 派生内核及所有附加扩展也需跑相同的无正文日志验收；自有内核的问题直接在 fork 代码中修复。三个外部平台仅承担对接，不将维护它们的源码 fork 列为交付项；需要修复时推动上游或由服务运维方提供符合条件的版本；三者现有的上游错误文本日志由产品负责人 2026-10-22 接受为已知情况，不再阻塞成员流量。connector 无法补救外部服务已经落盘的正文。

## 3. OpenGent 当前基线与缺口

2026-10-20 按 `origin/main`（70dd767）核对。"已有"指代码中存在并有测试，不代表已覆盖本方案的全部语义。

### 3.1 已有可复用链路

| 能力 | 现状（代码位置） | 对本方案的意义 |
| --- | --- | --- |
| 租户模型供应商 | `model_providers`（`00012_model_providers.sql`；`00028_secrets.sql` 增加 `secret_id`、`allowed_project_ids`；`20261018090000_model_provider_credential_mode.sql` 增加 `credential_mode substitute/direct`，默认 `substitute`）。`ModelProviderService`（`service/model_provider.go`）：CRUD、Key 存为租户级 `api_key` 密钥（Secret Box 信封加密、只返回末 4 位）、审计、旧密文兼容迁移。ID 前缀 `mdp_`。OpenAPI `listModelProviders` / `createModelProvider` / `getModelProvider` / `updateModelProvider` / `deleteModelProvider`（`/model-providers`，tag `model-providers`） | 作为"兼容直连 / 代换 Provider"保留；Gateway 路径的新表复用其 Secret 引用与项目范围语义 |
| 凭据代换端点（D-057、D-059） | `gateway/credential.go` 的 `CredentialProxy`（`/p/{provider}/…` 与 `POST /v1/certificate`）；`service/credential.go` 的 `CredentialService.ResolveCredential`：平台作用域按实例 ID 读 `GetInstanceCredentialIdentity`（`queries/instance_tunnels.sql`），校验证书序列号与运行状态，再进入租户作用域读 `GetModelProviderWithKey` 并校验供应商与密钥的项目范围；每次请求解密、不缓存；按实例限流 600 次/分钟（`app/gateway.go`）；日志只有实例、租户、供应商、方法、状态码、耗时、字节数 | 本方案的数据面起点：调用方身份、"先定位后租户作用域"两段查询、Key 只在内存、流式转发都已具备 |
| 下发规则 | `domain.ModelProviderDelivery`（`domain/egress.go`）；`InstanceConfig` 只在 `credential_mode=direct`、租户策略 `allow_direct_model_keys`、目标可做用户隔离且**实例不在平台资源池**（`InstanceOnPool`，D-072）时直接注入；否则代换或不下发 | `direct` 已经是受限的兼容选项；资源池实例只能走代换/网关 |
| 实例侧 | `runtimeagent/model.go`：回环模型端点、占位凭据 `og-ph-…`、`/v1/status` 的 `credential_proxy` 就绪状态；`runtimeagent/config.go` 的 `Expand` 经 `adapter/claudecode`（`ANTHROPIC_BASE_URL` + `ANTHROPIC_AUTH_TOKEN`）与 `adapter/codex`（`config.toml` 托管键 + `OPENAI_API_KEY`）生成配置，并写 T3 `providerInstances.<driver>.config.customModels` | 网关模式只需改变"端点背后是什么"与模型列表来源，适配器不重写 |
| 授权 | `authz.ModelProviderManage`（`authz/authz.go`，仅 `tenant_admin`，超级管理员按平台规则等价）；`UsageRead` 仅 `tenant_admin`；角色常量含 `auditor` | 新动作沿用同一张规则表 |
| 资源用量 | `usage_events → usage_records`（`00027_usage.sql`），`target_scope tenant/platform`（M6 R）与快照存储计量（`20261020080000_snapshot_storage_usage.sql`）；`service/usage.go`、`usage_report.go`；OpenAPI `getUsageReport`、`exportUsageReport`、`getDailyUsage`；Admin Web `features/usage/UsagePage.tsx` | 只计实例资源，不含模型请求；LLM 账本另建表，但汇总任务、保留期（30 天 / 13 个月）与报表模式可以照搬 |
| 不透明令牌 | `auth.NewOpaqueToken` / `auth.HashToken`（SHA-256，256 位随机）；`api_tokens`（个人 API Token，`ogsa_` 服务账号 Key，D-066）按哈希唯一查找 | 将来虚拟 Key 复用同一生成与哈希函数 |
| Admin Web | `admin-web/` 已存在。`routes/_app/t/$tenantSlug/config/model-providers.tsx` + `features/config/components/ProvidersPage.tsx` / `ProviderDialog.tsx`（含 `credential_mode` 选择）；租户用量页 `usage.tsx` | 新页面按同一壳层、`features/<domain>/api.ts` 模式增加 |
| t3code 平台模式 | 构建期开关 `OPENGENT_REMOTE=1`（`apps/server/vite.config.ts`、`apps/web/vite.config.ts`）；运行期 `T3CODE_OPENGENT_PLATFORM=1`（`apps/server/src/opengent/mode.ts`）；descriptor 字段 `opengentPlatform: boolean`（`packages/contracts/src/environment.ts`）；`apps/server/src/opengent/providerPolicy.ts`：Provider 安装 / 登录 / 更新 / ACP 注册表安装一律拒绝、模型选择限定为 `customModels`、Codex `setupMode=managed` 强制改为 `existing` 并指向 `/opt/opengent/bin`；`providerSettings.ts` 锁定 `providerInstances`；`providerConfigReload.ts` 的文件信号（D-045）；新增包 `packages/opengent-auth`、`opengent-i18n`、`opengent-instances`、`opengent-sdk` | §7 的大部分"禁止成员改上游"的要求已实现；剩余是模型目录投影与 managed 凭据清理 |
| 安全边界 | PRD §6.5、§11.3（R8）平台模式禁止个人订阅登录；D-074 ACP Agent 只上架能用 API Key / 网关的条目 | 不变 |

### 3.2 必须补齐的缺口

- **一类一条**：`model_providers` 仍有 `UNIQUE (tenant_id, type)`，`type` 只有 `anthropic` / `openai`；`runtimeagent.Expand` 遇到同类型第二个供应商直接报错（`duplicate model provider type`）。同一租户多个同协议连接需要同时改 Runtime 配置展开（按 T3 Provider 实例而不是按类型）。没有账户池、订阅 OAuth、路由组或模型目录。
- **调用方身份缺所有者**：`GetInstanceCredentialIdentity` 只返回 `id/tenant_id/project_id/state/tunnel_cert_serial`，`gateway.Upstream` 只带 `TenantID`；成员维度计量需要 `owner_id`（实例不能归属服务账号，D-066）。
- **正文红线与网关需求冲突**：AGENTS.md §3.6 与 D-057 第 5 条规定代换端点"请求与响应正文只流式转发，不记录、不保存、**不解析**"。按 slug 路由需要读请求的 `model`（及 `stream`）字段，Token 计量需要读响应中的 `usage`（SSE 末尾事件）。必须先追加决策并修改 AGENTS.md §3.6，明确"只在内存中提取固定白名单的协议元数据字段、不保存其余内容"，才能实施 §5.4（见 §9 阶段 0 PR 1、§11）。不做这一步时只能交付不含 Token 的请求级账本。
- **路由入口**：当前路径是 `/p/{供应商 ID}/…`，Agent 的模型名原样透传给唯一的供应商；没有 slug → 路由组 → 候选的解析。§4.3 原写"独立推理域名上的 `/v1/*`"不符合现状：实例流量走代换端点的 mTLS 端口，网关入口应是同一端口上的新前缀（建议 `/m/{protocol}/…`，§4.3）。
- **Magpie fork 尚未建立**：fork 仓库、核心迁入、配置/Secret 适配、上游同步流程均未开始；主仓库没有 `server/internal/modelgateway/`。
- **成员密钥可覆盖模型变量**：`Expand` 在模型供应商之后注入绑定的 env 密钥，注释明确"成员或项目可以用自己的 env 密钥覆盖同名变量"；`domain/secret.go` 的保留名只有 `PATH`、`HOME` 等与 `OPENGENT_` / `T3CODE_` / `OG_` 前缀，不含 `ANTHROPIC_BASE_URL`、`ANTHROPIC_AUTH_TOKEN`、`OPENAI_API_KEY`、`OPENAI_BASE_URL`。网关模式（以及资源池上的代换）必须在密钥绑定校验与 `Expand` 合并两处保护这些变量，并处理已有冲突绑定；`direct` 模式保留现有 BYOK 语义。
- **LLM 账本不存在**：没有 `llm_usage_*` 表，代换端点不产生任何持久事件（只有 `model request` 日志）。PRD §6.9 的 `llm_tokens` 指标仍标 P2。新增 `llm_usage_events → llm_usage_hourly` 作为模型看板唯一账本，不改写 `usage_records`。
- **适配器覆盖面**：只有 `claudecode` 与 `codex` 两个适配器；OpenCode、经审核的 ACP Agent（D-074）需要各自适配；Cursor CLI 不能替换地址（D-057 第 1 条），不进入网关。
- **t3code 剩余项**（2026-10-25 已完成，t3code#59）：descriptor 增加 `capabilities.opengent` 的 `modelsManaged` 与 `modelGatewayStatus`（`ready` / `pending` / `off`），保留布尔 `opengentPlatform` 与 `opengent.modelGateway`；运行中的模型列表经 og-init `sync_models` 改写设置文件后由 T3 的设置监视推送给客户端（见阶段 4 第 1 步）；Codex managed → existing 的 T3-owned ChatGPT 凭据清理由 og-init 在启动 T3 前完成（§7.1），t3code 只加了凭据文件名的固定测试。
- T3 的本地 Usage SPI 扫描本地 Provider home，`UsageRecord` 没有 OpenGent 租户/成员/实例身份，不能直接作为平台账本。
- Skill/MCP/Agent 插件的 capability 线（`capabilities` 表、`service/capability_*.go`）是另一条线。模型网关插件不能复用这些表，也不能借 `allow_member_capabilities` 绕过 Provider 管理权限。

## 4. 目标架构

```mermaid
flowchart LR
  U[成员登录 OpenGent] --> T3[T3Code 平台模式]
  T3 -->|原有 RPC| RT[T3 Runtime / 现有 Agent driver 与 CLI]
  RT -->|本地端点 + 占位凭据| RA[Runtime Agent 回环模型端点]
  RA -->|mTLS 实例证书| GW[OpenGent Model Gateway / 现有代换端点扩展]
  X[实例外调用方 P1] -->|虚拟 Key| GW
  GW --> V[统一授权 / 限流 / 路由 / 计量 Host]
  V --> M[OpenGent 自有 Provider 插件 / Magpie fork 核心]
  V --> C[CLIProxyAPI connector]
  V --> N[New API connector]
  V --> S[Sub2API connector]
  C --> CB[CLIProxyAPI 服务]
  N --> NB[New API 服务]
  S --> SB[Sub2API 服务]
  M --> P[上游 API / 企业订阅账户]
  CB & NB & SB --> P
  CP[OpenGent 控制面 / 配置与 Secret] -->|授权配置与凭据| GW
  GW --> E[LLM Usage Event Ingest]
  E --> RAW[(llm_usage_events)]
  RAW --> AGG[(llm_usage_hourly)]
  AGG --> D[租户总览/成员看板]
```

### 4.1 请求流程

1. 实例启动时，控制面经既有 `InstanceConfig` 下发"网关方式"的模型条目（只有路由组 slug 与协议，不带 Key）；Runtime Agent 把 Agent 的 Base URL 指向回环模型端点、Key 写为占位值（与现有代换相同，`runtimeagent/model.go`），并经适配器写 `customModels`。成员登录 T3 不触发任何 Key 签发。
2. Agent 发出的请求由 Runtime Agent 校验占位值后，以实例证书经 mTLS 交给 Gateway。Gateway 沿用 `CredentialService` 的两段查询：平台作用域只按证书中的实例 ID 定位 `tenant_id/project_id/owner_id/state/tunnel_cert_serial`，校验当前证书序列号与运行状态后，进入该租户的 RLS 作用域解析可用模型与路由；客户端不能通过请求头或正文指定这些身份。实例之外的调用方（P1）用 §5.3 的虚拟 Key，鉴权两段相同。
3. 成员选择模型或路由组。Gateway 只在内存中读取请求体的 `model`（与 `stream`）字段以解析 slug（前提是 §11 的正文元数据决策获批），不保存正文。
4. Resolver 选择自有 Provider 或外部连接与模型。自有插件使用受授权的上游 Secret，通过改造后的协议/账户适配器调用供应商；外部 connector 则换成外部推理凭据，由外部服务处理内部账户池与订阅刷新。调用方凭据（占位值、虚拟 Key）与实例证书都不向供应商或外部服务透传；沿用 `CredentialProxy` 剥离 `Authorization`、`X-Api-Key`、`Api-Key`、`Proxy-Authorization` 与 `X-Forwarded-*` 的做法。
5. 发起外部调用前，Gateway 持久化 request/attempt 标识、授权归属与 `dispatching` 状态；请求结束后追加用量和终态。崩溃恢复时将无法确认结果的尝试置为 `unknown`，依可关联证据对账，不自动重放。这里只记录元数据、Token、价格和状态，不记录 prompt、completion、工具参数、文件或会话正文。
6. 租户管理员在 Admin Web 管理 Provider、订阅账户、路由组、插件和用量；项目管理员只能使用被发布到项目的路由组，成员只能使用其实例所在项目已绑定的路由组模型（实例外调用方以虚拟 Key 的范围为准）。

### 4.2 两种 Provider 交付模式

| 模式 | 上游凭据位置 | T3 看到的配置 | 用途 |
| --- | --- | --- | --- |
| `gateway`（新增） | 自有 Provider 的上游凭据保存在 OpenGent Secret；外部服务的连接凭据保存在 Secret，其上游凭据留在外部服务 | 回环模型端点 + 占位凭据（实例内）；虚拟 Key（实例外，P1） | 自有及外部插件统一使用，满足成员免上游 Key，增加路由与 Token 计量 |
| `substitute`（已有，D-057） | `model_providers` 引用的租户 Secret，只在 Gateway 内存中解密 | 回环模型端点 + 占位凭据 | 现有默认方式；单供应商、无路由与 Token 计量；网关上线后保留为"单连接直通"，不强制迁移 |
| `direct`（已有，兼容） | `model_providers` 引用的租户 Secret，在实例启动配置时注入 | Provider URL + 实际 Key | 只在租户策略 `allow_direct_model_keys`、目标可做用户隔离且实例不在资源池时生效（`domain.ModelProviderDelivery`、`InstanceConfig`）；Admin Web 已明示风险 |

新建的订阅和第三方 Provider 只能使用 `gateway`。`direct` 不得加入跨成员共享的路由组，也不得把真实 Key 复制给成员可读的客户端设置。`substitute` 与 `gateway` 共用同一个实例侧端点与代换监听器，区别只在路径前缀与平台侧解析。

### 4.3 配置权威与网络边界

- OpenGent 是租户/项目/成员身份、虚拟 Key、发布模型、路由和成员账本的权威。自有 Provider 的供应商配置、账户、Secret 和 OAuth 状态也由 OpenGent 管理；Magpie 派生内核使用授权快照，只维护健康、熔断和缓存等执行期派生状态，不另设本地配置或账户数据库。
- 三个外部服务仍拥有各自上游账户、订阅刷新和内部调度状态。其 user/group/channel/token ID 是显式映射的外部引用，不能推导 OpenGent 权限。OpenGent 可通过受授权管理 API 调和外部托管项，但不直接写其数据库。
- 同一租户可建立多个自有 Provider 配置及多个同类外部连接。自有 Provider 选择供应商/上游 Secret；外部连接分别配置推理地址/凭据和可选管理地址/凭据。管理 Key 不用于推理，任何上游或外部 Key 都不下发给成员。
- 自有内核需要验证配置、账户池、缓存和刷新任务的租户隔离，不能沿用单机全局状态；在共享执行隔离完成前使用租户专用 worker。外部服务缺少可验证的账户/分组硬隔离时使用租户专用实例。P0 共享外部服务只允许推理接入，须先验证专用用户/Token 的模型、分组和额度范围；账户/路由管理仅在租户专用外部实例开放。尤其 New API/Sub2API 的全局管理和全用户日志权限，不因推理隔离通过就开启。
- OpenGent 控制 API 保持 `/api/v1`。实例的模型流量走现有代换监听器（mTLS，端口 8446）：`/p/{供应商 ID}/…` 保持为 `substitute` 路径，网关路径新增前缀（建议 `/m/{protocol}/…`，`protocol` 为 `openai_chat`、`openai_responses`、`anthropic_messages`），由 Runtime Agent 的回环端点按同样前缀转发。实例外调用方（P1）的推理入口另行开放（独立主机名或端口，Bearer 虚拟 Key），不与实例 Gateway / Tunnel 路由及 T3 的 Runtime `/v1/config` 等入口混用。
- 自有内核到供应商、connector 到外部服务、外部服务到供应商各有出站和区域策略。现有实例 `opengent-egress` 不自动覆盖这些边界；地址校验、DNS/重定向复核、云元数据拒绝和审批后的私网目标分别执行。
- 自有 Gateway 随 OpenGent 构建、部署与升级，持久状态复用平台 PostgreSQL/Secret，不能依赖原版 Magpie 本机目录。三个外部服务所需数据库、Redis、备份与升级由服务运维方维护；仅选择对应插件时成为部署依赖，不改变 OpenGent 核心仅 PostgreSQL 必需的约定。

### 4.4 统一路由与外部内部调度

OpenGent 路由组的候选是 `(provider_id, model_or_route, protocol)`，`provider_id` 可以指自有 Provider 或外部连接。自有 Provider 的账户与路由使用 OpenGent 配置，由 Magpie 派生调度逻辑执行；外部服务自己的 group/channel/account pool 留在外部解析。成员只看到稳定模型 slug，发布配置记录 slug 到 OpenGent 路由组及版本的映射，不能直接指定未授权账户或外部分组。

OpenGent Host 统一负责授权、路由发布、尝试预算和记账，复用 Magpie 算法时不再保留一套平行的 Magpie 路由配置/重试循环。自有 Provider 的账户尝试由同一预算约束；三个外部服务有自己的内部调度，每个连接记录内层上限并与外层共享超时/尝试预算，不可控制的部分须在契约测试中定界。响应已开始、请求取消、执行结果未知或含有状态 continuation 时不透明重放；quota/rate/transient 只在确认可安全重试时触发切换，认证失败停用故障凭据而非反复重试。

Responses 的 continuation ID、缓存会话等可能绑定后端甚至账户；需要粘滞到原连接和不可变的路由 `revision_id`，账户粘滞由后端保障。绑定保存在服务端，按租户/项目/成员/实例隔离，不接受客户端自行指定其他连接或版本。后端不能保证时，不发布该有状态能力，也不跨后端恢复；无状态请求才可按既定策略切换。旧版本只能恢复路由选择，不能恢复已经撤销的权限，具体发布和保留规则见 §5.2。

## 5. 领域与数据设计

表名为建议名，最终以迁移 SQL 和 OpenAPI 为准。

> 2026-10-21 实施（阶段 1 第 2–3 步，迁移 `20261021180000_model_gateway.sql`）：已建 `model_gateway_providers`（`mgw_`）、`model_gateway_accounts`（`mga_`）、`model_catalog_entries`（`mce_`）、`model_route_groups`（`mrg_`）、`model_route_members`（`mrm_`）、`model_route_revisions`（`mrr_`），均 ENABLE + FORCE RLS，子表以 `(tenant_id, …)` 复合外键引用父表；发布版本撤销应用角色的 UPDATE。与本节的差异：
> - 插件目录 `model_gateway_plugins` / `tenant_model_gateway_plugins` 与签名验证未建，连接表以 `plugin_key`（CHECK：`opengent`、`cliproxyapi`、`new-api`、`sub2api`）代替 `plugin_id`，引入插件目录时按 `plugin_key` 关联；`plugin_version` 先为空。
> - Secret 用途落为 `secrets.purpose`（`general` / `upstream_credential` / `backend_inference` / `backend_management`，非 `general` 只能是租户级 `api_key`），由模型网关接口自动创建与删除；`/secrets`、模型供应商 `secret_id`、实例绑定与 Skill / MCP / 插件都不能看到或引用。
> - 路由组的项目绑定先用 `allowed_project_ids`（空为全部项目），`model_route_bindings` 的成员级绑定推迟；成员的 `constraints` 列已建、接口暂不暴露；`price_snapshot` 在阶段 3 经目录接口的 `price` 字段维护（2026-10-22）。
> - 草稿版本号 `draft_version` 每次修改与发布时递增，发布与修改按 `expected_version` 校验（409）；发布校验成员的连接存在且启用、项目范围覆盖路由组、目录条目启用且支持协议（`INVALID_STATE`）。被草稿或当前发布版本引用的连接 / 目录条目不能删除，连接不能修改上游 / 推理地址与外部范围（需新建连接）；已发布的路由组要先停用再删除。
> - 账户本阶段只开放自有供应商的 `api_key`；OAuth / 设备码（第 4 步）与外部账户投影（阶段 2）沿用同一张表。
> - 第 2 步中 `runtimeagent.Expand` 按 T3 Provider 实例展开、`domain/secret.go` 绑定校验与 `Expand` 合并的模型变量保护不属于数据模型，留给后续 PR。所有租户表带 `tenant_id`、时间列、索引和 FORCE RLS；所有写操作和凭据使用写入审计。

表中出现的 `mgp_`、`mgw_`、`mga_`、`mrg_`、`mrr_`、`mvk_` 等新 ID 前缀必须先登记到 `server/internal/pkg/ids`（2026-10-20 核对：均未登记，且与已有前缀不冲突；现有模型供应商为 `mdp_`、MCP Server 为 `mcp_`），再同步 OpenAPI schema、SDK 生成代码和迁移；不得只在文档中发明前缀。迁移文件按 goose 时间戳命名（`YYYYMMDDHHMMSS_描述.sql`），与 RLS 策略同一迁移创建。

### 5.1 Provider、账户和模型目录

现有 `model_providers`（`substitute` / `direct`，一类一条）保持为兼容 Provider，不改表结构、不并入新表。Gateway 路径的 `model_gateway_providers` 统一表示租户的自有供应商配置或外部服务连接，不表示 T3 Agent driver。`provider_kind` 从已选插件确定，创建后不可原地切换，按类型校验必填和禁止字段：

| 实体 | 关键字段 | 规则 |
| --- | --- | --- |
| `model_gateway_plugins` | `id (mgp_)`、`plugin_key`、`plugin_kind`、`name`、`version`、`contract_version`、`package_ref`、`sha256`、`signature`、`capabilities`、`status` | `native/external_connector`；`opengent` 是内置一方条目；发布制品验证并审计，租户启用状态单独按租户保存 |
| `tenant_model_gateway_plugins` | `tenant_id`、`plugin_id`、`enabled`、`enabled_extensions`、`enabled_by`、`created_at`、`updated_at` | `(tenant_id, plugin_id)` 唯一并启用 FORCE RLS；扩展只能选该插件制品已审核条目，启停均审计 |
| `model_gateway_providers` | `id (mgw_)`、`tenant_id`、`plugin_id`、`plugin_version`、`provider_kind`、`name`、`upstream_provider`、`backend_version`、`inference_base_url`、`inference_secret_id`、`management_base_url`、`management_secret_id`、`external_scope_ref`、`status`、`allowed_project_ids` | 自有类型使用供应商配置与受策略限制的可选上游地址，凭据在账户 Secret 引用中；外部类型使用后端地址/连接 Secret，管理通道可空；字段组合加 CHECK/领域校验，不能交叉借用管理权限 |
| `model_gateway_accounts` | `id (mga_)`、`tenant_id`、`provider_id`、`secret_id`（自有）、`external_account_ref`（外部）、`account_label`、`auth_kind`、`status`、`observed_at`、`quota_snapshot`、`max_concurrency`、`max_rpm` | 两个调度限额可空：为空时用 Gateway 配置 `model_gateway.account_max_concurrency` / `account_max_rpm`，0 为不限（取值 0–1000 / 0–10000）；自有账户引用 OpenGent Secret，OAuth 状态由控制面服务编排；外部账户只是投影，刷新令牌不导入；无发现能力时不伪造账号明细 |
| `model_catalog_entries` | `id`、`tenant_id`、`provider_id`、`backend_model`、`backend_route_ref`、`model_slug`、`display_name`、`protocols`、`context_tokens`、`price_snapshot`、`enabled` | 发现结果须与连接凭据范围取交集并经管理员发布；价格按请求时快照 |

账户的 `auth_kind` 可为 `api_key`、`oauth_subscription`、`device_code`、`service_token`，与外部连接使用的推理/管理凭据分开。Secret 复用现有加密能力，区分 `upstream_credential`、`backend_inference`、`backend_management` 用途，这些 Secret 均不能被实例配置或成员密钥绑定接口选中。外部标识只在 `tenant_id + provider_id` 下解释，不能用邮箱或 token 跨租户关联。

禁用租户插件后，Resolver 必须停止为新请求选择其 Provider，依赖该插件的模型/路由候选不再可用或可发布；有其他健康候选的路由仍可按授权策略选择。配置、账户和历史用量保留，重新启用后重新验证能力与凭据再恢复。已在途请求按取消能力受控处理；启停状态与凭据一样每次请求查库校验（D-059）；如为性能引入目录缓存，须有明确的最大延迟并在状态过旧时 fail closed。native 与外部插件使用相同语义。

### 5.2 路由组

| 实体 | 关键字段 | 规则 |
| --- | --- | --- |
| `model_route_groups` | `id (mrg_)`、`tenant_id`、`name`、`model_slug`、`description`、`strategy`、`status`、`published_at`、`published_revision_id` | `draft/published/disabled`；`strategy` 为 `order` 或 `weighted`（阶段 1）；发布指针引用本组已生成的不可变版本；名称/模型 slug 在租户内唯一 |
| `model_route_members` | `id`、`tenant_id`、`route_group_id`、`provider_id`、`backend_model`、`backend_route_ref`、`protocol`、`priority`、`weight`、`constraints` | 可编辑草稿；只引用同租户、启用且项目可见的连接；执行中不直接读取草稿；`weight` 为 1–100，`weighted` 策略按它分配请求 |
| `model_route_revisions` | `id (mrr_)`、`tenant_id`、`route_group_id`、`revision_no`、`strategy_snapshot`、`members_snapshot`、`published_at` | 发布时生成完整策略/成员快照；其他实体的 `revision_id` 引用本表主键 `id`；`(tenant_id, route_group_id, revision_no)` 唯一；内容不可原地修改，外部分组引用仍受当前权限限制 |
| `model_route_bindings` | `tenant_id`、`route_group_id`、`project_id`、`member_id`、`enabled` | 空项目集合表示租户范围；成员绑定不得超出项目成员关系 |

P0 策略：`order` 按 priority，按 §4.4 执行受限 failover。P1 再增加 `smart`、`rotate`、`usage`、`pace`，要求相应计量可用；未知额度不作零值参与排序。一次业务请求对应一个 `request_id`，每次后端尝试对应独立 `attempt_id`；请求、尝试和 continuation 绑定均记录实际采用的 `revision_id`。

发布采用写时复制：校验草稿与当前授权后，在同一事务内插入完整 revision 快照并切换 `published_revision_id`；并发发布用预期版本校验，冲突返回 `409`。新请求读取当前发布指针，已经开始的请求/尝试和 continuation 继续读取所绑定的快照，不随草稿修改或后续发布改变。修改外部连接身份、端点或后端路由目标时，必须保留旧目标或明确终止受影响的 continuation，不能用原 Provider ID 静默指向另一个后端。

每次继续请求仍校验当前 Key、成员/项目关系、实例归属、路由绑定、插件/Provider/账户状态；撤销或停用优先于旧快照，失败时不切换到新版重放。旧 revision 至少保留到所有关联在途请求结束且 continuation/会话绑定失效；绑定 TTL 与后端有效期共同限定，失效后显式要求新建请求，不能自动回退最新版本。原始用量事件的保留窗口内继续保留其引用的 revision，避免无法解释历史路由；快照不包含凭据和会话正文。

> 2026-10-25 实施（有状态 continuation，D-085，迁移 `20261025050000_model_continuation_bindings.sql`，运行时语义见 `docs/runtime/arch-model-gateway.md`“有状态 continuation”）：只有 OpenAI Responses 有服务端状态（`previous_response_id`）；Anthropic / Chat 每次带完整上下文，按无状态请求处理。被上游保存（`store` 缺省或 `true`）且同协议直通的回复登记 `model_continuation_bindings`（`mcb_`，FORCE RLS，应用角色无 UPDATE）：调用方（租户 / 项目 / 成员 / 实例或虚拟 Key）、响应 ID 的哈希（不存原文）、路由组、`revision_id`、成员在快照中的序号、连接与账户、`expires_at`（`model_gateway.continuation_ttl`，默认 7 天，1h–720h）；流式回复在终止事件写给客户端之前登记。继续请求按调用方查找绑定（查不到 / 过期 / 其他调用方一律 `400 CONTINUATION_EXPIRED`），读取绑定版本中的该成员并按当前状态校验（不满足 `403 CONTINUATION_REVOKED`），只调用绑定的连接与账户一次，不切换、不重试、不回退。尝试记录带 `continuation` 与绑定的 `revision_id`。被绑定引用的版本不能单独删除（外键；目前也没有版本清理任务，账本引用的版本同样保留）；删除路由组时级联删除绑定。过期绑定由用量清理任务删除。与本节的出入：
> - 绑定没有单独的 `request_id` 列：请求与尝试的 `revision_id` 已记录在 `llm_usage_events` / `llm_attempts`。
> - 连接改指向另一个后端时选择“明确终止受影响的 continuation”（同一事务删除绑定，审计 `continuations_terminated`），而不是保留旧目标。
> - 成员需要协议转换的路由不登记绑定，即该路由组的有状态能力不可用（继续得到 `CONTINUATION_EXPIRED`），不跨协议恢复；`conversation` 对象返回 `400 CONTINUATION_UNSUPPORTED`。
> - 账本中 Responses 回复的 `backend_request_id` 只保存哈希（被保存的回复的 ID 可从上游账户读回内容）。
> - 外部连接：2026-10-25 真实上游实测三个后端都不能保证账户粘滞（CLIProxyAPI v8.0.36 把 Responses 转成 Chat、丢弃 `store` / `previous_response_id`；New API rc.44 透传字段但按请求选渠道，默认渠道亲和只按 `prompt_cache_key`、1 小时、进程内存，绑定渠道停用后改发；Sub2API 0.2.16 透传字段并按响应 ID 粘在账户上 1 小时，账户不可调度时改发），按 §4.4 不发布该有状态能力：插件 manifest 的能力 `responses.continuation`（自有内核声明，三个 connector 不声明，兼容性记录 `responses_continuation_unsupported`）决定是否登记绑定；经外部连接的回复不登记（继续得到 `CONTINUATION_EXPIRED`），此前登记的外部绑定继续时 `400 CONTINUATION_UNSUPPORTED`、不发往后端。2026-10-25 产品负责人确认第 195 项后实施为管理员开关：New API / Sub2API 连接的 `single_upstream_account`（默认关，租户管理员，写审计）确认后，该连接的回复与自有连接一样登记绑定、按同样的规则继续；撤销后不再登记，已有绑定继续时 `CONTINUATION_UNSUPPORTED`。同日第 191 项：续接请求的模型名与绑定的路由组不同时默认 `INVALID_ARGUMENT`，租户策略 `continuation_model_mismatch=ignore` 时按绑定继续。

### 5.3 调用方身份：实例证书与虚拟 Key

> 2026-10-20 核对后调整（待 §11 确认）：实例内的调用方身份直接使用现有实例证书。`CredentialService.ResolveCredential` 已按证书中的实例 ID 定位（平台作用域、固定等值查询）、校验当前证书序列号 `agent_instances.tunnel_cert_serial` 与运行状态，再进入租户作用域，结构与下文的"定位 → 租户校验"两段相同；证书在实例停止、取代或删除后立即失效，比实例内持有的虚拟 Key 更难外泄（私钥不离开 Runtime Agent 的证书目录，Agent 进程只看到回环占位值）。网关阶段只需把 `owner_id` 加入定位结果，并在租户作用域内重新校验项目成员关系与路由绑定。
>
> 因此下表的 `model_virtual_keys` 推迟到 P1，只服务实例之外的调用方（桌面端本地模式接入平台模型、服务账号脚本等）；`instance_id` 对这些 Key 可空。下文的令牌格式与鉴权两段规则在实现 P1 时适用。
>
> 2026-10-24 实施（P1）：表、令牌格式与两段鉴权按本节实现，语义合并到 `docs/runtime/arch-model-gateway.md`“虚拟 Key”。与本节的差异：入口是 Gateway HTTP 监听上 `model_gateway.public_url` 的主机（独立主机名，只有 `/m/{protocol}/…`），不另开端口；Key 由成员（或服务账号）在自己所在的项目中签发，`instance_id` 可选绑定本人实例（实例删除后失效），不要求“实例绑定”；默认 30 天、上限由租户策略 `model_virtual_key_max_ttl_days`（默认 90）决定；租户策略 `allow_model_virtual_keys` 默认关闭（`用户待确认下.md`）。第一段定位不写审计记录（每次请求一条审计过多），拒绝写入 `model_virtual_key_events`（`deny` + 原因，节流），成功请求由账本（`caller_kind = virtual_key`、`virtual_key_id`）记录；未知 Key 无法归属租户，只记 Debug 日志。不缓存定位与校验结果，撤销没有延迟窗口。安全评审后（同日）补充：`/m/` 两个入口都只开放推理端点（允许列表，`用户待确认下.md`）；入口鉴权前按客户端 IP 限流与限制鉴权失败次数，未知 ID 负缓存 30 秒（只缓存不存在）；定位事务只读；服务账号停用、移出项目、收窄 scope 时吊销其 Key；签发以 `FOR SHARE` 锁定签发方，与吊销串行。


| 实体 | 关键字段 | 规则 |
| --- | --- | --- |
| `model_virtual_keys` | `id (mvk_)`、`tenant_id`、`user_id`、`project_id`、`instance_id`、`route_group_ids`、`model_patterns`、`secret_hash`、`expires_at`、`revoked_at`、`last_used_at` | ID 是非秘密定位值，凭据只存完整令牌的哈希；默认短期、实例绑定、可轮换；成员停用、移项、实例删除时撤销 |
| `model_virtual_key_events` | `tenant_id`、`virtual_key_id`、`action`、`actor_id`、`reason`、`created_at` | 签发、轮换、撤销、拒绝和越权尝试全部审计 |

实例外推理入口只接受带虚拟 Key 的模型请求。Key claims 不由客户端自定义，租户/项目/成员从服务端会话和数据库解析。不能用单个租户共享 Key 代替成员 Key，否则无法做成员用量、撤销和越权审计。

虚拟 Key 使用 `ogvk.<key_id>.<random_secret>` 形式：`key_id` 是带 `mvk_` 前缀的完整 `model_virtual_keys.id`，只用于定位；`random_secret` 由密码学安全随机源生成，至少 256 bit，以无填充 base64url 编码。数据库复用 `auth.HashToken` 保存完整令牌的哈希，令牌原文只在签发时显示一次。可解析 ID 不代表已经认证，也不携带可由客户端声明的 tenant/user 等身份。

首次鉴权固定为以下两段，`model_virtual_keys` 始终保留 FORCE RLS：

1. Gateway 校验格式与长度后，通过专用定位方法进入一次短事务 `store.WithScope(..., Scope{Platform: true}, ...)`。固定参数化查询只按 `key_id` 等值读取 `id/tenant_id`，无列表、模糊查询或可选过滤，不读取 hash、权限、Secret 或其他租户资源；记录不含令牌/哈希的系统审计，结果仅在鉴权组件内部使用。此事务返回后平台作用域即结束，connector 不能调用该方法。
2. 以定位到的租户进入新的 `store.WithTenant` 事务，按 `tenant_id + key_id` 重读记录，调用 `auth.HashToken` 计算完整令牌哈希，并实现固定长度的恒定时间比较，再检查过期/撤销、租户与成员状态、项目成员关系、实例 owner、允许模型/路由及当前插件/Provider 状态。只有全部通过才建立认证后的请求上下文；后续路由、Secret 获取和计量只使用该租户作用域，不能沿用平台作用域。定位与校验间发生撤销/删除，也必须由第二次读取拒绝。

模型协议入口不使用 `X-OpenGent-Tenant`、正文中的身份或客户端传入的 `revision_id` 作为鉴权依据；入站的 OpenGent 保留身份头在边界剥离。协议正常的 `user/metadata` 等字段不赋予平台权限，也不为提取身份而扫描或改写提示词/工具参数。未知 Key、错误 secret、过期/撤销统一返回认证失败，不透露 Key 或租户是否存在；认证后的资源越权遵循 §5.5。缓存只能优化定位与校验，不能把定位命中当成认证成功，且遵循 §7 的撤销最大延迟与 fail-closed 规则。

### 5.4 LLM 用量与成本

| 实体 | 关键字段 | 保留与幂等 |
| --- | --- | --- |
| `llm_usage_events` | `event_id`、`event_kind`、`request_id`、`attempt_id`、`tenant_id`、`project_id`、`user_id`、`instance_id`、`virtual_key_id`、`route_id`、`route_group_id`、`revision_id`、`provider_id`、`backend_request_id`、`account_id`（可空）、`requested_model`、`served_model`（可空）、输入/输出/缓存 Token、`usage_status`、`status`、`error_class`、`latency_ms`、`price_snapshot`、`cost_amount`、`cost_currency`、`cost_basis`、`cost_status`、`cost_source`、`occurred_at` | append-only；终态/尝试用量/更正按下述唯一键去重；原始事件 30 天 |
| `llm_usage_hourly` | 按租户/成员/项目/实例/Provider/模型/路由组/币种、`cost_basis/cost_source/cost_status` 与 `period_start` 汇总费用；请求、尝试和 Token 单独计数，不随多种费用口径重复 | 不按 request/attempt ID 分组；小时汇总 13 个月；索引按看板查询维度建立 |

与现有资源计量对齐（2026-10-20 核对）：`user_id` 取实例 `owner_id`（实例不能归属服务账号，D-066），`virtual_key_id` 对实例流量为空；增加 `caller_kind`（`instance` / `virtual_key`）与 `target_scope`（`tenant` / `platform`，与 `usage_records.target_scope` 同义，资源池实例为 `platform`）；汇总任务、保留期清理与报表接口按 `service/usage.go`、`usage_report.go` 的模式实现（River 定时任务、`(tenant_id, …, period_start)` 唯一键幂等覆盖）。`substitute` 路径同样写入请求级事件（`provider_id` 指向 `model_providers.id`，无路由组），使现有代换流量从阶段 0 起就有成员维度的请求数、失败数与延迟。

`cost_status` 为 `priced`、`unpriced`、`quota`、`estimated`。订阅窗口仅有配额时不填美元成本；后端明确提供货币计价或管理员设置内部价格时，分别标明“后端计价”或“内部估算”，均不冒充供应商账单。价格记录供应商、模型、输入/输出/缓存费率、来源和版本；看板使用事件中的快照，不追溯修改历史价格。

OpenGent 在入口就固定成员归属，不要求为每名成员再建上游或外部用户/Key。自有内核的 usage hook 直接输出 Gateway 事件，不再记一份 Magpie JSONL；供应商和三个外部平台的 usage/log API 是**对账来源**，不能与 Gateway 事件相加。业务请求数按 `request_id` 去重，尝试数单独统计，已发生的失败尝试费用仍需计入；外部隐藏的内部尝试不可伪造明细。

调用前的持久执行记录保存 request/attempt、租户归属、路由版本和执行状态，不携带正文；其唯一键分别为 `(tenant_id, request_id)` 与 `(tenant_id, request_id, attempt_id)`。用量事件与执行状态终结应原子提交；崩溃后允许留下 `unknown` 待对账，不能仅因无终态事件就判为未消费。

事件区分请求终态、尝试用量和对账更正：终态只增加一次业务请求数/最终失败数，归属最终连接（无候选时归属“未路由”）；尝试事件只增加尝试数、Token 和费用。跨后端失败切换不能让各连接的业务请求数累加后大于租户总数；更正事件也不得增加请求/尝试次数。

费用同时保留后端原始单位/金额和转换规则版本：quota 点数、倍率、订阅窗口、余额变化都不能直接当成货币金额。`backend_reported`、`catalog_estimate`、`internal_rate` 分开显示，跨币种不直接求和，金额使用定点数。流断开或缺少 usage 时记录 `unknown/partial`，不能填 0；缺少真实模型、账号或关联请求 ID 时保持空值。

对账只能通过已验证的 request ID 或专用 Token/时间范围映射归属；无法逐请求关联的后台日志仅作连接级差异报告，不能按比例分摊给成员。后补金额使用有来源引用的追加更正事件，聚合按幂等键应用差额，保留历史快照。

原始计量补充 `raw_amount`、`raw_unit`、`conversion_rule_version`；Sub2API 的标准价/扣除价/账号成本作为不同 `cost_basis` 保留，不能相加为成员花费。看板每次聚合必须选定费用口径；未选定时分列显示，不产生混合“总花费”。更正事件补充 `source`、`source_event_ref`、`source_revision`、`corrects_event_id`、`effective_period_start`、原始归属维度、`token_delta` 和费用调整项；同一口径按差额更正，跨口径则在一个事务中冲销旧估算并记入新金额，Token 不重复计入。调整归属原始消费小时，接收时间另记。

唯一性分别约束：请求终态 `(tenant_id, request_id)`；尝试用量 `(tenant_id, request_id, attempt_id)`；对账更正 `(tenant_id, provider_id, source, source_event_ref, source_revision)`。若后端不能提供稳定事件引用/版本，保留差异报告，不自动更正。去重检查、更正基准校验和汇总增量在同一事务提交，乱序/重复更正不得重复应用。

P0 自动更正只覆盖仍保有原始关联与去重记录的 30 天窗口；清理前先处理未完成对账。窗口外只报告差异，不无依据改写成员汇总；更长结算窗口需要先延长关联记录保留期。

### 5.5 RLS 与权限

> 2026-10-22 实施（阶段 3，§11 第 5、7 项按推荐默认值）：`ModelUsageRead` 授予租户管理员与审计员（全租户聚合）；新增 `ModelUsageCostRead`（只有租户管理员，超级管理员按租户管理员）与项目级 `ProjectReadModelUsage`（项目管理员，只看所管理项目的聚合、无费用）；其他成员只经 `GET /me/llm-usage` 看自己的请求、Token 与失败数（无费用）。可见范围表见 `docs/runtime/spec-usage-metering.md`“LLM 用量报表”。
>
> 2026-10-23 调整：`ModelUsageRead` 的可见范围保持不变，但费用、请求模型与服务模型对各角色在其范围内均返回；`cost_visible` 保留兼容旧客户端且恒为 `true`，`ModelUsageCostRead` 删除。LLM 报表与资源报表均使用 `page_size` / `page_token` / `next_page_token` 游标分页，合计按全量筛选范围计算，CSV 全量导出，模型分组 CSV 包含 `requested_model` / `served_model`。可见范围表见 `docs/runtime/spec-usage-metering.md`“LLM 用量报表”。

- `tenant_admin`：管理本租户所有 Provider、订阅账户、路由组、启用的插件和全租户 LLM 看板。
- `super_admin`：管理平台插件目录、跨租户聚合和租户视图；跨租户读写必须使用显式 platform scope 并审计。
- `project_admin`：为本项目选择已发布路由组、查看项目范围用量；不能添加 Provider 账户或读取租户账本外数据。
- `project_member`：只能经自己的实例使用项目已绑定的路由组（P1 起另有自己的虚拟 Key）；只能查看自己的用量（是否展示由产品页确认）。
- `auditor`：按已有审计权限读租户用量，不得管理凭据。

现状（`authz/authz.go`）：`ModelProviderManage` 与 `UsageRead` 都只授予 `tenant_admin`；没有项目级用量动作，`auditor` 只有读租户、成员列表、审计等少数动作。新增 `ModelGatewayManage`、`RouteGroupManage`、`ModelUsageRead`（租户级）与项目级 `ModelUsageRead` 时写进同一张规则表并补表驱动测试；项目管理员、成员与审计员能看到多少，以 §11 的确认为准，未确认前只开放 `tenant_admin`。

所有跨租户、未加入项目或未绑定路由组的资源均返回 `404`；同租户角色不足返回 `403`。Provider 账户状态、OAuth callback、Key 轮换、路由发布和用量导出都写审计。

## 6. 自有内核改造与插件契约

### 6.1 OpenGent 插件 manifest

```json
{
  "plugin_key": "cliproxyapi",
  "version": "1.0.0",
  "plugin_kind": "external_connector",
  "contract_version": "og-model-gateway-plugin-v1",
  "sha256": "sha256:…",
  "connection_mode": "external_service",
  "capabilities": ["inference", "models", "health"],
  "optional_capabilities": ["accounts.read", "oauth", "usage.read"],
  "credential_purposes": ["backend_inference", "backend_management"],
  "supported_protocols": ["openai_chat", "openai_responses", "anthropic_messages"],
  "backend_compatibility_ref": "compatibility/cliproxyapi.json"
}
```

上例是三个外部 connector 的待实现契约。自有条目使用 `plugin_key=opengent`、`plugin_kind=native`、`connection_mode=bundled`、`credential_purposes=[upstream_credential]`，并记录 Magpie 上游 SHA、派生版本和 OpenGent 构建摘要；它随平台编译注册，不下载原版 Magpie，也不加载任意 Go `.so`。manifest 中的稳定 key 用于注册查找，API/数据库的 `plugin_id` 引用 `mgp_` 资源 ID。两类都可按租户启用并审计，但 native 不要求管理员提供外部网关地址/管理 Key。

有效能力 = 插件声明 ∩ 已验证版本能力 ∩ 当前租户配置权限；缺失能力明确为 `unsupported`，不以空列表/0 余额伪装成功。自有声明按派生版本重新验收，不能沿用上游 README 自动宣布兼容。外部 connector 的管理能力另外受管理级别限制，见 §6.1.1。

| 契约 | 最小要求 | 可选扩展 |
| --- | --- | --- |
| 数据通道 | `ValidateConnection`、`Health`、`Call`（流式/取消/期限）、统一错误和 usage 元数据 | WebSocket、其他协议，按 cell 验证 |
| 模型目录 | 提供可授权的模型/协议目录 | `DiscoverModels` 自动发现；否则使用管理员验证过的固定目录 |
| 管理通道 | 自有账户/路由由 OpenGent service 管理；外部推理与管理凭据分离，资源引用先校验租户绑定 | 外部能力：`ListAccounts`、`StartAuth/CompleteAuth`、`ConfigureAccount`、`ListRoutes`、`ConfigureRoute`、`IssueBackendToken/RevokeBackendToken` |
| 计量通道 | 从推理响应归一 Token/状态，未知值显式保留 | `ReadUsage`、`ReadQuota`、`ReadPricing`，带来源、单位、时间和完整性 |

自有订阅由 OpenGent 复用并改造 Magpie 认证适配器，通过 Secret 服务维护唯一的刷新状态机；外部订阅仍由外部平台刷新，仅在远端有受支持接口时暴露 `RefreshCredential`。不直接写外部数据库。插件核心不直接查询 OpenGent PostgreSQL，持久数据只经 Host 的领域服务处理；不得读取其他租户 Secret 或发起未声明出站连接。


#### 6.1.1 外部管理通道：管理级别与能力词表（2026-10-25 方案）

依据固定版本 CLIProxyAPI v8.0.36、New API v1.0.0-rc.44、Sub2API 0.2.16 的源码。此前三个 connector 只用推理 API 与 `GET /v1/models`，连接上保存的管理凭据（`backend_management`、`management_base_url`、`external_scope_ref`）从未使用。产品决定 D1–D9 记在 `用户待确认下.md` 第 158–166 项，按推荐默认值推进。

**管理级别。** 每项管理能力在每个后端上都有固定的级别，连接只能用到它具备的级别：

| 级别 | 凭据 | 适用条件 |
| --- | --- | --- |
| `inference` | 连接已有的推理凭据，只调用后端的"自身"端点（只能看到该推理 Key / 令牌自己的数据） | 共享后端也可用 |
| `self` | 后端只授予一个后端用户的凭据（目前只有 New API 普通用户的 PAT） | 每个 OpenGent 连接对应一个后端用户 |
| `dedicated` | 后端的全局管理凭据（CLIProxyAPI 管理密钥、Sub2API Admin API Key、New API 管理员 scope） | 后端只服务本租户（§4.3、§11 第 8 项）；见下文"隔离" |

有效能力 = manifest 声明 ∩ 锁定版本已验证 ∩ 租户启用 ∩ 连接的管理级别（`management_scope`）∩ 最近一次级别探测通过；`inference` 级别只需要推理凭据，总是具备。

**能力词表**（manifest 中三个 connector 统一使用这些名称，替代此前各自的 `channels.read`、`api_keys.write`、`cost.read` 等）：

| 能力 | 含义 | CLIProxyAPI | New API | Sub2API |
| --- | --- | --- | --- | --- |
| `quota.read` | 额度 / 余额 / 订阅窗口 | dedicated（凭据的 quota） | inference（`/api/usage/token/`）；self（`/api/user/self`） | inference（`/v1/usage`） |
| `usage.read` | 后端上报的用量聚合 | dedicated（只有按凭据的请求数） | self（`/api/log/self`、`/api/data/self`） | inference（`/v1/usage`） |
| `usage.reconcile` | 按请求对账 | 不支持 | self（`/api/log/self` 按 `request_id`） | dedicated（`/api/v1/admin/usage`） |
| `pricing.read` | 价格 / 倍率 | 不支持 | self（`/api/pricing`） | inference（`/v1/sub2api/billing`） |
| `accounts.read` | 后端的上游账户 / 渠道 | dedicated（`/credentials`） | dedicated（`channel:read`） | dedicated（`/api/v1/admin/accounts`） |
| `routes.read` | 分组 / 路由 | 不支持 | self（`/api/user/self/groups`、`/api/models`） | dedicated（`/api/v1/admin/groups/:id`） |
| `routes.write` | 修改分组 / 路由 | 不支持 | dedicated（暂缓） | dedicated（暂缓） |
| `tokens.issue` | 签发 / 轮换推理 Key | dedicated（`/config/access/api-keys`） | self（需 `api_key:reveal`，D2） | 0.2.16 不支持 |
| `oauth` | 经后端做订阅账号 OAuth | 暂缓（D6） | 不支持 | 不支持 |

**执行路径。** 控制面没有到外部后端的出站路径：控制面确认连接属于当前租户后调用 Gateway 代换监听上的内部端点 `POST /internal/model-gateway/manage`（`{tenant_id, provider_id, op, params}`，只接受控制面证书，与 `:test` 同一做法）。Gateway 在租户作用域内取凭据：`inference` 级别用推理凭据（`ModelCredential`），`self` / `dedicated` 用 `CredentialService.ModelManagementCredential`（密钥用途 `backend_management`，`/m/` 的接口不包含它，推理路径永远拿不到管理凭据）。插件实现 `modelgateway.ManagementPlugin`（`ReadQuota`、`ReadUsage`、`ReadPricing`，之后加 `ListAccounts`、`ListRoutes`、`RotateBackendToken`、`ConfigureRoute`），返回只含白名单字段的固定类型，后端原始 JSON 不离开 connector。

- **管理客户端**：每个 connector 有"方法 + 路径"允许列表，列表之外的请求在发出前拒绝（fixture 记录全部调用，测试对列表之外的任何调用失败）。永远不可达：CLIProxyAPI `/credentials/download`、`/plugins/*`、`/requests/api-call`、`/config.yaml`、`/observability/usage/*`、日志；Sub2API prompt-audit、`settings/admin-api-key`、`users/*/balance`；New API `api_key:reveal`（除非 D2 开启）。上限 10 秒、8 MiB，不跟随重定向，地址校验与出站与推理相同。
- **错误分类**（新增）：`management_not_configured`（需要管理凭据而连接没有）、`management_forbidden`（后端 401 / 403）、`isolation_required`（`dedicated` 能力而连接不满足隔离条件）、`backend_precondition`（后端前置条件未满足，如 Sub2API 423 合规确认、412 ETag 漂移）。
- **熔断**：后端返回 401 / 403 后，同一连接的同一凭据不再调用，直到管理员更新凭据（CLIProxyAPI 对同一 IP 失败 5 次会封 30 分钟）。
- **版本门**：读取后端版本（CLIProxyAPI `X-CPA-VERSION`，New API `X-New-Api-Version` / `/api/status`，Sub2API 公开设置），与锁定版本不同时读操作照常并带 `version_mismatch` 警告，写操作拒绝（D7）。

**数据。** Secret Box 之外不存任何秘密；实时读取，不存快照（D3），结果带 `observed_at`；不轮询（D9），管理员打开页面时才读取。

1. 迁移：`model_gateway_providers` 增加 `management_scope`（`none` / `self` / `dedicated`，默认 `none`）、`management_identity`（后端身份，非秘密）、`management_checked_at`、`management_result`；保存管理凭据时做级别探测（New API `/api/user/self` 必须与 `external_scope_ref` 一致）。
2. 表 `model_gateway_managed_refs`（FORCE RLS）：租户、连接、种类（`backend_token`）、外部 ID 或 Key 摘要、名称、状态、操作 ID——写操作只动表中登记的对象。
3. `llm_attempts.backend_trace_id`：New API `X-Oneapi-Request-Id`、Sub2API `X-Client-Request-ID`。
4. 显示：`source = backend_reported`、原始单位（New API 额度点数、Sub2API 美元）、`observed_at`、费用口径（Sub2API `cost` 标准费用与 `actual_cost` 倍率后扣除分列）；从不写入 OpenGent 账本、不分摊到成员（§5.4，D5：只有租户管理员可见）。

**隔离（D1）。** `dedicated` 只有同时满足三项才开放：超级管理员按插件打开"允许专属管理"（默认关）、租户管理员输入连接名确认"该后端只服务本租户"、平台对归一后的管理 / 推理主机（加后端身份）做跨租户唯一性检查（只返回是否冲突；DNS 别名可绕过，尽力而为）。全局 Key 泄露的风险由 Secret Box 用途绑定、只在 Gateway 每次调用时解密、允许列表与从不返回控制。平台自带的 Sub2API 给租户用时只到 `inference` 级别（D8）。不直接写后端数据库。响应投影都有带标记的测试：CLIProxyAPI 的邮箱、id_token 声明、`status_message`、usage / api-keys 中作为 map 键的上游 Key；New API 的 `content`、`other`、`ip`、`username`；Sub2API 的 `error_message`。

> 2026-10-25 实施（PR E.2：框架与 inference 级别，运行时语义见 `docs/runtime/arch-model-gateway.md`“外部连接的管理通道”）：契约与结果类型在 `modelgateway/management.go`，管理客户端与允许列表在 `connector/management.go`，读取在 `connector/newapi/management.go`（令牌额度）与 `connector/sub2api/management.go`（额度、用量、倍率），Gateway 端点在 `gateway/modelgateway_manage.go`，有效能力在 `domain/model_gateway_management.go`，控制面接口在 `service/model_gateway_management.go`。三个 connector 版本 1.1.0，New API 兼容性记录验收 `quota.read`，Sub2API 验收 `quota.read` / `usage.read` / `pricing.read`。本 PR 没有迁移：`management_scope` 等列在 PR 3，在此之前外部连接只具备 `inference` 级别，self / dedicated 的能力为 `unsupported`（`tier_unavailable` 或 `not_verified`），Gateway 在连接没有确认级别时不解密管理凭据（`isolation_required`）。与方案的出入（均按固定版本源码）：
> - New API 的版本从每个回复都带的 `X-New-Api-Version` 头读取（`main.go` 全局的 `middleware.Version`），不另调 `/api/status`，少一次请求、值相同。
> - New API v1.0.0-rc.44 的推理令牌另可读 `GET /api/log/token`（`TokenAuthReadOnly`，该令牌最近的日志，没有时间范围，带 `content` / `other` / `ip`），可以作为 inference 级别的 `usage.read`；本 PR 按方案不使用（用量仍为 self 级别的 `/api/log/self`），是否改用留到 PR 4。
> - Sub2API `/v1/usage` 的每日用量按请求的 `timezone`（OpenGent 传 UTC）划分日期，按模型统计的 `start_date` / `end_date` 却按后端时区解析；结果中两者分开显示，不合并。`account_cost`（账号成本）属于后端运营方，丢弃。
> - Sub2API 0.2.16 源码中的 `cmd/server/VERSION` 文件是 `0.2.15`，发布镜像以构建参数注入版本；锁定镜像的公开设置报告 `0.2.16`（冒烟核对），版本门以实际镜像报告的为准。
> - 熔断除凭据更新外，Gateway 重启也会清除（只在进程内存中，按副本计算）。
> - `GET …/capabilities` 只读控制面数据，不写审计；三个读取接口写审计（包括能力不可用、没有调用 Gateway 的读取）。
>
> 2026-10-25 实施（PR E.3：管理级别、级别探测与后端请求 ID，迁移 `20261025020000_model_gateway_management_scope.sql`）：`model_gateway_providers` 增加 `management_scope`（`none` / `self` / `dedicated`，默认 `none`）、`management_identity`、`management_checked_at`、`management_result`；`llm_attempts` 增加 `backend_trace_id`（New API `X-Oneapi-Request-Id`、Sub2API `X-Client-Request-ID`，由 connector 框架在成功与错误回复上采集）。保存或轮换管理凭据（以及修改级别、管理地址、`external_scope_ref`）后控制面经 Gateway 内部端点的 `scope.probe` 探测：New API 用 PAT 读 `GET /api/user/self`，只取用户 ID、用户名与角色，ID 或用户名与 `external_scope_ref` 一致且不是管理员 / root 时为 `ok`，连接才具备 `self` 级别；`POST …:check-management` 手动再探测。接口：连接的新建 / 修改接受 `management_scope`，视图返回级别与探测结果；`dedicated` 返回 `INVALID_ARGUMENT`（PR 5 之前）。Admin Web 连接对话框的级别选择（只对 New API 提供 `self`）与详情页的探测状态、“重新核对”。语义见 `docs/runtime/arch-model-gateway.md`“外部连接的管理通道”。与方案的出入（均按固定版本源码）：
> - 熔断按状态码细分：401（凭据无效）熔断该凭据的全部操作，403（New API PAT 缺少某项 scope、定价模块关闭等）只熔断这一项操作——否则一个缺 scope 的读取会让同一 PAT 的其他读取也停下；级别探测成功会解除该凭据的熔断（探测总是访问后端，用于后端修复后重新确认）。
> - `self` 级别拒绝管理员 / root 的 PAT（`privileged_credential`）：它们的 PAT 是全局凭据，即使 scope 只勾了个人项，也不应以单用户级别保存。
> - 保存时探测在提交之后同步执行（约 10 秒上限），失败只记结果、不回滚保存；探测期间连接又被修改时不写结果（按管理凭据的轮换时间等快照比较）。
> - `management_scope` 与管理凭据之间不加数据库约束：滚动升级窗口内旧版本移除管理连接不应失败，一致性由领域校验与 Gateway 保证。
>
> 2026-10-25 实施（PR E.4：New API 的 self 级别读取，connector 1.2.0，兼容性记录验收 `usage.read`、`usage.reconcile`、`pricing.read`、`routes.read`）：普通用户 PAT（个人 scope `profile`、`usage`、`api_key`、`wallet`）读 `quota.read` 的钱包部分（`/api/user/self`）、`usage.read`（`/api/data/self`）与 `usage.reconcile`（`/api/log/self`，按 `token_name`、`request_id`、时间范围筛选，保留 request_id、token_id、prompt / completion Token、quota、use_time、is_stream、group 与时间、模型，丢弃 content、other、ip、username）、`routes.read`、`pricing.read`；允许列表增加这些端点；接口：`…/external-usage` 增加 `request_id` / `token_name` 与 `requests`，新增 `GET …/external-routes`（`getModelGatewayProviderExternalRoutes`），`…/external-quota` 增加 `user_quota`，`…/external-pricing` 增加按模型的参数与分组倍率；Admin Web“额度与用量”卡片显示钱包、最近的请求（按请求 ID 筛选）、计费参数与“分组与可用模型”。真实镜像冒烟 `TestRealNewAPIManagementSmoke` 增加 self 级别（见 §10）。与方案的出入（均按固定版本源码）：
> - `routes.read` 的模型用 `GET /api/user/models`（PAT 所属用户可用分组中启用的模型，`profile:read`），不用方案中的 `/api/models`：后者是按渠道类型的全局模型表（`DashboardListModels`），与用户无关。
> - 日志的 `id` 不保留：对普通用户它是本页内的序号（`assignDisplayLogIds`），不稳定；请求以 `request_id` 标识（与响应头 `X-Oneapi-Request-Id`、`llm_attempts.backend_trace_id` 相同）。只取消费日志（`type=2`），最近 100 条，更多时标注截断。
> - `quota.read` 在 New API 上仍是 inference 级别（推理令牌额度）；连接确认了 self 级别时 Gateway 另用 PAT 读用户钱包，作为结果中单独的 `user_quota`（失败时 `user_quota_error_class`，不影响令牌额度），没有为同一能力引入第二个级别。
> - `/api/data/self` 的聚合只有 Token 总数（`token_used`），结果标 `total_tokens_only`；后端每 `DataExportInterval`（默认 5 分钟）才写入聚合，刚发生的请求先出现在日志里。费用口径为 `actual`（扣除的额度点数）。
> - `/api/pricing` 是 `accessTokenAnyRule`：任何有效 PAT 都可读（按其用户的分组过滤）；定价页对普通用户关闭时为 403，归为 `unsupported` 而不是凭据被拒（不熔断）。PAT 无效时该端点按匿名访问回答，结果不是该用户的视图——级别探测保证 PAT 有效。
>
> 2026-10-25 实施（PR E.5：专属后端级别，迁移 `20261025030000_model_gateway_dedicated_management.sql`，connector 版本 CLIProxyAPI / Sub2API 1.2.0、New API 1.3.0）：`dedicated` 只有同时满足平台按插件的“允许专属管理”（`model_gateway_plugins.allow_dedicated_management`，默认关，超级管理员 `:set-dedicated-management`，跨租户审计）、租户管理员输入连接名确认（`dedicated_attestation`，记录确认人与时间，修改地址时重新确认）、连接不指向平台自带的 Sub2API（部署配置 `model_gateway.bundled_sub2api_urls`，Compose / Helm 设置）、跨租户唯一性检查无冲突时才使用全局凭据；否则连接只有 inference 级别。唯一性检查比较归一的 `主机:端口`（SQL 函数 `og_backend_host_key` 的生成列与 Go 的 `domain.BackendHostKey` 逐字相同）与探测时后端报告的对外地址（New API `server_address`、Sub2API `api_base_url`），在只读的平台作用域事务中只返回布尔值，保存、探测与每次会用到全局凭据的读取前都执行。dedicated 读取：CLIProxyAPI 只调用 `GET /v8/management/credentials`（账户、额度水位、请求数）；Sub2API 账户 / 分组 / 管理员用量（请求明细）；New API 渠道，以及 dedicated 连接改读全局的用量、日志与分组。新接口 `GET …/external-accounts`；Admin Web 的专属后端选项与确认、“外部账号”卡片、平台开关。语义见 `docs/runtime/arch-model-gateway.md`“专属后端级别”。与方案的出入（均按固定版本源码）：
> - Sub2API 的对账按连接分组（`group_id = external_scope_ref`）筛选管理员用量，不按 `api_key_id`：连接只有推理 Key 本身，`/v1/usage` 不返回 Key 的 ID，找 ID 要列出带 Key 原文的分组 Key 列表；专属后端上分组只服务本租户。usage 的 `request_id` 是 `client:<X-Client-Request-ID>`，返回时去掉前缀（与 `backend_trace_id` 相同）。Sub2API 的 dedicated 因此要求 `external_scope_ref` 是分组的数字 ID。
> - Sub2API 的 `usage.read` 仍是 inference 级别、`usage.reconcile` 是 dedicated：请求明细随用量读取另用 Admin API Key 读（`modelgateway.RequestsPlugin`），失败只体现在 `requests_error_class`。
> - New API 的 dedicated 不只是 `channel:read`：连接为 dedicated 时 self 级别的能力改读全局端点（`/api/data/`、`/api/log/`、`/api/group/`、`/api/channel/models_enabled`），否则管理员 PAT 读到的是管理员自己的数据；管理员 PAT 需要 `profile:read`（探测，角色必须是管理员 / root，否则 `not_privileged`）、`channel:read`、`group:read`、`log:read`。钱包额度（`user_quota`）只在 self 级别读取。
> - CLIProxyAPI 的凭据列表只含凭据文件，配置文件中的上游 Key 账户不在其中；`account` 字段对 API Key 账户是 Key 原文（丢弃）。额度只保留格式固定的水位头族与短值；请求数是进程启动以来的内存计数（`since_restart`）。
> - 防 IP 封禁：方案只写了熔断。CLIProxyAPI 的失败计数只在成功或封禁过期后清零（不随时间衰减），按凭据的熔断挡不住管理员连续换错的凭据，因此另加按后端地址的连续 401 上限（`connector.AuthFailureLimit{Limit: 4}`：前 3 次照常，第 4 次只允许新的凭据，之后本进程暂停到重启或成功），按副本计算。2026-10-25（第 172 项）：部署配置 `model_gateway.management_lockout_recovery=cooldown` 时距最后一次被拒 30 分钟后自动解除（默认 `restart` 不变；后端计数不随之清零，见 arch-model-gateway.md）。
> - 控制面把“隔离条件已在本次确认”随内部端点的请求传给 Gateway（`dedicated: true`）：Gateway 按库中数据确认级别、平台开关与租户确认，但平台自带后端（部署配置）与唯一性（跨租户数据）只有控制面知道。
> - 唯一性冲突出现在保存之后时（其他租户后来接入同一后端），本租户的专属读取随即停止（`isolation_required`），下一次探测记为 `shared_backend`；另一租户的新建不被拒绝（否则成为探测别人后端的手段）。
>
> 2026-10-25 实施（PR E.6：对账报告，没有迁移、没有 connector 版本变化——能力 `usage.reconcile` 在 E.4 / E.5 已验收）：`GET …/reconciliation?from&to`（`getModelGatewayProviderReconciliation`，租户管理员，审计 `getModelGatewayProviderReconciliation` 只有能力、分类、天数与各项计数）。控制面经 Gateway 内部端点的新 op `usage.reconcile`（请求带 `since` / `until`，Gateway 上限 30 秒）读后端范围内的全部请求记录（`modelgateway.ReconcilePlugin`：New API self 读 `GET /api/log/self`、dedicated 读 `GET /api/log/`，`type=2`、每页 100 条；Sub2API dedicated 读连接分组的 `GET /api/v1/admin/usage`，每页 200 条；按请求 ID 去重，最多 1000 条，投影与请求明细相同），在租户作用域内只读地读取该连接的尝试记录（最多 5000 条，连同请求的用量与目录估算费用），由 `domain.Reconcile` 逐条比对：一致、`missing_on_backend`（OpenGent 记录了成功的尝试，后端没有）、`missing_in_opengent`、`token_mismatch`、`cost_mismatch`，另计 `untraced`（尝试没有后端请求 ID）、`not_billed`（后端没有记录的失败 / 中止 / 未知尝试）、`not_compared`。从不更正账本、不写入后端、不缓存、不轮询（产品决定 166）。Admin Web 外部连接详情的“对账”标签。与方案的出入：
> - 范围是 UTC 日期（含两端），默认今天，最多 7 天，最早为今天之前 29 天（尝试记录只保留 30 天）；后端记录在范围末尾多读 10 分钟（范围最后几秒开始的请求在其后才写记录），这段时间内的记录只用于匹配、不计数；读取时刻之前 2 分钟内开始的尝试不判为后端缺失。后端记录或账本被截断时只比较读到的时间段（`compared_since`），被截断的部分计入 `not_compared`。
> - 后端记录没有对应尝试、但请求 ID 在本租户账本中另有尝试（范围之外开始，或属于本租户的其他连接）时不算 `missing_in_opengent`，计入 `not_compared`。同一后端用户（self）的其他令牌的请求会显示为 OpenGent 缺失：self 级别本来要求每个连接一个后端用户。（2026-10-25 第 180 项：默认不变；连接选项 `reconcile_scope: current_token` 只读连接当前推理令牌的记录，轮换前旧令牌的请求随之显示为后端缺失，报告注明。）
> - Token 比较：输出必须相同；输入允许后端把缓存 Token 计入（New API 的 Anthropic 请求），后端单独报告缓存时缓存也比较；OpenGent 没有用量（失败切换中的尝试）时只确认存在。费用只在后端单位为美元（Sub2API）时比较：OpenGent 的目录估算与后端的标准费用（`total_cost`）相差超过 1% 且超过 0.000001 美元为 `cost_mismatch`；New API 的额度点数不可比（`cost_compared: false`），差异中只显示后端的实际扣除。（2026-10-25 第 179 项：默认不变；连接选项 `reconcile_quota_per_unit` 按后端 `/api/status` 报告的 QuotaPerUnit 换算为美元后同样按 1% 比较，读不到时注明 `quota_per_unit_unavailable` 并跳过。）
> - 差异最多列出 200 条（最近的在前，计数总是完整的），只有后端请求 ID、OpenGent 的请求 / 尝试 ID（不透明）、时间、模型与两边的数字；没有正文、成员、项目与实例。
>
> 2026-10-25 实施（PR E.7：托管轮换推理 Key，迁移 `20261025040000_model_gateway_managed_refs.sql`，connector 版本 CLIProxyAPI 1.3.0、New API 1.4.0，兼容性记录验收 `tokens.issue`）：`POST …:rotate-inference-key`（`rotateModelGatewayProviderInferenceKey`，租户管理员，202 + 操作）写入 `model_gateway_operations` 并在同一事务中放入 River 任务 `model_gateway_operation`；任务再次确认能力与隔离条件后经 Gateway 内部端点的 op `tokens.rotate` 执行一次轮换：读后端当前的推理 Key（版本门）→ 登记托管对象（`model_gateway_managed_refs`，FORCE RLS）→ 新建 `opengent-<连接 ID>-<序号>` → 推理探测（新 Key 能列出模型，最多重试 20 秒）→ 存入连接的推理密钥（Secret Box，只在密钥自轮换开始后未被修改时写入）→ 删除旧 Key；任何一步失败时旧 Key 照常可用、新 Key 被清理。`GET /model-gateway/operations/{id}`、`GET …/operations` 查看进度。CLIProxyAPI：`GET` / `PUT /v8/management/config/access/api-keys` 带 `If-Match`（412 时重新读取，最多 3 次，否则 `backend_precondition`）；New API：`/api/token/search` → `POST /api/token/` → `POST /api/token/:id/key` → `DELETE /api/token/:id`；Sub2API 不提供。审计 `rotateModelGatewayProviderInferenceKey`、`completeModelGatewayKeyRotation`（系统主体）与 `updateSecret`。Admin Web 外部连接详情的“轮换推理 Key”。与方案的出入：
> - 异步操作单独建表 `model_gateway_operations`（ID 仍为 `op_`）：现有的 `operations` 表绑定实例（`instance_id` 必填）。
> - 轮换整个在 Gateway 中执行（一次内部调用），由 Gateway 登记托管对象并把新 Key 直接以 Secret Box 密文写入连接的推理密钥：新 Key 不离开 Gateway，控制面只记录状态、失败代码、警告与清理数。控制面重启时停在执行中的操作不再执行，按托管对象判断成功或以 `interrupted` 失败。
> - 第一次轮换把连接原有的推理 Key 登记为 `adopted` 托管对象，所以删除它也在“只写登记过的对象”之内；之后手动换过的 Key 对应的旧托管对象标为 `detached`，从不删除。删除旧 Key 失败时操作仍成功并带警告 `old_key_not_revoked`（新 Key 已生效），下次轮换重试删除。
> - New API 的 `api_key:reveal`（产品决定 159）在级别探测时确认：以令牌 ID 0 调用 `POST /api/token/0/key`（没有 scope 时 403，有时后端回答令牌不存在，不会读出任何 Key），结果记在 `model_gateway_providers.management_grants`；没有时 `tokens.issue` 为 `unsupported`（原因 `credential_scope_missing`），轮换接口 `409 MODEL_GATEWAY_CAPABILITY_UNAVAILABLE`。代价是每次探测在 New API 的审计里留下一条失败的 `token.key_view`。
> - New API 的当前令牌由推理令牌自己的 `GET /api/usage/token/` 读到名称，再按名称搜索、以脱敏 Key 比对（Key 不放进查询串）；新令牌沿用旧令牌的分组、剩余额度、有效期、模型与 IP 限制；删除前再确认 ID 与名称都没变。CLIProxyAPI 的新 Key 由 OpenGent 生成（`sk-og-` 加 48 位字母数字），写入之前先登记摘要；从不写入空的 `access.api-keys`（为空时 CLIProxyAPI 不再校验 Key）。
> - 删除连接时托管对象与操作随之删除，后端上的 Key 不删除（不在删除连接时写后端）。（2026-10-25 第 186 项：默认不变；`DELETE …?delete_managed_keys=true` 先经 op `tokens.cleanup` 尽力删除登记过的 `issued` 对象（不删除 `adopted` 与未登记的 Key，版本门与级别同 `tokens.issue`），结果写审计并在 `200` 响应中返回，后端失败不阻止删除连接。）
> - 第一次轮换删除管理员原有的 Key（`adopted`）。（2026-10-25 第 182 项：默认不变；连接选项 `rotation_delete_original_key: false` 时保留它，标为 `detached`、警告 `original_key_kept`。）

### 6.2 Host 边界

> 2026-10-20 核对：Host 的落点是现有 Gateway 进程中的代换监听器（`app.ServeCredentials`）。Gateway 已以应用角色连接数据库并持有 `secrets.master_key`（D-059），`gateway.CredentialResolver` 由 service 层实现；网关模式把该接口扩展为"解析调用方 → 路由 → 候选上游"，Magpie 派生核心只接收已解析的上游与本次授权的凭据。D-059 的"每次请求查库、不缓存 Key"保持为默认；下文出现的缓存只用于路由目录与健康状态，且不得缓存解密后的凭据。


- Host 统一执行鉴权、配置解析、请求状态记录、路由预算和事件落账；`native` 通过编译期受控接口调用派生核心，三个 connector 在受控 worker 中通过版本化 RPC（Unix socket 或 mTLS）接入，再以受保护的 HTTP(S) 访问外部服务。无需给自有内核再套一层外部 Magpie HTTP 服务。
  > 2026-10-22 实施（阶段 2 第 1 步）：connector 先作为 Gateway 进程内的插件实现（`server/internal/modelgateway/connector`），不另起 worker 进程与 RPC。理由：connector 是 OpenGent 自己维护的少量 HTTP 客户端代码，不加载第三方代码，外部后端本身已经是独立进程；凭据仍只在本次调用的内存中，管理凭据不进入推理调用。worker 隔离是否仍需要见 `用户待确认下.md`。
- 自有推理执行只获本次授权的供应商凭据，外部推理 worker 只获对应后端推理 Secret；OAuth 刷新/管理操作另行授权。跨进程经受认证通道交付，禁止将凭据放入 argv、普通 stdin 或日志。
- Gateway 与 connector 使用只读镜像、非 root、最小出站白名单和临时目录；可信 Host 经接口访问平台数据，派生执行核心与 connector 不直接访问数据库。三个外部平台的数据库由各自维护。崩溃不自动重放结果未知的模型请求。
- 自有插件随 Gateway 制品灰度和回滚；外部 connector 按插件版本灰度。旧契约保留到所有租户切换后；摘要或签名不匹配时 fail closed。
  > 2026-10-24 实施（D-082）：摘要为 manifest + 兼容性记录的规范 JSON 的 SHA-256，构建期由 `mgdigest` 生成并提交，控制面与 Gateway 启动时校验，不一致拒绝启动；签名未做。
- Provider 条款、OAuth scope、数据区域和是否允许订阅方式在 manifest 和 Admin Web 中可见；租户管理员必须完成确认后才可授权。
- 检查自有内核、三个外部平台及反向代理的请求日志、错误转储、调试追踪和内容分析插件；禁用 prompt/response/tool 内容落盘，验证异常路径也不泄露。模型内容仅按已批准的数据面边界暂态转发；语义分析/意图路由不在本期范围。

### 6.3 Magpie fork 必须修改的代码边界

| 边界 | 复用方向 | 必须完成的 OpenGent 改造 |
| --- | --- | --- |
| 协议与供应商适配 | Magpie 已有多协议解析、流式处理和供应商调用实现 | 去除本机配置依赖，注入带 tenant/provider/account 作用域的配置与凭据；接入统一取消、期限、错误与区域策略 |
| 账户与订阅 | 认证流程、刷新和额度查询逻辑 | OAuth/device state 绑定租户/管理员/账户/操作；持久令牌改用 Secret 服务；刷新用账户级租约和版本校验，防并发覆盖或重复授权 |
| 路由与调度 | 模型匹配、候选排序、账户选择及健康状态 | 模型目录/路由配置以 OpenGent 发布版本为准；缓存与池按租户隔离；统一内外尝试预算，不维护第二套 `group/*` 配置权威 |
| 用量与成本 | 从响应中提取 Token/模型/状态的逻辑 | 用 usage hook 输出带 OpenGent 身份的事件；移除本地 JSONL 账本依赖，价格快照/更正遵循 §5.4 | 部分：自有路径终态事件、调用崩溃 `unknown`、成员归属、按币种估算费用、30 天 / 13 个月保留已实现并有测试；外部路径对账：New API（self / dedicated）与 Sub2API（dedicated）的按需对账报告已实施（#275，`TestModelGatewayReconciliation`，真实镜像冒烟各对上 1 条），CLIProxyAPI 不在对账范围内；尝试级用量（被替换尝试的尝试用量事件，计入尝试数、Token 与费用，不增加请求数）与跨小时更正（落在已汇总旧小时的账本行触发整小时重算，30 天保留期之外只报告）已实施（迁移 `20261025150000_llm_attempt_usage.sql`，`TestLLMUsageAttemptUsageAndFailover`、`TestLLMUsageCrossHourCorrection`、`TestLLMAttemptUsageRLS`）；后端上报的实际费用按产品决定 162、166 不入账（只在外部连接页分列口径与原始单位实时显示），因此没有估算冲销、后端计价入账与 `cost_basis` 多口径，见 `用户待确认下.md` 第 202 项 |
| 管理与存储 | 复用可拆分的领域逻辑 | 原版 GUI、本机管理 API、浏览器个人登录和磁盘配置不是平台入口；统一由 OpenGent OpenAPI、service、sqlc/Secret 管理 |
| 入口鉴权与观测 | 保留协议处理所需元数据 | 替换本机/LAN 放行规则，任何来源都经过实例证书或虚拟 Key 授权；删除正文 capture/archive/tracing 路径，日志接入 slog 与脱敏错误 |
| 扩展加载 | Magpie 供应商/路由扩展机制 | P0 将审核过的实现适配后随自有制品编译/打包，manifest 列出扩展 key、版本、能力与凭据用途；按租户启用，遵守最小权限。原版 npm/Bun 动态加载与社区包热安装不直接继承，需独立 worker 契约与隔离验收后再开放 |

源码迁移同时携带相关上游测试，并把文件系统、时钟、凭据和配置等依赖改为消费方小接口；先打通选定 API Key Provider，再验证首批企业订阅。未改造的上游功能不默认公开。所有自有 Provider 管理写操作走 OpenGent 的 authz、事务、审计和幂等规则。

该改造不是整包拷贝：上游 [`gateway.New`/启动逻辑](https://github.com/yetone/magpie/blob/48e59c5b8908aac83ac9d3b52e40a6fabe272331/internal/gateway/gateway.go#L329-L517) 与本机配置、账户后台任务耦合；[`provider`](https://github.com/yetone/magpie/blob/48e59c5b8908aac83ac9d3b52e40a6fabe272331/internal/provider/provider.go#L1-L13) 使用本地文件，[LAN 鉴权](https://github.com/yetone/magpie/blob/48e59c5b8908aac83ac9d3b52e40a6fabe272331/internal/gateway/lan.go#L24-L26) 也不能沿用。所需接口围绕配置、凭据、路由目录和用量汇聚定义，不引入新的通用框架。

#### 6.3.1 依赖拆分结论（阶段 0 PR 3，固定提交 `48e59c5b8908`）

- **只能按文件迁入，不能按包迁入。** `go list -deps` 显示 `internal/provider` 传递依赖 `appdir`、`settings`、`update`、`zed`、`wslrun`、`fonts`、`plugin`（JS 插件宿主）等 22 个内部包；`internal/gateway` 再加上 `sessions`、`usage`、`access`、`mcpauth`、`middleware`、`omarchy` 等，共 35 个。`gateway`（131 个文件、约 5.3 万行，其中 `gateway.go` 5688 行）以一个持有全部本机状态的 `Server` 为中心，请求处理都是它的方法。
- **路由状态是包级全局变量。** `routing.go` 的 `routed`、`weighted.go` 的 `wrr`、`sink.go` 的 `sunk`、`affinity.go` 的 `sticks`（还会落盘）、`fallback.go` 的 `restingUntil`，以及 `Server.markUnfit` 学到的"该供应商拒绝某字段"，都按供应商 / Key ID 全局共享。迁入时全部改为按租户隔离、由 Host 注入的状态对象（§11 风险第 10 项）。
- **请求与响应正文改写很多。** `passthrough` / `forwardOnce` 针对各家供应商改写请求体（thinking、metadata、Claude Code 计费行、工具 schema、推理内容等）、按 4xx 错误正文学习后重发，并改写响应流（`chatTidy`、`textCallTidy`、`intTidy` 等）。跨协议转换（`ir.go` + 各协议编解码）需要解析整段消息。D-078 允许在模型网关路径的内存中做这些解析与改写（不保存、不记录、不分析），因此跨协议转换与兼容改写纳入阶段 1；按上游错误重试只在内存中分类错误正文，不回显。
- **usage 提取可以干净迁入。** `sniff.go`（usageSniffer）、各协议的 usage 结构（`aUsage` / `cUsage` / `rUsage`）与 `upstreamStop` 只依赖标准库与 `provider.Protocol` 常量。需要删掉三处超出白名单的读取：OpenRouter 的 `provider` 字段（`upstreamOf`）、错误事件的 `error.message` / `error.type`（`provider.APIError` / `ErrorType`），以及 Responses 的 `status` / `incomplete_details`。
- **第三方依赖：首个代码 PR 不需要新增 Go module。** 拟迁入的文件只用标准库，另有 `github.com/tidwall/gjson`（MIT，`anthropic.go` 等的请求体辅助函数，首批不迁入）与 `github.com/klauspost/compress`（BSD-3-Clause，`request_bounds.go` 的 zstd 请求体，Codex 使用）。两者已在 `server/go.mod` 的依赖图中且版本不低于 Magpie 所需：gjson `v1.19.0` 经 River 间接引入，compress `v1.20.0` 已是直接依赖。Magpie 独有的 module（`Calcium-Ion/moejs` JS 引擎、`tidwall/jsonc`、`wailsapp/wails/v3`、`charmbracelet/*`、`godbus/dbus`、`go-ole` 等）只被剥离的包使用。因此不追加 D-078；以后迁入 gjson 的直接使用时，在该 PR 描述中说明即可，不新增 module。
- **Go 版本**：Magpie 要求 `go 1.26.8`，`server/go.mod` 为 `go 1.26.9`（toolchain `go1.27.2`），满足。
- **许可证**：Magpie 为 MIT（`Copyright (c) 2026 yetone`）。迁入的每个文件头保留来源说明（上游路径 + 固定提交 SHA），`server/internal/modelgateway/` 下放一份 `LICENSE.magpie` 与 `UPSTREAM.md`（上游 SHA、fork SHA、逐文件的本地修改摘要）。

#### 6.3.2 上游文件 → `server/internal/modelgateway/<包>` 对照表

| 上游文件（`yetone/magpie@48e59c5b8908`） | 目标包 | 迁入方式与改造 | 批次 |
| --- | --- | --- | --- |
| —（新写） | `modelgateway`（根包） | `og-model-gateway-plugin-v1` 契约：`Plugin`、`Call` / `Health` / `ValidateConnection`、错误分类、`Upstream`（Host 解析出的 base URL、协议、上游模型名、本次授权的凭据）、`UsageSink`；不含 Magpie 代码 | 阶段 1 首个 PR |
| `internal/provider/provider.go` 的 `Protocol` 常量 | `modelgateway/wire` | 只取 `chat` / `responses` / `anthropic` 三个常量（`gemini` 暂不开放）；`Provider` 结构体不迁入，由契约中的 `Upstream` 代替 | 首个 PR |
| `internal/gateway/sse.go` | `modelgateway/wire` | 迁入 `readSSE` / `readSSEAlive` / `sseWriter`；其中的 `time.Now` 改为注入的 `pkg/clock` | 首个 PR |
| `internal/gateway/request_bounds.go` | `modelgateway/wire` | 请求体大小与读取超时上限；上限值来自 `config`；zstd 解压保留 | 首个 PR |
| `gateway.go` 中的 `writeError`（按协议格式写错误） | `modelgateway/wire` | 只写 OpenGent 自己的错误文案与 `code`，不拼接上游错误正文 | 首个 PR |
| `internal/gateway/sniff.go` | `modelgateway/meter` | D-076 元数据提取**只放在这个包**。删掉 `upstreamOf`、`upstreamTier`、`provider.APIError` / `ErrorType` 的调用，错误事件只记"失败"标志；携带上游 `sniff_test.go`（POC 中 6 个用例改包名后全部通过） | 首个 PR |
| `anthropic.go` 的 `aUsage` / `aCacheCreation`，`chat.go` 的 `cUsage`，`responses.go` 的 `rUsage`，`ir.go` 的 `Usage` 与 `add` | `modelgateway/meter` | `Usage` 只保留白名单字段（Token 各项、`Served` 模型、响应 `id`、`Stop`）；删掉 `Upstream`、`ErrType`、`RequestID`（请求 ID 由 Host 从响应头取） | 首个 PR |
| `internal/gateway/upstream.go` 的 `upstreamStop` | `modelgateway/meter` | 只读 `stop_reason` / `delta.stop_reason` / `choices[].finish_reason` | 首个 PR |
| —（新写） | `modelgateway/meter` | `ReadRequestMeta`：请求体只解码 `model`、`stream` | 首个 PR |
| `gateway.go` 的 `passthrough` / `forwardOnce` / `forward`（同协议部分） | `modelgateway/native` | 重写为同协议直通：设认证头、`anthropic-version` / `anthropic-beta` 透传、按路由改写 `model`（Chat 流式补 `stream_options.include_usage`）、流式复制并交给 `meter`；客户端协议不同时调用 `translate`；去掉其余正文兼容改写与按错误正文重发；上游 4xx / 5xx 正文只在内存中按 `error.type` / `code` 分类（D-078），不回显，客户端收到 OpenGent 的固定文案（`native.WriteError`） | **已迁入**（阶段 1 native / translate PR） |
| `provider.go` 的 `Base` / 认证头选择；上游 `f8214ec9` 的 `AuthHeader` 选项 | `modelgateway/native` | Anthropic：`x-api-key`；OpenAI 兼容：`Authorization: Bearer`；第三方端点由管理员在供应商配置里选择认证头（`x-api-key` / `authorization` / `api-key`），只发一个，不按 401 正文自动学习；Anthropic 官方地址始终 `x-api-key` | **已迁入**（阶段 1 native / translate PR） |
| `internal/provider/keys.go`、`account_order.go`、`concurrency.go` | `modelgateway/route` | 一个供应商的多 Key / 多账户与顺序、并发上限；数据来自 OpenGent 的供应商 / 账户表，不读 `providers.json` | **已迁入**（阶段 1 route PR）：账户顺序取 `model_gateway_accounts` 的创建顺序（`group.go` 的 `Candidates`），`keys.go` / `account_order.go` 的磁盘读写不迁；并发与每分钟上限的取值范围迁入 `concurrency.go`；上限取账户的 `max_concurrency` / `max_rpm`，为空时用 Gateway 配置 `model_gateway.account_max_concurrency` / `account_max_rpm`（`Member.AccountLimits`） |
| `internal/gateway/routing.go`、`weighted.go`、`sink.go`、`rpm.go`、`concurrency.go` | `modelgateway/route` | `order`（首批）与 `weighted` / 轮转；包级 `routed` / `wrr` / `sunk` 改为按租户的 `State`，用注入的 `pkg/clock` | **已迁入**（阶段 1 route PR）：`Registry.Tenant` 返回租户 `State`；冷却只按错误类别与 `Retry-After`；沉底限定在同一成员的账户之间；路由组接口开放 `order` 与 `weighted`（平滑加权轮转，成员下的每个账户按成员权重计） |
| `internal/gateway/fallback.go`（首字节之前的切换部分） | `modelgateway/route` | 有界失败切换，只在尚未向客户端写出任何字节时切换；失败分类只看 HTTP 状态码与响应头（`retry-after`），不用 `quotaWords` 之类的正则读错误正文 | **已迁入**（阶段 1 route PR，`Dispatch`，上限 `model_gateway.max_attempts`） |
| `internal/provider/group.go`、`groupmatch.go`、`grouprule.go` 中的成员匹配 | `modelgateway/route` | 路由组 slug → 成员（模型 / 连接 / 后端路由）解析；配置来自 OpenGent 已发布的 revision，不维护第二套 `group/*` 配置 | **已迁入**（阶段 1 route PR）：slug → 发布版本在 `service/model_route.go`（按租户、项目范围查库），成员展开在 `route/group.go`；`groupmatch.go` / `grouprule.go` 的模式与规则不迁（发布时成员已确定） |
| `internal/gateway/affinity.go` | `modelgateway/route` | 按会话请求头（`x-claude-code-session-id` 等）或会话前缀（第一条用户消息，`translate.PrefixHash`）的哈希粘滞（D-078 第 2 条），只在进程内存中、带过期时间，不落盘 | **已迁入**（阶段 1 route PR）：只保存 SHA-256 摘要与账户；去掉按轮次 / 缓存命中决定是否保持与 `leastHeld` |
| `provider/claude_auth.go`、`account.go` 中的 OAuth / 设备码与刷新、`codex_*` 刷新 | `modelgateway/account` | 企业订阅：状态与令牌改存 Secret 服务，账户级租约防并发刷新；按 §11 待确认第 4 项逐个供应商开放 | 阶段 1 后半 |
| `ir.go`、`anthropic.go` / `chat.go` / `responses.go` 的编解码、`continuation.go` | `modelgateway/translate` | 跨协议转换（D-078）：三种协议两两之间的请求与流式 / 非流式响应编解码，只在内存中；上游一律流式，非流式客户端由收集结果渲染；流内错误只记标志、写固定文案；`continuation.go` 只取"流在最后一个事件之前结束"的判断，不迁续写（prefill）与空回复重试；夹具断言正文不进入结果、日志与错误 | **已迁入**（阶段 1 native / translate PR） |

#### 6.3.3 剥离清单

不迁入、也不在派生代码中保留可达路径：

- **正文与观测**：`gateway/capture.go`、`archive.go`、`reqlog.go`、`trace.go`、`otel.go`、`history.go`、`conversations.go`、`prompt.go`、`prompt_text.go`；整个 `internal/usage`（`ledger.go` 的 JSONL 账本、日志文件、SQLite 会话索引、`request_snapshot.go`）、`usageapi`、`budget`（从 `usage.jsonl` 汇总）、`tune`。
- **内容分析与改写**：`internal/redact` 与 `gateway/redact.go`（PII 识别与遮蔽）、`gateway/classify.go` 与 `rules.go`（意图路由，需要读用户消息）、`automode.go`、`billing_line.go`、`chattidy.go`、`textcalls.go`、`search*.go`、`vision*.go`、`image_*.go`、`draw*.go`、`toolsearch.go`、`title_link.go` 等工具 / 内容增强。
- **本机入口与鉴权**：`gateway/lan.go`、`cors.go`、`listen*.go`、`desktop.go`、`internal/access`（本机签发的调用方 Key）、`mcpauth`、`imagemcp`、`gateway/mcp.go`、`key_limit.go`、`usage_api.go`。
- **本机配置与文件**：`appdir`、`settings`、`edit`、`filelock`、`filememo`、`lastgood`、`steady`、`profile`、`backup`、`davsync`（WebDAV 同步）、`provider/hold.go`、`migrate*.go`、`import*.go`、`login_import.go` 等读写 `~/.config/magpie` 或其他应用配置的文件。
- **桌面、GUI 与 CLI**：根目录 `*_cli.go` / `main.go`、`internal/gui`、`tui`、`autostart`、`awake`、`desktopdir`、`fonts`、`shortcut`、`omarchy`、`zed`、`wslrun`、`update`（自更新）、`proc`（启动本机 Agent 进程）、`agent`、`agentenv`、`agentplug`、`claudecode`、`claudebridge`、`codexcat`、`qoder`、`sessions`、`library`。
- **动态代码与外联**：`internal/plugin`、`jsmod`、`middleware`（`moejs` JS 插件宿主、社区插件下载）、`source`（下载镜像源选择）、`catalog` 的 models.dev 在线拉取（价格以 OpenGent 目录为准，阶段 3 再评估是否只取静态解析逻辑）、`upstream`（读取厂商状态页）、`netproxy`（出站走平台出站策略）、`stats`（**每日向 Magpie 统计端上报**，必须剥离）、`iconproxy`。
- **个人订阅与客户端仿冒**：`gateway.go` 中按 `fromClaudeCode` / `fromCodex` 透传客户端专有请求头、`SawClient` 记录客户端特征，以及 `claude_subscription.go`、`cursor.go`、`kiro.go`、`qoder.go`、`devin.go`、`zed.go` 等借用个人桌面客户端登录态的通道。企业订阅只按 §11 待确认第 4 项逐个经条款确认后开放。

#### 6.3.4 最小试迁结果（POC，不入库）

在 `/tmp/magpie-poc/trial`（仓库之外的独立 module，`go 1.26`）中：

- 迁入 `sniff.go`（改包名，删掉上述三处超出白名单的读取）、`continuation.go` 的 `geminiEnds`、三种 usage 结构与 `upstreamStop`，新写约 100 行的 `Call`：参数为 Host 注入的 `Upstream{BaseURL, Protocol, Model, Credential}`，设置 `x-api-key` 与 `anthropic-version` 后流式转发，同时用 sniffer 提取 usage。
- 用 `httptest` 假上游发出真实形状的 Anthropic Messages SSE（`message_start` 带 `cache_creation` 拆分，文本与 `tool_use` 增量，`ping`，`message_delta` 带 `stop_reason` 与输出 Token，`message_stop`）；正文、system、工具名、工具参数、metadata、错误消息里都放了 `SECRET_` 标记；凭据是假值 `sk-ant-FAKE-…`。
- `go test -race -count=1 ./...` 通过，共 11 个用例（5 个新写，6 个上游 `sniff_test.go`）：usage 为 `{input 1203, output 87, cache_read 4096, cache_write 512, cache_write_1h 256, served claude-sonnet-4-5-20250929, response_id msg_01FAKE, stop tool_use}`；`Usage` 结构体的字段经反射比对只在白名单内；结果序列化后不含任何 `SECRET_` 标记或凭据；流内 `error` 事件只记失败标志；上游 400 的正文原样转给客户端但不进入结果；客户端 200ms 超时取消后及时返回并保留已看到的部分 usage；`HOME` / `XDG_CONFIG_HOME` 指向空临时目录，调用后仍为空。
- `go list -deps` 只有标准库；唯一的包级变量是编译用的 `var _ = bytes.Equal`。结论：usage 提取与同协议直通不需要本机文件与全局状态，§6.3.2 首批的边界可行。

### 6.4 三个外部 connector 的适配规则

协议转换位置（产品决策 2026-10-22，实现于 2026-10-23）：外部连接有 `conversion = opengent | backend`，默认 `opengent` 延续原行为（成员协议 + `translate`）。`backend` 时 Host 读取 connector manifest 的 `supported_protocols`，包含客户端协议则把客户端协议的请求直通给 CLIProxyAPI / New API / Sub2API，由后端转换，`meter` 按实际上游协议提取 D-076 用量；不包含时回退 `translate` 并记 Debug 日志。三家当前都声明 Chat / Responses / Messages。自有内核固定 `opengent`。运行时说明见 arch-model-gateway.md“协议转换”。

- CLIProxyAPI connector 分开使用 `access.api-keys` 和 Management Key；全局配置/认证文件操作只适用于有对应管理权限的专用后端。
- New API connector 映射后端 Token/group/channel，长期管理只使用经授权的 PAT，与推理 relay Token 分开；原生 quota 和倍率按来源保留，管理范围见 §6.5。
- Sub2API connector 映射 API Key/group/account，管理 JWT 或受支持管理 Key 与推理 Key 分开；订阅配额及后台成本字段不覆盖 OpenGent 成员身份。

> 2026-10-22 CLIProxyAPI connector 实施（阶段 2 第 1 步，`modelgateway/connector/cliproxyapi`，依据 v8.0.36 = `20c9095cac08` 的源码，MIT）：
> - 使用的接口面只有推理 API：`POST /v1/chat/completions`、`/v1/responses`、`/v1/messages`（SSE 与非流式），`GET /v1/models`（`ValidateConnection` / `Health` 的探测）。推理 Key（连接的 `backend_inference` 密钥）只以 `Authorization: Bearer` 发出（CLIProxyAPI 的 `AuthMiddleware` 先取 Authorization），另带不透明的 `X-OpenGent-Request-Id` / `X-OpenGent-Attempt-Id`。`/v8/management`（Management Key）不调用，管理凭据（`backend_management`）不交给 connector；`accounts.read`、`oauth`、`usage.read` 在 manifest 中为 `unsupported`（`models` 自 2026-10-22 起为 supported，见下文“模型发现”）。
> - 路由：外部连接的凭据在连接上，成员展开为一个不带账户的候选（尝试与账本的 `account_id` 为空），外部账户池在 CLIProxyAPI 内部调度；地址为连接的推理地址。connector 按成员协议调用 CLIProxyAPI；客户端协议与成员协议不同时同样经 `translate` 转换（与自有内核一致，只发布目录条目验证过的协议，见 `用户待确认下.md`），connector 本身不读、不改正文。
> - 错误：只按状态码与错误对象的 `type` / `code`。推理 Key 无效（401 `{"error":"Invalid API key"}`）与后端账户需要重新授权（401 `upstream_authentication_required`）为 `auth`，429 为 `rate_limited`（带 `Retry-After`），没有可用账户（`auth_not_found`，5xx）为 `upstream_http`，未知模型（404 `model_not_found`）为 `bad_request`；首字节之前的前三类可切换，流内错误事件或连接中断为 `upstream_stream`（不再切换）。
> - 内外层预算：外层由 OpenGent 的 `model_gateway.max_attempts` 与请求期限控制；CLIProxyAPI 的内层重试应配置为 `routing.retry.request-retry: 0`、`max-retry-credentials: 1`（冒烟配置 `connector/cliproxyapi/testdata/smoke-config.yaml`），否则一次外层尝试内可能换多个后端账户。
> - fixture：`connector/cliproxyapi/cliproxyapitest` 按源码模拟推理鉴权、三种协议的流式 / 非流式回复、错误体、流内错误与中断；真实冒烟 `smoke_integration_test.go`（`OPENGENT_CLIPROXYAPI_SMOKE_URL`，默认跳过）2026-10-22 对 `eceasy/cli-proxy-api:v8.0.36@sha256:bc25ea62…` 通过：三种协议 × 流式 / 非流式、错误 Key 401、上游 429 映射为可切换；上游为测试进程内的假服务，没有真实 Key 与真实模型调用。正文日志问题见 §2.4。
> - 连接测试（2026-10-22 实施）：`POST /model-gateway/providers/{id}:test`（`testModelGatewayProvider`）。控制面进程没有到外部后端的出站路径，测试经 Gateway 代换监听上的内部端点 `/internal/model-gateway/test`（只接受控制面的平台组件证书，控制面经 `tunnel.credential_addr` 访问）执行：Gateway 在租户作用域内读取连接与凭据（与 `/m/` 同一组查询与密钥用途校验），10 秒内调用插件的 `ValidateConnection` 与 `Health`，只返回分类结果与耗时；四个插件都适用。语义见 `docs/runtime/arch-model-gateway.md`“连接测试”；做法与替代方案（控制面直连）列在 `用户待确认下.md`。
> - 模型发现（2026-10-22 实施）：`GET /model-gateway/providers/{id}/upstream-models`（`listModelGatewayProviderUpstreamModels`），与连接测试同一条路径——Gateway 内部端点 `/internal/model-gateway/models`（只接受控制面证书），10 秒内调用插件的 `ListModels`（`modelgateway.ModelsPlugin`）。自有内核读供应商的模型列表（Anthropic 上游为 Anthropic Models API，带 `limit=1000`；其他为 OpenAI 兼容的 `GET /v1/models`），三个 connector 以推理凭据读后端的 `GET /v1/models`（不用管理凭据与管理通道）；四个插件的 manifest 中 `models` 都改为 supported。只取每项的 ID、显示名（`display_name` / `name`）与上下文长度（`context_length` / `context_window`），按上游顺序去重、丢弃空或超长的 ID，最多 500 条（`truncated`）；错误分类与连接测试相同。结果只用于 Admin Web 新增目录条目时选择后端模型，不写入模型目录。语义见 `docs/runtime/arch-model-gateway.md`“模型发现”。
> - 定期同步与上游下线自动停用（产品负责人 2026-10-23 决定，同日实施）：“从上游获取”保持手工确认；连接新增 `model_sync`（`off` / `on`）与 `auto_disable_missing`。控制面 River 周期任务 `model_sync_sweep`（每 10 分钟检查，间隔 `model_gateway.model_sync_interval` 默认 6h、最短 1h）对开启同步的连接经同一内部端点读取上游列表，记录 `last_synced_at` / `last_sync_result` 与上次成功的列表；不新增目录条目，“上游有、目录没有”由 `GET …/model-sync` 实时计算供 Admin Web 一键带入“添加模型”；开启自动停用时把上游已没有的条目停用（`disabled_reason = upstream_missing`，系统主体审计 + 租户管理员站内通知），列表截断或为空时不停用，重新出现不自动启用；读取失败不改动条目。手动 `POST …:sync-models`。语义见 `docs/runtime/arch-model-gateway.md`“定期同步与上游下线自动停用”。
> - 真实模型调用 2026-10-25 已验收（§10）。待做：真实订阅账户验收；管理通道（只读账户、用量）。


> 2026-10-22 Sub2API connector 实施（阶段 2 第 3 步，`modelgateway/connector/sub2api`，依据 0.2.16 = `01842576b3d5` 的源码，LGPL-3.0，只经 HTTP 调用、不链接其代码）：
> - 使用的接口面只有推理 API：`POST /v1/messages`、`/v1/chat/completions`、`/v1/responses`（SSE 与非流式；Sub2API 按推理 Key 所属 group 的 platform 分派，两类 handler 都接受三种协议并在内部转换），`GET /v1/models`（`ValidateConnection` / `Health` 的探测）。推理 Key（连接的 `backend_inference` 密钥）只以 `Authorization: Bearer` 发出（Sub2API 依次取 Bearer、`x-api-key`、`x-goog-api-key`，查询参数中的 Key 一律 400），另带 `X-OpenGent-Request-Id` / `X-OpenGent-Attempt-Id`；Sub2API 只按头白名单转发给它的上游，这两个头不出 Sub2API，Sub2API 也不记录它们（它的请求 ID 在 `X-Client-Request-ID` 响应头），所以结果未知的尝试暂时只能按时间与 Key 对账。Gemini 原生协议（`/v1beta`）、`/v1/usage` 与 `/v1/sub2api/billing`（推理 Key 可读的用量）不调用。
> - 管理能力：`/api/v1/admin/*`（admin JWT 或 Admin API Key）不调用，管理凭据不交给 connector。API Key / group / account 映射、订阅窗口、后端费用（`total_cost` 标准费用、`actual_cost` 倍率后扣除、账号成本分别映射）与成员归集在 manifest 的 `optional_capabilities` 中声明为 `api_keys.write`、`groups.read`、`subscriptions.read`、`cost.read`（另有 `accounts.read`、`usage.read`），状态都是 `unsupported`；`models`（推理 Key 读 `GET /v1/models`，返回该 Key 所属 group 可用的模型）自 2026-10-22 起为 supported，见 CLIProxyAPI 段落的“模型发现”。Sub2API 的 group 是计费 / 账户池，不替代 OpenGent 的路由授权；一个连接对应一个推理 Key（即一个 group）。
> - 错误：只按状态码与错误对象的 `type` / `code`。鉴权中间件的错误体是顶层 `{"code","message"}`：`INVALID_API_KEY` / `API_KEY_DISABLED`（401）、`API_KEY_EXPIRED` / `INSUFFICIENT_BALANCE` / `SUBSCRIPTION_NOT_FOUND`（403）为 `auth`，`API_KEY_QUOTA_EXHAUSTED`（429）与订阅窗口 / RPM 超限 `rate_limit_exceeded`（429，带 `Retry-After`）为 `rate_limited`；没有可用账户 503 `api_error`、上游 401 / 403 / 5xx 切换耗尽后的 502 `upstream_error` 为 `upstream_http`，上游 429 为 `rate_limited`；group 不允许或没有账户支持的模型 404 为 `bad_request`（不切换）。前三类在首字节之前可切换。
> - 流式：Sub2API 在等待账户并发槽位时先回 200 并写 ping 事件，之后的失败（没有可用账户、上游失败）只能以流内错误事件（Responses 为 `response.failed`）结束，connector 报 `upstream_stream`，Host 不再切换。部署时应让 Sub2API 的槽位等待短于 OpenGent 的请求期限，或接受这类请求不切换。
> - 内外层预算：Sub2API 内部会在 group 的账户之间重试 / 切换（`failover_loop`），一次外层尝试可能用到多个后端账户；外层仍由 `model_gateway.max_attempts` 与请求期限控制。内层切换上限是 `gateway.max_account_switches`（默认 10；0 或负数时取默认值，最小只能设为 1，Gemini 另有 `max_account_switches_gemini`），建议设为 1，让跨后端的失败切换由 OpenGent 负责。
> - fixture：`connector/sub2api/sub2apitest` 按源码模拟推理鉴权（三种认证头、查询参数拒绝、顶层 `code` 错误体）、三种协议的流式 / 非流式回复（Messages 流带 ping 事件）、三种协议各自的错误体格式、槽位等待后的流内错误、首字节后的中断与停住；`TestRealSub2APISmoke`（`OPENGENT_SUB2API_SMOKE_URL`，默认跳过）在测试准备中经管理接口建 group / apikey 账户（上游是测试进程里的假服务）/ 推理 Key，再经 connector 跑三种协议 × 流式 / 非流式与上游 400 / 429。2026-10-22 已拉取 `weishaw/sub2api:0.2.16@sha256:799e9b4e…` 并以 AUTO_SETUP 启动（PostgreSQL 16 + Redis 7），管理员登录成功，但创建 group 返回 `423 ADMIN_COMPLIANCE_ACK_REQUIRED`：0.2.16 要求管理员输入确认语句接受"部署与运营合规承诺"。同日产品负责人授权代为确认后，以平台 Compose 的 `sub2api` profile（平台 PostgreSQL 上的独立数据库 `sub2api` 与专用角色、专用 Valkey）重跑：经 `POST /api/v1/admin/compliance/accept` 完成确认（v2026.06.10），准备步骤给管理员加测试余额（推理 Key 按管理员余额计费，余额为 0 时 403 `INSUFFICIENT_BALANCE`），`TestRealSub2APISmoke` 三种协议 × 流式 / 非流式与上游 400 / 429 全部通过（Chat / Responses 被转换为上游 Messages，非流式请求也以流式调用上游）。正文日志核对见 §2.4。
> - 真实模型调用 2026-10-25 已验收（§10）。待做：真实订阅账户验收；管理通道（只读 group、用量、费用）与成员归集。连接测试与模型发现已与 CLIProxyAPI 同时实施。

> 2026-10-22 New API connector 实施（阶段 2 第 2 步，`modelgateway/connector/newapi`，`plugin_key=new-api`，依据 v1.0.0-rc.44 = `633b4c5b190d` 的源码，AGPL-3.0，只经 HTTP 调用）：
> - 使用的接口面只有推理 API：`POST /v1/chat/completions`、`/v1/messages`（`router/relay-router.go`）、`/v1/responses`（host protocol 注册，没有插件接管时回落到 Relay），SSE 与非流式；`GET /v1/models`（`ValidateConnection` / `Health`）。`/v1/messages/count_tokens` 在该版本未注册；Gemini、Realtime、Responses WebSocket 与 `/v1/responses/compact` 不在 connector 的协议内。推理令牌（连接的 `backend_inference`）只以 `Authorization: Bearer` 原样发出（`TokenAuth` 去掉 `sk-` 后按 `-` 截取第一段，其后的段是管理员令牌指定渠道用的，连接上不要保存带渠道后缀的令牌）；关联头 `X-OpenGent-Request-Id` / `X-OpenGent-Attempt-Id` 不会被 New API 转发给渠道上游，也不进入它的日志表；New API 自己的请求 ID 在响应头 `X-Oneapi-Request-Id`，日志对账需要另行采集。`/api/*`（PAT 或控制台会话 + `New-Api-User`）不调用，管理 PAT（`backend_management`）不交给 connector。
> - 错误（与假后端 `newapitest` 一致，冒烟核对）：中间件错误在所有路径上都是 OpenAI 格式 `{"error":{"code","message","type":"new_api_error"}}`，Relay 阶段的错误在 `/v1/messages` 上是 Claude 格式（不带错误码）。令牌无效 / 禁用 / 过期 / 用尽 401 与令牌无权访问该模型 403 为 `auth`；额度不足 403 `insufficient_user_quota` 也按状态归为 `auth`（Claude 格式不带错误码，无法区分）；没有可用渠道 503 `model_not_found`（未知模型同样如此，不是 404）为 `upstream_http`；渠道上游的错误按上游状态码透传（429 → `rate_limited`，上游 401 也会以 401 透传并让整个连接冷却），New API 不转发上游的 `Retry-After`；连不上渠道 500 `do_request_failed` 为 `upstream_http`。首字节之前都可切换；只读 `type` / `code`，`message` 中的模型名、额度、渠道与上游原文不读取、不回显。
> - 首字节之后：连接断开为 `upstream_stream`（不切换）。New API 的上游流中断时，Chat 协议下它自己补出结束标记与用量（`HandleFinalResponse` 写 `[DONE]`），OpenGent 看到的是完整回答；Anthropic / Responses 协议下流正常结束但没有结束事件。2026-10-22 起（`用户待确认下.md` 第 18 条的推荐做法，所有插件共用）：Anthropic 缺 `message_stop`、Responses 缺 `response.completed` / `response.incomplete` / `response.failed` 的流视为流中断——`upstream_stream`（已写出，不切换），账本 `failed`、用量 `partial`（已读到的 Token 照常记录）；跨协议时按上游协议判断。Chat 协议只能以 `[DONE]` 判断，New API 会自己补出，记为已知限制（§11 第 13 项）。
> - 内外层预算：New API 的内层重试由其选项 `RetryTimes` 控制（默认 0），部署条件为保持 0；渠道自动禁用（auto ban）由 New API 自己维护，不同步到 OpenGent。
> - manifest：`inference`、`health`、`models`（2026-10-22 起，推理令牌读 `GET /v1/models`，返回该令牌所在分组可用的模型，不需要 PAT；见 CLIProxyAPI 段落的“模型发现”）之外，§6.5 的 channel / group 读取、用量与日志对账、quota 与倍率、推理令牌管理、channel 写入与启停、prefill group 写入都声明为可选、状态 `unsupported`；`newapi.ManagementScopes` 记录每项将来需要申请的 PAT scope（不含 `api_key:reveal` 与 root-only 的 `option:write`）。
> - fixture：`connector/newapi/newapitest` 按源码模拟令牌鉴权（含 `sk-` 与 `-` 截断、x-api-key 覆盖）、三种协议的流式 / 非流式回复、两种错误格式、额度不足、无可用渠道、上游 429 / 500、流后追加错误 JSON、断开与停住，并记录 `/api/*` 调用用来断言管理面从不被调用。真实冒烟 `smoke_integration_test.go`（`OPENGENT_NEWAPI_SMOKE_URL`，默认跳过；测试自己经控制台接口初始化 root、建 Anthropic 与 OpenAI 两个渠道和一个推理令牌）2026-10-22 对 `calciumion/new-api:v1.0.0-rc.44@sha256:67bf2716…` 通过：三种协议 × 流式 / 非流式（用量与假上游一致）、错误令牌 401、未知模型 503 → `upstream_http`、上游 429 → `rate_limited`；渠道上游是测试进程内的假服务，没有真实 Key 与真实模型调用。正文日志结论见 §2.4。
> - 连接测试与模型发现已与 CLIProxyAPI 同时实施。真实渠道与真实模型调用 2026-10-25 已验收（§10）。待做：§6.5 管理通道（Token / group / channel 映射、quota 与倍率归一、日志对账，需先采集 `X-Oneapi-Request-Id`）。


> 2026-10-25 管理通道规则（方案，级别与词表见 §6.1.1，按 §9 阶段 2 第 6 项分 PR 实施）：
> - **CLIProxyAPI v8.0.36：只有 `dedicated`。** 一个全局管理密钥（`Authorization: Bearer` 或 `X-Management-Key`）访问 `/v8/management`，需要 `remote-management.allow-remote` 或 `MANAGEMENT_PASSWORD`；它能改写含全部客户端 Key 的配置、上传 / 下载 OAuth 文件、安装插件、发起任意上游调用、读日志，没有租户或分组概念。`accounts.read`：`GET /credentials`（分页），只保留摘要后的 ID、供应商、脱敏标签、状态、停用 / 不可用、`next_retry_after`、`last_refresh`、成功 / 失败次数，丢弃邮箱、id_token、account、project_id、path、`status_message`。`quota.read`：凭据的 `quota` / `model_quotas` 归一。`usage.read` 只有按凭据的请求数（不调用 observability 队列与 usage/api-keys）。`pricing.read`、`routes.*` 不支持。`tokens.issue`：`GET/PUT /config/access/api-keys` 带 `If-Match` ETag（漂移 412），加入新 Key → 经推理探测验证 → 保存 → 删除旧 Key。账户写入与 OAuth 可做但暂缓（D6）。
> - **New API v1.0.0-rc.44。** `inference`：推理令牌读 `GET /api/usage/token/`。`self`：管理员在控制台（浏览器会话 + 安全验证）为普通用户创建的 PAT（`nap_…`），个人 scope `profile` / `api_key` / `usage` / `wallet`，handler 按用户 ID 过滤。`dedicated`：管理员 PAT 的 `channel:*`、`group:*`、`log:read`（全局）。`quota.read`：`/api/usage/token/`、`/api/user/self`（`profile:read`）。`usage.read` 与对账（self）：`/api/log/self`（`usage:read`，按 `token_name`、`request_id`、时间范围筛选，保留 id、request_id、token_id、prompt / completion Token、quota、use_time、is_stream、group，丢弃 content、other、ip、username）、`/api/data/self` 按模型聚合。`routes.read`（self）：`/api/user/self/groups`、`/api/models`。`pricing.read`（self）：`/api/pricing`。`tokens.issue`（self）：`POST /api/token/` → `GET /api/token/search` → `POST /api/token/:id/key`（`api_key:reveal`，D2）→ `DELETE /api/token/:id`。`dedicated` 只读 `channel:read`、`group:read`、`log:read`；渠道与分组写入暂缓（`option:write` 是 root-only，超出 §6.5 的范围）。
> - **Sub2API 0.2.16。** `inference`：`GET /v1/usage`（时间窗口、订阅用量与限额、余额、1–90 天的每日用量、按模型统计）、`GET /v1/sub2api/billing`（倍率）。没有 `self` 级别（用户只有 JWT，不能保存）。`dedicated`：Admin API Key（`x-api-key`）= 整个后端（用户与余额、账户、含 Admin Key 的设置、prompt-audit、ops 日志）。`accounts.read`：`GET /api/v1/admin/accounts?group=<external_scope_ref>&lite=true`，保留平台、类型、状态、可调度、限流 / 过载时间、会话窗口，丢弃 `error_message`、`credentials_status`。`routes.read`：`GET /api/v1/admin/groups/:id`。对账：`GET /api/v1/admin/usage?api_key_id=`（request_id，`total_cost` 与 `actual_cost` 分列，account_id），丢弃 ip_address、user_agent。`routes.write`（暂缓）：`PUT /api/v1/admin/api-keys/:id`。`tokens.issue` 在 0.2.16 不可行；`oauth` 不支持。

管理写操作采用显式映射和幂等调和，校验远端版本/配置漂移；未受 OpenGent 托管的账户不自动修改。OAuth 回调 state 短期、一次性，绑定 tenant/管理员/连接/操作；原始认证文件和令牌不返回前端。外部路径的协议转换留在外部后端，自有路径在派生核心处理，Host 不叠加一次通用转换。

> 2026-10-25 真实上游验收的后续（`用户待确认下.md` 第 194 项，按默认做法实施）：
> - 403 的冷却范围：外部后端可能只拒绝某个协议（Sub2API openai 平台分组未打开 `allow_messages_dispatch` 时 `/v1/messages` 为 403 `permission_error`），而失败分类不读正文（D-076），无法与凭据失效区分。外部连接的候选带“后端收到的协议”（`conversion=backend` 直通时即客户端协议，否则为成员协议），上游 403 只冷却“成员 × 该协议”30 分钟，401 与没有状态码的凭据被拒仍冷却整个成员；该协议上一次成功即结束这项冷却。自有供应商不变：OpenGent 总以成员协议调用上游，客户端协议到不了上游，403 只能是 Key 的权限问题。尝试与账本的错误分类不变（`upstream_http`）。
> - 兼容性记录（`catalog/compatibility/*.json`，connector 补丁版本 CLIProxyAPI 1.3.1、New API 1.4.1、Sub2API 1.2.1）：Sub2API `messages_dispatch_disabled`（部署条件：有 Messages 客户端且 `conversion=backend` 时打开 `allow_messages_dispatch`）、New API `messages_stream_missing_stop`（OpenAI 渠道上 Messages 客户端用 `conversion=opengent`）、CLIProxyAPI `unknown_model_bad_request`（未配置的模型为 400，不切换）。Admin Web 连接对话框与详情页的兼容提示读插件目录（租户插件视图的 `compatibility.known_issues`），按 `code` 本地化，不再维护单独的静态文案。

### 6.5 New API 管理权限映射

此表针对 §2 的固定版本，使用 `nap_` PAT。OpenGent 虚拟 Key、后端推理 relay Token、后端管理 PAT 三者不混用。以下 scope 按启用操作最小申请，不自动申请整表权限。参考 [管理路由权限](https://github.com/QuantumNous/new-api/blob/633b4c5b190dc1af99a2814391354d86948e7943/middleware/access_token_routes.go#L213-L284)、[channel 权限](https://github.com/QuantumNous/new-api/blob/633b4c5b190dc1af99a2814391354d86948e7943/router/channel-router.go#L40-L100)。

| 操作 | scope / 限制 |
| --- | --- |
| 发现 channel、模型、group | `channel:read`、`model:read`、`group:read`；按操作选择，不代表可读其他租户资源 |
| 用户自身用量 / 全用户日志对账 | `usage:read` / `log:read`；P0 全用户日志只用于租户专用实例 |
| 推理 Token 管理 | `api_key:read`、`api_key:write`；不默认申请已存 Key 的 reveal 权限 |
| channel 创建 | `channel:sensitive_write` |
| 已有 channel 的 Key/Base URL 修改 | `channel:write` + `channel:sensitive_write`；路由写权限与字段敏感权限都需满足 |
| channel 路由字段 / 测试和启停 | `channel:write` / `channel:operate` |
| prefill group / 全局倍率与重试配置 | `group:write` 只覆盖 prefill group；全局配置是 root-only `option:write`，由后端运维处理，不作为租户插件管理能力 |

`/api/usage/token/`、`/api/log/token` 属于使用 relay Token 的专用只读接口，不等同 PAT 日志 API。PAT 的一次性创建由管理员在后端控制台完成，connector 不自行获取浏览器 session 或用 PAT 再创建 PAT。

> 2026-10-25 级别（§6.1.1）：上表各项按级别归入 `self`（普通用户 PAT 的个人 scope：`profile:read`、`usage:read`、`api_key:read` / `api_key:write`，handler 按 PAT 所属用户过滤）或 `dedicated`（`channel:*`、`group:*`、`log:read` 是全局权限，只用于专属后端）；推理令牌可读的 `/api/usage/token/` 属于 `inference` 级别，不需要 PAT。`api_key:reveal` 改为可选（D2）：只在租户专属的 New API 普通用户 PAT 上申请，用于托管轮换推理令牌；不授予时轮换保持手工。
>
> 2026-10-25 实施（PR E.3 / E.4）：self 级别已实施——级别探测与钱包 `GET /api/user/self`（`profile:read`）、用量 `GET /api/data/self` 与消费日志 `GET /api/log/self`（`usage:read`）、分组 `GET /api/user/self/groups` 与模型 `GET /api/user/models`（`profile:read`）、价格 `GET /api/pricing`（任意有效 PAT）。PAT 由管理员在 New API 控制台以该普通用户登录（会话）、经 `POST /api/verify` 密码安全验证后创建（`POST /api/user/access_tokens` 带 `X-Security-Proof`，只能用会话、不能用 PAT 创建 PAT），只勾个人 scope；管理员 / root 的 PAT 在级别探测中被拒（`privileged_credential`）。
>
> 2026-10-25 实施（PR E.5）：dedicated 级别已实施——管理员 PAT（角色为管理员 / root）的 `channel:read` 读渠道（`GET /api/channel/`），dedicated 连接的用量、对账与分组改读全局端点（`GET /api/data/`、`GET /api/log/`：`log:read`；`GET /api/group/`：`group:read`；`GET /api/channel/models_enabled`：`channel:read`），级别探测仍是 `GET /api/user/self`（`profile:read`）。`POST /api/channel/:id/key`、`api_key:reveal` 与渠道 / 分组写入不在允许列表中。
>
> 2026-10-25 实施（PR E.7）：托管轮换推理令牌已实施（self 级别）——PAT 另需 `api_key:read`、`api_key:write` 与可选的 `api_key:reveal`（产品决定 159，级别探测以令牌 ID 0 确认）；允许列表增加 `GET /api/token/search`、`POST /api/token/`、`POST /api/token/{id}/key`、`DELETE /api/token/{id}`。批量读取 Key、更新与批量删除令牌、创建 PAT 仍不可达。
>
> 2026-10-22 核对（v1.0.0-rc.44 的 `middleware/access_token_routes.go`）：上表 scope 名称与该版本一致；已存推理令牌的明文读取是单独的 `api_key:reveal`（`POST /api/token/:id/key`），不申请。阶段 2 第 2 步只实现数据通道，上表各项在 connector manifest 中都是 `unsupported`（`connector/newapi` 的 `ManagementScopes` 记录映射），connector 不接收管理 PAT。2026-10-22 起模型发现（`models`）用推理令牌的 `GET /v1/models` 实现，不使用上表第一行的 `model:read`；channel 与 group 的发现仍为 `unsupported`。

## 7. T3Code 与客户端设计

这里有两层不同的 Provider 语义，不能合并实现：

| 层 | 所属组件 | 负责内容 |
| --- | --- | --- |
| Agent Runtime Provider | T3 的 `ProviderDriver` / `ProviderAdapterV2` | Claude、Codex、OpenCode 等 Agent CLI 的会话、回合、流式输出、取消、恢复和工具编排；继续沿用 T3 SPI |
| Model Gateway Provider | OpenGent 控制面 / 自有 Magpie 派生内核及三个外部 connector | 上游 API Key、OAuth/订阅账户、模型目录、路由组、失败切换、插件和 LLM 用量；不替代 T3 Agent driver |

当前 T3Code 的 `ProviderDriver`、`ProviderAuthController`、`ProviderInstanceRegistry` 和 `UsageService` 可作为用户端 SPI 参考，但它们默认是本地 Provider home、CLI 认证和本地聚合，不能直接提供租户账本。OpenGent 只在各 Agent adapter 的既有配置入口中注入 Gateway endpoint、虚拟凭据和模型目录投影。

私有 T3Code 中的现状与剩余工作（2026-10-20 按子模块指针 `2d87371` 核对，只读）：

| 项 | 现状 | 剩余工作 |
| --- | --- | --- |
| 平台模式开关 | 已有：构建期 `OPENGENT_REMOTE=1`，运行期 `T3CODE_OPENGENT_PLATFORM=1`（`apps/server/src/opengent/mode.ts`）；descriptor 布尔字段 `opengentPlatform`（`packages/contracts/src/environment.ts`） | 2026-10-25 已完成（t3code#59）：`capabilities.opengent` = `{ modelGateway, modelsManaged, modelGatewayStatus }`，只在平台模式出现，不含 Key、路由组 ID 与后端字段；状态取自 `T3CODE_OPENGENT_MODEL_GATEWAY`（`1` → ready，`pending` → pending，未设置 → off） |
| 设置锁与禁止个人登录 | 已有：`providerSettings.ts` 锁定 `providerInstances`；`providerPolicy.ts` 拒绝 Provider 安装 / 登录 / 更新、ACP 注册表安装与认证 | 无新增；网关上线后补回归测试 |
| 模型目录投影 | 已有：Runtime Agent 写 `customModels`，`platformModelSelectionRestriction` 只允许选择 `customModels` 中的 slug | 网关模式下 `customModels` 改为已发布路由组 slug（服务端改动，t3code 不变）；2026-10-25 起运行中的目录变更经 og-init `sync_models` 合并写入设置文件，T3 的设置监视推送给客户端（不需要 D-045 的重载信号）；协议增减仍需受控重启 |
| Agent driver | 不新增通用虚拟 `ProviderDriver`，保留 Claude / Codex / OpenCode 等 driver | 不变 |
| 凭据 | 实例内只有占位凭据（D-057），T3 不接触 Key | 实例内不需要虚拟 Key 的签发、刷新与轮换（§5.3）；撤销即实例证书失效或路由绑定变更，Gateway 每次请求校验 |
| 本地模式隔离 | 本地模式维持上游行为，平台代码只在 `OPENGENT_REMOTE=1` 时编入 | 不变 |
| UI | 平台模式下 Provider 设置只读 | 2026-10-25 已完成（t3code#59）：模型选择器底部“模型由组织管理”，智能体设置说明模型变更何时生效，`pending` 时输入框提示暂无可用模型（zh-CN / en-US；实例没有任何可用 Provider 时，提示按钮与占位文字也改为组织模型的说明，t3code#60）；成员看不到上游账户名、密钥或 OAuth refresh token |

成员密钥覆盖网关地址/认证变量的保护在 OpenGent 服务端（§3.2），不在 t3code。

客户端 ↔ Runtime 现有 RPC、T3 Agent driver、Gateway 实例代理和本地模式不重写。T3 继续负责实例内的线程、工具和会话状态；Agent CLI 的模型请求经过 Gateway 与选定后端。会话原件和 Workspace 留在实例，发送给模型的内容会经过数据面暂态转发，不能表述为“正文永不离开实例”。控制面和计量只保留元数据，协议处理所需的数据驻留边界须与 PRD/AGENTS 安全约定先行对齐。

### 7.1 Codex 平台绑定与 managed 状态迁移

> 2026-10-20 核对：`providerPolicy.ts` 的 `withPlatformPath` 已在平台模式把 Codex 的 `setupMode=managed` 改为 `existing` 并指向 `/opt/opengent/bin/codex`；下文的"清除 T3-owned ChatGPT credential"与"不继承旧 managed 启动参数"未找到对应实现，仍是阶段 4 的验收项。
>
> 2026-10-25 复核：凭据清理确实只在 og-init（`oginit.ScrubSubscriptions`，启动 T3 前），`apps/server/src/opengent/` 不重复实现（平台模式下 T3 拒绝 Provider 登录与设置操作，清理必须在 T3 启动前完成）；t3code#59 增加 `codexCredentialCleanup.test.ts` 固定 `ProviderCredentialStore` 的文件名，与 `TestScrubCodexManagedState` 中的常量一致，T3 改名时测试失败。
>
> 2026-10-22 阶段 4 服务端 / Runtime 已实施（不改 t3code）：
> - Runtime Agent（`runtimeagent.Expand`、`adapter/codex`）在平台写入的 `providerInstances.codex.config` 中固定 `setupMode=existing`（代换、模型网关与直接注入相同；`providerInstances` 每次启动整体替换，不保留旧 managed 实例的 `launchArgs` 等设置）；`ACCESS_TOKEN` 与 `T3CODE_CODEX_LAUNCH_ARGS` 只拦截平台下发的值（下发的同名变量移除并警告）；成员 / 项目绑定的同名 `env` 密钥照常注入（产品负责人 2026-10-23 决定，t3code 平台模式的纵深防御相应改为只移除平台写入的值）。Codex 的地址与 Key 来自 `config.toml` 托管供应商（`model_provider` 顶层键由同步恢复）。
> - 清除 T3-owned ChatGPT credential 没有经 T3 的 auth logout 接口（平台模式下 T3 已拒绝 Provider 登录与设置操作，也没有可调用的退出入口），改由 og-init 在 `start_runtime` 中处理：先 dry-run 检查残留，有残留时停止 T3，再删除 T3 凭据存储中该实例的文件（`~/.t3/userdata/secrets/provider-auth-<sha256("13:codex-chatgpt"+实例 ID)>.bin`，与 `ProviderCredentialStore` 的命名一致；实例为 `codex` 与设置中仍在的其他 codex 驱动实例）、shadow home 中含 ChatGPT tokens 的 `auth.json` 与既有的订阅凭据列表，然后写配置、启动 T3。删除失败时 `start_runtime` 失败、T3 保持停止（Provider 未就绪，控制面重试）。没有残留时不停 T3，重复应用、重启与唤醒为空操作。不删除 `CODEX_HOME`、shadow home、会话、SQLite、worktree、Skill、插件与 `config.toml` 的非托管键；`codex-chatgpt-registration`（只有客户端 ID 与连接标签，不是凭据）保留。单元测试 `TestScrubCodexManagedState`、`TestStartRuntimeMigratesSubscriptionState`、`TestExpandCodexSetupModeExisting`。
> - 仍待验收（需要真实 Runtime）：实际 Codex 进程的启动参数 / 环境指向回环端点、经 `/m/responses` 完成一次调用、旧线程经 `thread/resume` 恢复，在测试机上各跑一次（与阶段 3 的"测试机上各跑一次 Claude Code 与 Codex 回合核对账本"合并）。

平台模式的 Codex Provider 配置必须显式写入 `setupMode=existing`，继续通过原有 `CodexDriver` 的非 managed 分支启动，使用平台下发的 CLI、受管 `model_providers` 托管键（`capsync.CodexProvider`，base_url 指向回环模型端点）和占位凭据。这里的 `existing` 表示使用既有 CLI/配置，并不允许成员配置上游。不能只注入环境变量后保留 `setupMode=managed`：当前 [`CodexDriver`](../../t3code/apps/server/src/provider/Drivers/CodexDriver.ts) 会选择另一个启动分支，[`CodexManagedRuntime`](../../t3code/apps/server/src/provider/CodexManagedRuntime.ts) 随后强制官方地址、Token Sharing 参数，并移除 `OPENAI_API_KEY/OPENAI_BASE_URL`。

迁移只处理平台模式中对应的 Provider 实例：先按 §7 排空并停止旧 managed 会话，在移除原认证控制器前，通过既有 auth logout/凭据存储接口清除该实例的 T3-owned ChatGPT credential，再落地 `existing` 配置并重建运行会话。清除失败时保持平台 Provider 未就绪，不能以旧 managed 状态继续启动；不触碰本地模式的 Provider 配置和凭据。

重建后的环境/启动参数不能继承旧 `ACCESS_TOKEN`、官方 Token Sharing URL 或 managed launch args；应从受管配置生成并验证实际 Gateway endpoint。清理不得删除整个 `CODEX_HOME`、managed/shadow home 或安装目录，因为其中可能有共享的 sessions、SQLite、worktrees、Skill 和插件状态；`config.toml` 只修改平台受管键，保留无关配置。不新增替代 T3 SPI 的驱动。

验收覆盖 `managed → platform existing`、已是 `existing` 的重复应用、重启与唤醒：实际启动参数/环境指向 Gateway，经回环端点完成一次网关调用，旧订阅凭据不可用于平台调用；既有线程/会话/工作区数据保留，CLI 支持的恢复路径仍可用，本地模式回归不受影响。

## 8. Admin Web 与 API 设计

先改 `server/api/openapi.yaml`，再运行 `make gen` 更新服务端和 SDK；不在 handler 中手写未登记路由。

> 2026-10-21 实施（tag `model-gateway`、`model-route-groups`，均为租户管理员）：`listModelGatewayProviders` / `createModelGatewayProvider` / `getModelGatewayProvider` / `updateModelGatewayProvider` / `deleteModelGatewayProvider`（`/model-gateway/providers[/{provider}]`）；账户 `listModelGatewayAccounts` / `createModelGatewayAccount` / `getModelGatewayAccount` / `updateModelGatewayAccount` / `deleteModelGatewayAccount`（`…/{provider}/accounts[/{account}]`，`api_key` 只写，返回 `credential_last4`）；模型目录 `listModelCatalogEntries` / `createModelCatalogEntry` / `getModelCatalogEntry` / `updateModelCatalogEntry` / `deleteModelCatalogEntry`（`…/{provider}/models[/{model}]`）；路由组 `listModelRouteGroups` / `createModelRouteGroup` / `getModelRouteGroup` / `updateModelRouteGroup` / `deleteModelRouteGroup`、`publishModelRouteGroup`（`:publish`，同步 200，返回路由组与新版本）、`listModelRouteGroupRevisions` / `getModelRouteGroupRevision`。列表均游标分页。连接测试 `testModelGatewayProvider`（`:test`，2026-10-22，同步 200，只返回 `ok`、`error_class`、`latency_ms`、`checked_at`，经 Gateway 内部端点执行）。`:capabilities`、`:authorize` 未实现。插件目录（2026-10-24，tag `model-gateway-plugins`，D-082）：`listModelGatewayPlugins`（`GET /model-gateway/plugins`，租户管理员）、`enableModelGatewayPlugin` / `disableModelGatewayPlugin`（`:enable` / `:disable`，同步 200，幂等）、`listPlatformModelGatewayPlugins`（`GET /platform/model-gateway/plugins`，超级管理员）与下表之外新增的平台允许 / 禁止 `allowModelGatewayPlugin` / `denyModelGatewayPlugin`（`POST /platform/model-gateway/plugins/{id}:allow|:deny`）；下表 `GET /model-gateway/providers/{id}/capabilities` 的有效能力目前按插件给出（目录接口的 `capabilities`），未按连接细分。LLM 用量接口（2026-10-22，tag `llm-usage`）：`getLlmUsageOverview`（`/usage/llm`）、`getLlmUsageReport`（`/usage/llm/report`）、`exportLlmUsageReport`（`/usage/llm/report/export`）、`getMyLlmUsage`（`/me/llm-usage`）；下表的 `/usage/llm/members` 由 `group_by=member` 代替。

已有接口（2026-10-20）：`/model-providers` 与 `/model-providers/{provider}`（`listModelProviders`、`createModelProvider`、`getModelProvider`、`updateModelProvider`、`deleteModelProvider`，含 `credential_mode`、`secret_id`、`allowed_project_ids`），资源用量 `/usage/report`、`/usage/report/export`、`/usage/daily`。这些保持不变；新接口用新 tag（`model-gateway`、`model-route-groups`、`llm-usage`），已发布的 `operationId` 不改名。LLM 用量接口沿用资源用量的形态（同样的筛选参数、`group_by`、CSV 导出），建议 `getLlmUsageReport`（`/usage/llm/report`）、`exportLlmUsageReport`、`getDailyLlmUsage`，与下表的 `/usage/llm` 指同一组接口。

建议资源命名如下，最终以 API 评审为准：

| API | 用途 | 角色 |
| --- | --- | --- |
| `GET/POST /model-gateway/providers` | 自有供应商配置/外部连接列表与创建；按插件类型校验账户 Secret 或后端地址/凭据，均有项目范围 | tenant_admin |
| `GET /model-gateway/providers/{id}/capabilities` | 当前版本与凭据可用的管理/推理能力：逐项给出级别（§6.1.1）、状态与不可用原因（2026-10-25 已实施，`getModelGatewayProviderCapabilities`） | tenant_admin |
| `GET /model-gateway/providers/{id}/external-quota`、`…/external-usage?from&to`、`…/external-pricing` | 经 Gateway 实时读取后端上报的额度、用量与价格 / 倍率（`source = backend_reported`、原始单位、`observed_at`，不进入账本）；读审计只记数量与分类（2026-10-25 已实施：`getModelGatewayProviderExternalQuota` / `…Usage` / `…Pricing`，本版本只有 inference 级别） | tenant_admin |
| `GET /model-gateway/providers/{id}/external-accounts`、`…/external-routes` | 后端账户 / 渠道与分组的只读视图（脱敏；2026-10-25 已实施：`…/external-routes` 在 PR E.4，`getModelGatewayProviderExternalAccounts` 与 dedicated 级别在 PR E.5） | tenant_admin |
| `POST /model-gateway/providers/{id}:rotate-inference-key` | 托管轮换推理 Key：202 + Operation（River 任务），只动 `model_gateway_managed_refs` 登记的对象（PR 7） | tenant_admin |
| `GET /model-gateway/providers/{id}/models` | 已配置的后端模型（模型目录）及可发布范围 | tenant_admin |
| `GET /model-gateway/providers/{id}/upstream-models` | 经 Gateway 读取上游模型目录（只有 ID、显示名、上下文长度，最多 500 条），供新增目录条目时选择；不写入目录（2026-10-22 实施） | tenant_admin |
| `POST /model-gateway/providers/{id}:sync-models`、`GET …/model-sync` | 立即同步上游模型列表（与定期同步同一过程，不新增目录条目；开启 `auto_disable_missing` 时停用上游已没有的条目）与读取同步状态、“上游有、目录没有”的模型（2026-10-23 实施） | tenant_admin |
| `POST /model-gateway/providers/{id}:authorize` | 有能力时发起管理员 OAuth/设备码操作；回调另有受控契约 | tenant_admin |
| `POST /model-gateway/providers/{id}:test` | 连通性、模型发现和权限测试；不返回明文凭据 | tenant_admin |
| `GET/POST /model-route-groups` | 草稿、成员、策略和项目绑定 | tenant_admin；项目管理员只读已发布项 |
| `POST /model-route-groups/{id}:publish` | 校验 Provider/账户/项目范围与预期版本后，原子生成不可变 revision 并切换发布指针；并发冲突返回 409 | tenant_admin |
| `POST /me/model-keys`、`POST /me/model-keys/{id}:revoke`（P1） | 实例外调用方的虚拟 Key 签发与吊销（§5.3）；实例流量不需要。是否开放给成员见 §11。2026-10-24 已实施（tag `model-virtual-keys`）：另有 `GET /me/model-keys`、`POST /me/model-keys/{id}:rotate`、租户管理员 `GET /model-gateway/virtual-keys` 与 `POST /model-gateway/virtual-keys/{id}:revoke` | 已登录成员 / 服务账号 |
| `GET /usage/llm` | 总览、按时间/项目/Provider/路由组筛选 | tenant_admin/project_admin/member（各自范围） |
| `GET /usage/llm/members` | 按成员聚合请求、Token、成本、失败 | tenant_admin/auditor |
| `GET /platform/model-gateway/plugins` | 平台插件目录、摘要、签名、兼容性 | super_admin |
| `GET /model-gateway/plugins` | 本租户可用目录、启用状态和已发布扩展能力 | tenant_admin |
| `POST /model-gateway/plugins/{id}:enable` | 为租户启用审核插件 | tenant_admin（平台允许时） |
| `POST /model-gateway/plugins/{id}:disable` | 停止该租户的新请求使用插件，保留配置与历史数据 | tenant_admin |

上表均为控制面 `/api/v1` 下的建议资源，租户按已有 `X-OpenGent-Tenant` 规则解析。账户/后端分组/Token 管理按 §6 的能力扩展契约，敏感写操作做审计和幂等；耗时同步/授权初始化返回 Operation，不把后端管理 API 原样暴露。

Admin Web 已有 `config/model-providers` 页面（`ProvidersPage.tsx`、`ProviderDialog.tsx`）与租户用量页（`features/usage/UsagePage.tsx`）。新页面放在同一侧边栏分组下（`features/model-gateway/`、`features/llm-usage/`），现有供应商页保留并标注"单连接（代换 / 直接注入）"。Admin Web 提供两条接入流程，最终都发布到统一模型目录和路由组：

- **自有能力**：启用内置 OpenGent Provider → 选择供应商 → 填写上游 API Key 或完成企业 OAuth/设备码授权 → 验证账户/协议 → 发布模型与项目范围。管理界面不要求部署 Magpie 或输入 Magpie 管理地址。
- **外部插件**：启用 CLIProxyAPI/New API/Sub2API → 填写外部推理连接与可选管理连接 → 验证隔离/版本/能力 → 发现并发布模型 → 配置路由组与项目范围。不支持的外部管理项说明原因，引导管理员在外部平台配置后同步。

外部连接的管理通道（§6.1.1）：连接对话框有管理级别选择（选 `dedicated` 时给出警告并要求输入连接名确认后端只服务本租户）；详情页有"额度与用量（后端上报，不用于结算）"卡片、"外部账户"标签、能力徽标与"轮换推理 Key"；平台插件页按插件提供"允许专属管理"（默认关）。

页面增加供应商/外部连接、账户状态、路由组、插件、LLM 总览和成员明细；看板可按自有 Provider、三个外部插件及具体供应商/连接筛选。插件目录标明“一方内置”或“外部服务”，不把可选远端管理能力显示为自有能力已实现。请求抽屉只显示元数据和脱敏错误摘要，不显示 prompt、completion、凭据或工具参数；成员只需登录并选择可用模型。

## 9. 实施计划

### 阶段 0：决策、请求级账本与 Magpie 依赖 POC（先决）

阶段 0 拆成三个小 PR，按顺序合并。PR 1 与 PR 2 不需要外网，可以并行开发；PR 2 不读取正文，不依赖 PR 1 的决策。只有 PR 3 需要访问 GitHub 获取 Magpie 与三个外部项目的源码 / 镜像，**不把 Magpie 源码提交进本仓库**。

**PR 1 `docs/m6-l-decisions`：决策与需求同步（只改文档，无需外网）**

- 范围：把本方案中需要先拍板的规则落成决策与需求文本，供 §11 的评审逐条确认后合并。
- 修改文件：
  - `docs/design/decisions.md` 顶部追加两条：D-076"模型网关只在内存中读取固定白名单的协议元数据"（请求：`model`、`stream`；响应：`id`、`model`、`usage` 各 Token 字段、`stop_reason` / `finish_reason`；不保存、不记录其余内容，不做内容分析；部分取代 D-057 第 5 条的"不解析"）；D-077"自有模型网关以 Magpie fork 为内核，挂在 Gateway 代换监听器上，实例内身份沿用实例证书，虚拟 Key 推迟到实例外调用方（P1）"。
  - `AGENTS.md` §3.6 第二条：在"不记录、不保存、不解析"后补充 D-076 允许的元数据白名单与适用范围（只限模型网关路径，`/p/` 代换路径不变）。
  - `docs/design/prd-opengent.md`：§6.5 功能表"LLM 代理"行（P2 → M6 L，描述改为"凭据代换之上的路由组、账户池、外部 connector 与 Token 用量"）、§6.9 `llm_tokens` 指标、§17.1 M6 行、§18.2 增加已决问题（引用 D-076 / D-077）。
  - `docs/design/plan-m6-p2.md` 第〇节 L 行改为"进行中"，链接本 PR。
- 迁移 / 测试：无。
- 验收：产品负责人确认 §11 第 1–3 项；`docs/README.md` 的抬头规则检查通过（三行抬头、关联代码路径真实存在）。

**PR 2 `feat/m6-l-llm-request-ledger`：代换端点写请求级账本（服务端，无需外网）**

- 范围：现有代换路径（`/p/{供应商 ID}/…`）每个请求在响应结束后追加一条元数据事件，按小时汇总；归属租户 / 项目 / 成员（实例所有者）/ 实例 / 供应商 / `target_scope`。不读正文，Token 与费用列先为空（`usage_status=unknown`），由阶段 1 / 3 填充。成员维度的请求数、失败数与延迟从此可查。
- 修改文件：
  - 迁移 `server/internal/store/migrations/<时间戳>_llm_usage.sql`：`llm_usage_events`（§5.4 的列，Token / 费用 / 路由列可空；`(tenant_id, request_id)` 终态唯一、`(tenant_id, occurred_at)` 索引）与 `llm_usage_hourly`（`(tenant_id, user_id, project_id, instance_id, provider_id, model, period_start)` 唯一）；两表 `ENABLE` + `FORCE ROW LEVEL SECURITY`，策略与 `usage_events` 相同；写 down。
  - `server/internal/pkg/ids/ids.go`：登记 `lrq`（模型请求）与 `luh`（LLM 小时汇总）。
  - `server/internal/store/queries/llm_usage.sql`（新）：插入事件、小时汇总 upsert、按保留期清理，`WHERE` 一律带 `tenant_id`；`queries/instance_tunnels.sql` 的 `GetInstanceCredentialIdentity` 增加 `owner_id`、`target_id`。`make gen` 更新 `store/sqlc/`。
  - `server/internal/gateway/credential.go`：`Upstream` 增加 `ProjectID`、`UserID`、`TargetScope`；新增使用方接口 `UsageSink`（`RecordModelRequest(ctx, ModelRequestEvent)`）；`ServeHTTP` 在 `rp.ServeHTTP` 返回后以脱离请求取消、带超时的 ctx 记录事件（请求 ID、供应商、方法、协议路径类别、状态码、耗时、字节数、是否客户端中止），写入失败只记 `Warn`，不影响响应。
  - `server/internal/service/credential.go`：填充新字段（资源池判断复用 `InstanceOnPool`）。
  - `server/internal/domain/llm_usage.go`（新）：事件种类、状态与错误分类常量及校验。
  - `server/internal/service/llm_usage.go`（新）：`RecordModelRequest`（租户作用域写入）、小时汇总与清理（模式同 `service/usage.go` 的 `RollupUsage` / `PruneUsage`，由 River 选主节点周期执行）。
  - `server/internal/app/gateway.go`：注入 `UsageSink`；`server/internal/app/server.go` 在现有 `SetUsageRoller` 与 `PruneUsage` 旁接入 LLM 汇总与清理。
  - 文档（同 PR）：`docs/runtime/arch-gateway-auth.md`"模型凭据代换端点"一节（日志之外增加请求事件，列出字段）；`docs/runtime/spec-usage-metering.md` 增加"模型请求"一节（字段、保留期、与资源用量分开）。
- 不包含：OpenAPI 读取接口与 Admin Web 页面（阶段 3）；正文元数据提取（依赖 PR 1 的 D-076）。
- 测试：`gateway/credential_test.go` 表驱动覆盖成功、上游 5xx、上游不可达、客户端中止、`403` 拒绝（拒绝也记一条 `status=denied`，无 provider 解析时 `provider_id` 为空）；断言事件中没有请求 / 响应正文与任何请求头值；`UsageSink` 返回错误时响应不变。`service` 集成测试（`//go:build integration`）：跨租户读写 `llm_usage_events` / `llm_usage_hourly` 被 RLS 拒绝、汇总幂等（同一小时重跑不放大）、清理边界（30 天 / 13 个月，注入 `pkg/clock`）。
- 验收：`make gen` 无 diff、`make lint`、`make test`、`make test-int` 通过；在测试机（按 CLAUDE.md 的时段选择主机）跑一次 Claude Code 与一次 Codex 回合，`llm_usage_events` 出现带正确 `user_id`、`project_id`、`target_scope` 的行，`psql` 检查表中无正文字段。

**PR 3 `docs/m6-l-magpie-poc`：Magpie 依赖拆分 POC 与外部版本锁定（需要外网）**

- 范围：确认 §6.3 的改造边界可行，并把结论写回本方案；不向主仓库提交 Magpie 代码。
- 步骤（需要访问 `github.com`；按 local-e2e 的代理设置）：
  1. 在仓库之外的临时目录克隆 `yetone/magpie`，检出 §2.1 的 `48e59c5b8908`，同时记录上游当前 HEAD 与两者差异（是否有需要纳入的安全修复）。
  2. 列出可迁入的包（协议解析、供应商适配、路由 / 账户选择、usage 提取）与必须剥离的路径（`internal/gateway/capture.go`、`archive.go`、`lan.go`、`internal/usage/ledger.go`、本机配置、GUI）；用 `go list -deps`、`go mod graph` 与 `server/go.mod` 比对新增依赖、Go 版本与许可证（每个新依赖按 AGENTS.md §3.7 给出理由）。
  3. 在临时目录做一次最小试迁：以一个 API Key 供应商（Anthropic Messages）跑通"注入配置 + 凭据 → 流式调用 → usage 提取"，确认不需要本机文件与全局状态。
  4. 核对 CLIProxyAPI / New API / Sub2API 的固定提交是否仍可获取，并记录对应官方镜像的 digest。
  5. 由产品负责人在 GitHub 组织建立 fork 仓库（例如 `opengent7/magpie`，需要组织管理员权限），以固定提交为起点。
- 2026-10-21 结果：第 1–4 步已完成，结论写在 §2.1（上游 HEAD、镜像 digest）、§6.3.1–6.3.4（依赖拆分、对照表、剥离清单、试迁）与 §11 风险第 9–12 项；不需要新增 Go module，未追加决策。第 5 步**未执行**：需要组织管理员建立 `opengent7/magpie`，在此之前阶段 1 首个代码 PR 只含新写代码与 `meter` / `wire` 中少量迁入文件，来源以上游固定提交 SHA 标注，fork 建立后补记 fork SHA。（第 5 步已于 2026-10-21 完成：`opengent7/magpie` 已建立，见 §2.1 与 `UPSTREAM.md`。）
- 修改文件：只改本方案（§2.1 增加镜像 digest 与上游 HEAD；§6.3 改为具体的"上游文件 → `server/internal/modelgateway/<包>`"对照表与剥离清单；§11 更新风险）；如需新增依赖，在 `decisions.md` 追加一条。
- 测试：无入库代码；POC 的命令与结果写在 PR 描述中。
- 验收：对照表与依赖清单经评审；明确阶段 1 首个代码 PR 的范围（见下）。

阶段 1 的第一个代码 PR（PR 3 评审后确认范围，分支建议 `feat/m6-l-modelgateway-skeleton`）是"`server/internal/modelgateway` 契约包 + 元数据提取 + 网关路径骨架"，不接真实供应商：

- `modelgateway`：`og-model-gateway-plugin-v1` 的 Go 接口（native 与 connector 共用的 `Call` / `Health` / `ValidateConnection`、错误分类、`Upstream`、`UsageSink`）。
- `modelgateway/wire`：协议常量、`sse.go`、`request_bounds.go`、按协议写 OpenGent 错误。
- `modelgateway/meter`：§6.3.2 中标为"首个 PR"的 usage 提取（含上游 `sniff_test.go`），以及测试断言白名单之外的字段不会进入事件、日志与错误（D-076 的影响条款）。
- 代换监听器上的 `/m/{protocol}/…` 前缀与配置开关（默认关闭，关闭时 `/m/` 返回 404，D-077），Runtime Agent 回环端点的同名前缀；开关打开时暂时只返回 `501` 的统一错误。
- `LICENSE.magpie`、`UPSTREAM.md`、无真实凭据的 SSE fixture（`testdata/`）。
- 不包含：真实上游调用（`native`，第二个 PR）、路由 / 账户（第三个 PR）、迁移与 OpenAPI（阶段 1 第 2 步）。不新增 Go module。

**出口门**：PR 1 的决策获批；PR 2 上线后成员维度请求账本可用；PR 3 的源码归属、依赖、剥离清单与首批供应商明确；fixture 无真实凭据。

### 阶段 1：基于 Magpie fork 的自有 Gateway

1. 迁入并改造 §6.3 的 Magpie 核心与关联测试，放在 `server/internal/modelgateway/`，由 `server/cmd/gateway` 的代换监听器挂载（独立进程见 §11）；从依赖图剥离桌面 GUI、本机管理/配置和 JSONL 账本路径。
2. （2026-10-21 数据模型、sqlc、RLS、领域校验与管理接口已完成，见 §5、§8 的实施说明；同日 1e 完成 `runtimeagent.Expand` 按 T3 Provider 实例展开与 `domain/secret.go` / `Expand` 两处的模型变量保护：托管（代换或模型网关）时拒绝绑定并在启动时不注入，直接注入保留自带 Key，语义见 `docs/runtime/arch-platform.md`"模型供应商与模型网关"；插件目录 / 签名验证待做）建立 native 一方插件注册及平台目录、签名/摘要验证；新增自有供应商/账户与外部连接/model catalog/route group/revision 的迁移、sqlc 查询、RLS 和领域校验；调用方身份沿用实例证书（`CredentialService` 的两段查询），虚拟 Key 的 locator 留到 P1；沿用 Secret Box 并补凭据用途限制。放开 `model_providers` 之外的多连接：网关表本身允许同类型多条，`runtimeagent.Expand` 改为按 T3 Provider 实例展开而非按类型去重；同时在 `domain/secret.go` 的绑定校验与 `Expand` 合并两处保护模型地址 / 认证变量（§3.2）。
3. （2026-10-21 已完成：三个动作只授予租户管理员，§11 确认前项目管理员与审计员 403；`ModelUsageRead` 待阶段 3 接口使用；项目级用量动作未加）增加 `ModelGatewayManage`、`RouteGroupManage`、`ModelUsageRead` 等 authz 动作，并覆盖成员 403、跨租户 404、项目越权 404。
4. 将自有 Provider 的配置、API Key、OAuth/device-code、refresh/额度查询接入控制面和 Secret；替换全局账户池/缓存，验证租户隔离。外部账户管理留在阶段 2，不能用外部接口代替自有管理实现。
5. （2026-10-21 路由与 `/m/` 接线已完成：`modelgateway/route` 与 `gateway/modelgateway.go`，请求流程见 `docs/runtime/arch-gateway-auth.md`；账本 Token 与小时汇总合计见 `spec-usage-metering.md`，迁移 `20261021200000_llm_usage_tokens.sql`；同日阶段 1 遗留：路由组 `weighted` 策略可发布、账户级限额 `max_concurrency` / `max_rpm` 入库并按账户生效；同日调用前持久 attempt 已完成：`llm_attempts`（迁移 `20261021220000_llm_attempts.sql`，FORCE RLS、30 天保留），每次调用上游前写 `dispatching`、写入失败拒绝调用并返回 503，切换为同一 `request_id` 下的新尝试，最后一条与请求终态同一事务提交，`usage_rollup` 周期任务把超过 1 小时仍为 `dispatching` 的标为 `unknown`，口径见 `spec-usage-metering.md`；尝试级用量事件、企业订阅与自有镜像待做）复用并改造协议入口、流式与路由，实现实例证书身份校验（复用现有按实例限流）、`order` + 有界 failover 和调用前持久 attempt；至少打通自有 API Key Provider 与选定企业订阅。建立自有镜像与平台部署配置。

**出口门**：无需部署原版 Magpie 或任一外部平台即可经自有 Provider 完成真实调用；上游 Key 不进入 Runtime/客户端；租户隔离、Key 定位后作用域收敛、订阅刷新、流式中止、失败切换、崩溃未知状态及 Secret 用途限制有证据；所有写操作有审计。

> 2026-10-21 出口门进展：崩溃未知状态、失败切换的尝试记录、首字节后不切换与客户端中止的尝试终态已有测试证据（`gateway/modelgateway_attempts_test.go`；集成测试 `test/llm_attempts_integration_test.go` 覆盖手工插入 `dispatching` 后扫描为 `unknown`、跨租户 RLS 与清理边界）。真实调用、订阅刷新与自有镜像仍待做。（2026-10-25：经 `/m/` 的真实调用已有 live 验收；自有插件随 Gateway 镜像发布，不另建镜像；订阅刷新随订阅账户未实现（§11 第 4 项），见 §10“自有内核交付”“订阅 Provider”。）

### 阶段 2：三个外部插件与混合路由组

1. （2026-10-22 已完成进程内形态：`modelgateway/connector` 框架与 `connector/cliproxyapi`，三种协议、推理 Key 与管理通道分离、第一组外部 fixture、混合路由组切换与真实镜像冒烟，见 §6.4 的实施说明；worker 进程隔离、RPC 与资源限额待确认，见 §6.2）建立外部 connector worker 生命周期、RPC 和资源限额；先用 **CLIProxyAPI** 打通专用后端、推理 Key、三种协议及管理通道分离，建立第一组外部 fixture。
2. （2026-10-22 已完成数据通道：`connector/newapi`、`newapitest` fixture、混合路由组切换与真实 v1.0.0-rc.44 镜像冒烟，见 §6.4；上游错误文本日志为已知情况、已放行，见 §2.4；管理通道各项为 `unsupported`，见 §6.5）接入 **New API**，验证 Token/group/channel 映射、模型授权、quota/倍率归一及日志对账。
3. （2026-10-22 已完成数据通道：`connector/sub2api`，三种协议、推理 Key 与管理通道分离、`sub2apitest` fixture、混合路由组切换；管理能力在 manifest 中声明为 unsupported；真实镜像冒烟通过、按需部署（Compose profile / Helm `sub2api.enabled`）并放行，见 §2.4、§6.4）接入 **Sub2API**，验证 API Key/group/account 映射、订阅窗口、后端费用与成员归集。
4. （2026-10-22 契约部分已完成：`connector.Backend` 描述后端，数据通道、错误分类、取消 / 期限与 `X-OpenGent-Request-Id` / `X-OpenGent-Attempt-Id` 由框架统一实现；`Manifest.CapabilityStatus` 对未声明的能力返回 `unsupported`；New API / Sub2API 只需新增 Backend 与各自的 fixture）三个 connector 遵循统一的测试、目录、错误分类、取消/超时和 request/attempt 元数据契约；不能支持的外部管理能力标记 unsupported。开发可并行，按以上顺序联调。
5. 验证自有 Provider 与外部连接共同组成路由组，同一租户多个供应商/连接均可选；覆盖发布新 revision 时在途请求/continuation 仍使用旧快照、并发发布 409、旧版本保留与当前权限撤销。自有第二层扩展经改造、审核和隔离后开放；`smart/usage/pace` 不阻塞本期。

6. （2026-10-25 方案，§6.1.1、§6.4）外部 connector 管理通道，按以下 PR 推进：
   1. 文档：方案并入本文 §6.1.1、§6.4、§6.5、§8、§10；决定记入 `用户待确认下.md`。
   2. （2026-10-25 已完成，见 §6.1.1 末尾的实施说明）框架与 `inference` 级别：契约、内部端点 `/internal/model-gateway/manage`、管理凭据解析、带允许列表的管理客户端、能力接口；统一能力词表与级别（connector 版本提升、摘要重新生成、兼容性记录更新）；New API 令牌额度；Sub2API `/v1/usage` 与倍率；"额度与用量"卡片；fixture；冒烟测试。
   3. （2026-10-25 已完成，见 §6.1.1 末尾的实施说明）迁移：`management_scope`、身份与探测列；采集 `backend_trace_id`。
   4. （2026-10-25 已完成，见 §6.1.1 末尾的实施说明；级别探测在第 3 步）New API `self` 读取与级别探测；PAT 冒烟测试。
   5. （2026-10-25 已完成，见 §6.1.1 末尾的实施说明）`dedicated` 读取（平台开关、租户确认、唯一性检查）：CLIProxyAPI 凭据 / 额度；Sub2API 账户 / 分组 / 管理员用量；New API 渠道 / 分组；"外部账户"标签。
   6. （2026-10-25 已完成，见 §6.1.1 末尾的实施说明）对账报告（New API、Sub2API）：只给出差异报告，不更正账本。
   7. （2026-10-25 已完成，见 §6.1.1 末尾的实施说明）托管轮换推理 Key（Operation + River 任务、`managed_refs`、幂等命名 `opengent-<mgw>-<seq>`、版本门、审计）：CLIProxyAPI（dedicated）、New API（self，需要 reveal）；Sub2API 不支持。
   8. 暂缓（P2）：路由写入、账户启停、CLIProxyAPI OAuth。

**出口门**：自有 Provider 与三个外部插件分别有真实调用证据，对外声明的协议/管理能力逐格验收；一个通过不能代表其余。混合路由组可安全切换，流式/有状态请求不会误重放，停用任一外部插件不影响不依赖它的自有路由。

### 阶段 3：LLM 用量、成本与看板

1. 在阶段 0 PR 2 的请求级账本上，增加尝试事件、Token（按 D-076 的元数据白名单提取）与费用列的填充；`llm_usage_hourly` 增加路由组、费用口径维度，消费端按 event id 幂等聚合。
2. 记录租户、项目、成员、实例、调用方类型（P1 起含虚拟 Key）、路由组及 `revision_id`、后端连接/版本、request/attempt、模型、Token、延迟、状态和成本来源；账户/实际模型不可观测时留空。
3. 自有内核 usage hook 与三个外部插件分别归一用量；保存原始单位、费用口径、价格快照和来源，缺失为未知/未计价，后台日志只做关联对账。
4. 实现租户总览、按成员、项目、Provider、模型和路由组的查询；导出按权限分页，默认不导出敏感账户标识。
5. 做请求量、Token 和成本对账；验证调用前/调用后崩溃、重复上报、失败重试、跨小时更正、估算冲销与实际费用入账，以及原始事件清理后的更正边界。

> 2026-10-22 实施（服务端，Admin Web 看板在后续 PR；语义见 `docs/runtime/spec-usage-metering.md`）：
> - 第 1 步部分完成：目录条目 `price`（币种默认 USD，每百万 Token 的输入 / 输出 / 缓存读 / 缓存写价格，定点十进制）；Gateway 每次请求读取最终尝试所用条目的价格，终态事件写 `price_snapshot`（含目录条目 ID）、`cost_status = estimated`（`cost_source = catalog_estimate`，12 位小数）或 `unpriced`（没有价格、用量未知或缺少缓存价格，金额为空）。迁移 `20261022090000_llm_usage_cost.sql` 给 `llm_usage_hourly` 加路由组与 `cost_currency / cost_basis / cost_source / cost_status` 维度和 `cost_amount` 合计，汇总改为整小时“先删后写”，重跑与重复事件不放大。尝试级用量事件与失败尝试的费用未做。
> - 第 2 步：除虚拟 Key（P1）外的维度已在事件中；`cost_basis`、`raw_amount / raw_unit / conversion_rule_version` 暂为空。
> - 第 3 步未做：外部插件的后端计价、原始单位与对账（依赖各 connector 的 usage / pricing 能力）。2026-10-25：New API / Sub2API 的按需对账报告与 Sub2API 后端费用读取已实施（#272–#275，只出差异报告、不写账本）；后端计价入账与原始单位默认仍不做（D5）；2026-10-25 第 202 项：租户安全策略 `record_backend_cost`（默认关）开启后，`syncModelGatewayProviderBackendCosts`（与可选的周期同步）按后端请求 ID 把后端费用写入单独的 `llm_backend_costs`（`cost_source = backend`、原始单位与金额、被冲销的估算），只对租户管理员（`listLlmUsageBackendCosts`），不改变事件、小时汇总与成员可见的数字，测试 `TestModelGatewayBackendCosts`。
> - 第 4 步完成：`getLlmUsageOverview`、`getLlmUsageReport`（成员 / 项目 / 供应商 / 模型 / 路由组 / 日期，游标分页）、`exportLlmUsageReport`（全量 CSV，写审计，不含账户标识）、`getMyLlmUsage`；合计不受分页影响，费用与 requested/served model 对各角色可见。
> - 第 5 步未做：对账、跨小时更正与估算冲销。2026-10-25：外部路径的对账报告见第 3 步；跨小时更正、估算冲销与实际费用入账仍未做。
> - 2026-10-25 实施（尝试级用量与跨小时更正，迁移 `20261025150000_llm_attempt_usage.sql`，语义见 `docs/runtime/spec-usage-metering.md`）：第 1 步的尝试事件——失败切换中被替换的尝试在写终态的同一事务中追加尝试用量事件（`(tenant_id, request_id, attempt_id)` 唯一，归属从尝试记录复制，Token 与费用按该尝试的上游响应与成员价格），小时汇总增加 `attempt_count`，报表、CSV 与请求明细显示尝试数与失败切换用量（Admin Web 同步）。第 5 步的跨小时更正——账本行落在汇总不再自动重算的小时时写标记（`llm_usage_rollup_marks`，同一事务），汇总整小时重算（先删标记再读事件，并发写入不漏算），30 天保留期之外的标记只记 Warn 报告、不改写；重复上报、重试、跨小时与保留期边界有集成测试。第 3 步的后端计价入账与第 5 步的估算冲销、实际费用入账**不做**：§6.1.1“数据”第 4 项与产品决定 162、166（D5）规定后端上报的用量与费用不写入账本、不分摊到成员，只在租户管理员的外部连接页实时读取（已由 PR E.4–E.6 实现，标准 / 实际费用分列、原始单位与读取时间），账本只有目录估算一种口径（`cost_basis` 等列保持为空）；如需入账见 `用户待确认下.md` 第 202 项。与方案的出入：
>   - 尝试用量事件单独建表 `llm_attempt_usage_events`，不是 `llm_usage_events` 的另一种 `event_kind`：终态事件的唯一键 `(tenant_id, request_id)` 被上一版本的写入依赖，上一版本的汇总也会把同表的尝试事件当成请求（向前兼容一个版本）。
>   - 终态事件仍带最后一条尝试的 Token 与费用（不改为全部由尝试事件承担），只有被替换的尝试另写尝试事件；两者合计即全部尝试，不重复。
>   - 汇总仍是整小时重算而不是按事件应用增量：重算天然幂等，标记只决定重算哪些小时。
> - 出口门：总看板与成员聚合一致、重复事件不放大费用、事件与报表无正文（集成测试 `TestLLMUsageCostReport`、`TestModelGatewayRouting`）；30 天 / 13 个月保留沿用阶段 0 的清理。

**出口门**：总看板与成员聚合一致；重复 event 不放大成本；不存在 prompt/response 明文；原始事件 30 天、小时汇总 13 个月的保留策略有效。

### 阶段 4：T3Code 平台模式

1. 设置锁、禁止个人登录与模型选择限制已存在（§7）；本阶段只在需要时增加 descriptor 的 `opengent` 能力对象，并补网关模式的回归测试。（2026-10-22：服务端不依赖该对象，未做；t3code 后续项：① descriptor `opengent` 能力对象（2026-10-25 已完成，t3code#59：保留布尔 `modelGateway`，新增 `modelsManaged` 与 `modelGatewayStatus`，避免改变已发布字段的类型；`pending` 由控制面在网关专用模式下没有网关条目时下发 `T3CODE_OPENGENT_MODEL_GATEWAY=pending`）；② 平台模式回归测试：残留 `setupMode=managed` 的设置经 `applyPlatformProviderPolicy` 后走 `CodexDriver` 非 managed 分支、子进程环境不含 `ACCESS_TOKEN`、启动参数不含 `openai_token_sharing`；③ 运行中实例的模型列表热更新（2026-10-25 已完成：连接、账户、目录与路由组的写操作在同一事务中放入租户的 `capability_sync` 任务，任务推送能力后 `PUT /v1/models`；Runtime Agent 在只有模型列表变化时经 og-init `sync_models` 合并写入 T3 设置，T3 的设置监视推送给已连接的客户端，不重启；协议增减返回 `restart_required`；2026-10-25 第 219、220、239 项：租户策略 `model_gateway_restart_changes`（`on_next_start` 默认 / `warn` 实例警告 `model_restart_required` / `idle_restart` 空闲时系统重启），后两者推送带 `apply_removals`，被移除协议的模型立即从运行中的列表去掉，测试 `TestPutModelsApplyRemovals`、`TestModelGatewayRestartChangesPolicy`。测试 `TestPutModelsUpdatesModelListsWhileRunning`、`TestSyncCapabilitiesPushesGatewayModels`、`TestSyncModelsWritesOnlyProviderInstances`、`TestModelGatewayInstanceConfig` 与 t3code `serverSettings.test.ts`“broadcasts a platform model list rewritten on disk”）。）
2. （2026-10-21 1e 已完成模型目录与成员变量保护：租户安全策略 `instance_model_gateway` + 部署开关 + Runtime 报告 `model_gateway` 时，实例配置按协议下发网关条目，`customModels` 为项目可用的已发布路由组 slug；2026-10-22 决定策略开启时只走模型网关，没有可用路由组的协议不下发模型并写 `instance.warning`，不回退到模型供应商；部署未开启模型网关或 Runtime 不支持时同样不下发模型。2026-10-22 已完成其余服务端 / Runtime 部分：Codex `setupMode=existing` 与 managed 状态迁移见 §7.1 的实施说明；重启 / 排空生效：每个启动类操作（start、wake、restart = 排空 → 停止 → 启动、rebuild、restore）的 configure 阶段重新生成实例配置，路由组 / 策略 / 供应商的变更在下一次启动类操作生效，Gateway 侧的鉴权与路由每次请求查库、立即生效，生效矩阵见 `docs/runtime/arch-gateway-auth.md#撤销与生效时机`；Gateway 撤销校验：`/p/` 与 `/m/` 的第一段鉴权加入实例所有者的访问条件（账号、租户成员、项目成员、项目与租户状态，与访问实例相同），修复了成员停用 / 移出项目后实例在 `stopping` 排空期间仍能调用模型的问题）Runtime Agent 经既有 Agent adapter 把模型目录改为已发布路由组 slug（端点与占位凭据不变）；按 §7.1 显式设置 Codex `setupMode=existing` 并安全迁移残留 managed 状态；阻止成员环境密钥覆盖受管模型配置，处理迁移前冲突绑定，实现重启/排空生效与 Gateway 撤销校验。
3. 锁定平台模式下的 Add Provider、API Key、Base URL、CLI install/update、个人订阅登录和自定义模型入口；按授权目录实际过滤内置及自定义模型；保留本地模式原行为。
4. 增加断线、唤醒、证书取代、成员停用、项目移除、路由解绑和实例删除的负向流程。（2026-10-22 已完成服务端部分：集成测试 `TestModelGatewayRevocation` 对 `/m/` 与 `/p/` 覆盖实例停止 / 排空 / 休眠 / 唤醒 / 删除、证书取代、账号停用、租户成员停用、移出项目、项目归档、经管理接口停用成员与移出项目、路由组停用与项目移出路由组、供应商移出项目、Gateway 断线后恢复，拒绝的请求不到达上游并记 `denied`。客户端界面上的对应提示属于 t3code 后续项。）

**出口门**：成员登录后可以在不配置上游 Key 的情况下经路由组完成一次真实模型调用；实例停止 / 证书取代 / 路由解绑后请求立即被拒绝；Codex 的 managed 迁移、重复应用、重启/唤醒均走 existing 分支，无旧 Token Sharing 启动参数且原有会话/工作区数据保留；本地模式回归不依赖 OpenGent。

### 阶段 5：Admin Web 与发布

1. 在现有 `admin-web/`（已有壳层、`@opengent/sdk`、`config/model-providers` 与 `usage` 页面）中增加 `features/model-gateway/` 与 `features/llm-usage/`。
2. 先做 Provider/账户和路由组，再做插件目录和用量看板；每个列表实现加载/空/错误三态。
3. Playwright 分别覆盖自有供应商/API Key/企业订阅管理、三个外部插件连接配置、混合路由发布、成员免上游 Key 调用、撤销与成员用量；管理 OAuth 按支持能力逐项验收。
4. 自有 Gateway 镜像、配置迁移、升级/回滚和上游补丁同步进入平台发布检查；三个外部 connector 的兼容版本与不支持项明确展示。
5. 在 `docs/runtime/` 增加 Gateway 原理、管理员操作和用量语义；实现完成后把本计划移入 `docs/archive/` 或删除，并将稳定语义沉淀到 runtime 文档。

> 2026-10-22 阶段 5 进展（未归档本计划，剩余项见下）：
> - 第 1 步 **已完成**：`admin-web/src/features/model-gateway/`（连接、账户、模型目录与价格、路由组、成员、可用项目、发布与发布版本）；LLM 用量看板放在 `features/usage/`（“用量 → 模型用量”标签，`LlmUsagePage`），没有单独建 `features/llm-usage/`。
> - 第 2 步 **已完成**（2026-10-24）：供应商 / 账户、路由组与用量看板已做，列表均有加载 / 空 / 错误三态；插件目录：服务端 `modelgateway/catalog`（manifest + 兼容性记录、构建期摘要 `digests_gen.go`、启动校验 fail closed）、平台登记表与租户启用表（迁移 `20261024010000_model_gateway_plugins.sql`，外部 connector 默认不启用、已有连接的租户迁移时记为启用）、§8 的目录与启停接口、停用插件的成员在路由中跳过（`denied` / `plugin_disabled`）；Admin Web 租户区“配置 → 模型网关插件”（卡片：一方内置 / 外部服务、版本、摘要、能力与不支持原因、锁定版本、已知情况、二次确认的启用 / 停用）与平台区“模型网关插件”（允许 / 禁止，禁止需输入插件标识），Vitest 与 mock Playwright 用例。语义见 `docs/runtime/arch-model-gateway.md`“插件目录”。
> - 第 3 步 **部分完成**：mock API 的 Playwright `admin-web/e2e/model-gateway.spec.ts`（`e2e/mockModelGateway.ts`）覆盖自有连接 + API Key 账户（保存后不再显示明文、轮换不回显、响应中不含明文）、带价格的目录条目、外部连接（CLIProxyAPI，推理凭据只显示末 4 位、账户只读）、混合路由组（自有 + 外部成员）保存草稿 → 发布 → 发布版本快照、租户策略 `instance_model_gateway`、模型用量（各可见角色按币种分列的估算费用；审计员无资源用量标签）、非管理员不能进入模型网关页面。成员免上游 Key 的真实调用由 `e2e-live/member-model-gateway.spec.ts`（`E2E_MODEL_GATEWAY=1`，经 `/p/` 与 `/m/` 各一次真实回合，见 `docs/runtime/ops-deploy-compose.md`）覆盖；撤销由服务端集成测试 `TestModelGatewayRevocation` 覆盖。**待做**：企业订阅（OAuth / 设备码，服务端未实现）、New API 与 Sub2API 连接的单独用例（与 CLIProxyAPI 同一对话框，未单列）、撤销与成员用量的浏览器端流程、管理 OAuth 按能力逐项验收。
> - 第 4 步 **部分完成**（2026-10-22）：平台 Helm Chart 增加 `modelGateway.*`（`enabled` 下发给控制面与 Gateway，其余只给 Gateway；打开但没有 `tunnel.credentialPublicAddr` 时渲染失败，`scripts/package-charts.sh` 发布时检查）；模型网关进入平台发布检查（`docs/runtime/ops-deploy-helm.md`“发布检查：模型网关”：随 Gateway 镜像发布与 `UPSTREAM.md` 同步记录、配置默认值、迁移顺序与滚动升级期间旧版本小时汇总失败、关闭开关 / down 迁移回滚、外部 connector 锁定版本与已知情况）；Admin Web 在外部连接的新建 / 编辑对话框与详情页显示锁定版本、`unsupported` 管理能力与已知情况（2026-10-22 起三者已放行，原 BLOCKED 提示改为已知情况说明）（静态表 `features/model-gateway/connectorCompat.ts`）。连接测试 `:test`（2026-10-22）：经 Gateway 代换监听的内部端点 `/internal/model-gateway/test`（只接受控制面证书）执行，Admin Web 连接列表与详情页有"测试连接"按钮；Compose 与 Helm 为控制面配置 `tunnel.credential_addr`（Helm 经集群内的 `gateway-control` Service 的 8446 端口）。模型发现（2026-10-22）：`GET …/upstream-models` 经同一监听的 `/internal/model-gateway/models`，四个插件的 `models` 能力为 supported；Admin Web 模型目录“添加模型”对话框有“从上游获取”，列出上游模型供选择填入后端模型。模型目录定期同步（2026-10-23）：连接可开启定期同步与上游下线自动停用，River 周期任务按 `model_gateway.model_sync_interval` 同步，Admin Web 连接对话框有两个开关、详情页有“模型同步”卡片（上次结果、立即同步、可添加的上游模型一键带入“添加模型”）、目录显示自动停用原因（§6.4）。**仍待做**：外部连接的管理通道（只读账户、用量、费用）未实现；Sub2API 真实冒烟 `NOT RUN`（待合规确认）；三个外部后端的正文日志问题仍为 `BLOCKED`（§2.4）；BLOCKED 只是展示，服务端不拒绝路由。
> - 第 5 步 **已完成**：稳定语义已合并到 `docs/runtime/arch-model-gateway.md`（原理、数据模型、请求流程、路由 / 切换 / 粘连、外部 connector 与发布状态、实例接入、撤销、账本与费用、运维），`arch-gateway-auth.md`、`arch-platform.md`、`spec-usage-metering.md`、`guide-admin-tenant.md` 改为指向它；本计划在第 3、4 步与阶段 1–3 的剩余项完成后再归档。

## 10. 验收矩阵与发布门

| 边界 | 必须证据 | 状态规则 | 当前状态（各行注明日期，最近 2026-10-25） |
| --- | --- | --- | --- |
| 自有内核交付 | Magpie upstream/fork SHA、派生源码同步记录、OpenGent 镜像、租户隔离、升级/回滚、无原版服务依赖 | 自有 Provider × 派生版本 × 协议逐格验收；上游测试通过不能代替 OpenGent 验收 | 部分：上游 / fork SHA 与同步记录在 `modelgateway/UPSTREAM.md`，租户隔离与无原版服务依赖有测试，`/m/` 真实调用有 live 验收；镜像（随 Gateway 镜像，无独立镜像）、配置、迁移顺序与升级 / 回滚已进入发布检查（`docs/runtime/ops-deploy-helm.md`）；升级 / 回滚 2026-10-24 实测 `PASS`（`scripts/verify-model-gateway-upgrade.sh`，真实 server / gateway 二进制 + 临时 PostgreSQL + 假上游）：模型网关迁移之前的版本 → 当前 main 的启动迁移与旧数据核对、开关默认关闭时 `/m/` 404 与 `/p/` 正常、打开后 `/m/` 调用与账本 / 小时汇总、旧唯一键版本在滚动窗口内汇总失败且不写入、回滚 A（关闭开关，再打开即恢复）、回滚 B（`goose down-to` 到两个旧版本并运行对应二进制）与再次升级；实例身份为写库的实例行 + 真实注册换取的实例证书，Helm `helm upgrade` / 多副本与真实 Runtime 的配置下发 2026-11-05 实测 `PASS`（见下文发布门 2026-11-05）；外部 connector 在 Helm 部署上未单独实测（三个外部后端的真实上游推理已在 Compose 部署上 `PASS`，Gateway 代码相同）。发现跨越 `20261023150000_custom_images` 的滚动窗口内旧版本读取套餐配额的接口 500（与模型网关无关，`用户待确认下.md`） |
| 三个外部插件兼容性 | CLIProxyAPI、New API、Sub2API 各自固定 SHA/镜像、fixture 与真实联调 | 按外部平台 × 版本 × 协议分别标记；尚未实测均为 `NOT RUN` | 部分：三者固定版本与 fixture 齐全；CLIProxyAPI v8.0.36、New API rc.44、Sub2API 0.2.16 均以假上游完成真实镜像冒烟 `PASS`；三者已放行成员流量（上游错误文本写入后端日志为已知情况，产品负责人 2026-10-22 接受）。真实上游推理 2026-10-25 `PASS`（家用测试机，锁定镜像；后端的上游是真实 Anthropic 供应商（Messages）与真实 OpenAI 兼容供应商（Chat / Responses），Key 只经 0600 文件与请求体交给后端，结束后删除容器与数据卷）。connector 级（`TestReal{CLIProxyAPI,NewAPI,Sub2API}UpstreamInference`，`connector/realupstreamtest`）：每个后端 2 个模型家族 × 3 种客户端协议 × 流式 / 非流式 × `conversion=opengent|backend` = 24 格，断言 200、回答含要求的词、用量完整（输入 / 输出 Token > 0、`Complete`），connector 日志与调用结果中没有正文标记与 Key——CLIProxyAPI 24/24 `PASS`；New API 23 `PASS` + 1 `KNOWN`（OpenAI 渠道上 Messages 客户端流式、`conversion=backend`：上游在 `finish_reason` 之后用 `choices` 不为空的分块报告用量，New API rc.44 的 OpenAI → Claude 流转换就不写 `message_stop`，OpenGent 按流完整性记 `upstream_stream`、用量 `partial`；`conversion=opengent` 通过）；Sub2API 24/24 `PASS`（openai 平台分组需打开 `allow_messages_dispatch`，否则 Messages 客户端在 `conversion=backend` 下得到 403 `permission_error` → `auth`；打开前该 2 格 `FAIL`。验收时该成员整体冷却 30 分钟、连带阻断 Chat / Responses，2026-10-25 起按确认事项 194 的默认做法改为外部连接的 403 只冷却“成员 × 后端收到的协议”（`route.Candidate.ProtocolScope`），401 仍冷却整个成员；单元与 Host 级测试 `TestProtocolScopedRefusal`、`TestModelGatewaySub2APIForbiddenScopedToProtocol`。New API 的 `message_stop` 情况、本项与 CLIProxyAPI 未配置模型的 400 已写入兼容性记录（`messages_stream_missing_stop`、`messages_dispatch_disabled`、`unknown_model_bad_request`；connector CLIProxyAPI 1.3.1、New API 1.4.1、Sub2API 1.2.1），Admin Web 连接对话框与详情页读插件目录显示）。错误映射：CLIProxyAPI 未配置的模型 400 `model_not_found` 与上游不存在的模型（上游 400 透传）→ `bad_request`；New API 无渠道 503 → `upstream_http`（可切换）、上游 400 → `bad_request`；Sub2API 两类分组的上游 400 → `bad_request`；均在首字节之前。Host 级（`server/test` `TestModelGatewayRealExternalUpstream`：真实控制面 + Gateway `/m/` + PostgreSQL，三个后端各一个外部连接与路由组，Anthropic 家族、成员协议 Messages）：3 后端 × 2 种 conversion × 3 种协议 × 流式 / 非流式 = 36/36 `PASS`，账本 36 条 `succeeded` / `complete`、各一次尝试；Gateway 日志与数据库全部 98 张表中没有正文标记、占位凭据与 Key。后端侧核对：三个后端的标准输出、New API 的 SQLite（含 WAL）、Sub2API 的 PostgreSQL（`pg_dump`）与 Redis 中没有正文标记与 OpenGent 的关联 ID；上游错误文本照旧出现在 New API 与 Sub2API 的标准输出及 Sub2API 的 `ops_system_logs`（已知情况），CLIProxyAPI 对上游 400 只有访问日志行。真实 Responses continuation 2026-10-25（`server/test` `TestModelGatewayRealExternalContinuation`，默认跳过；家用测试机锁定镜像，后端上游为真实 OpenAI 兼容供应商，每个后端两个渠道 / 账户指向同一供应商、经只记录渠道与字段是否存在的转发代理）：CLIProxyAPI 不透传（Responses → Chat，回复 ID `chatcmpl-…`，继续 200 但不含上下文，两渠道轮询；`codex-api-key` 上游强制 `store: false`）；New API 与 Sub2API 透传 `store` / `previous_response_id`、继续能用到上下文，但不保证同一渠道 / 账户（New API 无 `prompt_cache_key` 时继续落到另一渠道、亲和 1 小时、绑定渠道停用后改发；Sub2API 按响应 ID 粘滞 1 小时、账户不可调度时改发）——三者都不声明 `responses.continuation`（兼容性记录 `responses_continuation_unsupported`，connector 1.3.2 / 1.4.2 / 1.2.2），修复前 OpenGent 照样登记并发往后端；修复后经 Gateway `/m/`：3 后端 × 2 种 conversion × {store=true 非流式 / 流式新请求 200 且不登记、继续它们 `400 CONTINUATION_EXPIRED` 无尝试、此前的外部绑定 `400 CONTINUATION_UNSUPPORTED` 无尝试} = 30/30 `PASS`，日志与 98 张表无正文、响应 ID、Key。`NOT RUN`：真实订阅（OAuth）账户、上游 429 / 5xx 与流中断的真实复现 |
| 管理能力 | accounts/routes/OAuth/token/usage/pricing 各操作的鉴权、最小范围、配置漂移和幂等 | 明确 `unsupported`；仅能推理不算管理集成完成 | 部分（2026-10-25）：方案已定（§6.1.1）；框架与 inference 级别已实施——New API `quota.read`、Sub2API `quota.read` / `usage.read` / `pricing.read`（假后端 fixture、单元与集成测试；允许列表、熔断、版本门、跨租户 404 / 非管理员 403、审计只有分类与数量、结果不进入账本）；真实镜像冒烟 2026-10-25 `PASS`（家用测试机，锁定镜像）：`TestRealNewAPIManagementSmoke`（有限 / 无限令牌的额度点数与过期时间、`X-New-Api-Version` 为 v1.0.0-rc.44 无警告、删除的令牌 → `management_forbidden`）、`TestRealSub2APIManagementSmoke`（经推理 Key 调用一次 Messages 后读取钱包余额、今天 / 全部合计与按模型统计（标准 / 实际费用分列）、倍率；公开设置报告 0.2.16 无警告；错误 Key → `management_forbidden`）；连接的管理级别与 self 级别探测已实施（PR E.3：New API PAT 读 `/api/user/self` 比对 `external_scope_ref`，拒绝管理员 PAT；集成测试 `TestModelGatewayManagementScope`）；New API 的 self 级别读取已实施（PR E.4：钱包、用量聚合与最近的消费日志（按 request_id 对上 `backend_trace_id`）、价格、分组与模型；允许列表、丢弃字段的标记测试、403 只熔断单项操作）；真实镜像冒烟 2026-10-25 `PASS`（家用测试机，锁定镜像 `calciumion/new-api:v1.0.0-rc.44@sha256:67bf2716…`，渠道上游为测试进程里的假服务）：`TestRealNewAPIManagementSmoke` 的 self 级别——root 建渠道与普通用户并加额度，该用户会话登录、经 `POST /api/verify` 密码验证后创建个人 scope 的 PAT；级别探测读到该用户（root 的 PAT 为特权）、钱包额度、经 connector 的一次调用按 `X-Oneapi-Request-Id` 在 `/api/log/self` 中对上（请求 ID、模型、分组、Token 与额度一致）、约 5 分钟后 `/api/data/self` 的聚合（范围合计、每日、按模型）出现这次调用、分组与模型、价格（2 个分组倍率、1 个模型），只有 `profile:read` 的 PAT 读用量 403 → `management_forbidden`、读分组照常，结果中没有日志正文、IP、用户名与令牌名；dedicated 级别已实施（PR E.5：平台开关、租户确认、平台自带 Sub2API 排除、跨租户唯一性检查；CLIProxyAPI 账户 / 额度水位 / 请求数，Sub2API 账户 / 分组 / 管理员用量请求明细，New API 渠道与全局用量 / 分组；假后端按源码模拟管理鉴权（CLIProxyAPI bcrypt / 环境变量密钥、远程管理关闭 403、连续 5 次失败封禁；Sub2API `x-api-key` 与 423；New API 管理员 PAT 的 scope 与角色），集成测试 `TestModelGatewayDedicatedManagement`）；真实镜像冒烟 2026-10-25 `PASS`（家用测试机，锁定镜像）：`TestRealCLIProxyAPIManagementSmoke`（`MANAGEMENT_PASSWORD`，两个假 OAuth 凭据文件：账户脱敏、额度水位、请求数、`X-CPA-VERSION` 为 v8.0.36；错误密钥在本地暂停后后端未封禁）、`TestRealSub2APIDedicatedSmoke`（Admin API Key：探测分组、账户、分组、管理员用量中按 `X-Client-Request-ID` 对上一次调用、费用分列；错误 Key → `management_forbidden`）；New API 的 dedicated 2026-11-05 真实镜像 `PASS`（见下文发布门 2026-11-05）；对账报告已实施（PR E.6：New API self / dedicated 与 Sub2API dedicated 的后端记录分页读取、`domain.Reconcile` 逐条比对，账本只读；假后端分页 / 截断 / 范围 / 标记测试，集成测试 `TestModelGatewayReconciliation`（一致、后端缺失、OpenGent 缺失、Token 不一致、无请求 ID、未计费失败、其他连接，账本行与内容不变，成员 403、跨租户 404、审计只有计数）与 `TestModelGatewayDedicatedManagement` 的 Sub2API 对账）；真实镜像冒烟 2026-10-25 `PASS`（家用测试机，锁定镜像）：`TestRealNewAPIManagementSmoke` 的 self 级别读最近一小时的消费日志，经 connector 的一次调用按 `X-Oneapi-Request-Id` 与一条账本尝试对上（matched 1），`TestRealSub2APIDedicatedSmoke` 读分组的管理员用量，按 `X-Client-Request-ID` 对上（matched 1，美元费用可比）；托管轮换推理 Key 已实施（PR E.7：CLIProxyAPI 的 `access.api-keys` 带 `If-Match`、New API 的令牌新建 / 读出 / 删除，假后端按源码模拟 ETag / 412、异步重新加载与 PAT scope（含 `api_key:reveal`），Gateway 单元测试覆盖中途失败——推理探测不通过、ETag 一直漂移、Key 被手动修改、版本不同、没有 reveal、找不到当前 Key——都保持旧 Key 并清理新 Key，删除旧 Key 失败为成功带警告且下次清理；集成测试 `TestModelGatewayKeyRotation`（202 + 操作、River 任务、409、成员 403、跨租户 404、只写登记过的对象、新 Key 只以密文存在、账本不变、审计）与迁移测试 `TestModelGatewayManagedRefsMigration`）；真实镜像冒烟 2026-10-25 `PASS`（家用测试机，锁定镜像）：`TestRealCLIProxyAPIRotationSmoke`（`X-CPA-VERSION` 为锁定版本；过期的 `If-Match` 412 且不写入；新 Key 在约 12 ms 的异步重新加载后可用、其他 Key 原样保留，删除后旧 Key 被拒绝，再删一次不写入）、`TestRealNewAPIRotationSmoke`（普通用户经会话与安全验证创建两个 PAT：有 `api_key:reveal` 的探测得到 `tokens.issue`、没有的不得；新令牌沿用旧令牌的分组、额度与有效期并能列出模型，旧令牌删除后被拒绝；没有 reveal 的 PAT 新建后读 Key 403、新令牌被清理）；路由写入、账户启停与 OAuth 待 P2 |
| API Key Provider | 测试 Provider 的真实请求、Token 和价格对账 | 只跑 mock 不算真实 Provider PASS | 部分：自有 API Key 连接经 `/m/` 的真实模型回合（live 验收）已跑；价格对账（目录估算 vs 供应商账单）未做 |
| 订阅 Provider | 管理员 OAuth/device-code 完成、refresh、quota/reset、条款确认 | 供应商不可用是该 cell `BLOCKED`，不改路由绕过 | 待做：OAuth / 设备码账户未实现（§11 第 4 项，首批只做 API Key） |
| 路由组 | 跨插件切换、重试上限、流式中止、无候选；A→B 发布后旧 continuation 仍到 A、新请求到 B，并发发布 409、快照保留/清理 | 每个策略单独标 PASS/FAIL；撤销 A 的权限后旧 continuation 必须拒绝，不能回退 B | 部分：`order` / `weighted`、跨插件切换、尝试上限、首字节后不切换、无候选、并发发布 409、发布快照有单元 / 集成测试与 Admin Web 用例；continuation 粘连到旧版本与撤销后拒绝旧 continuation 2026-10-25 已实施（D-085）：集成测试 `TestModelGatewayContinuation`（A→B 发布后旧 continuation 仍到 A 且链式继续仍在旧版本、新请求到 B、并发发布一个 409、撤销 A 的连接 / 账户 / 项目范围 / 路由组后 403 且不回退到 B、恢复后可继续、其他实例 / 租户 / 成员 / 项目 / 虚拟 Key 的绑定不可用、过期 400 并被清理、`store: false` 不登记、连接改指向其他后端终止绑定、尝试的 `continuation` 与版本、数据库与日志无响应 ID 原文）与迁移测试 `TestModelContinuationBindingsMigration`。真实 Responses 上游 2026-10-25 `PASS`（`server/test` `TestModelGatewayRealContinuation`，默认跳过；真实 OpenAI 兼容供应商（中继，`gpt-6-luna`）为自有连接 A、成员协议 Responses，本地假上游为连接 B，真实控制面 + Gateway `/m/` + PostgreSQL，15/15）：该供应商支持 `store: true` 与 `previous_response_id`，响应 ID 425 字符；非流式 / 流式回复登记绑定、账本 `backend_request_id` 只存哈希；继续请求 200 且回答复述上一轮要求记住的词，尝试 `continuation=true`、与原回复同一版本；A→B 发布后新请求到 B，旧 continuation 及其链式继续仍到 A（版本 1）；停用 A 后非流式 / 流式 continuation `403 CONTINUATION_REVOKED`（`denied`、无尝试、B 未被调用），恢复后可继续；随机 ID 与改动一个字符的真实 ID `400 CONTINUATION_EXPIRED`；读到 `response.completed` 即断开的客户端（#277）账本 `succeeded` / `complete`；Gateway 日志与全部 98 张表中没有正文标记、响应 ID 原文、占位凭据与 Key。外部后端上的真实 continuation 2026-10-25 已验收：后端不保证账户粘滞，外部连接默认不提供有状态能力（不登记绑定，见“三个外部插件兼容性”与 §5.2 末尾；New API / Sub2API 连接确认 `single_upstream_account` 后登记，第 195 项）。2026-10-25 第 189 项：发布版本的列表与详情返回仍有效的绑定数 `active_continuations`（只有计数），Admin Web“发布版本”表显示；第 191、195 项的集成测试 `TestModelGatewayContinuationSwitches`（默认拒绝 / ignore 后按绑定继续、外部连接默认不登记 / 确认后登记且调用方隔离、哈希、TTL、模型名与撤销与自有连接相同 / 撤销确认后 `CONTINUATION_UNSUPPORTED`、计数不含过期绑定、非管理员 403、跨租户 404） |
| 插件安全 | 一方制品与外部插件签名/摘要、扩展与 connector 沙箱、出站白名单、超时、崩溃恢复、无跨租户 Secret | native 与外部插件都不能绕过 Host 授权；任一越权为发布阻塞 | 部分（2026-10-24）：插件目录与 manifest 摘要已实现（构建期生成、控制面与 Gateway 启动时校验，不一致拒绝启动；单元测试覆盖篡改 manifest / 兼容性记录 / 缺少摘要），平台允许 / 禁止与租户启停经 Host 每次请求校验（集成测试 `TestModelGatewayPluginCatalog`：停用后成员被跳过、无候选时 `plugin_disabled`、连接写入被拒、平台禁止、非管理员 403、跨租户 404、审计）；签名未做（插件随平台镜像发布，D-082）；connector 在 Gateway 进程内（`用户待确认下.md`），出站白名单由部署网络承担；跨租户 Secret 隔离有集成测试 |
| 实例身份 | 证书取代后旧证书立即被拒、实例停止后拒绝、跨租户实例 ID 与供应商 / 路由组拼接、资源池实例只走代换 / 网关 | 每次请求校验，不缓存凭据（D-059） | 完成：证书取代、实例停止、所有者访问条件、跨租户拼接与资源池只走代换 / 网关有集成测试（`TestModelGatewayRevocation`、`TestCredentialSubstitution`） |
| 虚拟 Key（P1） | 受限 locator→tenant RLS；未知 ID、正确 ID+错误 secret、跨租户 ID/secret 拼接、伪造租户头、定位后撤销竞态、数据库连接作用域复用、轮换与旧 Key 失效 | locator 不认证；后续租户查询不带 platform scope；失败不泄露租户/Key 是否存在 | 完成（2026-10-24）：集成测试 `TestModelVirtualKeys`（`server/test/`）覆盖未知 ID、正确 ID + 错误 secret、跨租户 ID / secret 双向拼接、伪造租户头（归属不变）、定位与校验之间吊销与删除（包装 Store 在平台作用域事务后执行吊销）、作用域只有一次平台定位 + 一次租户校验、单连接连接池上认证后无残留平台作用域且无作用域 / 其他租户读不到 Key、轮换后旧 Key 立即失效、策略关闭 / 过期 / 移出项目 / 项目归档 / 成员停用 / 管理员吊销后拒绝，统一 401；`TestModelVirtualKeysMigration`（RLS、只追加、回退）；单元测试覆盖令牌格式、恒定时间比较、有效期规则与拒绝原因 |
| 多租户 | API/RLS/缓存/usage、自有账户池/refresh 与外部 Token/group/account 跨租户负向测试 | 跨租户资源必须 404；未验证共享隔离的执行单元使用租户专用边界 | 完成（2026-10-25；订阅账户的 refresh 随订阅 Provider 未实现，见“订阅 Provider”行）：API / RLS / 路由状态 / 用量的跨租户负向测试已有；外部管理通道的跨租户 404 与 dedicated 唯一性检查见 `TestModelGatewayManagementReads`、`TestModelGatewayDedicatedManagement`、`TestModelGatewayReconciliation`、`TestModelGatewayKeyRotation`。按外部 Token / group / account 逐项的负向测试 `TestModelGatewayExternalTenantIsolation`：两个租户配置相同的后端地址、推理 Key、管理 Key、`external_scope_ref`、`backend_route_ref` 与模型 slug——租户 B 的管理员对 A 的连接 / 账户 / 目录条目 / 操作 / 路由组 / 发布版本 / 虚拟 Key 的 38 个接口都与不存在的 ID 相同（404，消息相同），列表不含 A 的对象且 A 的对象未被改动；路由组成员与虚拟 Key 引用 A 的连接 / 路由组与引用不存在的 ID 同为 400；B 的行引用 A 的连接或操作被外键拒绝；以 B 的租户解密 A 的推理 / 账户 / 管理凭据、读取连接、轮换状态与托管对象一律当作不存在；经同一 Gateway 的虚拟 Key 只到本租户的连接，同一外部 Token 在 A 上的 403 冷却不影响 B，上游给两个租户同一响应 ID 时绑定按租户分开，尝试与账本只归属调用方租户。发现并修复两处：管理熔断的条目上限是全局的（一个租户写满 4096 条会清空所有租户的熔断，`gateway.TestManagementBreakerTenantBound`，改为按租户计）；托管对象对操作的外键只有 `operation_id`（迁移 `20261025113000`，改为 `(tenant_id, operation_id)`，`TestModelGatewayManagedRefsTenantFKMigration`）。已知限制：同一外部 Token 配在两个租户时，一个租户的托管轮换会在后端删除另一个租户也在用的 Token（不做跨租户比对，`用户待确认下.md` 第 211 项）|
| 用量与成本 | 自有与三个外部路径逐一对账、调用崩溃、成员归属、费用口径、跨小时更正、未知/未计价、30 天/13 个月保留 | 日志不重复入账；费用口径不混加；缺失数据不显示 0 | 部分：自有路径终态事件、调用崩溃 `unknown`、成员归属、按币种估算费用、30 天 / 13 个月保留已实现并有测试；外部路径对账：New API（self / dedicated）与 Sub2API（dedicated）的按需对账报告已实施（#275，`TestModelGatewayReconciliation`，真实镜像冒烟各对上 1 条），CLIProxyAPI 不在对账范围内；尝试级用量（被替换尝试的尝试用量事件，计入尝试数、Token 与费用，不增加请求数）与跨小时更正（落在已汇总旧小时的账本行触发整小时重算，30 天保留期之外只报告）已实施（迁移 `20261025150000_llm_attempt_usage.sql`，`TestLLMUsageAttemptUsageAndFailover`、`TestLLMUsageCrossHourCorrection`、`TestLLMAttemptUsageRLS`）；后端上报的实际费用按产品决定 162、166 不入账（只在外部连接页分列口径与原始单位实时显示），因此没有估算冲销、后端计价入账与 `cost_basis` 多口径，见 `用户待确认下.md` 第 202 项；2026-10-25 第 202 项：租户开启 `record_backend_cost` 后可把后端实际费用单独记录（`llm_backend_costs`，只对租户管理员，冲销对应请求的估算，事件与汇总不变，`TestModelGatewayBackendCosts`） |
| T3 平台模式 | 登录、调用、唤醒、停用、设置锁、路由组 slug 目录与重载；Codex managed→existing 后 Gateway 生效，旧 ACCESS_TOKEN/官方 Token Sharing 参数不进入进程，会话/工作区保留 | 真实 Web/Electron 平台流程分别记录；继续使用原有 ProviderDriver | 部分：服务端 / Runtime 的设置锁、路由组 slug 目录、Codex managed → existing 迁移有测试，Web 平台流程有 live 验收；描述符 `opengent` 能力对象与模型列表热更新 2026-10-25 真实 Runtime 验收 `PASS`（家用测试机 Docker 目标，平台与 Runtime 按 #302 构建，t3code 制品 `1e2b40397a`；成员 Web，真实 OpenAI 兼容供应商作为自有连接）：① 网关专用且没有路由组时描述符为 `modelGatewayStatus: pending`（`modelsManaged: true`、`modelGateway: false`），发布路由组并重启后为 `ready`；② 运行中新增同协议路由组、再改名（`model_slug`）并发布，约 3 秒内出现在已连接成员 Web 的模型选择器中（Codex 与 Claude 两个 Provider 实例都更新，旧名消失），推送结果 `restart_required=false`；进行中的 Codex 回合（等待 75 秒的工具调用）未中断，在同一线程完成，T3 进程（PID 与启动时间）不变，之后用改名后的模型新建线程完成真实回合；③ 发布第一个路由组（pending → ready，协议增加）与停用全部路由组（协议移除）都返回 `restart_required=true`，运行中的模型列表与 T3 进程不变，重启后生效。（第 219、220、239 项确认为默认，另可由租户策略 `model_gateway_restart_changes` 改为提醒成员或空闲时重启，并立即去掉被移除协议的模型；第 238 项改名立即生效，Admin Web 改名时提示会话需重新选择模型）验收中发现：网关专用模式暂无模型时实例没有可用 Provider，输入框显示上游的“No provider available / Enable a provider in Settings”，t3code#59 的提示不出现，已由 t3code#60 修复（#302）。验收用例未入库（`用户待确认下.md` 第 240 项）。Electron：2026-10-25 打包桌面端真实验收 `PASS`（家用测试机 Debian 12 容器、Xvfb，`OPENGENT_REMOTE=1` 打出的 Linux x64 AppImage，Docker 目标平台按 main 构建，t3code 制品 `1e2b40397a`，真实 OpenAI 兼容供应商作为自有连接，`admin-web/e2e-live/member-desktop-gateway.spec.ts` 连续两次 4/4）：系统浏览器登录（Chromium 完成 `/admin/native-login`，`opengent://` 回调经 `gio open` 交给应用登记的 URL 处理项，第二个实例转交给已运行的应用）；实例列表；进入实例时描述符 `capabilities.opengent` 为 `{modelGateway: true, modelsManaged: true, modelGatewayStatus: "ready"}`，Codex 与 Claude 的模型选择器都列出路由组，经 `/m/` 完成真实回合（账本只有 `model_gateway` 行）；保持连接时发布第二个路由组，约 2 秒出现在模型选择器中，Electron 进程与渲染进程不变，同一线程用新模型完成回合；休眠后点击实例唤醒并回到同一线程、历史回复仍在。验收中发现 AppImage 运行时写的 URL 处理项没有登记 `opengent://`，Linux 上系统浏览器登录无法回到应用，已修复（t3code#61）；该用例入库（#309，第 253–256 项） |
| 本地模式 | 上游 T3 Provider 和个人订阅回归 | 平台代码不得改变本地模式 | 沿用 t3code 既有回归；本阶段未改动本地模式 |

发布报告必须把本地单测、CI、真实 Provider、浏览器流程、部署拓扑和供应商条款接受分开列为 `PASS`、`FAIL`、`BLOCKED` 或 `NOT RUN`。

2026-10-22 发布门结论：未满足（订阅 Provider、管理能力与插件安全未通过），模型网关保持默认关闭的可选插件；本地单测、mock 浏览器用例与 CI 检查 `PASS`，三个外部后端的假上游真实镜像冒烟 `PASS` 并放行成员流量（后端日志中的上游错误文本为已知情况），外部后端真实上游推理 `NOT RUN`。

2026-10-25 复核：仍未满足，模型网关保持默认关闭的可选插件。外部后端真实上游推理与 continuation 验收已 `PASS`，管理通道 inference / self / dedicated 级别已实施并有真实镜像冒烟；未通过的是订阅 Provider（OAuth / 设备码账户未实现，§11 第 4 项）与插件安全中的签名（暂缓，D-082）；另有价格对账（需要供应商账单）、Electron 平台流程与模型列表热更新未做（见上表各行）。

2026-11-05 发布门改为"首版只支持 API Key 供应商"（D-095）：订阅 Provider 一行不再阻塞发布，以后按供应商逐个开放；插件签名按 D-082 暂缓；价格对账待供应商账单。同日 New API 的 dedicated 级别对真实镜像 `PASS`（`TestRealNewAPIManagementSmoke` 的 dedicated 子测试：root PAT 的级别探测、脱敏的渠道、全部分组与模型、全部用户的用量与日志、对账对上 self 级别的调用、普通用户的 PAT 被拒，结果中没有用户名、令牌名、PAT 与渠道名）。同日 Helm 实测 `PASS`（家用测试机单节点 K3s 1.36.1，平台镜像与 amd64 Runtime 按本分支构建，t3code 制品 `3db64122c6`）：先用 main 的 Chart 安装（模型网关默认关，控制面与 Gateway 的 `OPENGENT_MODEL_GATEWAY__ENABLED=false`），`gateway.replicas=2` + 自带 Valkey；同一集群以 Operator（模式 A）接入 K8s 机器；再 `helm upgrade` 到本分支的 Chart（默认开），两个 Gateway 副本与控制面滚动为 `true`，机器保持就绪。`member-model-gateway.spec.ts`（`E2E_MODEL_GATEWAY=1`，真实 OpenAI 兼容与 Anthropic 兼容供应商）1/1 通过：`/p/` 一个回合、自有连接 + API Key 账户 + 路由组发布并开启租户策略后，新实例中 Codex 经 `/m/` 的原生回合、Claude Code 经 `/m/` 的跨协议回合；账本与 Compose 验收的期望一致（`/p/` 为 `unknown`，两个 `/m/` 回合 `complete`、Token 齐全、路由组为本次发布的、归属正确）；两个副本都处理了模型流量（`/p/` 在一个副本、`/m/` 在持有 Operator 隧道的另一个副本），实例访问经隧道归属转发；提示词与回答标记不出现在任何 Pod 日志与数据库导出中。验收中发现：Runtime 镜像构建时 npm 下载 Codex / Claude Code 的平台可选依赖失败只告警，镜像照样构建成功而 CLI 无法启动——Dockerfile 改为安装后运行 `codex --version` 与 `claude --version`，失败即构建失败；T3 v0.1.7 的模型选择器选另一个 Provider 实例的模型后不自动关闭，用例改为按 Escape 关闭；Chart 固定 `OPENGENT_HTTP__ENV_PORT=0`，实例子域名只在 `envScheme` 的默认端口提供（`ops-deploy-helm.md` 已注明）。

2026-11-05 发布门结论：按 D-095 满足，Compose 与 Helm 的部署开关默认开启；订阅 / OAuth 账户以后按供应商逐个开放，插件签名按 D-082 暂缓，价格对账待供应商账单。

## 11. 风险与待确认事项

1. **供应商与开源许可**：自有 fork 保留上游版权、许可证和依赖来源；订阅授权及外部平台的部署/分发许可按锁定版本单独核对；源码可修改不代表所有供应商允许企业共享订阅。
2. **成本准确性**：订阅 quota 不等于账单；没有供应商账单 API 时看板必须显示未计价/估算，不能用于结算。
3. **派生维护与外部兼容性**：Magpie 核心与本机配置/后台任务耦合较深，fork 改造、依赖拆分和持续同步是实际工程工作，不能按薄 connector 估算。自有版本锁 upstream/fork SHA 和平台镜像；三个外部 connector 各锁远端版本，升级先跑 fixture 和灰度，未知版本不自动开放管理写操作。
4. **实时刷新**：订阅额度、路由熔断和价格目录是外部状态；缓存必须带 `observed_at`，过期状态不能装作实时。
5. **数据区域**：Provider 请求和 OAuth 回调可能跨区；租户策略需要限制允许的 Gateway worker 区域和出站域名。
6. **实例现有直连 Key**：迁移期间同一实例不能同时把真实 Key 和网关配置写入同一 Agent 配置；按 T3 Provider 实例选择 `gateway`、`substitute` 或 `direct`，切换时清理旧环境并审计。`direct` 已受租户策略、用户隔离与资源池三重限制（§3.1）。
7. **当前 T3 版本**：设置锁、禁止个人登录、模型选择限制与 Codex `existing` 强制已实现（§7）；Codex managed 凭据清理未实现；各 Agent adapter 分别验证，不新增替代 T3 SPI 的通用驱动。
8. **外部管理范围**：不少外部管理接口是全局权限；只有推理 Key 时仍可接入调用，但不能声称已具备账户创建、OAuth、分组写入或费用对账能力。2026-10-25 起按管理级别（§6.1.1）区分：全局凭据只在专属后端（`dedicated`）使用。自有 Provider 的管理责任由 OpenGent 承担，不以外部服务能力不足作为替代交付。
9. **正文改写与跨协议转换**（PR 3 发现，已由 D-078 决定）：允许在模型网关路径的内存中解析与改写正文以做跨协议转换、兼容改写与按错误类型重试；会话粘连只在内存中保存会话前缀的哈希，Magpie `affinity.go` 的落盘改为纯内存。（2026-10-25）有状态 continuation 的绑定不同于会话粘连：按 §5.2 保存在数据库中（只有响应 ID 的哈希，D-085），多副本共用。剩余风险是改写逻辑的维护量，以及正文经由日志或错误泄露，靠集中实现与带标记夹具的测试控制。
10. **全局状态与跨租户泄漏**：上游路由、健康与"学到的拒绝字段"都是按供应商 / Key ID 的进程级状态。迁入时必须改为按租户隔离的状态对象并补跨租户测试，否则一个租户的上游故障或改写结果会影响另一个租户。
11. **上游漂移**：固定提交之后 9 天内上游已有 1243 个提交（2700 个文件变化），拟迁入的 `routing.go`、`fallback.go`、`group.go` 各有数百行变化。只按 §6.3.2 的文件清单逐个挑选修复，每次同步记录在 `UPSTREAM.md`；不承诺跟随上游功能。
12. **外部版本锁定与 fork 前置**：Sub2API 的固定提交没有官方镜像，阶段 2 前改锁发布 tag 并重新核对 §2.4；New API（AGPL-3.0）与 Sub2API（LGPL-3.0）由运维方独立部署，OpenGent 不分发其镜像；平台 Compose / Helm 中可选的 Sub2API 只引用其官方仓库的锁定镜像（不转存、不修改）。`opengent7/magpie` fork 需组织管理员建立，未建立前迁入代码只能标注上游 SHA（2026-10-21 已建立）。
13. **Chat 流的完整性无法可靠判断**（2026-10-22）：Anthropic / Responses 的流以终止事件判断是否完整，缺少即为流中断（§6.4 New API 段落）；Chat Completions 只有 `data: [DONE]`，New API 等中继在上游中断时会自己补出 `[DONE]` 与用量，OpenGent 无法区分被截断的回答，账本记为成功；缺少 `[DONE]` 的 Chat 流也只记 `succeeded` + `partial`，不判为中断（部分上游完整回复也不发 `[DONE]`）。需要更强保证时只能依赖外部后端自身的日志对账。

### 需要产品/架构评审确认

以下每项给出推荐默认值；评审未改动时按默认值实施。第 1–3 项已由产品负责人 2026-10-21 确认（D-076、D-077），第 4–9 项按推荐默认值推进。

1. **正文元数据红线（已确认，D-076）**：只在模型网关路径的内存中读取固定白名单字段，不保存、不记录其余内容，不做内容分析；`/p/` 代换路径不变。
2. **实例内是否还需要虚拟 Key（已确认，D-077）**：不需要；实例流量继续用实例证书 + 占位凭据，虚拟 Key 推迟到 P1，只服务实例之外的调用方。
3. **网关进程形态（已确认，D-077）**：`server/internal/modelgateway` 编入 `cmd/gateway`，挂在现有代换监听上（`/m/{协议}/…`），作为可选插件由部署配置与插件 manifest 启用，默认关闭；不新增 `cmd/model-gateway`。三个外部 connector 的 worker 进程仍按 §6.2 独立运行。
4. **订阅 Provider 的首批名单**：推荐默认：首批只做 API Key 供应商（Anthropic、OpenAI 兼容），企业订阅（OAuth / 设备码）在阶段 1 后半按供应商条款逐个开放；授权地区与条款责任人由产品负责人指定。
5. **成员能看到什么**（2026-10-22 按推荐默认值实施，§5.5）：推荐默认：成员只看自己的请求数、Token 与失败数，不看费用；租户管理员能看到订阅账户的显示名，看不到外部账户标识；项目管理员看本项目聚合；审计员只读租户聚合。**2026-10-22 产品负责人决定（2026-10-23 实施）**：费用、用量与请求模型对各角色在可见范围内都可见（成员经 `/me` 看自己的费用），可见范围不变；LLM 用量与资源用量报表游标分页。
6. **`substitute` / `direct` 的去留**：推荐默认：两者都保留为"单连接"方式，不在首个网关版本强制迁移；新建订阅与第三方 Provider 只能用 `gateway`；`direct` 维持现有三重限制，是否下线到 P3 再评估。
7. **费用看板口径**（2026-10-22 服务端按推荐默认值实施；租户币种设置未做，价格自带币种、按币种分列，见 `用户待确认下.md`）：推荐默认：币种按租户设置（默认 USD），不处理税费与折扣；"估算成本"在 Admin Web 标注"内部估算，不用于结算"，只对租户管理员与超级管理员可见。**2026-10-23 起按第 5 项的决定对各可见角色返回**（`cost_visible` 保留且恒为 `true`）；币种统一为 USD。
8. **请求级账本是否先于网关上线**：推荐默认：是（阶段 0 PR 2），现有代换流量立即产生成员维度的请求数与失败数；不含 Token，直到 D-076 获批并在阶段 1 / 3 实现。
9. **虚拟 Key 默认 TTL（P1）**：推荐默认：30 天，必须设置过期时间（与个人 API Token 一致），只显示一次、只存哈希；项目机器人 Key 经服务账号签发（D-066）。2026-10-24 按推荐默认值实施：默认 30 天、上限由租户策略决定（默认 90，1–365）、必有过期时间、只显示一次、只存哈希；服务账号以自己的 API Key 签发项目机器人 Key。成员能否签发由租户策略 `allow_model_virtual_keys` 决定，默认关闭（`用户待确认下.md`）。
