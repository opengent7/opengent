# 7 层验证体系与双循环产品推进计划（D-144：Code Track × Runtime / Sandbox / Eval）

> 状态：已完成
> 最后核对：2026-12-13（基线提交 118fece6；M0–M5、Track C1–C4 与真实 3 节点 k3s + Docker 20/20 连续 Gate B 验收全部完成，默认 `promotion_requires` 切换为 `["selfcheck", "gate_b"]` 并按 `docs/README.md` §五归档）
> 关联代码：`Makefile`、`scripts/harness-audit.mjs`、`scripts/deadcode-report.mjs`、`.github/workflows/harness-weekly.yml`、`server/.golangci.yml`、`server/internal/eval/`、`server/internal/modelgateway/replay/`、`server/internal/provider/faulty/`、`server/internal/oginit/verify.go`、`server/internal/service/runtime_gate_b.go`、`docs/runtime/spec-opt-in-switches.md`

## 1. 目标与已锁定决策摘要（D-144 / PRD v1.58）

本推进计划落地 [D-144](../design/decisions.md) 与 [prd-opengent.md](../design/prd-opengent.md)（v1.58）拍板的双循环架构：
- **Code Track（Track C，持续并行）**：用 7 层下推棘轮（L7 → L1–L6）收紧 OpenGent 自身代码库形态、静态守卫、测试有效性与跨组件故障模型。
- **Product Track（M0 → M5，分期推进）**：将验证原语反向沉淀为 OpenGent 的 **Runtime（`run_verify` + Replay Gate B）**、**Sandbox（`ephemeral` + Fork + `provider/faulty`）** 与 **Agent Eval** 产品能力。

| 决策项 | D-144 终局结论 | 核心硬约束 / 不可绕过机制 |
| --- | --- | --- |
| **三裁决面分离** | `RuntimeVerification` ≠ `ProviderConformance` ≠ `AgentEval` | `depguard` 禁止发布/灰度路径导入 `internal/eval`；Fake 替身不得冒充真实云验收 |
| **PRD §18.2 `#28–#30`** | 保持未决，按推荐约束落地 | 本地验证独立于平台；Eval 仅用现有租户目标与配额，严禁 Fleet 自动扩缩容/删盘（新增 `depguard` + 调度测试） |
| **PRD §18.2 `#31`** | **允许租户管理员批准使用**（架构治理结项，不放开 D-099） | 禁通配符；新增 `allow_tenant_subscription_plugin_approval`（默认关）+ 强制 `spec@version` + `integrity` 摘要锁定 + `plugin_eval_approvals` 只追加表（默认并发 1、变更/撤销即阻断、结构性排除出 `RuntimeVerification`）；法务条款责任由批准方承担 |
| **(a) `data_class=ephemeral`** | 采纳（部分修订 D-068 / D-070） | `agent_instances.data_class` + `ephemeral_instance_leases`（`FORCE RLS` + `BEFORE UPDATE` 不可变触发器）；先写 `deleting` 意图再删 Provider，`CHECK (state <> 'purged' OR purge_verified_at IS NOT NULL)` 防崩溃提前释放；OpenSandbox 用 `deleteOnSandboxTermination=true` + `ephemeral-v1` + 删后核验 |
| **(b) Fork vs D-058** | **保持 D-058 不变**（拒绝跨实例共享 pack） | 复合 FK 保证 snapshot/pack 同实例；新增一次性、带 TTL、经审计的 `restore` 密钥授权（绑定租户/所有者/源快照/目标实例/操作），期间钉死源快照防 GC，父密钥永不落库至子实例；Eval 默认用 `git ref@sha` |
| **(c) Gate B vs D-070** | 四态覆盖 + DB 持久化 Replay 计数器 + 统一门控评估器 | `coverage.{selfcheck, gate_b} ∈ {passed, failed, not_run, blocked}`；Replay 仅服务摘要锁定合成夹具、零上游凭据、禁外呼、支持跨 T3/Gateway 重启验证 `restart_t3`；统一评估器覆盖自动晋升、手动设默认与灰度，默认维持 `manual` 与 `promotion_requires=["selfcheck"]` |
| **(d) Eval 正文采集与录制** | 三层合取门控 + mTLS 独占归因（补充 D-129 / D-142） | `platform.allow_body_capture && tenant.eval_body_capture && eval_suite.capture_enabled`；仅从 mTLS 实例证书 → 租约识别试炼，剥离 `X-OpenGent-Trial*`，**排除 `ModelKeyEntry` 虚拟 Key**；独立表 `eval_trial_payloads` 接入 D-142 epoch fencing 与同事务清库；MVP 拒绝录制成员交互会话 |
| **(e) Gateway 影子流量** | **正式否决** | 禁止 `/m/` 请求镜像复制；多模型/多版本对比统一走 Trial 级 A/B |

日常开发执行入口见仓库绑定 Skill：[opengent-harness/SKILL.md](../../.agents/skills/opengent-harness/SKILL.md)。

---

## 2. 依赖拓扑（DAG）

```mermaid
flowchart TD
  M0["M0 决策锁盘与底座（已完成）<br/>D-144 + PRD v1.58 + Harness CLI + 5 项守卫"]
  TC["Track C 代码库持续加固（与 M1–M4 并行）<br/>variantretry / 审计精确断言 / 跨组件模型 / 死代码"]

  M1A["M1-T1：#31 租户审批双层准入<br/>平台委托开关 + 摘要锁定 + 撤销清库"]
  M1B["M1-T2：ephemeral 生命周期与 Fork 授权<br/>data_class + leases + 崩溃安全清理 + 跨实例恢复授权"]
  M1C["M1-T3：验证原语底座<br/>og-init run_verify + Gateway replay 插件 + provider/faulty"]

  M2["M2：确定性 Gate B 与统一门控评估器<br/>四态覆盖 + DB Replay 计数器 + 真实 Docker/K8s 验收"]
  M3["M3：AgentEval MVP（元数据评分 + Trial A/B）<br/>internal/eval + plugin_eval_approvals + 确定性 Grader"]
  M4["M4：Eval 三层正文采集、LLM-as-judge 与录制流水线<br/>eval_trial_payloads + epoch fencing + 人工脱敏入库"]
  M5["M5：周期深度巡检与文档收口归档<br/>周级 Fuzz/Mutation + 沉淀 runtime/ 文档 + 归档"]

  M0 --> TC
  M0 --> M1A
  M0 --> M1B
  M0 --> M1C
  M1B --> M2
  M1C --> M2
  M1A --> M3
  M1B --> M3
  M1C --> M3
  M3 --> M4
  M2 --> M5
  M4 --> M5
```

---

## 3. 分阶段详细推进计划

### M0 · 决策定案与可执行底座（已完成）

- **已落地交付**：
  1. [D-144](../design/decisions.md)（并修订 D-068 / D-070 / D-142 与补充 D-058 抬头）、[prd-opengent.md](../design/prd-opengent.md)（v1.58，§18.2 `#31` 结项、`#28–#30` 固化边界）、本推进计划与 [docs/README.md](../README.md) 索引同步。
  2. 零依赖跨栈执行器 [harness-audit.mjs](../../scripts/harness-audit.mjs) + 自测 [harness-audit.test.mjs](../../scripts/harness-audit.test.mjs)、`Makefile` 入口（`harness-fast` / `harness-inventory` / `harness-changed` / `harness-int`）、CI `scripts-test` 接线。
  3. 仓库绑定 Skill [opengent-harness/SKILL.md](../../.agents/skills/opengent-harness/SKILL.md) 及 `.claude/skills/opengent-harness` 符号链接、`AGENTS.md` 1 行指针。
  4. 5 项首批机械守卫：`proptest` `defer` 诊断与 `PROPTEST_SEED`/`PROPTEST_ITER` 复现、`migrations.sum` + `TestMigrationsImmutable`、`TestMain` `-test.list` 零 PG 启动、Gateway 实例/预览凭据剥离对等测试、`depguard` `runtime-verification-no-eval`。
