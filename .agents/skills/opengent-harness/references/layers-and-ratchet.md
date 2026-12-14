# 7 层可靠性下推判定树与 OpenGent 现有防线目录

## 1. Shift-Down 判定顺序（从最低熵层开始）

遇到任何缺陷、事故或反复出现的评审意见，按 L1 → L7 依次尝试拦截，**命中即止，不再上浮堆砌 Prompt**：

1. **L1 · Codebase shape**：能否让非法状态在类型/构造器/状态机枚举中不可表示？能否用深模块收拢跨文件不变量？能否删掉旧 API/死代码避免 Agent 照抄？
2. **L2 · Static analysis**：能否用 `depguard`、`forbidigo`、`go/packages` 类型测试（如 `TestHandlerDoesNotUseStoreTypes`）、`migrations.sum`、`doccontract`、`check-doc-links.mjs` 或 `api-compat` 在运行前拦截？报错信息必须指明替代用法。
3. **L3 · Testing**：能否用 `proptest`（属性/状态机）、原生 Fuzz、Provider 一致性契约、三语言 SDK 契约、真实 PG 集成测试或定向 Mutation 守住行为不变量？避免 mock-heavy 的结构自嗨单测。
4. **L4 · Formal methods**：仅用于有限状态图穷举或高并发跨组件协议（如 Drain → Stop fencing、WAL 2PC、Tunnel 会话交接）。
5. **L5 · Runtime & DST**：能否用合成夹具/故障注入包装器做确定性模拟，或在运行时以低基数指标 + fail-closed 拒绝危险操作（**共享 Gateway/控制面禁止用 `panic` 终止进程**）？
6. **L6 · Feedback loop**：该检查能否在秒级内循环给出确定性复现（如 `PROPTEST_SEED`）？高耗时检查（Fuzz / Mutation / 全量集成）下沉到周期任务与 CI，不阻塞日常内循环。
7. **L7 · Agent judgment**：仅保留不可机械判定的语义权衡、安全威胁建模、一手运行态日志/HTTP 证据优先于主观假设、未决产品决策与剩余风险说明。一旦规则下沉至 L1–L6，从规则文档瘦身移除。

---

## 2. OpenGent 现有 L1–L6 机械防线速查

| 层级 | 现有载体 | 位置 |
| --- | --- | --- |
| L1 | OpenAPI + `sqlc` + `buf` + CRD + 三语言 SDK 生成；禁 `util`/`common`/`helper` 包 | `Makefile` (`gen`)、`server/conventions_test.go` |
| L2 | `depguard` 分层与 `runtime-verification-no-eval`、`forbidigo`、`layering_test.go`、`go-cmd-wiring-parity`（`server/internal/*` -> `server/cmd/*` 生产接线完整性）、`migrations.sum` + SQL 词法守卫、`doccontract`、`workflows_test.go`、`check-doc-links.mjs`、`api-compat` | `server/.golangci.yml`、`scripts/harness-audit.mjs`、`server/internal/store/migrations_lint_test.go`、`server/internal/doccontract/`、`scripts/check-doc-links.mjs` |
| L3 | 确定性 Go `proptest`（带 `defer` 诊断与 `PROPTEST_SEED`/`PROPTEST_ITER` 复现）+ TS `proptest.ts`；16 个 Fuzz 目标；`providertest`；RLS 覆盖集成测试；Gateway 凭据剥离对等测试；SDK 契约；Playwright + a11y | `server/internal/pkg/proptest/`、`admin-web/src/test/proptest.ts`、`scripts/go-fuzz.sh`、`server/internal/gateway/invariants_test.go` |
| L4/L5 | 19 态生命周期图穷举；NodeAgent `crashFS` WAL 2PC 断电/EIO 模型检查器；`RuntimeVerificationService` + 灰度失败暂停；OTLP 默认 metadata-only | `server/internal/domain/lifecycle_invariants_test.go`、`server/internal/nodeagent/wal_modelcheck_test.go`、`server/internal/telemetry/otlp_test.go` |
| L6 | `scripts/harness-audit.mjs`（`fast` / `preflight` / `inventory` / `changed` 含增量发布目标推导 / `int`）；`publish-changed.sh` 显式 `--targets` 漏发告警；`TestMain` `-test.list` 零 PG 启动；CI 6 分片 `go-test-shard.sh`；`pr-prep` | `scripts/harness-audit.mjs`、`scripts/publish-changed.sh`、`server/test/auth_integration_test.go`、`scripts/ci/go-test-shard.sh` |

---

## 3. 新增形式化 / DST 模型的 5 条准入门槛

严禁为追求形式化而引入全局事件溯源、通用规范 DSL 或无界全仓模型。新增每个 L4/L5 模型前必须书面回答以下 5 问：
1. **业务不变量**：它具体证明哪条安全/数据不变量？
2. **交错缺口**：现有单测、属性测试或集成测试为何无法覆盖该并发/故障交错？
3. **反例来源**：对应的真实历史故障类别或可构造反例是什么？
4. **运行预算与归属**：单次耗时预算（默认入 `make test` 须 ≤5s，否则归周期任务）与维护责任包？
5. **违约处置**：运行时检测到违约时的安全 fail-closed 降级与恢复路径是什么（不 `panic` 杀共享进程）？
