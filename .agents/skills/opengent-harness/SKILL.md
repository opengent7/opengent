---
name: opengent-harness
description: Applies OpenGent's 7-layer verification harness and dual-loop engineering/product methodology across both codebase evolution and product surfaces — Runtime images/rollouts/og-init, Sandbox drivers and instance lifecycle fencing, Model Gateway (/m/ and /p/), Snapshots, Break-glass, Egress, and Agent Eval readiness. Use when planning, implementing, or reviewing non-trivial changes, auditing harness coverage, triaging flaky/missing invariants, designing Runtime/Sandbox/Eval features, or running periodic repo reliability sweeps.
---

# OpenGent Dual-Loop Verification & Product Harness

本 Skill 将 **7 层软件可靠性下推棘轮（Shift-Down Ratchet）** 同时绑定到 OpenGent 的两条共演化轨道：
- **Code Track（研发自身）**：把反复出现的规则从第 7 层（Prompt / `AGENTS.md` / 人工评审）向下压到第 1–6 层机械不变量。
- **Product Track（产品反向指导）**：将同一批可验证原语沉淀为 OpenGent Runtime / Sandbox / Eval 能力，同时严守三裁决分离与 D-129/D-142 隐私边界。

所有入口均强绑定仓库相对路径与零依赖脚本，**不依赖特定 Agent 客户端、个人记忆或单机定时任务**。

---

## 1. 标准执行入口（任何人、任何环境一致）

```bash
# 1) 非平凡改动前/后：离线快速门禁（文档、符号链接、conventions/domain/doccontract/proptest、migrations.sum、Gateway 凭据剥离对等）
make harness-fast

# 2) 按当前 git 变更执行差分内循环预检（变更 Go 包、OpenAPI/Go SDK 兼容、Admin Web 规范守卫与同目录单测、文档契约）
make harness-preflight BASE=origin/main

# 3) 按当前 git 变更自动路由到受影响曲面、必守不变量与内循环命令（传 BASE=origin/main 一并跑迁移 git diff 不可变检查）
make harness-changed BASE=origin/main

# 4) 输出双轨客观事实盘点（不打主观分、不自动刷新基线）
make harness-inventory

# 5) 按风险 Profile 跑白名单集成测试（解析 go test -json 防零匹配假绿；支持 DRY_RUN=1 预览）
make harness-int PROFILE=security    # 可选：security | provider | recovery | runtime
```

**通用结果口径**（向用户或 PR 汇报时必须逐项区分，禁止把跳过/阻塞报成通过）：
- `PASS`（退出码 `0`）：实际执行且通过断言。
- `FAIL`（退出码 `1`）：检测到确定性违反。
- `BLOCKED`（退出码 `2`）：必需工具、Docker、发布标签或 git 基线不可用（绝不静默退回 `HEAD~1`）。
- `NOT RUN`：本轮未选中；并明确区分本地单测、Fake 替身、CI 与真实环境/真实云沙箱验收。

---

## 2. 双轨曲面路由表（Surface → Invariant → Layer → Verdict → Red Line）

动手修改代码或设计产品方案前，先按改动曲面定位对应约束（安全红线原文见 [AGENTS.md](../../../AGENTS.md)，不在此复述）：

| 改动曲面 | 核心不变量 | 优先下沉层级 | 裁决面（Verdict） | 关联红线 / 止停门 |
| --- | --- | --- | --- | --- |
| **Runtime / `og-init` / Rollout**（`runtime/`、`oginit/`、`runtimeagent/`、`runtime_verification*`） | `RuntimeVerification` 仅采信确定性证据；验证绑定 digest/版本；默认阻断个人订阅登录（R8） | L2 (`depguard`) + L3 + L5（Replay Gate B） | `RuntimeVerification`（严禁混入随机 `AgentEval`） | D-070 / R8 / D-131 / [spec-opt-in-switches.md](../../../docs/runtime/spec-opt-in-switches.md) |
| **Sandbox / Lifecycle / Tunnel / NodeAgent**（`provider/`、`lifecycle/`、`nodeagent/`、`operator/`、`tunnel/`） | 旧代次不得停止新实例；未确认 Stop 不得释放恢复保护（D-068）；新能力须声明 `Capabilities` + `providertest` | L1（枚举/状态机）+ L3（proptest）+ L4/L5（fencing 模型） | `ProviderConformance`（Fake ≠ 真实云验收） | D-068 / D-149（PRD §8.9） |
| **Model Gateway & Egress**（`gateway/`、`modelgateway/`、`egress/`） | 实例/预览转发剥离同等平台凭据；`/p/` 流式无缓冲；`/m/` 默认元数据留存且关闭即清库；Eval 仅凭 mTLS 实例证书归因（排除虚拟 Key，剥离 `X-OpenGent-Trial*`）；禁云元数据/默认拒私网 | L2 + L3（wire/fuzz/proptest）+ L5 | Codebase + Security | D-076 / D-129 / D-142 / D-144 |
| **Snapshots & Secrets**（`snapshot/`、`secret/`） | 实例级数据密钥加密；不跨实例去重（D-058）；密钥信封加密、只写不回显明文 | L1 + L3（archive proptest） | Codebase + Data Protection | D-058 / D-068 / Secrets red line |
| **Store & SQL Migrations**（`store/`、`migrations/`） | 已合并迁移不可修改/删除/重命名；新迁移仅追加 `migrations.sum` 且两步前向兼容；保持 RLS 全覆盖 | L2（`migrations.sum` + SQL 静态守卫 + git diff）+ L3（RLS） | Codebase | Migrations / Multi-tenant RLS |
| **OpenAPI / HTTP / Service / SDK**（`api/`、`http/`、`service/`、`domain/`、`sdk/`） | Spec-first、不破坏已发布 `operationId`；handler 不泄漏 `store`/`sqlc` 类型；写与敏感读必审计 | L1（深模块/类型）+ L2（`depguard`/`api-compat`）+ L3（SDK contract） | Codebase Contract | Spec-first / Audit red line |
| **Admin Web & Docs / CI**（`admin-web/`、`docs/`、`.github/`） | `typecheck`/`vp lint`/i18n/Playwright；`docs/README.md` 三行抬头与索引一致；CI 过 `workflows_test.go` | L2（`check-doc-links` / `doccontract`）+ L3（Vitest/Playwright） | Governance / UI | [docs/README.md](../../../docs/README.md) |