- **验收 DoD**：`node --test scripts/harness-audit.test.mjs`、`cd server && go test . ./internal/doccontract ./internal/pkg/proptest ./internal/store ./internal/gateway`、`golangci-lint` 全部通过；文档链接检查在对齐 `t3code` 基线后全绿。

---

### Track C · Code Track 代码库持续演进（与 M1–M4 并行推进，小步 PR）

| PR 切片 | 改动范围 | 验收与 DoD |
| --- | --- | --- |
| **C1 · `variantretry` 深模块试点** | 从 `server/internal/service/custom_image_build.go` 提取 `server/internal/service/variantretry/`，以互斥结果枚举替代 `(recorded, cancelled bool)`；后续顺延归一化 `instance.go` `Force` 与 `model_route_health.go` 六元组 | 现有 `custom_image_build_test.go` 3 个并发/故障回归全绿 + 新包 `go test -race` 100% 通过 |
| **C2 · 审计精确断言与 Gateway 清理收敛** | 基于嵌入 OpenAPI 操作清单建立审计分类表，在 `server/test/` 对高敏感写入/读操作断言精确 `action`/`resource`/`actor` 与角色矩阵；抽取 `gateway/instance.go` 与 `gateway/preview.go` 共享凭据剥离函数 | `make harness-int PROFILE=security` 全绿；`/p/` 流式无缓冲测试保持通过 |
| **C3 · 跨组件故障边界模型（复制 `crashFS` 范式）** | ① Lifecycle Drain → Stop fencing 模型（结合 `provider/faulty`）；② Tunnel 会话交接模型；③ Model Gateway 尝试账本差分模型（未登记不外呼、首字节后禁重试、终态不重复结算） | 单包 `go test -race` ≤ 10s；覆盖 5 问准入门槛（见 Skill `layers-and-ratchet.md`） |
| **C4 · 死代码增量清道夫** | 固定版本 Go `deadcode`（排除生成代码/公开 SDK/动态驱动）+ `admin-web` `knip`（显式配置 TanStack Router / `routeTree.gen.ts` / Vitest / Playwright / `@opengent/sdk`），先诊断清误报再阻断新增 | 无误报清单沉淀至 CI 周期任务，不阻塞日常内循环 |

---

### M1 · 三条并行基础设施轨道（无跨轨道阻塞）

#### M1-T1：`#31` 社区订阅插件双层准入（安装与 `/m/` 层）
- **核心交付**：
  1. **Schema & Domain**：
     - 平台配置新增 `allow_tenant_subscription_plugin_approval`（默认 `false`）；租户配置/表新增 `subscription_plugin_approvals`（`spec@version`、`integrity`、`tos_ack_actor`、`approved_at`）。
     - 收紧 `server/internal/domain/magpie_provider_plugin.go`：`MagpiePluginSpecAllowed` 保持通配符永不匹配 6 个社区订阅插件；新增放行与全部租户委托批准强制要求精确 `spec@version` + `integrity` 摘要；既有平台裸包名条目保留显式过渡宽限并输出升级提示。
  2. **Service / OpenAPI / UI / 撤销清库**：
     - 同步更新 `server/api/openapi.yaml` → `make gen` → 三套 SDK → `admin-web` 平台总闸门与租户审批表单（含上游条款与合规责任显式确认文案）。
     - 平台关闭委托开关或租户撤销批准时，在同一数据库事务内禁用受影响路由、物理清除该插件信封加密 OAuth 凭据，并审计清除计数。
  3. **文档契约同步**：同 PR 更新 [spec-opt-in-switches.md](../runtime/spec-opt-in-switches.md) 开关总表与第 1.1 条款，以及 `server/internal/doccontract`。
- **验收 DoD**：
  - `proptest`：通配符在任意组合下永不匹配 6 插件；`allow_tenant_subscription_plugin_approval=false` 时租户批准严格无效。
  - 真实 PG 集成测试：撤销/关开关同事务禁路由 + 清 OAuth 凭据 + 写审计。
  - `make gen` 零 diff、`cd server && go test ./internal/doccontract` 通过、Admin Web Playwright E2E 通过。

#### M1-T2：`data_class=ephemeral` 崩溃安全生命周期 + D-058 Fork 一次性恢复授权
- **核心交付**：
  1. **追加迁移（附 `migrations.sum` 新行）**：
     - `agent_instances` 新增 `data_class text NOT NULL DEFAULT 'durable' CHECK (data_class IN ('durable','ephemeral'))`。
     - 新建 `ephemeral_instance_leases`（`ENABLE/FORCE ROW LEVEL SECURITY`，`(tenant_id, instance_id)` 复合 FK（复核修订：随实例 `ON DELETE CASCADE`，并由 `BEFORE DELETE` 触发器在租约处于 `deleting` / `cleanup_required` 时阻止删除实例，见迁移 `20261213190000`），`owner_kind IN ('runtime_verification','agent_eval')`、`owner_ref_id`、`provider_handle`、`expires_at`、`delete_requested_at`、`purge_verified_at`，及 `CHECK (state <> 'purged' OR purge_verified_at IS NOT NULL)`）。
     - `BEFORE UPDATE` 触发器锁死 `agent_instances.data_class` 以及租约 `owner_kind` / `owner_ref_id` 不可变。
     - 复合外键/不变量确保 `snapshots` 与 `snapshot_packs` 归属同一实例（补充 D-058）。
  2. **Provider 与清理协议**：
     - `server/internal/provider/provider.go` 扩展 `Capabilities`：`Ephemeral`、`Fork`、`WarmPool`、`EgressProfiles` 并配套 `providertest` 用例。
     - OpenSandbox 上 `ephemeral` 实例使用 `deleteOnSandboxTermination=true` + 标签 `opengent.storage=ephemeral-v1`；销毁必须先落库意图（`deleting` + `provider_handle` + `delete_requested_at`）再调 Provider 删除，仅当巡检确认 `Get(provider_handle) == NotFound` 且 `ephemeral-v1` 列表为空后置 `purge_verified_at` 转 `purged`；超限或无法确认则入 `cleanup_required` / `DATA_CLEANUP_REQUIRED` 并保留配额。
     - 公开 Create Instance API 不暴露 `data_class`；`ephemeral` 禁止手动/定时快照（409）、禁止 `instance_recoveries`/重建/归档/转移、默认不出现在普通成员列表，但维持 `owner_id` 与 Break-glass 隔离。
  3. **Fork 一次性恢复授权（不破 D-058）**：
     - 新增同租户且同所有者的 `restore` 作用域一次性密钥授权表/令牌（绑定 `tenant_id`、`owner_id`、`source_snapshot_id`、`dest_instance_id`、`operation_id`、`expires_at`），执行期间钉死源快照防删除/GC，父密钥永不写入子实例，子实例独立签发 `snapshot_key`。
- **验收 DoD**：
  - 故障注入测试：在 Provider `Delete` 返回与 DB 提交之间中断进程，重启后验证行停留在 `deleting` 且仅在巡检取得 Absence 实证后转入 `purged`。
  - 跨实例 Fork 测试：验证源快照被钉死防 GC、子实例绝不写入父 `snapshot_packs`、跨所有者/跨租户恢复被拒绝。
  - RLS 覆盖集成测试、`make harness-int PROFILE=provider`（显式标注 Fake vs Real Docker）与 `PROFILE=recovery` 全绿。

