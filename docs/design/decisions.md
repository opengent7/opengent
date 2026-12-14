# 技术决策日志

> 状态：有效
> 最后核对：2026-12-13（新增 D-145 解冻原生订阅账户 ChatGPT / GitHub Copilot 并对齐 Magpie 36f6f507ae87）
> 关联代码：server/、AGENTS.md、t3code/、runtime/Dockerfile、scripts/harness-audit.mjs

所有技术决策写在本文件中，只追加不改写，最新的在最上面。规则写在 `AGENTS.md`（用什么），本文件记录理由（为什么）。推翻某条决策时追加新条目，并把旧条目标题中的状态改为"已废弃，见 D-xxx"。

### 核心有效决策速查

| 领域 | 核心决策 |
| --- | --- |
| 文档与同步治理 | D-140（常规 T3 同步退出 ADR/PRD）、D-101 / D-142（统一版本号与正式标签重编） |
| 生命周期与访问 | D-141（被动访问不唤醒返回 409）、D-029 / PRD v1.55（默认零宽限删除）、D-118（实例环境 ID） |
| 模型网关与隐私 | D-057（凭据代换）、D-076 / D-078 / D-085 / D-122 / D-123 / D-124a / D-125a / D-127 / D-129 / D-133 / D-134 / D-136 / D-137 / D-142 / D-145 |
| Runtime 与能力中心 | D-126（远程 MCP Gateway 代理）、D-131（镜像自描述、CLI 预装与统一 `ManagedPolicy`）、D-143（`COPY --link` CLI 拆层与按需变体基座合成）、D-144（三裁决面分离、`data_class=ephemeral`、Replay Gate B、Eval 三层采集与 `#31` 租户审批）、D-133（Instructions/Subagents）、D-134（`skill_scan_high_action`） |
| 执行目标与部署 | D-046 / D-128（统一 Provider 与 6 沙箱驱动）、D-081（自定义镜像）、D-087（桌面自签名）、D-114（Compute Fleet 边界）、D-119（PG 18） |

## D-145 解冻模型网关原生订阅账户（ChatGPT / GitHub Copilot）并对齐 Magpie `36f6f507ae87`（2026-12-13，有效；废弃 D-099，扩展 D-096 / D-129 / D-142）

- 背景：产品负责人要求将 `opengent7/magpie` 同步至最新上游并补齐模型网关原生订阅账户能力（解冻原暂缓方案 `plan-model-gateway-chatgpt.md` / D-099），同时对齐 Magpie 最新供应商预设、路由策略与协议内核修复。
- 决策：
  1. **原生 HTTP 订阅双上游（`chatgpt` 与 `copilot`）**：自有内核 `opengent` 新增 `chatgpt`（ChatGPT / Codex 订阅）与 `copilot`（GitHub Copilot 含 `<org>.ghe.com` 企业版）两类纯 HTTP 订阅上游，零外部 CLI 子进程依赖；Magpie 的本机 `claude` 订阅因依赖本机 `claude` CLI 与 MCP bridge 不迁入多租户无头 Gateway，社区 JS 插件继续由 `magpieplugin/` + D-144 沙箱承载。
  2. **双层 D-129 开关与 D-142 同事务清库**：新增平台总闸门 `allow_subscription_providers`（默认 `false`）与租户开关 `model_gateway_subscription_providers`（默认 `false`），双层同时开启才可创建/登录/路由原生订阅连接。任一层关闭时，在同一数据库事务中停用受影响连接、物理删除全部 `secrets.purpose='upstream_oauth'` 凭据并取消等待中的设备码/PKCE 登录会话，写入审计日志。
  3. **设备码为主、PKCE 回调兜底与强制条款确认**：统一通过 `model_gateway_subscription_signins`（`FORCE RLS`）与 River 周期轮询管理登录会话；ChatGPT 在上游关闭设备码（`DEVICE_SIGNIN_UNAVAILABLE`）时支持浏览器回调 URL 粘贴兜底。每次发起登录强制要求 `tos_accepted: true` 并记录确认人与时间至审计日志；令牌通过 PG advisory lock 串行刷新，`401` 失效时 `UPSTREAM_ACCOUNT_REVOKED` 返回 `409 Conflict`（不触发管理端 401 登出）并标记 `error` + 告警。
  4. **独立订阅费用口径与 `RuntimeVerification` 隔离**：原生订阅请求记为 `cost_status = 'subscription'`（`cost_amount = NULL`），跳过 USD 预算扣减，在用量报表与明细中以 `subscription_request_count` / “订阅内”单独呈现，不混入 `unpriced`。`RuntimeVerification` 继续按 D-144 仅解析至 `replay` 插件，结构性排除原生订阅账户。
  5. **内核、预设与路由策略对齐 `36f6f507ae87`**：对齐 Magpie 最新预设与内核修复，并引入 `smart`、`pace`、`pace_drain`、`free_expiring` 额度感知路由策略与连接级 `use_first` / `no_stand_in` 开关。
- 影响：更新迁移 `20261213220000_model_gateway_subscriptions_and_magpie_sync.sql`、`server/api/openapi.yaml`、`server/internal/{domain,modelgateway,gateway,service,http,lifecycle}`、`admin-web` 模型网关与用量页面、`docs/design/plan-model-gateway-chatgpt.md`、`docs/runtime/{arch-model-gateway,spec-api-errors,spec-opt-in-switches,spec-usage-metering}.md` 及 `server/internal/modelgateway/UPSTREAM.md`。

## D-144 7 层验证体系与 Agent Eval 产品边界：三裁决分离、`data_class=ephemeral`、Replay Gate B、Eval 三层采集与 `#31` 租户批准契约（2026-12-13，有效；部分修订 D-068 / D-070 / D-142，补充 D-058 / D-129）

- 背景：在将 7 层可靠性方法论落地到 OpenGent 代码库并反向指导 Runtime / Sandbox / Eval 产品演进过程中（见 `docs/design/plan-verification-harness.md`），暴露出 6 项必须先拍板、禁止在代码 PR 中隐式决定的架构与合规边界：PRD §18.2 `#28–#31` 的适用边界、一次性验证/评测实例与 D-068 数据保护的冲突、Fork 跨实例快照与 D-058 加密模型的关系、PRD §9.4 Gate B 扩展与 D-070 的兼容口径、Eval 正文采集/录制与 D-129/D-142 的边界，以及 Gateway `/m/` 影子流量取舍。产品负责人已于 2026-12-13 拍板 `#28–#30` 按推荐约束执行、`#31` 租户管理员批准的社区订阅插件允许使用，并授权三方架构评审（Gemini 4 Neon × Antigravity Opus 5.5 × Codex GPT-6.3-Astra）收敛其余 5 项终局决策。
- 决策：
  1. **三裁决面硬分离与 PRD §18.2 `#28–#30` 边界**：
     - 共享隔离、配额、清理与审计底层，但严格分离 **`RuntimeVerification`**（确定性发布验证）、**`ProviderConformance`**（区分 Fake 替身与真实 Docker/K8s/云沙箱验收）与 **`AgentEval`**（随机任务质量/成本/延迟评测，默认建议态）。通过 `server/.golangci.yml` `depguard` 禁止发布/灰度路径导入 `internal/eval`，并禁止 `internal/eval` 导入 Compute Fleet 资源编排或自动回收包。
     - 维持 `#28`、`#29`、`#30` 为未决项：桌面本地验证内循环保持独立于平台服务；Eval MVP 仅使用现有租户执行目标与配额，在 `#29`/`#30` 确认前**严禁**在 Fleet 托管机触发自动扩缩容或自动删盘。
  2. **PRD §18.2 `#31`（社区订阅认证插件）双层准入与 Eval 租户批准契约（部分修订 D-142；不放开 D-099）**：
     - **架构治理结论（区分于各上游供应商法务条款）**：D-099（自有网关原生 ChatGPT/D-096 组织共享订阅暂缓）保持不变；本条仅针对 D-142 列名的 6 个社区订阅认证插件。通配符（`*`、`@scope/*`、`github:owner/*`）在任何配置下**永不**匹配该 6 个插件。
     - **安装与 `/m/` 层**：新增平台总闸门 `allow_tenant_subscription_plugin_approval`（默认 `false`）。默认关闭时完全沿用 D-142（仅平台管理员精确白名单 `provider_plugin_allowed_specs` 放行）；平台显式开启委托开关后，租户管理员可提交精确固定版本与摘要的 `subscription_plugin_approvals[] = {spec@version, integrity, tos_ack_actor, approved_at}`（须含上游条款与合规责任确认并写审计）。**迁移兼容**：所有新增放行与全部租户委托批准强制要求 `spec@version` + `integrity` 摘要锁定；既有 D-142 平台精确包名裸条目可设显式过渡宽限并输出升级提示，不静默破坏存量配置。关闭任一开关或撤销批准时，在同一数据库事务内禁用受影响路由、物理清除该插件信封加密 OAuth 凭据、同步失效该 `(plugin_id, integrity_digest)` 下的全部活跃 Eval 批准，并审计计数。
     - **Eval 使用层**：采用只追加表 `plugin_eval_approvals(id, tenant_id, plugin_id, spec, version, integrity_digest, approved_by, approved_at, revoked_at)` 与显式 `:approve-eval` / `:revoke-eval` 操作；每次试炼在认领时固定 `(eval_approval_id, integrity_digest)`，Gateway 每次请求实时重验活跃态与 digest 一致性（撤销或滚动升级导致 digest 变化时试炼立即以 `blocked` 终止，绝不静默继续）。社区订阅插件在 Eval 中默认单路由并发为 `1`，严禁进入平台跨租户评测矩阵；`RuntimeVerification` 通过三重机制结构性排除（DB 约束 `run_kind='runtime_verification' ⇒ eval_approval_id IS NULL`、Gateway 对 `owner_kind=runtime_verification` 实例证书仅解析至 `replay` 插件、`depguard` 禁引）。
  3. **`data_class=ephemeral` 与崩溃安全回收（部分修订 D-068 / D-070）**：
     - 在 `agent_instances` 新增创建期不可变列 `data_class text NOT NULL DEFAULT 'durable' CHECK (data_class IN ('durable','ephemeral'))`，并新建 `ephemeral_instance_leases` 表（启用 `ENABLE/FORCE ROW LEVEL SECURITY`，包含 `(tenant_id, instance_id)` 复合外键（实现复核修订为随实例级联删除 + 租约清理未实证（`deleting` / `cleanup_required`）时触发器阻止删除实例）、`owner_kind IN ('runtime_verification','agent_eval')`、`owner_ref_id`、`provider_handle`、`expires_at <= max_lifetime`、`delete_requested_at`、`purge_verified_at`）。通过 `BEFORE UPDATE` 触发器锁死 `agent_instances.data_class` 以及租约 `owner_kind` / `owner_ref_id` 永不可改，严禁 `durable ↔ ephemeral` 互转。
     - `ephemeral` 实例仅由控制面内部构造器创建（公开 Create Instance API 不暴露该字段），禁止 `instance_recoveries` 与重建（`Failed` 直接终结试炼为 `infra_error`）、禁止手动/定时快照（返回 `409`）、禁止归档与转移、默认不出现在普通成员实例列表，但仍遵守 `owner_id` 成员私有与 Break-glass 审计红线。`RuntimeVerification` 验证实例迁入 `ephemeral`；`durable` 实例 100% 维持 D-068 原契约不变。
     - **防提前 `purged` 崩溃安全协议**：销毁前先在数据库持久化意图（`deleting` + `provider_handle` + `delete_requested_at`），再调用 Provider 删除；数据库强制 `CHECK (state <> 'purged' OR purge_verified_at IS NOT NULL)`，仅当后续巡检同时取得 `Get(provider_handle) == NotFound` 且目标侧 `opengent.storage=ephemeral-v1` 卷查询为空时才置 `purge_verified_at` 并原子转入 `purged` 释放配额。OpenSandbox 上 `ephemeral` 沙箱使用 `deleteOnSandboxTermination=true` + `opengent.storage=ephemeral-v1` 标签并做删后核验；超过重试上限或无法确认卷清除时转入 `cleanup_required` / `DATA_CLEANUP_REQUIRED` 并保留配额计数，绝不假报释放。
  4. **Fork 快照模型保持 D-058 实例级加密不变（补充 D-058）**：
     - 拒绝跨实例共享加密 pack 文件与跨实例去重；新增复合外键/不变量保证 `snapshots` 与 `snapshot_packs` 归属同一实例。
     - 鉴于现有 `PinRecovery` 与 `startRestoreV2` 仅支持同实例恢复，Fork MVP 引入显式一次性、带 TTL、经审计的 `restore` 作用域密钥授权（绑定 `tenant_id`、`owner_id`、`source_snapshot_id`、`dest_instance_id`、`operation_id`、`expires_at`），仅限同租户且同所有者，期间将源快照钉死防删除/GC 直至恢复完成或终态取消；父实例密钥永不落库至子实例，子实例首次 v2 快照生成独立 `snapshot_key` 与独立 pack 引用。Eval 试炼默认使用仓库 `git ref@sha` 种子（或只读恢复种子且不回写子快照）。
  5. **Gate B 四态覆盖、DB 持久化 Replay 计数器与统一门控评估器（部分修订 D-070）**：
     - 验证报告改用四态覆盖模型 `coverage.{selfcheck, gate_b} ∈ {passed, failed, not_run, blocked}`（与 Harness 语义一致，`not_run` / `blocked` 永不等同通过），并强绑定 Runtime digest、D-143 变体、各 CLI 版本、T3 版本、夹具 digest 与执行环境。
     - Gate B 由 Model Gateway 经摘要锁定的 `replay` 夹具插件驱动（仅绑定验证项目，租户不可选用），服务人工编写的合成协议夹具、零上游凭据、实例侧禁访问模型宿主出站、未匹配请求 fail-closed 返回 `502`（按规范请求摘要 + 序号匹配，完全相同的重试计为 `duplicate` 放行）。Replay 元数据状态与计数器按 `(verification_run_id, instance_cert_id)` 落库（不存正文，跨 T3 与 Gateway 重启均可续验），夹具显式包含 `restart_t3` 步骤并断言 `t3_restarts_observed >= required`、`unmatched == 0`、`fallback_attempts == 0`、`consumed == fixture.steps` 且 `eval_trial_payloads` / `llm_request_payloads` 零写入。
     - 引入单一 `required-gate` 评估器统一服务自动晋升（`maybeAutoPromoteRuntime`）、手动设为默认（`catalog.go`）与发布计划创建；默认晋升模式维持 `manual`，`promotion_requires` 初始默认为 `["selfcheck"]` 保持历史报告与现有 CLI skip 语义完全向后兼容，切至 `["selfcheck", "gate_b"]` 须经显式配置变更并满足连续稳定通过退出门槛。
  6. **Eval 正文采集三层门控与 mTLS 独占归因（补充 D-129 / D-142）**：
     - Eval 正文留存与 LLM-as-judge 评判遵循三层合取：`platform.allow_body_capture && tenant.eval_body_capture && eval_suite.capture_enabled`（独立于成员交互流量的 `model_gateway_body_capture`，默认全关）。
     - Gateway 仅通过经验证的 **mTLS 实例证书**（`instance_id → data_class=ephemeral → active trial lease`）识别试炼归属，主动剥离客户端任何 `X-OpenGent-Trial*` 头，并**明确排除 `ModelKeyEntry` 虚拟 Key `/m/` 入口**参与 Eval 归因或 Replay；`/p/` 保持无正文解析流式转发不变。
     - 捕获内容（含 LLM-as-judge 评语）落入独立 `FORCE RLS` 表 `eval_trial_payloads`（TTL ≤ `body_capture_retention_days`，凭据永不记录），并将 D-142 的 **epoch fencing 与同事务物理清库**扩展至全部三层 Eval 采集开关（任一层关闭立即阻断迟到异步写入并清库审计）。`owner_kind=runtime_verification` 强制硬关正文采集。MVP **明确拒绝录制成员交互式会话**；Eval 录制转为夹具须经密钥扫描、人工审批与摘要锁定，仅限租户私有，永不进入平台 `RuntimeVerification`。
  7. **正式否决 `/m/` 影子流量（Shadow / Mirror Traffic）**：
     - 拒绝在 `/m/` 路径做请求镜像复制（避免双倍计费与账本失真、有副作用工具调用重放、未经授权的正文跨供应商暴露及订阅条款冲突）；多模型/多版本差分对比统一采用 **Trial 级 A/B**（每试炼绑定独立路由组、版本与账本上下文）。
- 影响：同步更新 `docs/design/prd-opengent.md`（v1.58）、`docs/design/plan-verification-harness.md`（升级为 `进行中` 的分期推进计划）、`docs/README.md` 与 `.agents/skills/opengent-harness/`；运行时开关表 `docs/runtime/spec-opt-in-switches.md` 与 `server/internal/doccontract` 随各期代码 PR 同步落地（设计先行、运行时文档跟随代码）。

## D-143 Runtime 模块化 CLI 拆层（`COPY --link`）与按需变体基座合成（2026-12-12，有效；补充修订 D-131 / D-081）

- 背景：D-131 在默认 Runtime 镜像中统一预装 5 个核心 Provider CLI（`claude-code`、`codex`、`opencode`、`pi`、`antigravity`），实测 amd64 压缩总计 `1,070.8 MiB`，其中 5 个 CLI 层合计占 `539.6 MiB`（`50.4%`，解压 `1.35 GiB`）。仅使用单一 Provider（例如仅用 Codex）的租户或自定义镜像在节点冷拉取、沙箱模板体积及二进制攻击面上承担了不必要的开销。同时，如改为租户构建期通过 `COPY --from` 或现场 `npm install` 拼装，会与现有单基座 BuildKit 上下文（`--opt context:base=oci-layout://base@<digest>`）、单仓库拉取令牌、`ImageProtectedRoots`（禁止租户层改写 `/opt/opengent/runtime.json`）及 `CheckBaseLayers` / `MaxAddedBytes` / Trivy 新增层校验全面冲突。
- 决策（经架构对抗审核收敛确认）：
  1. **`runtime/Dockerfile` 按 Provider 独立 `COPY --link` 拆层**：将 5 个内置 Provider CLI 拆分为独立多阶段构建目标，每层携带独立清单片段 `/opt/opengent/runtime.d/cli/<key>.json` 并以 `COPY --link` 追加在 `base`（0 Provider，`~531 MiB`）之上形成 `full` 变体，写入 `io.opengent.runtime.variant` 与 `io.opengent.runtime.cli_order` 标签。官方每个 Runtime 版本仅发布 `full`（及可选 `base`），不发布 $2^N$ 官方组合，CLI 升级与回滚锚点仍完全跟随 `runtime_versions`（维持 D-131 原则）。
  2. **控制面通过 OCI Manifest 直接合成变体基座**：新增 `runtime_version_variants` 子表（`(runtime_version_id, variant_key, platform)`），自定义镜像规范升级支持 `version: 2` 及一等字段 `providers`（不填或 `version: 1` 维持 `full` 向后兼容）。构建时控制面通过 `go-containerregistry` `mutate.Append` 从同版本的 `base` + 所选 Provider 层直接合成变体 manifest 写入内置 Registry `platform/` 命名空间并缓存，随后将合成基座作为 `base_image_ref` 交给既有单基座 BuildKit 流水线——层 digest 与标准版逐字节共享去重，`CheckBaseLayers`、存储配额与 Trivy 均按平台基座自然处理，零白名单特例。
  3. **镜像内零 Provider 兼容与策略取交集**：R8 包装脚本在真实 CLI 缺失时打印双语提示并退出 `127`；`runtime-agent` 与 `og-init` 合并读取 `/opt/opengent/runtime.json` 及 `/opt/opengent/runtime.d/cli/*.json`；`selfcheck` 按镜像声明跳过未包含的可选 CLI；`runtime-agent` 以 `租户启用驱动 ∩ (镜像已装 CLI ∪ 通道 C 就绪覆盖 ∪ 旧版挂载制品)` 生成 `ManagedPolicy`（全空时不写空 `allowedDrivers` 数组）。
  4. **暂不将 `code-server` 纳入 MVP 可勾选项**：IDE 门控当前按 `runtime_versions.features` 粒度判断，留待后续变体级 `features` 门控落地后再评估。
- 放弃：租户构建机内 `COPY --from` / 现场 `npm install`；为 Provider 制品建立独立于 `runtime_versions` 的版本与 `auto_rebuild` 生命周期；对计量/Trivy 按层 digest 开特例；官方预发布 $2^N$ 种组合。
- 影响：修改 `runtime/Dockerfile`、`runtime/bin/*`、`runtime/scripts/write-runtime-manifest.py`、`scripts/build-runtime-multiarch.sh`、`server/internal/{domain,oginit,runtimeagent,registry,service,store}`、`server/api/openapi.yaml`、`admin-web` 自定义镜像编辑器与 `docs/runtime/ops-image-build.md`。

## D-142 Magpie 订阅插件准入冻结、D-129 开关关闭同步清库与正式标签版本一致契约（2026-12-12，有效；部分修订 D-095 / D-100 / D-129 / D-134；部分修订，见 D-144）

- 背景：全仓文档与代码交叉审计暴露三项安全、合规与发布一致性缺口：
  1. `server/internal/modelgateway/magpieplugin/catalog.go` 的离线回退目录硬编码了 6 个社区订阅认证插件（`opencode-copilot-auth`、`opencode-cursor-auth`、`opencode-kiro-auth`、`opencode-qoder-auth`、`opencode-trae-auth`、`opencode-factory-auth`），与 D-095（订阅供应商逐个开放）、D-099（组织共享订阅暂缓）及 D-100 存在产品授权缺口；
  2. D-129 开关关闭后 `GetRequestPayload` 虽在读侧即时返回 404，但 `llm_request_payloads` 表中已存正文预览仍驻留至 TTL（默认 7 天）到期，期间若重新开启开关会导致关闭前的历史明文“复活”；
  3. 增量发布流程在 `v*` 正式标签上对未改动组件复用前序镜像 alias，会导致该组件二进制 `--version` 与正式发布标签不一致（与 D-101 冲突）。
- 决策：
  1. **未经逐供应商授权的社区订阅认证插件默认隐藏且不受通配符放行**：清空 `curatedFallbackCatalog()` 离线推荐清单（不再在源码中硬编码推荐第三方订阅 OAuth 插件）；`ListCatalog` 对该 6 个未授权订阅插件默认隐藏（仅当平台白名单显式放行或租户已安装时可见，保留存量管理与卸载能力）；`MagpiePluginSpecAllowed` 对该 6 个包拒绝 `*` / `@scope/*` / `github:owner/*` 通配符匹配，仅接受平台管理员经法务/条款评估后显式逐项写入的精确包名或固定版本。在 PRD §18.2 新增第 31 项挂账，待逐供应商合规拍板后再决定是否正式上架。
  2. **关闭 D-129 留存开关同步物理清除历史留存字段**：租户或平台关闭 `body_capture` / `pii_audit_records` / `upstream_error_echo` 时，在同一数据库事务内同步清空 `llm_request_payloads` 对应字段并删除全空行，记录清除与删除行数至审计日志，杜绝 TTL 内重开开关复活历史明文。已通过 OTLP 四重合取外发至租户外部接收器的数据不可由平台单方召回，由接收方承担留存与销毁治理责任（详写于 `docs/runtime/spec-opt-in-switches.md`）。
  3. **正式 `v*` 标签全量重编平台组件**：日常 `main` 推送继续采用增量构建与 alias 复用；正式 `v*` 标签在 CI 中全量重编 6 个平台组件（`server`、`gateway`、`node`、`egress`、`operator`、`relay`），保证发布包内每个组件的 `--version` 严格等于发布标签（Runtime 镜像仍按改动范围相对上一 `v*` 标签增量判断）。
  4. **同步结项 D-100 已完成项**：确认 T3 客户端原有界面全量翻译（`zh-CN` / `en-US`）已随上游统一 i18n 落地，向上游提交 i18n 提案不再适用，从待办中结项关闭。
- 影响：修改 `server/internal/domain/magpie_provider_plugin.go`、`server/internal/modelgateway/magpieplugin/catalog.go`、`server/internal/service/{model_gateway_provider_plugin,model_gateway_settings,tenant_settings}.go`、`server/internal/store/queries/llm_usage.sql`、`.github/workflows/images.yml`、`scripts/publish-changed.sh` 与 `docs/runtime/spec-opt-in-switches.md`。

## D-141 休眠实例被动访问不自动唤醒，返回 `409 INSTANCE_UNAVAILABLE`（2026-12-12，有效；追认 `f8d1e0b7` 并修订 PRD §5.3.3 / §7.4 / §17.2）

- 背景：早期 PRD §5.3.3 与 §7.4 定义 Gateway 收到任意实例请求即自动唤醒休眠实例并返回 `503 INSTANCE_WAKING`。在客户端多设备常驻与自动重连场景下，后台重连或刷新标签页会产生大量“幽灵唤醒”，导致成员手动休眠后实例立即被拉起并消耗算力成本。提交 `f8d1e0b7` 已落地普通被动入口不唤醒策略。
- 决策（正式追认现行实现）：
  1. **被动入口严格不触发唤醒**：普通 Gateway 实例子域名代理请求（后台重连、静态/WS 探测）以及 `POST /instances/{id}:connect?wake=false` 命中休眠实例时，统一返回 `409 INSTANCE_UNAVAILABLE`（`details.state = "hibernated"`），绝不隐式唤醒。
  2. **显式授权入口维持唤醒语义**：仅成员显式进入（默认 `:connect` 且 `wake != false`）、显式调用 `:wake`、端口预览入口以及经授权的个人 `write` API Token 访问外部 `/mcp` 入口允许触发唤醒。`stopped` 状态实例维持显式 `:start` 语义。
  3. **客户端与管理端文案一致**：成员客户端收到 `409`（`state=hibernated`）时停止自动重连重试并展示休眠态/本机只读缓存；Admin Web 批量休眠提示不再承诺“下次访问自动唤醒”。
- 影响：同步修订 PRD §5.3.3、§7.4、§17.2 第 5 条与 `docs/runtime/{spec-instance-state-machine,spec-access-control,spec-api-errors,arch-gateway-auth,guide-member-client}.md`、`admin-web` 批量休眠文案。

## D-140 常规 T3 Code 上游同步退出 `decisions.md` 与 PRD 版本号（2026-12-12，有效）

- 背景：D-094 至 D-139 之间有 24 条决策为纯 T3 Code 上游基线同步记录，占全文字符逾 20%，且 PRD v1.32–v1.56 中近七成版本仅改 §11.6 提交号；日常同步与架构 PR 并行抢占 `D-xxx` 编号已引发 D-124/D-125 与 D-124a/D-125a 撞号事故，稀释了 ADR 与 PRD 版本号信噪比。
- 决策：
  1. **不回改历史编号**：完整保留 D-001 至 D-139 及既有 `D-124a` / `D-125a` 编号，不删除或重排历史条目。
  2. **自 D-140 起日常同步退出 ADR 与 PRD 版本**：常规不改变架构边界、构建工具链版本、对外版本号或产品行为的 T3 Code 上游同步，不再申请 `D-xxx` 编号，也不再递增 PRD 版本号；同步基线与 `3a–3d` 跨仓审查结果改由 `docs/runtime/dev-t3code-sync.md` 同步台账与主仓库更新 `t3code` gitlink 的结构化 Commit 描述承载（逐包测试流水留在 PR 描述）。
  3. **例外立项门槛**：仅当上游同步触发对外版本/工具链升级（如 Node/pnpm 切换）、修改跨仓边界契约（CORS/Origin、`OPENGENT_REMOTE` 门控、`ManagedPolicy`、配对协议）或引起产品行为偏离时，才新增 `D-xxx` 并按需更新 PRD。
  4. **状态抬头与命名同步治理**：`docs/README.md` §三新增 `dev-` 前缀分流 4 篇研发/发版手册；§四明确 `> 最后核对：` 仅保留最新一次核对（单行 ≤200 字符，严禁堆叠“此前……”历史链），`> 关联代码：` 收敛至模块目录级（≤12 项）。
- 影响：同步更新 `docs/README.md`、`docs/design/prd-opengent.md` §11.6、`docs/runtime/dev-t3code-sync.md` 与 `scripts/check-doc-links.mjs`。

## D-139 T3 Code 基线更新到上游 main `726c83dd12`（2026-12-12，有效）

- 背景：上游 main 已到 `726c83dd12`（`v0.1.16-nightly.20261211.6068`（`98a435d242`）之后 47 个提交），比 D-138 基线 `5693969761` 多 441 个提交；`apps/server/package.json` 版本仍为 `0.1.15`，`engines.node` 仍为 `26.14.0`，`packageManager` 仍为 `pnpm@12.26.0`。上游将根脚本 `typecheck` / `lint` 合并为 `pnpm check`（`vp run --filter @t3tools/marketing typecheck && effect-tsgo vp check`，`@effect/tsgo` 升级至 `0.76.2`），并引入 `t3code/no-mock-soup-in-tests` 与 `Story` 测试体系，裁剪了旧 mock-soup 测试文件。
- 决策：t3code#118（merge commit `dde1fef17e`）以 `0ec6253cc8`（PR #117 后）为基点合并上游，双架构归档与用户 Web 制品发布至 `registry.cn-hangzhou.aliyuncs.com/opengent/t3code:dde1fef17e` 并完成 `make t3-fetch` 往返校验，主仓库 gitlink 锁定 `dde1fef17e`，同时修复 `runtime/t3/build.Dockerfile` 的 `manifests` 阶段补拷 `.pnpmfile.cjs` 与 `apps/web/deps`（解决 PR #535 分层缓存后 `pnpm install --frozen-lockfile` 报 `ERR_PNPM_LOCKFILE_CONFIG_MISMATCH`）。非 i18n 冲突 13 处全部安全合入：`CodexAdapterV2.ts` 将 `opengentPlatform` 传入上游新抽离的 `codexTurnPermissions` 与 `codexLoadPermissions` 以保持容器内 `dangerFullAccess` 沙箱策略；`CodexTextGeneration.ts` 同时保留 `codexTextGenerationRunner(...)` 与上游 `{ enforcesOutputSchema: true }`；`packages/provider-cursor/src/server/textGeneration.ts` 采用上游 `if/else` 结构并保留 `disableNestedSandbox`；`ProviderSettingsPanel.tsx` 将上游 `plural(...)` 秒数复数化同步到 `advancedSection` 并保留平台模式复用；`ChatComposer.tsx` 保留上游听写音量层包裹与 OpenGent `platformUnavailableText?.placeholder` 回退；`DesktopApp.test.ts`、`update.test.ts`、`ProviderSessionManager.test.ts`、`providerMaintenanceRunner.ts`、`LinkRequestCard.tsx`、`LinkMachineSelect.tsx` 保留双方改动；删除上游裁剪的旧 mock-soup 测试 `ProviderTurnControlService.test.ts` 与 `ProviderTurnStartService.test.ts`（平台模型限制逻辑仍由 `apps/server/src/opengent/providerPolicy.test.ts` 覆盖）。i18n 目录取上游版本经 `gt generate`、`vp fmt` 重建并补回 OpenGent 译文（Web 5 键、Mobile 1 键，全语种零缺漏），`node scripts/i18n-check.ts` 通过。此外适配了 `@effect/tsgo` 0.76.2 / 新 oxlint 规则、抽离 `apps/web/src/opengent/instanceEvents.ts` 解耦 `route.ts` 对 React `createContext` 的模块加载期依赖以通过上游 `useThreadActions.permissions.test.ts`，并同步更新 `localePreferences.test.ts` 与 `OpengentI18nProvider.test.tsx` 匹配 PR #117 已同步的 SDK 自动重试语义。跨仓边界专项审查（3a–3d）确认 `httpCors.ts`、桌面自定义协议 / Origin、`build-desktop-artifact.ts` 门禁及 Node / pnpm / server 版本无变化，`SettingsScopeContext.tsx`（`localEnvironmentIdAtom`）与 `DesktopSignInStep.tsx`（`!hasCloudPublicConfig()`）在 `OPENGENT_REMOTE=1` 平台模式下无死胡同，主仓 Gateway / Helm / Runtime 版本无需配套改动。`make t3code-sdk` 与 `make t3code-sdk CHECK=1` 通过。双向完整性核对确认除上游裁剪的 `ProviderTurnStartService.test.ts` 外 OpenGent 引用零减少，108 个非 i18n 重叠文件上游新增行零丢失；`pnpm check`（9009 文件 0 错 0 警告）、`pnpm knip:check`、`i18n-check` 与默认 / `OPENGENT_REMOTE=1` Web 构建全部通过；逐包测试中 `packages/*`（33/33）、`apps/marketing`（2/2）、`scripts/build-desktop-artifact.test.ts`（37/37）、`apps/desktop`（Node 26 下 129/129 通过 / 5 跳过，682 用例）、`apps/mobile`（281/281，2292 用例）、`apps/web`（646/646，含 `src/opengent/**` 47/47 与 `useThreadActions.permissions.test.ts`）全部通过；`apps/server` 569/583 文件（6465 用例）通过，12 个失败文件全部无 OpenGent 改动（6 个随 `TMPDIR=/private/tmp` 通过、2 个随干净 `HOME` 通过、其余 4 个在纯上游 `726c83dd12` 工作树上一致复现），无合并回归。
- 版本：版本号与构建 Node 版本未变，`runtime/Dockerfile`（`T3_VERSION=0.1.15`）与 `runtime/t3/build.Dockerfile`（Node `26.14.0`）版本保持不变。

## D-138 T3 Code 基线更新到上游 main `5693969761`（2026-12-11，有效）

- 背景：上游 main 已到 `5693969761`（`v0.1.16-nightly.20261210.6017`（`ec48caeb71`）之后 96 个提交），比 D-135 基线 `03aa57aa65` 多 214 个提交；`apps/server/package.json` 版本仍为 `0.1.15`，`engines.node` 仍为 `26.14.0`，`packageManager` 仍为 `pnpm@12.26.0`。
- 决策：t3code#115（merge commit `3d7a131205`）以 `53977ef5e2` 为基点合并上游，双架构归档与用户 Web 制品发布至 `registry.cn-hangzhou.aliyuncs.com/opengent/t3code:3d7a131205` 并完成 `make t3-fetch` 往返校验，主仓库 gitlink 锁定 `3d7a131205`。冲突 17 处：5 处源码文件保留双方改动（`apps/web/src/modelSelection.ts` 将 `getAppModelOptionsForInstance` 第 4 参数合并为 `{ keepHiddenSelection?, opengentPlatform? }` 并在 `resolveAppModelSelectionForInstance` 同时保留 `preserveHiddenSelection` 与 `opengentPlatform`；`apps/web/src/components/chat/ChatComposer.tsx`、`apps/web/src/components/chat/useComposerSelection.ts`、`apps/web/src/composerDraftStore.ts` 同步传入双标志；`apps/web/src/routes/__root.tsx` 保持 `opengentPlatformWeb` 优先返回 `hosted-static` 同时保留上游 `/pair` 的 `hostedPairingPageOpened` 状态守卫）；Web 与 Mobile 翻译目录取上游版本后经 `gt generate`、`vp fmt` 重建并补回 OpenGent 译文（Web `zh.json` 5 键、Mobile 各语种 1 键），`node scripts/i18n-check.ts` 通过。跨仓边界专项审查（3a–3d）确认上游未改动桌面端 Origin / CORS 白名单（`apps/server/src/httpCors.ts`、`RemoteRequestHeaders.ts` 无变更）、未改动安装包校验脚本（`scripts/build-desktop-artifact.ts` 无变更）、`CommandPalette.tsx` / `Sidebar.tsx` / `packages/client-runtime` 在 `OPENGENT_REMOTE=1` 平台模式下保持闭环无死胡同，且 Node / pnpm / server 版本无变化，主仓 Gateway / Helm / Runtime 无需配套改动。`make t3code-sdk` 与 `make t3code-sdk CHECK=1` 校验通过（`packages/opengent-sdk` 已最新）。双向完整性核对确认 OpenGent 修改文件相较 `53977ef5e2` 与 `b3c4968a84` `grep -ci opengent` 零减少，33 个非 i18n 重叠文件上游新增行零丢失；`typecheck`、`lint`、`knip:check`、`fmt:check`、`i18n-check` 与默认 / `OPENGENT_REMOTE=1` Web 构建全部通过；逐包测试中 `packages/*`（33/33）、`scripts`（38 通过 / 2 跳过，含 `build-desktop-artifact.test.ts` 37/37 与 `opengent-publish.test.ts` 1/1）、`apps/marketing`（2/2）、`apps/mobile`（281/281，2287 用例）、`apps/desktop`（128 通过 / 5 跳过，含 `src/opengent/**` 6/6 文件 23 用例）、`apps/web`（644/644，5116 用例，含 `src/opengent/**` 47/47 文件 380 用例）全部通过；`apps/server`（解析真实路径 `TMPDIR`）563/572 文件（6869/6898 用例）通过，7 个失败文件 11 处失败（上游新增 `AssetAccess.test.ts` 深层目录用例触发 macOS `PATH_MAX` 1024 字节限制，以及 D-135 既有 6 个本机环境文件）在纯上游 `5693969761` 工作树上 100% 一致复现，无合并回归。
- 版本：版本号与构建 Node 版本未变，`runtime/Dockerfile`（`T3_VERSION=0.1.15`）与 `runtime/t3/build.Dockerfile`（Node `26.14.0`）保持不变。

## D-137 「模型」模块全量可编辑与修改/删除自动联动生效（2026-12-10，有效）

- 背景：在完成 D-136 放开供应商 Base URL 修改后，全量排查「模型」模块（模型网关供应商、模型目录、账户、路由组、策略规则、模型 API Key、Magpie 供应商插件及兼容单连接供应商）发现仍存在多处“创建后不可修改”或“需先手动停用/解绑才能删除”的阻断限制，且修改目录模型名/协议、外部插件类型、账户启停或路由组改名/删除后，关联的路由组、策略、虚拟 Key 与运行实例未能自动联动生效。
- 决策（产品负责人 2026-12-10 拍板确认）：**「模型」下的任何配置项都应当可以直接修改，修改或删除后系统自动联动更新所有相关资源与运行态并使其立即生效**：
  1. **放开模型目录与供应商全部剩余编辑限制并自动联动路由组**：
     - `PATCH /model-gateway/providers/{provider}/models/{model}` 开放修改 `backend_model` 与 `backend_route_ref`（Admin Web 同步开放编辑与编辑态上游模型拾取）。同一事务内自动联动所有引用该条目的路由组成员与 `content_routing.decision_model`：更新模型名/分组、将不再支持的协议自动重映射到供应商与目录共同支持的其他唯一协议（避免重复成员，无替代协议时停用成员）、停用目录条目时停用对应成员，并自动重新发布受影响的已发布路由组（若已无可用成员或手动选中成员被停用则自动停用该路由组）。
     - `PATCH /model-gateway/providers/{provider}` 开放修改自有供应商的 `upstream_provider`（切换非云类型时自动清理过期 `upstream_config`）与外部连接器的 `plugin_key`（同源外部插件间切换，自动重置不兼容的 `single_upstream_account` / 管理选项 / `management_scope`）。同一事务内自动联动刷新引用路由组的发布快照（更新 `members_snapshot[*].plugin_key`）并重映射或停用已清空协议 URL 的成员。
  2. **账户变更、插件卸载与路由组改名/删除全链路自动联动（保持 fail-closed 安全边界）**：
     - 账户增/改/删（`CreateAccount` / `UpdateAccount` / `DeleteAccount`）提交后自动触发 Auto-Groups 对账，与供应商和目录变更保持一致。
     - 允许直接删除 `published` 状态的路由组（移除 `ErrRouteGroupInUse` 拦截）；删除路由组时自动从策略 `conditions.route_group_ids` 与有效模型 API Key `route_group_ids` 清理失效引用——遵循 **fail-closed 原则**：当某策略的 `route_group_ids` 因清理变空时自动停用该策略（绝不放宽为全租户生效），当某虚拟 Key 仅剩最后一个被删 `route_group_id` 时保留原绑定拒绝访问（绝不清空为“允许全部路由组”）。
     - 路由组改名 `model_slug` 时，在同一事务内自动同步替换策略 `conditions.model_slugs` 与有效模型 API Key `model_patterns` 中的精确匹配项（通配前缀保持不变）并记审计。
     - 删除供应商时同步从策略 `actions.prefer_provider_ids` 清理失效 ID，若清理后该策略已无任何有效动作则自动停用该策略并记审计。
     - 卸载 Magpie 供应商插件（`DELETE /model-gateway/provider-plugins/{plugin}`）不再因被供应商引用返回 `412 plugin_in_use`，改为在同一事务内级联删除引用该插件的供应商（连带解绑路由组、清理策略与账户密钥）并触发 Auto-Groups 对账。
  3. **兼容单连接模型供应商（`/model-providers`）放开改址与切换协议类型并自动同步实例**：
     - `PATCH /model-providers/{provider}` 允许直接修改 `type` 与 `base_url` 而无需重新提交 `api_key` 或更换 `secret_id`（移除跨目标复用 `secret_id` 的 409 阻断），并在 `ModelProviderService` 接入实例能力同步队列，变更后自动通知运行中实例同步生效。
  4. **Admin Web 缓存联动与红线保持**：
     - 供应商、目录、账户、同步、插件卸载与路由组保存/删除均联动失效关联的 `routeGroups` / `routeGroupDetails` / `revisions` / `policies` / `modelVirtualKeys` / `globalHealth` 缓存。
     - 所有安全与隔离红线保持不变：凭据信封加密且写后不可读、所有写操作（含自动联动更新）均写只追加审计日志、`FORCE RLS` 租户隔离、SSRF/云元数据阻断及托管 Key 轮换期间并发保护不变。
- 影响：新增 `server/internal/service/model_route_cascade.go` 与对应 OpenAPI / SQLC / Admin Web 能力；无需新增数据库迁移；同步更新 `docs/runtime/guide-admin-tenant.md`。

## D-136 模型网关供应商 Base URL 编辑与保存前探测对齐 Magpie（2026-12-10，有效；部分修订 D-124a）

- 背景：D-124a 与早期模型网关实现禁止修改被路由组引用的供应商的上游地址与隔离范围（返回 `409 CONFLICT`），且对未被引用连接的改址会清空自有供应商的全部已保存账户与密钥、要求外部连接重新填写凭据，并阻止在编辑表单中复用已存凭据探测尚未保存的新地址。结合自动路由组与一键发布路由组机制，几乎所有正常使用的供应商均被路由组引用，导致管理员修正路径、切换中转站域名或区域端点时完全无法修改 Base URL，与 Magpie 的直接编辑体验严重割裂。
- 决策（产品负责人 2026-12-10 确认）：
  1. **允许直接修改被引用供应商的上游地址与隔离范围**：移除 `UpdateProvider` 中的 `ModelGatewayProviderInUse` 409 拦截；路由解析在每次推理时动态读取 `model_gateway_providers` 的最新地址，修改后立即对引用该连接的路由组生效。托管推理 Key 轮换进行中时仍返回 `OPERATION_IN_PROGRESS` 阻止并发改址。
  2. **改址保留已有账户与凭据，清理旧 continuation 绑定并记审计**：修改自有供应商各协议基址 / `upstream_base_url` / `models_url` 不再清空已保存的账户与加密密钥，修改外部连接 `inference_base_url` / `management_base_url` 不再强制重新提交对应凭据；若实际变更了上游后端或隔离范围（`providerBackendChanged`），继续在同一事务内清理旧后端的 `model_continuation_bindings`（返回 `CONTINUATION_EXPIRED`），并完整记录改址主机与 `endpoints_changed` 审计日志。外部连接 `dedicated` 管理级别的重新确认与跨租户唯一性校验保持不变。
  3. **编辑中允许复用已存凭据探测新地址**：移除 `prepareTransientProbe` 与 Gateway `modelgateway_probe.go` 中复用 `provider_id` 时的目标地址绑定拦截，允许租户管理员在修改已保存连接的地址后直接发起协议探测与模型拉取；控制面与 Gateway 的 SSRF / 云元数据 / 链路本地 / 回环地址与 DNS 重绑定拦截、租户隔离、停用拦截与 `ModelCredentialAtVersion` 原子版本校验均保持不变。
- 影响：部分修订 D-124a 第 2 条中关于改址作废账户、外部连接强制换钥及已存凭据探测地址绑定的条款；同步更新 OpenAPI、SQLC、Admin Web 错误文案与 `docs/runtime/guide-admin-tenant.md`。

## D-135 T3 Code 基线更新到上游 main `03aa57aa65`（2026-12-10，有效）

- 背景：上游 main 已到 `03aa57aa65`（`v0.1.16-nightly.20261210.5992`（`689f274589`）之后 48 个提交），比 D-132 基线多 206 个提交；`apps/server/package.json` 版本仍为 `0.1.15`，`engines.node` 仍为 `26.14.0`，`packageManager` 仍为 `pnpm@12.26.0`，锁文件未变化。
- 决策：t3code#114（merge commit `433ae062a3`）以 `b3c4968a84` 为基点合并上游，主仓库锁定该提交。冲突 25 处：3 处源码文件保留双方改动（`apps/web/src/components/settings/SettingsPanels.tsx` 保留上游新增的 `usage-limits-show-used` 设置行并维持 OpenGent 的 `OpengentLanguageSetting` 门控，`apps/web/src/routes/__root.tsx` 同时保留 `OpengentLastThreadTracker` 与上游外提的 `DesktopAppActivationCoordinator`，`apps/web/src/state/shell.ts` 保留 `visibleEnvironmentCatalogAtom` 并将上游 `catalogHasExpectedPrimary` 按 `!opengentRemote || get(environmentScopeAtom).mode === "local"` 门控，避免 OpenGent 平台模式因隐藏主环境而阻塞启动）；22 个 Web/Mobile 翻译目录取上游版本后经 `gt generate`、`vp fmt` 重建并补回 OpenGent 译文（Web 5 键、Mobile 1 键），`i18n-check` 通过。执行 `make t3code-sdk` 同步主仓 PR #526（D-133 / D-134）更新后的 TypeScript SDK 副本（`make t3code-sdk CHECK=1` 通过），在 `packages/opengent-i18n` 补充 `gemini` 协议文案并将 `SKILL_SCAN_BLOCKED` / `MCP_SCAN_BLOCKED` / `PROVIDER_PLUGIN_NOT_ALLOWED` 归类为 `adminOnlyErrorCodes`，在 `apps/web/src/opengent/localPlatformModels.ts` 收窄 `ModelGatewayEndpoints` 协议索引。`grep -ci opengent` 核对 520 个 OpenGent 修改文件（及上一轮合并前基点 `13680bf1c9` 520 个文件）零减少，29 个重叠非 i18n 文件上游增量零丢失；`typecheck`（48/48）、`lint`、`knip:check`、`fmt:check`、`i18n-check` 与默认 / `OPENGENT_REMOTE=1` Web 构建全部通过；逐包测试中 `packages/*`（33/33）、`apps/{marketing,mobile,desktop,web}`（其中 `apps/web` 642/642 文件、4996/4996 用例）全部通过，`apps/server`（解析真实路径 `TMPDIR`）561/569 文件通过，6 个失败文件 10 处失败（`ProjectionStore.test.ts` ×2 为本机 Node 26.15.0 内置 SQLite 输出 `USING COVERING INDEX`，以及 `GitVcsDriver.test.ts` ×4、`GitVcsDriverCore.test.ts` ×1、`ClaudeAdapterV2.test.ts` ×1、`ClaudeAgentSdkQueryRunner.test.ts` ×1、`AntigravityDriver.test.ts` ×1）均在纯上游 `03aa57aa65` 工作树上 100% 一致复现，无合并回归。
- 版本：版本号与构建 Node 版本未变，`runtime/Dockerfile`（`T3_VERSION=0.1.15`）与 `runtime/t3/build.Dockerfile`（Node `26.14.0`）保持不变。

## D-134 模型网关第三方插件 OS 级沙箱与白名单准入、OTLP 正文外发独立门控及 Skill 高危扫描阻断策略（2026-12-09，有效）

- 背景：在完成 Wave 2（Magpie / OpenCode v1 供应商插件、元数据级 OTLP 导出、`skillscan` 静态扫描）并发起 Claude Code 3 路深度安全复核后，识别出三项涉及多租户安全边界的架构治理决策需要明确落盘：
  1. 第三方 npm / `github:` 插件代码通过 `import()` 在 Gateway 宿主内执行，即使有 `--ignore-scripts`、每租户独立进程/HOME、fd 3 IPC、全目录树摘要校验与 Go SSRF 出站代理，同 UID 进程在 Linux 上仍存在读取宿主机 `/proc/<ppid>/environ` 与任意未经审批社区包的风险；
  2. 租户级 OTLP 导出器的 `include_bodies` 复用 D-129 `allow_body_capture` 会导致开启控制面短周期正文排障的租户即可向外部 OTLP 接收器外发正文，扩大数据外泄面；
  3. `skillscan` 扫描出的 `high` 风险条目此前仅做记录与告警展示（advisory），企业租户缺乏在 Skill 管理面一键开启硬拦截的治理能力。
- 决策（产品负责人 2026-12-09 拍板确认）：
  1. **Magpie 供应商插件实行「OS 级 `bwrap` 空网络沙箱 + 平台 spec 白名单审批 + 全目录树摘要锁定」三层防护**：
     - **OS 级隔离（`model_gateway.plugin_sandbox_mode`）**：Gateway 新增 `plugin_sandbox_mode` 配置（`auto` 默认 / `bwrap` 强制 / `off` 关闭）。在 Linux 启用 `bwrap` 时，以 `--unshare-all --die-with-parent --new-session --clearenv --proc /proc --dev /dev --tmpfs /tmp`（**不含 `--share-net`**，赋予空网络命名空间）启动插件宿主进程，将系统运行时目录与插件安装槽位 `node_modules`（含提升依赖）设为 `--ro-bind` 只读，仅挂载该租户专属 `HOME` 与单个经认证的 Go `egress.GuardPublicTransport` Unix Domain Socket 文件；彻底阻断插件读取宿主机 `/proc/<gateway-ppid>/environ`、访问宿主机文件，或通过原生 `net`/`http`/`curl` 绕过代理直连宿主机回环、RFC1918 内网及云元数据（`169.254.169.254`）。在生产模式（`mode=production`）下，`auto` 与 `bwrap` 均在启动时探活 `bwrap` 命名空间能力并默认 fail-closed（拒绝无沙箱启动），仅允许管理员显式设置 `plugin_sandbox_mode=off` 放弃 OS 沙箱。
     - **平台级 spec 白名单（`provider_plugin_allowed_specs`）**：平台模型网关设置新增 `provider_plugin_allowed_specs` 白名单（默认空列表 = 严格默认拒绝），支持精确包名/版本（如 `@scope/pkg`、`@scope/pkg@1.2.3`、`pkg`、`github:owner/repo`、`github:owner/repo#<sha>`）、作用域通配（`@scope/*`、`github:owner/*`）或显式 `*`（仅限单租户/私有化可信场景）。其中对于 `github:` 条目，未在白名单显式固定 `#ref` 的条目与 `github:owner/*` 通配符一律拒绝租户携带自定义 `#ref`（防止注入 Fork SHA 绕过审查）。安装、同步、启用、供应商绑定、登录及推理路由构建全链路强制校验；平台移除白名单条目后，已有插件在下次推理路由立即失效。
     - **完整性与出站红线保持**：继续保持安装期精确版本与全目录树 SHA-256 摘要锁定、每 `(tenant_id, spec)` 进程与 Go 侧签发 OAuth Session 强隔离、fd 3 独占 IPC 及 Unix Socket Go `egress.GuardPublicTransport` 出站代理。
  2. **OTLP 正文外发增设独立平台总闸门 `allow_otlp_body_export`（默认 `false`）**：
     - 在 `ModelGatewaySettings` 与 `ModelGatewayD129Gates` 中新增独立平台开关 `allow_otlp_body_export`（默认关闭）。
     - 租户 OTLP 导出器启用 `include_bodies` 与 Gateway 运行时附带正文预览须同时满足四重合取：`platform.allow_otlp_body_export && platform.allow_body_capture && tenant.model_gateway_body_capture && exporter.include_bodies`。未获平台放开时，创建/更新开启 `include_bodies` 直接拒绝，已存导出器在运行时亦自动降级为纯元数据导出。
  3. **Skill 高危安全扫描处置策略内嵌至「能力中心 → Skill 管理」（`skill_scan_high_action`）**：
     - 在租户 `SecurityPolicy` 中新增 `skill_scan_high_action`（`warn` 默认仅告警 / `block` 严格阻断），管理入口直接置于 Admin Web「能力中心 → Skill 管理」页签内。
     - 当策略为 `block` 时，控制面在创建、导入、上传新版本等发布路径同步拦截 `skillscan.StatusHigh` 的 Skill；同时在实例能力下发（`InstancePayloadWithOptions`）阶段实时过滤跳过 `scan_status == 'high'` 的已有 Skill 并记审计，策略切换自动触发全租户运行实例能力对账。
- 理由 / 放弃的选项：
  - 放弃“仅在文档提示风险而不加白名单和 `bwrap`”：多租户场景下必须提供默认拒绝的白名单与可验证的 OS 命名空间边界，避免单一 `allow_provider_plugins` 开关等价于对 Gateway 宿主开放任意代码执行。
  - 放弃“把 `skill_scan_high_action` 藏在全局安全设置页”：Skill 扫描策略与 Skill 导入/版本审查高度贴合，直接内置在 Skill 管理页签可显著降低管理员配置路径与认知成本。
- 影响：补充细化 D-129 / D-133 中第三方插件、OTLP 导出与 `skillscan` 的治理边界；新增 `model_gateway.plugin_sandbox_mode` 部署配置、`ModelGatewaySettings.{allow_otlp_body_export, provider_plugin_allowed_specs}` 与 `TenantSecurityPolicy.skill_scan_high_action` OpenAPI 契约（向后兼容，无破坏性迁移）。

## D-133 Magpie 功能深度对齐边界确认与分期演进路线（2026-12-09，有效）

- 背景：在完成模型网关内核对齐（D-124a / D-125a / D-127）与能力市场导入对齐后，经对 `yetone/magpie`（`d61c56f`）与 OpenGent 全栈交叉核查，识别出 Admin Web 多处已备后端但未暴露的体验缺口，以及 5 项涉及既有 D-076 / D-105 / D-126 / D-129 契约边界的产品扩展点。产品负责人于 2026-12-09 逐项确认以下边界并确立分期实施顺序。
- 决策：
  1. **MCP 连接测试允许解析只读 `tools/list` 元数据（部分扩展 D-126）**：放开 `POST /mcp-servers/{id}:test`（及相关探测流程）解析只读工具名与描述元数据，为后续 Admin Web 工具清单预览与按工具禁用（`disabled_tools`）提供契约基础；仍禁止记录或回显凭据、原始请求头与业务工具调用参数。
  2. **落地 D-129 平台+租户双层观测与策略开关**：确认在控制面与网关按「平台总闸门 + 租户显式开关、默认关闭」落地 D-129 专项能力，包括请求/响应体预览与归档、PII 脱敏记录左右对照、上游错误详情透传、以及策略引擎的 System Prompt 注入与有界正则规则；任何情况下仍严禁将明文密钥/Token 写入日志、归档或错误响应。
  3. **扩展 D-076 / D-122 账本元数据白名单**：批准向模型请求账本与尝试元数据追加以下不含提示词正文的纯元数据字段：`reasoning_tokens`、`cache_write_1h_tokens`、`stop_reason`、`stream`、以租户密钥 HMAC 后的 `session_id`、上下文各段纯字节计数，以及意图路由命中的规则 ID 与置信度枚举。
  4. **启动元数据级 OTLP 导出建设（部分修订 D-105）**：不再将 OpenTelemetry 保持为完全未实现状态，确认启动平台级与租户级元数据 OTLP 导出（遵循 GenAI Semantic Conventions，默认仅导白名单元数据，正文导出须走 D-129 双层开关）。
  5. **将 `Instructions` 与 `Subagents` 纳入 Capabilities 一等公民**：确认在能力中心（`domain/capability.go`、OpenAPI、Admin Web 与 `runtime-agent` 下发层）新增统一指令（`Instructions`，如 `CLAUDE.md`/`AGENTS.md` 分块管理）与子代理（`Subagents`）两类能力，复用租户/项目作用域与审批审计模型。
  6. **分期推进路线**：
     - **Wave 1（立即实施）**：「Admin Web 快速对齐 + 13 项 Quick Wins 修复」——贯通本次批准的 `reasoning_tokens` / `cache_write_1h_tokens` / `stop_reason` / `stream` 账本字段，暴露 `llm_usage_events` / `llm_usage_hourly` / `llm_attempt_usage_events` 与 `modelmeta` / `ModelSync.reappeared` 已有数据，补齐虚拟 Key 路由组/实例绑定与可用模型下拉、外部连接器 `price_rate`/`count_free`、个人用量页 `/account/llm-usage`、Dashboard LLM 概览、用量/请求图表筛选与自动刷新、账号行内启停与冷却状态、实例能力同步面板及若干前端 Bug 修复。
     - **Wave 2+（分期推进 P0 新能力）**：按优先级分阶段交付剩余 5 个 Agent 的 MCP 同步适配器、Skill/MCP 静态安全扫描（`skillscan`）、AWS Bedrock/Vertex/Azure 原生鉴权与预设、虚拟 Key 可编辑与多周期配额、内置联网搜索 MCP、远程 MCP OAuth 2.1（`mcpauth`）、多渠道企业告警中心、Instructions/Subagents 一等公民及元数据 OTLP 导出。
- 影响：部分扩展 D-076 / D-122 元数据白名单与 D-126 测试元数据范围，部分修订 D-105 OpenTelemetry 状态；默认保守安全与多租户隔离红线（信封加密、`FORCE RLS`、写后不可读密钥、云元数据与私网默认拒绝、只追加审计）保持不变。

## D-132 T3 Code 基线更新到上游 main `378973a2e0`（2026-12-09，有效）

- 背景：上游 main 已到 `378973a2e0`（`v0.1.16-nightly.20261209.5954`（`33b80b322f`）之后 15 个提交），比 D-130 基线多 321 个提交；`apps/server/package.json` 版本仍为 `0.1.15`，`engines.node` 仍为 `26.14.0`，`packageManager` 仍为 `pnpm@12.26.0`，锁文件未变化。
- 决策：t3code#113（merge commit `b3c4968a84`）以 `13680bf1c9`（含 t3code#112 / D-131 改动）为基点合并上游，主仓库锁定该提交。冲突 30 处：8 处源码文件保留双方改动（`apps/desktop/vite.config.ts` 保留 `__OPENGENT_REMOTE__` 并合入 `__T3CODE_BUILD_CONNECT_CONFIG__`，`apps/web/src/cloud/publicConfig.ts` 保留 T3 Connect 门控后调用 `resolveConnectConfig()`，`packages/client-runtime/src/composerThreadItems.ts` 将上游 `foldSearchQuery()` 与 OpenGent `displayLabel` 匹配合并，`apps/server/src/orchestration-v2/Adapters/CodexAdapterV2.ts` 保留双导入，`apps/server/src/server.ts` 保留 `AnalyticsService.layer` 的 `layerServerSettings` 并改用 `layerExternalLauncher`，`apps/web/src/components/ThreadNotificationCoordinator.tsx` 先检查 `revealThreadPopout()` 再执行 `showNotificationMode()`，`apps/web/src/components/chat/ChatComposer.tsx` 与 `ProviderModelPicker.tsx` 将上游新增的 `canAddProvider` / `onAddProvider` 入口按 `!opengentPlatform` / `providerSetupAvailable` 门控）；22 个 Web/Mobile 翻译目录取上游版本后经 `gt generate`、`vp fmt` 重建并补回 OpenGent 译文（Web 5 键、Mobile 1 键），`i18n-check` 通过；在 `apps/desktop/src/opengent/OpengentPlatformAuthService.test.ts` 补齐上游 `ElectronShell` 新增的 `showItemInFolder` stub。执行 `make t3code-sdk` 同步 TypeScript SDK 副本（`packages/opengent-sdk/lib/index.d.ts` 新增 8 行），`make t3code-sdk CHECK=1` 通过。`grep -ci opengent` 核对 520 个 OpenGent 修改文件（及上一轮合并前基点 `adf4c6cec8` 517 个文件）零减少，63 个重叠非 i18n 文件上游增量零丢失；`typecheck`（48/48）、`lint`、`knip:check`、`fmt:check`、`i18n-check` 与默认 / `OPENGENT_REMOTE=1` Web 构建全部通过；逐包测试中 `packages/*`（33/33）、`apps/{marketing,mobile,mobile-nitro,desktop,web}` 全部通过，`apps/server` 11 个失败文件中 6 个为 macOS `/var` → `/private/var` `TMPDIR` 符号链接问题（解析真实路径后 6/6 全部通过），其余 5 个文件 8 处失败（`GitVcsDriver.test.ts` ×4、`GitVcsDriverCore.test.ts` ×1、`AntigravityDriver.test.ts` ×1、`ClaudeAdapterV2.test.ts` ×1、`ClaudeAgentSdkQueryRunner.test.ts` ×1）均在纯上游 `378973a2e0` 工作树上完全一致复现，无合并回归。
- 版本：版本号与构建 Node 版本未变，`runtime/Dockerfile`（`T3_VERSION=0.1.15`）与 `runtime/t3/build.Dockerfile`（Node `26.14.0`）保持不变。

## D-131 Runtime 镜像自描述自动登记、CLI 分层预装与统一声明式 T3 Provider 策略（2026-12-08，有效）

- 背景：
  1. Runtime 版本承担实例镜像摘要固定、新旧混部 `features` 门控、灰度/拉黑、自定义镜像基底、沙箱模板缓存与快照兼容等强耦合职责，不可移除；但镜像缺少自描述元数据，导致每次同步 T3 Code 上游基线（D-101 / D-130）都要手工复制摘要、填表单并手勾 `features`（漏勾静默降级），运维成本高且易出错。
  2. Agent 目录在默认“Runtime 镜像（预装）”模式下基本空转：内置 Agent 版本行只记账不生效，内置 Agent 的 `enabled_by_default` 为无读取逻辑的死开关，租户反而无法禁用内置 Agent；而独立维护的 `agent-packages` 制品通道（通道 B）仅支持 Docker / SSH 下的 `claude-code` / `codex`，对 K8s 与全部沙箱目标均不可用。
  3. 远端平台实例（Go `runtimeagent/config.go` + `adapter/*`）与桌面本地模式（D-098，TS `localPlatformModels.ts`）各自手写一套 Provider 配置改写规则，已出现能力漂移（本地写死仅支持 Claude / Codex，不支持 Qwen / OpenCode 等）；同时上游 T3 Code 已提供原生企业策略机制 `ManagedPolicy` / `ManagedProviders`（`allowedDrivers`、字段 pin、`vetWrite`）。
  4. D-129 已在规范层将平台模式个人订阅登录（R8 / D-074）从绝对硬禁令调整为默认保守的平台/租户可配置开关，需要配套的代码开关、出站联动与成员自助申请流程。
- 决策（产品负责人 2026-12-08 确认，实施方案见 `docs/design/plan-runtime-provider-catalog.md`）：
  1. **Runtime 版本保留概念、消灭手工登记**：Runtime 镜像构建时写入 OCI Image Config Labels（`io.opengent.runtime.*`）及镜像内只读清单 `/opt/opengent/runtime.json`，自描述版本、内置 CLI 版本与全部 `features`。支持 CI / CLI 按镜像摘要自动登记（`POST /api/v1/runtimes:register-from-image` 与 `ogctl platform runtime register --from-image`）及控制面启动按部署配置幂等引导；自动触发验证，晋升策略 `runtime_registration.auto_promote` 默认保持 `"manual"`（验证通过后由管理员一键发布/设为默认，可选开启 `"on_verified"`）。Admin Web 隐藏或只读展示可从镜像推导的字段。
  2. **CLI 交付收敛为两层（部分修订 D-074，两步废弃通道 B）**：
     - **核心 CLI 统一预装进 Runtime 镜像（通道 A）**：除既有 `claude-code`、`codex` 外，Phase 2 首批扩展预装 **`opencode`、`pi`、`antigravity`（`agy` CLI）**，置于 `runtime/Dockerfile` 独立可缓存层，日常升级与回滚跟随 Runtime 版本（Phase 0 先实测镜像体积、沙箱模板上限及各 CLI 网关/认证模式）；`cursor`、`kiro`、`fx`、`muse` 暂不预装进默认镜像。
     - **泛化 `og-init` 启动期受审安装为全目标应急/长尾通道（通道 C）**：将原有仅限 `kind=acp` 的 `oginit/acpinstall` 泛化为支持全部目标（Docker / SSH / K8s / 沙箱）的按 `sha512`/`sha256` 校验安装与持久卷缓存通道，用于 `qwen-code` 等长尾/ACP CLI 及核心 CLI 的 CVE 应急覆盖；CVE 处置顺序确立为“秒级 `allowedDrivers` 拉黑止血 → 自动重打 Runtime 镜像灰度 → 通道 C 覆盖兜底”。
     - **两步下线 `agent-packages` 通道（通道 B）**：停止扩展，先折叠隐藏并标为高级/废弃；严格遵守 `AGENTS.md` 契约，保留已发布 OpenAPI `operationId` 与数据库表向前兼容。
  3. **Agent 目录重构为统一声明式「T3 Provider 策略与配置改写中心」**：
     - 以 T3 Code 原生 `ProviderDriverKind` 为统一标识，代码常量承载权威能力矩阵，清理 `enabled_by_default` 死开关，补齐租户按 driver 启停（含禁用 `codex` / `claudeAgent`）能力，并与「模型来源」整合管理。
     - 服务端下发统一的声明式 `ProviderRewriteSpec` 改写清单，**远端平台实例与桌面本地模式（D-098）共用同一份协议映射、改写模板与模型列表，仅凭据绑定层分叉**：远端实例始终注入 `127.0.0.1` 回环代理地址 + `og-ph-…` 占位凭据（真实 Key 绝不入沙箱）；本地桌面模式注入公网网关地址 + 项目级可撤销 Model API Key。
     - 远端实例引入 T3 Code 原生 `ManagedPolicy`（`og-init` 原子写入只读 `/etc/t3code/policy.json`）承接 `allowedDrivers`、启动字段锁定（`binaryPath`/`launchArgs`/绕过字段）与受管环境变量锁定，逐步削减 `t3code/` 子模块内的私有补丁面；`runtime-agent` 继续负责热同步 `customModels` 与 `acpRegistry` 本地条目。当租户禁用全部 Provider 时（`allowedDrivers` 不可为空数组），允许进入实例使用终端、文件与 IDE，仅在发起 AI 对话时明确提示管理员未启用任何 Provider。
  4. **落地 D-129 个人订阅开关与「自由选 Driver + 一键申请」机制**：
     - 平台设置新增总闸门 `platform_settings.provider_policy`（`allow_personal_provider_login` 默认 `false`）与允许开放的 driver 白名单；租户 `tenants.security_policy` 新增 `ProviderPolicySwitches`（`allow_personal_provider_login` 默认 `false`、租户级 driver 子集、`allow_member_provider_requests`），默认保持 R8 企业合规基线。对 `antigravity` 等支持多种认证（`gemini-api-key`、`agent-platform`、`oauth-business`、`oauth-personal`）的预装驱动，OAuth 个人登录与未走网关的外联模式严格受 D-129 开关与出站预设管控，默认不启用。
     - 桌面本地模式允许用户自由添加任意 Provider，命中平台已开通的网关型 Provider 时提供一键改写接入平台模型；远端实例在设置页展示全部已知 Driver，已开通的可直接启用并自动注入改写配置（锁定启动字段），未开通的可发起 `provider_enable_requests` 审批申请（复用 `egress_rule_requests` 模式，开启 `FORCE RLS`），批准后原子启用租户策略、更新 `allowedDrivers` 并按需联动出站预设。
- 理由 / 放弃的选项：
  - 放弃“直接删除 `runtime_versions` 表”：实例摘要锚点、混部 `features`、灰度/拉黑、自定义镜像与沙箱模板均强依赖它，运维负担源于人工流程而非概念本身。
  - 放弃“把全部 10 个 T3 Provider 无差别预装进默认镜像”：避免 `cursor`/`kiro`/`fx`/`muse` 无意义膨胀自定义镜像与沙箱模板；首批仅按实际高频需求预装 `claude-code`、`codex`、`opencode`、`pi`、`antigravity`。
  - 放弃“远端实例放开自由编辑 `binaryPath`/`launchArgs` 或直接下发真实 API Key”：违背沙箱安全边界与凭据代换红线（D-057）。
  - 放弃“一次性物理删表删接口”：违背已发布 `operationId` 不可删与两步向前兼容迁移约束。
- 影响：
  - 部分修订 D-074（不再强制所有新增/ACP Agent 仅限启动期安装，预装与通道 C 分层共存，通道 B 两步下线）；
  - 为 D-129 第 3 条确立具体数据模型、四处联动机制与审批出站联动设计；
  - 同步更新 PRD v1.51（§9、§18.2 第 10 项），按 `docs/design/plan-runtime-provider-catalog.md` 的 Phase 0–4 分阶段实施，各阶段落地后同步更新 `docs/runtime/`。

## D-130 T3 Code 基线更新到上游 main `d6af543d8f`（v0.1.15）（2026-12-08，有效）

- 背景：上游 main 已到 `d6af543d8f`（正式标签 `v0.1.15` / `v0.1.15-nightly.20261208.5887`（`4a68c84103`）之后 6 个提交），比 D-125 基线多 192 个提交；`apps/server/package.json` 版本升至 `0.1.15`（npm 已发布 `t3@0.1.15`），`engines.node` 升至 `26.14.0`，`packageManager` 升至 `pnpm@12.26.0`。
- 决策：t3code#110（merge commit `342736b361`）以 `adf4c6cec8`（含 t3code#108 与 t3code#109）为基点合并上游，主仓库锁定该提交。源码文件零合并冲突（57 个重叠文件全部干净自动合并，`apps/server/package.json` 保留 `node-pty` 精确固定 `1.2.0-beta.15` 与 `jose`，`pnpm-workspace.yaml` 保留全部 OpenGent 安全 overrides 与 CVE 补丁）；22 个 Web/Mobile 翻译目录取上游版本后经 `gt generate`、`vp fmt` 重建并补回 OpenGent 译文（Web 5 键、Mobile 1 键），`i18n-check` 通过；`pnpm-lock.yaml` 按 `pnpm@12.26.0` 重新生成。`make t3code-sdk CHECK=1` 通过（SDK 副本无变更）；在 `packages/opengent-i18n/src/errorCodes.ts` 将 PR #109 引入的模型网关协议错误码 `POLICY_DENIED` 纳入 `adminOnlyErrorCodes` 以通过 `apps/web` 错误码完备性测试。`grep -ci opengent` 核对 431 个 OpenGent 修改文件零减少，上游增量行核对零丢失；`typecheck`、`lint`（0 errors）、`knip:check` 与默认 / `OPENGENT_REMOTE=1` Web 构建全部通过；逐包测试中 `packages/*`（33/33）、`scripts`、`oxlint-plugin-t3code`、`infra/{relay,task-cache}`、`apps/{marketing,mobile,desktop,web}` 全部通过，`apps/server` 的 10 个文件 14 处失败与 `AntigravityDriver.test.ts` 挂起均在纯上游 `d6af543d8f` 工作树上完全一致复现，无合并回归。
- 版本：`runtime/Dockerfile` 的 npm 回退版本更新为 `t3@0.1.15`；`runtime/t3/build.Dockerfile` 基础镜像与 `VP_NODE_VERSION` 同步更新为 `26.14.0`；按产品负责人指示以 `v0.1.15` 发布平台版本（D-101），同步 Go / Python / TypeScript SDK、Helm Chart 为 `0.1.15`，并经 t3code#111（`11aa99c1fb`）同步客户端内置 SDK 版本号。

## D-129 放开模型网关正文/能力/扩展边界与平台模式个人订阅登录硬限制，改为默认保守的可配置开关（2026-12-07，有效）

- 背景：D-076、D-078、D-122、D-127 及 PRD §6.5 / §11.3（R8）将模型网关正文零落盘/零回显、网关禁止注入或代执行工具、策略引擎禁止正则/脚本与动态扩展、以及平台模式禁止个人订阅登录定为不可配置的绝对红线。在私有化/单租户部署、深度排障、与上游 Magpie / T3 Code / LiteLLM 等工具能力对齐的实际诉求下，一刀切硬禁止制约了产品演进。产品负责人 2026-12-07 确认取消上述四类内容与功能硬禁令，按 D-083 模式统一改为默认保守的可配置开关。
- 决策：
  1. **放开 D-076 / D-078 / D-122 模型网关正文与能力硬限制**：不再将“禁止正文日志/抓包归档/回显上游错误正文”与“网关严禁注入工具、代执行工具调用、内置搜索/抓取、记忆、Artifacts 或后台探测”作为不可配置的硬红线；改为平台/租户显式开关控制（默认关闭，未开启时保持 D-076 元数据白名单与 D-122 既有默认行为不变）。开启后允许按策略采集或归档请求/响应正文、透传或回显上游原始错误详情，并允许按需引入网关侧内容、工具及扩展能力。**任何情况下仍严禁将明文密钥、API Key、凭据或令牌写入日志、审计、归档或错误响应。**
  2. **放开 D-127（及 D-082）模型网关扩展与策略硬限制**：不再硬性禁止策略引擎中的正则匹配、脚本/钩子、外部护栏调用、动态扩展/插件加载或更高权限的外部连接器管理通道；改为平台下限 + 租户显式开关控制（默认保持 D-127 无正则声明式纯内存引擎、D-082 构建期摘要校验与最小只读连接器通道）。开放高阶扩展时应配套超时、资源上限与审计记录。
  3. **放开 R8（及 D-074）平台模式个人订阅登录硬限制**：不再在平台模式无条件禁用 Claude / ChatGPT / Qwen 等个人订阅登录或强制屏蔽个人登录型 ACP Agent；改为平台/租户显式开关控制（默认关闭以保持现有企业合规基线，开启后按开关放行客户端登录入口、认证 RPC、包装脚本登录子命令并暂停 `og-init` 订阅凭据清理，开关变更记审计）。开启后各 Agent CLI 订阅服务条款与数据合规责任由开启方租户承担。
  4. **保留不变的基础安全隔离红线**：信封加密与密钥只写不读、PostgreSQL `FORCE RLS` 与跨租户隔离、实例成员私有性与 Break-glass 审计、Gateway 认证头剥离与云元数据/私网出站默认拒绝、以及只追加审计日志保持硬红线不变。
  5. **设计先行与分步落地**：本决策先在规范与设计文档（`AGENTS.md`、`decisions.md`、`prd-opengent.md`）解除硬限制；具体开关的 OpenAPI、数据库迁移、Gateway/Runtime 实现及 `t3code/` 子模块适配按后续专项 PR 逐步实施，运行时文档（`docs/runtime/`）随代码 PR 同步更新。
- 理由：将产品形态与合规偏好从写死的代码禁令收敛为“默认保守、可审计、按需开启”的平台/租户开关，既保留现有多租户生产部署的零破坏默认基线，又为单租户私有化与上游能力对齐解除制度性阻塞。
- 影响：同步更新 `AGENTS.md` 与 `docs/design/prd-opengent.md`（v1.49）；部分修订 D-074、D-076、D-078、D-082、D-083、D-122、D-127 的硬限制条款。
- D-076 / D-122 元数据白名单补充（2026-12-08）：`llm_attempts` 新增只含元数据 ID/枚举的 `matched_policy_ids`（命中策略 ID 列表）与 `content_route_source`（`"" | "rule" | "decision_model"`），供单次请求故障切换排障抽屉展示，严禁写入提示词正文、关键词或敏感值。

## D-128 将 CubeSandbox 与 Perplexity SPACE 从 `e2b` 拆分为独立驱动（2026-12-07，有效）

- 背景：D-062 原定以单一 `e2b` 驱动通过应答状态码自动识别 CubeSandbox 与 Perplexity SPACE（ECW）方言。实测落地后暴露三类问题：① 能力声明失真——SPACE 不支持 `fromImageRegistry`（400）与 `PUT /sandboxes/{id}/network`（501）、`DELETE /templates/{id}`（501），但在 `e2b` 下仍声明 `CustomImage=true`，需靠运维手工关闭目标开关；CubeSandbox 允许私网入口却触发 E2B 的 `platform_entry_private` 误报；② 运行时靠 404/405/501/503/400 猜测方言脆弱且每次启动多出无效往返；③ SPACE 专有的 `/etc/passwd` 补账号脚本与 503 暂停回收容忍混入标准 E2B 路径。
- 决策：
  1. 拆分为三个对外独立驱动：`e2b`（仅标准 E2B 云与 E2B Embed，保留可选 `egress=platform` 与 SaaS `ReapplyTunnelEgress`）、`cubesandbox`（仅自托管，直调 `POST /templates` 与 `Host` 路由，`CustomImage=true`，仅 `tunnel` 出站，不报 `platform_entry_private`）、`space`（仅自托管，原生声明 `CustomImage=false`，别名就绪免调 `GET /templates/{id}`，直走 `Host` 路由、保留 `accountScript` 与 `pause` 503 容忍，不实现 `EgressApplier`/`TemplateRemover`，直连私网报 `platform_entry_private`）。
  2. 共享的 E2B REST 与 `envd` Connect-RPC 底层实现抽为内部包 `server/internal/provider/sandbox/e2bwire`，复用留在代码层，对外驱动类型与能力声明保持严格对齐；新增向前兼容迁移 `20261207230000_sandbox_split_e2b_drivers.sql` 扩展 `driver` 与自托管 `hosting` 约束，同步更新 OpenAPI、三套 SDK 与 Admin Web 表单/详情/平台驱动开关。
  3. 后续新接入第三方或兼容沙箱平台均按独立驱动注册，不再往 `e2b` 追加方言分支。
- 理由：显式拆分驱动后，调度器、自定义镜像过滤、出站方式门控、私网告警、管理开关与前端提示全部精确匹配各平台真实能力；同时保留 `e2bwire` 内部复用，避免重复维护停机栅栏、凭据脱敏与 IPv4 出站固定等高危逻辑。
- 影响：D-062 的单驱动方言识别策略废弃（`runtime/Dockerfile` 自带 CubeSandbox `envd` 的构建决定保留）；存量以旧 `e2b` 接入的 CubeSandbox / SPACE 目标可在无未清除实例时在机器详情切换为新驱动。

## D-127 模型网关受控扩展：摘要校验 LiteLLM 连接器与租户级声明式策略引擎（2026-12-07，默认基线有效；扩展/正则/权限硬禁令已由 D-129 修订为可配置开关）

- 背景：在完成内建 Magpie 对齐（D-124a / D-125a）与远程 MCP 代理（D-126）后，租户需要两类受控扩展能力：① 接入业界广泛使用的 LiteLLM Proxy 作为外部模型网关后端，沿用平台构建期 SHA-256 摘要校验与最小权限管理通道，绝不引入任意外部代码加载；② 在多租户边界内为模型网关请求配置细粒度护栏与路由偏好（例如夜间/指定模型输出 Token 封顶、派发前拦截、优先路由连接、按流量强制开启纯内存 PII 脱敏），同时严格遵守 D-076 / D-122 不执行任意用户脚本、不发起外部网络调用、不落盘提示词正文的红线。
- 决策：
  1. **构建期摘要校验的 LiteLLM Proxy 外部连接器（`plugin_key = "litellm"`，`mgp_00000000000000000000000005`）**：新增 `server/internal/modelgateway/connector/litellm` 及兼容性清单 `catalog/compatibility/litellm.json`（锁定上游 MIT 版本 `v1.72.2`，经 `make gen` / `mgdigest` 写入 `digests_gen.go` 启动 fail-closed 校验），支持 `chat`、`responses`、`anthropic` 三种协议与 `GET /v1/models`，使用 `Authorization: Bearer` 鉴权并采集 `X-LiteLLM-Call-Id` 追踪 ID；管理能力仅开放只读 `inference` 级别（白名单仅含 `GET /key/info` 预算查询与 `GET /model/info` 模型单价查询，严格丢弃 `key`/`litellm_params`/`metadata`，不持有 LiteLLM master key，永远拒绝写操作与日志端点）；数据库迁移扩展 `model_gateway_providers` 与 `model_gateway_plugins` 的 `plugin_key` 约束并登记默认停用的 `litellm` 插件，`goose Down` 对现存 `litellm` 连接加表级 `SHARE` 锁 fail-closed 保护。
  2. **租户级纯内存声明式策略规则引擎（`model_gateway_policies`，`mgpol_` ULID）**：
     - 持久化表 `model_gateway_policies` 带 `tenant_id` 与 `FORCE ROW LEVEL SECURITY`，每租户上限 100 条；写入口校验名称唯一性（409）、字段静态合法性及引用的 `project_ids`/`route_group_ids`/`prefer_provider_ids` 必须归属当前租户（400），并写入 `audit_logs`；读与干跑模拟开放给租户管理员与审计员（`model_gateway_policy.read`），增删改仅限租户管理员（`model_gateway_policy.manage`），跨租户一律返回 `404`。
     - 纯声明式、零正则（模型匹配仅支持精确名或单尾部 `*` 前缀，免疫 ReDoS）、零外部 I/O、零工具执行的纯内存评估器（`server/internal/modelgateway/policy`）：按 `(priority ASC, id ASC)` 确定性单趟 O(N) 评估。元数据条件（`caller_kinds`、`project_ids`、`route_group_ids`、`model_slugs`、`protocols`、`stream`、`request_bytes_gt`、`time_window_utc`）始终可评估；瞬态请求结构条件（`has_tools`、`has_images`、`min_message_chars`、`max_message_chars`）仅在租户安全策略开启 `model_gateway_content_routing` 时于纯内存中评估、绝不落盘或记日志。
     - 有界动作：`deny`（派发前以 HTTP 403 `POLICY_DENIED` 拦截，零上游调用，不回显提示词，不可与改写动作混用）、`cap_max_tokens`（纯内存封顶 `max_tokens`/`max_output_tokens`/`max_completion_tokens`，多条命中取最严最小值）、`set_reasoning_effort`（纯内存覆盖推理强度，高优先级胜出）、`prefer_provider_ids`（高优先级胜出且严格保留 `route.RoomySplit` 上下文窗口安全分区）、`require_pii_redaction`（强制纯内存规则 PII 脱敏回填，并遵守 D-122 §3③ 与 D-085 `continuation` 互斥）。支持 `mode = enforce | audit_only`；Prometheus 指标 `opengent_model_gateway_policy_evaluations_total{mode, action}` 与 Gateway 日志严格仅记录固定枚举标签与策略 ID（遵守 D-076 / D-122）。
     - 提供无副作用的干跑模拟端点 `POST /api/v1/model-gateway/policies:evaluate`（跳过幂等重放缓存），并经 `gensdk/compat.go` 将 6 个新增操作拆分到 Go SDK 扩展接口，保持 520 方法既有客户端基线 100% 源码兼容。Admin Web 在「模型 → 策略规则」提供策略管理列表、声明式编辑器与交互式干跑模拟抽屉（审计员只读查看与模拟）。
- 理由：以“编译期摘要校验外部连接器 + 声明式有界纯内存策略引擎 + 干跑模拟器”代替无边界脚本或动态插件加载，在满足多租户隔离、零 ReDoS、零正文落盘与确定性可审计的前提下覆盖企业级扩展与护栏需求。

## D-126 远程 MCP Gateway 代理层：零密钥入沙箱、按次鉴权与元数据审计（2026-12-06，有效）

- 背景：既有远程 MCP Server（`mcp_servers.kind = 'remote'`）将引用的平台密钥经实例进程环境变量下发至沙箱，并要求为每个远程域名单独放行实例出站白名单，既增加了密钥落入沙箱的风险，也缺乏跨项目与实例的集中请求审计与即时吊销能力；同时，成员仍需在实例内无缝使用本地 `stdio` MCP Server，因此不能照搬单机客户端的本地 MCP Hub 模式（D-122）。
- 决策：
  1. **向后兼容的连接方式开关（`McpServer.delivery_mode = "direct" | "gateway"`）与滚动升级双向隔离**：`McpRemote` 请求/响应模型与 `McpRemoteTransport` 常量名（`gen.StreamableHttp` / `gen.Sse`）、已发布 Go SDK 客户端接口（`gen.ClientInterface` / `gen.ClientWithResponsesInterface` 通过 `gensdk` 拆分扩展接口保持 520 方法基线不变）及 Python 构造函数位置参数顺序均与 `v0.1.12` / 基线保持 100% 源码兼容，`delivery_mode` 置于 `McpServer` 顶层（仅 `kind = remote` 返回；存量与省略默认为 `direct`），远程 URL 同步在领域层、Admin Web 与 Gateway 侧一致拒绝含 `#` 片段的地址。选择 `gateway` 时，控制面 `InstancePayload` 仅向实例下发 `{id, name, kind: "remote", transport, gateway_proxy: true}`，**绝不下发真实上游 URL、请求头与密钥**，且 `mcpTargets` 返回空（无需配置实例出站白名单）。为杜绝滚动升级混部、回滚或并发编辑窗口的静默降级：① Gateway 代理型条目的创建与切换必须走专用新端点 `POST /api/v1/mcp-proxy/servers` 与 `PATCH /api/v1/mcp-proxy/servers/{mcp_server}`（复用 `McpRemote`，声明 `Idempotency-Key`，成功与失败均以真实 operationId `createGatewayMcpServer` / `updateGatewayMcpServer` 记审计，Python SDK 对省略的可选数组保持 `UNSET`；旧版控制面直接 404，`/mcp-servers` 写入口在 HTTP 与服务边界同时拒绝 `delivery_mode = "gateway" / "" / null`、`stdio + delivery_mode` 及嵌套 `remote.delivery_mode`，顶层 `delivery_mode` 枚举仅允许省略或 `direct`）；② 新增版本化配置修改端点 `PATCH /api/v1/mcp-servers/{mcp_server}/config`（`updateMcpServerConfig`，必填 `expected_config_version`，旧控制面直接 404 而绝不静默丢弃版本前置条件；新旧更新端点均在数据库 `FOR UPDATE` 行锁事务内原子校验当前 `config_version`，版本冲突返回 `409 CONFLICT` 防止旧编辑窗口还原并发移除的认证头）；新版 Admin Web 仅提交实际变更字段，任意配置编辑均走带必填 `expected_config_version` 的 `/config` 或 `/mcp-proxy/servers/{id}` 端点（编辑说明不附带 `applicable_agents`/`remote`/`stdio`，编辑已有 `stdio.args` 时逐行保留兄弟参数的空串与空白；编辑远程参数但未主动切换连接方式时走 `/config` 并省略 `delivery_mode`，仅在主动切为 Gateway 时走 `/mcp-proxy/servers/{id}`、仅在主动切回直连时在顶层显式发送 `delivery_mode: "direct"`），服务端对省略 `delivery_mode` 的更新保留已有条目的连接方式；③ `domain.MCPConfig.MarshalJSON` 对 `gateway` 条目持久化旧版解码器必然报错的 fail-closed 格式（`{"remote":"gateway_v1","remote_gateway":{...}}`），配 PostgreSQL `BEFORE UPDATE OF config` 触发器 `og_mcp_servers_guard_gateway_downgrade_trg`（覆盖省略 `remote` 键与 `null` 改写）拒绝未经事务级 `app.allow_mcp_gateway_downgrade='on'` 显式授权的覆盖，并在 `goose Down` 开头加表级 `SHARE` 锁检查现存 `gateway_v1` 行与 `capability_drain_holders` 恢复记录，任一非空时原子拒绝回滚以防旧版控制面列表解码 500 或丢失排空门闸恢复记录。
  2. **实例本地回环代理、无节点沙箱热同步、混合版本裁剪与旧凭据重启清理**：`runtimeagent` 在 `GET /v1/status` 声明 `mcp_gateway: true` 与 `undrain: true`，将 `gateway_proxy: true` 的远程 MCP 改写为 `http://<回环>/mcp/{mcp_id}` 并引用单一受保护环境变量 `OG_GATEWAY_MCP_AUTH`（值为 `Bearer og-ph-...` 实例占位凭据，与直连请求头生成的 `OG_MCP_*` 命名空间完全互斥），通过 `modelProxy` 校验占位值、剥离认证头后经实例 mTLS 证书流式转发至 Gateway 代换监听；与 `kind = "stdio"` 及 `direct` 远程 MCP 在 Claude Code（`.claude.json`）与 Codex（`config.toml`）中无缝共存。能力热同步查询同时覆盖节点型实例与无节点沙箱实例（`node_id IS NOT NULL OR target_id IS NOT NULL`，沙箱通过实例主动隧道下发）。控制面在启动与热同步两条路径均校验 `opts.MCPGateway`：对未声明 `mcp_gateway` 的旧版 Runtime 自动省略 `gateway` 型远程 MCP（既不回退明文直连，也不下发残缺空 URL）并在同一数据库行锁事务中以 `capability_sync_revision` 与当前启动轮次 `environment_id_run_op_id` 为前置守卫，同条件单调更新 `mcp_gateway_unsupported_servers` / `capability_sync_revision`（含空集合）、发出一次 `mcp_gateway_unsupported` 警告及所有者站内通知并统一决定重启标记与自动清理（彻底阻断乱序成功响应覆盖告警集合、清空有效重启标记或重复发通知）；同时在启动配置完成时将本次启动操作 ID 写入 `agent_instances.delivered_direct_mcp_run_op_id`，并将本次下发的直连密钥请求头元数据键（`MCP ID + OG_MCP_* + secret_id@value_version`，其中 `secrets.value_version` 由数据库 `BEFORE UPDATE` 触发器 `og_secrets_bump_value_version_trg` 在所有写入方真正更改 `value_enc` 时自动递增，改描述不触发重启，且不含任何密钥明文）持久化到 `delivered_direct_mcp_env_keys`，使旧版 Runtime 在直连切 Gateway、移除部分密钥请求头、轮换密钥以及升级前存量或回滚重启实例（`run_op_id` 为空或不匹配）时都能精确清理旧凭据，而从未下发过直连凭据且 `run_op_id` 匹配的干净旧版实例在后续热同步中绝不会误触发重启或误标 `capability_restart_required_at`。热同步遇到 `og-init` 返回 `Stale=true` 时返回 `409 Conflict`（`ErrStaleCapabilities`），控制器跳过并不覆写重启状态；热同步与启动配置共用 `BaseEnv` 与最终进程环境展开（`finalizeProcessEnv`，含 `pkgEnv`、`AgentProxy` 与 `NO_PROXY` 回环追加），避免未变更的同名冲突变量或 `NO_PROXY` 触发误重启。当干净实例首次添加 Gateway 代理型 MCP（需加载 `OG_GATEWAY_MCP_AUTH`）、从直连模式切换为 Gateway 代理模式或变更/移除能力凭据时，热同步对比有效能力环境变量返回 `restart_required: true`；仅当实例未固定、所运行 Runtime 支持持有者与启动轮次双隔离的条件排空（`POST/DELETE /v1/drain?holder=...&run_op_id=...`，排空轮次、活跃持有者集合以及仅含带随机盐 SHA-256 摘要与布尔回环覆盖标记、绝不含明文 `NO_PROXY` 或密钥的非敏感热同步基线均由 `og-init` 通过 `OpDrainState` / `OpCapabilityBaseline` 保存在进程内存中并跨 `runtime-agent` 单独重启存活，`PUT /v1/models` 热更新 Codex 默认模型时同步刷新基线中的 `CodexProvider`，`PUT /v1/config` 在排空互斥锁内原子推进 `run_op_id` 并在旧控制面省略 `run_op_id` 时由 `og-init` 生成唯一 `boot:*` 轮次经 `GET /v1/status` 透出使混部旧实例同样可安全完成空闲清理重启，旧轮次迟到排空返回 `409 Conflict`、运行中轮次未知时 `DELETE` 返回可重试 `502` 绝不伪造 `204`，`Status.Undrain=true`）且未触发 `capability_platform_restarted_at` 24 小时上限时，控制面以绑定实际 T3 启动操作的 `agent_instances.runtime_run_op_id`（迁移在事务级 `app.platform_scope='on'` 下对存量运行实例完成 `FORCE RLS` 安全回填，不受 `environment_id_rollout` 将 `environment_id_run_op_id` 重置为 `erun_*` 影响；新旧控制面推进至新的 `op_*` 时均由数据库触发器 `og_agent_instances_sync_runtime_run_op_trg` 同步更新并按需清空过期的 `delivered_direct_mcp_run_op_id`，混部旧控制面启动的实例优先使用 `og-init` 报告的 `boot:*` 围栏；对早于 `environment_id` 迁移且双列均为 `NULL` 的存量运行实例结合 `state_changed_at` 确认同轮次以保留重启提醒，而缺少可信轮次的旧 `erun_*` 响应绝不覆写重启后新行）作为排空轮次，在实例空闲后先预写 `capability_drain_holders`（`FORCE ROW LEVEL SECURITY`）再执行条件排空、严格要求 `RuntimeRunning && Settled` 并复核最终活跃度后在实例行锁事务内与释放任务原子竞争同一条预写记录（`ClaimCapabilityDrainHolderForRestart` 仅在 `release_requested_at IS NULL AND restart_op_id = ''` 时将记录绑定给本次 `OpRestart` 并投入专用 River 队列 `instance_capability_restart_v1`，滚动升级混部期间旧版 worker 绝不会领取；释放任务与补偿重试同样投入 `instance_capability_restart_v1` 以确保 `DrainV2Only` 回滚排空模式可消费全部释放补偿，并通过 `ClaimCapabilityDrainHolderForRelease` / `MarkCapabilityDrainHolderReleasing` 写入本次释放唯一 `release_token`，仅在 `DeleteCapabilityDrainHolderIfToken` 匹配令牌时删除，彻底阻断超时清扫与迟到同步交错提交重启以及早先迟到 204 误删新一轮补偿记录），随后在 `drainBeforeStop` 及每次 `sendStopCommand`（含崩溃恢复与重试）下发 `Provider.Stop` 前均保留持有者记录并携原 `holder` 与 `run_op_id` 始终对活体 Runtime 调用 `DrainFor` 与 `Activity`（绝不因过期的 `actual_state=stopped` 跳过复核，也不以 `op.Attempts > 0` 或排空 HTTP 错误推断沙箱已停；已受理或结果不确定的异步 Stop 在 `capability_drain_holders.unacked_stop_attempt` 中单调持久化跟踪（一旦记录更早未决尝试序号，后续重试绝不覆写，且仅按精确匹配该序号的 `provider.ErrStopNotDispatched`/`CodeStopNotDispatched` 清除——节点路径仅当 Gateway 经 mTLS 响应 trailer `x-opengent-node-offline` 或 `PermissionDenied` 明确拒绝投递才携带 `ErrExplicitRejection`，投递后连接断开导致的通用 `Unavailable` 保持不确定语义；未决 Stop 存在时 `retryOrFail` 绝不因重试耗尽转入 `failed` 重开门闸）；超时后先以 `StopStateInspector` 确认原沙箱是否已进入暂停/停止终态（全部四个沙箱驱动对暂态空列表/缺席与过渡态一律返回 `known=false`，且 E2B `Stop` 在 `AllowAbsent=false` 时对连续空列表返回 `ErrSandboxMissing` 绝不产出虚假成功、`Ensure` 在 `AllowCreateData=false` 时拒绝创建替代沙箱），未停且活体 Runtime 确认已排空空闲时先经 `TouchOperationPhaseStartedAt` 校验受影响行数 > 0（若探测期间并发到达 `node_result` 则直接重新读取绝不补发）再按原 `AttemptID` 留在 `await_stop` 幂等补发 Stop，且 `sandbox.Router` 与四个沙箱驱动均通过有界 `AttemptGate` 在执行边界按 `AttemptID` 抑制重复 `/pause`/`/stop`，其余情况留在 `await_stop` 等待迟到回报对账，绝不提前回写 `running` 或重开排空门闸以免迟到 Stop 暂停实例；未设该标记且 Runtime 经传输层不可达时同样仅在 Provider 明确确认停机后收敛，状态未知时保持 `restarting` 并退避重试探测，绝不盲目下发 Stop 也不误写 `running`），仅在节点确认旧容器已停止（`stopped()` 进入 `phaseEnsure` 前）或确认停机后的阶段失败/结束时才原子删除持有者记录；若在停机确认前重试耗尽进入 `failed`，则通过 `DeferCapabilityRestartDrainHoldersByRestartOp` 将原持有者转为待释放并在同事务入队补偿任务，允许 `reconcileCapabilityDrainRelease` 在 `failed` 态按原 `run_op_id` 解除排空门闸直至确认释放、Provider 确认已停或启动轮次变化；`DrainV2Only` 回滚排空副本持续按最早到期时刻监控 `capability_drain_holders` 补调度启动后到期的滞留持有者（表为空时不插入任何 River 任务），且回滚手册要求先提交 `platform_settings.mcp_gateway_writes_frozen = true`（触发器先对默认行加 `FOR SHARE` 锁，同步阻断 `READ COMMITTED` 新写与冻结前开启的 `REPEATABLE READ` 旧快照写入）与入口屏蔽冻结新的 Gateway MCP 创建/转换，再在独立事务以 `LOCK TABLE mcp_servers IN SHARE MODE` 排空在途写事务、核验 `gateway_v1` 条目归零且保持冻结直至切流至 N−1 完成（若发现新回合、租约失效后进入忙碌、排空未收敛或轮次变化，则将实例原子回退 `running`、清空本次未消耗的 24 小时冷却计时、保留 `capability_restart_required_at` 并发出告警与所有者通知、将持有者转为待释放状态并释放门闸，绝不中断活跃回合）；并发任务各自仅释放自身 `holder` 绝不解除他人或无条件停止排空；事务提交报错时在新事务中先获取同一实例行锁 `LockInstance` 再查询 `operation_id`，仅在确认回滚时释放本任务 `holder`；行锁超时、提交结果未知或 `DELETE /v1/drain` 短暂失败时保留预写记录中的原启动轮次、原 `holder` 与待核对 `operation_id` 并交由可重试 River 任务 `capability_drain_release` 及后续能力同步入口（在能力构建与 `PUT /v1/capabilities` 之前即先调度，即便能力推送持续失败亦独立释放；且不干扰归属仍在运行中的自动重启操作的持有者）与周期对账持续对账/释放，即便首次 503 与补偿入队同时失败也不会泄漏门闸，直至 Runtime 确认释放、重启确认提交或实例退出原启动轮次）；`PUT /v1/config` 在调用 ACP 安装器前即校验基线熵源，且仅在 `OpStartRuntime` 被接受后发布新 ACP/制品状态；否则保留 `agent_instances.capability_restart_required_at`（在实例详情页提示并支持手动重启）并发出 `capability_restart_required` 实例警告与所有者站内通知（注：独立子模块 `t3code/` 锁定的 `99dc449a` 暂未解析该警告码，客户端横幅随后续 `t3code` 仓库 PR 跟进，安全清理不依赖客户端横幅）。此外，`og-init` 在 `DrainAcquire` 返回 `already_held` 标记避免排空复核失败误删既有持有权；`awaitNode` 超时恢复经 `AdvanceOperationAwaitAttempt` 分配新尝试编号（不复用旧 `AttemptID`，确保后续补发被拒不清除首次 `unacked_stop_attempt`）；Node Agent 持久化实例操作围栏与待重放 `OperationResult`（重连自动重放并写 `[stopped_attempt=<op>.<n>]` 对账标签，同时拒绝同编号重复或旧尝试乱序 `Stop`）；`sandbox.Router` 经 PostgreSQL `VerifyStopAttempt` 跨副本围栏、`ExpectedRunID`（E2B `sandboxID@startedAt` / Vercel `CurrentSessionID`；普通停止/休眠跳过 `CurrentRunID` 查询且云沙箱绝不传入节点 `op_*`）、Vercel 单次 `Stop` 会话固定、四家沙箱驱动统一遵守 `AllowAbsent=false` 并将发送 `/pause`/`/stop` 前的只读失败（含 E2B 缺少 `startedAt`）统一标记 `ErrStopNotDispatched`，以及分离在途与已完成集合的有界 `AttemptGate` 防止迟到 `Stop` 误停已恢复沙箱；节点型实例通过 `agent_instances.last_ensure_op_id` 与基线不依赖墙钟、跨迁移回滚与再升级持续存续且由 `agent_instances_bump_revision` 严格单调递增的实例修订号 `agent_instances.revision`（`og_operations_sync_last_ensure_op_trg` 触发器在同事务触碰全部 `await_*` 阶段，兼容 N−1 控制面并彻底免疫时钟倒退与 `goose Down -> Up` 重置）精确记录容器/CR `Ensure` 代次与跨副本因果顺序（不受运行中快照在原容器内重配 T3 推进 `runtime_run_op_id` 影响），仅当目标具备服务端代次隔离/持久停止确认能力（已升级节点 `NodeInfo.durable_stop_ack=true`——由 `og_target_nodes_sync_durable_stop_ack_trg` 在 N−1 控制面重连刷新 `connected_at` 或断开时自动复位为 `false`，且 `UpdateNodeInfo` 按 `session_connected_at` 匹配当前会话代次防止旧连接迟到 `NodeInfo` 覆写——且 `last_ensure_op_id` 非空，或 Vercel `StopGenerationFenced() == true`；升级前已运行的 `last_ensure_op_id IS NULL` 存量实例仅热同步并保留手动重启提示，绝不派发无代次围栏的自动 Stop）时才启用自动能力清理重启，且首次派发前与 Gateway 在线会话均通过版本化 RPC `SendControlV2` 与 `StopInstance.require_durable_stop_ack`（仅对存在 `capability_drain_holders` 记录的能力清理重启置真，不影响普通 `RestartIfIdle`）并在 Hub 写流边界同步回传拒绝结果（旧 Gateway 返回 `Unimplemented` 亦视为明确拒收），防止向降级旧节点派发或静默丢弃自动 Stop；K8s Operator 在 `Cluster.StopWithFence` / `Ensure` / `DeleteWithFence` 与引导 Secret 中通过 `opengent.io/fence-seq = "<seq>@<attempt_id>"` 将序号与写入它的完整 `attempt_id` 绑定（混部旧版覆盖 `AttemptID` 时自动忽略陈旧注解，且同操作更小尝试序号在判定与 `preemptEnsure` 抢占中均始终优先拒绝，绝不提前取消更新的在途 `Ensure`），并在 409 乐观锁冲突重试循环的每次读取后**优先**对同一份 CR 复核 `expected_run_op_id` 以明确返回 `STALE_STOP`（控制面对 Patch 前被拒的 `STALE_STOP` / `STOP_NOT_DISPATCHED` / `ATTEMPT_SUPERSEDED` 仅精确清除同尝试未决标记）；非服务端代次隔离沙箱（E2B / Daytona / OpenSandbox，`StopGenerationFenced() == false`）与未升级旧节点仅热同步能力并标记 `capability_restart_required_at`（绝不排空或自动停机），若遇遗留未决 Stop 且 E2B 在 `/pause` 后观测到新代次暂停返回独立错误 `ErrPauseSupersededRun`（不按变更前拒收清除 `unacked_stop_attempt`），统一经只读 `IsStopped` 收敛至 `stopped()`；Node Agent 优先以实例级 `fence_seq` 严格定序（混部缺失时回退毫秒级 ULID 与 `MaxAttemptByOp`，绝不跨副本比较随机熵段），通过 `checkEnsure`、`checkStop` 与 `checkDelete` 同时阻断过时 `Ensure`/`Stop`/`Delete`（防止重建 `Ensure(.1)->Delete(.2)->Ensure(.3)` 后迟到的 `Delete(.2)` 删除替换容器），仅在确认容器进入明确停机终态（`exited` / `dead` 白名单，严格排除 `created`/`paused`/`restarting`/`removing`/`deactivating`）或明确 `missing`（支持 Docker `exited`/`dead` 与 SSH systemd `inactive`/`failed` 终态并把空状态归一化为 `unknown`，且在 Stop 绑定了不可变容器 ID 时 `docker.List`/`Status`、`reportOperation` 与 `Reconcile` 均严格核对 `RuntimeToken` 防止替换容器确认原容器停机，同时通过内存 `inFlightStops` 禁止并发对账抢先确认在途 Stop；对账在统一共享 `reconcileTimeout` 截止时间内按轮转游标补查 WAL 中未决 Stop 对应的已消失容器并由父会话派生独立重放预算确保 `ReplayResults` 不被扫描超时饿死，控制面在系统自动重启与用户 `Stop`/`Hibernate`/`Restart` 的含糊错误路径均接受带精确尝试标签的 `stopped`/`missing` 对账收敛；K8s Operator 同步补齐有界 `OperationResult` 重连重放与按绑定 `fence_seq` 的撤回接管判定，E2B 与 Vercel 停机轮询观察到更新代次仍在运行时改报独立接替错误而非 `nil`，控制器 `send()`/`AdvanceOperationAwaitAttempt` 遵循 `agent_instances -> operations` 统一锁序杜绝与并发取消的 AB/BA 死锁）后才淘汰 `LastEnsureOpBase`（使 `Stop` 超时而容器仍在运行时可按原代次重试），所有明确拒收（含派发前预检 `STOP_NOT_DISPATCHED`/`STALE_STOP` 与执行后拒收）均仅在持久落盘成功后缓存到 `CompletedStops[opID]`（并补写 `PendingResult` 防止断线丢失、先核对已删除墓碑不复活槽位、受保护 Stop 落盘失败或损坏态一律降级回报 `STATE_PERSIST_ERROR` 且损坏态禁止 `markDelivered`/`snapshotReplay`/`completedStop` 读改写磁盘），控制面 `RecordOperationNodeResult`/`RecordOperationProviderResult` 叠加数据库 `BEFORE UPDATE` 触发器 `og_operations_guard_node_result_overwrite_trg`（保护新旧滚动升级副本）对 `node_result` 实行一次性写入防止重放覆盖既有拒收，Docker Provider 通过 `EnsureWithID` 直接返回不可变 `Container.ID` 绑定 WAL 并在 `StopContainer` 中按不可变容器 ID 停机（消除按容器名停机的 TOCTOU 竞态，若原 ID 消失且同名新容器已接管则返回 `STALE_STOP`），受保护的 `Stop` 始终先调用 `Status` 核验并在最终派发点强制要求 `expected_run_op_id` 与不可变容器 ID 的精确绑定（缺失、不匹配、Inspect 失败或缺少 `expected_run_op_id` 均 fail-closed 返回 `STOP_NOT_DISPATCHED`，绝不回退按可变容器名停机；空 `expected_run_op_id` 亦执行容器令牌对账），K8s `WithdrawAttempt` 在同一乐观锁 Patch 中将已核验的 `opengent.io/fence-seq` 重新绑定至 `-withdraw` 尝试编号；`begin` 阶段 WAL 持久化采用两阶段 `.tx` 回滚日志（写 `committed=false` `.tx` 同步 → 临时文件 `fsync` + `Rename` 主 WAL + 父目录 `fsync` → 原地覆写 `.tx` 为 `committed=true` 并 `fsync`，恢复时先恢复主 WAL 并 `syncDir` 再删 `.tx`）落盘后方允许执行受保护停机，任一步骤后恢复失败均保留 `committed=false` `.tx` 锁存不确定提交且不回报 `STOP_NOT_DISPATCHED`（重启时自动回滚 `.tx` 或锁存 `corrupted=true`，绝不复活未派发 Stop），加载严格拒绝顶层非对象（如 `null`）与结构损坏记录并在损坏时保留原文件 fail-closed，满载 4096 时仅淘汰已删除且空闲记录并将其围栏摘要迁入按实例隔离的 `deleted_tombstones`（达 65,536 上限时按 FIFO 淘汰最旧墓碑以防空节点永久拒收新实例，同时绝不淘汰存活实例或误伤从未见过的其他实例），淘汰写入失败完整回滚内存与墓碑顺序，重启对账优先升级 `PendingStopOpID`。`NO_PROXY` 按精确主机/通配 `*`（与沙箱内 Node.js 26 一致）校验回环覆盖。
  3. **Gateway 按次鉴权、本地限流审计、公网 SSRF 防护与安全 SSE 改写**：Gateway 在代换监听上挂载 `/mcp/{mcp_id}[/{rest...}]`（仅接受实例 mTLS 证书，入口先用 `ids.Valid(ids.MCPServer, mcpID)` 校验防止任意路径文本进入日志或账本）与 `POST /internal/mcp-proxy/test`（仅接受控制面平台证书）。本地实例限流返回 `429` 时使用脱离客户端取消的有界审计上下文并将归属查询拆分为独立半预算子超时（避免归属查询超时挤占审计落库时间），仅通过不解密密钥的 `ResolveMCPAttribution`（或 `ResolveCaller`，绝不回退调用 `ResolveMCP`）补齐归属并写入 `status=denied, error_class=rate_limited` 代理审计记录（当 MCP 元数据不可读时保留调用方归属、记录告警日志并将 `transport` 显式记为 `unknown`）。在解密任何密钥前按路径形态与已授权实例的传输方式元数据严格校验允许的 HTTP 方法（`sse` 签名 `__ep` 端点仅允许 `POST` 并返回 `Allow: POST`；仅当实例经完整可见性与启用态校验有权访问该 SSE MCP 时返回 `Allow: GET`，对跨项目/不可见条目统一返回通用 `Allow: GET, POST, DELETE` 防元数据披露；`streamable_http` 允许 `GET`/`POST`/`DELETE`，其余直接返回 `405` 并写审计）；每次放行请求实时查库校验实例当前证书与运行态、MCP `active` 状态、项目/实例启用状态及引用密钥对实例项目的可用性（任一密钥缺失或范围收窄即 fail closed 403），在 Gateway 内存中解密注入真实请求头（先按名删除实例发来的同名头与内部头），使用禁环境代理、禁私网/回环/链路本地/云元数据（含 DNS 重绑定与 NAT64/6to4/IPv4-compatible 内嵌私网 IPv4）、禁重定向且默认带 30s `ResponseHeaderTimeout`（不影响已建立 SSE 长流）的 `egress.GuardPublicTransport` 转发；上游返回 `3xx` 重定向时立即关闭响应体（不读取重定向正文）并 fail closed 返回 `502`（绝不向实例透传原始 `Location`），响应头等待超时返回 `504`（`timeout`），并显式区分上游正文读取断流（记为 `upstream_error / upstream_unreachable`）与下游客户端取消（记为 `aborted / client_aborted`）；代理传输错误只记录封闭枚举 `error_class`（不输出原始上游响应头或 URL）；连通性探测除 `2xx` 与响应头 `Content-Type`（`sse` 要求 `text/event-stream`，`streamable_http` 要求 `application/json` 或 `text/event-stream`）外还检查普通响应正文读取错误（截断/超时判失败，不解析也不保存正文）。SSE 请求强制发送 `Accept-Encoding: identity`，响应严格只接受无编码、单一 `identity` 或单一 `gzip` 解压（任何链式编码如 `gzip, identity` / `identity, gzip` / `gzip, gzip` 或未知编码 fail closed 拒绝），并按 WHATWG EventSource 语义（支持 `\r\n`/`\n`/非阻塞独立 `\r`、混用 CR/LF 保留完整结束空行与流首 BOM、块内末条 `event:` 生效、超大块夹带 `event: endpoint` fail closed 中断）仅对 `event: endpoint` 块执行同源校验并对保留原始转义与连续斜杠的路径计算绑定 `(instanceID, mcpID, upstreamOrigin, configVersion, rawEscapedPath, query)` 的 HMAC 改写（`/mcp/{mcp_id}/__ep/{sig}{rawEscapedPath}?{query}`）且按原样转发，阻断跨源 SSRF 劫持、未签名路径探测及更换上游后旧会话跨源复放；所有 `event: message` 块与大行零缓冲直通。
  4. **元数据审计账本与连通性测试（遵守 D-076）**：新增带 `FORCE ROW LEVEL SECURITY` 的 `mcp_proxy_requests` 表（`mrq_` ULID，保留 30 天）记录归属、传输方式、HTTP 方法、结果分类、状态码、耗时与字节数，绝不保存请求/响应正文、工具参数、提示词、URL 或请求头明文。提供 `POST /api/v1/mcp-servers/{mcp_server}:test`（写审计 `testMcpServer`）、`GET /api/v1/mcp-servers/{mcp_server}/requests` 与 `GET /api/v1/mcp-proxy/requests`（游标分页，跨租户 404，租户管理员/审计员查租户级，项目管理员可查本项目自用 MCP 且强制按所属 `project_id` 过滤防止泄露其他项目拒绝记录；超级管理员跨租户读取均写入对应租户的 `audit_logs`，且仅在 `mcp_server_id` / `project_id` 筛选值通过类型化 ULID 校验时写入原 ID（非法自由文本仅记布尔标记，绝不原文持久化到只追加审计日志）。Admin Web 在远程 MCP 编辑弹窗中提供连接方式切换，在列表中展示连接方式徽章并集成连通性测试与代理审计抽屉，同时在「审计日志 → MCP 代理审计」页签（筛选与游标全量同步至 URL 查询参数）为纯租户审计员与管理员提供租户级只读审计入口。
- 理由：复用既有实例 mTLS 凭据代换通道与 `internal/capability` 权限模型，在不破坏本地 `stdio` MCP 与既有直连配置、不违反 D-076 / D-122 不落盘正文与不代执行工具红线的前提下，将远程 MCP 的凭据控制与调用审计集中到 Gateway。

## D-125 T3 Code 基线更新到上游 main `5f8c017426`（2026-12-07，有效；按编号倒序排列，注意与模型网关预设/健康面板 D-125a 区分）

- 背景：上游 main 已到 `5f8c017426`（`v0.1.15-nightly.20261206.5838` 之后），比 D-124 基线多 237 个提交；`apps/server/package.json` 版本仍为 `0.1.14`，`engines.node` 仍为 `26.13.1`。
- 决策：t3code#107（merge commit `84ade993dc`）合并上游，主仓库锁定该提交。冲突 35 处：12 处生产与配置/测试文件保留双方改动（其中 `CloudLink.ts` 保留 `isT3ConnectDisabled()` 门控并适配上游可选 `token`，`CodexDriver.ts` 组合 `sanitizePlatformCodexEnvironment` 与上游 `withVendorCliInstallPath`，`providerInstallation.ts` 保留 `rejectPlatformInstall` 并迁到 `requireRoute`，`ProviderStatusBanner.tsx` 用 `providerSetupAvailable && canManageProviders` 门控新增的 Welcome 安装横幅，`WelcomePage.tsx` 随上游迁到无品牌标题 `<WelcomeHeadline>` 并保留 `TelemetryNotice` 屏蔽，`ProviderSettingsPanel.tsx`、`SavedEnvironmentRows.tsx`、`ChatComposer.tsx`、`threads.ts`、`usage.ts` 均保留双方改动，`apps/server/package.json` 保留 `node-pty` 精确固定 `1.2.0-beta.15` 并合入新依赖）；22 个 Web/Mobile 翻译目录经 `gt generate` 与 `vp fmt` 重建并补回 OpenGent 译文（`WelcomePage` 旧标题键随上游移除），`i18n-check` 通过；`pnpm-lock.yaml` 按 `pnpm@12.14.0` 重新生成。另完成 5 处适配（`ServerEnvironment.test.ts` 补充 `ServerSettings.layerTest()`、`providerInstallation.test.ts` 清理 2 个被上游 vendor CLI 路由取代的旧用例、`SavedEnvironmentAlias.browser.test.tsx` 补 `onSetPinned`、`remoteProviderSetup.logic.ts` 迁至 `vendorCliInstallCommand`、`remoteProviderSetup.test.ts` 补 `pinned: false`）；`make t3code-sdk CHECK=1` 通过（SDK 副本无变更）。`grep -ci opengent` 仅 `WelcomePage.tsx`（5→3）及 11 个 Web 翻译文件（1→0）因上游移除旧标题减少，上游增量无丢失；`typecheck`（48/48）、`lint`、`knip:check` 与默认 / `OPENGENT_REMOTE=1` Web 构建全部通过；逐包测试中 `packages/*`（33 个）、`scripts`、`apps/{marketing,desktop,mobile,web}` 全部通过，`apps/server` 的 14 处失败与 `AntigravityDriver.test.ts` 挂起均在纯上游 `5f8c017426` 工作树上一致复现，无合并回归。
- 版本：版本号未变，`runtime/Dockerfile` 的 npm 回退版本保持 `t3@0.1.14`。

## D-124 T3 Code 基线更新到上游 main `67bcb9f534`（v0.1.14）（2026-12-06，有效；注意与模型网关多协议/路由扩展 D-124a 区分）

- 背景：上游 main 已到 `67bcb9f534`（正式标签 `v0.1.14` 与 `v0.1.15-nightly.20261205.5786` 之后），比 D-121 基线多 569 个提交，`apps/server/package.json` 版本升至 `0.1.14`，且 npm 已发布 `t3@0.1.14`。
- 决策：t3code#106（merge commit `f67a8e740e`）以 `99dc449ac4`（保留主仓已引用的 t3code#104 macOS 自签名修复）为基点合并上游，主仓库锁定该提交。冲突 46 处：7 处生产文件保留双方改动（其中 `server.ts` 在挂载上游 `McpGatewayHttp.layer` 时保持对 `McpHttpServer.layer` 的 `mcpEndpointEnabled` 门控，`composerThreadItems.ts` 保留 `displayLabel` 匹配并补齐 `.normalize("NFC")`）；`apps/server/package.json` 与 `pnpm-workspace.yaml` 保留 `jose`、`intl-messageformat`、`node-pty` 精确固定及安全 overrides/补丁并重新生成锁文件；21 处上游 `#49319` 裁减的测试文件保留 OpenGent 用例及所需导入，并保留 3 个 OpenGent 修改过的 modify/delete 测试文件；22 个 Web/Mobile 翻译目录合并 OpenGent 键后经 `gt generate` 与 `i18n-check` 通过；同步 `packages/opengent-sdk/lib`（`make t3code-sdk CHECK=1` 通过）并在 `packages/opengent-i18n` 补齐新 SDK 枚举 `usage.requests.errorClasses.loop_detected` 的中英文文案；修复 `environmentsMap.logic.ts` 中 `FleetLinkOffer.target.expected.label` 使用原始链接标签而非显示别名。`grep -ci opengent` 无文件减少，上游增量无丢失；`typecheck`、`lint`、`knip:check` 与默认 / `OPENGENT_REMOTE=1` Web 构建全部通过；逐包测试中 `packages/*`、`scripts`、`apps/{marketing,desktop,mobile,web}` 全部通过，`apps/server` 的 14 处失败与 `AntigravityDriver.test.ts` 挂起均在纯上游 `67bcb9f534` 工作树上一致复现，无合并回归。
- 版本：`runtime/Dockerfile` 的 npm 回退版本更新为 `t3@0.1.14`；平台是否发布 `v0.1.14` 由产品负责人确认（D-101）。

## D-125a 内置模型网关预设模板库与路由组成员实时健康/冷却面板（2026-12-05，有效；原 PR #508 曾写作 D-125，现代码与契约注释已统一修订为 D-125a）

- 背景：D-124a 落地了多协议端点、保存前探测与完整路由模式，但管理员新增自有供应商时仍需手填各厂商与套餐（Coding Plan / Token Plan / 国际与中国区）的不同协议基址，且在生产排障时看不到 Gateway 内存中各路由成员与账户的实时冷却倒计时、TTFT/TPS、并发与 RPM 负载，也无法手动提前解除单成员或整组冷却。
- 决策：
  1. **服务端单一事实来源的预设模板库（`GET /api/v1/model-gateway/presets`）**：由 `server/internal/domain/model_gateway_presets.go` 统一提供官方厂商与常用聚合中转站预设（含多地区/套餐切换与不提供 `/models` 列表套餐的按套餐区分推荐模型芯片），同时供 Admin Web 与 Go/TypeScript/Python SDK 复用。严格排除本地回环服务（Ollama / LM Studio 等）、个人订阅登录与任何推广追踪参数；单元测试对全部预设及全部地区/套餐端点执行 HTTPS 与非回环红线校验。前端切换预设或套餐/目标地址时清空先前填写的草稿 API Key 并丢弃在途旧探测/模型拉取响应；`fetch_models=false` 的预设禁用拉取模型列表并在保存前协议探测中禁止自动请求 `/models`。
  2. **路由组成员实时健康面板与受限冷却重置（`GET /api/v1/model-route-groups/{route_group}/health`、`POST /api/v1/model-route-groups/{route_group}:reset-cooldown`）**：控制面先校验租户管理员权限（`model_route_group.manage`，跨租户返回 404）并从 PG 解析已发布版本的成员与账户，再经现有 Gateway mTLS 通道调用 `POST /internal/model-gateway/route-health` 与带版本与副本双护栏的 `POST /internal/model-gateway/v3/route-cooldown/reset`（只接受控制面平台证书，实例证书及未实现 v3 的旧版副本均返回 403；按候选数与编码后 JSON 字节数双重分片并受 2 MiB 上限保护，健康接口返回采样的 `gateway_instance_id` 供重置接口以 `expected_gateway_instance_id` 校验命中同一副本，多批次读取强制每批返回非空且一致的 `gateway_instance_id` 防止跨副本或新旧混拼，草稿与零账户路径同样探测 Gateway 可达性）。Gateway 使用只读 `Registry.PeekTenant` 访问租户隔离内存状态（空闲租户不分配新条目）、按固定锁序 `rests.mu → sunk.mu / slowRuns.mu` 原子执行慢启动升级与冷却/沉底/慢启动清理、`lanes` 始终计量真实在途并发、`recent_rpm` 使用精确 60 秒窗口（不限速时省略），并以不可变发布快照序号（`SnapshotIndex`）对齐 `drain` 游标（排除已停用路由组与无重叠项目的供应商），严格遵守 D-076 仅返回固定枚举与数值元数据（不含上游错误正文、URL 或凭据）。外部连接 `conversion=backend` 单协议 403 表现为 `degraded`（而非全成员 `cooling`），停用账户保留其仍生效的内存冷却视图，`manual` 策略展示 `EffectiveStrategy()`。冷却重置对 JSON 请求体执行严格对象校验（拒绝未知字段、重复键、显式 `null`、纯空白正文及超长筛选）、支持 `expected_revision_id` 与 `expected_gateway_instance_id` 乐观前置校验（版本或副本不匹配返回 `409 CONFLICT`）、按 `member_id` / `protocol` / `provider_id` / `account_id` / `backend_model` 精确限定范围以及 `drain_only` 仅重置游标；控制面通过单连接会话级 advisory lock 与保留并恢复会话原 `lock_timeout` 的 `Publish`/`Update`/`Delete` 串行化（无嵌套连接池借用，兼容 `max_conns=1`），并在 Gateway 施加内存清理瞬间加 `FOR SHARE` 行锁校验当前已发布版本（防御控制面丢锁与滚动升级混部）；调用 Gateway 前先提交预派发审计（`resetModelRouteGroupCooldownDispatch`，失败即阻断副作用），随后以脱离客户端断连的有界上下文完成派发与结果采集（Gateway 日志记录操作者与关联 ID），并以固定 ULID 的幂等语句 `InsertAuditLogIdempotent` 追加终态审计 `resetModelRouteGroupCooldown`（传输异常或副本切换时显式标记 `outcome_unknown` 以便按关联 ID 对账）。运行态数据反映当前 Gateway 实例内存状态，不落盘持久化；Gateway 不可达时健康读接口降级返回 `gateway_reachable: false` 及静态配置诊断，冷却重置返回 `503 UNAVAILABLE`。
- 理由：将厂商与套餐端点集中维护在服务端可避免前端与多语言 SDK 漂移并通过单测守住地址红线；经现有控制面→Gateway mTLS 通道只读透出与受限清理内存路由状态，在不引入新持久化存储与不放宽 D-076 隐私红线的前提下补齐 Magpie 的排障与运维体验。

## D-124a 内置模型网关与 Magpie 对齐：多协议端点、保存前探测、完整路由模式与 D-078 粘连扩展（2026-12-05，有效；改址与已存凭据探测规则已由 D-136 修订；原 PR #507 曾写作 D-124，现代码与契约注释已统一修订为 D-124a）

- 背景：OpenGent 内置模型网关此前在自有供应商配置上只支持单一 `upstream_provider` + `upstream_base_url` 且必须分步跳转编辑账户与模型目录，路由组只支持 `order` / `weighted` 两种策略，与上游 `yetone/magpie` 的一体化配置与调度体验差距过大。
- 决策：
  1. **多协议独立端点与路径规则**：自有供应商新增 `chat_base_url`、`responses_base_url`、`anthropic_base_url`、`models_url`、`base_api`、`auth_header`（`""` 沿用现有单头行为，`x-api-key` / `bearer` / `both` 仅作用于 Anthropic 协议，与 Magpie `AuthHeaders` 一致，Chat / Responses 始终发 `Bearer`）与 `fetch_models`。一旦配置任意按协议独立地址，则严格只使用对应协议的独立基址，不再回退到 `upstream_base_url` 或官方地址；新按协议配置的 `chat_base_url` / `responses_base_url` 采用 Magpie 的版本化路径拼接（直接拼 `/chat/completions`、`/responses`，修复 `/api/paas/v4`、`/api/v3`、`/v1beta/openai` 被误加 `/v1` 的问题），`anthropic_base_url` 作为根地址拼 `/v1/messages`，旧 `upstream_base_url` 保留原 `joinUnder` 兼容；Gemini 上游默认映射到 `https://generativelanguage.googleapis.com/v1beta/openai`（Chat 协议）。支持在创建自有供应商的同一事务内附带初始账户（≤20）与初始模型目录（≤500），写审计只记录计数、标签与归一化主机（不含路径与凭据）。多租户下刻意不引入 Magpie 桌面截图中的 `insecureTLS`、原始上游错误正文回显、明文密钥展示、Gemini/System One 专属协议页签、供应商 slug、图标选择器、用量筛选页签、单账户消费/余额以及模型单测/单模型设置对话框。
  2. **保存前协议探测与模型拉取**：经现有 Gateway mTLS 通道提供 `POST /model-gateway/providers:detect-protocols`（支持单次协议探测与 ≤12 个模型的逐模型协议矩阵）与 `POST /model-gateway/providers:fetch-models`。仅限租户管理员，按租户经 PostgreSQL 共享窗口限流（矩阵探测按成本计费），不进入幂等缓存；控制面与 Gateway 双层校验地址（瞬态探测禁用环境代理直连并同时拒绝字面量与 DNS 解析回环及本地 NAT64 `64:ff9b:1::/48` 含非零后缀；已保存自有供应商的连接测试与模型发现使用禁用环境代理且阻断 DNS 解析回环的独立直连客户端，推理与外部连接同样阻断主机名 DNS 解析回环以保留同机外部连接能力）；复用 `provider_id` 且未提供瞬态 `api_key` 时，强制校验覆盖地址与该供应商已保存的目标地址绑定（`models_url` 严格匹配 native 请求构建器推导出的实际目录端点，不剥离 `/v1` 与 `/v1beta`），不匹配时在加载凭据前直接拒绝、零外发请求；修改未被路由组引用的自有供应商指向另一后端时在同一事务内作废并删除旧账户与密钥，修改外部连接推理/管理地址时要求同时更换对应密钥；瞬态密钥仅驻留请求内存、绝不写入日志/审计/数据库/幂等缓存（不假设 Go 不可变 string 的底层零化），失败时不返回耗时以避免时序探测，不回显上游错误正文（遵守 D-076），审计在传输层 `GotConn` 边界仅记录实际建立连接的主机与分类。
  3. **完整路由模式与运行态状态隔离**：路由组策略扩展为 `order`、`weighted`（按成员维度平滑加权轮转、成员内轮询活跃账户）、`rotate`、`least_used`（1 小时半衰期衰减 Token 计数）、`fastest`（首内容耗时 TTFT + 输出速度 TPS 估算，10% 同档保序，1/5 探测未测候选）、`cheapest`（输入+输出单价近似相等比较 + 缓存读取单价打破平局）、`free_first`、`free_cheapest`、`small_context_first`（以 `len(body)/4` 纯内存字节估算，不落盘不记录，通用 `roomy` 窗口过滤在粘连前剔除已知过小候选）、`drain`（仅在 `QuotaExhausted` 额度耗尽时推进，与限流/临时错误分离）与 `manual`（发布时编译为单成员 `order` 快照，保留该成员下的多账户故障切换并暂停规则）。所有新增运行态映射均按租户隔离并设容量上限，纯内存不落盘。
  4. **路由组高级调度与 D-078 会话粘连扩展**：新增 `affinity_mode`（`auto` / `session` / `turn` / `off` / `strict`，存量默认 `session`，粘连键精确绑定账户 + 模型 + 推理强度）、`sink_mode`（`sink` / `keep`，存量默认 `sink`，限流账户在全路由组候选顺序中沉底，与 Magpie 一致）、`first_token_timeout_sec`（流式请求非末尾候选在首个内容事件前暂存前置事件，超时无内容则切换，连续 2 次慢启动按模型冷却）、`patience_sec`（首轮严格受 `max_attempts` 限制；开启后若全员仅因临时限流/并发满载/过载失败，在最多 240 秒窗口内按 2s→30s 退避、最多 12 轮并尊重各候选 `Retry-After` 首字节前静默重试，每次尝试前校验截止时间，排除认证错误、额度耗尽、慢启动与普通不可达）、成员级 `enabled` 与 `reasoning_effort`、稳定成员引用（`manual_member_ref` 与规则 `target_member_ref`，支持新建临时 ID 在同事务重映射并拒绝悬空引用）、`publish: true` 一键保存并发布以及 `published_draft_version` 脏草稿防护（草稿内容或解析后的成员引用变化时置脏，纯状态/项目变更保持干净）。作为对 D-078 的最小纯内存扩展：`turn` 模式在内存中仅判定末条非系统消息是否含工具结果块（布尔值，不记录不落盘）；`auto` 模式仅复用 D-076 白名单中的缓存命中/写入 Token 计数判断 5 分钟内缓存新鲜度。
- 理由：在不放宽多租户安全红线（密钥只写不读、无正文落盘/回显、不可变发布版本与 D-085 continuation 语义）的前提下，使内置模型网关的供应商录入、协议探测、路由组与路由模式体验与 Magpie 保持一致。

## D-123 实例模型来源默认统一到内置 Magpie 模型网关，单连接模型供应商退居兼容选项（2026-12-04，有效）

- 背景：D-095 已把 Compose 与 Helm 部署中的模型网关开关（`OPENGENT_MODEL_GATEWAY__ENABLED` / `modelGateway.enabled`）改为默认开启，但租户安全策略 `instance_model_gateway` 仍默认为 `false`，且 Admin Web 侧边栏“模型”入口、租户就绪检查与 ACP Agent 提示仍以旧版单连接“模型供应商与密钥”（`model_providers`）为首要入口。旧版 `model_providers` 以 `(tenant_id, type)` 为唯一键（每种协议最多 1 个供应商），不支持同协议多供应商、多账户池、故障切换与跨协议转换，与内置 Magpie 模型网关能力不对齐，用户在同一租户下添加第二个 OpenAI 供应商时会被阻塞。
- 决策：
  - **租户策略默认开启**：`domain.DefaultSecurityPolicy().InstanceModelGateway` 改为 `true`；新建租户（以及未配置旧版单连接供应商的租户）默认经内置模型网关 `/m/` 使用已发布路由组。`InstanceModelSourceFor` 安全红线不变：策略开启时若部署未开启模型网关或 Runtime 不支持，不下发模型也不静默回退解密旧供应商 Key。
  - **存量租户平滑升级**：迁移 `20261204180000_default_instance_model_gateway.sql` 对升级前尚未显式设置 `instance_model_gateway`、已有 `model_providers` 且尚未发布任何 `model_route_groups` 的租户显式写入 `{"instance_model_gateway": false}`，避免存量实例下次启动/唤醒时失去模型；管理员可在准备好模型网关路由组后在“租户设置 → 安全策略”中开启。
  - **API 兼容保留**：保留全部既有 `/model-providers` 端点与 `operationId`（不破坏 `make api-compat`）；ACP Agent 的 `provider_available` 在 `instance_model_gateway=true` 时按已发布路由组（`anthropic` / `chat` 协议）计算，关闭时沿用 `model_providers`。
  - **Admin Web 入口统一**：侧边栏“模型”默认落到“模型网关”（页签顺序：模型网关 → 模型路由组 → 模型网关插件 → 模型 API Key → 兼容供应商与密钥）；租户就绪检查默认检查并引导至模型网关与路由组；单连接供应商页在网关开启时显示迁移提示，在网关关闭且触发每类型上限时给出前往模型网关的多供应商引导；模型网关与路由组页在网关策略被关闭时提示开启开关。
- 理由：一套默认的 Magpie 模型网关架构同时覆盖多供应商、多账户、路由组、跨协议转换与用量核算，避免新用户在单连接旧入口受限于“每协议仅一条”的约束；通过数据迁移与兼容页签保证老租户与旧 API 零中断。

## D-122 模型网关迭代边界、D-078 修订与 D-076 白名单追加（2026-12-04，默认基线有效；正文与网关能力硬禁令已由 D-129 修订为可配置开关）

- 背景：模型网关需要持续同步 Magpie 上游的协议转换与路由修复，并评估 Magpie 新增的高层能力（循环检测、流中断续写、意图与决策模型路由、PII 脱敏、抓包归档、内置搜索/抓取、记忆、MCP Hub、Artifacts、画图等）。多租户企业平台需明确不持久化明文与网关边界的硬条款。
- 决策（产品负责人 2026-12-04 确认，修订 D-078 并追加 D-076 白名单）：
  1. **硬条款（网关不是 Agent 运行时）**：Gateway 不注入工具、不代执行工具调用、不发起客户端请求之外的模型或外部网络调用；唯一受限例外是租户显式开启的决策模型调用（限定使用本租户已授权给该项目的连接、独立记账）。据此明确不纳入模型网关：网关代执行搜索与网页抓取、明文抓包与归档、记忆系统、Magpie 本地 MCP Hub / Library、Artifacts、运行时自动回写认证头与 `rest_probe` 后台探测。
  2. **D-078 第 1 条扩展（`/m/…` 内存用途）**：在原有跨协议转换、供应商兼容改写与上游错误分类基础上，允许在单次请求内存中执行：首字节前伪 200 错误与空回复判定、按错误正文模式归类为固定枚举的内存冷却（按租户 + 账户 + 模型隔离并设容量上限，不保存/不回显原文）、循环检测（`loop_guard`，租户开启时同协议直通路径可全量解码回复事件）、协议转换路径的受限流中断续写（仅限同账户、按模型能力表开启、带次数与输入 Token 预算上限）。
  3. **D-078 第 3 条修订（显式开关与不变红线）**：正文与正文派生内容不落盘、不进数据库/日志/错误/审计/账本的红线不变；基于内容的路由（规则意图路由、决策模型按轮次选模型与推理强度）与纯内存规则 PII 脱敏回填只能由租户显式开启（默认关闭），并遵守：① 新增内存状态全部由 Host 注入、按租户隔离且有数量上限、不落盘；② PII 脱敏仅用规则（不下载模型、不接外部服务），以租户内存密钥 HMAC 生成稳定占位符以保持缓存前缀，跳过历史 `thinking` 块，脱敏计数不入账本；③ PII 脱敏及按回合换模型与 D-085 有状态 continuation（`store` / `previous_response_id`）互斥；④ 决策模型排除第三方外部服务，不把回合判定写入数据库。
  4. **D-076 白名单追加**：响应元数据白名单增加上游响应头 `request-id` / `x-request-id`（写入尝试记录以供供应商排障）与 `usage.server_tool_use.web_search_requests`（记录供应商原生服务端搜索工具调用次数）。
- 影响：`AGENTS.md` §3.6 同步更新；Phase 1（上游同步、伪 200 与细粒度冷却）立即推进，Phase 2 / Phase 3 按本决策分阶段实施；后续开放 PII 或决策模型时同步补充 PRD §13.2 数据处理方说明。

## D-121 T3 Code 基线更新到上游 main `cc050e021a`（2026-12-04，有效）

- 背景：上游 main 已到 `cc050e021a`（`v0.1.14-nightly.20261203.5677` 之后），比 D-120 基线多 103 个提交，均为修复与小功能；`apps/server/package.json` 版本仍为 `0.1.13`。
- 决策：t3code#103（merge commit `d2b8943048`）合并上游，主仓库锁定该提交。冲突 13 处：`Sidebar.tsx` 同时保留 OpenGent 实例区导入与上游 `isSidebarUtilityPage`；`AcpRegistrySupport.test.ts` 两侧新增用例都保留；11 个 Web 翻译目录取两侧键的并集（84 处取值差异均为上游改译、OpenGent 未改动的键），再用 `gt generate` 重建（删去 3 个失效键），`i18n-check` 通过。`grep -ci opengent` 没有文件减少；上游新增行在合并结果中全部存在；SDK 副本无变化。本机测试失败与纯上游工作树一致（环境问题，另有 1 个 Web 浏览器用例重跑通过）。
- 版本：版本号未变，`runtime/Dockerfile` 的 npm 回退版本保持 `t3@0.1.13`。

## D-120 T3 Code 基线更新到上游 main `e0661db2c8`（2026-12-03，有效）

- 背景：上游 main 已到 `e0661db2c8`（`v0.1.14-nightly.20261203.5651` 之后），`apps/server/package.json` 版本仍为 `0.1.13`，比 D-117 基线多 668 个提交；其中上游改用 General Translation v12（`gt` / `msg` 改为标签模板，翻译目录的键全部重算）。
- 决策：t3code#101（merge commit `9542bb86be`）合并上游，主仓库锁定该提交。冲突 40 处，多为 OpenGent 的环境别名、平台模式判断与上游 GT v12 语法迁移重叠，按新语法保留 OpenGent 行为；`resolveAppModelSelectionState` 同时保留上游 `scopedEntries` 与 OpenGent `opengentPlatform`（第 4 个参数）；`providerInstallation` 采用上游的常驻账号检查并保留平台模式拒绝安装；翻译目录取上游版本后 `gt generate` 重建，6 条 OpenGent 文案按原文补回译文（`pl` 原本没有 OpenGent 译文，保留英文占位）；锁文件按上游重新生成。`grep -ci opengent` 只有 `i18n/runtime.ts` 减少 2（上游删除了 OpenGent 判断所保护的 `lang` 设置），上游新增行缺失的 13 个文件均为改写成 OpenGent 别名标签的文案。另修复上游 React Compiler 覆盖测试指出的 `useInstanceNoticeBanners` 写法。本机测试失败与纯上游工作树一致（环境问题）。
- 版本：版本号未变，`runtime/Dockerfile` 的 npm 回退版本保持 `t3@0.1.13`。

## D-119 默认自带与集成测试 PostgreSQL 升级为 `postgres:18-alpine`，外部库继续兼容 ≥ 15（2026-12-03，有效）

- 背景：仓库内 Compose、Helm 自带数据库、集成测试（`storetest` / `store_integration_test.go`）与模型网关升级脚本此前停留在 `postgres:16-alpine`；PostgreSQL 18 已趋成熟（18.7），而 PostgreSQL 19 刚发布 `.0`。
- 决策：
  - Compose（`deploy/compose/docker-compose.yml`）、Helm Chart（`deploy/helm/opengent/values.yaml` 与 `templates/postgresql.yaml`）、集成测试与升级脚本默认镜像统一升级为 `postgres:18-alpine`。
  - 适配 PostgreSQL 18+ 官方镜像的卷布局：挂载 `/var/lib/postgresql`，沿用镜像默认的版本化 `PGDATA=/var/lib/postgresql/18/docker`（天然避开 PVC 根目录 `lost+found`）。
  - 外部数据库最低兼容基线保持 PostgreSQL ≥ 15（`AGENTS.md §3.1`）；集成测试支持通过 `OPENGENT_TEST_PG_IMAGE` 覆盖镜像版本以便按需回归旧版本。已有自带 PG 16 持久化卷的升级须经逻辑导出/导入迁移，不得原地跨大版本挂载。

## D-118 实例环境 ID 由平台按实例 ID 派生，经描述符确认后按发布闸门开放（2026-12-01，有效）

- 背景：`plan-client-instance-environment` 第二期需要让客户端在连接实例之前就知道实例对应的 T3 `environmentId` 与实例入口 URL，同时防止存量旧镜像、热恢复的旧沙箱或滚动升级期间仍把被动访问当作唤醒触发器的旧版服务端与第二期客户端混用。
- 决策：
  - 身份派生：每个实例的 `environment_id` 由平台用固定命名空间 UUID 与 `ins_…` 计算 UUIDv5（`internal/pkg/envid`），创建即确定且不占存储列；`og-init` 在每次启动 T3 前将其原子写入 `~/.t3/userdata/environment-id`（`/home/agent/.t3/userdata/environment-id`）。
  - 描述符证据确认：实例每次进入 `running` 都重置 `environment_id_status = confirming` 并记录本次运行标识；控制面经 `Provider.Dial` 与 mTLS 读取实例描述符（`/.well-known/t3/environment`），仅在同一运行标识下将结果写为 `applied`（匹配）或 `outdated`（旧镜像未读取该文件）。`complete` 下每 5 分钟分批补采仍为 `confirming` 的运行实例。
  - 两阶段发布闸门：`platform_settings.environment_id_rollout` 默认为 `pending`，此时所有 API、SSE 与幂等缓存重放一律返回 `environment_id_status=confirming`、`environment_id_pending=true`，写回丢弃，第二期客户端不会发起被动连接。仅当步骤 6（worker、Gateway 与配对 API 支持被动访问不唤醒）全部部署并排空旧流量与作业后，才由运维执行 `opengent-server rollout environment-id complete`（重置全部非 `purged` 实例并广播 `resync`）。
  - 兼容与回滚边界：SDK 将三个环境 ID 字段作为可选字段解析，要求显式 `status == applied && pending == false` 才视为已采用，兼容省略新字段的 N−1 服务端。切回 `pending` 仅停止对外暴露 `applied`，不使不支持被动访问不唤醒的旧版本成为安全回滚目标。

## D-117 T3 Code 基线更新到上游 main `2bc37d9718`（2026-12-01，有效）

- 背景：上游 main 已到 `2bc37d9718`（v0.1.14 nightly 期间），`apps/server/package.json` 版本仍为 `0.1.13`，比 D-116 基线多 440 个提交。
- 决策：t3code#99（merge commit `944f3ec0b9`）合并上游，主仓库锁定该提交。冲突 3 处：`CodexAdapterV2` 保留 OpenGent 沙箱策略并改用上游的 `codexReasoningEffort`；`i18n/runtime.ts` 保留平台模式语言订阅并加入上游的 `languagechange` 监听；锁文件按上游重新生成。`grep -ci opengent` 逐文件不减少，只有上游改动的 1093 个文件与上游一致。本机测试失败与纯上游工作树一致（环境问题），`PeerLinks` 一例为计时抖动，复跑通过。
- 版本：版本号未变，`runtime/Dockerfile` 的 npm 回退版本保持 `t3@0.1.13`。

## D-116 T3 Code 基线更新到上游 main `571203911c`（v0.1.13）（2026-11-30，有效）

- 背景：上游 main 已到 `571203911c`（2026-11-29，正式标签 `v0.1.13` 之后），`apps/server/package.json` 版本为 `0.1.13`，比 D-113 基线多 1202 个提交。
- 决策：t3code#97（merge commit `95d066fb6f`）合并上游，主仓库锁定该提交。冲突 27 处，均保留双方改动；上游删除了 `useDraftEnvironmentRouting` 中同步切换项目的快捷路径，合并后保留远程 Provider 准备，改走上游的异步流程。合并后 `grep -ci opengent` 逐文件不减少，上游新增行没有丢失；锁文件按 OpenGent 的安全 overrides 重新生成。本机测试失败与纯上游工作树一致，属于环境问题。
- 版本：`runtime/Dockerfile` 的 npm 回退版本改为 `t3@0.1.13`；平台是否发布 `v0.1.13` 由产品负责人确认（D-101）。

## D-115 没有容量时等待再失败、等待中可取消，容量按单个节点与外部占用估算（2026-11-27，有效）

- 背景：PRD §8.9 Compute Fleet 的首期（K8s / K3s 与 Docker，不含 VM，VM 部分等待 §18.2 #29、#30）。原来调度找不到容量时立即以 `NO_CAPACITY` 失败，启动 / 唤醒不检查容量；K8s 集群把就绪节点的可分配资源加总成一个节点，各节点零散剩余之和够用时 Pod 仍可能无法调度，而 Pod 无法调度会被当作失败重试；Docker 节点上不由 OpenGent 管理的容器不计入已分配。
- 决策（产品负责人确认首期范围与等待时间）：
  - 等待：创建、重试、启动、唤醒在没有容量时保持操作进行中，记录 `operations.waiting_reason`（`NO_CAPACITY` / `UNSCHEDULABLE`）、`waiting_message`、`waiting_since`，超过 `lifecycle.schedule_timeout`（默认 10 分钟，可配置，必须小于 `ensure_timeout`）后以 `NO_CAPACITY` 失败。所有目标类型都适用；启动 / 唤醒只检查原节点。K8s Pod 无法调度时由调和器等待同样的时间（模式 A 为 Operator 的 `OPENGENT_OPERATOR_SCHEDULE_TIMEOUT` / Chart `scheduleTimeout`），超时后撤回 Pod、保留 PVC，控制面不再重试。
  - 取消：新增 `POST /operations/{operation}:cancel`，只取消正在等待容量的上述四种操作；已下发到集群的启动先撤回再结束。失败原因 `CANCELLED`，启动 / 唤醒的实例回到 `stopped` / `hibernated`。Admin Web 操作详情显示等待原因并提供取消按钮。
  - 估算：Operator 按调度器口径汇总每个节点已请求的资源（`ClusterNode.requested`）与非实例 Pod 的占用（`NodeInfo.external`）；Docker Node Agent 上报不由 OpenGent 管理的容器的资源上限之和（`external`，没有上限的容器不计入，systemd 节点为 0）。控制面把 `external` 计入已分配；集群有 `requested` 时还要求至少一个就绪节点能放下规格。
- 理由：节点自动扩缩器加节点或其他实例休眠通常在几分钟内释放容量，立即失败让用户反复手动重试；10 分钟覆盖常见的扩容时间，又小于 `ensure_timeout`（15 分钟），等待调度计入启动时限。只取消等待中的操作，避免中断已在执行目标上进行的工作。外部占用只统计设置了上限的容器，没有上限的容器无法给出可靠的占用量，宁可少算也不误判为无容量。
- 验证：单元测试覆盖等待、超时、取消与估算；K3s v1.33 真实集群上的验收测试覆盖多个实例各自的 Pod / PVC、休眠唤醒后复用 PVC，以及无法调度时等待后失败。

## D-114 项目托管云主机与成员实例分层；休眠历史只读本设备缓存（2026-11-27，有效，设计边界，未实施）

- **目标与归属：** 项目按需使用一台或多台云主机。现有的目标分配表达“谁可以使用”，不表达“谁可以开关机、删盘或承担费用”。托管主机只在获授权的范围内管理；不接管手工接入的目标。不同于 D-072 的跨租户资源池，也不改变 D-098 对成员自有 SSH 机器的约束。
- **分层与隔离：** 主机提供容量，执行目标决定放置，实例仍归属项目与成员。沿用租户隔离、项目授权、沙箱等级和实例域名；不把多个 T3 Runtime 聚合为一个环境。主机停机不删除实例数据，销毁受 D-068 的数据保护约束。
- **K8s/K3s 实例扩缩容：** Fleet 编排项目内成员实例的增减，复用现有实例操作；Operator 或 API 直连调和器负责集群资源，Kubernetes 负责 Pod 调度。扩的是独立实例数，不是单个有状态 Runtime 的副本数。管理实例不等于接管集群节点池。
- **休眠读历史：** 阅读成员设备上已缓存的正文不需要实例运行；不以平台保存对话投影换取跨设备离线阅读。明确进入实例继续工作才走原有唤醒协议。本地缓存不保证是完整备份。
- **未决定：** VM 的云账号与付款方、资源独占或共享、预算分摊、空闲后自动删除权限和磁盘保留期列入 PRD §18.2。这里确定的是边界，不批准云开支、具体驱动、表结构或排期。生命周期和验收见 PRD §8.9、§11.4.4。

## D-113 T3 Code 基线更新到上游 main `b972842270`（v0.1.12），遥测改为默认关闭的设置开关（2026-11-26，有效）

- 背景：上游 main 已到 `b972842270`（2026-11-25，正式标签 `v0.1.12` 之后），`apps/server/package.json` 版本为 `0.1.12`，比 D-112 基线多 267 个提交。合并时发现上一轮 t3code#90（D-112）解决冲突时整体保留了 OpenGent 一侧，丢掉了 4 个文件里的上游修复：`EnvironmentAuth`（#41884，"注销其他所有会话"同时结束进行中的登录）、`ws.ts`（#41867 等，ACP Registry 遵守托管策略）、`AcpRegistrySupport`（#41289，本地 ACP 可执行文件用绝对路径启动）、`DesktopClerk`（#42413，改用 Clerk 自带的仅属主可读令牌文件；t3code#91 为修复构建而恢复的旧 `ClerkTokenStore` 随之删除）。D-112 写的"用户可通过设置开启"当时并没有设置项。
- 决策：
  - t3code#94（merge commit `d2b20a89f4`）合并上游并补回上述修复，主仓库锁定 t3code#95 的 `0a77220bc1`（发布版本同步 SDK 副本）。冲突 7 处（`AnalyticsService` 及测试、`ChatComposer`、`ProviderSettingsPanel`、`outside-agents.md`、`package.json`、锁文件）；锁文件按 OpenGent 的安全 overrides 重新生成，`--frozen-lockfile` 通过，相对上游与上一版没有降级。`braces`、`node-forge`、`http-cache-semantics` 在 overrides 中固定到打补丁的版本，否则新版本发布后不带锁文件的安装会跳过 CVE 补丁（`ERR_PNPM_UNUSED_PATCH`）。
  - 遥测：OpenGent 构建只在用户打开"设置 → 通用 → 隐私 → 发送匿名使用数据"后发送产品分析（服务端设置 `opengentTelemetryEnabled`，默认 `false`，逐条事件读取，托管策略不能代为打开）；平台实例无论设置如何都不发送；`limits.telemetry=false`、显式 `T3CODE_TELEMETRY_ENABLED=false` 与 `DO_NOT_TRACK` 仍然优先；开关只作用于本机自己的环境（桌面端内置后端，服务端以 `capabilities.opengentTelemetrySetting` 声明支持）；未开启前不写匿名安装 ID。Web 端中继链路追踪、移动端崩溃报告与连接追踪在 OpenGent 构建中关闭。不带 `OPENGENT_REMOTE` 的构建保持上游行为（AGENTS.md §6）。
  - 语言设置移回"设置 → 通用 → 显示"，本地与平台模式相同；平台账号设置对话框中的同一偏好保留。
  - 交叉审查：Claude Opus 5.5 自审后，由 Codex GPT-6.2-Astra 独立审查 11 轮，直到双方都没有问题。
- 版本：平台按 D-101 发布 `v0.1.12`（产品负责人 2026-11-26 确认，不是 `v0.12.0`）；`runtime/Dockerfile` 的 npm 回退版本改为 `t3@0.1.12`。

## D-112 T3 Code 基线更新到上游 main `a3664ff21d`，遥测默认关闭（2026-11-25，有效）

- 背景：上游从 `c5918e5d24` 推进到 `a3664ff21d`，引入更多遥测、崩溃报告和连接追踪开关；上游 `AnalyticsService` 默认启用并向 `https://ingest.t3.codes` 发送 PostHog 事件。
- 决策：t3code 镜像以 merge commit `d6e7bbcff1` 合并上游，并在 OpenGent 扩展点将 `T3CODE_TELEMETRY_ENABLED` 默认值改为 `false`。本地与 `OPENGENT_REMOTE=1` 平台模式均保持关闭，用户仍可通过显式环境变量或设置开启。新增回归测试覆盖未设置开关时不发出批量请求。
- 审查：本次区间涉及 AnalyticsService、匿名 analytics device ID、server boot/turn/provider 事件、移动端 crash reports 与连接 traces、relay tracing，以及更新检查代码。未发现新的 Sentry、OpenTelemetry exporter 或更新请求夹带遥测数据。

## D-111 T3 Code 基线更新到上游 main `c5918e5d24`（v0.1.11 之后 725 个提交，2026-11-24，有效）

- 背景：上游 main 已到 `c5918e5d24719e10b6822bbd78c7281ba5a660a1`（2026-11-23），比 D-110 基线多 257 个提交，没有新的正式标签。上游把会话空闲卸载时间改为按运行时决定（`idleTimeoutFor`）。
- 决策：t3code#89（`8f9b69afbd`，merge commit）合并，主仓库锁定 `8f9b69afbd`，与 D-110 在同一个主仓库 PR 中提交。3 个代码冲突：`ProviderSessionManager` 在 `recycleWhenIdle` 时仍立即释放，否则用上游的 `idleTimeoutFor`；维护任务测试沿用上游 `Layer.build` 并保留 `layerServerConfig(opengentPlatform)`；定时任务设置合并导入。`routeTree.gen.ts` 与 `pnpm-lock.yaml` 重新生成。`runtime/Dockerfile` 的 npm 回退版本保持 `t3@0.1.11`，SDK 副本无变化。

## D-110 T3 Code 基线更新到上游 main `83119ae8bd`（v0.1.11 之后 468 个提交，2026-11-23，有效）

- 背景：上游 main 已到 `83119ae8bd0507138faa78be56299d073aab2daa`（2026-11-22），比 D-109 基线多 336 个提交，没有新的正式标签。上游改了 Codex 沙箱的 `extraRoots` 可写目录、按原生线程记录空闲卸载、i18n 的语言选择结构，`AnalyticsService.record` 改为返回 boolean。
- 决策：t3code#88（`26f700e2c2`，merge commit）合并，主仓库锁定 `26f700e2c2`。8 个冲突：Codex 先按上游合并 `extraRoots` 再经 `codexSandboxPolicy` 处理平台模式；`ProviderSessionManager` 保留上游的 `ProviderThreadId` 键与 OpenGent 的 `recycleWhenIdle`；模型选择器沿用上游提示结构并保留 `providerSetupAvailable` 开关；i18n 的 OpenGent 语言路径改为写 `{ catalogLocale, formattingLocale }`；其余为导入合并与保留双方测试，`pnpm-lock.yaml` 重新生成。OpenGent 的空 analytics 实现补上 `return false`。`runtime/Dockerfile` 的 npm 回退版本保持 `t3@0.1.11`，SDK 副本无变化。

## D-109 T3 Code 基线更新到上游 main `e7b1b88bef`（v0.1.11 之后 132 个提交，2026-11-21，有效）

- 背景：上游 main 已到 `e7b1b88bef19d5dd83e692b5b70b195f4251a608`（2026-11-20），比 D-107 基线多 99 个提交，没有新的正式标签。上游把 Cursor 的 Agent 与文本生成移到独立的 SDK worker 进程（上游 #39526）。
- 决策：t3code#87（`dd52932b34`，merge commit）合并，主仓库锁定 `dd52932b34`。5 个冲突：Cursor 文本生成与驱动改为经 worker 请求（`CursorAgentSdkTextGenerateInput.disableNestedSandbox`）传递 OpenGent 的"关闭嵌套沙箱"选项，平台实例仍不启用 Cursor 沙箱、也不检查 `~/.cursor/sandbox.json`；Web `state/environments.ts` 与桌面 `DesktopApp.test.ts` 保留双方导入；`pnpm-lock.yaml` 重新生成。`runtime/Dockerfile` 的 npm 回退版本保持 `t3@0.1.11`，SDK 副本无变化。

## D-108 桌面本地模式临时开放 T3 Connect（2026-11-21，有效，临时）

- 背景：OpenGent 构建把 T3 Connect（上游 Clerk 登录 `clerk.t3.codes` + 中继 `relay.t3.codes`）在所有模式下都关掉了：构建时清空 Clerk 与中继配置，桌面端不建 Clerk 桥，本地后端因 `OPENGENT_REMOTE=1` 禁用中继客户端。PRD 11.10 写的是本地模式保留上游全部环境来源（含 T3 Connect），C12 只要求平台模式移除，实现比需求更严。结果是本地模式下，没有公网地址、也不在同一局域网的机器（家里的电脑、NAT 后的 VPS）只能靠 Tailscale 之类的组网工具，手机端 T3 也连不上。产品负责人 2026-11-21 要求先临时开放，OpenGent 自己的连接方式（经 Gateway 的个人环境中继）另行决定（18.2 待决问题 28）。
- 决策：
  - 只在桌面端本地模式开放。浏览器客户端与平台模式仍然隐藏（C1）；平台实例的 Runtime 仍然禁用：og-init 最后追加的 `T3CODE_OPENGENT_PLATFORM=1` 不可覆盖，服务端据此关闭 Clerk 配置、中继客户端、托管隧道与 Agent 活动推送。
  - OpenGent 构建从 t3code 的 `.env.example` 读取上游正式构建使用的公开标识（Clerk 公钥、JWT 模板、CLI OAuth 客户端 ID、中继地址），与上游发布流程相同；PostHog、中继与移动端的链路追踪、移动端 Clerk 配置仍然清空，遥测仍然关闭。
  - Clerk 外壳在启动时选择：本地模式启动才加载；从平台模式切到本地模式，下次启动生效；切到平台模式立即隐藏入口。
  - 桌面端保留 `OPENGENT_T3_CONNECT_IN_LOCAL_MODE` 常量，收回时改为 `false`，服务端与 Web 端的判断一并恢复。
- 理由：这是需求已允许、上游已有的能力，开放成本最低，能立刻解决手机与 NAT 后机器的连接问题；平台模式和实例的边界不变，所以不触及平台的安全与数据约束（AGENTS.md §3.6）。
- 代价与限制：本地模式的连接依赖上游的 Clerk 与中继服务，会话流量经过上游中继，用户需要单独的 T3 账号；上游的服务条款与可用性不受我们控制；macOS 自签名构建没有 Passkey，可用邮箱或第三方登录。
- 放弃：不在平台模式开放（违反 C1 / C12）；不改为自建上游中继（`infra/relay`，部署与 Clerk 实例都要自己维护，不如直接做 OpenGent 自己的中继）。

## D-107 T3 Code 基线更新到上游 main `c7157d376d`（v0.1.11 之后 33 个提交，2026-11-20，有效）

- 背景：上游 main 已到 `c7157d376d828541b86f472d33e2e03f037edc32`（2026-11-20），比 D-104 基线多 310 个提交，并发布了正式标签 `v0.1.11`。t3code#79 以 squash 方式合并（`68df08db41` 只有一个父提交），镜像 `main` 的历史里没有上游 `6fd14f46d6`，直接合并会从更早的 `7d32075e37` 重放 656 个提交、约 290 个冲突文件。
- 决策：先用 `git merge -s ours 6fd14f46d6` 补记已吸收的上游祖先（树不变，已与 `origin/main` 比对），再合并上游 `8a7035ffb5`，剩余 12 个真实冲突（t3code#83，合并提交 `2084f3b56e`）；随后 t3code#84（`1aa21e8689`）合并其后的 10 个上游提交到 `37e14f5c81`，只有 `pnpm-lock.yaml` 冲突并重新生成；t3code#85（`e2ba4a4ede`）再合并 10 个上游提交到 `c7157d376d`，无冲突。主仓库锁定 `e2ba4a4ede`。镜像的上游合并 PR 一律使用 merge commit，**不得 squash / rebase**，否则下一轮合并会丢失祖先。`runtime/Dockerfile` 的 npm 回退版本改为 `t3@0.1.11`；`engines.node` 仍为 26.13.1，构建 Dockerfile 不变。
- 合并要点：冲突均以上游新结构为准并补回 OpenGent 改动：Codex 线程沙箱参数接到上游新增的 stdio MCP 参数；ACP Registry 的平台选项加入上游新增的 `runtimeTempDir`；Cursor 文本生成的 `disableNestedSandbox` 放在上游新增的 `getSdkModels` 参数之后；`ProviderHost` 同时保留平台嵌套沙箱开关与上游的 `compatibility`；`pnpm-lock.yaml` 用 pnpm 12.14 重新生成。逐文件 `grep -ci opengent` 计数无减少。TypeScript SDK 副本已重新同步（`make t3code-sdk CHECK=1` 通过）。
- 验证：typecheck、lint、knip、Web 默认构建与 `OPENGENT_REMOTE=1` 构建通过。逐包测试中 `apps/server`（17 个文件）、`apps/web`（2 个浏览器测试文件）、`packages/ssh`、`packages/provider-fx`、`packages/shared` 的失败在纯上游工作树上同样失败（本机环境）；`apps/desktop` 只有 APFS 图标大小写的 2 个用例失败；移动端 `checkout-new-task-branch` 与 Web `FilePreviewPanel` 单独复跑通过（偶发）。PRD §11.6 的真实实例回归与 Runtime 制品发布另行执行。

## D-106 Admin Web：路由常量移出页面模块、文案按语言分包、Playwright 中用 axe 检查 WCAG AA（2026-11-19，有效）

- 背景：准备开源前核对 Admin Web。入口 chunk 895.98 kB（gzip 276.45）；两种语言的全部文案都打在首屏（`client` chunk 606.27 kB）；AGENTS.md §4.3 要求对比度达到 WCAG AA，但只有 lint（jsx-a11y）检查写法，没有检查渲染结果。
- 决策：
  1. 路由 `validateSearch` 用到的标签页常量从页面组件模块移到 `features/<domain>/search.ts`（7 个文件 9 个常量）。路由定义属于入口包，从页面组件模块导入常量会把整个页面连同依赖打进入口。
  2. 文案按语言分包（`src/i18n/bundles/<语言>.ts`），`initI18n` 只加载当前语言，`setLocale` 先加载目标语言再切换。每种语言一个分包而不是每个命名空间一个：命名空间有 27 个，壳层与页面一打开就要用到其中好几个，按命名空间拆会变成一串小请求。`main.tsx` 不用顶层 `await`：实测它会让构建把首屏预加载的文件从 40 个变成 93 个。
  3. 新增开发依赖 `@axe-core/playwright`（MPL-2.0，只在测试中使用），`e2e/a11y.spec.ts` 对 17 个主要页面在浅色与深色下各检查一次 WCAG 2.1 A / AA 规则，随 `make e2e` 与 CI 运行。
- 结果（`vp build`，未压缩 / gzip）：入口 chunk 895.98 kB / 276.45 kB → 271.26 kB / 84.56 kB；`index.html` 引用的首屏 JS 2207.6 kB / 713.3 kB（88 个文件）→ 747.1 kB / 239.7 kB（40 个文件），另加当前语言的分包（`zh-CN` 212.24 kB / 75.27 kB，`en-US` 230.12 kB / 72.63 kB）。
- axe 首次运行报告 163 处（对比度 89、可见文字不在可访问名称中 70、不允许的 ARIA 属性 4），修复方式：
  - 浅色 `--muted-foreground` 从 `oklch(0.552 …)` 调到 `0.53`：次要文字在 `--muted` 底色上的对比度从 4.39 升到 4.81。令牌命名不变，数值与 t3code 的 zinc 主题略有差异。
  - `components/ui/` 中 4 个组件的变体：标签页触发器用 `text-muted-foreground` 代替 `text-foreground/60`；`destructive` 的按钮与徽标用 `text-destructive-foreground`，提示的描述文字去掉 `/90`。AGENTS.md §4.2 要求尽量不改 shadcn 生成的组件，这里是对比度不达标的修正，重新生成这些组件时要保留。
  - 租户切换器的 `aria-label` 包含可见的租户名；概览页统计卡片的链接去掉与可见文字不一致的 `aria-label`，图表容器加 `role="img"`。
- 唯一的排除项：用户菜单按钮上的姓名缩写是头像图案，不要求出现在按钮的可访问名称里（`label-content-name-mismatch`）。
- 影响与限制：axe 只检查页面打开后的初始状态，不含对话框、菜单与表单校验错误；自动检查只能发现一部分无障碍问题，键盘可达与焦点顺序仍靠各流程的用例与人工走查。新页面要加进 `a11y.spec.ts` 的 `PAGES`（`admin-web/README.md`）。

## D-105 OpenTelemetry 标为未实现；CI 增加竞态检测与 govulncheck，不可信输入的解析加模糊测试（2026-11-19，部分修订，见 D-133 / D-134）

- 背景：准备开源前核对约定与代码。AGENTS.md §3.1 把 OpenTelemetry（`otelgin`、`otelpgx`）列为已定选型，但代码中没有任何链路追踪（`go.mod` 里的 `go.opentelemetry.io/*` 都是间接依赖）；Prometheus 也只有模型网关、中继及其连接器、Operator 提供 `/metrics`。CI 的 Go 测试不带 `-race`；`govulncheck` 只是发版前的手工检查；全仓库只有一个 Fuzz 测试（`FuzzRedactSecrets`）。
- 决策：
  1. AGENTS.md §3.1 的"可观测"一行改为写明现状：Prometheus 已有哪些组件，OpenTelemetry 尚未实现、`otelgin` / `otelpgx` 是届时的选型。现在不实现链路追踪。需求文档 §14 的"创建 / 唤醒全链路 Trace"仍是需求，没有改动。
  2. CI 增加 `go-race`（`make test-race`：server 与 sdk/go 的单元测试加 `-race`，不含集成测试）与 `go-vuln`（`make vuln`），都计入 `ci-ok`。
  3. 给直接解析外部字节的代码加 Fuzz 目标：出站代理的 SNI / Host 判定、CONNECT 请求、DNS 应答与红线地址判断（`internal/egress`、`internal/egress/policy`），模型网关跨协议转换的请求解析与流式回复转换（`internal/modelgateway/translate`）。种子语料随 `go test` 运行；`make fuzz` 逐个目标短时间运行，不放进拉取请求的 CI。
- 理由：约定与代码不一致会让贡献者以为可以直接使用 `otelgin` 的 span 或依赖已有的追踪上下文；而全链路追踪目前没有使用方，按 AGENTS.md §9 不为推测性需求增加复杂度。隧道、Gateway、中继是并发密集的代码，`-race` 是成本最低的回归保护，本地全部通过。`govulncheck` 当前可达漏洞为 0，自动化没有存量问题要先处理。模糊测试的结果不确定，放进拉取请求会让与改动无关的 PR 随机失败，所以只把已发现的失败输入作为种子语料固定下来。
- `govulncheck` 不放进 `server/go.mod` 的 `tool` 段：它要求的 `golang.org/x/*` 版本会经最小版本选择抬高 server 自己的 `x/crypto`、`x/net`、`x/sys` 等依赖，扫描工具不应改变被扫描模块的依赖。改为在 `Makefile` 中以 `go run …@v1.10.0` 固定版本运行，升级时改这一处。
- 发现并修复（两处，都由模糊测试找到）：
  - `ForbiddenHost` 先去掉首尾空白与结尾的点，再解析 IP 字面量；zone 以点或空白结尾的 IPv6 字面量（`fe80::1%.`、`"::% "`）因此变成无法解析的字符串，被当作普通域名放行，`CheckRawURL("http://[fe80::1%25.]/")` 通过。连接时的 `GuardedDialer` 仍会拦截这些地址，所以只是保存时的静态检查漏判。现在先去掉 zone 再判断，两个失败输入保留在 `internal/egress/policy/testdata/fuzz/`。
  - `PlatformAddressAllowed`（带 `platform` 标记的平台端点可以解析到内网地址）按"私有地址段减去若干例外"判断，漏掉了 `0.0.0.0/8` 中除 `0.0.0.0` 以外的地址：平台端点的域名解析到 `0.0.188.7` 时代理会去连接。现在统一用 `ForbiddenAddr` 排除红线地址。`240.0.0.0/4` 不在红线内，仍按内网地址放行，没有改动。触发条件是平台端点的域名被解析到这类地址，可能性很低，属于与注释不一致的漏判。
- 影响：漏洞库随时间更新，与改动无关的拉取请求也可能因为新公布的漏洞在 `go-vuln` 失败，这时升级受影响的依赖或 Go 版本。发版前检查的 `govulncheck` 改为 `make vuln`（`runtime/dev-release.md`）。
## D-104 T3 Code 基线更新到上游 main `6fd14f46d6`（v0.1.10 之后 366 个提交，2026-11-19，有效）

- 背景：上游 main 已到 `6fd14f46d667ff4db712478e8c877a1de80a80fe`（2026-11-18，`apps/server` 版本 0.1.10，正式标签 `v0.1.10` 之后 366 个提交，尚无更新的正式标签）。镜像 `main` 此前停在 D-103 基线之后的 `f59d589119`。上游 `engines.node` 仍为 26.13.1，`packageManager` 仍为 pnpm 12.14.0。
- 决策：没有更新的正式标签，按同步手册以上游 main 的固定提交为基线，在镜像 `main` 上做真实合并（t3code#79，`fb8ce2923f`），逐文件比较 `grep -ci opengent` 计数，确认 OpenGent 改动均保留。同时带入 macOS 启动器修复（t3code#80，`22ffebfdcb`）：afterPack 重写主程序与各 Electron Helper 的 Mach-O `LC_UUID`，再以 `OPENGENT_MAC_SIGN_IDENTITY` 完整签名，并校验应用标识，避免局域网权限按原版 Electron / T3 Code 的 UUID 归属（见 `docs/runtime/dev-desktop-release.md`）。`runtime/Dockerfile` 的 npm 回退版本保持 `t3@0.1.10`，构建 Dockerfile 的 Node 版本不变。
- 合并要点：27 个冲突文件均以上游新结构为准，并补回 OpenGent 改动。
  - 上游 gt-i18n 包装保留在 OpenGent 平台分支外层；两条 OpenGent 新文案补齐了全部 Web / 移动端语言。
  - 供应商状态文案改为上游的 `getProviderStatusMessage(status, resolve, providerSetupAvailable)` 签名。
  - Web 运行时的 Gateway fetch / WebSocket 层接到上游中继遥测的 `isEnabled`。
  - 服务端设置限制放在上游的 simlock 令牌剥离之后。
  - OpenGent 的剪贴板目标改用 `namedClipboardTarget`；测试替身移入上游的共享辅助模块。
  - `pnpm-lock.yaml` 以上游锁文件为基础，用 pnpm 12.14 重新生成。
- 验证：
  - 通过：typecheck、lint、fmt、`i18n:check`、knip、Web 单元测试（5980 个），以及服务端相关子集和桌面端测试。
  - 本机失败：桌面端 `DesktopLinuxUrlHandler` 2 个用例（APFS 不区分大小写）、浏览器 `ChatMarkdown.permissions` 键盘用例和 `renders` 项目。这些失败在合并前的镜像 `origin/main` 上同样出现。
  - 测试使用 Node 26.12.1。
  - 已构建 macOS arm64 DMG `OpenGent-0.1.10-arm64.dmg`，签名身份为 OpenGent Dev Signing（`com.opengent.desktop`）。deep / strict 与标识要求校验通过，主程序 UUID 与原版 Electron 44.10.1 不同。
  - 局域网权限仍需安装后实测。`TestRealRuntimeImage` 与 PRD §11.6 回归在本次更新中未运行。
- 影响：桌面端与平台版本仍为 0.1.10。重写 UUID 后，macOS 可能重新请求局域网授权。

## D-103 T3 Code 基线更新到上游正式标签 `v0.1.10`（2026-11-17，有效）

- 背景：上游发布正式标签 `v0.1.10`（`7d32075e37`，2026-11-16），在 D-102 基线 `afff0d3efe` 之后 1078 个提交；上游 main 当时领先该标签 127 个提交。上游 `engines.node` 改为 26.13.1，`packageManager` 改为 pnpm 12.14.0。
- 决策：按同步手册优先选择正式标签，以 `v0.1.10` 为源码基线，在镜像 `main` 上做真实合并（t3code#76），逐文件核对 OpenGent 新增行均保留；`runtime/Dockerfile` 的 npm 回退版本改为 `t3@0.1.10`，CLI 归档构建改用 `node:26.13.1-bookworm` 与同版本的 `VP_NODE_VERSION`（pnpm 由 corepack 按 `packageManager` 安装）。
- 合并要点：24 个冲突文件均以上游新结构为准补回 OpenGent 改动——桌面端更新的平台 feed 校验接到上游新的 `admitAfterCheck` 准入流程；平台连接断言同样覆盖上游新增的设备批准路径；Cursor 文本生成的嵌套沙箱开关移到上游按运行重试沙箱的位置；平台模型限制按 `settleRunBeforeStart` 的新参数补齐运行上下文。
- 验证：typecheck、lint、knip、格式检查、Web 默认与 `OPENGENT_REMOTE=1` 构建通过；各包测试除与纯上游 `v0.1.10` 相同的本机环境失败外全部通过（t3code#76）。两种架构的 CLI 归档已构建，制品 `opengent/t3code:0d96247488` 已发布；`TestRealRuntimeImage`、`TestRealRuntimeMCPEndpoint` 通过，`TestRealRuntimeIDE` 用上一基线的镜像同样失败，与本次合并无关。PRD §11.6 回归（2026-11-17，本机 Compose 平台 + 真实 arm64 Runtime，`make e2e-m3` 加桌面端）：桌面端 5 个用例、成员 Web 的终端、浏览器预览、重启重连通过。发现两处与本次合并无关、上一基线同样存在的问题：成员 Web 的 RPC 套接字偶尔不带 `og_ticket`（T3 申请的是带用途的 `/api/auth/websocket-ticket/rpc`，OpenGent 的 Gateway 路由只匹配不带用途的路径；t3code#77 已修复，随下一次子模块更新带入）；桌面端用例的本地首次运行步骤没有处理上游欢迎页的导入勾选与 Start 按钮（本 PR 修正）。无模型时的"休眠 / 吊销后恢复上次草稿"两个用例在新旧基线上都失败，待查。需要真实模型回合的用例未覆盖：测试用模型供应商凭据已失效（401）。
- 落地（2026-11-17）：子模块指针改为镜像 `main` 的 `4b42f1cb7f`（带入 t3code#77），制品 `opengent/t3code:4b42f1cb7f` 已发布，`TestRealRuntimeImage`、`TestRealRuntimeMCPEndpoint` 通过。
- 影响：`v0.1.10` 标签上 `apps/server/package.json` 的版本仍为 0.1.9（上游在发布流程中改写版本号）。按 D-101 平台版本跟随基线，下一个 OpenGent 发布取 0.1.10。

## D-102 T3 Code 基线更新到上游 main `afff0d3efe`（v0.1.9 之后 846 个提交，2026-11-13，有效）

- 背景：上游 main 已到 `afff0d3efe6f9ad22df9aebb3acb07bb144b49cd`（2026-11-12，`apps/server` 版本 0.1.9，`v0.1.9` 之后 846 个提交；最新 nightly `v0.1.10-nightly.20261113.4616` 落后 61 个提交），镜像 `main`（`c3bab1c79e`）此前基于 `bb4afa5425`（D-094）。
- 决策：以 `afff0d3efe` 为源码基线，在镜像 `main` 上做真实合并（t3code#75），按合并前 OpenGent 树逐文件核对 OpenGent 引用；`runtime/Dockerfile` 的 npm 回退版本改为 `t3@0.1.9`，平台 Runtime 仍以源码归档制品为准。OpenGent 构建只保留 OpenGent 自己的语言设置：上游新增的显示语言设置在平台构建中隐藏，上游 gt 文案跟随 OpenGent 语言（zh-CN → zh，其余 → en）。
- 合并中发现并修复：未签名的 OpenGent macOS 构建以 ad-hoc 签名钩子替换了上游的 `afterPack`（`prepare-server-compile-cache.cjs`，`bb4afa5425` 起已存在），v0.1.7 桌面端因此缺少服务端编译缓存；现在签名钩子先生成编译缓存再签名。OpenGent 的 Web 扩展点在模块加载时读取上游对象（`globalThis.fetch`、环境 ID atom），破坏了上游浏览器测试的替身；改为使用时读取。
- 影响：上游测试在本机有一批与环境相关的失败（符号链接临时目录、npm 启动器、浏览器流与设备代理套接字等），合并前后与纯上游一致；运行测试前必须取消 shell 中的 `OPENGENT_REMOTE`，否则上游测试挂起。PRD §11.6 回归、Runtime 制品构建与 `TestRealRuntime*` 冒烟检查在镜像 PR 合并前完成。
## D-101 版本号跟随 T3 Code 基线版本，首个发布为 v0.1.7（2026-11-07，有效）

- 背景：仓库此前没有任何发布标签，版本来自 `git describe`；SDK 按 AGENTS.md §7 的旧规则写成 `1.0.0-alpha.0`（主版本对应 `/api/v1`）。M0–M7 完成后准备首个发布。
- 决策（产品负责人 2026-11-07）：平台、Helm Chart、桌面端与三种 SDK 使用同一个版本号，跟随 t3code 子模块的基线版本（`apps/server/package.json`）；首个发布为 v0.1.7。SDK 不再以主版本对应 API 版本：1.0 之前接口路径仍为 `/api/v1`，次版本可能有不兼容变更，在发布说明中标注。桌面端沿用自签名（D-087）。发布步骤见 `runtime/dev-release.md`。
- 理由：用户看到的客户端版本与 T3 Code 一致，排查上游问题时不需要换算；一个版本号贯穿所有组件，部署与升级只需要对齐一个值。
- 影响：版本规则统一改为跟随基线（另见 D-142 正式 `v*` 标签全量重编要求）；`sdk/*` 的版本改为 0.1.7。两次上游同步之间如果需要发 OpenGent 自己的修复版，版本号的取法届时再定。
- 落地记录（2026-11-12/13）：v0.1.7 与 `sdk/go/v0.1.7` 已打标签并发布；平台镜像、Chart、Runtime 与桌面端资产已交付，桌面端版本已在 stable 登记。完整发布记录见 `docs/archive/release-v0.1.7.md`。Claude provider、GitHub Actions、PyPI / npm 按发布范围保留为延期项。`v0.1.7` 标签记录的 t3code 提交 `a8a43b64d6` 未推送，源码已由 t3code#74 补回为 `c3bab1c79e`，main 经 #381 改指该提交，标签不移动。

## D-100 M6 收尾：未单独实施的项与保留的待办（2026-11-07，部分项已结项，见 D-142）

- 背景：M6（P2 功能，`archive/plan-m6-p2.md`）的只读分享、MCP 端点、端口预览、定时任务唤醒、平台资源池、Kata、LLM 代理（模型网关）、更多 Agent（Qwen Code）、企业微信邮箱、IDE 联动与自定义镜像都已完成，运行时说明在 `runtime/` 各文档。方案移入 archive 前，把其中仍然有效、但不属于任何运行时文档的结论记在这里。
- 决策：
  - SSH 目标的 bubblewrap 增强（PRD §8.5）不单独实施：D-065 之后 SSH 实例已经是只读 Runtime rootfs、只绑定家目录与工作区、`ProtectSystem=strict`、`PrivateDevices` 与独立网络命名空间的 systemd 单元，再包一层 bubblewrap 不增加隔离，还会和 T3 / Agent 自带的沙箱冲突；需要更强隔离时用 Docker / K8s 目标的 gVisor 或 Kata。
  - 定时任务（PRD §11.5）用 T3 自带的定时任务，平台只负责运行前唤醒（与 PRD"由平台实现"的写法不同，见 `runtime/spec-lifecycle-policy.md`）。
  - IDE 联动只做 code-server（经端口预览访问）；VS Code Remote Tunnels 需要微软账号，与平台身份体系冲突，不做。
  - Gemini CLI / Gemini ACP 不推进（产品负责人 2026-10-29），已有代码、预置目录条目与模型网关的 Gemini 协议保留。
- 保留的待办（都不在近期计划内，重新启动时各自出方案）：
  - 成员客户端：T3 原有界面的全量翻译与向上游提交 i18n 提案（`archive/plan-t3code-i18n.md` 方案 3）；移动端与移动推送（C10），等上游稳定后评估，发布需要 Apple / Google 开发者账号。
  - 模型网关：订阅 / OAuth 账户（第一个 ChatGPT 暂缓，D-099）；插件签名（插件随平台镜像发布，D-082）；价格对账（目录估算与供应商账单比对，需要账单）；`archive/plan-model-gateway-plugins.md` §10 中标为 `NOT RUN` 与部分完成的验收格子。

## D-099 模型网关的 ChatGPT 订阅账户暂缓实施（2026-11-06，已废弃，见 D-145）

- 背景：D-096 计划让租户管理员把 ChatGPT 订阅登记到模型网关，经路由组分给成员使用。D-098 之后成员自己的机器走本地模式，T3 Code 原生支持个人 ChatGPT 登录（Codex CLI 的 ChatGPT 登录与 T3 的 managed Codex 账户），平台不需要参与；D-096 只剩"组织共享订阅给平台实例使用"这一个场景，且有订阅条款风险（个人订阅不得多人共用，Business / Enterprise 按席位）。
- 决策（产品负责人 2026-11-06）：D-096 暂缓，不实施。平台实例的模型仍只来自 API Key 供应商（D-095）；成员要用自己的 ChatGPT 订阅，在本地模式中登录。方案 `plan-model-gateway-chatgpt.md` 保留为草稿，需要时重新评估后再推进。
- 影响：已开始的 G1 / G2 代码未合并，已删除；第 393 项与 ChatGPT 测试账户需求撤回。

## D-098 取消成员自助 SSH 机器；成员自己的机器走本地模式，只经模型 API Key 使用平台模型（2026-11-06，有效）

- 背景：D-091–D-093 让成员把自己的 SSH 主机接入平台（所有者可见范围、冻结、规格开关、桌面端经本机 SSH 安装 Node Agent）。这条路径要求主机有 root / 免密 sudo、systemd 与 cgroup，并在个人机器上装系统级 Node Agent，实例随之受出站、托管条目、审计等平台管控。产品负责人的本意是成员机器"和本地模式一样不受平台管控，只是可以直接用平台的 API Key"；这个需求 T3 原有的 SSH 远程环境（本地模式，免 root、不装东西）加模型虚拟 Key 就能满足。
- 决策（产品负责人 2026-11-06）：删除成员自助 SSH 机器——服务端的所有者分支、租户与规格开关 `allow_member_ssh_targets`、冻结与通知，Admin Web 的开关与只读视图，成员客户端的"我的机器"；成员再调用 `POST /targets` 回到 `403`。迁移 `20261106120000` 直接清除现有成员机器：其上的实例标为已清除、进行中的操作失败、机器连同节点删除（主机上的 Node Agent 与容器由成员自行卸载）。成员客户端在本地模式（含 T3 的 SSH 环境）的智能体设置中提供"使用 OpenGent 模型"：选项目后签发模型 API Key，写入 `opengent-claude` / `opengent-codex` 两个 Provider 实例（Claude Code 用 `ANTHROPIC_BASE_URL` / `ANTHROPIC_AUTH_TOKEN`，Codex 用 `-c model_providers.opengent.*` 与 `OPENGENT_API_KEY`），再次应用换新 Key 并吊销旧 Key，"移除"删除实例并吊销 Key。新增成员接口 `GET /me/model-keys/models` 返回项目经虚拟 Key 可用的模型（与实例经模型网关相同的规则）。
- 理由：成员自己的机器没有需要平台托管的东西，平台只提供模型；复用上游 SSH 环境与已有的虚拟 Key，不再维护一套所有者模型与安装链路。租户仍以"允许签发模型 API Key"决定是否开放，用量照常记在成员与项目名下。
- 影响：D-091、D-092、D-093 废弃。`execution_targets.owner_id`、`visibility` 的 `owner` 取值与 `instance_classes.allow_member_ssh_targets` 保留一个版本（上一版本仍能读写），下一版本删除；`target_ssh_installs.port = 0` 的放宽同样保留到那时。

## D-097 CI 按改动范围运行、并行分片，工具用预编译二进制，汇总检查 ci-ok（2026-11-06，有效）

- 背景：最近 50 次运行中 `ci` 全部失败、`images` 全部在 60 分钟处超时被取消。拆开每个任务的排队、准备、运行三段后，排队几乎为 0，慢的是藏在"运行"里的准备：setup-go 的缓存只在任务成功时保存，server 任务从未成功，每次都从零下载模块、编译 sqlc / buf / golangci-lint 等工具（约 9 分钟）；Go 1.26.9 之后又按 `toolchain` 下载 go1.27.2；`images` 在 QEMU 模拟的 arm64 中编译全部 Go 组件。
- 决策：`ci` 由 `changes` 任务按改动范围跳过任务（拉取请求；main 全部运行），`ci-ok` 汇总结果，必需检查只设 `ci-ok`——拉取请求不用工作流层的路径过滤，避免被跳过的必需检查一直等待；main 上只改文档的提交不触发。拉取请求只跑最新一次推送（`cancel-in-progress`），main 每个提交单独成组不取消。Go 测试以 `-tags=integration` 一次跑完（单元测试的超集），按实测耗时（`scripts/ci/go-test-durations.txt`）均衡分到 6 台 runner；Vitest 分 3 片，Playwright 用构建任务的产物分 2 片（私有仓库的 runner 只有 2 个 vCPU，两者默认都只开 1 个 worker）。Playwright 不装 apt 依赖（runner 镜像自带 Chrome 的系统库，apt 源多次以约 20 kB/s 卡住十分钟以上）。sqlc、buf、controller-gen、golangci-lint 下载与 `server/go.mod` 同版本的发布二进制（校验 GitHub 记录的 SHA-256），不现场编译。平台镜像与 E2E 的测试 Runtime 镜像的 Go 可执行文件在 runner 上编译后打包（`GO_BINARIES=go-prebuilt`），Dockerfile 中与目标架构无关的阶段在构建机架构上运行，`images` 用一次 `docker buildx bake` 并行构建推送全部组件。新增的 Action：`dorny/paths-filter`、`golangci/golangci-lint-action`、`pnpm/action-setup`。
- 取舍：拉取请求只改文档时仍会运行 `changes` 与 `ci-ok` 两个十几秒的任务，换取必需检查不卡住。缓存只用 setup 类 Action 自带的（Go 按任务区分 key，pnpm、uv），不缓存 Playwright 浏览器与 Docker 层。

## D-096 模型网关的第一个订阅供应商是 ChatGPT，经 Codex 后端、设备码登录（2026-11-06，有效；扩展见 D-145）

- 背景：D-095 让模型网关首版只支持 API Key 供应商，订阅 / OAuth 账户按供应商逐个开放。参考实现 Magpie 已有 ChatGPT（Codex 后端）的设备码登录、令牌刷新与额度窗口，迁入自有内核时按当时的范围剥离了。
- 决策（产品负责人 2026-11-06）：第一个开放的订阅供应商是 ChatGPT。租户管理员以设备码登录把 ChatGPT 账户登记到自有连接下（上游 `chatgpt`，`auth_kind = device_code`），令牌信封加密保存、只在 Gateway 内存中使用；推理走 Codex 后端（`chatgpt.com/backend-api/codex/responses`），额度按 5 小时与每周窗口冷却与轮转。方案见 `plan-model-gateway-chatgpt.md`。
- 理由：设备码不需要回调地址，平台在内网也能登录；Codex 后端与 Codex CLI 的 ChatGPT 登录方式一致，Magpie 有可迁入的实现；成员个人订阅登录仍禁止（PRD §6.5、R8），账户只能由租户管理员登记。
- 影响：订阅条款是否允许共享使用由租户负责，添加账户时要求租户管理员确认；计划类型与成员数是否限制、真实验收用的账户见方案第九节待确认。

## D-095 模型网关首版只支持 API Key 供应商，验收完成后改为默认开启（2026-11-05，部分修订，见 D-129 / D-134 / D-142）

- 背景：模型网关（M6 L，`plan-model-gateway-plugins.md`）的发布门要求订阅 Provider（OAuth / 设备码账户）、管理能力与插件安全全部通过，因此一直是默认关闭的可选插件。订阅账户需要按供应商核对条款与授权地区，方案 §11 第 4 项的推荐默认值是首批只做 API Key 供应商；插件签名已按 D-082 暂缓，价格对账需要供应商账单。
- 决策（产品负责人 2026-11-05）：发布门改为"首版只支持 API Key 供应商"——自有连接的 API Key 账户与三个外部后端（CLIProxyAPI、New API、Sub2API）的推理 Key；订阅 / OAuth 账户以后按供应商逐个开放，每开放一个单独验收。插件签名继续按 D-082 暂缓；费用继续以"内部估算"显示，有账单后再做价格对账。剩余可直接实测的格子（Helm 升级与多副本、真实 Runtime 的配置下发、外部 connector，New API 的 dedicated 级别）通过后，Compose 与 Helm 的部署开关（`OPENGENT_MODEL_GATEWAY__ENABLED` / `modelGateway.enabled`）默认值改为开启；二进制的配置默认值仍为关闭（没有代换监听地址时开启会启动失败），由部署清单决定；租户策略 `instance_model_gateway` 仍默认关闭，由租户管理员逐个开启。
- 理由：API Key 路径已有真实上游推理、continuation、用量与费用、多租户与吊销的验收，订阅账户是条款与运营问题而不是工程缺口；部署开关默认开启只让 `/m/` 可用，不改变任何租户的实例配置。
- 影响：`plan-model-gateway-plugins.md` §10 的发布门按本条判断，"订阅 Provider"一行不再阻塞发布；部署默认开启后 Gateway 默认提供 `/m/`（需要 `tunnel.credentialPublicAddr`，Helm 已校验），关闭仍是 `model_gateway.enabled=false`。

## D-094 T3 Code 基线更新到上游 main `bb4afa5425`（v0.1.7 之后 25 个提交，2026-11-05，有效）

- 背景：上游 main 已到 `bb4afa5425c52104a9261fa2d022cb8ba2fcc099`（`v0.1.7` 之后 25 个提交；最新 nightly `v0.1.7-nightly.20261104.4151` 同样落后 25 个提交）。核对时还发现，上一轮 v0.1.5 合并（t3code#66）在上游重构过的文件里丢失了部分 OpenGent 改动：桌面平台模式的首次启动判断、实例最近会话记录、跨模式通知、平台实例的版本不一致提示豁免、平台模型缺失的发送说明。
- 决策：以 `bb4afa5425` 为源码基线，在镜像 `main` 上做真实合并（保留双方历史），并按合并前 OpenGent 树逐文件核对 OpenGent 引用，在上游新结构上补回上述改动（t3code#67）。`runtime/Dockerfile` 的 npm 回退版本为 `t3@0.1.7`；平台 Runtime 仍以源码归档制品为准。上游 `engines.node` 改为 26.12.1，CLI 归档构建（`runtime/t3/build.Dockerfile`）随之整体改用 `node:26.12.1-bookworm`，从 npm 安装 corepack（Node 25 起不再自带），并安装归档步骤需要的 `patchelf`。上游 T3 现在先监听端口、在处理器就绪前对请求回 503；Runtime Agent 的就绪判断随之改为不把 503 当作就绪，否则控制面会在 T3 能处理请求前把实例视为就绪（Runtime 冒烟检查 `TestRealRuntimeMCPEndpoint` 发现）。
- 影响：之后每次合并上游，除"OpenGent 引用数不减少"的检查外，还要和合并前的 OpenGent 树比较，不能只和镜像 `main` 比较——后者可能已经带着上一轮的丢失。上游删除的测试（欢迎向导隐藏使用说明、平台 Provider 设置只读）以及 OpenGent 组件测试迁移到 `*.browser.test.tsx` 作为后续工作，不阻塞本次基线。

## D-093 平台不为成员代为连接 SSH 主机，成员机器由桌面端经本机 SSH 安装（2026-11-04，已废弃，见 D-098）

- 背景：D-091 允许成员经 `POST /targets/{id}/ssh-installs` 让平台代为连接自己的主机；D-092 又决定连接信息只在成员客户端本地。平台代装仍要在请求中拿到主机与凭据，并让控制面替任意成员向任意地址发起 SSH 连接（`plan-member-ssh-targets.md` 第五节"控制面成为内网拨号点"）。上游 T3 Code 已有 `@t3tools/ssh`（系统 `ssh`、本机配置、askpass、`known_hosts`），桌面端 `DesktopSshEnvironment` 基于它。
- 决策（产品负责人 2026-11-04）：成员机器由桌面端用 `@t3tools/ssh` 经成员本机的 SSH 执行预检与安装（P5），Web 端只给安装命令；平台的 SSH 代装只限租户管理员与管理员机器，成员调用返回 `PERMISSION_DENIED`。服务端的限制先行实施，P5 在 t3code 上游同步合入后实施。不复用上游的"SSH 远程环境"整体（那是不经平台的本地模式，没有 Node Agent、出站策略、快照与审计）。
- 理由：平台完全不接触成员的连接信息，主机密钥按成员本机 `known_hosts` 校验，控制面不再为成员向任意地址拨号；复用上游 SSH 能力，不另写 SSH 客户端。
- 影响：D-092 中"成员发起的代装不保存连接信息"不再适用（成员不能代装）；迁移 `20261104120000` 允许的 `port = 0` 安装记录不会再产生。Web 端成员只能自行执行安装命令。

## D-092 成员 SSH 机器的连接信息只在客户端本地；停用冻结、删除即清理；规格开关决定能否使用（2026-11-04，已废弃，见 D-098）

- 背景：D-091 留下三个问题（`plan-member-ssh-targets.md` 第 380–382 项）：成员停用或删除后机器怎么处置、开关关闭时能否删除、实例规格默认只允许 `docker` 导致成员机器在默认配置下不会被调度。
- 决策（产品负责人 2026-11-04）：平台不托管成员 SSH 机器的连接信息——主机、端口、用户名、主机指纹与凭据只保存在成员客户端本地，成员发起的代装只在内存中使用它们，安装记录不保存（首次连接观察到的指纹仍写入记录供客户端固定，审计保留平台拨号的主机与端口）。成员停用时机器冻结（不接纳新放置），恢复后照常；删除账号时平台清理其机器与节点记录（`owner_id` 级联）。开关关闭时成员仍可删除自己的机器。实例规格增加 `allow_member_ssh_targets`（默认关），开启的规格可以用所有者自己的 SSH 机器，不受 `allowed_target_types` 限制，只能用于 standard 沙箱等级。
- 理由：连接信息属于成员自己的环境，放在客户端本地使平台侧的停用与删除不影响用户数据，也减少平台持有的敏感信息；规格开关让管理员按规格决定是否允许成员机器，而不必把 `ssh` 加进类型列表（那会同时放开管理员的 SSH 机器）。
- 影响：迁移 `20261104120000_member_ssh_targets_local_config.sql`（规格列、安装记录 `port` 允许 0、`owner_id` 级联）；接口 `InstanceClass` / `InstanceClassInput` 增加 `allow_member_ssh_targets`（修改时省略按 false）；成员客户端（P5）负责本地保存连接信息。

## D-091 成员自助 SSH 机器按账号归属，开关关闭只冻结新增能力（2026-11-02，已废弃，见 D-098）

- 背景：成员需要在自己的项目中接入可信 SSH 主机。直接把成员创建的目标设为租户共享会让其他成员获得主机与实例使用权；关闭租户开关时回收已有节点又会中断正在运行的实例。
- 决策：执行目标增加 `owner_id` 与 `visibility=owner`。成员自助路径只允许 `type=ssh`、Agent 接入和标准隔离等级，机器、节点和实例只对所有者可用，租户管理员可读但不能转交、停用或写入成员机器。`allow_member_ssh_targets` 默认开启；关闭只拒绝成员新建目标、注册令牌、SSH 安装和新实例放置，已有节点与已放置实例继续运行；关闭期间所有者仍可删除自己的机器。SSH 目标不增加地域或私网限制，仍执行云元数据与链路本地地址红线。
- 理由：所有权把成员主机的信任边界限定在账号内，纯读时冻结保持开关可逆并避免后台回收造成数据中断；地域与私网限制是额外的部署策略，按产品确认暂不引入。
- 影响：成员账号被停用后机器记录保留且不能新建实例；账号删除后 `owner_id` 置空，目标需后续孤儿清理策略。管理员仍可通过实例生命周期治理项目内实例，但不能操作成员机器本身。

## D-090 Perplexity SPACE 的 Runtime 镜像发布到 Docker Hub 公开仓库（2026-10-30，有效）

- 背景：SPACE 的模板构建只接受 Docker Hub 上可匿名拉取的镜像，或运维在 SPACE 构建服务中登记的 AWS ECR 仓库，不接受带仓库凭据的请求；平台仓库与阿里云仓库都构建失败（M7-2 实测，`ops-sandbox-target.md`"Perplexity SPACE"）。可选做法：A 发布到 Docker Hub 公开仓库；B 只支持 AWS 上的 SPACE，由运维同步到 ECR，平台增加按目标覆盖 Runtime 镜像引用；C 暂不开放 SPACE 目标。
- 决策（产品负责人 2026-10-30 确认 A，同意 Runtime 镜像对外公开）：
  1. Runtime 镜像在阿里云之外同时发布到 Docker Hub 公开仓库（多架构，SPACE 主机为 x86_64，至少包含 linux/amd64），使用部署中有 SPACE 目标的 Runtime 版本按 Docker Hub 的引用登记。平台不增加按目标覆盖镜像引用的功能。
  2. SPACE 上不支持自定义镜像与 `egress=platform`（平台限制，与本决策无关）；SPACE 目标用目标级开关 `custom_images=false` 关闭自定义镜像。
- 理由：不需要平台新功能，任何部署方式的 SPACE 都能用；Runtime 镜像不含密钥，内容与阿里云发布的相同。
- 影响：Runtime 镜像（含 t3code 构建产物）对外公开。Runtime 版本只有一个镜像引用，按 Docker Hub 登记后同一部署的其他目标也从 Docker Hub 拉取（国内网络可能较慢）；需要分开时改用 B 的按目标覆盖（新功能，届时追加决策）。Docker Hub 命名空间与发布凭据由产品负责人提供，CI 发布另需在密钥库中配置。

## D-089 Vercel Sandbox 不作为 M7 验收项，M7 以 E2B 云与 Daytona 的真实验收收尾（2026-10-29，有效）

- 背景：Vercel Sandbox 要求 Pro 或 Enterprise team，免费 Hobby 账号被驱动校验拒绝（`vercel_plan_hobby`）；产品负责人确认没有 Pro 套餐的预算。
- 决策：
  1. Vercel 驱动保留（替身一致性测试与 Hobby 账号上的 API 一致性测试已通过），其接入、休眠唤醒、会话上限轮换（E2B 云已验）与 VCR 镜像同步不做真实验收，文档如实标注"未真实验收"。
  2. M7 的验收范围为：E2B 云与 Daytona 的成员全流程、自定义镜像（私有仓库真实拉取）、会话上限轮换（空闲与强制）、`egress=platform` 红线（结论见 D-088）。
  3. 计划文件 `plan-m7-sandbox-drivers.md` 标为已完成并移入 `archive/`（代码与生成物的注释只写文件名，不受影响）。
- 影响：M7 不再包含 Vercel 的真实验收事项；`ops-sandbox-target.md` 的 Vercel 一节如实标注验证范围。

## D-088 E2B 云不启用 `egress=platform`，不在 Runtime 内额外封堵 MMDS（2026-10-28，有效）

- 背景：M7 真实账号验收（`ops-sandbox-target.md` 文末）发现 E2B 云沙箱（Firecracker）能访问 `169.254.169.254:80`（HTTP 401，沙箱自带的 MMDS），`denyOut` 不作用于它；`egress=platform` 的红线测试里，放行域名解析到该地址时同样可达，不满足 M7 红线 2（云元数据地址任何规则下都不能放行）。
- 决策（产品负责人 2026-10-28）：
  1. 记录为已知限制，E2B 云目标保持 `OPENGENT_SANDBOX_E2B_PLATFORM_EGRESS` 关闭（默认），不对 E2B 云启用 `egress=platform`。
  2. 不在 Runtime / og-init 内用 iptables 额外封堵 MMDS。
  3. E2B 云的一致性测试以 `OPENGENT_TEST_EGRESS_REPORT_ONLY="cloud metadata"` 只报告该项。
- 理由：MMDS 属于沙箱自身的元数据，不是宿主机或云账号的凭据；封堵要在沙箱内改网络，增加复杂度且依赖沙箱内 root。
- 影响：E2B 云目标只能使用 `egress=tunnel`；若 E2B 日后让 `denyOut` 覆盖该地址，重新跑红线测试后再评估开启 platform。

## D-087 当前桌面交付采用自签名，公共可信证书与公证作为未来可选扩展（2026-10-26，有效）

- 背景：产品负责人确认当前桌面交付采用自签名证书，原 D-037 将其限定为正式证书到位前的临时方案，已不符合当前选择。
- 决策：
  1. macOS 使用稳定的自签代码签名身份，Windows 使用自签证书完成 Authenticode 签名；Linux 保持 SHA-256 校验和与 GPG 签名。
  2. Apple Developer ID、Hardened Runtime 与公证，以及 Windows Azure Trusted Signing / EV 证书，作为未来按公众信任需求选用的扩展，不再是当前 D2 的前置条件。
  3. 私钥、含私钥的证书容器与口令不进入代码仓库、日志或构建产物。本地构建材料保存在权限受限的专用目录或独立钥匙串；CI 使用密钥库或云 HSM。公开证书与 GPG 公钥可提供给安装者核对签名身份。
  4. 自签名可能引起 Gatekeeper / SmartScreen 的信任提示或被组织策略拦截；系统不信任签发者不等于文件签名损坏。分别检查签名完整性、身份一致性与系统信任，不承诺免提示或自动更新一定成功。
- 理由：采用当前已选择的自签名交付方式，将公共可信证书的申请与公证从当前阶段的完成条件中移除。
- 验收与状态：D2 当前自签名方案已完成，D1 已有的产品负责人确认保持不变。签名安装包可安装、可经更新源自动更新的要求继续有效，相关执行记录按实际结果保留；CI 签名流水线的运行证据单独跟踪，不影响当前自签名方案的完成状态，本地结果不能作为 CI 通过的证据。
- 影响：替代 D-037；同步 PRD §11.9、§17、§18、M3 计划与桌面发布手册。

## D-086 隔离 domain 的 HTTP 传递依赖（2026-10-26，有效）

- 背景：domain 引用 egress 的规则与地址校验时会连带引入代理、gRPC 和 HTTP；公共后缀库也通过 cookiejar 引入 HTTP，违反 AGENTS.md §3.2。
- 决策：出站纯规则放在 `internal/egress/policy`，domain 只依赖该子包；egress 保留类型别名与转发函数兼容现有调用。品牌图片 MIME 嗅探、租户邮箱域名的公共后缀校验放在 service，账本分类保留纯字符串和整数规则。用生产依赖图测试防止直接或传递引入 HTTP、Gin、pgx。
- 影响：只调整代码依赖，不改变校验、出站、安全边界或 API 行为，不新增第三方依赖。

## D-085 模型网关的有状态 continuation：绑定存数据库、只存响应 ID 哈希，D-076 白名单增加 Responses 的状态字段（2026-10-25，有效）

- 背景：plan-model-gateway-plugins.md §4.4、§5.2 要求 Responses 的 `previous_response_id` 粘滞到原连接与不可变的路由组发布版本，绑定保存在服务端并按调用方隔离，撤销优先、不回退。此前只有内存中的会话前缀哈希（D-078），多副本不共享、也不能保证粘滞；并且客户端可以把任意 `previous_response_id` 发到租户共享的上游账户，继续其他成员保存在同一账户中的回复。
- 决策：
  1. **白名单扩展（D-076）**：`/m/responses/` 请求另读 `previous_response_id`、`store` 与 `conversation` 是否存在（不读其值），只用于判断请求是否依赖上游状态、回复是否会被保存；`/p/` 不变。
  2. **绑定存数据库**：表 `model_continuation_bindings`（FORCE RLS），多副本共用；只保存响应 ID 带域前缀的 SHA-256，不保存原文（它是从上游账户读回回复的句柄）。账本中 Responses 回复的 `backend_request_id` 同样只存哈希。
  3. **必须有绑定**：带 `previous_response_id` 的请求没有本调用方的有效绑定就拒绝（`CONTINUATION_EXPIRED`），不按普通请求路由——否则成员可以借共享上游账户继续他人的回复。代价是本功能上线前产生的回复不能继续。
  4. **不切换**：continuation 只调用绑定的连接与账户一次，每次重新校验授权；撤销时 `CONTINUATION_REVOKED`，不回退到最新版本。
  5. **只登记同协议直通的回复**：协议转换的路由不提供有状态能力。
- 放弃：继续使用内存粘连（多副本与重启后失效，且不能阻止跨成员继续）；未知 ID 按普通请求路由（安全问题见第 3 点）；保存响应 ID 原文（等同于保存会话内容的取回凭据）。

## D-084 第 90–155 项按 D-083 的规则确认与实施（2026-10-24，有效）

- 背景：产品负责人 2026-10-24 下午确认待确认清单第 90–155 项（模型网关插件目录与虚拟 Key、推理强度映射、M7 沙箱驱动与 `egress=platform`、会话上限前重启、沙箱目标的自定义镜像），沿用 D-083。
- 决策：
  1. 已确认的做法作为默认值。
  2. 做成开关：模型网关（外部 connector 对未设置租户的默认状态、摘要不一致时整体拒绝启动或只停用该插件、新租户是否默认允许模型 API Key、个人 API Token 能否管理模型 Key、签发范围与每人上限、是否逐请求审计虚拟 Key 调用、推理强度向上或向下取值、用量报表按镜像分组）；沙箱目标（Vercel 快照保留、提供哪些驱动、账号检查严格模式、Vercel 资源取整或拒绝、目标级允许自定义镜像）；沙箱实例（`:upgrade` 自动受保护重建或待重建、对存量 E2B 沙箱重新下发出站规则、实例上保存出站回退警告、强制重启通知租户管理员与提前提醒）。
  3. 不做放宽开关：`/m/` 端点白名单（第 154 项，租户共享上游账户的跨成员数据）与 `egress=platform` 规则翻译的"失败即收紧"（第 101、111、112 项），它们比 Gateway 判定更宽的做法属于安全边界。
  4. 其余条目按确认执行，不增加开关。

## D-083 有合理替代做法的行为做成管理员开关，默认值为已确认的做法（2026-10-24，有效；D-129 进一步将模型网关内容/扩展与 R8 纳入可配置开关）

- 背景：产品负责人 2026-10-24 确认待确认清单第 29–89 项（IDE、重建保护、只走模型网关、公网中继、模型目录同步、自定义镜像的权限 / 构建 / 仓库 / 扫描 / 验证 / 升级 / 回收等），并要求"尽量做成管理员开关，做出最大的插件化"。不同部署（SaaS 与私有化、单租户与多租户）对这些取舍的要求不同，固定一种做法会反复回到同一个问题。
- 决策：
  1. 已确认的做法作为默认值，现有部署升级后行为不变。
  2. 有合理另一种做法的条目改为开关，放在最窄的合适层级：平台设置（必要时作为下限）+ 租户策略 / 项目设置覆盖，与现有扫描策略"平台下限、租户只能更严"的模式一致；修改写审计，Admin Web 中英文可配。
  3. 安全红线（AGENTS.md §3.6：云元数据拦截、密钥只写不读、平台不保存会话正文等）不做开关。
  4. 只是实现细节、或已经可配置的条目按确认执行，不增加开关。
  5. 已存 JSON 设置的读取忽略未知键（#239、#241），新增开关不影响滚动升级中的旧版本。
- 分组：自定义镜像（第 41、42、50、52、57、64、65、76、77、78、88 项）；实例与运行时（第 29、30、31、46 项）；公网中继与模型同步（第 34 / 53、36、47、49、54 项）。各开关的层级、取值与默认值写在对应的运行时文档中。
- 放弃：逐条只按默认实现（需要不同取舍的部署只能改代码）；所有条目都做开关（实现细节做成开关只增加配置面与测试组合，没有实际选择价值）。

## D-082 模型网关插件目录：manifest 摘要构建期生成、启动校验，平台允许 + 租户启用，外部 connector 默认不启用（2026-10-24，默认基线有效；仅编译内建硬限制已由 D-129 修订为可配置开关）

- 背景：plan-model-gateway-plugins.md §6.1、§6.2、§8 要求插件只来自平台审核的目录，摘要不匹配时 fail closed，租户按需启用插件、停用后不再有新请求经过它；验收矩阵"插件安全"此前待做。插件都是编译进 Gateway 的 Go 代码（D-077），没有可下载的插件制品。
- 决策：
  - **目录在代码中，状态在数据库中。** manifest 由插件代码给出，兼容性记录（来源、锁定后端版本与镜像、已验证能力、已知情况）是 `modelgateway/catalog/compatibility/*.json`（嵌入二进制）；数据库只有平台登记表 `model_gateway_plugins`（固定 `mgp_` ID，平台允许 / 禁止，不属于租户、不启用 RLS）与租户启用表 `tenant_model_gateway_plugins`（FORCE RLS）。新增插件时同时改代码、兼容性记录与迁移（固定 ID）。
  - **摘要。** manifest（`sha256` 置空）+ 兼容性记录的规范 JSON 的 SHA-256 由 `internal/tools/mgdigest` 在 `make gen` 时写入 `catalog/digests_gen.go` 并提交（生成代码），控制面与 Gateway 启动时重算比对，不一致即拒绝启动；不做单个插件降级。没有引入签名：制品就是平台镜像，镜像本身的签名与来源由发布流程保证，插件签名留给将来可下载的扩展。
  - **默认值。** 租户没有设置时自有内核 `opengent` 启用、外部 connector 停用（需要租户管理员确认外部服务后启用）；迁移为已有连接的租户写入 `enabled`，保持升级前的行为。平台禁止优先于租户启用；停用不删除任何配置与历史。
  - **生效位置。** 插件可用性在 service 层每次请求查库（`ResolveModelRoute` 跳过成员并返回 `Skipped` 与原因，`ModelConnectionProbe` 视为停用，新建 / 修改连接时校验）；Gateway 只在没有其他候选时把请求记为 `denied` / `plugin_disabled`（新错误分类，迁移放宽 `llm_usage_events` 的 CHECK）。service 依赖 `modelgateway/catalog` 读取已校验的目录（目录是纯数据，不启动插件）。
- 理由：插件与平台同版本发布，目录放代码里不会与数据库漂移，摘要的作用是保证"发布评审过的 manifest 与兼容性记录"就是运行中的那份；启动即失败比运行时降级更容易被发布检查发现，而摘要不一致只可能是构建缺陷。外部服务需要运维方部署、涉及第三方许可与日志行为，默认不启用让租户管理员显式确认。
- 放弃：数据库保存 manifest（会与代码漂移，且需要同步任务）；单个插件摘要不一致时只停用该插件（掩盖构建缺陷，路由行为难以预期）；把插件停用实现为批量停用连接（会丢失管理员自己设置的连接状态，重新启用无法恢复）；为被跳过的成员写尝试记录（尝试只表示真正发往上游的调用）。
- 影响：`make gen` 多一步；改 manifest 或兼容性记录必须重新生成摘要。外部 connector 的新租户默认停用（后由 D-084 确认默认值并可配置）。Admin Web 外部连接对话框的静态兼容表 `connectorCompat.ts` 暂时保留，后续可改为读取目录接口。

## D-081 自定义镜像：结构化规范由平台渲染 Dockerfile、专用构建机上的一次性构建、内置仓库按租户鉴权（2026-10-23，有效）

- 背景：产品负责人 2026-10-23 决定提前实施 PRD §9.6 的自定义镜像，并同意按 2026-10-23 评审确认的推荐默认值推进。镜像作者能让成员实例以 root 运行自己的代码（apt 维护脚本、构建命令），构建会执行租户的任意命令，租户镜像需要按租户隔离拉取。方案见 `plan-custom-images.md`。
- 决策：
  - **规范形式**：不采用 PRD §9.6 的"附加 Dockerfile 片段"，改为结构化规范 v1（`apt`、`npm`、`pip`、`env`、`path_prepend`、`files`、`run`）。平台逐项校验（包名格式、保留环境变量、受保护路径与挂载点、setuid 模式、疑似密钥、数量与大小上限），确定性渲染 Dockerfile（`domain.RenderCustomImage`：files → 环境变量脚本 → apt → npm → pip → run → 平台封口 `USER root` + `ENTRYPOINT`）；`run` 以 exec 形式交给 `bash -eo pipefail -c`，不经 Dockerfile 指令与变量解释；`env` 与 `path_prepend` 写入 `/etc/profile.d/50-opengent-image.sh`（og-init 不把镜像 ENV 传给 Agent），平台包装脚本目录始终在 PATH 最前。修订不可变，以规范化 JSON 的 SHA-256 标识。
  - **权限**：租户管理员管理租户公用镜像；项目管理员可以创建项目自用镜像，修订默认需要租户管理员审批后才能发布（租户策略 `image_policy.require_project_approval`，租户管理员本人创建的修订直接为已批准）。
  - **构建**：超级管理员登记的专用构建机（Docker / K8s，不运行实例）上每次构建一组一次性容器 / Pod（prepare / build / scan / publish），不可信的 build 步骤不持有任何凭据、出站只经出站代理；多租户部署要求构建机支持 gVisor 或 Kata，单租户部署可把租户机器兼作构建机。只构建 amd64。总开关是部署配置 `image_build.enabled`（默认关闭，关闭时 `:build` 返回 503 `BUILD_SERVICE_UNAVAILABLE`），限额在 `platform_settings.image_build`。
  - **仓库**：默认平台内置仓库（CNCF Distribution），控制面签发按租户的 token；外部仓库只在单租户模式或超级管理员确认风险后开放。实例只按 digest 引用构建产物。
  - **其余默认值**：Runtime 被拉黑而重建失败时 24 小时后回退到推荐版本的标准镜像；在线自检对每个修订的首个构建执行一次；新增层中有修复版本的 CRITICAL 漏洞阻断、租户管理员可带原因豁免；v1 不支持构建期私有源凭据；配额每租户 10 个镜像、20 GiB、每月 600 构建分钟、同时 1 个构建。
- 理由：结构化规范覆盖"附加 Dockerfile 片段"的常见用途（装包、配置文件、下载工具），同时让平台能校验每一项、保证 FROM / USER / ENTRYPOINT / 受保护路径不被改写，界面可以给出逐项错误；一次性构建复用实例的网络隔离与出站规则，构建之间没有共享状态；按租户的仓库 token 是租户镜像隔离的唯一可靠边界。
- 放弃：开放受限的 Dockerfile 片段（指令白名单仍要解析 Dockerfile 语法、变量替换与 heredoc，难以证明不能绕过）；平台常驻共享 BuildKit（租户间共用守护进程与缓存，构建容器持有推送凭据，不能用 gVisor / Kata）；在租户自己的机器上构建（SSH / 沙箱目标无法构建，推送凭据要下发到租户机器）；项目管理员直接发布（信任等级应等同只能由租户管理员确认的 Agent 插件）。
- 影响：PRD §9.6 加注指向本决策（v1.30）。需要私有源令牌、改写基础组件或自定义入口的场景不支持；规范版本升级时旧修订仍按 v1 渲染。

## D-080 沙箱目标的公网中继：按端口透传 TCP、由 Gateway 向外连接、中继证书只有 URI 并固定指纹（2026-10-23，有效）

- 背景：E2B 固定拒绝沙箱访问私有地址段（D-062），实例必须能从公网访问注册服务、Tunnel Hub 与凭据代换端点。产品负责人 2026-10-23 确认：默认要求平台有公网入口；另做公网中继，作为平台不能对公网开放时的回退方案。方案见 `plan-e2b-public-relay.md`。
- 决策：
  - 中继（`server/cmd/relay`）只透传 TCP，按端口区分三个服务，不终止平台 TLS。三个服务共用 `tunnel.server_name`，无法按 SNI 分流。中继只读取 ClientHello 做过滤：SNI 必须等于 `server_name`，要求 TLS 1.3，注册与 Hub 端口要求 ALPN `h2`。
  - 由平台发起连接：连接器内置在 Gateway 中，向外连接中继（新增 `relay.v1.RelayService`：`Connect` 控制流 + 每条转发一个 `OpenData` 流，帧沿用 `tunnel.v1.DataFrame`，`net.Conn` 适配抽到 `internal/tunnel/stream` 共用）。中继只能请求三种上游的枚举。Hub 与代换端点经内存 listener 交给现有 TLS 服务，注册服务透传到控制面。
  - 认证：中继证书由平台 CA 签发，只有 URI SAN `opengent://relay/<名称>`（没有 DNS / IP SAN，只有 ServerAuth），连接器还固定它的 SPKI。中继只信任平台 CA 证书签发、名称为 `relay-connector` 的平台组件证书。首次签发在线下完成（中继生成 CSR，控制面签发），之后用同一把私钥在控制流上续期。
  - 执行目标的 `platform_entry`（`direct` / `relay`）决定实例环境变量与沙箱放行规则中使用的地址；只对之后新建的沙箱生效。实例侧不改代码。
- 理由：沙箱与平台之间的 TLS、固定的 CA 指纹与实例证书都保持端到端，中继看不到令牌、证书与明文，也冒充不了平台；平台不需要任何入站暴露；复用节点隧道已验证的回连模式与流适配，不引入新依赖；连接器放在 Gateway 中，CA 私钥不扩散，多副本时天然可用。
- 放弃：按 SNI 分流、只开一个端口（三个服务都要换服务名，Runtime 需要兼容处理）；平台侧独立部署连接器（要么把 CA 私钥挂进新的 Pod，要么新增签发流程）；frp / rathole 等现成反向代理（只有共享令牌认证，接不上平台 CA 与指纹固定，也没有 SNI 过滤和服务白名单）；中继终止 TLS 后再加密转发（中继会接触令牌与明文）。
- 影响：经中继接入的沙箱，全部流量（T3、出站、快照、模型请求）都经过中继主机，带宽按并发实例数规划；中继地址变更后，已创建的 E2B 沙箱要重建才能使用新地址。

## D-079 沙箱重建不丢数据：无法备份当前数据时只删计算资源、恢复到新卷，否则拒绝（扩展 D-068，2026-10-22，有效）

- 背景：产品负责人 2026-10-22 要求 OpenSandbox 沙箱 Failed 后的"删除重建"无论如何不能丢数据。D-068 已让新卷独立保留，但 Failed 沙箱做不出重建前快照时重建只能失败，没有可用的恢复路径；若改为从历史快照恢复到同名卷，快照之后的写入会被覆盖；旧版沙箱的卷仍会随沙箱删除。
- 决策：
  - 重建前快照未完成时由 `domain.DecideRebuildCapture` 决定：原状态不是 Failed 或目标不能保留卷时保持失败（`SNAPSHOT_FAILED`），不用历史快照替换仍可读取的实例；原为 Failed 且目标能保留卷（`sandbox.DataKeeper`，目前 OpenSandbox）时，有可用快照（显式或最近一份）则自动改为从它恢复，没有则以 `DATA_NOT_PROTECTED` 拒绝。
  - 从更早快照恢复时下发 `DeleteRequest.KeepData`：Provider 只删除计算资源，卷原样保留；做不到（旧版沙箱、E2B、节点协议）时返回 `DATA_NOT_PROTECTED` 且不做任何改动，控制器解除本次固定的恢复来源。删除成功后实例 `data_generation` 加 1，新沙箱挂载新名称的卷（`og-<ULID>-g<N>-*`）再恢复，旧卷留待人工找回。来源无备份的未完成恢复在后续重建中同样走这条路径。
  - 拒绝与回退都写实例警告（`rebuild_data_not_protected` / `rebuild_from_earlier_snapshot`）与日志；`skip_snapshot` 与无可用快照的同步拒绝带 `details.reason=data_not_protected`。
- 放弃：恢复到原卷名（覆盖快照之后的写入）；Failed 沙箱一律只能失败（成员无法自助恢复）；为保留卷依赖 OpenSandbox 尚不存在的独立卷接口。
- 影响：自动回退会让成员看到快照时点的数据，之后的写入需管理员从旧卷导出（ops-sandbox-target.md）；实例可能积累多组卷，最终清除仍报告 `DATA_CLEANUP_REQUIRED`，人工清理要核对全部卷组。回退是否应改为需成员显式确认，见待确认清单。

## D-078 模型网关可以在内存中解析与改写正文以做协议转换（扩展 D-076，2026-10-21，默认基线有效；正文不落盘/不回显硬限制已由 D-129 修订为可配置开关）

- 背景：Magpie POC（#180）发现，跨协议转换（例如 OpenAI Chat 客户端调用 Anthropic 模型）、各供应商的兼容改写、按上游错误分类重试与会话粘连都要读取整段消息。产品负责人 2026-10-21 确认：模型网关必须支持跨协议转换，否则失去意义；D-076 的读取范围需要相应扩展。
- 决策（只限模型网关路径 `/m/…`；`/p/` 代换路径仍不读正文）：
  1. **允许在内存中解析与改写请求 / 响应正文**，用途只限：跨协议转换（请求与流式响应在协议间编解码）、供应商兼容改写（thinking、工具 schema、推理内容等字段）、按上游错误类型选择重试或换账户（只在内存中分类上游错误正文，不保存、不回显）。
  2. **会话粘连**：可以对会话前缀计算哈希，用来把同一会话固定到同一账户；哈希只保存在进程内存中（带过期时间），不落盘、不进数据库、不进日志。
  3. **不变的红线**：正文与由正文派生的内容（除上面的哈希）不保存、不记录、不出现在日志、错误、审计与账本中；不做内容分析与基于内容的路由（Magpie 的意图路由、PII 识别继续剥离）。账本只写 D-076 白名单中的元数据。
  4. **实现约束**：解析与改写集中在 `server/internal/modelgateway` 的 `translate`（协议转换）与 `native`（兼容改写）包内；测试用带标记的夹具断言正文不会进入事件、日志与错误；会话粘连状态按租户隔离，只在内存中。
- 部分取代 D-076 中"其余内容不解析"的限制（只对模型网关路径）。D-076 的元数据白名单仍是账本与日志中允许出现的全部字段。
- 影响：AGENTS.md §3.6 同步修改；`plan-model-gateway-plugins.md` 中 `translate` 由"待定"改为阶段 1 范围。

## D-077 自有模型网关：Magpie fork 为内核，作为插件挂在 Gateway 的代换监听上；实例内不用虚拟 Key（2026-10-21，有效）

- 背景：M6 L（`plan-model-gateway-plugins.md`）。D-057 的凭据代换已经上线：实例内只有占位凭据，Runtime Agent 以实例证书经 mTLS 访问 Gateway 的代换端点（`/p/{供应商}/…`）。模型网关要在其上增加路由组、账户池、外部 connector 与 Token 用量。
- 决策（产品负责人 2026-10-21 确认）：
  1. **进程形态：** 不新建 `cmd/model-gateway`。模型网关逻辑放在 `server/internal/modelgateway`，编入 `cmd/gateway`，挂在现有代换监听上的新路径前缀 `/m/{协议}/…`；`/p/` 代换路径不变。
  2. **插件方式启用：** 模型网关是 Gateway 的可选插件，经部署配置开关（默认关闭）与插件 manifest（`og-model-gateway-plugin-v1`）注册；自有内核（Magpie fork）与三个外部 connector（CLIProxyAPI / New API / Sub2API）实现同一契约。插件未启用时 `/m/` 一律 404，行为与现在相同；租户按供应商配置选择"代换"或"经模型网关"。
  3. **调用方身份：** 实例内沿用实例证书 + 占位凭据，不签发虚拟 Key；虚拟 Key 只给实例之外的调用方（P1）。
  4. **代码归属：** 以 Magpie 固定提交为起点建 fork（`opengent7/magpie`），迁入协议解析、供应商适配、路由与 usage 提取，剥离本机抓包、归档、局域网与本地账本；不把 fork 源码整体提交进本仓库，迁入的部分按包对照表进入 `server/internal/modelgateway`。
- 理由：复用已经验证的 mTLS 身份与出站路径，部署组件不增加；插件开关让不需要模型网关的私有化部署保持现状；实例证书已经逐请求校验，实例内再发虚拟 Key 只增加一类需要轮换的凭据。
- 影响：阶段 0 的请求级账本（PR 2）对 `/p/` 与 `/m/` 都适用；外部 connector 的进程由各自项目部署，Gateway 只按插件契约调用。

## D-076 模型网关只在内存中读取固定白名单的协议元数据（2026-10-21，默认基线有效；正文与白名单硬限制已由 D-129 修订为可配置开关）

- 背景：按模型路由与统计 Token 用量需要读取请求与响应中的少量字段；D-057 第 5 条与 AGENTS.md §3.6 规定代换端点"不解析"正文。
- 决策（产品负责人 2026-10-21 确认）：**只限模型网关路径（`/m/…`）**，在内存中读取固定白名单：请求的 `model`、`stream`；响应（含流式事件）的 `id`、`model`、`usage` 中的各 Token 计数、`stop_reason` / `finish_reason`。只用于路由与用量统计，写入账本的只有这些值；其余请求与响应内容仍只流式转发，不记录、不保存、不做内容分析。`/p/` 代换路径仍不读正文。
- 部分取代 D-057 第 5 条的"不解析"（只对模型网关路径）。白名单的增减需要追加决策。
- 影响：AGENTS.md §3.6 同步修改；代码中元数据提取集中在一个包内并有测试断言其他字段不会进入事件、日志与错误。

## D-075 企业微信取不到邮箱时，改走企业微信内的 snsapi_privateinfo 授权，不放开无邮箱账号（2026-10-20，有效）

- 背景：2022 年 6 月之后新建的企业微信自建应用，"读取成员"接口不再返回邮箱；扫码登录（`login_type=CorpApp`）的回调也不带 `user_ticket`，这类企业的成员登录失败（M5 T5）。
- 备选：允许不带邮箱的账号。它会改变账号模型（邮箱是首次绑定验证、域名自动加入、通知与邀请的锚点），影响面大。
- 决策（产品负责人 2026-10-20 确认）：扫码登录取不到邮箱时，引导成员改用企业微信内打开的网页授权（`open.weixin.qq.com/connect/oauth2/authorize`，`scope=snsapi_privateinfo`）。回调带 `user_ticket`，经 `auth/getuserdetail` 读取成员同意授权的邮箱。在企业微信客户端内打开登录页时直接走这条授权。账号模型不变，仍要求邮箱。
- 影响：企业管理员需要在应用中配置"可信域名"与成员敏感信息授权；两种方式都取不到邮箱时仍登录失败，提示联系管理员。

## D-074 更多 Agent：只上架经审核、能用 API Key 或模型网关的 ACP Agent（2026-10-20，已部分修订，见 D-129 / D-131）

- 背景：M6"更多 Agent 适配器"。上游 T3 的 ACP 注册表可安装 Gemini CLI、Qwen Code 等，平台模式目前关闭注册表。多数 ACP Agent 默认个人账号登录，与"平台模式禁止个人订阅登录"（PRD §6.5、R8）冲突。
- 决策（产品负责人 2026-10-20 确认）：按 `plan-m6-p2.md` 第八节实施。Agent 目录增加 `kind=acp` 条目，由超级管理员从注册表中挑选并固定版本；租户管理员启用后实例启动时安装；平台模式下 T3 只显示已启用的条目。只上架能用 API Key 或模型网关的 Agent，Key 走凭据代换，个人登录由包装脚本拦截。
- 影响：不开放任意注册表安装；每个上架的 Agent 需要一次真实回合验收。
- 修订（2026-10-20，按 `plan-m6-p2.md` 第八节的建议默认）：ACP 条目由迁移预置（每个条目都需要适配器、包装脚本与订阅凭据检测），超级管理员"从注册表挑选"落在版本上，即为预置条目登记固定制品（npm 规格与 integrity，或 binary 与 sha256）。

## D-073 MCP 端点认证：平台签发 MCP 连接断言，t3code 兑换为 mcp-client 会话（2026-10-20，有效）

- 背景：M6 M（PRD §7.2、C16、R11）。T3 的 `/mcp` 使用浏览器 OAuth 授权，经 Gateway 时被平台 Cookie 规则（D-038）挡住。
- 备选：方案 B 对 `/oauth/mcp/*` 放宽 Cookie 限制，改动小，但削弱 D-038 的防线。
- 决策（产品负责人 2026-10-20 确认，方案 A）：控制面签发 `aud` 为实例、`purpose=mcp` 的连接断言（R9 同一把签名密钥）；t3code 只在平台模式启用一条兑换路径，把断言换成 T3 的 `mcp-client` 会话（默认 30 天，可吊销），不经过浏览器授权。Gateway 只在租户策略 `allow_mcp_endpoint` 开启时放行 `/mcp`，只允许实例所有者，在该路径上接受个人 API Token，并一律拒绝 `/oauth/mcp/*`。
- 影响：服务端、t3code、客户端界面各一个 PR；受控访问与分享的持有人不能使用 MCP 端点。

## D-072 平台资源池：保留系统租户承载资源池机器，跨租户容量经受限函数汇总（2026-10-20，有效）

- 背景：M6 R（PRD §6.8.7、§8.6.2）。资源池机器由超级管理员接入、多个租户共享。目标、节点、注册令牌、隧道与 Node Agent 都是租户表，且都开启了 RLS。
- 决策：
  - 资源池机器记在迁移创建的保留租户 `tnt_0000000000000000000000000p`（slug `platform-pool`，`tenants.system=true`）名下，全部机制原样复用，不新建一套表。系统租户不能有成员与项目，HTTP 层只为它开放机器与节点接口。
  - 新表 `target_pool_grants` 记录分配给租户或套餐。使用者租户对资源池的目标与节点只读，经额外的 `FOR SELECT` 策略放行；写入仍只在资源池租户或平台作用域。
  - 调度需要资源池节点上全部租户的已分配资源，而使用者租户的 RLS 看不到其他租户的实例。为此增加 plpgsql 函数 `app_pool_node_allocated`：在函数内临时打开平台作用域，只返回资源池节点的汇总数字，然后恢复。没有采用 `SECURITY DEFINER`，因为表开启了 `FORCE ROW LEVEL SECURITY`，所有者同样受限；托管 PostgreSQL 上也不能依赖 `BYPASSRLS`。
  - 并发调度按资源池目标加事务级咨询锁，与租户内的串行化锁叠加。
- 影响：
  - 这个函数是 RLS 的一个受控例外，只能用于汇总数字。新增类似函数需要追加决策。
  - 节点侧的上报（状态、对账、恢复）对资源池节点按实例所属租户逐个处理。
  - 用量的"资源池"维度、Admin Web 页面与真实主机上的 gVisor 验收由后续 PR 完成。

## D-071 受信签发方：连接断言作为 T3 的引导凭据，按 Runtime 能力启用（2026-10-20，有效）

- 背景：M5 R9。PRD §7.3 要求 Runtime 接受平台签发的短期令牌，经 Token Exchange 直接换取 T3 会话，省掉经隧道请求 og-init 签发配对凭据这一步。
- 决策：
  - 控制面签发 EdDSA 连接断言（`typ` 为 `opengent-connect+jwt`）：`aud` 是实例 ID，有效期 2 分钟，带 `jti`、`scope`（成员 12 项或受控访问的只读范围）与可选 `label`。
  - T3 把断言当作引导凭据：`/oauth/token` 与浏览器会话照常兑换，客户端不需要改动。`jti` 记为一次性标记，范围不能超出标准客户端权限。
  - 签名密钥由 `auth.signing_key` 经 HKDF 派生，与 Access Token 的密钥分开，多副本自然一致，不新增配置与存储。
  - 公钥、签发方与 audience 随实例启动配置以环境变量下发。只有声明了 `features: [trusted_issuer]` 的 Runtime 版本才启用；其他版本仍由 og-init 签发配对凭据。
- 影响：
  - 轮换 `auth.signing_key` 后，已运行的实例要重启才能拿到新公钥，重启前 `:connect` 会兑换失败。
  - development 模式未配置 `signing_key` 时，每次重启控制面都会出现同样的情况。
  - 按标签吊销受控访问会话仍经 og-init 执行。

## D-070 Runtime 验证先采用平台运行的环境自检（2026-10-19，部分修订，见 D-144）

- 背景：M5 V3 按本次实施范围采用 PRD §9.4 门禁 B 的缩减版；Agent CLI 随 Runtime 镜像交付。
- 决策：超级管理员配置验证项目与成员，平台用候选 Runtime 创建正常受配额约束的实例，经 og-init 以 agent 用户运行固定自检，保存报告并发起实例清理。设为默认与创建发布计划要求最新报告通过；紧急绕过必须给出原因并审计。
- 影响：验证结果覆盖镜像中的 T3 / Agent 版本命令、家目录可写性和 T3 进程状态，不代表完整 T3 RPC、模型回合、权限确认或线程恢复验收。完整门禁 B 后续扩展，不与本轮环境自检混为一项。清理遵循 D-068：OpenSandbox 缺少独立卷清理接口时返回 `DATA_CLEANUP_REQUIRED`，保留数据、资源记录与配额，待人工清理并确认；不能保证自动清除完成，也不能以验证报告完成代替数据清除确认。

## D-069 E2 采用家用测试机结果，保留模式 B 隧道组件自愈（2026-10-19，有效）

- 背景：待确认清单第 8 项请求认可家用测试机的 E2 结果，第 10 项说明模式 B 的隧道组件缩容后会被平台自动恢复。产品负责人已明确认可这两项。
- 决策：
  - 第 8 项：认可以家用测试机的现有结果作为 M2 E2 验收。实际环境为 8C16G / Debian 12 / 单节点 K3s 1.36.1 + gVisor；证据沿用 `docs/archive/plan-m2-k8s-reliability.md` 的 E2 进度记录与原清单引用的 PR #96。保持原记录的环境划分：平台验收在家用 K3s，真实 T3 重建恢复用例中的 K8s 验证记录为 OrbStack gVisor、Docker 验证为家用测试机；不把 8C16G 结果改写为实测 4C8G。
  - 第 10 项：保留模式 B 的自动修复行为。凭据健康且平台持续调和时，隧道组件被手动缩容为 0 后，由后续约 30 秒的调和周期恢复。认可原清单采用模式 A 的断开恢复结果及网络中断场景说明作为本次验收说明；模式 B 的缩容记录体现自愈，不另记为持续网络中断测试已执行。
- 范围：本确认针对既有 E2 验收与自愈行为，不替代第 12 项关于实际检查点回滚 / CLI resume 的待确认事项，也不将 D-068 后续数据保护改动追认为已通过历史 E2。归档计划保持只读。

## D-068 故障恢复保留数据卷，恢复来源跨操作持续保护（2026-10-19，部分修订，见 D-144）

- 背景：OpenSandbox 的 `deleteOnSandboxTermination=true` 使 Failed 沙箱替换时连带删除家目录与 Workspace；重建前快照也会先启动该沙箱，因此“先快照”本身不能保证安全。恢复失败后再次重建还可能把部分恢复卷做成新快照，原恢复操作结束后来源又可能被删除或 GC。产品明确要求：任意次数的失败、重试和重建都不得损坏已持久化的数据，最终必须能够正常恢复。
- 决策：
  - OpenSandbox 新建数据卷使用 `deleteOnSandboxTermination=false`，沙箱带 `opengent.storage=retained-v1` 标记。普通启动与快照准备只能复用现有卷；只有首次创建、或已有可用且受保护快照的恢复阶段才允许创建缺失卷。Failed 自动替换仅允许已标记的沙箱，并等待旧计算资源终止后挂载原卷；旧版或不明确的卷保留策略禁止自动替换。
  - 原数据可读取时不允许跳过重建前快照，选择历史快照也先保全当前数据；只有继续受保护恢复或原资源不可达时才允许跳过，不可达原资源保持不动。生命周期控制器在删除旧资源前持久化 `instance_recoveries`，固定恢复来源及重建前备份。失败或服务重启不解除保护；后续重建沿用原来源，禁止对部分恢复卷重新快照、换来源或通过普通启动绕过恢复。手动删除及自动 GC 都尊重保护，数据恢复成功才解除。
  - 恢复先在各卷内暂存，完整验证归档及传输结束后才替换文件树；校验失败不覆盖原文件。跨卷替换中断后沿用受保护来源重试，不能运行部分结果。暂存需要额外空间；旧 Runtime 未声明安全恢复能力时拒绝执行，旧作业缺少安全完成标记时不能解除来源保护。
  - 区分快照保护下的重建删除与最终数据清除。OpenSandbox 1.1.1 没有独立卷删除 API，当前最终清除报告 `DATA_CLEANUP_REQUIRED`，保留记录与配额；归档也不能在持久数据未清除时假报完成。旧版卷需安全迁移，后端卷清理与确认流程尚未自动实现。
- 放弃：接受失败重建的数据丢失；为避免遗留卷而继续随沙箱删除数据；只依赖短生命周期 Operation 阻止来源删除；把空卷或部分恢复结果当作完整备份。
- 影响：升级须先暂停旧版本生命周期与快照清理工作进程，执行恢复来源迁移，再启动新版本；已有恢复来源缺失时保持阻断，不能自动推断成功。OpenSandbox 的历史一致性测试通过不代表本次保留卷与连续故障恢复已在真机验收。硬件永久损坏下最近写入的保障仍需底层存储冗余与独立备份，周期快照不提供零恢复点损失承诺。

## D-067 受控访问：只读配对凭据带授权标签，到期由 Gateway 保证（2026-10-19，有效）

- 背景：M5 B1。PRD §7.3 要求受控访问"签发仅含 orchestration:read（可选 filesystem:read）的限时 T3 会话，到期自动吊销"。T3 会话的有效期在实例内由 T3 决定，og-init 原来只能吊销全部会话，那样会把所有者一起踢下线。
- 决策：
  - og-init 的 `issue_pairing` 接受受控访问的范围（只能取 `orchestration:read`、`filesystem:read`）与标签 `opengent-break-glass-<授权 ID>`。T3 把配对凭据的标签带到会话的 `client.label`，`revoke_sessions` 因此可以按标签只吊销这一类会话。
  - "到期即失效"由 Gateway 保证：授权生效期间才放行申请人，已建立的连接定期重验；实例内的吊销是尽力而为的补充，由每分钟一次的回收任务重试。
  - 控制面核对 Runtime Agent 返回的范围：旧版 Runtime 忽略只读请求、签发了成员范围时，不把凭据交给申请人。
- 备选：
  - 只靠 Gateway，不吊销实例内的会话：会话在实例内仍然有效，Gateway 被绕过时（例如节点被攻破）没有第二道防线；
  - 每次结束都吊销全部会话：会打断所有者。
- 影响：
  - 实例需要升级到带本改动的 Runtime 才能使用受控访问（旧版 Runtime 上 `:connect` 返回 `INSTANCE_UNAVAILABLE`）；
  - 旧版 Runtime Agent 收到带标签的吊销请求时会吊销全部会话，影响限于升级窗口期。

## D-066 服务账号以 kind=service_account 的用户记录表达（2026-10-19，有效）

- 背景：M5 A2。服务账号需要租户角色、项目范围、RLS 作用域、审计主体与实例操作的授权，这些全部以 `user_id` 为键（成员关系、项目成员、`app.user_id`、操作与审计的 `actor_id`）。
- 决策：每个服务账号对应一条 `users` 记录（`kind='service_account'`，ID 与服务账号相同、前缀 `sa_`，没有密码，邮箱为保留域名 `.invalid`），以成员关系（`tenant_admin` 或 `member`）与项目成员关系表达角色与项目范围；API Key 存在 `api_tokens`（前缀 `ogsa_`）。这样授权、RLS 与外键不需要新的主体类型。成员列表、项目成员列表、平台用户列表、"至少一个租户管理员"计数与通知收件人都排除服务账号，成员与项目成员管理接口不能修改它们，实例不能归属服务账号。
- 备选：在授权、RLS 与审计中引入独立的主体类型。改动面覆盖几乎所有服务，收益只是语义更纯粹，放弃。
- 影响：新增按用户的查询时，要考虑是否排除 `kind='service_account'`（或 `sa_` 前缀）。

## D-065 SSH 目标：systemd 单元 + Runtime 镜像 rootfs + 每实例 UID 与端口（2026-10-19，有效）

- 背景：M4 S 线。PRD §8.5.3 要求每个实例是独立的 Linux 用户与 systemd 单元；`plan-execution-runtime.md` 第 5 节原设想 Runtime 以 tarball 下发、Runtime Agent 的职责由 Node Agent 代为承担。实际的 Runtime 依赖完整的用户态（Node.js、T3、Agent CLI、无头 Chrome 依赖库、git 等），og-init / Runtime Agent 已经是所有目标共用的组件。
- 决策：Node Agent 用 go-containerregistry 拉取同一个 Runtime 镜像并展平为共用的只读 rootfs；每个实例是一个 `RootDirectory=` 指向该 rootfs 的 systemd 单元，家目录与工作区经 `BindPaths=` 挂入，单元内照常运行 og-init 与 Runtime Agent；og-init 的 agent / og-runtime UID（与 T3 端口）改为可配置，Node Agent 为每个实例分配独立的主机 UID 与只有回环接口的网络命名空间；出站入口（DNS、透明 80 / 443、CONNECT）由 Node Agent 在该命名空间中创建、在主机命名空间中按规则转发，不需要 nftables（实现时由"每实例回环端口 + nftables 按 UID 重定向"调整而来：共享主机网络时实例能连到其他实例在回环上的 T3）。新增直接依赖 go-containerregistry（已是间接依赖）。
- 理由：与 Docker / K8s 目标完全相同的 Runtime 与管理链路（快照、凭据代换、Skill 同步都不用重写），主机依赖最少（systemd 与 nftables）；不导出 tarball 就不需要第二条发布线。
- 放弃：tarball 安装到 `/opt/opengent/runtime/{version}`（需要主机自带全部依赖，且与镜像版本对不齐）；由 Node Agent 代替 Runtime Agent（要在 Node Agent 中重写配置下发、快照与凭据代换）；所有实例共用 UID 10001（同 UID 的进程之间可以互相访问）。
- 影响：隔离仍是 L1（共用内核，无容器边界，但每个实例有自己的 UID、挂载与网络命名空间），Admin Web 标注"可信主机"。

## D-064 长期未用回收：提醒保证、失败回退与归档不计实例数（2026-10-19，有效）

- 背景：M4 R1、R2。PRD §5.3.4 给出 `reclaim_after`（自 `last_active_at` 起算）、`reclaim_notice`（提前 7 天、1 天）、`snapshot_on_reclaim`、`archive_retention`，状态图只有 `Reclaiming → Archived`。实际运行中会出现：实例停止时已经超过回收天数（例如成员离职后由管理员停止）、策略刚被缩短、快照失败、策略关闭快照。
- 决策：
  - 计时起点是最近一次访问，没有访问时为创建时间。到期前每个提醒点各提醒一次；同时越过多个提醒点时只发最近的一次；最后一次（天数最小的）提醒发出后至少经过该天数才回收，所以提醒晚发时回收相应推迟。实例再次活跃后已发提醒作废。
  - 状态图增加 `Reclaiming → Purged`（`snapshot_on_reclaim=false`：没有快照就没有可恢复的归档）与 `Reclaiming → Hibernated / Stopped`（快照失败：不删除任何数据，回到原状态，操作失败）、`Reclaiming → Failed`（删除阶段失败）。
  - 策略要求快照但平台没有配置对象存储时不回收。
  - 归档实例不计入实例数配额（资源已释放，快照大小计入存储配额）；恢复时按新建校验。
- 理由：所有者必须在数据被回收前收到提醒；失败时宁可不回收也不丢数据。
- 影响：回收时间可能晚于 `last_active_at + reclaim_after`；实例详情显示的预计回收时间按到期时间计算。

## D-063 沙箱目标的出站网络层限制可以交给集群执行（`egress_policy=cluster`，2026-10-19，有效）

- 背景：M2 U6。OpenSandbox 的 Kubernetes 后端用 gVisor 运行时时，它的出站 sidecar 需要的 iptables nat 表不可用，服务端拒绝带网络策略的创建请求。原设计要求沙箱平台在网络层只放行平台地址（D-061：执行规则的一方在实例之外，实例内只做引流）。
- 决策：沙箱目标增加 `egress_policy`：`sandbox`（默认，平台下发网络策略）或 `cluster`（只用于自托管的 OpenSandbox：平台不下发，由管理员在集群中用 NetworkPolicy 把沙箱的出站限制为平台地址）。两种方式下实例的出站规则都由 Gateway 执行；Runtime Agent 给 Agent 进程设置指向 CONNECT 入口的代理变量。
- 理由：gVisor 是 K8s 上隔离沙箱的主要选项；集群的 NetworkPolicy 同样在实例之外执行，安全性与平台下发的网络策略相当，且只有自托管的租户管理员能选择。不自动降级（遇到 400 后去掉网络策略重试）：那会让出站限制在管理员不知情时消失。
- 影响：选择 `cluster` 时网络层的限制依赖管理员的配置，平台无法校验；接入文档给出 NetworkPolicy 示例（按 `opengent.instance` 标签选择 Pod，DNAT 之后的地址也要放行）。

## D-062 E2B 协议驱动：按 E2B 官方行为实现、方言在驱动内识别，Runtime 镜像自带 CubeSandbox 的 envd（2026-10-19，已废弃，见 D-128）

- 背景：M2 U7。E2B 协议的平台（E2B 云 / Embed、CubeSandbox）在模板构建接口、沙箱流量路由与 envd 注入上有差异；模板的启动命令在构建期执行并随快照保存，看不到创建时的变量，og-init 只能在沙箱创建后经沙箱内的 envd 以 root 启动。E2B 构建模板时注入自己的 envd，CubeSandbox 的公开接口不注入（只有它的命令行工具能注入）。
- 决策：一个 `e2b` 驱动，按 E2B 官方行为实现；方言按平台的应答自动识别（`/v3/templates` 不存在时改用 CubeSandbox 的 `POST /templates`，沙箱流量入口拒绝请求头路由时改按 Host 路由），不增加目标配置项。Runtime 镜像自带 CubeSandbox 的 envd（`ghcr.io/tencentcloud/cubesandbox-base` 中的 `/usr/bin/envd`，Apache-2.0，按 digest 固定），E2B 上被 E2B 的 envd 覆盖。
- 理由：方言只有两处、都能从应答判断，增加配置项会让租户管理员需要了解实现差异；为 CubeSandbox 单独发布镜像要多维护一条发布线，而 envd 只有约 10 MB 且不在其他目标上运行。
- 影响：E2B 固定拒绝沙箱访问私有地址段（放行规则不能覆盖），平台地址必须是公网地址；CubeSandbox 的私有地址段可被显式放行。两者都在 Ubuntu 24.04 虚拟机（嵌套 KVM）上通过 Provider 一致性测试。CubeSandbox 的 envd 版本随基础镜像 digest 升级。

## D-061 实例主动隧道的出站：实例内只做引流，规则在持有隧道的 Gateway 上执行（2026-10-18，有效）

- 背景：M2 U4。沙箱目标上的实例只能访问 Gateway（plan 第六节事项 7：`egress=tunnel`），出站要经实例隧道交给平台侧代理，规则、审批与拦截记录与节点型目标一致。实例内的进程不可信，执行规则的一方必须在实例之外。
- 决策：
  - 隧道协议增加 `TunnelService.Egress`（数据帧双向流，与 `OpenData` 相同的帧语义），只接受实例证书，方向是实例到平台；流的元数据给出方式：`connect`（HTTP CONNECT，流内是客户端的原始请求）或 `transparent:<端口>`（按 SNI / Host 判定，端口是实例连接的目标端口）。
  - 执行：持有该实例隧道会话的 Gateway 在进程内运行 `internal/egress.Proxy`，客户端身份来自证书而不是来源地址；放行后由 Gateway 自己解析域名并连接目标。规则判定、私有地址与云元数据拒绝、SNI / Host 校验与节点型目标完全相同（同一段代码）。
  - 规则：控制面的出站同步（规则变更时与每 30 秒）为每个运行中的实例隧道实例生成只含本实例的 `EgressPolicy`，经 `SendControl` 发到持有会话的副本；Hub 截下实例会话的出站策略交给 Gateway 的出站执行，不转发给实例。会话建立时立即触发一次同步；收到策略之前拒绝一切出站。
  - 拦截记录：Gateway 合并后直接写入 `egress_blocks`（只接受隧道会话对应实例的记录）。
  - 实例内（Runtime Agent，`OPENGENT_INSTANCE_TUNNEL=1`）：回环上的 DNS（`127.0.0.53:53`）对所有 A 查询应答 `127.0.0.2`、AAAA 返回空结果；`127.0.0.2` 上按目标端口（默认 80、443）透明转发，`127.0.0.1:3128` 提供 CONNECT；连接一律经隧道交给平台，实例内不判定规则。沙箱驱动负责把实例的 DNS 设为 `127.0.0.53` 并只放行 Gateway。
- 理由：规则执行只有一份代码且在实例之外；Gateway 已持有实例会话与证书身份，不需要再为每个沙箱实例分配可识别的来源地址；多副本下策略与流天然落在同一副本。
- 放弃：实例内 DNS 按规则应答（需要把规则下发进实例，且被拒绝的查询无法在平台侧记录；不存在的域名现在也会解析，但连接时被拒并记录）；平台侧单独部署 opengent-egress 并经 PROXY 协议传递实例身份（多一个组件与一跳，身份要靠额外的头部信任链）；只提供 CONNECT（大部分 Agent 工具不读代理环境变量）。

## D-060 K8s 模式 B：控制面调和，集群内隧道组件复用 Operator 的隧道模式（2026-10-18，有效）

- 背景：M2 B2。PRD §8.3.1 要求模式 B 的调和逻辑运行在平台控制面，集群内只有平台部署的隧道组件与出站代理；plan 中写的是"控制面运行 provider/k8s 调和，作为 API 型 Provider"。
- 决策：
  - 调和：控制面为每个凭据校验通过的模式 B 集群运行一个 controller-runtime manager，使用与 Operator 相同的 `Reconciler`，以平台账号直连 API Server；在集群的 `opengent-system` 中以 Lease `opengent-platform-reconciler` 选主，多个控制面副本只有一个调和同一个集群。
  - 隧道组件：就是 Operator 二进制以 `OPENGENT_OPERATOR_TUNNEL_ONLY=1` 运行（不注册 Reconciler）：注册为集群节点、心跳与集群信息、接收 Ensure / Stop / Delete 写入 AgentInstance 并等待调和结果后回报、连到实例 Pod、维护出站策略与拦截记录。生命周期控制器、调度与节点模型在两种模式下完全相同，不新增 API 型 Provider。
  - 部署：控制面每 30 秒以平台账号 apply 隧道 Deployment 与出站代理 DaemonSet / Service（镜像与平台同版本，随平台升级）；隧道组件未注册时签发注册令牌写入 Secret（签发时间记在注解中，30 分钟未注册则重新签发）。
  - 权限：平台不能创建 RBAC，组件的 ServiceAccount（`opengent-tunnel`、`opengent-egress`）与权限、AgentInstance CRD 都在管理员执行的 RBAC 清单中；平台账号只有调和与在 `opengent-system` 部署组件所需的权限。
- 理由：调和确实在控制面（满足 PRD 的模式对比），两种模式的调和、隧道与出站代码完全共用，避免 API 型 Provider 另写一套"等待结果、回报、对账"（plan 风险表中的"调和逻辑分叉"）。
- 放弃：控制面直接 apply 工作负载、不经 CRD（要另写状态跟踪与级联删除）；平台经 API 自动安装完整 Operator（调和会运行在集群内，不符合 PRD 的模式 B）；隧道组件只用 DNS 访问 Pod、不读 API（无法回报对账与集群信息）。

## D-059 凭据代换端点：Gateway 持有主密钥、每次请求查库不缓存 Key、认证头按供应商决定（2026-10-18，有效）

- 背景：M2 V2 实现 D-057 的平台侧。需要决定真实 Key 从哪里来、如何保证"变更与停止立即失效"，以及写哪个认证头。
- 决策：
  - Gateway 配置与控制面相同的 `secrets.master_key`，自己解密供应商 Key。Gateway 已以应用角色直连数据库（读得到密文），再经控制面的内部接口取明文只会多一跳与一个新的内部接口，没有缩小信任边界。
  - 每次请求都查库校验（证书序列号是否当前、实例状态、供应商与密钥的项目范围），Key 在本次请求中解密、不缓存。模型请求频率低，单行查询与 AES-GCM 解密的开销可忽略；这样不需要事件失效机制，就能做到解绑、轮换与停止立即生效（D-057 允许的 5 分钟缓存不使用）。
  - 认证头按供应商决定而不按实例发来的头：代换后 Agent 看到的总是自定义地址（本地端点），Claude Code 对自定义地址只发 Bearer，而 Anthropic 官方 API 要求 `x-api-key`。与直接注入时的行为对齐：Anthropic 官方地址用 `x-api-key`，其余用 Bearer。
  - 节点型实例的证书续期放在同一端点（`POST /v1/certificate`），不另开接口；证书被取代后旧证书在代换端点立即失效，客户端按证书切换连接池。
- 放弃：Gateway 经控制面内部接口取 Key（多一跳且没有安全收益）；按实例发来的认证头决定写法（Claude Code 会把 Anthropic 官方地址的请求写成 Bearer）；事件驱动的 Key 缓存（实现复杂，收益很小）。

## D-058 快照格式 v2：在打包流上按内容切块、按实例去重、pack 文件直传（2026-10-17，有效；部分取代 D-055 的加密与分段格式；补充，见 D-144）

- 背景：S3 落地的格式 v1（D-055）每次把 `/home/agent` 与 `/workspace` 整体打包、加密、分段上传，每份快照一个随机数据密钥。Workspace 变大后，手动快照、重建前快照与沙箱目标上频繁的快照都会越来越慢，存储随快照份数线性增长。产品负责人 2026-10-17 确认把切块格式写入 M2。
- 决策：
  1. **切块**：og-init 以 agent 身份产生的 tar 流不变（条目按路径排序，结果确定）；Runtime Agent 在明文流上做 FastCDC 内容切块（最小 512 KiB、平均 2 MiB、最大 8 MiB），自行实现，不引入依赖。
  2. **密钥**：改为**每个实例一个快照密钥**（随机 256 位，由控制面以租户主密钥信封封装，存于实例记录；首次 v2 快照时生成），由 HKDF 派生块 ID 密钥与加密密钥。块 ID = HMAC-SHA256(块 ID 密钥, 明文块)，存储方无法用明文哈希确认内容；每块先 zstd 压缩、再 AES-256-GCM 加密（随机 96 位 nonce，附加数据为块 ID），解密后再校验块 ID。
  3. **pack 文件**：加密块追加写入约 64 MiB 的 pack 文件，对象键 `tenants/{tenant}/instances/{instance}/packs/{pack}`，pack 名由控制面预先分配并签发单对象预签名 PUT，与 v1 的分段直传方式相同，实例不需要回连控制面。
  4. **索引**：每份快照一个加密索引（`…/snapshots/{snapshot}/index`），按 tar 流顺序列出全部块（块 ID、pack、偏移、长度、明文长度）。索引是完整的，快照之间没有链式依赖，任意删除一份都不影响其他快照。
  5. **增量**：控制面为同一实例最近一份成功的 v2 快照的索引签发预签名 GET；Runtime Agent 解密后只上传索引中没有的块。不做跨实例去重（各实例密钥不同，也避免跨成员的内容推断）。
  6. **回收**：Runtime Agent 在完成结果中只回报本快照引用的 pack 名与新 pack 的大小（不含块 ID）；控制面记录快照与 pack 的引用关系，删除快照时删除不再被引用的 pack。部分仍被引用的 pack 保留到所有引用都删除；重写 pack 回收空间（repack）为 P1。同一实例同时只有一个变更类操作，回收与快照不会并发。
  7. **配额**：存储配额按实例去重后的 pack 总字节计算；快照详情同时展示本次新增字节与引用总量。
  8. **兼容**：`snapshots` 增加 `format_version`；v1 快照照常可恢复，删除时清理其分段；v1 快照不参与去重，实例的第一份 v2 快照为全量。恢复时控制面为索引引用的全部 pack 签发预签名 GET，Runtime Agent 按索引顺序以 Range 读取。
- 理由：内容切块让未改动的文件与大文件中未改动的部分不再重复上传，快照耗时与存储随"变化量"而不是"总量"增长；保留 tar 流与安全解包，只替换加密与分段层，改动集中在 Runtime Agent；pack 预分配沿用 v1 的预签名直传，不需要 S3 分片上传，也不让实例回连控制面；控制面与对象存储方只看到 pack 名与大小（能推断每次的变化量，不能推断内容），仍符合 D-017。
- 放弃：继续每次全量（存储与耗时线性增长）；每块一个对象（对象数量过多，且对象名事先未知，不能预签名）；复用 restic / kopia 的仓库格式（密钥模型与对象布局要与 D-017、预签名直传一致，适配成本高于自行实现）；以明文 SHA-256 作为块 ID（存储方可以确认已知文件是否存在）；跨实例去重。

## D-057 模型供应商凭据默认代换：实例内只有占位凭据，真实 Key 只在 Gateway 内存中使用（2026-10-17，有效）

- 背景：PRD §6.5 的模型供应商 API Key 由 Runtime Agent 解密后写入实例 tmpfs，成员和被提示词注入的 Agent 进程都能读到；原计划由 P2 的 LLM 代理解决（`plan-model-gateway-plugins.md` 的虚拟 Key 方案仍是草稿）。D-046 又规定不能做用户隔离的沙箱目标禁止注入租户 / 项目级密钥，这些目标上实际无法使用模型。参考"沙箱里只放占位凭据、出口代理实时代换"的做法，产品负责人 2026-10-17 确认把最小版提前到 M2（P0）。
- 决策：
  1. **最小版只覆盖模型 API**（Anthropic 与 OpenAI 兼容接口，含经兼容接口接入的 Gemini、DeepSeek、通义等）。Git 凭据、通用环境变量仍按原方式注入；Git 凭据经 credential helper 临时获取为后续项（P1）。Cursor CLI 只能连接 Cursor 自己的服务、不支持替换地址，继续直接注入并在界面标注。
  2. **实例内**：Runtime Agent（`og-runtime` 用户）在 `127.0.0.1` 提供明文 HTTP 端点 `/p/{provider}/…`；适配器把 Agent 的 Base URL 指向该端点，Key 写为占位值 `og-ph-…`（每次实例启动随机生成，只在本实例回环地址有效，泄露出去没有用处）。Runtime Agent 校验占位值后，以实例证书（U3 的实例证书机制，所有目标都签发）经 mTLS 把请求转给 Gateway 的凭据代换端点；支持 SSE 流式响应与 WebSocket 升级。
  3. **平台侧**：Gateway 的凭据代换端点按证书中的实例 ID 与路径中的供应商找到该实例绑定的供应商配置，确认实例处于运行状态且供应商仍绑定，剥离占位凭据，写入真实认证头（`x-api-key` 或 `Authorization: Bearer`），转发到供应商 Base URL。真实 Key 只在内存中短时缓存（默认 5 分钟，供应商配置变更与实例停止时立即失效），不写日志。
  4. **出站路径**：节点型目标上，Runtime Agent 经本节点出站代理访问凭据代换端点（与对象存储一样由平台隐式放行，D-056）；沙箱目标经实例隧道（`egress=tunnel`）。代换方式的供应商域名不再需要出现在实例的出站白名单中。
  5. **内容红线**（模型网关路径 `/m/` 的元数据白名单见 D-076）：代换端点只改写认证头与目标地址，请求与响应正文只做流式转发，不记录、不保存、不解析；日志只有实例、供应商、状态码、耗时与字节数。这与 Gateway 转发 T3 流量的口径一致（AGENTS §3.6）。Token 用量统计不在最小版内，由模型网关方案负责。
  6. **默认与兼容**：平台模式下模型供应商默认使用代换；供应商配置可改为"直接注入"作为兼容选项（例如需要绕开 Gateway 的特殊部署）。`user_isolation=false` 的目标、平台资源池（P2）只允许代换；租户策略可以禁止直接注入。
  7. **与模型网关的关系**：最小版是模型网关的第一阶段：实例内端点、占位凭据与适配器保持不变，后续由 Model Gateway 接管平台侧（占位凭据换成虚拟 Key，增加路由、账户池与用量）。
- 理由：成员与 Agent 进程都读不到真实 Key，泄露面从"实例内任意进程"缩小到"实例运行期间经本地端点调用"；吊销与轮换在平台侧立即生效，不需要重启实例；沙箱目标不再因为不能隔离用户而失去模型能力。实例内走本地明文端点、平台侧再发起 TLS，不需要在出口解密 TLS，也不用让实例信任平台 CA。
- 放弃：出站代理解密 TLS 后替换认证头（要给实例下发平台 CA，且代理需要识别各供应商的协议）；只靠 Node Agent 在节点上代换（真实 Key 会落到租户机器，平台资源池与沙箱目标没有节点）；等完整模型网关再做（P2，周期长，期间沙箱目标无法安全使用模型）。

## D-056 快照与重建的生命周期规则：失败回到原状态、隐式放行对象存储、失联节点不删旧资源（2026-10-17，有效）

- 背景：M2 S4 把 S3 的实例侧打包接入生命周期（`:snapshot`、`:rebuild`）。PRD §5.2 状态图只画了快照成功的去向，也没有规定实例如何访问对象存储。
- 决策：
  - 手动快照失败时实例回到快照前的状态（快照记录为 failed，操作为 failed `SNAPSHOT_FAILED`），不转 Failed：失败的只是快照，实例本身完好。只有回到原状态失败（例如 T3 未能重新启动）才转 Failed，为此在 PRD 状态图补了 `Snapshotting → Failed` 一条边。
  - 重建的数据安全顺序：重建前快照成功之后才删除旧的计算资源与卷；恢复之前不响应停止要求（新卷为空，停下会以空数据结束）。用"实例已转 Starting"标记恢复已完成，启动回到 ensure（防火墙事件）时不会重复恢复。
  - 快照与重建的参数记在 operations 的独立列（`snapshot_id`、`restore_snapshot_id`、`resume_state`、`rebuild_target_id`），而不是 JSONB：控制器按它们推进阶段，且是外键。
  - 平台为所有实例隐式放行对象存储的地址（端点与 bucket 虚拟主机两个域名；IP 端点按单地址 CIDR），与租户 / 项目规则一起下发；租户管理员看不到也删不掉这条规则。快照直传是平台功能，不应依赖租户配置出站白名单。
  - 节点失联（`unavailable`）或已移除时重建跳过删除，直接重建到其他节点；旧节点恢复后遗留的资源由节点对账清理（后续任务）。
- 放弃：快照失败让实例转 Failed（PRD 原图的字面含义，会让用户为一次可重试的快照失败去处理"故障"实例）；让租户自己放行对象存储（易漏配，且端点是平台内部细节）；重建前先删除再快照（失败即丢数据）。

## D-055 快照的实例侧格式：容器内停 T3 打包、分块 AES-GCM、分段预签名直传；引入 zstd（2026-10-17，打包流程有效；加密与分段格式已由 D-058 取代为 v2，v1 仍可恢复）

- 背景：M2 S3 落实 D-047 的"tar + zstd、分块 AES-GCM、Runtime Agent 用预签名 URL 直传"。PRD §5.3.7 要求打包前停止服务，而实例停止后 og-init 与 Runtime Agent 也不在运行。
- 决策：
  - 快照时不停止容器，只停止 T3（排空后经 og-init 停止，Agent CLI 与终端随之停止）；已停止的实例只启动容器、不下发配置。打包与恢复都在实例容器（K8s 为实例 Pod）内进行，不需要辅助容器。
  - og-init 以 agent 身份打包 / 解包（只有 agent 能读写 0700 的家目录），明文经 init.sock 以分帧的流交给 Runtime Agent；Runtime Agent 负责加解密与上传。og-init 不做网络访问。
  - 加密流按 1 MiB 分块，附加数据含快照 ID 与结束标记，可检测截断、重排与替换；每份快照一个随机数据密钥。
  - 密文切成固定大小的段，每段一个单对象预签名 PUT（S3 预签名 PUT 需要已知长度）；地址数量按磁盘规格预先签发，实例不需要回连控制面。
  - 新增直接依赖 `github.com/klauspost/compress`（zstd；此前已是间接依赖）：标准库没有 zstd，它是 Go 生态的事实标准实现，纯 Go、无 CGO。解码限制窗口大小，防止恶意数据耗尽内存。
- 放弃：辅助容器挂载卷打包（需要每种执行目标各自实现，K8s 还要处理 RWO 卷的挂载冲突）；S3 分片上传（需要控制面在过程中创建与完成分片，实例要回连或控制面要持续轮询下发地址）；gzip（压缩速度与比例都不如 zstd）。

## D-054 平台 Chart 与 Operator Chart 发布到 GitHub Releases（2026-10-17，有效）

- 背景：D-052 中平台 Chart 的发布渠道待定（阿里云个人版仓库不接受 Helm OCI 制品）。产品负责人确认使用 GitHub Releases。
- 决策：打 `v*` 标签时 CI 工作流 `charts` 用 `scripts/package-charts.sh` 打包两个 Chart（版本 = 标签去掉 `v`，appVersion = 标签，与镜像标签一致），连同 SHA-256 校验文件上传为 Release 附件；`helm install <附件 URL>` 即可安装。只为发布标签打包，main 上的提交不发布 Chart（从仓库目录安装并指定镜像标签）。Operator Chart 仍随 Gateway 镜像分发（D-052），Release 附件供内网镜像与离线交付使用（`tunnel.operator_chart`）。
- 注意：主仓库是私有的，附件下载需要 GitHub 凭据。工作流支持用仓库变量 `CHART_RELEASE_REPO` 把附件发布到另一个（公开的）发布仓库；是否建立公开发布仓库由产品负责人决定。
- 放弃：OSS 静态 Helm 仓库（需要 OSS 凭据与 index 维护）；升级阿里云企业版（额外费用）。

## D-053 Gateway 多副本：Redis 隧道归属表 + 副本间转发；自带 Valkey（2026-10-17，有效）

- 背景：M2 H2。节点只连一个 Gateway 副本，控制面与用户请求可能落到其他副本（PRD §7.5，AGENTS.md §3.4 规定多副本时隧道归属必须用 Redis）。
- 决策：
  - 新增 `internal/cache`（`Cache` 接口：Get / Set / CompareAndExpire / CompareAndDelete，带 TTL），进程内与 Redis 两种实现，按 `cache.driver` 选择；业务代码不直接引用 Redis 客户端。依赖 `github.com/redis/go-redis/v9`（官方客户端，支持 Redis 与 Valkey）。
  - Hub 在会话期间维护 `opengent:tunnel:owner:<节点>` → 本副本 NodeControlService 地址（Pod IP:8445）：45 秒 TTL、每 15 秒比较后续期、结束时比较后删除，避免旧副本覆盖或删除新副本的记录。
  - `tunnel.Router` 实现 `NodeControl`：本地有会话走 Hub，否则按归属转发到持有副本（平台组件证书 mTLS）；转发带 `x-opengent-forwarded` 元数据，接收方只在本地处理，杜绝循环。控制面不需要知道副本拓扑。
  - Helm 自带的缓存用 **Valkey**（BSD-3-Clause，Redis 协议兼容）：Redis 7.4 起改为 RSALv2 / SSPL、8.x 为 AGPL，不适合随平台分发；外部可用任意 Redis 协议服务。归属记录可再生，自带实例不持久化。
- 放弃：一致性哈希让节点直连指定副本（需要节点感知副本拓扑，副本伸缩时大量重连）；控制面直接连所有副本广播（控制面要做服务发现，且实例代理仍需转发）；PostgreSQL 记录归属（每 15 秒每节点一次写入，放大数据库写负载，AGENTS.md §3.4 也规定用 Redis）。

## D-052 Operator Chart 随 Gateway 分发；阿里云个人版仓库不发布 Helm Chart（2026-10-17，有效）

- 背景：D-047 / M2 计划第六节第 5 项确认 Operator 镜像与 Helm Chart 发布到现有阿里云仓库。实测阿里云容器镜像服务个人版拒绝 Helm 的 OCI 制品（`403 unknown manifest class for application/vnd.cncf.helm.config.v1+json`），只有企业版支持 Chart。
- 决策：镜像（含 `operator`）照旧发布到阿里云仓库。Operator Chart 打包进 Gateway 镜像，由 `{public_url}/install/opengent-operator.tgz` 提供（与 Node Agent 安装脚本、二进制同一机制），版本与平台一致；K8s 目标的安装命令先用 `curl` 下载该 Chart（生产只允许 HTTPS），再从本地文件 `helm upgrade --install`（helm 直接安装 URL 时会遍历本机配置的 Chart 仓库，缺少索引缓存就失败）。内网可用 `tunnel.operator_chart` 改为自有仓库或 OCI 地址，安装命令带 `--version` 固定为控制面版本（`version.ChartVersion`：`v0.2.0` → `0.2.0`，提交号 → `0.0.0-g{提交号}`）。
- 待定：平台 Chart 本身的发布渠道（GitHub Releases、OSS 上的 Helm 仓库，或升级到阿里云企业版），由产品负责人决定；在此之前从仓库目录安装。
- 放弃：把 Chart 包装成容器镜像推送（非标准，`helm` 无法直接使用）；自建 Chart 仓库服务（多一个需要运维的组件）。

## D-051 K8s / K3s Operator：复用节点隧道协议，controller-runtime 调和 AgentInstance（2026-10-17，有效）

- 背景：M2 K2 需要把 K8s / K3s 集群接入为执行目标（模式 A，PRD §8.3.1），并且调和代码要与模式 B（控制面直连 API Server）共用（AGENTS.md §2）。
- 决策：
  - Operator 以整个集群为一个节点接入 Tunnel Hub，复用 Node Agent 的注册、控制消息、对账与心跳；控制面继续用节点型 Provider（`provider/node`）驱动，不为模式 A 另写 Provider。协议只做向后兼容的扩展：EnsureInstance 增加 `project_id`（命名空间按租户 + 项目，D-047），NodeInfo 增加 `cluster`（集群版本、节点、StorageClass、RuntimeClass）。
  - 新增依赖 `sigs.k8s.io/controller-runtime`（v0.25，与已有的 client-go v0.37 配套）：Manager、Lease 选主、按标签过滤的 informer 缓存与 server-side apply。调和器与实例操作在 `provider/k8s`（只依赖 `client.Client`），Operator 的隧道侧在 `internal/operator`。
  - 期望状态写入 `AgentInstance`（带尝试编号），调和器回写阶段与已完成的尝试；Operator 按尝试编号等待并回报结果。这样重复下发或换主后只会 apply 同名资源，不会重复创建。
  - 身份保存在 `opengent-system` 的 Secret 中（Deployment 没有稳定的本地磁盘）；安装命令为 Helm，令牌经 `--set-file` 从临时文件读取。
- 放弃：手写 informer 与选主（重复 controller-runtime 的成熟实现）；Operator 直接创建资源而不经 CRD（无法在换主、断线后从集群恢复期望状态，也不便模式 B 共用）；身份保存在 PVC（多一个有状态依赖，且换节点时需要卷迁移）。

## D-050 K8s 实例 Pod 不设 `runAsNonRoot`，Pod Security 为 baseline（2026-10-17，有效）

- 背景：PRD §8.3.2 原要求 Pod 设置 `runAsNonRoot`，但 §7.3 的设计让 og-init 以 root 启动，以 og-runtime 与 agent 两个身份分别启动 Runtime Agent 与 T3（Docker 目标即如此）。两者冲突。
- 决策（产品负责人确认方案 a）：K8s 目标沿用 Docker 目标的加固：不设 `runAsNonRoot`，`drop: [ALL]` 后只加 SETUID / SETGID，`allowPrivilegeEscalation: false`，只读根文件系统，seccomp RuntimeDefault；实例命名空间的 Pod Security 等级为 baseline。修订 PRD §8.3.2 的表述。
- 放弃：K8s 上拆成两个分别以 og-runtime / agent 运行的容器、去掉 og-init 的用户切换以达到 restricted。代价是改动 og-init 与 Runtime Agent ↔ T3 的通信方式（改用共享卷上的套接字），并让 K8s 与 Docker 目标的实例布局分叉；需要更强隔离的租户使用 L2（gVisor）/ L3（Kata）沙箱等级。

## D-049 本地开发与测试的 S3 服务用 PGSTY Silo（2026-10-17，有效）

- 背景：M2 S1 需要一个本地 S3 兼容服务做 Compose 可选组件与集成测试。MinIO 上游已停止发布社区镜像（Docker Hub、quay.io 均无法拉取），产品负责人建议 PGSTY Silo（`pgsty/silo`，MinIO 社区分支）。
- 决策：Compose 的可选 `objectstore` 服务与 `objectstore` 包的集成测试使用 `pgsty/silo`，以版本标签加多架构 digest 固定（当前 `RELEASE.2026-10-15T00-00-00Z`）。Silo 保留 S3 协议、存储格式与 `MINIO_*` 环境变量兼容；集成测试可用 `OPENGENT_TEST_OBJECTSTORE_IMAGE` 换成其他兼容镜像。平台代码只依赖通用 S3 操作（`minio-go`，D-047），不依赖 Silo / MinIO 的扩展接口。
- 许可：Silo 为 AGPL-3.0-or-later。平台把它作为独立服务运行，不链接、不修改其代码；分发 Compose / Helm 时在部署文档中注明其许可，并保留改用任意 S3 兼容服务的配置路径。
- 放弃：继续使用 MinIO 官方镜像（已停止发布）；RustFS、SeaweedFS、Garage 等（未验证，且 Silo 与已有 MinIO 生态兼容性最好）。

## D-048 K8s 目标的 Go 依赖：client-go 系列与 controller-gen（2026-10-17，有效）

- 背景：M2 K1 需要 CRD `AgentInstance` 与 K8s 资源渲染，后续 Operator（K2）与 API 直连（B2）要访问集群。
- 决策：引入 `k8s.io/api`、`k8s.io/apimachinery`、`k8s.io/client-go`（v0.37）与 `sigs.k8s.io/yaml`；`sigs.k8s.io/controller-tools` 以 Go tool 方式引入，`make gen` 用 controller-gen 生成 DeepCopy（`provider/k8s/api/v1alpha1/zz_generated.deepcopy.go`）与 CRD（`provider/k8s/crd/`），生成物入库、不手改。Operator 的控制循环（K2）再引入 `sigs.k8s.io/controller-runtime`（AGENTS 表中已定）。
- 理由：这是访问 Kubernetes 的标准实现，Operator 与控制面共用同一套类型；CRD 由类型上的标记生成，避免手写 OpenAPI 校验。
- 放弃：手写 DeepCopy 与 CRD YAML（容易与类型漂移）；动态客户端加非结构化对象（失去类型检查）。

## D-047 M2：S3 兼容对象存储、实例侧加密快照直传、按租户 + 项目划分 K8s 命名空间（2026-10-17，有效）

- 背景：M2 计划（`plan-m2-k8s-reliability.md`）第二节的待确认事项，由产品负责人于 2026-10-17 确认。
- 决策：
  1. 对象存储要兼容所有 S3 协议的服务：用 `minio-go`（面向通用 S3 协议，支持自定义 Endpoint、路径 / 虚拟主机风格与区域），只使用单对象读写、分片上传与预签名 URL 这类通用操作，不依赖某家的扩展；验收覆盖 MinIO 与阿里云 OSS（S3 兼容模式）。
  2. 快照为 `tar` + `zstd` 流式打包、分块 AES-256-GCM 加密；每个实例一个数据密钥，由控制面以租户主密钥信封封装（D-017）。Runtime Agent 直接使用控制面签发的短时效、单对象预签名 URL 上传与下载，快照数据不经控制面中转。
  3. K8s / K3s 目标每个租户 + 项目一个命名空间 `og-<租户 ULID>-<项目 ULID>`（小写、去掉类型前缀，56 个字符，低于 K8s 名称上限 63），完整 ID 写入标签；项目配额生成命名空间的 ResourceQuota 作为集群侧兜底。私有化（一个集群给一个租户）与 SaaS（多租户共用可扩容集群）使用同一规则。
  4. Operator 镜像与 Helm Chart 发布到现有阿里云仓库（镜像 `opengent/operator`，Chart 以 OCI 方式发布）。
- 理由：`minio-go` 比 `aws-sdk-go-v2` 轻，且以兼容 S3 的第三方服务为主要场景；直传避免控制面承担大流量，也让控制面只接触密文以外的元数据；按租户 + 项目划分让项目之间默认隔离，并与项目级配额、出站规则的作用域一致。
- 放弃：`aws-sdk-go-v2`（依赖重，对非 AWS 服务的兼容需要额外配置）；经控制面中转快照数据；每租户一个命名空间（项目之间只靠 NetworkPolicy 与标签区分，配额兜底粒度不够）。

## D-046 保留自研 K8s / K3s，统一控制面 Provider 接口并按协议接入沙箱平台（2026-10-17，有效）

- 背景：产品负责人提出在 M2 保留自研 K8s 沙箱能力，同时支持 OpenSandbox、Perplexity SPACE、E2B、CubeSandbox、Vercel Sandbox、微软沙箱等第三方平台，并抽象统一接口。PRD v1.6 原定托管沙箱"不在前期范围"（P3，M7）。代码中控制器直接经 `tunnel.NodeControl` 向节点发送控制消息，PRD §8.1 的 Provider 接口尚未落地；而 M2 的 K8s API 直连模式本来就需要控制面直接驱动没有 Node Agent 的目标。评估见 `research-sandbox-providers.md`。
- 决策（产品负责人 2026-10-17 提出，按评估结论执行）：
  1. 自研 K8s / K3s（Operator、NetworkPolicy、出站代理、gVisor）仍是 M2 主线，验收口径不变；沙箱平台是补充，不替代它。
  2. M2 第 1 步把控制器收敛为控制面 Provider 接口（定义在 `lifecycle`），分节点型（Docker、SSH、K8s 模式 A，包装现有隧道控制消息）与 API 型（K8s 模式 B、沙箱驱动）；平台差异只用 `Capabilities` 表达，所有实现共用一致性测试。接口、实例主动隧道与一致性测试为 P0。
  3. 驱动按协议实现：`opensandbox`（自有开放协议）与 `e2b`（E2B 协议，CubeSandbox 兼容）为首批，P1，随 M2 并行交付、不阻塞首个可用版本；Vercel Sandbox、Daytona 专用驱动与 SPACE 兼容性验证为 P2（M7）；Azure Container Apps 动态会话（空闲 5–60 分钟销毁、无持久卷）不满足常驻实例门槛，暂不接入。
  4. 沙箱平台上没有节点：Runtime Agent 以只对本实例有效的 mTLS 证书主动连接 Tunnel Hub（实例主动隧道），不使用平台公开端口；出站在平台侧只放行 Gateway，其余经实例隧道交给平台出站代理（`egress=tunnel`），复用出站规则、审批与拦截记录。
  5. 重建与迁移的持久化兜底统一用实例内加密的 OpenGent 快照（D-017），平台原生暂停与快照只作为性能优化。SaaS 托管的平台默认关闭，由套餐开放、租户管理员显式开启。
  6. 需要模板的平台（E2B / CubeSandbox）由控制面用租户自己的平台凭据按目标构建，模板标识按"目标 × Runtime 版本"记录；平台和 CI 不持有各沙箱平台的构建凭据（2026-10-17 确认）。
  7. E2B 协议的自托管验收在产品负责人提供的 KVM 主机上进行：官方单机版 E2B Embed（`e2b-dev/runtime`）作为行为基准，CubeSandbox 单机版验证兼容实现（2026-10-17 确认）。
- 理由：按协议而不是按厂商写驱动，两个驱动即可覆盖提议中多数平台（OpenSandbox、E2B、CubeSandbox，SPACE 也提供 E2B 兼容包装）；接口在 K8s 模式 B 之前落地，避免写完再抽象；实例主动隧道与经隧道的出站让 Gateway 鉴权、实例域名与出站策略在所有目标上保持一致，只要求平台支持"自定义镜像、长时运行、可出站、数据可保留"。
- 放弃：为每个厂商分别写适配器（重复且跟不上平台变化）；用沙箱平台替代自研 K8s（多数平台为短时执行设计，有单次运行上限，且私有化与数据自控只能靠自有基础设施）；经平台公开端口 URL 访问实例（端口暴露在公网，鉴权依赖各平台的令牌机制）；依赖各平台自身的出站白名单（能力参差，规则与审批无法复用，留到 M7 作为 `egress=platform` 选项）。

## D-045 能力热同步后以文件信号通知 T3，在 Provider 空闲时重建会话（2026-10-16，有效）

- 背景：Skill / MCP / 插件热同步（`sync_capabilities`）只改写 agent 家目录中的文件，不重启 T3；Claude Code、Codex 只在会话启动时读取这些配置，已在运行的 Provider 会话一直用旧配置，直到 30 分钟空闲回收或实例重启（M3 R13）。
- 决策：
  1. og-init 在热同步成功（或适配器部分失败）且计划内容（不含版本号）与 T3 已加载的不同时，以 agent 身份写入 `<T3 home>/opengent/provider-config-reload`（内容为版本 + 时间）。启动时的同步不写：T3 随后（重新）启动，本来就读取新配置。周期补偿同步推送相同内容时摘要不变，不触发重建。
  2. T3 只在平台模式（`T3CODE_OPENGENT_PLATFORM=1`）下每 2 秒读取该文件，内容变化时调用 `ProviderSessionManager.recycleWhenIdle`：没有进行中回合的会话立即释放，忙碌的会话在最后一个回合结束后立即释放（复用空闲回收路径，后台任务未结束时同样延后）；下一个回合经正常的恢复路径重新打开会话（Claude 以 `resume` 续接原会话，Codex 以 `thread/resume`），加载新配置。进行中的回合不被打断。
  3. 信号写入失败只作为同步结果中的警告，同步本身成功；摘要不记录，下一次同步重试通知。
- 理由：文件信号不需要 T3 令牌，也不新增 T3 HTTP 路由或 Runtime Agent 权限；只有 agent 用户能写 0700 的 T3 home，信任边界与 og-init 以 agent 身份执行 `t3 auth` 命令相同。轮询而不是监听，避免目录尚不存在或丢失事件时静默保留旧配置；读取一个小文件的开销可以忽略。
- 放弃：经 T3 HTTP / RPC 触发（需要新增作用域并让 Runtime Agent 持有可操作 Provider 的令牌，还要改上游契约）；向 T3 进程发信号（Runtime 版本落后时默认动作会直接终止 T3）；`restart_required` 时跳过通知（控制面目前不据此重启，跳过会让其余变更一直不生效；需要新环境变量的条目仍等实例重启）。

## D-044 停止前排空 T3：以 outbox 为完成条件，尽力而为（2026-10-16，有效）

- 背景：PRD §5.3.2 与 R6 要求休眠 / 停止前让 T3 拒绝新的 run，等待在途事件与 outbox 提交后再 SIGTERM。T3 的 EventSink 已把事件、投影、命令回执与 outbox 在同一事务中提交，进程退出时不会留下半条命令；会被 SIGTERM 打断的是 outbox 中正在执行的副作用（启动回合、捕获检查点等）和刚被接受、还没开始的新回合。
- 决策：
  1. T3 平台模式新增 `/api/opengent/drain`（POST 排空、DELETE 解除、GET 查询），要求 `environment:maintain`。排空后在 `ThreadManagementService.dispatch`（启动 Provider 工作的唯一入口）拒绝 `message.dispatch` 与 `delegated_task.request`，已有回执的重放照常通过；带首条消息的新建线程在 `ThreadLaunchService.launch` 创建线程之前即被拒绝（已接受的重试照常通过），不留下消息被拒的空线程；排空期间副作用 worker 不领取 `provider-turn.start`，排队的回合（例如当前回合结束后到期的下一条）保留在 outbox 中、占住所在线程的顺序，恢复后启动，排空完成条件与 worker 的下次唤醒时间都不计这类副作用；outbox 中没有执行中、也没有已到期可领取的副作用即视为完成，最多等 20 秒（可传 `timeoutMs`，上限 60 秒）。进行中的回合不等待：等它们结束可能要几个小时，SIGTERM 后由 T3 的重启恢复处理。
  2. 排空状态只在内存中，带 15 分钟租约：重启清除；停止失败而实例继续运行时自动恢复接收新的 run，不会卡在排空。
  3. Runtime Agent 经 og-init 新操作 `issue_drain_session` 取得只有 `environment:maintain` 的 10 分钟会话（与只读会话同样的模式），提供平台专用的 `POST /v1/drain`。控制器在停止类操作（停止、休眠、删除、重启）的第一个阶段 `drain_before_stop` 调用，尽力而为：不可达、失败或超时只记 Warn，随后照常停止。
- 放弃：给 T3 新增专用权限范围（要改契约，而成员会话本来就以同一用户身份控制 T3 进程，专用范围不增加隔离）；在 og-init 收到 SIGTERM 时再排空（平台发起的停止都经过控制器；节点自行停止的场景是防火墙故障等紧急保护，不应再等待）；等待正在提交的派发（为此包装派发路径会改变上游后台任务的调度时序，收益只是让刚被接受的回合先启动再被停止）。

## D-043 平台实例内不再嵌套 Agent 自带的沙箱，容器是隔离边界（2026-10-16，有效）

- 背景：M3 E2 在真实实例中发现，实例容器不能创建用户命名空间，Codex 自带的 bubblewrap 沙箱（以及 Cursor 的命名空间沙箱、Chrome 的沙箱）都无法启动；T3 的 Supervised / Auto 模式要求 Codex 在沙箱中执行命令，于是所有命令失败，只有 Full access 可用。
- 决策（产品负责人 2026-10-16 确认：优先方案 b，兜底方案 a）：
  1. 平台模式下 T3 Runtime 不再请求 Agent 自带的沙箱：Codex 一律使用 `danger-full-access`（线程启动、恢复、分叉、回合与后台文本生成），Cursor 跳过命名空间沙箱；各运行模式的审批策略不变（镜像 PR #25）。
  2. T3 浏览器标签页的 Chrome 同样不套沙箱（`T3CODE_SERVER_BROWSER_SANDBOX=0`，主仓库 PR #37）。
  3. 隔离由实例容器提供（非 root、只保留必要能力、出站代理与网络隔离，见 `arch-platform.md`、`arch-egress.md`）。
- 影响：Supervised 仍在命令与文件修改前询问；Auto-accept edits 与 Auto 没有了以沙箱边界触发的询问，命令直接执行，与 Full access 相近（界面中的模式说明已改写）。依赖强制只读工具的 Codex review-guide 调查在平台模式返回"不支持"。
- 放弃 / 兜底：方案 a（为实例容器放开用户命名空间，例如 seccomp / AppArmor 配置或运行时参数）保留为兜底：如果需要恢复 Auto 模式的沙箱边界询问，或某个 Agent 必须依赖自带沙箱才能工作，再评估它对容器隔离的影响。

## D-042 路由网络故障保护与持续对账（2026-10-15，有效）

- 背景：D-041 的路由网络依赖 nftables 隔离；仅每 10 秒重装且失败只记 Debug，会留下持续放行风险。`restart=no` 也需要覆盖隧道未断开的容器退出、OOM 与 Docker 重启。
- 决策：新实例路由 bridge 禁用 IP masquerade，网络和容器继续禁用 IPv6。Node Agent 每次 Ensure 前验证防火墙；健康检查或重装失败记录 Error，阻止启动，并尝试停止严格属于本节点托管路由网络的实例，不删除网络或持久卷。启动时已有路由网络而防火墙恢复失败也执行同一保护。恢复失败的停止动作持续重试，不把日志当作已成功隔离的证明。
- 告警与恢复：心跳携带防火墙健康状态、故障标识与递增转换序号；重连先上报当前状态，旧报告不覆盖当前状态，审计事件用于跨重连通知去重。控制面持久化后暂停该节点的新调度和自动恢复，对同一故障只发一次租户管理员站内通知并写审计，恢复另发通知。连接建立及每个心跳周期均先上报心跳再全量对账，慢枚举合并周期；已排队的启动操作遇到防火墙故障等待恢复，不能耗尽普通 Provider 重试后永久失败。只恢复仍期望运行且无进行中操作的意外停止实例，用户停止、休眠与停用租户的意图优先。
- 边界：关闭地址伪装只能降低经宿主公网地址完成往返连接的风险，不能阻止单向数据包或有回程路由的内网。规则丢失到检查之间仍有检测窗口（默认检查周期 10 秒，另加检查与执行耗时）；停止保护还依赖 Docker API 可用，失败会继续 Error 和重试。宿主机管理员有权修改这些机制，平台不能防御宿主 root；运维不得直接 flush OpenGent 规则，维护前须先排空。此取舍已同步 PRD §8.6.4 / §8.6.7。
- 代理出口：外网 endpoint 设置 `GwPriority=1`，实例 endpoint 为 0，避免连接路由网络后默认出口被 Docker 改选。路由模式要求 Docker Engine 28+ / API 1.48+，启动及网络创建前校验；显式 internal 模式仍可用于旧版本，但没有宿主机直接 IP 拦截记录。依据：[Docker API v1.48](https://docs.docker.com/reference/api/engine/version-history/#v148-api-changes)。旧代理缺少优先级时通过已有重建流程恢复全部实例网络连接。
- 迁移：旧内部网络及仍开启地址伪装的路由网络，需先停止实例再启动以安全重建网络，保留 home / workspace 卷。现有运行中网络不会被自动删除；故障保护仅停止容器。

## D-041 直接 IP 拦截记录与节点安全恢复（2026-10-15，故障处理已由 D-042 加强，其余有效）

- 背景：Docker 内部网络没有默认路由，直接外网 IP 请求在容器内失败，宿主机 nftables 看不到数据包，无法满足 M1b 的拦截记录验收。
- 决策：出站代理 + nftables 模式使用每实例 /28 路由网络。Node Agent 先只读枚举已有托管路由网络，再在创建或启动网络和实例前，原子安装覆盖当前地址池及旧网络子网的默认拒绝规则；只放行实例与本网络代理的通信。网络和实例 sysctl 同时禁用 IPv6，检测到路由网络仍启用 IPv6 时拒绝启动。每实例动态集合记录目标 IPv4、端口与包数，最多 4096 个目标、空闲 1 小时过期，采集增量写入 `egress_blocks`。集合达到上限仍由兜底规则拒绝流量。
- 启动：路由实例使用 `restart=no`，避免 Docker 在防火墙恢复前启动它们。节点完成防火墙初始化并连接 Hub 后，控制面仅为仍应运行、实际停止且无进行中操作的实例排入幂等系统重启，重新下发配置；停止、休眠、待删除、失败与缺失实例保持原状态。
- 迁移：旧内部网络的运行中实例不自动重建，需先停止或休眠；迁移只替换已停止容器及网络，保留持久卷。`host-firewall=off` 保留内部网络，但节点若发现已有托管路由网络则拒绝启动，并保留既有防火墙规则；转换前须先停止实例并迁移网络。
- 此决策替代 D-012 / D-031 的默认内部网络与容器自动重启策略；每实例隔离、代理 DNS 引流及代理部署方式不变。未新增基础设施依赖。

## D-040 MCP 托管边界与 OpenCode / Cursor 插件调研（2026-10-15，有效）

- MCP：成员与平台共享 Agent 配置文件，保留个人配置可编辑；状态文件记录平台来源，下一次同步恢复平台已管理的条目，同时保留个人条目。Skill / 插件内容继续只读。此边界替代“整份 MCP 配置文件只读”的解释，避免阻断个人设置；它不是操作系统层面的防篡改隔离。
- OpenCode：官方插件是 JS / TS 模块，可从 `.opencode/plugins/`、`~/.config/opencode/plugins/` 或配置中的 npm 包加载，使用插件 API 扩展工具与事件。它不是 Claude Code / Codex 的插件市场包格式，不能直接复用现有适配器。[官方插件文档](https://docs.opencode.ai/docs/plugins/)。
- Cursor：支持根目录 `plugin.json` 的 Agent Plugins（Skill、MCP），也支持 `.cursor-plugin/plugin.json` 的 Cursor 插件（另含规则、Agent、命令、钩子等）。格式存在不代表已验证 Runtime 中无交互安装、更新和卸载；仍需独立适配及 CLI 验收。[官方格式参考](https://prod.cursor.com/docs/reference/plugins)。
- 结论：S2 调研完成，首批继续只支持 Claude Code / Codex。OpenCode / Cursor 后续按各自格式适配，完成版本固定、托管来源、环境变量与安装验证后才在目录中启用插件能力；本次没有增加未经验证的适配器。

## D-039 首次 SSO 独立验证邮箱；请求与事件并发边界（2026-10-15，有效）

- 租户 IdP 的 `email_verified` 只能说明该 IdP 的声明，不能授予整个平台邮箱身份。首次 `(tenant_id, issuer, subject)` 绑定须由邮箱持有人点击一次性验证邮件并确认；10 分钟有效，数据库只存令牌哈希。既有邮箱与新邮箱均需验证，超级管理员禁止绑定租户 SSO。后续登录只按绑定识别账号；角色继续从当前租户配置映射。
- 邀请令牌只进入邮件，不返回邀请管理员。未配置 SMTP 时保留邀请元数据并报告未发送，管理员修复 SMTP 后重新邀请。SSO 首次绑定需要可用的 SMTP。验证页不在加载时提交，避免邮件扫描器消耗令牌。
- OIDC 所有服务端 HTTP 请求使用同一受限客户端：生产只允许 HTTPS 公网，实际拨号时校验目的 IP（覆盖 DNS 重绑定与重定向），禁用系统代理并限制响应体；开发模式仅放行回环 HTTP。测试接口不返回下游响应原文。
- SSE 的每租户游标在事务级锁内分配并持锁到提交，避免 ID 顺序与提交顺序相反导致续传丢事件。
- 通用认证写请求的 `Idempotency-Key` 绑定租户、用户、请求指纹及当前角色快照；完成响应加密保留 24 小时。用户的租户或项目权限变化后，旧键返回 409（`authorization_changed`），不重放敏感响应。请求执行后如进程崩溃或保存响应失败，预约保持 pending，返回 409，不盲目重新执行；调用者先查询资源结果。实例生命周期的 Operation 与业务变更在同一事务中保存，重放也验证实例、动作与参数。
- 历史迁移 `00001`–`00030` 不重命名，新迁移使用时间戳。`tenants` / `memberships` 为 `/me` 和租户选择保留当前用户跨租户只读策略；INSERT / UPDATE / DELETE 拆为仅匹配租户或显式平台作用域可用，防止本人读取权限同时允许修改其他租户的角色。其余租户表必须显式限定租户并开启 FORCE RLS。

## D-038 实例访问只有 Cookie 时只允许读取，取消 D-023 的同源例外（2026-10-15，有效）

- 背景：D-023 为 M1a 的未改造 T3 Web 保留了"只有 Cookie 的写请求接受实例自身来源"。M3 起成员客户端（Gateway 提供的用户 Web 与桌面端）全部经 OpenGent 线路访问实例：HTTP 请求带 `X-OpenGent-Authorization`，WebSocket 升级带一次性 `og_ticket`，不再依赖 `og_gw`。
- 决策：
  1. 恢复 PRD §7.7 的严格规则：只有 `og_gw` Cookie 时只允许 GET / HEAD；其他方法一律 `403 PERMISSION_DENIED`，不再判断 `Origin`。
  2. 只有 Cookie 的 WebSocket 升级同样拒绝（必须带票据或平台请求头）：升级后的连接可以执行任意 RPC，按写请求对待，避免跨站 WebSocket 劫持。
  3. `/_og/session` 与 `og_gw` 保留，用于浏览器直接读取实例资源（图片、下载等 GET 请求）。
- 放弃：保留同源例外作为配置开关（实例页面由实例自身控制，同源 Origin 不能证明请求出自平台客户端，开关只会让旧的脚本路径继续绕过）。
- 影响：直接打开 `{environment_url}` 使用实例自带的 T3 Web 不再可用（配对与 RPC 都是写请求），成员改用平台的用户 Web 或桌面端；D-023 第 3 条作废，其余仍有效。

## D-037 开发测试阶段桌面安装包使用自签名材料，正式证书到位后改为 Developer ID / Authenticode（2026-10-14，已废弃，见 D-087）

- 背景：PRD §11.9 与 M3 计划 D2 要求签名与公证的安装包，但 Apple Developer ID、Windows Authenticode 证书需要公司主体，尚在申请。M3 其余工作（登录、实例、更新）需要可安装的包；未签名的 macOS 包每次更新的签名身份都不同，钥匙串条目与隐私权限会失效。
- 决策：
  1. 正式证书到位前，开发测试包使用自签名材料：`scripts/desktop-dev-signing.sh init` 生成仅限代码签名用途的自签证书（独立钥匙串文件，不修改登录钥匙串）与 GPG 签名密钥（独立 GNUPGHOME）。
  2. macOS：镜像的 afterPack 钩子在设置 `OPENGENT_MAC_SIGN_IDENTITY`（与 `OPENGENT_MAC_SIGN_KEYCHAIN`）时用该身份签名整个应用，否则 ad-hoc 签名；不做 Hardened Runtime 与公证。Linux：`SHA256SUMS` + 开发 GPG 密钥的分离签名。Windows：打包验证与签名一起暂缓（2026-10-14 决定）。
  3. 自签材料只用于开发测试，不对外分发，不提交到仓库；CI 中以密钥库保存 `signing.p12` 与密码。
- 放弃：继续只用 ad-hoc 签名（每次构建签名身份不同，更新后钥匙串与权限失效）；在登录钥匙串中信任自签证书（改变系统信任设置，范围过大）。
- 影响：Gatekeeper / SmartScreen 仍会拦截这些包（测试者需右键打开或在系统设置中允许）；D2 的完成标准仍以正式证书与公证为准，届时只替换签名身份与 CI 密钥，不改流程。

## D-036 Admin Web 由 Gateway 镜像提供；平台 CSP 保持 `default-src 'self'`，前端不使用内联脚本与样式（2026-10-13，有效）

- 背景：计划第二节要求 Gateway 在平台域名的 `/admin/` 下提供 Admin Web，M3 之前 `/` 跳转到 `/admin/`。Gateway 对平台域名的响应带 `default-src 'self'` 的 CSP（PRD §7.6），而 Admin Web 的首屏主题脚本是内联脚本，shadcn 的图表组件向页面插入内联 `<style>`，在该 CSP 下都会被拦截。
- 决策：
  1. Gateway 镜像增加 Node 构建阶段编译 `admin-web/`（删除 source map），产物放在 `/opt/opengent/admin`，配置 `http.admin_root` 指向它；Gateway 在 `/admin/` 下按单页应用提供（`assets/` 下带摘要的文件长期缓存、其余每次重新验证、缺失的构建资源返回 404 而不是回退成 HTML）。未配置用户 Web（`http.web_root`）时 `/` 跳转到 `/admin/`。
  2. CSP 不放宽：首屏脚本改为同源文件 `/admin/boot.js` 同步加载；图表颜色改为写在容器 `style` 上的 CSS 变量（经 CSSOM 设置，不受 CSP 限制），不再支持按明暗主题分别配置图表颜色（用主题令牌代替）。`vp preview` 使用相同的 CSP，Playwright 用例检查页面没有 CSP 违规。
  3. 仓库根目录增加 `.dockerignore`，排除依赖目录、构建产物、子模块与本地凭据文件。
- 放弃：给 CSP 加 `'unsafe-inline'` 或脚本哈希（前者削弱防护，后者每次修改首屏脚本都要同步 Gateway）；Admin Web 单独的静态文件容器（Compose 与 Helm 多一个组件，且与 Gateway 的安全头分离）。
- 影响：新增前端代码不能依赖内联脚本或内联 `<style>`；引入的第三方组件如果在运行时注入样式，需要先在 Playwright 的 CSP 用例中验证。

## D-035 T3 Code 基线升级到带 npm 制品的 nightly 3042，源码与 Runtime 同版本（2026-10-13，有效）

- 背景：D-009 选定的 M0 基线为 `bd2346eda`；上游正式版仍为 v0.0.45，不包含当前所需能力。
- 决策：选择 `v0.0.46-nightly.20261013.3042`（`5d6e4192bfcf9eca09741605e12c72b5970025e4`）为本地升级目标，子模块与 `runtime/Dockerfile` 的 `t3@0.0.46-nightly.20261013.3042` 同步更新。延续 D-009 的固定版本策略；目标选择不等于镜像 `main` 已更新或升级验收完成，合入步骤见 `docs/runtime/dev-t3code-sync.md`。
- 理由：该标签是旧基线的后继，且 npm 已发布对应制品；核对时上游 main 另有 12 个提交，不作为本次 Runtime 安装目标。
- 影响：启动、配对 / 会话 CLI、编排协议 v2 和平台 Provider 配置的静态契约保持兼容；每次升级仍须执行 Runtime 冒烟与 PRD §11.6 的客户端回归。M0 实测记录不改写，版本更新不代表这些历史验证已在新基线上重跑，也不改变已部署实例。

## D-034 Skill、MCP 与 Agent 插件的下发：启动时随配置、变更时推送；托管段合并；插件经本地市场与 Agent 命令安装（2026-10-13，有效）

- 背景：S2 需要把实例启用的条目写入各 Agent（PRD §9.8）：Skill 放入 Skill 目录，MCP 写入配置中的托管段并保留成员的条目，插件的效果等同 `claude plugin marketplace add` + `claude plugin install <插件>@<市场>` / `codex plugin add`。实测（claude 2.1.x、codex 0.162）：
  - Claude Code：用户级 Skill 在 `~/.claude/skills/<名称>`；用户作用域 MCP 在 `~/.claude.json` 的 `mcpServers`，值中的 `${VAR}` 在连接时从进程环境展开；只写 `settings.json`（`extraKnownMarketplaces` + `enabledPlugins`）不会安装插件，必须执行 `claude plugin marketplace add / install / update / uninstall`；插件按 `plugin.json` 中的版本缓存，内容变化而版本不变时不会更新。
  - Codex：Skill 在 `$CODEX_HOME/skills/<名称>`；MCP 在 `config.toml` 的 `[mcp_servers.<名称>]`，支持 `env_vars`（从进程环境透传）、`env_http_headers`（请求头取自环境变量）、`http_headers`；远程只支持 Streamable HTTP；`codex plugin marketplace add` 与 `codex plugin add / remove` 把市场与插件记录在 `config.toml` 中，同样按版本缓存。托管层配置位于 `/etc/codex`（实例根文件系统只读，不可用）。
- 决策：
  1. 下发：实例启动时，控制面在 `PUT /v1/config` 中带上启用的条目（包内容、MCP 配置、解密后的密钥值，写 `useCapabilitySecrets` 审计）；条目、下发方式或成员开关变化后，River 任务 `capability_sync` 经 `PUT /v1/capabilities` 推送到运行中的实例，不重启 T3。推送需要 T3 环境中还没有的变量（新绑定的 MCP / 插件密钥）时返回 `restart_required`，重启后生效。
  2. 密钥：Runtime Agent 把密钥值放进 T3 进程环境（stdio MCP 与插件按原变量名，远程 MCP 请求头用平台生成的 `OG_MCP_<服务>_<请求头>`），交给 og-init 的同步计划只含变量名；配置文件中只出现 `${VAR}`（Claude Code）或 `env_vars` / `env_http_headers`（Codex）。
  3. 写入：og-init 以 agent 身份执行 `write-capabilities`（`internal/runtimeagent/capapply` → 各 Agent 的 adapter）。Skill 只在 `~/.opengent/skills/<名称>` 存一份（标记文件 `.opengent-managed.json`、文件只读），各 Agent 的 Skill 目录（`~/.claude/skills`、`~/.codex/skills`）中放指向它的相对符号链接（2026-10-13 实测两个 Agent 都会加载符号链接的 Skill；`~/.agents/skills` 只有 Codex 加载，Claude Code 只把它作为导入来源，因此不用作共用目录），成员自己的同名目录或链接不覆盖；配置文件用"托管段"合并（JSON 与 TOML，`go-toml/v2`），状态记录在 `~/.opengent/state`，只替换或删除平台上次写入的条目，成员的同名条目保留并警告；Codex 的平台模型供应商也改为托管键（`model_providers.opengent` 为平台保留），不再整份覆盖 `config.toml`。
  4. 插件：平台在 `~/.opengent/marketplaces/<agent>` 重建本地市场（插件版本改为 `<原版本>-og.<平台版本>`，使 Agent 的缓存随内容更新），再执行 Agent 命令安装、更新、卸载；已安装版本记录在状态文件中，没有变化时不执行命令（避免增加唤醒耗时）。命令不存在或失败只记录警告，不阻止 T3 启动。
- 放弃：只写 `settings.json` 让 Claude Code 自行安装（实测不生效）；整份覆盖 Codex 的 `config.toml`（会丢失成员的 MCP 与插件命令写入的记录）；把密钥写入配置文件或密钥目录再由包装命令读取（需要额外的包装程序，且 Codex 远程 MCP 只能从环境变量取请求头）。
- 影响：og-init 的单个请求上限提高到 256 MB、Runtime Agent 的配置上限 160 MB（含包）；配置阶段超时改为 8 分钟。OpenCode 与 Cursor 的插件机制在后续调研（PRD 18.2 第 23 项）。

## D-033 Skill、MCP 与 Agent 插件：包存 PostgreSQL、平台代为拉取 Git、控制面解析插件审查摘要（2026-10-13，有效）

- 背景：S1 需要 Skill、MCP Server 与 Agent 插件的数据模型与接口（PRD §9.8，v1.22）。Skill 与插件的来源可以是上传的 zip 或 Git 仓库；实例不应访问 Git 托管、也不应持有 Git 凭据（M1b 计划第六节第 3 项）；插件发布前需要让租户管理员看到其中的钩子、MCP、环境变量与域名。插件的最终效果对应 `claude plugin marketplace add` + `claude plugin install <plugin>@<marketplace>` / `codex plugin add`。
- 决策：
  1. 包内容存 PostgreSQL（`skill_versions.content`、`agent_plugin_versions.content`，≤ 10 MB，解压后 ≤ 50 MB、5000 个文件），M2 迁移到对象存储。上传的 zip 校验后重新打包为确定性的 zip（排序、固定时间），SHA-256 只取决于内容；拒绝路径穿越、符号链接与压缩炸弹。
  2. Git 来源由控制面拉取（新增依赖 `go-git`，纯 Go，服务端镜像不需要 `git`）：只允许 HTTPS；连接时检查解析出的地址，内网、回环、链路本地与云元数据地址一律拒绝（防 SSRF 与 DNS 重绑定，不经过系统代理）；按分支 / 标签浅克隆，固定提交时完整拉取后读取该提交；私有仓库用平台密钥作令牌。插件还可以按名称从仓库的插件市场清单（`.claude-plugin/marketplace.json` / `.agents/plugins/marketplace.json`）中选择，指向其他仓库的条目只跟随一次。
  3. 插件清单（`.claude-plugin/plugin.json`、`.codex-plugin/plugin.json`）在控制面解析为审查摘要（`internal/capability`），只读不执行；这是 AGENTS.md"Agent 差异只在 Runtime Agent 适配层"的例外——摘要必须在登记时由控制面生成，安装方式的差异仍只在适配层（S2）。新版本经租户管理员确认（摘要中的环境变量都选择了密钥）后才成为当前版本。
  4. 下发方式存 `capability_assignments`（租户层 `project_id = ''`、项目层覆盖）；成员开关存 `instance_capabilities`；"可见 / 启用"的计算集中在 `domain`（全部组合的表驱动测试）。拉黑与解除拉黑只有租户管理员。
  5. 请求体上限按接口声明：OpenAPI 扩展字段 `x-max-body-bytes`（上传版本为 11 MiB），其他接口仍为 `http.max_body_bytes`。
- 影响：控制面需要能以 HTTPS 访问 Git 托管（企业内网 Git 若在私有地址段，当前不支持，需要时再加白名单配置）；包内容占用数据库空间，直到 M2 迁移。

## D-032 三作用域密钥：只写不读、实例所有者绑定、启动时按可用性注入 tmpfs 与环境变量；模型供应商引用密钥（2026-10-13，有效）

- 背景：G4 要求租户 / 项目 / 成员三个作用域的密钥（PRD §6.5），项目级与成员级密钥只注入有权的实例，明文不出现在接口、日志、审计中；模型供应商增加可用项目范围并改为引用密钥。实例容器根文件系统只读，og-init 只有 SETUID / SETGID（没有 CHOWN 与 DAC_OVERRIDE），家目录在持久卷上，不能放密钥。
- 决策：
  1. 类型：`env`（注入环境变量 `env_name`，同时写文件）、`file`（只写文件）、`api_key`（租户级，只供模型供应商引用，不能绑定）。环境变量名不能覆盖 `PATH`、`HOME`、`LD_PRELOAD` 等与 `OPENGENT_` / `T3CODE_` / `OG_` 前缀。
  2. 维护：租户级由租户管理员（可限定项目，空表示全部）；项目级由租户管理员或该项目的项目管理员；成员级由本人，且只有本人可见（租户管理员也看不到，与"成员私有"一致）。元数据可见范围按可用性：成员看到所在项目可用的租户级密钥与这些项目的项目级密钥，`api_key` 只对租户管理员可见。
  3. 绑定由实例所有者维护（新建时 `secret_ids` 或 `PUT /instances/{id}/secret-bindings`），只能绑定对该实例可用的密钥；每次下发配置时重新判定可用性（租户级密钥的项目范围变化、所有者离开项目后不再注入），跳过的密钥写入 `useInstanceSecrets` 审计。修改在重启后生效（PRD P0）。
  4. 注入：执行目标在 `/run/opengent/secrets` 挂载归 agent 所有的 tmpfs（0700、noexec）；og-init 以 agent 身份执行 `write-secrets` 整体替换其中的文件（0400），没有挂载时拒绝写入而不是退回持久卷；`env` 类型同时进入 T3 进程环境，并在模型供应商之后注入（成员可用自己的 Key 覆盖同名变量）。
  5. 模型供应商的 Key 保存为租户级 `api_key` 密钥（`model-provider-{type}`），供应商以 `secret_id` 引用；被引用的密钥不能撤销。旧数据在控制面启动时用主密钥重新加密迁移（幂等），`api_key_enc` 列在下一个版本删除。
- 放弃：og-init 以 root 写 tmpfs 再 chown（没有 CAP_CHOWN，加能力会扩大 root 进程的权限）；密钥写入家目录（持久卷，违反 PRD）；绑定由管理员维护（管理员不能管理他人实例的内部状态）。
- 影响：K8s 目标（M2）需要同样提供归 agent 所有的内存卷；Runtime 镜像约定 agent 的 uid 为 10001。

## D-031 Docker 出站隔离：每个实例一个内部网络 + 每节点一个出站代理容器，DNS 经 Docker 内置 DNS 转发到代理（2026-10-12，网络与重启策略已由 D-041 替代，其余有效）

- 背景：N2 把 Docker 目标的租户网络改为只能经出站代理出站（PRD §8.6.7）。需要确认 Node Agent 仍能经宿主机访问实例、实例的 DNS 能指向代理、代理能按来源地址区分实例。在 Docker 26（Linux）上实测：宿主机可以访问 `--internal` 网络中的容器、容器无外网路由；`--dns` 指向同一内部网络中的代理时，Docker 内置 DNS（127.0.0.11）会转发，且到达代理的查询来源是实例自身地址；根文件系统只读时 `/etc/resolv.conf` 也只读，og-init 无法改写。`enable_icc=false` 在 Docker 26 与 28 上都会同时挡住实例到代理的流量，且无法只放行代理（CI 的 Docker 28 上发现，OrbStack 不执行该限制）；不同内部网络之间互不可达，多宿主的代理不转发。
- 决策：
  1. 出站代理模式（Node Agent 默认）下每个实例一个内部网络 `og-{实例}-net`（网络中只有实例与代理，实例之间靠网络隔离而不是 icc），固定 /28 子网（地址池默认 10.213.0.0/16，起点按实例 ID 哈希），网关 `.1`，实例地址从前半段分配（`--ip-range`），代理固定为 `.14`；删除实例时删除其网络。开放模式仍是租户网络 `og-{租户}`（icc=false）：切换模式后旧实例在下次启动时重建到新网络（卷保留）。
  2. 每个节点一个出站代理容器 `opengent-egress`：接入外网网络 `opengent-egress-out`，并以固定地址 `.14` 接入每个实例网络；非 root、只保留 `NET_BIND_SERVICE`、根文件系统只读；`--proxy-ip auto` 按查询来源选择同网段的本机地址作为 DNS 应答。
  3. 实例 `--dns` 指向代理（经 Docker 内置 DNS 转发），并获得环境变量 `OPENGENT_EGRESS_PROXY`（CONNECT 端口，D-027）。Docker 目标只运行 standard 沙箱（G1），没有 gVisor 下内置 DNS 不可用的问题；K8s 在 M2 用 `dnsConfig` 直接指向代理。
  4. 策略文件由 Node Agent 写入：控制面按节点下发 `EgressPolicy`（实例 ID → 规则，内容摘要作为版本，规则变化时立即下发、另每 30 秒周期补发），Node Agent 换成容器地址后原子写入。Node Agent 以 systemd 运行时用宿主机目录，在容器中运行（Compose）时用与代理共用的命名卷。
  5. 开放模式（实例直接出站）只用于本地开发：需要 `OPENGENT_NODE_DEV=1`，否则 Node Agent 拒绝启动。宿主机侧补充防线：Node Agent 在宿主机上维护 nftables 表 `inet opengent`（`--host-firewall=nftables`，默认；需要 `nft` 与 `CAP_NET_ADMIN`，缺少时拒绝启动，`off` 显式关闭）。forward 链只放行"实例地址 . 其代理地址"集合中的流量（启用 br_netfilter 时同一网桥内的流量也经过 forward），其余进出实例地址池的转发一律丢弃；input 链丢弃实例主动连接宿主机的流量（内部网络的容器可以经网关地址访问宿主机上的 SSH、数据库等端口，测试主机上实测可达）。优先级 `filter - 10`，不依赖 Docker 的规则，策略文件更新时一起原子替换。
  6. 代理容器与外网网络命名为 `opengent-egress` / `opengent-egress-out`，并且只管理带 `opengent.egress` 标签的同名容器，避免误删宿主机上手工创建的容器。
- 放弃：每租户一个内部网络并开启 icc（同租户的实例可以互访，违反成员私有）；保留 icc=false 并在宿主机 iptables 中放行代理（Node Agent 需要宿主机网络命名空间与 NET_ADMIN，且依赖 iptables / nftables 后端）；og-init 改写 resolv.conf（只读根文件系统下不可行）；绑定挂载生成的 resolv.conf（Node Agent 在容器中运行时宿主机路径不可得）。
- 影响：节点需要能拉取出站代理镜像。平台组件镜像发布到 `registry.cn-hangzhou.aliyuncs.com/opengent/{server,gateway,node,egress}:{版本}`（每个组件一个仓库，2026-10-12 确认），由 CI 工作流 `images` 发布；Node Agent 默认拉取同版本的 `egress:{版本}`（开发构建为 `latest`），`--egress-image` 可覆盖。

## D-030 活跃度：Gateway 记录访问时间，Runtime Agent 以只读会话读取 T3 编排状态并扫描终端前台进程（2026-10-12，有效）

- 背景：L2 需要 PRD §5.3.1 的条件 1（WebSocket 连接）、2（进行中的回合）、3（待处理的权限确认）、4（终端前台进程）。计划中的风险：读取 T3 编排状态依赖其内部接口。
- 决策：
  1. 条件 1：Gateway 在每个经过鉴权的实例请求时（同一实例 30 秒内只记录一次）、WebSocket 连接期间每 30 秒与断开时，更新 `agent_instances.last_active_at`（只前移）。多副本 Gateway 各自写入，不需要共享连接计数。
  2. 条件 2、3：Runtime Agent 经 og-init 以 agent 身份执行 `t3 auth session issue --scope orchestration:read` 获得只读会话（24 小时，失效时重新签发），读取 T3 的 `GET /api/orchestration/shell`：`activeRunId` 非空的线程计为进行中的回合，`pendingRuntimeRequest` 的最早创建时间作为待处理确认的起点。只用 T3 已发布的 HTTP 契约（`x-t3-orchestration-protocol: 2`），不改 T3。
  3. 条件 4：Runtime Agent 扫描 `/proc`，统计 agent 用户在伪终端上、属于前台进程组且不是交互式 shell 的进程。
  4. 控制面经 `GET /v1/activity`（只对平台证书开放）按需查询，只在实例按访问时间已经空闲时才查询（L3）；读取编排状态失败时 `known=false`，控制面按"活跃"处理，宁可不休眠也不误休眠。
- 放弃：Runtime Agent 订阅 T3 的 WebSocket 编排事件（需要实现 T3 的 RPC 协议，变化面更大）；Gateway 集中统计连接数（多副本时需要共享状态）。
- 影响：T3 的 shell 快照字段或协议版本变化时，适配集中在 `internal/runtimeagent/activity.go`，并纳入版本验证门禁。

## D-029 生命周期策略：五层保存、按字段合并，按写入者限定可写字段与上限（2026-10-12，部分修订，删除宽限默认改为 0h 见 PRD v1.55）

- 背景：G2 实现 PRD §5.3.6 的六级合并（平台默认 < 租户 < 项目 < 执行目标 < 实例规格 < 实例）与成员可调范围（PRD v1.21、plan-m1b 第六节第 4 项）。PRD 同时说"项目管理员可以在租户允许的范围内为本项目设置不同的存活时间（例如压测项目设得更长）"，范围的含义需要落到规则上。
- 决策：
  1. 平台默认值在代码中（存活时间 120 分钟、成员可调、保持唤醒上限 49 小时、删除宽限 24 小时等）；租户、项目、执行目标、实例规格、实例五层各至多一份，保存在 `lifecycle_policies`（RLS）。合并按字段进行，下层设置的字段覆盖上层，并记录每个值的来源层级供"生效策略预览"展示。
  2. 写入者：租户管理员可以在租户、项目、执行目标、实例规格层设置平台范围内的任意值（"压测项目设得更长"由租户管理员完成）；项目管理员只能在本项目设置存活时间、保持唤醒上限与成员是否可调整，数值不超过租户的生效值（"租户允许的范围"），这类记录标记为 `bounded`，合并时也会被封顶，租户后来调低时同样生效；实例层（所有者或管理员）只能设置存活时间，不超过上级生效值，且需要上级允许成员调整。上级为"不自动休眠"时实例层可设任意时长；上级为有限值时实例层不能设为"不自动休眠"。
  3. 立即生效的字段：存活时间（L3 空闲休眠）、保持唤醒上限、成员能否钉住（`member_pin_allowed`，默认否）、删除宽限期；其余（休眠宽限、待处理审批、回收相关）先保存与展示。
- 放弃：项目管理员的设置也可超过租户值（与"租户允许的范围内"矛盾）；把策略存为各资源表上的 JSON 列（无法统一查询与审计）。
- 影响：Admin Web 的生命周期策略页与实例设置使用 `/lifecycle-policies` 与 `/lifecycle-policies:effective`；成员钉住在策略允许时开放。

## D-028 TypeScript SDK：自写资源层包装 openapi-fetch，错误码由 OpenAPI 枚举生成，TypeScript 固定 5.9（2026-10-12，有效）

- 背景：K1 提前实现 TypeScript SDK（`sdk/typescript`，AGENTS.md §7），供 Admin Web（W 系列）与对接方使用。openapi-fetch 的调用形式是 `client.GET("/instances/{instance}", …)`，AGENTS 要求按 tag 分命名空间、方法名来自 operationId。
- 决策：
  1. 生成层：`openapi-typescript` 生成 `paths` 类型；`scripts/gen-operations.mjs` 生成"命名空间 → 方法 → 路径与方法"表。方法名取 operationId 去掉资源名词（完整的词），为空或冲突时保留 operationId；只收录 JSON 响应的接口，事件流与二进制由手写封装提供。封装层的参数统一为 `{ path, query, body, headers, signal }`，类型从 `paths` 推导，底层调用 openapi-fetch 的 `request()`。
  2. 错误码：openapi.yaml 增加 `ErrorCode` 枚举（`ErrorBody.code` 仍为 string，旧客户端兼容新错误码），Go 测试校验它与 `errs` 中登记的错误码一致；SDK 的 `ErrorCodes` 常量由它生成。
  3. TypeScript 固定 5.9：openapi-typescript 依赖 TypeScript 编译器的 JS API，t3code catalog 中的 TypeScript 7（原生实现）不提供；pnpm 的 overrides 不作用于 peer 依赖。其余版本跟随 t3code catalog（vite-plus 1.0.0、pnpm 11.10）。
  4. 契约用例放在 `sdk/testdata/contract.json`，按 operationId 描述调用与期望，三种 SDK 共用；TypeScript 的运行器在 CI 的 e2e 任务中对 Compose 环境执行。
  5. 版本 `1.0.0-alpha.0`，暂不发布（发布只在 CI 中进行，凭据由用户配置）。
- 影响：方法名在首次发布前可以调整，发布后随 operationId 一起冻结；Go / Python SDK（M5）复用同样的命名规则与契约用例。

## D-027 出站代理：Go 实现、策略文件热加载、解析结果二次判定、增加 CONNECT 端口（2026-10-12，有效）

- 背景：N1 用 Go 实现 `opengent-egress`，替代 M0 的 Node.js 原型（PRD §8.6.7，research-t3code-poc 4.6）。PRD 要求非 HTTP 协议"按 IP / CIDR + 端口规则转发"，但实例只接入内部网络、DNS 引流只能把域名指向代理，透明端口上取不到 SSH 等协议的目标；PRD 同时明确不做透明代理重定向。
- 决策：
  1. 代理是一个无状态的二进制：DNS（UDP / TCP）、按端口的透明转发（TLS SNI / HTTP Host）与 HTTP CONNECT 端口。DNS 解析使用 `golang.org/x/net/dns/dnsmessage`（已在依赖图中），不引入新的 DNS 库。
  2. 规则来自本地策略文件（来源地址 → 实例与规则），每 5 秒检查并原子替换；文件由 Node Agent 写入（N3），代理不直接连接控制面，减少它的权限与依赖。加载失败保留上一份规则。
  3. 域名放行后对解析结果再判定：元数据地址永不放行，私有地址段只有 CIDR 规则显式覆盖才放行，以防 DNS 重绑定到内网；只使用 IPv4。
  4. 非 HTTP 协议通过 CONNECT 端口显式使用代理（`HTTPS_PROXY`、SSH `ProxyCommand`），目标为域名时按域名规则、为 IP 时按 CIDR + 端口规则；透明端口上无法识别的协议直接拒绝。
  5. 拦截记录先写结构化日志，N5 再接入上报与保存。
- 放弃：透明代理（TPROXY / nftables 重定向，PRD 已排除，且 gVisor 下不可用）；按域名分配虚拟 IP（需要代理拥有 NET_ADMIN 并管理地址池）。
- 影响：N2 需要为实例设置代理的 CONNECT 地址（例如环境变量），并在实例镜像中提供 SSH 的 ProxyCommand 示例；PRD 中"非 HTTP 协议按 IP / CIDR + 端口规则转发"在实现上是"经 CONNECT 端口"。

## D-026 实例事件流：触发器写事件表并 NOTIFY，进程内 LISTEN 分发，按 seq 续传（2026-10-12，有效）

- 背景：K2 需要 `GET /events/stream` 推送实例状态变化（PRD §6.4、§7.4、11.2 C1 / C2），要求 1 秒内送达、跨租户不可见、断线可续传。改变实例状态的代码分布在 API、控制器、宽限期清除、策略停止等多处。
- 决策：
  1. 在 `agent_instances` 与 `operations` 上建触发器，相关字段变化时写入 `instance_events`（带 RLS，主键为自增 `seq`，即 SSE 事件 ID）并 `pg_notify('og_events', 事件 JSON)`。触发器与业务写入在同一事务中，只有提交的变化才会广播，也不会因为某个代码路径忘记发事件而漏发。
  2. 控制面通过 `internal/pubsub` 的 `Bus` 接口订阅（AGENTS.md §3.4；默认实现 PostgreSQL LISTEN/NOTIFY，用一条专用连接监听并在进程内分发）。订阅者过慢或监听连接中断时关闭订阅，客户端重连后从事件表续传，不依赖 NOTIFY 的可靠性。
  3. 可见范围在控制面按事件中的租户、项目、所有者过滤，与实例列表一致；续传先订阅再读积压，按 seq 去重。
  4. 事件保留 24 小时，控制面每 10 分钟清理（平台作用域的系统维护，不写审计）；超出保留期或积压超过 1000 条时发送 `resync`。
  5. 目前只实现 PostgreSQL 一种 `Bus`；Redis / NATS 实现与 `OPENGENT_PUBSUB_DRIVER` 配置在多副本部署需要时加入。
- 放弃：在各 service 中显式发布事件（容易漏发，且需要处理事务回滚后的"幽灵事件"）；只用 NOTIFY 不落表（无法续传）。
- 影响：L4 访问唤醒与客户端（M3）通过该事件流获取唤醒进度；SDK（K1）封装断线重连。

## D-025 休眠、唤醒、重启复用停止与启动阶段；补充三条失败边；休眠实例的停止同步完成（2026-10-12，有效）

- 背景：L1 实现 `:hibernate`、`:wake`、`:restart`（PRD §5.2.1、§5.3.2、§5.3.3）。PRD 状态图没有画出这三个过渡状态在节点失联、拉起失败时的去向；`hibernated → stopped` 是直接边，没有 `stopping`。
- 决策：
  1. 休眠复用停止阶段（下发 StopInstance，优雅停止后释放计算资源，卷保留），结束于 `hibernated`；唤醒复用启动阶段（EnsureInstance → 下发配置 → 等待就绪）；重启依次执行两者，全程保持 `restarting`。M1b 的 Docker 目标上休眠与停止对节点的指令相同，区别只在平台状态（休眠可被访问唤醒，停止不会）。T3 Runtime 的排空（R6）随客户端改造提供。
  2. 增加 `hibernating → failed`、`waking → failed`、`restarting → failed`，与 D-021 的两条失败边一致：失败时实例转 `failed` 并记录原因，可重试。
  3. 停止休眠的实例不再下发节点指令，同步转为 `stopped`（操作直接 `succeeded`）；停用租户等策略停止同样处理。休眠过程中收到停止要求时，休眠完成后立即转为 `stopped`。
  4. `hibernated` 不计入运行配额，唤醒（含 `:keep-awake` 触发的唤醒）与启动一样检查运行相关配额。
  5. `:pin` 暂时只允许项目管理员与租户管理员；PRD 中"策略允许下由成员钉住"随生命周期策略（G2）提供。
- 影响：L4 访问唤醒复用 `:wake` 的同一路径；空闲休眠（L3）复用 `:hibernate`。

## D-024 品牌素材存放在 PostgreSQL 并公开读取；API 请求体统一限制大小（2026-10-12，有效）

- 背景：G6 的租户与平台品牌需要 Logo（浅色 / 深色两版，PRD §6.8.5、§10.2.12）。M1b 还没有对象存储（Skill 包同样先存 PostgreSQL，M2 迁移，见 plan-m1b 第六节）；登录页在认证前也要显示品牌；控制面此前没有任何请求体大小限制。
- 决策：
  1. 品牌素材存入 `brand_assets`（`bytea`，单个不超过 256 KiB，只接受 PNG、JPEG、WebP，按内容嗅探校验类型；不接受 SVG，因为素材公开读取而 SVG 可以携带脚本）。`tenant_id` 为空表示平台素材。
  2. 素材不可变（应用角色没有 UPDATE 权限），内容变化时上传新素材、得到新 ID；`GET /brand-assets/{asset}` 公开读取，返回 `immutable` 缓存头、`nosniff` 与 `default-src 'none'` 的 CSP。RLS 对读取放行，写入只允许本租户作用域（或平台作用域写平台素材）。
  3. 上传接口使用 JSON + Base64，与其他接口一致，不引入 multipart。
  4. 控制面所有 API 的请求体默认上限 1 MiB（`http.max_body_bytes`），超过返回 `413 PAYLOAD_TOO_LARGE`。
- 放弃：Logo 只填外部 URL（私有化环境常常无法访问外网，且会泄露访问者信息给第三方）；素材需要认证读取（`<img>` 无法携带 Bearer 令牌，登录页也需要品牌）。
- 影响：被替换的旧素材暂不清理（体积很小）；M2 引入对象存储时与 Skill 包一起迁移。

## D-023 实例访问的两层鉴权：票据入库、og_gw 由 Gateway 签名；M1a 允许来自实例自身来源的 Cookie 写请求（2026-10-11，有效；第 3 条已废弃，见 D-038）

- 背景：C3 实现 PRD §7.3 / §7.7 的平台层凭据：`X-OpenGent-Authorization`、`og_ticket`（60 秒一次性）、`og_gw`（host-only、绑定实例），以及"只有 Cookie 时状态变更请求被拒绝"。M1a 已确认使用**未改造**的 T3 Web（由实例自身提供页面），它兑换配对凭据与调用 RPC 都是同源 POST，无法附加平台请求头。
- 决策：
  1. 一次性票据由控制面签发并存入 `gateway_tickets`（只存哈希，绑定实例与签发时的登录会话），Gateway 用一条 `UPDATE … WHERE used_at IS NULL AND expires_at > now() RETURNING` 原子兑换；票据只用于 WebSocket 升级与 `/_og/session`。
  2. `og_gw` 由 Gateway 签发与校验：内容为实例、用户、登录会话与过期时间，用从平台签名密钥派生的 HMAC 密钥签名（多副本共用）；每次使用都校验登录会话未吊销、用户未停用、仍是所有者与项目成员；剩余不足一半时续期。
  3. 只有 Cookie 的状态变更请求：M1a 只接受 `Origin` 与实例自身地址完全一致（且 `Sec-Fetch-Site` 为 same-origin 或缺省）的请求，其他来源一律拒绝，包括其他实例与平台域名。这保留了该规则要防的跨实例 CSRF；用户于 2026-10-11 确认。客户端在 M3 改造为平台模式后（请求带平台头），恢复为 PRD 的严格规则。
  4. `:connect` 与票据只对实例所有者签发：管理员能看到实例但不是所有者时返回 403，看不到时 404（Break-glass 为 P1）。配对凭据只出现在响应中，审计只记录配对 ID。
- 放弃：严格规则 + 脚本客户端验收（M1a 无法用 T3 Web 对话）；票据也由 Gateway 自行签名（无法保证"只能使用一次"）。
- 影响：plan-m1a 的完成标准"通过 T3 Web 对话"按本条在 M1a 可行；M3 的客户端改造需要同时收紧该例外。

## D-022 模型供应商：租户级每种类型一条，控制面下发与 Agent 无关的条目，Runtime Agent 适配层生成各 Agent 的配置（2026-10-11，部分修订，默认改由内置模型网关提供见 D-123 / D-137）

- 背景：B6 要让实例中的 Claude Code 与 Codex 使用租户配置的模型供应商，并让 T3 的模型选择器只列出供应商提供的模型（PRD §6.5、R7）。各 Agent 的配置方式不同：Claude Code 读 `ANTHROPIC_*` 环境变量，Codex 读 `~/.codex/config.toml` 中的 provider 定义与 `env_key`，T3 读 `settings.json` 的 `providerInstances.<driver>.config.customModels`。
- 决策：
  1. `model_providers` 为租户级，每种类型（`anthropic` 供 Claude Code、`openai` 供 Codex）最多一条，对租户内全部项目可用；API Key 用 D-018 的信封加密，用途绑定租户与供应商 ID，接口只返回末 4 位。按项目限定与三作用域密钥在 M1b。
  2. 控制器在配置阶段向 Runtime Agent 下发与 Agent 无关的 `model_providers`（类型、Base URL、明文 Key、模型列表），同一操作的重试复用同一份配置，每次实际下发写一条 `useModelProviderKeys` 审计。
  3. Runtime Agent 的适配层（`internal/runtimeagent/adapter/<agent>`，AGENTS.md §3.2）生成环境变量与配置文件：密钥只进入 T3 进程环境，写入家目录的文件只引用环境变量名；`settings.json` 只合并平台托管的 `providerInstances` 字段，保留 T3 的其他设置；删除或替换供应商后，旧的托管配置会被清理。
  4. 修改供应商对运行中的实例在下次启动时生效（PRD §6.5：P0 要求重启）。
- 放弃：控制面直接生成各 Agent 的配置文件（Agent 格式差异会进入控制面）；把 Key 写入 `config.toml` 或 `settings.json`（违反"密钥不写入持久卷"）。
- 影响：平台模式下隐藏 T3 内置的官方模型属于私有镜像改造（C 系列，M3）；当前模型选择器同时显示官方模型与供应商模型。

## D-021 实例生命周期：operations 记录 + River 任务轮询推进；控制面经 Gateway 的 NodeControlService 访问节点（2026-10-11，有效）

- 背景：B5 需要把 API 的生命周期请求异步执行（PRD §6.4），并向节点下发指令、访问实例内 Runtime Agent。Tunnel Hub 在 Gateway 中（D-019），控制面不直接持有节点连接；节点的执行结果经 Hub 到达 Gateway 进程中的 NodeService。
- 决策：
  1. API 在一个事务中校验状态矩阵（`domain.CheckAction`）与三级配额、改变实例状态、写入 `operations`，并用 River 的 `InsertTx` 在同一事务中放入任务（River 是 AGENTS.md §3.4 选定的队列，B5 首次接入）。部分唯一索引保证同一实例只有一个进行中的操作。
  2. 控制器（River worker）按阶段推进操作：调度 → 下发 EnsureInstance → 下发配置（PUT /v1/config）→ 等待就绪；停止、删除、清除同理。下发给节点的 `operation_id` 编入发送次数（`op_x.N`），NodeService 只把当前这一次的结果写回 `operations`，控制器以 `JobSnooze` 轮询（默认 1 秒），不需要 Gateway 回调控制面。每个阶段幂等，失败按次数重发，超过 3 次置 Failed 并记录原因码；清除不会失败，节点恢复后继续。
  3. Gateway 新增 NodeControlService（`SendControl`、`Dial`，mTLS，只接受平台组件证书 `opengent://platform/*`，节点证书即使由同一 CA 签发也被拒绝），控制面以 `tunnel.control_addr` 访问；`Dial` 复用数据流适配器，控制面经它访问实例内 Runtime Agent 的 7444 端口。同进程时 `tunnel.Hub` 直接满足同一接口（`tunnel.NodeControl`）。
  4. 停用租户、归档项目、移出项目成员、停用成员时，在同一事务中把相关实例的期望状态置为 stopped 并开始停止；过渡中的实例在当前操作完成后由控制器补做停止。
  5. 状态图补充两条边：`provisioning → failed`（拉镜像、建卷失败）与 `stopping → failed`（节点失联导致停止失败），PRD §5.2 未画出它们的去向。M1a 使用平台内置实例规格（small-1c2g、standard-2c4g、large-4c8g），租户自定义规格在 M1b。
- 放弃：Gateway 在收到节点结果后回调控制面或直接写 River 任务（多一条内部通道或让 Gateway 依赖队列，轮询的延迟在可接受范围内）；控制面也承载一个 Hub 直连节点（与 D-019 相悖）。
- 影响：多 Gateway 副本时控制面需要按 `node_id → gateway` 选择 NodeControlService 地址（PRD §7.5 的 Redis 映射，M2）；当前单 Gateway 只配置一个地址。休眠、唤醒、重启、升级、快照、重建在后续阶段沿用同一控制器。

## D-020 实例内控制采用"平台推送"：Runtime Agent 开放 mTLS 控制端口，og-init 以目标用户身份完成特权之外的操作（2026-10-11，有效）

- 背景：B4 需要下发配置与模型 Key、代签配对凭据、上报就绪。接口初稿（plan-api-and-data-model 第 3 节）是 Runtime Agent 经节点隧道主动拉取（GetDesiredConfig / FetchSecrets / ReportReady），这要求实例具备到控制面的出站通道与实例身份证书。D-011 已确定实例只有入站（经 Runtime Agent）。
- 决策：
  1. Runtime Agent 监听两个 mTLS 端口：7443 转发到 T3（回环 3773），7444 为控制 API（`PUT /v1/config`、`POST /v1/pairing`、`POST /v1/sessions:revoke`、`GET /v1/status`）。只接受平台 CA 签发的客户端证书；配置、签发、吊销只允许平台组件证书（URI `opengent://platform/*`，`pki.IssuePlatformClient`），节点证书只能查询状态。控制面经 Tunnel Hub 的 OpenStream 访问这些端口，就绪状态由控制面查询 `/v1/status` 获得。
  2. og-init 只有 CAP_SETUID / CAP_SETGID，没有 CAP_DAC_OVERRIDE / CAP_CHOWN / CAP_KILL：家目录写入、T3 CLI 调用、向子进程发信号都以 og-init 重新执行自身（`write-files` / `signal`）并切换到目标用户完成；init.sock 对所有人可连接，授权依据是 SO_PEERCRED 给出的对端 uid（只允许 og-runtime）。密钥只经套接字进入 og-init 内存与 T3 进程环境，不落盘、不进入进程参数与日志；T3 启动时打印的凭据行由 og-init 过滤（私有镜像去掉该输出之前）。
  3. M1a 中 Runtime Agent 的服务端证书由进程启动时自签生成，客户端不校验它：安全边界是 Runtime Agent 对客户端证书的校验与租户网络隔离（icc=false）。由平台签发实例证书在后续阶段提供。
- 放弃：Runtime Agent 主动拉取（需要实例出站通道、节点侧代理与实例证书，M1a 收益不大）；给 og-init 加 CAP_KILL / CAP_DAC_OVERRIDE（扩大 root 在容器内的能力，与加固基线相悖）。
- 影响：plan-api-and-data-model 第 3 节的 Runtime Agent 接口按本条改为推送模型（B5 / B6 接入时同步修订）；Docker 节点新增 `--subnet-pool`，为租户网络分配固定地址池中的 /24，避免 Docker 默认地址池与宿主机所在网段冲突。

## D-019 Tunnel Hub 由 Gateway 承载，节点事件经共享的 NodeService 写库（2026-10-11，有效）

- 背景：B1 交付了隧道库，承载位置留待后续任务；B2 需要把节点心跳与能力写入数据库。
- 决策：按 PRD §7.5（多 Gateway 副本、Redis 记录 `node_id → gateway_pod`）与计划 C1，Tunnel Hub 运行在 Gateway 进程中；控制面只提供注册服务（用注册令牌换节点证书）。节点事件的处理逻辑实现为 `service.NodeService`（`tunnel.NodeHandler`），Gateway 以应用角色连接 PostgreSQL 并复用它，不另设一层控制面回调。两者共用平台内部 CA 文件：控制面签发首张证书，Hub 负责轮换。节点状态不存储，按最后心跳时间计算（宽限 2 分钟），因此不需要后台扫描任务。
- 放弃：Hub 放在控制面（与多副本 Gateway 的设计相悖，数据流会多绕一跳）；Gateway 经 HTTP 回调控制面上报节点事件（多一个内部接口，收益不大）。
- 影响：Gateway 需要数据库连接与 CA 私钥；控制面向节点下发指令（B5）、移除节点时断开在线会话，需要控制面到 Gateway 的内部通道，在 C1 / B5 中实现。

## D-018 密钥信封加密：每个密钥独立的数据密钥，主密钥来自配置（2026-10-11，有效）

- 背景：A6 首次需要保存密钥（租户 SSO 的 Client Secret）；AGENTS.md §3.6 要求信封加密、只写不读。完整的密钥管理（三作用域、实例拉取）在 M1b。
- 决策：`internal/secret` 为每个密钥生成 AES-256-GCM 数据密钥，数据密钥再用主密钥（`secrets.master_key`，32 字节）以 AES-256-GCM 包装，与密文一起存放；加解密都以用途（如 `tenant_sso:<租户 ID>`）作附加认证数据，密文不能挪到别的记录上使用。API 只返回末 4 位；未配置主密钥时，保存密钥的接口返回 `UNAVAILABLE`。
- 放弃：直接用主密钥加密每个密钥（轮换主密钥需要重新加密全部数据）；在 M1a 接入外部 KMS（私有化部署不一定具备，后续可把主密钥换成 KMS 包装）。
- 影响：主密钥丢失后已保存的密钥无法解密，部署文档需强调备份；轮换主密钥时只需重新包装数据密钥（工具在 M1b 提供）。

## D-017 平台可以保存快照密文，但不保存明文、不解析内容（2026-10-11，有效）

- 背景：PRD §5.3.7 要求 P0 快照把 `/home/agent`、`/workspace`（含线程事件日志、Agent CLI 会话记录）存入平台对象存储，用于重建与恢复；而 AGENTS.md §3.6 原红线是"平台不保存会话正文、Workspace 文件"，二者冲突。
- 决策：保留 P0 快照能力，红线改为"平台不保存明文、不解析内容"。快照在实例侧（Runtime Agent / Node Agent）打包并用实例级数据密钥信封加密，上传的只有密文；控制面只保存被封装的数据密钥，恢复时把解封后的数据密钥下发给目标实例，由实例侧解密。控制面进程、数据库、日志、审计与队列中都不出现快照明文；对象存储按租户隔离前缀。
- 放弃：（1）快照只存实例侧或租户自有存储——节点故障、更换执行目标时无法恢复，P0 的重建能力要降级；租户自带 S3 仍保留为 P2。（2）平台侧解密后再处理（如去重、扫描）——会让控制面接触明文。
- 影响：平台理论上可以通过解封数据密钥并下载快照还原明文，因此数据密钥的解封必须写审计，且只发生在恢复流程中；快照内可能含有 `/home/agent` 下的持久凭据（如 `gh auth login`），打包前的凭据扫描与剔除在快照阶段设计。PRD 4.2、5.3.7、13.2 与 AGENTS.md §3.6 已同步。

## D-016 邀请邮件在事务提交后同步发送；后端文案用 go-i18n（2026-10-11，有效）

- 背景：A8 需要发送邀请邮件，邮件中含一次性邀请令牌；River 原计划在 B5 首次需要异步任务时接入。
- 决策：邮件在业务事务提交后、请求返回前同步经 SMTP 发送（超时 15 秒），失败不回滚邀请，响应中以 `email_sent` 告知，管理员可重新邀请。令牌只出现在内存与邮件中，不写入任何队列表；邀请链接把令牌放在 URL 片段（`#token=`）里，不进入服务器访问日志与 Referer。后端文案（错误 message、邮件、站内通知）用 `nicksnyder/go-i18n/v2`，按 AGENTS.md §5 放在 `internal/i18n/locales/*.toml`。
- 放弃：经 River 或发件箱表异步发送（令牌会以明文落库，除非先实现信封加密）。
- 影响：SMTP 慢时邀请请求随之变慢；需要可靠重试的通知（例如实例回收提醒）在 B5 引入 River 后走队列，且队列参数中不放令牌。

## D-015 节点隧道：gRPC 控制流 + 每条数据流一个 gRPC 流，平台内部 CA 签发节点证书（2026-10-11，有效）

- 背景：PRD §7.5 要求一条 mTLS 隧道承载控制消息与多条数据流；M1a 计划第五节把隧道列为最大风险，建议先做最小实现。
- 决策：控制通道是 `TunnelService.Connect` 双向流；每条到实例端口的数据流是独立的 `OpenData` 流（Hub 经控制通道发 `OpenStream`，节点回连），由 HTTP/2 在同一连接上多路复用，不再自建 yamux 帧。平台内部 CA 用 ECDSA P-256，节点证书 30 天，剩余不足三分之一时经 `RenewCertificate` 轮换；节点身份写在证书 CN 与 URI SAN（`opengent://node/<节点 ID>`）中。注册用一次性令牌 + CSR（私钥不离开节点），节点在拿到平台 CA 之前凭安装命令中的 CA 指纹校验注册服务。断线重连为 1 秒起、上限 30 秒的带抖动指数退避。
- 依赖：`google.golang.org/grpc`、`google.golang.org/protobuf`；代码生成用 `buf` 与 `protoc-gen-go(-grpc)`，以 `go tool` 固定版本。
- 放弃：yamux（需要自己处理流控与帧格式，gRPC 已经提供）；WebSocket 隧道（需要自定义多路复用协议）。
- 影响：数据流的 `net.Conn` 不支持读写超时（超时由上层 context 控制）；Hub 的部署位置（Gateway 进程内，C1）与控制面到 Hub 的调用路径（B5 / C1）在对应任务中确定。

## D-014 Access Token 用 Ed25519 签名，Refresh Token 按登录会话族轮换（2026-10-11，有效）

- 背景：PRD §6.2 要求 15 分钟 JWT + 30 天可吊销、可轮换的 Refresh Token；Gateway（C3）也要校验平台 Access Token。
- 决策：Access Token 用 EdDSA（Ed25519）签名，头部带 `kid`，Gateway 只需公钥；控制面每次请求再查一次登录会话与用户状态，使登出、注销设备、停用账号立即生效。Refresh Token 为不透明随机串，只存 SHA-256；每次刷新写一行新会话（同一次登录共享 `family_id`），已轮换的令牌在 30 秒宽限期外被重放时吊销整次登录。Web 端经 `__Host-og_refresh`（HttpOnly、SameSite=Strict）下发，桌面端与命令行在请求体中取得。登录限流按来源 IP 在进程内计数，账号锁定计数存数据库。
- 放弃：HS256（Gateway 需要共享密钥，泄露面更大）；纯无状态校验 Access Token（吊销要等 15 分钟过期）。
- 影响：签名密钥由 `OPENGENT_AUTH__SIGNING_KEY` 配置，未配置时临时生成（仅限本地开发）；多副本部署时登录限流按副本独立计数，需要全局限流时再接入 Redis（§3.4）。

## D-013 T3 Code 使用私有镜像仓库，而不是 GitHub Fork（2026-10-11，有效）

- 背景：GitHub 不允许公开仓库的 Fork 设为私有，OpenGent 对 T3 的改造需要保密。
- 决策：`opengent7/t3code` 为私有仓库，`main` 是 OpenGent 开发分支，`upstream/main` 与标签由 `scripts/sync-t3code-upstream.sh` 从上游同步；仓库关闭 GitHub Actions，避免触发上游工作流。
- 放弃：在镜像仓库中用定时 Action 自动同步（`GITHUB_TOKEN` 不能推送修改工作流文件的提交，上游工作流也会被触发）。
- 影响：同步改为手动执行（与 PRD §11.6"每月合并一次"一致）；早期创建的公开 Fork 改名为 `t3code-public-fork`，确认后删除。

## D-012 实例出站采用"内部网络 + DNS 引流 + SNI 判定"（2026-10-10，默认内部网络已由 D-041 替代，其余有效）

- 背景：PRD 要求出站默认拒绝 + 白名单，且 L1（runc）与 L2（gVisor）都要适用。
- 决策：实例只接入无外网路由的内部网络；DNS 直接指向出站代理，白名单域名应答为代理地址；代理按 SNI / Host 再次核对后转发。
- 理由：不需要在实例网络命名空间里配置 iptables，gVisor 下同样有效；M0 原型验证了拦截与放行（`research-t3code-poc.md` 4.6）。
- 放弃：透明代理 + iptables 重定向（gVisor 用户态网络栈绕过宿主 iptables）；显式 `HTTPS_PROXY`（部分工具不遵守）。

## D-011 实例入站由实例内 Runtime Agent 转发（2026-10-10，有效）

- 决策：T3 Runtime 只监听沙箱内回环；同一容器内的 Runtime Agent 监听容器网卡地址的 mTLS 转发端口。
- 理由：gVisor 下宿主侧与边车容器都访问不到沙箱内回环（M0 实测）。L1 与 L2 统一一种方式。

## D-010 配对凭据由 og-init 代签，取消 Runtime Agent 保管管理会话（2026-10-10，有效）

- 理由：T3 home 归 `agent` 所有，成员本人即可签发管理会话，T3 权限范围对成员不构成边界；安全边界在 Gateway。`og-runtime` 不执行 `agent` 可控文件，防止成员提权拿到平台凭据。

## D-009 T3 Code 私有镜像基线锁定 main 固定提交（2026-10-10，有效；后续基线同步规则见 D-140）

- 决策：使用带 npm 制品的 nightly 标签（当前 `v0.0.46-nightly.20261010.2922`），正式标签发布后切换。
- 理由：v0.0.45 缺少浏览器标签页、细分权限范围与 `pairing create --scopes`。

## D-008 L2 沙箱使用 gVisor 默认 systrap 平台（2026-10-10，有效）

- 理由：在虚拟机（嵌套虚拟化）上 KVM 平台构建慢 135%，systrap 为 +29%（M0 实测）；裸金属上另行测量。

## D-007 对外 SDK 提供 Go / Python / TypeScript，从 OpenAPI 生成（2026-10-10，有效）

- 决策：生成层 + 手写封装层；Go 用 oapi-codegen，Python 用 openapi-python-client，TypeScript 用 openapi-typescript + openapi-fetch；三者同版本发布。Admin Web 直接使用 TypeScript SDK。
- 理由：接口描述是唯一事实来源，SDK 与 Admin Web 共用生成结果，避免多处维护。

## D-006 Admin Web 与 T3 Code 前端同栈（2026-10-10，有效）

- 决策：React 19、Vite+、Tailwind CSS v4、shadcn/ui（Base UI）、TanStack Router；服务端状态用 TanStack Query。
- 理由：与用户客户端视觉统一、可共享组件与设计令牌；Admin 是 REST CRUD 场景，不强制使用 Effect。

## D-005 多租户隔离：tenant_id + PostgreSQL 行级安全（2026-10-10，有效）

- 决策：所有租户表带 `tenant_id`，应用层从上下文注入，RLS 兜底；跨租户访问返回 404。
- 理由：多租户 SaaS 为主，代码缺陷导致的跨租户泄露是最严重的风险，需要数据库层兜底。

## D-004 Redis 与 MQ 按需引入，PostgreSQL 是唯一必需依赖（2026-10-10，有效）

- 决策：任务队列用 River（PG），事件广播用 LISTEN/NOTIFY，锁用 advisory lock；Gateway 多副本时必需 Redis；MQ 只考虑 NATS JetStream。
- 理由：单机 / Compose 部署保持最少依赖；业务代码只依赖抽象接口，规模化时切换实现。

## D-003 数据访问用 sqlc + pgx，迁移用 goose，不使用 ORM（2026-10-10，有效）

- 理由：类型安全且 SQL 可见，便于审查 `tenant_id` 条件与 RLS；避免 ORM 隐藏查询。

## D-002 对外 API spec-first，oapi-codegen 生成 Gin 接口（2026-10-10，有效）

- 理由：OpenAPI 同时驱动服务端、Admin Web 与三种 SDK；禁止出现 spec 外的路由。

## D-001 后端使用 Go + Gin + PostgreSQL（2026-10-10，有效）

- 理由：K8s 生态（client-go、controller-runtime）、Docker SDK、SSH 库成熟；单二进制易部署；控制面、Gateway、Node Agent、Operator、Runtime Agent 共用一个 Go 模块。
