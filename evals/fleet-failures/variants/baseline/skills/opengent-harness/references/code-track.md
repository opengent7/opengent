# Code Track：OpenGent 代码库 7 层演进清单（P0–P2）

> 原则：只做高 ROI、零假绿、保内循环速度的工程升级；严禁一次性大拆 `service`、全仓强制 mutation score 或无依据自动刷新基线。

## P0（首波已落地 + 紧邻续做）

| 项 | 状态 | 落点与验收 |
| --- | --- | --- |
| 统一零依赖执行器与双轨盘点 | 已落地 | `scripts/harness-audit.mjs` + `scripts/harness-audit.test.mjs` + `Makefile` (`harness-fast`/`inventory`/`changed`/`int`) |
| `proptest` `Fatalf`/`panic` 诊断与复现钩子 | 已落地 | `server/internal/pkg/proptest/proptest.go`（`defer` 日志 + `PROPTEST_SEED` / `PROPTEST_ITER`） |
| 已合并迁移不可变双保险 | 已落地 | `server/internal/store/migrations.sum` + `TestMigrationsImmutable` + `--base` git diff `--no-renames -z` |
| `TestMain` `-test.list` 跳过 PG 启动 | 已落地 | `server/test/auth_integration_test.go`（毫秒级枚举，提速 CI 分片） |
| Gateway 实例/预览凭据剥离对等守卫 | 已落地 | `server/internal/gateway/invariants_test.go` (`TestInstanceAndPreviewStripIdenticalPlatformCredentials`) |
| `RuntimeVerification` 禁引 `internal/eval` | 已落地 | `server/.golangci.yml` (`depguard.rules.runtime-verification-no-eval`) |
| 审计分类契约与精确断言 | 续做 | `operations_test.go` 与 `audit_log_integration_test.go` 已覆盖全部 OpenAPI 写操作与例外表；剩余：敏感读契约化、4 个动作名对齐与扩展 `TestHighSensitivityAuditPrecision` |
| Gateway 实例转发凭据清理收敛 | 已落地 | `gateway/instance.go` 与 `gateway/preview.go` 共用 `scrubInstanceForwardRequest` 与 `stripGatewayCookie`，`/p/` 保持无缓冲流式契约 |

## P1（深模块、死代码与跨组件故障模型）

1. **首个深模块提取试点：`server/internal/service/variantretry/`**
   - 从 `custom_image_build.go` 提取变体重试状态机（`Begin` / `Cancel` / `ObserveFailure` / `Expire`），用互斥结果枚举替换 `(recorded, cancelled bool)`，以现有 `custom_image_build_test.go` 3 个回归场景为行为契约。
   - 后续按相同模式增量收拢 `instance.go`（`ActionOptions.Force` vs `ActionForceDelete` 入口归一化）与 `model_route_health.go`（六元组返回收敛为强类型快照结构）。
2. **死代码增量清道夫（先诊断、后阻断新增）**
   - Go：固定版本 `golang.org/x/tools/cmd/deadcode` 分析全部 `cmd/*` 入口，排除生成代码、公开 SDK 与动态注册驱动。
   - Admin Web：试点 `knip`（显式配置 TanStack Router、`routeTree.gen.ts`、Vitest、Playwright 与 `@opengent/sdk` 边界）。
3. **跨组件故障边界模型（复制 `wal_modelcheck_test.go` 范式）**
   - **Lifecycle Drain → Stop fencing**：证明旧运行代次不能停止新实例、未确认 Stop 不释放恢复保护、控制面重启可收敛。
   - **Tunnel 会话交接**：证明旧会话断开不误清新 owner、持久确认跟随实际传输会话。
   - **Model Gateway 尝试账本差分模型**：证明未登记尝试不打上游、首字节发出后禁止重试切换、终态结算不重复。

## P2（周期重型验证）

- **定向 Mutation Testing（仅隔离周期任务，严禁入 `make test`）**：每次选取 10–20 个高危变体，聚焦 `CheckAction` 权限判定、`stripCookie`、`ForbiddenHost`/私网判定、Gateway 首字节后禁重试、Stop 代次校验。
- **限时 Fuzz 周期扫荡**：16 个 Go Fuzz 目标通过 `scripts/go-fuzz.sh` 按周定时跑，失败语料入 `testdata/fuzz/` 随修复提交。
- **TLA+ / PlusCal 试点（可选）**：仅在 Go 内存模型难以穷举并发状态空间时，对受保护的 stop-fence / drain-holder / attempt-gate 协议建模并接 `operations` / `capability_drain_holders` trace 校验。