#### M1-T3：验证原语底座（`run_verify` + Gateway `replay` 插件 + `provider/faulty`）
- **核心交付**：
  1. **`og-init` 声明式验证原语 `run_verify`（R2）与临时 Hermetic 出站（R4）**：`init.sock` 新增受超时与资源约束的 `run_verify` 操作，以 `agent` 身份执行仓库声明配方，仅向控制面回传元数据（退出码、耗时、用例数、配方 digest），原始日志留在实例卷内；新增对应 `runtime_versions.features` 能力位与临时 `hermetic` 出站配置。
  2. **Model Gateway 确定性 `replay` 插件（R7）**：新建 `server/internal/modelgateway/replay/` 并接入摘要校验插件目录；仅服务人工编写、digest 锁定的多协议合成夹具，按规范请求摘要 + 序号匹配（完全相同重试计为 `duplicate` 放行，其余失配 fail-closed 返回 `502`，零上游凭据、严禁回退真实模型）；元数据状态按 `(verification_run_id, instance_cert_id)` 落库，跨 T3 与 Gateway 重启可续验；仅允许绑定平台验证项目，租户不可选用。
  3. **`provider/faulty` 故障注入包装器**：实现 `lifecycle.Provider` 包装，支持假时钟 + 丢包/重复/乱序注入 `Ensure`/`Stop`/`Delete` 与 `node_result`，直测 stop-fence、drain-holder 与 `attempt_gate` 不变量。
  4. **低基数运行时不变量指标（R5）与可选 Pre-PR 包装（R3）**：暴露纯元数据指标 `opengent_invariant_violation_total{name}`；预留 `/opt/opengent/bin` 租户可选 Pre-PR 门禁开关（默认关闭）。
- **验收 DoD**：`replay` 插件单测与属性测试（全消费、重复重试、失配 502、重启续验、零正文落库）；`provider/faulty` 跑通生命周期 fencing 模型检查；`make harness-fast` 全绿。

---

### M2 · 确定性 Gate B 与统一门控评估器（依赖 M1-T2、M1-T3）

- **核心交付**：
  1. **迁移 `RuntimeVerification` 至 `ephemeral`**：验证实例使用 `data_class=ephemeral` + `owner_kind=runtime_verification` 租约，Gateway 对该 `owner_kind` 强制仅解析至 `replay` 插件且硬关所有正文采集，实例侧出站禁止访问模型供应商宿主。
  2. **完整 PRD §9.4 Gate B 脚本化场景（R6）**：基于 `replay` 夹具在真实 Runtime 实例中驱动 T3 RPC 完整回路——建线程、流式输出、读写文件、权限确认、切换权限模式、取消回合、**显式 `restart_t3` 步骤与重启后恢复线程**、Checkpoint 回滚；覆盖该 D-143 变体声明的每一个内置 CLI。
  3. **四态覆盖报告与统一 `required-gate` 评估器**：
     - 报告记录 `coverage.{selfcheck, gate_b} ∈ {passed, failed, not_run, blocked}`，绑定 Runtime digest、D-143 变体、各 CLI 版本、T3 版本、夹具 digest、执行环境及 `t3_restarts_observed >= required`、`unmatched == 0`、`fallback_attempts == 0`、`consumed == fixture.steps` 与零正文表行断言。
     - 在 `server/internal/service/runtime_verification.go` 与 `catalog.go` 统一接入单一 `required-gate` 评估器（服务自动晋升、手动设默认与灰度发布）；默认晋升模式维持 `manual`，`promotion_requires` 默认为 `["selfcheck"]` 以兼容历史 D-070 报告与既有 CLI skip 语义；切至 `["selfcheck", "gate_b"]` 须人工显式变更配置，且退出门槛为 **M2 矩阵（Docker + K8s，`full` + `base` 变体）连续稳定通过至少 5 次**。
- **验收 DoD**：
  - `make harness-int PROFILE=runtime` 全绿；
  - 真实 Docker 与真实 K8s 集群上 `full` 与 `base` 两种变体均产生可复核的 `gate_b=passed` 证据（不以 Mock 替代真实 Runtime 验收）；
  - 断言 `eval_trial_payloads` 与 `llm_request_payloads` 在 Gate B 全程写入行数为 `0`。

---

### M3 · AgentEval MVP：元数据评分、Trial A/B 与 `#31` Eval 审批（依赖 M1-T1、M1-T2、M1-T3）

- **核心交付**：
  1. **独立包与静态隔离**：新建 `server/internal/eval/`（数据表 `eval_suites`、`eval_runs`、`eval_trials` 全部启用 `FORCE RLS`）；在 `server/.golangci.yml` 新增 `depguard` 规则**禁止 `internal/eval` 导入任何 Compute Fleet 供给/回收包**（与已有 `runtime-verification-no-eval` 形成双向硬隔离）。
  2. **`#31` Eval 专用审批表与实时校验**：
     - 新建只追加表 `plugin_eval_approvals(id, tenant_id, plugin_id, spec, version, integrity_digest, approved_by, approved_at, revoked_at)` 与 `:approve-eval` / `:revoke-eval` OpenAPI 端点。
     - 试炼认领时固定 `(eval_approval_id, integrity_digest)`，Gateway 每次请求实时复验有效性与 digest；撤销或滚动升级变更 digest 时试炼立即以 `blocked`（`approval_revoked` / `digest_changed`）终止；撤销插件准入时同事务失效活跃 Eval 批准；默认单路由并发限制为 `1`；DB 约束确保 `run_kind='runtime_verification' ⇒ eval_approval_id IS NULL`。
  3. **确定性 Grader + Trial 级 A/B（零正文采集、Advisory 默认态）**：
     - 试炼种子默认使用 `git ref@sha`（可选只读 Fork 快照且不回写子快照）；使用现有租户执行目标与配额（调度器单测强制证明不触发 Fleet 扩缩容/删盘）。
     - 沙箱内运行 L2/L3/L6 确定性 Grader（`run_verify`、diff 级 mutation、契约检查），控制面汇总 L5 `/m/` 账本元数据（token、尝试数、失败切换、成本、延迟）；通过 Trial 级 A/B 对比路由组/模型/Agent 版本，严禁 `/m/` 影子流量。
     - `AgentEval` 结果默认为 Advisory（建议态），支持经现有 GenAI-semconv OTLP Exporter 输出元数据。
- **验收 DoD**：
  - `make gen`、`make lint`、`make test`、RLS 覆盖集成测试通过；
  - 负向集成测试：`#31` 撤销/digest 漂移立即阻断试炼、虚拟 Key（`ModelKeyEntry`）无法伪造试炼归因、Eval 无法调用 Fleet 供给/删盘；
  - `make harness-int PROFILE=security` 全绿；Fleet 账务与自动回收显式标注 `NOT RUN`（待 PRD §18.2 `#29`/`#30` 定案）。

---

### M4 · Eval 三层正文采集、LLM-as-judge 与录制流水线（依赖 M3）

