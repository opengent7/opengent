# Product Track：7 层方法论反向指导 Runtime / Sandbox / Eval 产品设计

## 1. 双循环共演化原则（Dual-Loop Thesis）

OpenGent 内部研发（用 Agent 演进 OpenGent）与外部产品（让客户的 Agent 可靠运行）共享同一个核心载体：**受策略约束、可快照、可隔离复现的 Coding Agent 执行环境**。

> **共演化准则**：我们在内部采用的每一项 L1–L6 工程原语，应优先评估能否沉淀为产品能力；每一项新的 Runtime / Sandbox / Eval 产品原语，应先在 OpenGent 自身仓库通过 dogfooding 验证。

---

## 2. 三裁决面硬分离（不可混同）

共享隔离、配额、清理与审计底层设施，但**裁决结果与数据结构严格分离**：

| 裁决面 | 目标 | 确定性要求 | 能否触发 `auto_promote` |
| --- | --- | --- | --- |
| **`RuntimeVerification`** | 验证镜像、进程、`og-init` 契约、权限与 Gate B 端到端链路 | 确定性（Replay 固定模型响应，**禁真实模型外呼**；仍须校验请求序、工具参数与夹具完整消费） | 仅在所有必需项（含环境/digest/版本绑定）完整通过时允许；默认仍为 `manual` |
| **`ProviderConformance`** | 验证执行目标生命周期、出站、持久性与 D-068 恢复契约 | 区分 Fake 替身与真实 Docker/K8s/云沙箱证据 | 仅标记目标适配度，不替代真实云验收 |
| **`AgentEval`** | 评估模型/Prompt/Skill/Agent 版本的任务通过率、成本、延迟与行为回归 | 随机（受模型采样、限流、网络波动影响） | **默认 Advisory（建议态）**，代码层 `depguard` 禁止发布晋升路径依赖 `internal/eval` |

---

## 3. 分层产品演进方向

### 3.1 Runtime（`og-init` / `runtime-agent` / `runtime/Dockerfile` / `ManagedPolicy`）

- **R1 · 两级 Checkpoint**：内层复用 T3 隐藏 git-ref 做回合级回滚；外层平台快照 v2 仅用于里程碑、重建与 Fork（不把重型 drain+stop 快照压进每回合）。
- **R2 · 声明式验证原语 `run_verify`**：`og-init` 新增受资源与超时限制的 `run_verify` 操作，执行仓库声明的验证配方，**仅向控制面回传元数据**（退出码、耗时、用例数、配方 digest），原始输出留在实例卷内（遵循 D-129 默认基线）；通过新 `features` 标记灰度协商。
- **R3 · 平台侧 Pre-PR 门禁（L6 替代 L7 Prompt）**：复用 `/opt/opengent/bin` PATH 前置包装模式（同 R8 个人登录拦截），支持租户可选开启“验证未绿禁止 `git push` / 创建 PR”（默认关闭）。
- **R4 · Hermetic 验证出站配置**：`run_verify` 期间临时收窄出站为“依赖镜像源 + 对象存储”，复用现有临时出站规则与过期机制。
- **R5 · 运行时不变量低基数指标**：暴露如 `opengent_invariant_violation_total{name}` 的纯元数据计数，永不含正文或密钥。
- **R6 + R7 · Replay 驱动的确定性 Gate B**：新增经摘要锁定的 Model Gateway `replay` 夹具插件（仅服务人工编写的合成协议夹具，严禁未匹配请求回退真实模型），驱动 `selfcheck` 覆盖 PRD §9.4 Gate B（建线程、流式输出、读写文件、权限确认、切换权限模式、取消回合、重启恢复、Checkpoint 回滚）。

### 3.2 Sandbox（`provider/sandbox/*` / K8s / Docker / Egress）

- **扩展 `provider.Capabilities`**：按现有“声明能力、上层降级”规则，增量评估 `Fork`、`Ephemeral`、`WarmPool`/`FastResume`、`EgressProfiles` 并配套 `providertest` 用例。
- **Fork MVP 不破密钥隔离**：先以“将父快照恢复至新实例，子实例首次快照签发独立 `snapshot_key`”落地（接受 N× 存储成本，严守 D-058）。
- **控制面故障注入包装器 `provider/faulty`**：以假时钟 + 丢包/重复/乱序注入测试 `Ensure`/`Stop`/`Delete` 与 `node_result`，直击 stop-fence / drain-holder / `attempt_gate` 不变量。
- **隔离与合规**：Eval/Fork 实例继承 `owner_id` 保持成员私有；强制经 `/m/` 路由（遵循 R8）；内容型评分器运行在试炼沙箱内，仅回传评分元数据。

