---
name: opengent-harness
description: Applies OpenGent's 7-layer verification harness and dual-loop Code/Product Track invariants across repository changes. Use when planning, implementing, or reviewing non-trivial changes or auditing harness coverage.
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

# 2) 按当前 git 变更执行差分内循环预检（变更 Go 包、注释守卫、后端 audit.Entry -> Admin Web 审计文案对等、OpenAPI/Go SDK 兼容、Admin Web 规范守卫与同目录单测、t3code 快速差分检查、文档契约，以及审前必跑 E2E/集成与审后单次收口门禁提示）
make harness-preflight BASE=origin/main

# 2b) t3code 子模块单文件/差分快速内循环（自动校准 Node 26 PATH，支持 --fix 原地格式化、--browser 同目录浏览器测试、--scope auto|full|post-merge|worktree 上游合并后/工作区增量自动收敛，以及 i18n 变更时的 scripts/i18n-check.ts 校验，一并校验 lint/tsgo、同目录 <stem>.*.test.ts(x) 与单文件 React Compiler，避免裸调 vp/pnpm 报错或反复空跑 9500+ 文件全量 pnpm check）
./scripts/t3code-fast-check.sh --fix          # 或 make t3-fast-fix（涉及 *.browser.test.ts(x) 时追加 --browser）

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
| **Store & SQL Migrations**（`store/`、`migrations/`） | 已合并迁移不可修改/删除/重命名；新迁移按 `<64位sha256>  <filename>` 追加 `migrations.sum` 且两步前向兼容，强制 `TIMESTAMPTZ`、`TEXT+CHECK`（禁 `ENUM`）、复合外键 `ON DELETE SET NULL (<col>)`、`ENABLE`/`FORCE RLS`；新迁移策略与 `queries/*.sql` 均须单层标量 InitPlan `(SELECT app_tenant_id())`/`(SELECT app_platform_scope())`/`(SELECT app_user_id())` | L2（`migrations.sum` + `migrations_lint_test.go` + git diff）+ L3（RLS） | Codebase | Migrations / Multi-tenant RLS |
| **OpenAPI / HTTP / Service / SDK**（`api/`、`http/`、`service/`、`domain/`、`sdk/`） | Spec-first、不破坏已发布 `operationId`；JSON 请求/2xx 响应必带非空 `example` 且补齐 `400`/`401`/`404`（`notFoundExempt` 外）；handler 不泄漏 `store`/`sqlc` 类型；写与敏感读必经 `(*audit.Recorder).Record` 记录 `audit.Entry` 并同步 `opmeta.AuditResourceType` 与 `admin-web/src/i18n/locales/{en-US,zh-CN}/audit.json`；Go 工具一律 `cd server && go tool golangci-lint fmt <pkg>` / `go tool golangci-lint run <pkg>` / `go tool sqlc generate`，遵守 `gofumpt`/`copylocks`/`revive`/`QF1008`/`forbidigo`/`gosec`、`commentlint`/`check-comments.mjs`、`koanf` 测试字段显式归零及 `go-cmd-wiring-parity` | L1（深模块/类型）+ L2（`depguard`/`api-compat`/`spec_examples_test`）+ L3（SDK contract） | Codebase Contract | Spec-first / Audit red line |
| **Admin Web & Docs / CI**（`admin-web/`、`docs/`、`.github/`） | 改 UI 前必读 `.agents/skills/deslop-ui/SKILL.md`；`typecheck`/`vp lint`/双语 `locales/{en-US,zh-CN}`/`noLiteralText.test.ts`/`queryKeys.test.ts`（`...tenantKeys.*`）/`routeNamespaces.ts`/`terminology.test.ts`/`conventions.test.ts`/Playwright；`t3code/apps/web` 遵守 `gt-react` `<T>`/`useGT`、`Tooltip`、`compilerSafeAsync` 与无 `set-state-in-effect`；`docs/README.md` 三行抬头与索引一致；CI 过 `workflows_test.go` | L2（`check-doc-links` / `doccontract`）+ L3（Vitest/Playwright） | Governance / UI | [docs/README.md](../../../docs/README.md) |

---

## 3. 目标、交付与验收标准

- **任务目标**：把可机械判定的不变量持续下推至 L1–L6（详见 [layers-and-ratchet.md](references/layers-and-ratchet.md)），让 L7 仅保留语义权衡与安全/产品裁决；改动 Runtime / Sandbox / Gateway / Snapshot 时对照 [product-track.md](references/product-track.md) 评估沉淀为平台原语（严守三裁决分离）。
- **自主执行与证据优先**：排查问题先核验一手状态（HTTP 响应、日志、目标/项目/成员状态、`make harness-changed` / `make harness-fast`），在授权边界内自主完成修复与下推；保留无关脏文件（如 `t3code` 子模块）；属性测试失败直接用日志输出的 `PROPTEST_SEED=... PROPTEST_ITER=...` 单次复现；新增迁移仅向 `server/internal/store/migrations.sum` 追加新行，绝不改写已有行。
- **验收与发布标准**：
  - 完整 `make lint && make test` 或跨模型评审前必须先运行 `make harness-preflight BASE=origin/main`（内置 `go-cmd-wiring-parity`、`comment-hygiene`、`admin-web-audit-parity` 与 `t3code-fast-check.sh` 差分守卫）与 `make harness-fast`，并**在提审前完成 `harness-preflight` / `harness-changed` 输出的 `Pre-review E2E / Integration suites`（Playwright E2E / `make harness-int` / `-tags=integration`）**。每轮评审前对解析器/键路由/信任域/状态迁移逻辑做**全类别边界矩阵自审与表驱动单测**（一次性穷举全部键前缀/编码、认证代次与空值/畸形输入，严禁按评审单个反例挤牙膏式修补），中间修复轮仅运行 `make harness-preflight`、定向 `-race` 包单测及 `./scripts/t3code-fast-check.sh --fix [--browser]` 复验；**严禁在未获 `approved` 的独立盲审进行期间并行启动或每轮重跑 `Post-review closeout suites`（如 `vp run check:changed <base-sha> --compact`）及 10m+ 重型全量门禁（`make test-race`、完整 `make lint && make test`、`t3code` 全仓 `pnpm run check` / 双模式生产构建）**，待盲审收敛（`<= 2` 轮自主修复复检上限，仍有非阻塞问题或取舍时提交用户裁决）后在最终审定提交上单次跑完审后收口门禁。
  - 构建镜像或滚动更新环境时，必须以 `make publish-plan` / `scripts/publish-changed.sh`（或 `make harness-changed` 的 `Affected deploy targets`）覆盖全部受影响二进制，避免遗漏关联组件；当远端 SSH 主机无法直连镜像仓库需流式传镜时，必须使用 `./scripts/stream-images-ssh.sh --host <host> --pull-missing <image>...` 机械校验远端与镜像架构一致并开启 `COPYFILE_DISABLE=1`（严禁裸跑无架构校验的 `docker save | ssh docker load`）；后台镜像构建/拉取/推送必须设置明确的通知超时（`NotificationTimeoutSeconds`），并在超时后核验实际状态。
  - 交付汇报逐项区分 `PASS / FAIL / BLOCKED / NOT RUN`，并显式说明尚未覆盖的真实环境验证或待拍板事项；遇局部外部阻塞时完成其余可验证部分并精确说明阻塞原因。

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