- **核心交付**：
  1. **三层合取开关与 mTLS 独占归因**：
     - 租户 `SecurityPolicy` 新增 `eval_body_capture`（默认 `false`），`eval_suites` 新增 `capture_enabled`（默认 `false`）；生效条件严格为 `platform.allow_body_capture && tenant.eval_body_capture && eval_suite.capture_enabled`（独立于 `model_gateway_body_capture`）。
     - Gateway 仅通过 mTLS 实例证书 → `ephemeral` 租约识别 `trial_id`，主动剥离客户端任何 `X-OpenGent-Trial*` 头，明确排除 `ModelKeyEntry` 虚拟 Key `/m/` 入口；`/p/` 继续无正文解析流式转发。
  2. **加密留存、D-142 Epoch Fencing 与同事务清库**：
     - 新建 `FORCE RLS` 表 `eval_trial_payloads`（含 LLM-as-judge 评语，TTL ≤ `body_capture_retention_days`，凭据/密钥零明文）。
     - 将 D-142 的 **epoch fencing 与同事务物理清库**扩展至平台 `allow_body_capture`、租户 `eval_body_capture` 与 Suite `capture_enabled` 全部三层开关，防止迟到异步写入复活已清除数据，并记录清除计数审计日志。
  3. **租户私有录制 → Replay 夹具流水线**：
     - 仅允许从开启三层采集的 Eval 试炼记录生成候选夹具（**MVP 明确拒绝录制成员交互式会话**），须经密钥/敏感词扫描 + 人工审批 + 摘要锁定方可使用，且严格租户私有、永不进入平台 `RuntimeVerification`。
  4. **文档契约同步**：同 PR 更新 [spec-opt-in-switches.md](../runtime/spec-opt-in-switches.md) 与 `server/internal/doccontract`。
- **验收 DoD**：
  - 集成测试验证任一开关关闭立即同事务清库 + 迟到写入被 epoch fencing 拦截 + 跨租户零泄漏 + 伪造 `X-OpenGent-Trial*` 头与虚拟 Key 请求均被拒绝归因 + 合成密钥标记在日志/表/OTLP 全链路零明文出现。

---

### M5 · 周期深度巡检与生命周期收口（依赖 M2，与 M3/M4 尾声并行）

- **核心交付**：
  1. 启用隔离周期巡检工作流（每周运行 `make harness-fast`、`make harness-inventory`、16 目标限时 `make fuzz`、高危规则定向 Mutation 10–20 变体、死代码增量报告与 CI 分片耗时复核；详见 Skill `cadence.md`）。
  2. 将 `.agents/skills/opengent-harness` 通过 OpenGent 能力中心以租户 Skill 自举下发，走通 `skill_scan_high_action` 安全扫描与多驱动适配验收。
  3. **文档收口**：按 [docs/README.md](../README.md) §五将稳定工程手册沉淀入 `docs/runtime/dev-local-dev.md`（或 `dev-harness.md`），将落地产品架构沉淀入 [arch-capabilities.md](../runtime/arch-capabilities.md)、[arch-model-gateway.md](../runtime/arch-model-gateway.md)、[arch-provider.md](../runtime/arch-provider.md)、[spec-snapshots.md](../runtime/spec-snapshots.md) 与 [spec-opt-in-switches.md](../runtime/spec-opt-in-switches.md)，并将本推进计划归档至 `docs/archive/` 标为 `已完成`。

---

## 4. 风险与剩余未决边界（持续跟踪）

1. **PRD §18.2 `#28`、`#29`、`#30` 未决前不得越界**：Compute Fleet 云主机账务、自动扩容与自动删盘在本计划 M0–M5 全程标记为 `NOT RUN`，绝不以租户目标验收替代 Fleet 验收。
2. **`#31` 各供应商法务/条款风险**：D-144 仅解决平台/租户技术治理与隔离边界；每个社区订阅插件的上游服务条款与合规责任由显式批准该插件的管理员逐供应商承担。
3. **重型检查绝不污染内循环**：Fuzz、Mutation、死代码全量扫描与真实云沙箱验收仅在隔离周期 runner 或发布前执行；`make harness-fast` 保持离线秒级与零假绿口径。

---

## 5. 执行进度与实测矩阵（2026-12-13）

| 里程碑 / 轨道 | 状态 | 关键提交 / 交付物 | 实测验证结论 | 剩余外部依赖 / 未跑边界 |
| --- | --- | --- | --- | --- |
| **M0 决策锁盘** | 已完成 | `b727adaf`（D-144 + PRD v1.58 + 修订抬头） | `make lint`、`make harness-fast` PASS | — |
| **Track C1/C2 形态与审计守卫** | 已完成 | `5208a47c`（`variantretry`、Gateway 剥离统一、OpenAPI 审计精准断言） | `golangci-lint` 0 issues、真实 PG `TestHighSensitivityAuditPrecision` PASS | — |
| **Track C3/C4 跨组件故障模型与死代码巡检** | 已完成 | `86cd8981`（3 个 `-race` 故障模型、`knip.json`、`deadcode-report.mjs`） | 3 项 `-race` 模型全绿（≤3s） | 本机未装 `deadcode`/`knip` 二进制（显式报 `BLOCKED`） |
| **M1-T1 `#31` 社区订阅双层准入** | 已完成 | `29e93998`（域逻辑/200 次 proptest、同事务清除 OAuth、Admin Web + i18n） | 真实 PG 集成 + Playwright 7/7 + `api-compat` PASS | 各供应商法务/条款责任由租户管理员逐项确认 |
| **M1-T2 `data_class=ephemeral` 与 Fork 授权** | 已完成 | `511c6d78`（不可变触发器、两阶段清理、`snapshot_restore_grants`） | 真实 PG 崩溃安全与 D-058 复合 FK + `PROFILE=recovery` 4/4 PASS | 真实云 OpenSandbox/Daytona/Vercel 沙箱 `NOT RUN` |
| **M1-T3 `run_verify` / `replay` / `faulty`** | 已完成 | `d39c0fde`（`OpRunVerify`、`replay_verification_sessions`、`provider/faulty`、不变量指标） | `-race` 7 包 + 真实 PG Replay 跨重启 RLS PASS | — |
| **M2 Gate B 与统一必过评估器** | 已完成 | `f5f97f0f` + `118fece6` + 归档收口提交（4 态覆盖、8 步脚本化 Gate B、34 套 D-143 Replay 夹具、统一 `EvaluateRuntimePromotionGates`、默认 `promotion_requires=["selfcheck", "gate_b"]`） | 真实 3 节点 k3s（`v1.37.3+k3s1`，`linux/amd64`）与真实加固 Docker（`linux/arm64`）双矩阵 `full`（5 CLI）+ `base`（0 CLI）各连续 5/5 PASS（合计 20/20 零抖动） | —（旧镜像或历史 D-070 报告可显式覆盖 `promotion_requires=["selfcheck"]`） |
| **M3 `AgentEval` MVP 与 `#31` Eval 审批** | 已完成 | `cf655513`（`internal/eval/`、双向 `depguard`、`plugin_eval_approvals`、`:approve-eval`/`:revoke-eval`、L2/L3/L5/Trial A/B、并顺带修复 `ListRequestAttempts` / `UpdateTenantProvider` 权限缺陷） | 真实 PG Eval/RLS/撤销阻断 + `PROFILE=security` 6/6（453 操作权限矩阵）PASS | PRD §18.2 `#28–#30` Compute Fleet 账务/扩缩容/删盘 `NOT RUN` |
| **M4 Eval 三层正文采集与录制流水线** | 已完成 | `42a7a515`（`eval_body_capture`、`eval_trial_payloads`、`eval_recorded_fixtures`、三层 epoch fencing + 同事务清库、Admin Web + `doccontract`） | 真实 PG 三层清库/零明文/拒绝成员会话录制 + Admin Web 216 文件/1343 测试 + Playwright 7/7 PASS | — |
| **M5 周期巡检、Skill 自举与文档沉淀** | 已完成 | `.github/workflows/harness-weekly.yml`、`harness_skill_bootstrap_test.go`、`harness-audit.mjs`、6 篇 `docs/runtime/*` 与归档收口 | `TestGitHubWorkflowsStaticValidity`、`skillscan` 自举扫描、`harness-audit.test.mjs` 6/6、`check-doc-links` PASS | 本计划已归档至 `docs/archive/` 标为 `已完成` |

### 5.1 复核与接线进度（2026-12-13）