---

## 3. Shift-Down Ratchet 工作流（6 步）

1. **先盘点再动手（证据优先于假设）**：
   - 排查故障或线上行为前，先读取真实 HTTP 响应、`server`/`gateway` 日志以及目标/项目成员归属与规格配置，严禁在未核验一手状态前臆测用户角色、认证状态或集群拓扑。
   - 修改代码前运行 `make harness-changed`（或 `make harness-fast`），确认基线提交、脏文件、受影响曲面以及自动推导的 `Affected deploy targets`（保留既有无关改动，例如 `t3code` 子模块）。
2. **下推优先于加提示词**：每遇到一类回归或评审意见，先按 [layers-and-ratchet.md](references/layers-and-ratchet.md) 追问“L1–L6 哪一层能机械判定？”——只有 L1–L6 无法判定的问题才留在 L7。
3. **验证与复现闭环**：Go 属性测试失败后直接用日志输出的 `PROPTEST_SEED=... PROPTEST_ITER=...` 单次复现；新增迁移只向 `server/internal/store/migrations.sum` 追加新行，严禁改写已有行。
4. **差分预检与有界收敛**：在完整 `make lint && make test` 或跨模型评审前必须运行 `make harness-preflight BASE=origin/main`；每轮评审合并处理全部发现，中间修复轮运行 `make harness-preflight`，不要重复运行完整套件；临时跨模型评审最多进行 2 轮修复与复检，仍有非阻塞问题或取舍时提交用户裁决。
5. **双轨反哺检查**：改动 Runtime / Sandbox / Gateway / Snapshot 时，对照 [product-track.md](references/product-track.md) 检查是否可沉淀为平台原语（且严守三裁决分离）。
6. **最终验证、增量发布对齐与诚实汇报**：
   - 通过 `make harness-fast` 与 `make harness-preflight`（内置 `go-cmd-wiring-parity` 机械保证新增 `server/internal/*` 生产包均已接入 `server/cmd/*`，杜绝未接线即宣告完成）后，收敛后的最终差异只运行一次完整 `make lint && make test`，并输出每项检查的 `PASS / FAIL / BLOCKED / NOT RUN`，明确标注尚未覆盖的真实环境或待拍板项。
   - 执行镜像构建或环境滚动更新时，以 `make publish-plan` / `scripts/publish-changed.sh`（或 `make harness-changed` 的 `Affected deploy targets`）为准收齐全部受影响二进制（例如同时更新 `server` 与 `gateway`），禁止凭直觉只单独发布 `server`；所有后台镜像构建/拉取/推送任务必须设置明确的通知超时（`NotificationTimeoutSeconds`），防止网络半开连接静默挂起。

---

## 4. 未决事项止停规则（Stop Rule）

触发以下任一条件时，**立即停止并在回复中向用户请示，禁止擅自编码拍板或新造 `D-xxx` 编号**：
- 触及 [prd-opengent.md](../../../docs/design/prd-opengent.md) §18.2 新增未决项，或未立前置 ADR 即实施 Compute Fleet Phase 1B 单云厂商/地域/数据处理方驱动（`#28–#30` 治理基线已由 D-148 / D-149 定案，但 Eval 仍严禁在 Fleet 自动扩缩容或自动删盘）。
- 试图放开已由 [D-144](../../../docs/design/decisions.md) 明确拒绝或限定的边界：绕过 D-144 `#31` 双层摘要批准/通配符禁令、放开 D-099 原生共享订阅、`durable ↔ ephemeral` 互转、跨实例共享快照 pack、`/m/` 影子流量、录制成员交互会话，或将随机 `AgentEval` 接入 `RuntimeVerification` 晋升路径。

---

## 5. 参考手册

- 7 层下推判定树与形式化/DST 准入门槛：[references/layers-and-ratchet.md](references/layers-and-ratchet.md)
- Code Track（P0–P2 工程演进清单）：[references/code-track.md](references/code-track.md)
- Product Track（Runtime / Sandbox / Eval 反向产品设计）：[references/product-track.md](references/product-track.md)
- 周期巡检与跨平台执行配方（本地 / GitHub Actions / T3 定时任务 / 平台能力中心自举）：[references/cadence.md](references/cadence.md)
- 完整双轨演进归档计划：[docs/archive/plan-verification-harness.md](../../../docs/archive/plan-verification-harness.md)