### 3.3 Eval 与反馈闭环

```text
EvalSuite = seed (snapshot_id | git ref@sha) + task set + grader set + verify recipe digest
EvalRun   = matrix over {driver x agent version x runtime version x route group x sandbox_level}
EvalTrial = isolated trial instance -> run -> in-sandbox deterministic graders -> metadata row -> cleanup
```

- **Grader 优先级遵循 7 层顺序**：先跑 L2/L3/L6（hermetic 仓库测试、diff 级 mutation、契约/api-compat）与 L5（`/m/` 账本 token/延迟/失败切换元数据）；L7（LLM-as-judge）严格受 D-129 开关管控。
- **差分对比用 Trial 级 A/B**（每组绑定独立路由组或版本），**避免 Gateway 影子复制流量**（防双倍费用与 D-076/D-129 内容策略冲突）。
- **能力中心自举**：将 `.agents/skills/opengent-harness` 通过 OpenGent 能力中心以租户 Skill 下发（同样经过 `skill_scan_high_action` 安全扫描），实现内部方法论与客户能力闭环。

---

## 4. 已定案边界（D-144 / D-148 / D-149）与实施前置闸门

1. **已由 [D-144](../../../../docs/design/decisions.md) 正式拍板（归档推进计划见 [plan-verification-harness.md](../../../../docs/archive/plan-verification-harness.md)）**：
   - **`#31` 社区订阅插件双层准入**：禁通配符、不放开 D-099；平台委托开关 `allow_tenant_subscription_plugin_approval`（默认关）+ 租户精确 `spec@version` & `integrity` 摘要批准 + 只追加 `plugin_eval_approvals` 表（默认单路由并发 1、撤销/digest 变化即阻断、结构性排除出 `RuntimeVerification`）；法务条款责任由批准方承担。
   - **`data_class=ephemeral`（部分修订 D-068 / D-070）**：`agent_instances.data_class` + `ephemeral_instance_leases`（`FORCE RLS` + 不可变触发器 + 先写 `deleting` 意图再删 Provider + `purge_verified_at` 实证防提前释放）；OpenSandbox 用 `deleteOnSandboxTermination=true` + `ephemeral-v1` + 删后核验；`RuntimeVerification` 迁入 `ephemeral`。
   - **Fork 保持 D-058 不变**：拒绝跨实例共享 pack；同租户同所有者一次性带 TTL 经审计 `restore` 密钥授权（期间钉死源快照防 GC，父密钥不落库至子实例）；Eval 默认用 `git ref@sha`。
   - **Gate B（部分修订 D-070）**：四态覆盖 `passed | failed | not_run | blocked`；DB 持久化 Replay 计数器支持跨 T3/Gateway 重启实证 `restart_t3`；统一 `required-gate` 评估器默认 `manual` + `promotion_requires=["selfcheck", "gate_b"]`（支持显式覆盖 `["selfcheck"]` 兼容旧镜像）。
   - **Eval 正文采集三层门控（补充 D-129 / D-142）**：`platform.allow_body_capture && tenant.eval_body_capture && eval_suite.capture_enabled`；仅凭 mTLS 实例证书 → 租约归因（剥离 `X-OpenGent-Trial*`，排除 `ModelKeyEntry` 虚拟 Key）；独立 `eval_trial_payloads` 接 D-142 epoch fencing 与同事务清库；MVP 拒绝录制成员交互会话。
   - **正式否决 `/m/` 影子流量**：统一走 Trial 级 A/B。
2. **已由 [D-148 / D-149](../../../../docs/design/decisions.md) 收口（PRD §18.2 `#1–#31` 零未决项）与剩余止停规则**：
   - **`#28`（D-148）**：桌面个人环境阶段性沿用上游 T3 Connect（默认关，确认弹窗与 `allow_model_virtual_keys` 双向风险告知已落地），暂缓自建个人中继，保持本地验证内循环独立于平台服务。
   - **`#29`/`#30`（D-149，设计基线未实施）**：确立 Compute Fleet「共享主机 + 独立实例」、首期租户 BYOC（Phase 1A 已有 K8s/K3s → Phase 1B 单云 Docker VM，排除 SSH）、开停与人工销毁分离及 D-068 护栏；**继续受止停规则保护**：进入 Phase 1B 实施前须另立前置 ADR 锁定唯一首发云厂商/地域/数据处理方，且 Eval 仍结构性排除在 Fleet 自动扩缩容或自动删盘之外（仅用静态租户目标与配额）。