- **已修复回归**：`ephemeral_instance_leases` 与 `snapshot_restore_grants` 原以 `ON DELETE RESTRICT` 引用 `agent_instances`，导致任何承载过 RuntimeVerification 临时实例或 Fork 授权的项目无法删除（与 BUG-7 同类）。迁移 `20261213190000_d144_instance_fk_cascade_fix.sql` 改为随实例级联，并以触发器保留「Provider 清理未实证（`deleting` / `cleanup_required`）时不得删除实例行」的 R2 本意；回归测试 `TestD144RowsDoNotBlockTenantOrProjectDeletion` 先失败后通过。
- **已补齐全部 4 项生产接线与 Runtime 镜像步进脚本**：
  1. **`EphemeralLeaseSweeper` 周期调度与 Provider 实证适配器**：在 `lifecycle.Controller` 与 River 队列注册 1 分钟周期任务 `ephemeral_lease_sweep`，通过 `Controller.EphemeralCleanupProvider` 统一适配未放置实例、Node/K8s（带 `fence_seq` 删除 + `actual_state='missing'` 实证）与 Sandbox（`sandbox.Router.DeleteEphemeralSync` 同步脱敏删除 + `VerifyEphemeralAbsent` 实证；无实证能力的驱动 fail-closed 经 5 次重试转 `cleanup_required`），同时在 `OpPurge` 的 `sendDelete`/`purged` 路径遵守先写 `deleting` 意图再确认 `purged` 协议，并已接入 `app.BuildServer`（`TestEphemeralLeaseSweeperProductionWiring` 4 类场景实测 PASS）；
  2. **生产 Gate B、Gateway `replay` 与 Runtime `/opt/opengent/bin/og-gate-b-step` 接线**：在 `app/gatewayapp.NewCredentialProxy` 中向 `catalog.New` 注入 `replay.NewPGSessionStore(db)` 与 D-143 全变体内建合成夹具 `replay.DefaultGateBFixtures()`；`DBEphemeralLeaseResolver` 按 `verification_run_id` 从 `replay_verification_sessions` 读取已钉死 `fixture_digest`（未建会话时保持空串，fail-closed 返回 `502 replay_unmatched`）；`app.BuildServer` 向 `RuntimeVerificationService.SetGateBRunner` 注入 `ScriptedGateBRunner`（`RuntimeAgentGateBDriver` 经 mTLS `/v1/run-verify` + `/v1/status` 驱动并实证 T3 重启计数增长，搭配 `NewPGGateBBodyCounter(db)` 联合校验 `llm_request_payloads` / `eval_trial_payloads` 零留存）。Runtime 镜像已补齐可执行脚本 `runtime/bin/og-gate-b-step`（随 `COPY --chmod=0755 bin/ /opt/opengent/bin/` 打入 `base`/`full` 镜像，POSIX `#!/bin/sh` 包装 `python3` 以同时满足 `sh -n` 守卫），覆盖 PRD §9.4 全部 8 步（含经 `runtime-agent` 仅限 loopback 注入的本地 Model Gateway 代理执行 `stream_output` 与 `SIGTERM` 真实拉起 `t3 serve` 新 PID 的 `restart_t3`；`TestOgGateBStepScriptEndToEndAllEightSteps`、`TestRuntimeWrapperScriptsR8Guards`、`TestProductionServerAndGatewayD144Wiring` 与 `TestRuntimeVerificationGate` PASS）；旧镜像未含该脚本时仍诚实上报 `coverage.gate_b = "blocked"`（绝不假绿，且不破坏默认 `promotion_requires=["selfcheck"]`）；
  3. **`AgentEval` HTTP API、Gateway `/m/` 正文采集与 TTL 清理接线**：在 `server/api/openapi.yaml` 规格先行新增 14 个 `agent-eval` 租户管理员接口（Suite CRUD、3 级采集开关、Run 启动/查询/汇总、Trial 领用/完成/解密正文、租户私有录制夹具与人工审批）并同步生成 Server/Go/TS/Python SDK（`api-compat` 407 个已发布操作零破坏）；`app.BuildServer` 构造 `eval.Service`（仅查租户既有可见目标与配额，绝不触发 Fleet 扩缩容/删盘；接入 `lc.Controller.RunVerify`）并注册 `eval.PruneExpiredPayloads` 到定时清理任务 `pruneEvents`；`app/gatewayapp.NewCredentialProxy` 构造 `gatewayEvalPayloadSink` 接入 `ModelGateway.EvalPayloads`，严格在 `caller_kind == "instance"` + `owner_kind == "agent_eval"` + 三层合取开关与三层 D-142/D-144 epoch 全部命中时脱敏加密入库 `eval_trial_payloads`（彻底排除虚拟 Key `ModelKeyEntry`）；实测 `TestEvalProductionWiringEndToEnd` 与 467 操作 `TestAuthzMatrix` PASS；
  4. **`DBEphemeralLeaseResolver` 不可变 `durable` 负缓存与零陈旧安全边界**：在 `DBEphemeralLeaseResolver` 增加有界 TTL 内存负缓存（默认 `5m` / `10000` 条，仅缓存受 DB 触发器不可变保护的 `durable` 实例 `pgx.ErrNoRows` 结果，热路径并发压测 `BenchmarkDBEphemeralLeaseResolverDurableCacheHit` 达 ~95 ns/op、0 B/op、0 allocs/op），对 `agent_eval` 与 `runtime_verification` 临时实例及任何 DB 错误绝不缓存，确保 `#31` 审批撤销、`eval_suites.capture_enabled` 关闭与 Replay 夹具钉死在下一请求立即生效、零陈旧窗口（`TestDBEphemeralLeaseResolverCacheBehaviorAndBounds` `-race` 与真实 PG `TestDBEphemeralLeaseResolverIntegrationLiveAndCached` PASS）。
- **仍明确标注 `NOT RUN` 的剩余外部环境 / 未决边界**：
  - PRD §18.2 `#28–#30` Compute Fleet 云主机账务、自动扩缩容与删盘 `NOT RUN`；真实云 OpenSandbox / Daytona / Vercel 沙箱实跑 `NOT RUN`。
- **复核修复（`147e98c5` 之后）**：`ClaimTrial` 原接受任意 `instance_id`，`CompleteTrial` 会在该实例上执行 Suite `verify_recipe` 并读取其 L5 账本——租户管理员可借此在成员私有 `durable` 实例内执行命令（违反 owner-private / Break-glass 红线）。现已限制为仅可绑定 Suite 所属项目内的 `ephemeral` 实例（且不得为非 `agent_eval` 租约），并且仅当不可变租约证明 `owner_kind=agent_eval ∧ owner_ref_id=trial_id` 时才执行验证与账本聚合，否则以 `infra_error`（`instance_binding_unverified`）失败关闭；`TestEvalProductionWiringEndToEnd` 新增两条负向断言。
- **已补齐 Trial → 临时实例供给/回收（原第 5 项）**：`claimEvalTrial` 现在在同一事务内经 `InstanceService.CreateEphemeralInTx` 为每个试炼供给 `ephemeral` 沙箱（复用租户既有目标、默认或请求指定的 `instance_class`、当前默认 Runtime 与正常租户/项目配额，绝不触碰 Fleet），租约不可变地钉死为 `owner_kind=agent_eval ∧ owner_ref_id=trial_id`、最长存活 `2h`；沙箱由认领的租户管理员持有（须为 Suite 项目成员，否则 `409`，以匹配 Gateway `owner_in_project` 规则），不出现在成员实例列表。`completeEvalTrial` 在账本聚合后于同一事务经 `InstanceService.ReleaseEphemeralInTx` 强制删除（仅限租约匹配的 `ephemeral` 实例，忙碌/已删除时返回 `released=false` 交由 `EphemeralLeaseSweeper` 兜底），审计参数记录 `instance_released`。HTTP 请求体移除 `instance_id`（尚未发布的新接口，`api-compat` 不受影响），内部绑定路径仍保留 `durable` / 租约校验。实测 `TestEvalProductionWiringEndToEnd`（真实 fake node 上实例达 `running` → Gateway `/m/` 采集 → 完成后实例 `deleting/purged` 且租约离开 `active`）PASS。
- **已补齐 AgentEval 端到端闭环（按 1 → 4 → 3 → 2 顺序落地）**：
  - **种子检出与 `fork_snapshot_ro`（原第 1 项）**：Runtime 镜像新增可执行脚本 `runtime/bin/og-eval-seed`（`0755`，POSIX `#!/bin/sh` 包装 `python3` 满足 `sh -n`，随 `runtime/Dockerfile` 打入 `base`/`full` 镜像；禁止 `-` 选项注入与 `ext::` 协议，`GIT_TERMINAL_PROMPT=0`，校验 commit SHA 或确定性跟踪树 `sha256:` 摘要，失配 fail-closed 清空暂存并退出 2）；`fork_snapshot_ro` 接入 `InstanceService.CreateEphemeralInTx` → `OpRestore` + `issueRestoreGrantInTx`（同租户**同所有者** D-058 强校验，跨所有者返回 `403 PERMISSION_DENIED`，只读一次性授权钉死源快照防删/防 GC）。
  - **被放弃试炼对账与 `finishEvalRun` 清理（原第 4 项）**：`EphemeralLeaseSweeper` 在将到期 `agent_eval` 租约标记 `purged`（`lease_expired_reclaimed`）或 `cleanup_required`（`lease_cleanup_required`）的同一事务内调用 `ReconcileAbandonedEvalTrial` 将未完成试炼转入 `infra_error` 并写入 `reconcileAbandonedEvalTrial` 审计；`finishEvalRun` 保留 Run 原 `verdict_mode`，并将所有未完成试炼在同事务对账为 `infra_error`（`run_finished_before_trial_completed`）且通过 `ReleaseTrialInstance` 回收其临时沙箱。
  - **试炼就绪状态与自动化驱动（原第 3 项）**：迁移 `20261213200000_eval_trial_seed_and_arm_model.sql`（纯增量前向兼容）新增 `requested_model`、`seed_status`、`seed_digest_observed`；新增 `GET /eval/trials/{trial}`（暴露实时 `instance_state` 与 `seed_status`）及 `POST /eval/trials/{trial}:drive`（在沙箱 `running` 后自动完成种子检出/只读快照消费确认 → 可选 `task_recipe` 或经 `runtime/bin/og-eval-run` 投递 `task_prompt` 经本地模型网关代理执行且原文不跨越 `init.sock` → 默认自动 `CompleteTrial` 执行 `verify_recipe` 裁决、L5 账本聚合与沙箱回收；沙箱启动中诚实返回 `409 INVALID_STATE`）。OpenAPI 增至 16 个 `agent-eval` 接口（同步生成 Server/Go/TS/Python SDK，`ogctl tenant agent-eval` 自动收录，`api-compat` 407 个已发布操作零破坏）。
  - **Arm 的 `agent_version` 与 `route_group_id` / `requested_model` 下发与强约束（原第 2 项）**：`EvalArmSpec` 支持 `agent_version`（`key=version` / `key@version`）与结构化 `agent_versions`（供给真实沙箱时拒绝无意义的裸标签，写入 `agent_instances.agent_versions` 且无需开启面向普通成员的 `member_version_choice`，仍强制校验内置 Agent 与已发布版本）；`listInstanceGatewayRoutes` 为 `agent_eval` 临时实例将 `PUT /v1/config` 与 `PUT /v1/models` 严格过滤为该 Arm 的 `route_group_id` / `requested_model`；Gateway `/m/` 通过实时 `DBEphemeralLeaseResolver` 在服务端强制拒绝跨 Arm 模型或路由组调用（`403 PERMISSION_DENIED`）。
  - 实测：`TestOgEvalSeedCheckoutAndDigestVerification`、`TestOgEvalRunPromptTurnMetadataOnly`、`TestParseArmAgentVersionsAndSeedBuilders`、`TestFilterInstanceGatewayRoutesForEvalArm` 与真实 PG/fake-node/Gateway `TestEvalItems1_4_3_2EndToEnd`、`TestAuthzMatrix`（469 操作）全部 PASS。
- **已补齐 River 后台异步试炼驱动与多轮 Coding Agent 驱动**：
  - **River 独立队列与后台自动等待/驱动（`eval_trial_v1`）**：纯增量前向兼容迁移 `20261213210000_eval_trial_async_drive.sql` 在 `eval_trials` 新增 `task_spec`、`drive_state`、`drive_attempts`、`drive_last_error`；`lifecycle/queue.go` 新增与默认队列/生命周期队列隔离的独立队列 `QueueEvalTrial`（`eval_trial_v1`，8 workers，20m worker 超时）、`EvalTrialDriveArgs`（仅在途状态去重）与 1 分钟兜底对账周期任务 `eval_trial_drive_sweep`。调用方可在 `POST /eval/runs/{run}/trials` 传 `auto_drive: true` 或在 `POST /eval/trials/{trial}:drive` 传 `async: true`，平台在同一 PostgreSQL 事务内持久化 `task_spec` 并入队 River 任务；后台 worker 在沙箱处于 `pending`/`provisioning`/`starting` 时转 `waiting_sandbox` 并以 `river.JobSnooze` 等待（不消耗重试与 `drive_attempts`），在沙箱 `running` 后脱离 DB 事务自动执行种子检出 → 任务/多轮 Coding Agent → `verify_recipe` 裁决 → L5 账本聚合 → 同事务临时沙箱释放，若沙箱失败或租约过期/失效则自动失败关闭为 `infra_error`（`drive_state=failed`）。审计日志仅记录元数据开关，严禁记录明文 `task_prompt`。
  - **多轮 Coding Agent 驱动（`runtime/bin/og-eval-run` + Arm 制品透传）**：`og-eval-run`（POSIX `#!/bin/sh` 包装 `python3`，通过 `sh -n`）扩展 `--driver` 与 `--max-turns`（1..25），支持 `gateway_prompt`（单轮兼容）、`coding_agent_loop`（内置有界多轮 OpenAI tool-calling 循环，含工作区越界/符号链接/`.opengent` 禁止与敏感环境变量脱敏的 `list_files`/`read_file`/`write_file`/`edit_file`/`run_command` 工具，超回合退出 3）、以及无头内置 CLI 驱动 `claude-code` / `codex` / `opencode` / `pi`（仍走 `PATH` 首位 `/opt/opengent/bin` R8 包装、禁止非 loopback 网关 URL、且通过 `runtimeagent/verify.go` 与 `oginit/verify.go` 白名单透传非密钥 `OPENGENT_AGENT_HOME_*` 以对齐 Arm 钉死的 CLI 版本）；所有原文与 CLI 输出均以 `0600` 仅留存在 `<workspace>/.opengent/eval/task-output.json`，绝不跨越 `init.sock` 或出现在验证日志。
  - 实测：`TestOgEvalRunCodingAgentLoopMultiTurnAndSecurity`、`TestOgEvalRunHeadlessCLIDriversAndRedaction`、`TestAllowedVerifyEnvEntryAgentHome`、`TestParseArmAgentVersionsAndSeedBuilders`、`TestEgressSyncAndImageBuildQueueIsolation` 与真实 PG + 真实 River + 真实 mTLS Gateway `/m/` 端到端集成测试 `TestEvalAsyncRiverMultiTurnEndToEnd`（含零手工 `:drive`/`:complete` 3 轮工具改文件 + 账本 3 请求聚合 + `waiting_sandbox` 零重试等待与失败自动对账 + 审计零明文提示词断言）全部 PASS。
- **已补齐 Admin Web AgentEval 完整管理界面**：
  - 在 `admin-web` 新增租户级权限 `eval.manage`、侧栏入口 `/t/$tenantSlug/eval`（受 `requireCan("eval.manage")` 路由守卫保护）及双语（`zh-CN` / `en-US`）第 28 个命名空间 `agentEval`、审计动作/资源类型标签（12 项动作 + 5 项资源类型）与 5 组语义状态徽标（`evalRun` / `evalTrial` / `evalDrive` / `evalSeed` / `evalFixture`）。
  - 完整覆盖全部 16 个 `agent-eval` API：评测套件列表与创建（`git_ref` / `fork_snapshot_ro` 与可选确定性 `verify_recipe`）、套件详情（三层正文采集开关与关闭清库二次确认、Run 列表与发起 A/B Run、录制夹具生成与人工审批）、Run 详情（实时与终态 Trial 级 A/B Arm 对比表、活跃试炼 3 秒自动轮询、认领试炼并一键开启 River `auto_drive` + 多轮 Coding Agent 驱动、异步/同步 `:drive`、手动 `:complete`、结束 Run 与未完成试炼对账确认）、以及试炼详情侧抽屉（确定性 Grader 元数据、L5 `/m/` 账本、显式触发的高敏审计解密正文加载与一键录制夹具）。
  - 实测：`admin-web` `typecheck`、`fmt:check`、`vp lint`、`check-i18n`（28 命名空间）、全量 Vitest 单测（217 文件 / 1348 用例，含 `api.test.ts`、`auditLabels.test.ts` 与全部架构/路由/权限/无硬编码文本守卫）、真实 Chromium Playwright E2E（`e2e/agent-eval.spec.ts`、`e2e/shell.spec.ts`、`e2e/a11y.spec.ts` 含明/暗双主题 WCAG AA，63/63 PASS）以及 `check-doc-links`（79 文件）与 `make harness-fast BASE=main` 全部 PASS。
- **已补齐 Gateway Eval 有界异步正文队列与可观测性**：
  - 在 `server/internal/gateway/eval_payload_queue.go` 实现 `AsyncEvalPayloadQueue`（装饰器实现 `EvalPayloadSink`），默认硬上限 `256` 条 / `16 MiB` 脱敏正文 / `2` workers / `5s` 单条落库超时，懒启动（零 Eval 流量时零后台 goroutine），脱离 `r.Context()` 避免客户端响应尾部断连取消 DB 写入，非阻塞入队（零推理尾延迟，队列满或超字节预算时 fail-closed 丢弃并节流元数据告警、严禁记录明文正文），并在入队前再次结构性拒收非 `instance`（虚拟 Key）事件。
  - 在 `server/internal/gateway/modelgateway_metrics.go` 新增低基数 Prometheus 指标 `opengent_model_gateway_eval_payload_events_total{outcome}`、`opengent_model_gateway_eval_payload_queue_depth`、`opengent_model_gateway_eval_payload_queue_bytes`，并将共享 `ModelGatewayMetrics.Invariants()` 注入 `gatewayapp` 中的 `eval.Service`（使三层 epoch 拦截实时上报 `opengent_invariant_violation_total{name="body_capture_epoch_fence"}`）。
  - 在 `ModelGateway.Close(ctx)`、`CredentialProxy.Close(ctx)`、`gatewayapp.RunGateway` 与 `gatewayapp.ServeCredentials` 接线优雅排空（先停止接收 HTTP/mTLS 新请求，再限时 5s 排空已入队正文并关闭插件宿主，最后关闭 DB；超时即取消在途 worker 防止 goroutine 泄漏）。
  - 实测：`internal/gateway` 与 `internal/app/gatewayapp` 全量 `-race` 单元测试（含 7 项队列断连/背压/字节上限/虚拟 Key 拒收/epoch 拦截/停机超时/并发竞态测试）以及真实 PG 18 + 真实 mTLS Gateway + 真实 Prometheus `-race` 集成测试 `TestGatewayAsyncEvalPayloadQueueEpochFencingAndGracefulDrain`（验证在途请求期间关闸清库再开闸后的迟到异步写入零复活、`body_capture_epoch_fence == 1` 与 `Close()` 确定性排空）与 `TestEvalProductionWiringEndToEnd`、`TestEvalAsyncRiverMultiTurnEndToEnd` 全部 PASS。
- **已补齐 `fork_snapshot_ro` 真实 MinIO + 真实 Docker 数据面恢复端到端验收（并顺带修复两处真实容器生产缺陷）**：
  - **修复生产缺陷 1（`lifecycle`）**：`Controller.sendEnsureTo` 原在 `OpRestore` 建卷前无条件调用 `protectRecovery`（拒绝 `ephemeral` 实例），导致跨实例 `fork_snapshot_ro` 在建容器前即报 `RESTORE_FAILED`。现抽出 `protectRestoreSource` 按 `snap.InstanceID != inst.ID` 走 `verifyCrossInstanceRestoreGrant` 校验活跃一次性授权，并保持同实例 `OpRebuild`/`OpRestore` 的 `protectRecovery` 语义不变。
  - **修复生产缺陷 2（`og-init` 加固容器）**：`oginit.AgentExec` 原缺少 `Workspace` 字段且 `RunVerifyWithEnv` 在无 `CAP_DAC_OVERRIDE` 的 PID 1 root 进程内直接读写 `a.Home/.opengent/verify`，导致真实加固容器内所有 `RunVerify` 因权限/目录错位失败。现为 `AgentExec` 补齐 `Workspace: "/workspace"`，并在 `cmd/og-init` 新增以 `agent` UID/GID 重入的 `run-verify` 子命令（同时保留进程组超时强杀与仅返回元数据红线）。
  - 新增真实对象存储端到端集成测试 `TestEvalForkSnapshotROMinIOEndToEnd`（真实 PG 18 + 真实 MinIO v2 加密分片/索引密文核验 + 真实 Docker Node Agent + 真实加固 `og-init`/`runtime-agent` 容器）：完整实证跨所有者 `403 PERMISSION_DENIED`、同所有者子容器下载解密 MinIO 分片与精确 SHA-256 恢复、子实例 `snapshot_key = NULL`（父密钥零落盘）、隐藏于实例列表、禁快照 `409 EPHEMERAL_ACTION_NOT_ALLOWED`、一次性授权消费、`POST /eval/trials/{trial}:drive` 执行子容器隔离修改 + `verify_recipe` 通过、临时容器/卷及租约（`purge_verified_at`）彻底清理、父容器工作区与 MinIO 快照链零污染，以及活跃授权钉死源快照防删（`409 INVALID_STATE` → 撤销后 `204`）。
  - 实测：`TestRunVerifyPrefersWorkspaceOverHome`、`internal/oginit` & `internal/lifecycle` `-race`、`TestEvalForkSnapshotROMinIOEndToEnd`（14.9s）与 `TestEvalItems1_4_3_2EndToEnd`、`make harness-int PROFILE=recovery`、`make harness-int PROFILE=runtime`、`golangci-lint`（0 issues）及 `make harness-fast BASE=main` 全部 PASS。
- **已补齐完整 `full` Runtime 加固容器真实无头 CLI 二进制与 8 步 Gate B 端到端验收（并修复 2 类真实容器生产缺陷）**：
  - **修复生产缺陷（`og-eval-seed` 只读根文件系统）**：`runtime/bin/og-eval-seed` 原在 `dest.parent`（即加固容器只读根 `/`）创建暂存目录导致 `EROFS`，现改为在可写卷 `<dest>/.opengent/seed-stage-*` 暂存（同文件系统原子重命名且由 `replace_workspace` 保留）。
  - **校准 4 项真实内置 CLI 无头驱动参数（`runtime/bin/og-eval-run`）**：实测完整镜像真实二进制后对齐 `claude 2.1.300`（`--bare` + `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`）、`codex 0.162.1`（显式 `-c model_provider="opengent"` + `wire_api="responses"` 路由至回环 `/m/responses/v1` 并统计 `turn.completed`）、`opencode v2.4.6`（`--auto --standalone` 并统计 `step_finish`）与 `pi 1.8.0`（`0700` 临时 `--agent-dir` 写入仅含 `"$OPENGENT_PI_API_KEY"` 引用的 `models.json`、`--no-session`、`opengent/<model>` 并在 `finally` 清理）。
  - 新增完整容器端到端集成测试 `TestEvalFullRuntimeRealCLIDriversAndGateBEndToEnd`（在完整 `full` Runtime 镜像之上叠加最新编译 `og-init`/`runtime-agent` 与 `runtime/bin/*`，宿主机无本地完整镜像时显式 `t.Skip`、绝不假绿）：在真实 PG 18 + 真实 River + 真实 Docker 加固节点 + 真实 mTLS Gateway `/m/` 上一次跑通：
    1. River `auto_drive: true` + 真实 `og-eval-seed`（本地 HTTP git 克隆 + commit SHA 校验）+ `coding_agent_loop` 3 轮工具改文件 + 确定性 `verify_recipe` + L5 账本（≥3 请求）+ 异步脱敏 `eval_trial_payloads` + 容器回收；
    2. 真实 `claude 2.1.300`（`/m/anthropic`）、`codex 0.162.1`（`/m/responses`）、`opencode v2.4.6`（`/m/chat`）、`pi 1.8.0`（`/m/chat`）全部 4 个内置无头 CLI 二进制经 `og-eval-run` → R8 包装 → 容器回环代理 → mTLS Gateway 跑通（`status=passed`、L5 账本 ≥1、异步脱敏正文、`0600 task-output.json`、容器回收）及容器内全部 4 项 R8 个人登录拦截；
    3. 真实 `POST /runtimes/{id}:verify` 在加固 `full` 容器内执行 `og-gate-b-step` 全部 8 步（含 `replay` 插件 `stream_output` 与真实 `t3` `SIGTERM` 重启换 PID），实证 `coverage.selfcheck = passed`、`coverage.gate_b = passed`、`t3_restarts_observed >= 1`、`body_rows_observed = 0`、`fallback_attempts = 0`。
  - 实测：`sh -n runtime/bin/og-eval-{run,seed}`、`internal/oginit` `-race`、`TestEvalFullRuntimeRealCLIDriversAndGateBEndToEnd`（25.18s，4 项真实 CLI 子测试与 8 步 Gate B 全绿）、`golangci-lint`（0 issues）、`check-doc-links` 与 `make harness-fast BASE=main` 全部 PASS。
- **已完成真实 3 节点 K8s 集群（`master`/`work1`/`work2`）与真实 Docker 双矩阵连续 5 次 Gate B 验收（并修复 3 项生产缺陷）**：
  - **修复生产缺陷 1（`replay.DefaultGateBFixtures`）**：原仅注册 4 组夹具（`t3`/`claude`/`codex`/`claude+codex`），真实 D-143 `full`（5 CLI）及其他组合变体会在 Gateway `replay` 侧触发 `502 replay_unmatched`；现全量注册 D-143 全部 5 CLI（`antigravity`/`claude-code`/`codex`/`opencode`/`pi`）的 `2^5 = 32` 组确定性子集（含 `base`/`t3` 与 `full`）及 2 组兼容别名共 34 组夹具（`TestDefaultGateBFixturesCoversAllD143Variants` PASS）。
  - **修复生产缺陷 2（`runtime/bin/og-gate-b-step` CLI 键名映射）**：`check_cli_binary` 原直接按清单键查找 `claude-code`，现映射 `claude-code -> claude` 等真实可执行文件名，覆盖全部 5 个真实 CLI。
  - **修复生产缺陷 3（连续 `restart_t3` 退避窗口）**：5 CLI `full` 变体连续 5 次 `SIGTERM` 重启 `t3 serve` 会触发 `og-init` 监督器指数退避（`1s -> 2s -> 4s -> 8s -> 16s`，上限 `30s`），原 `og-gate-b-step` `20s` / 驱动 `30s` 超时存在边界风险；现分别放宽至 `50s` 与 `60s`（常规步骤保持 `30s`）。
  - **新增 env-gated 矩阵集成测试**：`server/test/runtime_gate_b_matrix_integration_test.go`（`TestRuntimeGateBMatrixKubernetes` 与 `TestRuntimeGateBMatrixDocker`，缺环境参数时显式 `t.Skip` 绝不假绿）及 `storetest.StartPostgres` 对 `OPENGENT_TEST_DATABASE_URL` 的支持（便于无 Docker 守护进程的纯 K8s 节点执行）；测试主动开启全部三层正文采集开关以反向实证 `RuntimeVerification` 硬关正文落库。
  - **实测结果（合计 20/20 连续 PASS，零抖动）**：
    1. **远程 3 节点 k3s（`v1.37.3+k3s1`，`master`/`work1`/`work2`，`linux/amd64`，隔离 `TunnelOnly` 隧道与仅放行测试控制面端口的只增 `NetworkPolicy`，零触碰 `opengent-system`）**：`TestRuntimeGateBMatrixKubernetes` `443.22s` PASS — `full`（5 CLI，`gate-b-antigravity-claude-code-codex-opencode-pi`，`sha256:871b9482a438...`）**5/5 连续 PASS**（`work1:3, work2:2`，单轮 `1m6.9s–1m10.1s`，`consumed=5/5`、`t3_restarts=5/5`、`unmatched=0`、`fallback=0`、`body_rows=0/0`）；`base`（0 CLI → `t3`，`gate-b-t3`，`sha256:15f440bb20a9...`）**5/5 连续 PASS**（`work1:4, work2:1`，单轮 `13.5s–14.3s`，`selfcheck` `claude=skip`/`codex=skip`、`consumed=1/1`、`t3_restarts=1/1`、`body_rows=0/0`）；每轮均实证 K8s `AgentInstance`/`StatefulSet`/`Pod`/`PVC` 彻底清理，且结束后 `opengent-system` 全部 5 个现网 Pod UID 零变更、零重启。
    2. **本机真实加固 Docker（`linux/arm64`）**：`TestRuntimeGateBMatrixDocker` `253.24s` PASS — `full` **5/5 连续 PASS**（`43.7s–46.0s`，`consumed=5/5`、`t3_restarts=5/5`、`body_rows=0/0`）+ `base` **5/5 连续 PASS**（`4.46s–4.54s`，`consumed=1/1`、`t3_restarts=1/1`、`body_rows=0/0`），每轮实证容器与双卷彻底清理。
- **归档收口状态（M5 完成）**：经产品负责人确认，默认 `promotion_requires` 已正式由 `["selfcheck"]` 切换为 `["selfcheck", "gate_b"]`（显式配置 `["selfcheck"]` 仍保留对历史 D-070 报告与未内置 `og-gate-b-step` 旧镜像的向后兼容，同步更新 `openapi.yaml`、`docs/runtime/arch-capabilities.md` 与 Skill 参考），本推进计划同步迁入 `docs/archive/plan-verification-harness.md` 并标记为 `已完成`。后续长期未决边界（PRD §18.2 `#28–#30` Compute Fleet 与真实云 OpenSandbox/Daytona/Vercel 沙箱）继续按 [prd-opengent.md](../design/prd-opengent.md) §18.2 与 `docs/runtime/` 持续跟踪。
