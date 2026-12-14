# 技术决策日志历史分卷（归档）

> 状态：已完成（只读历史分卷：已废弃决策与 D-140 前常规 T3 Code 基线同步日志原文）
> 最后核对：2026-12-14（从 `docs/design/decisions.md` 分流归档 26 条历史记录：6 条已废弃决策 + 20 条常规 T3 Code 同步日志）
> 关联代码：无

本文件保存从 [decisions.md](../design/decisions.md) 分流出来的历史原文（只读，不改写）。

- **编号唯一性**：本卷中的所有 `D-xxx` 编号全局保留、永不复用（由 `scripts/check-doc-links.mjs` 跨卷校验）。
- **活跃决策**：现行有效、部分修订或待确认的技术决策见 [decisions.md](../design/decisions.md)；常规 T3 Code 上游同步台账见 [dev-t3code-sync.md](../runtime/dev-t3code-sync.md)（D-140）。
- **说明**：涉及现行产品策略的 `D-112` / `D-113`（遥测默认关闭与统一语言设置）及 `D-101`（版本号跟随基线）保留在活跃主卷中。

### 分卷目录

| 编号 | 类别 | 日期 | 摘要 / 替代决策 |
| --- | --- | --- | --- |
| [D-139](#d-139-t3-code-基线更新到上游-main-726c83dd122026-12-12有效) | T3 基线同步 | 2026-12-12 | 上游 main `726c83dd12`（0.1.15） |
| [D-138](#d-138-t3-code-基线更新到上游-main-56939697612026-12-11有效) | T3 基线同步 | 2026-12-11 | 上游 main `5693969761`（0.1.15） |
| [D-135](#d-135-t3-code-基线更新到上游-main-03aa57aa652026-12-10有效) | T3 基线同步 | 2026-12-10 | 上游 main `03aa57aa65`（0.1.15） |
| [D-132](#d-132-t3-code-基线更新到上游-main-378973a2e02026-12-09有效) | T3 基线同步 | 2026-12-09 | 上游 main `378973a2e0`（0.1.15） |
| [D-130](#d-130-t3-code-基线更新到上游-main-d6af543d8fv01152026-12-08有效) | T3 基线同步 | 2026-12-08 | 上游 main `d6af543d8f`（v0.1.15，Node 26.14.0） |
| [D-125](#d-125-t3-code-基线更新到上游-main-5f8c0174262026-12-07有效按编号倒序排列注意与模型网关预设健康面板-d-125a-区分) | T3 基线同步 | 2026-12-07 | 上游 main `5f8c017426`（0.1.14；与 D-125a 区分） |
| [D-124](#d-124-t3-code-基线更新到上游-main-67bcb9f534v01142026-12-06有效注意与模型网关多协议路由扩展-d-124a-区分) | T3 基线同步 | 2026-12-06 | 上游 main `67bcb9f534`（v0.1.14；与 D-124a 区分） |
| [D-121](#d-121-t3-code-基线更新到上游-main-cc050e021a2026-12-04有效) | T3 基线同步 | 2026-12-04 | 上游 main `cc050e021a`（0.1.13） |
| [D-120](#d-120-t3-code-基线更新到上游-main-e0661db2c82026-12-03有效) | T3 基线同步 | 2026-12-03 | 上游 main `e0661db2c8`（0.1.13，GT v12） |
| [D-117](#d-117-t3-code-基线更新到上游-main-2bc37d97182026-12-01有效) | T3 基线同步 | 2026-12-01 | 上游 main `2bc37d9718`（0.1.13） |
| [D-116](#d-116-t3-code-基线更新到上游-main-571203911cv01132026-11-30有效) | T3 基线同步 | 2026-11-30 | 上游 main `571203911c`（v0.1.13） |
| [D-111](#d-111-t3-code-基线更新到上游-main-c5918e5d24v0111-之后-725-个提交2026-11-24有效) | T3 基线同步 | 2026-11-24 | 上游 main `c5918e5d24`（0.1.11+725） |
| [D-110](#d-110-t3-code-基线更新到上游-main-83119ae8bdv0111-之后-468-个提交2026-11-23有效) | T3 基线同步 | 2026-11-23 | 上游 main `83119ae8bd`（0.1.11+468） |
| [D-109](#d-109-t3-code-基线更新到上游-main-e7b1b88befv0111-之后-132-个提交2026-11-21有效) | T3 基线同步 | 2026-11-21 | 上游 main `e7b1b88bef`（0.1.11+132） |
| [D-107](#d-107-t3-code-基线更新到上游-main-c7157d376dv0111-之后-33-个提交2026-11-20有效) | T3 基线同步 | 2026-11-20 | 上游 main `c7157d376d`（v0.1.11+33；确立 merge commit 规范，已沉淀至 `dev-t3code-sync.md`） |
| [D-104](#d-104-t3-code-基线更新到上游-main-6fd14f46d6v0110-之后-366-个提交2026-11-19有效) | T3 基线同步 | 2026-11-19 | 上游 main `6fd14f46d6`（v0.1.10+366；macOS LC_UUID 修复已沉淀至 `dev-desktop-release.md`） |
| [D-103](#d-103-t3-code-基线更新到上游正式标签-v01102026-11-17有效) | T3 基线同步 | 2026-11-17 | 上游正式标签 `v0.1.10`（Node 26.13.1） |
| [D-102](#d-102-t3-code-基线更新到上游-main-afff0d3efev019-之后-846-个提交2026-11-13有效) | T3 基线同步 | 2026-11-13 | 上游 main `afff0d3efe`（v0.1.9+846） |
| [D-099](#d-099-模型网关的-chatgpt-订阅账户暂缓实施2026-11-06已废弃见-d-145) | 已废弃 | 2026-11-06 | 模型网关 ChatGPT 订阅暂缓实施（已废弃，见 D-145） |
| [D-094](#d-094-t3-code-基线更新到上游-main-bb4afa5425v017-之后-25-个提交2026-11-05有效) | T3 基线同步 | 2026-11-05 | 上游 main `bb4afa5425`（v0.1.7+25） |
| [D-093](#d-093-平台不为成员代为连接-ssh-主机成员机器由桌面端经本机-ssh-安装2026-11-04已废弃见-d-098) | 已废弃 | 2026-11-04 | 成员 SSH 主机本机安装（已废弃，见 D-098） |
| [D-092](#d-092-成员-ssh-机器的连接信息只在客户端本地停用冻结删除即清理规格开关决定能否使用2026-11-04已废弃见-d-098) | 已废弃 | 2026-11-04 | 成员 SSH 连接信息与冻结规则（已废弃，见 D-098） |
| [D-091](#d-091-成员自助-ssh-机器按账号归属开关关闭只冻结新增能力2026-11-02已废弃见-d-098) | 已废弃 | 2026-11-02 | 成员自助 SSH 机器归属与开关（已废弃，见 D-098） |
| [D-062](#d-062-e2b-协议驱动按-e2b-官方行为实现方言在驱动内识别runtime-镜像自带-cubesandbox-的-envd2026-10-19已废弃见-d-128) | 已废弃 | 2026-10-19 | E2B 单驱动方言识别策略（已废弃，见 D-128） |
| [D-037](#d-037-开发测试阶段桌面安装包使用自签名材料正式证书到位后改为-developer-id--authenticode2026-10-14已废弃见-d-087) | 已废弃 | 2026-10-14 | 开发测试阶段临时自签名约定（已废弃，见 D-087） |
| [D-035](#d-035-t3-code-基线升级到带-npm-制品的-nightly-3042源码与-runtime-同版本2026-10-13有效) | T3 基线同步 | 2026-10-13 | T3 Code 基线升级至 `v0.0.46-nightly.20261013.3042` |

## D-139 T3 Code 基线更新到上游 main `726c83dd12`（2026-12-12，有效）

- 背景：上游 main 已到 `726c83dd12`（`v0.1.16-nightly.20261211.6068`（`98a435d242`）之后 47 个提交），比 D-138 基线 `5693969761` 多 441 个提交；`apps/server/package.json` 版本仍为 `0.1.15`，`engines.node` 仍为 `26.14.0`，`packageManager` 仍为 `pnpm@12.26.0`。上游将根脚本 `typecheck` / `lint` 合并为 `pnpm check`（`vp run --filter @t3tools/marketing typecheck && effect-tsgo vp check`，`@effect/tsgo` 升级至 `0.76.2`），并引入 `t3code/no-mock-soup-in-tests` 与 `Story` 测试体系，裁剪了旧 mock-soup 测试文件。
- 决策：t3code#118（merge commit `dde1fef17e`）以 `0ec6253cc8`（PR #117 后）为基点合并上游，双架构归档与用户 Web 制品发布至 `registry.cn-hangzhou.aliyuncs.com/opengent/t3code:dde1fef17e` 并完成 `make t3-fetch` 往返校验，主仓库 gitlink 锁定 `dde1fef17e`，同时修复 `runtime/t3/build.Dockerfile` 的 `manifests` 阶段补拷 `.pnpmfile.cjs` 与 `apps/web/deps`（解决 PR #535 分层缓存后 `pnpm install --frozen-lockfile` 报 `ERR_PNPM_LOCKFILE_CONFIG_MISMATCH`）。非 i18n 冲突 13 处全部安全合入：`CodexAdapterV2.ts` 将 `opengentPlatform` 传入上游新抽离的 `codexTurnPermissions` 与 `codexLoadPermissions` 以保持容器内 `dangerFullAccess` 沙箱策略；`CodexTextGeneration.ts` 同时保留 `codexTextGenerationRunner(...)` 与上游 `{ enforcesOutputSchema: true }`；`packages/provider-cursor/src/server/textGeneration.ts` 采用上游 `if/else` 结构并保留 `disableNestedSandbox`；`ProviderSettingsPanel.tsx` 将上游 `plural(...)` 秒数复数化同步到 `advancedSection` 并保留平台模式复用；`ChatComposer.tsx` 保留上游听写音量层包裹与 OpenGent `platformUnavailableText?.placeholder` 回退；`DesktopApp.test.ts`、`update.test.ts`、`ProviderSessionManager.test.ts`、`providerMaintenanceRunner.ts`、`LinkRequestCard.tsx`、`LinkMachineSelect.tsx` 保留双方改动；删除上游裁剪的旧 mock-soup 测试 `ProviderTurnControlService.test.ts` 与 `ProviderTurnStartService.test.ts`（平台模型限制逻辑仍由 `apps/server/src/opengent/providerPolicy.test.ts` 覆盖）。i18n 目录取上游版本经 `gt generate`、`vp fmt` 重建并补回 OpenGent 译文（Web 5 键、Mobile 1 键，全语种零缺漏），`node scripts/i18n-check.ts` 通过。此外适配了 `@effect/tsgo` 0.76.2 / 新 oxlint 规则、抽离 `apps/web/src/opengent/instanceEvents.ts` 解耦 `route.ts` 对 React `createContext` 的模块加载期依赖以通过上游 `useThreadActions.permissions.test.ts`，并同步更新 `localePreferences.test.ts` 与 `OpengentI18nProvider.test.tsx` 匹配 PR #117 已同步的 SDK 自动重试语义。跨仓边界专项审查（3a–3d）确认 `httpCors.ts`、桌面自定义协议 / Origin、`build-desktop-artifact.ts` 门禁及 Node / pnpm / server 版本无变化，`SettingsScopeContext.tsx`（`localEnvironmentIdAtom`）与 `DesktopSignInStep.tsx`（`!hasCloudPublicConfig()`）在 `OPENGENT_REMOTE=1` 平台模式下无死胡同，主仓 Gateway / Helm / Runtime 版本无需配套改动。`make t3code-sdk` 与 `make t3code-sdk CHECK=1` 通过。双向完整性核对确认除上游裁剪的 `ProviderTurnStartService.test.ts` 外 OpenGent 引用零减少，108 个非 i18n 重叠文件上游新增行零丢失；`pnpm check`（9009 文件 0 错 0 警告）、`pnpm knip:check`、`i18n-check` 与默认 / `OPENGENT_REMOTE=1` Web 构建全部通过；逐包测试中 `packages/*`（33/33）、`apps/marketing`（2/2）、`scripts/build-desktop-artifact.test.ts`（37/37）、`apps/desktop`（Node 26 下 129/129 通过 / 5 跳过，682 用例）、`apps/mobile`（281/281，2292 用例）、`apps/web`（646/646，含 `src/opengent/**` 47/47 与 `useThreadActions.permissions.test.ts`）全部通过；`apps/server` 569/583 文件（6465 用例）通过，12 个失败文件全部无 OpenGent 改动（6 个随 `TMPDIR=/private/tmp` 通过、2 个随干净 `HOME` 通过、其余 4 个在纯上游 `726c83dd12` 工作树上一致复现），无合并回归。
- 版本：版本号与构建 Node 版本未变，`runtime/Dockerfile`（`T3_VERSION=0.1.15`）与 `runtime/t3/build.Dockerfile`（Node `26.14.0`）版本保持不变。

## D-138 T3 Code 基线更新到上游 main `5693969761`（2026-12-11，有效）

- 背景：上游 main 已到 `5693969761`（`v0.1.16-nightly.20261210.6017`（`ec48caeb71`）之后 96 个提交），比 D-135 基线 `03aa57aa65` 多 214 个提交；`apps/server/package.json` 版本仍为 `0.1.15`，`engines.node` 仍为 `26.14.0`，`packageManager` 仍为 `pnpm@12.26.0`。
- 决策：t3code#115（merge commit `3d7a131205`）以 `53977ef5e2` 为基点合并上游，双架构归档与用户 Web 制品发布至 `registry.cn-hangzhou.aliyuncs.com/opengent/t3code:3d7a131205` 并完成 `make t3-fetch` 往返校验，主仓库 gitlink 锁定 `3d7a131205`。冲突 17 处：5 处源码文件保留双方改动（`apps/web/src/modelSelection.ts` 将 `getAppModelOptionsForInstance` 第 4 参数合并为 `{ keepHiddenSelection?, opengentPlatform? }` 并在 `resolveAppModelSelectionForInstance` 同时保留 `preserveHiddenSelection` 与 `opengentPlatform`；`apps/web/src/components/chat/ChatComposer.tsx`、`apps/web/src/components/chat/useComposerSelection.ts`、`apps/web/src/composerDraftStore.ts` 同步传入双标志；`apps/web/src/routes/__root.tsx` 保持 `opengentPlatformWeb` 优先返回 `hosted-static` 同时保留上游 `/pair` 的 `hostedPairingPageOpened` 状态守卫）；Web 与 Mobile 翻译目录取上游版本后经 `gt generate`、`vp fmt` 重建并补回 OpenGent 译文（Web `zh.json` 5 键、Mobile 各语种 1 键），`node scripts/i18n-check.ts` 通过。跨仓边界专项审查（3a–3d）确认上游未改动桌面端 Origin / CORS 白名单（`apps/server/src/httpCors.ts`、`RemoteRequestHeaders.ts` 无变更）、未改动安装包校验脚本（`scripts/build-desktop-artifact.ts` 无变更）、`CommandPalette.tsx` / `Sidebar.tsx` / `packages/client-runtime` 在 `OPENGENT_REMOTE=1` 平台模式下保持闭环无死胡同，且 Node / pnpm / server 版本无变化，主仓 Gateway / Helm / Runtime 无需配套改动。`make t3code-sdk` 与 `make t3code-sdk CHECK=1` 校验通过（`packages/opengent-sdk` 已最新）。双向完整性核对确认 OpenGent 修改文件相较 `53977ef5e2` 与 `b3c4968a84` `grep -ci opengent` 零减少，33 个非 i18n 重叠文件上游新增行零丢失；`typecheck`、`lint`、`knip:check`、`fmt:check`、`i18n-check` 与默认 / `OPENGENT_REMOTE=1` Web 构建全部通过；逐包测试中 `packages/*`（33/33）、`scripts`（38 通过 / 2 跳过，含 `build-desktop-artifact.test.ts` 37/37 与 `opengent-publish.test.ts` 1/1）、`apps/marketing`（2/2）、`apps/mobile`（281/281，2287 用例）、`apps/desktop`（128 通过 / 5 跳过，含 `src/opengent/**` 6/6 文件 23 用例）、`apps/web`（644/644，5116 用例，含 `src/opengent/**` 47/47 文件 380 用例）全部通过；`apps/server`（解析真实路径 `TMPDIR`）563/572 文件（6869/6898 用例）通过，7 个失败文件 11 处失败（上游新增 `AssetAccess.test.ts` 深层目录用例触发 macOS `PATH_MAX` 1024 字节限制，以及 D-135 既有 6 个本机环境文件）在纯上游 `5693969761` 工作树上 100% 一致复现，无合并回归。
- 版本：版本号与构建 Node 版本未变，`runtime/Dockerfile`（`T3_VERSION=0.1.15`）与 `runtime/t3/build.Dockerfile`（Node `26.14.0`）保持不变。

## D-135 T3 Code 基线更新到上游 main `03aa57aa65`（2026-12-10，有效）

- 背景：上游 main 已到 `03aa57aa65`（`v0.1.16-nightly.20261210.5992`（`689f274589`）之后 48 个提交），比 D-132 基线多 206 个提交；`apps/server/package.json` 版本仍为 `0.1.15`，`engines.node` 仍为 `26.14.0`，`packageManager` 仍为 `pnpm@12.26.0`，锁文件未变化。
- 决策：t3code#114（merge commit `433ae062a3`）以 `b3c4968a84` 为基点合并上游，主仓库锁定该提交。冲突 25 处：3 处源码文件保留双方改动（`apps/web/src/components/settings/SettingsPanels.tsx` 保留上游新增的 `usage-limits-show-used` 设置行并维持 OpenGent 的 `OpengentLanguageSetting` 门控，`apps/web/src/routes/__root.tsx` 同时保留 `OpengentLastThreadTracker` 与上游外提的 `DesktopAppActivationCoordinator`，`apps/web/src/state/shell.ts` 保留 `visibleEnvironmentCatalogAtom` 并将上游 `catalogHasExpectedPrimary` 按 `!opengentRemote || get(environmentScopeAtom).mode === "local"` 门控，避免 OpenGent 平台模式因隐藏主环境而阻塞启动）；22 个 Web/Mobile 翻译目录取上游版本后经 `gt generate`、`vp fmt` 重建并补回 OpenGent 译文（Web 5 键、Mobile 1 键），`i18n-check` 通过。执行 `make t3code-sdk` 同步主仓 PR #526（D-133 / D-134）更新后的 TypeScript SDK 副本（`make t3code-sdk CHECK=1` 通过），在 `packages/opengent-i18n` 补充 `gemini` 协议文案并将 `SKILL_SCAN_BLOCKED` / `MCP_SCAN_BLOCKED` / `PROVIDER_PLUGIN_NOT_ALLOWED` 归类为 `adminOnlyErrorCodes`，在 `apps/web/src/opengent/localPlatformModels.ts` 收窄 `ModelGatewayEndpoints` 协议索引。`grep -ci opengent` 核对 520 个 OpenGent 修改文件（及上一轮合并前基点 `13680bf1c9` 520 个文件）零减少，29 个重叠非 i18n 文件上游增量零丢失；`typecheck`（48/48）、`lint`、`knip:check`、`fmt:check`、`i18n-check` 与默认 / `OPENGENT_REMOTE=1` Web 构建全部通过；逐包测试中 `packages/*`（33/33）、`apps/{marketing,mobile,desktop,web}`（其中 `apps/web` 642/642 文件、4996/4996 用例）全部通过，`apps/server`（解析真实路径 `TMPDIR`）561/569 文件通过，6 个失败文件 10 处失败（`ProjectionStore.test.ts` ×2 为本机 Node 26.15.0 内置 SQLite 输出 `USING COVERING INDEX`，以及 `GitVcsDriver.test.ts` ×4、`GitVcsDriverCore.test.ts` ×1、`ClaudeAdapterV2.test.ts` ×1、`ClaudeAgentSdkQueryRunner.test.ts` ×1、`AntigravityDriver.test.ts` ×1）均在纯上游 `03aa57aa65` 工作树上 100% 一致复现，无合并回归。
- 版本：版本号与构建 Node 版本未变，`runtime/Dockerfile`（`T3_VERSION=0.1.15`）与 `runtime/t3/build.Dockerfile`（Node `26.14.0`）保持不变。

## D-132 T3 Code 基线更新到上游 main `378973a2e0`（2026-12-09，有效）

- 背景：上游 main 已到 `378973a2e0`（`v0.1.16-nightly.20261209.5954`（`33b80b322f`）之后 15 个提交），比 D-130 基线多 321 个提交；`apps/server/package.json` 版本仍为 `0.1.15`，`engines.node` 仍为 `26.14.0`，`packageManager` 仍为 `pnpm@12.26.0`，锁文件未变化。
- 决策：t3code#113（merge commit `b3c4968a84`）以 `13680bf1c9`（含 t3code#112 / D-131 改动）为基点合并上游，主仓库锁定该提交。冲突 30 处：8 处源码文件保留双方改动（`apps/desktop/vite.config.ts` 保留 `__OPENGENT_REMOTE__` 并合入 `__T3CODE_BUILD_CONNECT_CONFIG__`，`apps/web/src/cloud/publicConfig.ts` 保留 T3 Connect 门控后调用 `resolveConnectConfig()`，`packages/client-runtime/src/composerThreadItems.ts` 将上游 `foldSearchQuery()` 与 OpenGent `displayLabel` 匹配合并，`apps/server/src/orchestration-v2/Adapters/CodexAdapterV2.ts` 保留双导入，`apps/server/src/server.ts` 保留 `AnalyticsService.layer` 的 `layerServerSettings` 并改用 `layerExternalLauncher`，`apps/web/src/components/ThreadNotificationCoordinator.tsx` 先检查 `revealThreadPopout()` 再执行 `showNotificationMode()`，`apps/web/src/components/chat/ChatComposer.tsx` 与 `ProviderModelPicker.tsx` 将上游新增的 `canAddProvider` / `onAddProvider` 入口按 `!opengentPlatform` / `providerSetupAvailable` 门控）；22 个 Web/Mobile 翻译目录取上游版本后经 `gt generate`、`vp fmt` 重建并补回 OpenGent 译文（Web 5 键、Mobile 1 键），`i18n-check` 通过；在 `apps/desktop/src/opengent/OpengentPlatformAuthService.test.ts` 补齐上游 `ElectronShell` 新增的 `showItemInFolder` stub。执行 `make t3code-sdk` 同步 TypeScript SDK 副本（`packages/opengent-sdk/lib/index.d.ts` 新增 8 行），`make t3code-sdk CHECK=1` 通过。`grep -ci opengent` 核对 520 个 OpenGent 修改文件（及上一轮合并前基点 `adf4c6cec8` 517 个文件）零减少，63 个重叠非 i18n 文件上游增量零丢失；`typecheck`（48/48）、`lint`、`knip:check`、`fmt:check`、`i18n-check` 与默认 / `OPENGENT_REMOTE=1` Web 构建全部通过；逐包测试中 `packages/*`（33/33）、`apps/{marketing,mobile,mobile-nitro,desktop,web}` 全部通过，`apps/server` 11 个失败文件中 6 个为 macOS `/var` → `/private/var` `TMPDIR` 符号链接问题（解析真实路径后 6/6 全部通过），其余 5 个文件 8 处失败（`GitVcsDriver.test.ts` ×4、`GitVcsDriverCore.test.ts` ×1、`AntigravityDriver.test.ts` ×1、`ClaudeAdapterV2.test.ts` ×1、`ClaudeAgentSdkQueryRunner.test.ts` ×1）均在纯上游 `378973a2e0` 工作树上完全一致复现，无合并回归。
- 版本：版本号与构建 Node 版本未变，`runtime/Dockerfile`（`T3_VERSION=0.1.15`）与 `runtime/t3/build.Dockerfile`（Node `26.14.0`）保持不变。

## D-130 T3 Code 基线更新到上游 main `d6af543d8f`（v0.1.15）（2026-12-08，有效）

- 背景：上游 main 已到 `d6af543d8f`（正式标签 `v0.1.15` / `v0.1.15-nightly.20261208.5887`（`4a68c84103`）之后 6 个提交），比 D-125 基线多 192 个提交；`apps/server/package.json` 版本升至 `0.1.15`（npm 已发布 `t3@0.1.15`），`engines.node` 升至 `26.14.0`，`packageManager` 升至 `pnpm@12.26.0`。
- 决策：t3code#110（merge commit `342736b361`）以 `adf4c6cec8`（含 t3code#108 与 t3code#109）为基点合并上游，主仓库锁定该提交。源码文件零合并冲突（57 个重叠文件全部干净自动合并，`apps/server/package.json` 保留 `node-pty` 精确固定 `1.2.0-beta.15` 与 `jose`，`pnpm-workspace.yaml` 保留全部 OpenGent 安全 overrides 与 CVE 补丁）；22 个 Web/Mobile 翻译目录取上游版本后经 `gt generate`、`vp fmt` 重建并补回 OpenGent 译文（Web 5 键、Mobile 1 键），`i18n-check` 通过；`pnpm-lock.yaml` 按 `pnpm@12.26.0` 重新生成。`make t3code-sdk CHECK=1` 通过（SDK 副本无变更）；在 `packages/opengent-i18n/src/errorCodes.ts` 将 PR #109 引入的模型网关协议错误码 `POLICY_DENIED` 纳入 `adminOnlyErrorCodes` 以通过 `apps/web` 错误码完备性测试。`grep -ci opengent` 核对 431 个 OpenGent 修改文件零减少，上游增量行核对零丢失；`typecheck`、`lint`（0 errors）、`knip:check` 与默认 / `OPENGENT_REMOTE=1` Web 构建全部通过；逐包测试中 `packages/*`（33/33）、`scripts`、`oxlint-plugin-t3code`、`infra/{relay,task-cache}`、`apps/{marketing,mobile,desktop,web}` 全部通过，`apps/server` 的 10 个文件 14 处失败与 `AntigravityDriver.test.ts` 挂起均在纯上游 `d6af543d8f` 工作树上完全一致复现，无合并回归。
- 版本：`runtime/Dockerfile` 的 npm 回退版本更新为 `t3@0.1.15`；`runtime/t3/build.Dockerfile` 基础镜像与 `VP_NODE_VERSION` 同步更新为 `26.14.0`；按产品负责人指示以 `v0.1.15` 发布平台版本（D-101），同步 Go / Python / TypeScript SDK、Helm Chart 为 `0.1.15`，并经 t3code#111（`11aa99c1fb`）同步客户端内置 SDK 版本号。

## D-125 T3 Code 基线更新到上游 main `5f8c017426`（2026-12-07，有效；按编号倒序排列，注意与模型网关预设/健康面板 D-125a 区分）

- 背景：上游 main 已到 `5f8c017426`（`v0.1.15-nightly.20261206.5838` 之后），比 D-124 基线多 237 个提交；`apps/server/package.json` 版本仍为 `0.1.14`，`engines.node` 仍为 `26.13.1`。
- 决策：t3code#107（merge commit `84ade993dc`）合并上游，主仓库锁定该提交。冲突 35 处：12 处生产与配置/测试文件保留双方改动（其中 `CloudLink.ts` 保留 `isT3ConnectDisabled()` 门控并适配上游可选 `token`，`CodexDriver.ts` 组合 `sanitizePlatformCodexEnvironment` 与上游 `withVendorCliInstallPath`，`providerInstallation.ts` 保留 `rejectPlatformInstall` 并迁到 `requireRoute`，`ProviderStatusBanner.tsx` 用 `providerSetupAvailable && canManageProviders` 门控新增的 Welcome 安装横幅，`WelcomePage.tsx` 随上游迁到无品牌标题 `<WelcomeHeadline>` 并保留 `TelemetryNotice` 屏蔽，`ProviderSettingsPanel.tsx`、`SavedEnvironmentRows.tsx`、`ChatComposer.tsx`、`threads.ts`、`usage.ts` 均保留双方改动，`apps/server/package.json` 保留 `node-pty` 精确固定 `1.2.0-beta.15` 并合入新依赖）；22 个 Web/Mobile 翻译目录经 `gt generate` 与 `vp fmt` 重建并补回 OpenGent 译文（`WelcomePage` 旧标题键随上游移除），`i18n-check` 通过；`pnpm-lock.yaml` 按 `pnpm@12.14.0` 重新生成。另完成 5 处适配（`ServerEnvironment.test.ts` 补充 `ServerSettings.layerTest()`、`providerInstallation.test.ts` 清理 2 个被上游 vendor CLI 路由取代的旧用例、`SavedEnvironmentAlias.browser.test.tsx` 补 `onSetPinned`、`remoteProviderSetup.logic.ts` 迁至 `vendorCliInstallCommand`、`remoteProviderSetup.test.ts` 补 `pinned: false`）；`make t3code-sdk CHECK=1` 通过（SDK 副本无变更）。`grep -ci opengent` 仅 `WelcomePage.tsx`（5→3）及 11 个 Web 翻译文件（1→0）因上游移除旧标题减少，上游增量无丢失；`typecheck`（48/48）、`lint`、`knip:check` 与默认 / `OPENGENT_REMOTE=1` Web 构建全部通过；逐包测试中 `packages/*`（33 个）、`scripts`、`apps/{marketing,desktop,mobile,web}` 全部通过，`apps/server` 的 14 处失败与 `AntigravityDriver.test.ts` 挂起均在纯上游 `5f8c017426` 工作树上一致复现，无合并回归。
- 版本：版本号未变，`runtime/Dockerfile` 的 npm 回退版本保持 `t3@0.1.14`。

## D-124 T3 Code 基线更新到上游 main `67bcb9f534`（v0.1.14）（2026-12-06，有效；注意与模型网关多协议/路由扩展 D-124a 区分）

- 背景：上游 main 已到 `67bcb9f534`（正式标签 `v0.1.14` 与 `v0.1.15-nightly.20261205.5786` 之后），比 D-121 基线多 569 个提交，`apps/server/package.json` 版本升至 `0.1.14`，且 npm 已发布 `t3@0.1.14`。
- 决策：t3code#106（merge commit `f67a8e740e`）以 `99dc449ac4`（保留主仓已引用的 t3code#104 macOS 自签名修复）为基点合并上游，主仓库锁定该提交。冲突 46 处：7 处生产文件保留双方改动（其中 `server.ts` 在挂载上游 `McpGatewayHttp.layer` 时保持对 `McpHttpServer.layer` 的 `mcpEndpointEnabled` 门控，`composerThreadItems.ts` 保留 `displayLabel` 匹配并补齐 `.normalize("NFC")`）；`apps/server/package.json` 与 `pnpm-workspace.yaml` 保留 `jose`、`intl-messageformat`、`node-pty` 精确固定及安全 overrides/补丁并重新生成锁文件；21 处上游 `#49319` 裁减的测试文件保留 OpenGent 用例及所需导入，并保留 3 个 OpenGent 修改过的 modify/delete 测试文件；22 个 Web/Mobile 翻译目录合并 OpenGent 键后经 `gt generate` 与 `i18n-check` 通过；同步 `packages/opengent-sdk/lib`（`make t3code-sdk CHECK=1` 通过）并在 `packages/opengent-i18n` 补齐新 SDK 枚举 `usage.requests.errorClasses.loop_detected` 的中英文文案；修复 `environmentsMap.logic.ts` 中 `FleetLinkOffer.target.expected.label` 使用原始链接标签而非显示别名。`grep -ci opengent` 无文件减少，上游增量无丢失；`typecheck`、`lint`、`knip:check` 与默认 / `OPENGENT_REMOTE=1` Web 构建全部通过；逐包测试中 `packages/*`、`scripts`、`apps/{marketing,desktop,mobile,web}` 全部通过，`apps/server` 的 14 处失败与 `AntigravityDriver.test.ts` 挂起均在纯上游 `67bcb9f534` 工作树上一致复现，无合并回归。
- 版本：`runtime/Dockerfile` 的 npm 回退版本更新为 `t3@0.1.14`；平台是否发布 `v0.1.14` 由产品负责人确认（D-101）。

## D-121 T3 Code 基线更新到上游 main `cc050e021a`（2026-12-04，有效）

- 背景：上游 main 已到 `cc050e021a`（`v0.1.14-nightly.20261203.5677` 之后），比 D-120 基线多 103 个提交，均为修复与小功能；`apps/server/package.json` 版本仍为 `0.1.13`。
- 决策：t3code#103（merge commit `d2b8943048`）合并上游，主仓库锁定该提交。冲突 13 处：`Sidebar.tsx` 同时保留 OpenGent 实例区导入与上游 `isSidebarUtilityPage`；`AcpRegistrySupport.test.ts` 两侧新增用例都保留；11 个 Web 翻译目录取两侧键的并集（84 处取值差异均为上游改译、OpenGent 未改动的键），再用 `gt generate` 重建（删去 3 个失效键），`i18n-check` 通过。`grep -ci opengent` 没有文件减少；上游新增行在合并结果中全部存在；SDK 副本无变化。本机测试失败与纯上游工作树一致（环境问题，另有 1 个 Web 浏览器用例重跑通过）。
- 版本：版本号未变，`runtime/Dockerfile` 的 npm 回退版本保持 `t3@0.1.13`。

## D-120 T3 Code 基线更新到上游 main `e0661db2c8`（2026-12-03，有效）

- 背景：上游 main 已到 `e0661db2c8`（`v0.1.14-nightly.20261203.5651` 之后），`apps/server/package.json` 版本仍为 `0.1.13`，比 D-117 基线多 668 个提交；其中上游改用 General Translation v12（`gt` / `msg` 改为标签模板，翻译目录的键全部重算）。
- 决策：t3code#101（merge commit `9542bb86be`）合并上游，主仓库锁定该提交。冲突 40 处，多为 OpenGent 的环境别名、平台模式判断与上游 GT v12 语法迁移重叠，按新语法保留 OpenGent 行为；`resolveAppModelSelectionState` 同时保留上游 `scopedEntries` 与 OpenGent `opengentPlatform`（第 4 个参数）；`providerInstallation` 采用上游的常驻账号检查并保留平台模式拒绝安装；翻译目录取上游版本后 `gt generate` 重建，6 条 OpenGent 文案按原文补回译文（`pl` 原本没有 OpenGent 译文，保留英文占位）；锁文件按上游重新生成。`grep -ci opengent` 只有 `i18n/runtime.ts` 减少 2（上游删除了 OpenGent 判断所保护的 `lang` 设置），上游新增行缺失的 13 个文件均为改写成 OpenGent 别名标签的文案。另修复上游 React Compiler 覆盖测试指出的 `useInstanceNoticeBanners` 写法。本机测试失败与纯上游工作树一致（环境问题）。
- 版本：版本号未变，`runtime/Dockerfile` 的 npm 回退版本保持 `t3@0.1.13`。

## D-117 T3 Code 基线更新到上游 main `2bc37d9718`（2026-12-01，有效）

- 背景：上游 main 已到 `2bc37d9718`（v0.1.14 nightly 期间），`apps/server/package.json` 版本仍为 `0.1.13`，比 D-116 基线多 440 个提交。
- 决策：t3code#99（merge commit `944f3ec0b9`）合并上游，主仓库锁定该提交。冲突 3 处：`CodexAdapterV2` 保留 OpenGent 沙箱策略并改用上游的 `codexReasoningEffort`；`i18n/runtime.ts` 保留平台模式语言订阅并加入上游的 `languagechange` 监听；锁文件按上游重新生成。`grep -ci opengent` 逐文件不减少，只有上游改动的 1093 个文件与上游一致。本机测试失败与纯上游工作树一致（环境问题），`PeerLinks` 一例为计时抖动，复跑通过。
- 版本：版本号未变，`runtime/Dockerfile` 的 npm 回退版本保持 `t3@0.1.13`。

## D-116 T3 Code 基线更新到上游 main `571203911c`（v0.1.13）（2026-11-30，有效）

- 背景：上游 main 已到 `571203911c`（2026-11-29，正式标签 `v0.1.13` 之后），`apps/server/package.json` 版本为 `0.1.13`，比 D-113 基线多 1202 个提交。
- 决策：t3code#97（merge commit `95d066fb6f`）合并上游，主仓库锁定该提交。冲突 27 处，均保留双方改动；上游删除了 `useDraftEnvironmentRouting` 中同步切换项目的快捷路径，合并后保留远程 Provider 准备，改走上游的异步流程。合并后 `grep -ci opengent` 逐文件不减少，上游新增行没有丢失；锁文件按 OpenGent 的安全 overrides 重新生成。本机测试失败与纯上游工作树一致，属于环境问题。
- 版本：`runtime/Dockerfile` 的 npm 回退版本改为 `t3@0.1.13`；平台是否发布 `v0.1.13` 由产品负责人确认（D-101）。

## D-111 T3 Code 基线更新到上游 main `c5918e5d24`（v0.1.11 之后 725 个提交，2026-11-24，有效）

- 背景：上游 main 已到 `c5918e5d24719e10b6822bbd78c7281ba5a660a1`（2026-11-23），比 D-110 基线多 257 个提交，没有新的正式标签。上游把会话空闲卸载时间改为按运行时决定（`idleTimeoutFor`）。
- 决策：t3code#89（`8f9b69afbd`，merge commit）合并，主仓库锁定 `8f9b69afbd`，与 D-110 在同一个主仓库 PR 中提交。3 个代码冲突：`ProviderSessionManager` 在 `recycleWhenIdle` 时仍立即释放，否则用上游的 `idleTimeoutFor`；维护任务测试沿用上游 `Layer.build` 并保留 `layerServerConfig(opengentPlatform)`；定时任务设置合并导入。`routeTree.gen.ts` 与 `pnpm-lock.yaml` 重新生成。`runtime/Dockerfile` 的 npm 回退版本保持 `t3@0.1.11`，SDK 副本无变化。

## D-110 T3 Code 基线更新到上游 main `83119ae8bd`（v0.1.11 之后 468 个提交，2026-11-23，有效）

- 背景：上游 main 已到 `83119ae8bd0507138faa78be56299d073aab2daa`（2026-11-22），比 D-109 基线多 336 个提交，没有新的正式标签。上游改了 Codex 沙箱的 `extraRoots` 可写目录、按原生线程记录空闲卸载、i18n 的语言选择结构，`AnalyticsService.record` 改为返回 boolean。
- 决策：t3code#88（`26f700e2c2`，merge commit）合并，主仓库锁定 `26f700e2c2`。8 个冲突：Codex 先按上游合并 `extraRoots` 再经 `codexSandboxPolicy` 处理平台模式；`ProviderSessionManager` 保留上游的 `ProviderThreadId` 键与 OpenGent 的 `recycleWhenIdle`；模型选择器沿用上游提示结构并保留 `providerSetupAvailable` 开关；i18n 的 OpenGent 语言路径改为写 `{ catalogLocale, formattingLocale }`；其余为导入合并与保留双方测试，`pnpm-lock.yaml` 重新生成。OpenGent 的空 analytics 实现补上 `return false`。`runtime/Dockerfile` 的 npm 回退版本保持 `t3@0.1.11`，SDK 副本无变化。

## D-109 T3 Code 基线更新到上游 main `e7b1b88bef`（v0.1.11 之后 132 个提交，2026-11-21，有效）

- 背景：上游 main 已到 `e7b1b88bef19d5dd83e692b5b70b195f4251a608`（2026-11-20），比 D-107 基线多 99 个提交，没有新的正式标签。上游把 Cursor 的 Agent 与文本生成移到独立的 SDK worker 进程（上游 #39526）。
- 决策：t3code#87（`dd52932b34`，merge commit）合并，主仓库锁定 `dd52932b34`。5 个冲突：Cursor 文本生成与驱动改为经 worker 请求（`CursorAgentSdkTextGenerateInput.disableNestedSandbox`）传递 OpenGent 的"关闭嵌套沙箱"选项，平台实例仍不启用 Cursor 沙箱、也不检查 `~/.cursor/sandbox.json`；Web `state/environments.ts` 与桌面 `DesktopApp.test.ts` 保留双方导入；`pnpm-lock.yaml` 重新生成。`runtime/Dockerfile` 的 npm 回退版本保持 `t3@0.1.11`，SDK 副本无变化。

## D-107 T3 Code 基线更新到上游 main `c7157d376d`（v0.1.11 之后 33 个提交，2026-11-20，有效）

- 背景：上游 main 已到 `c7157d376d828541b86f472d33e2e03f037edc32`（2026-11-20），比 D-104 基线多 310 个提交，并发布了正式标签 `v0.1.11`。t3code#79 以 squash 方式合并（`68df08db41` 只有一个父提交），镜像 `main` 的历史里没有上游 `6fd14f46d6`，直接合并会从更早的 `7d32075e37` 重放 656 个提交、约 290 个冲突文件。
- 决策：先用 `git merge -s ours 6fd14f46d6` 补记已吸收的上游祖先（树不变，已与 `origin/main` 比对），再合并上游 `8a7035ffb5`，剩余 12 个真实冲突（t3code#83，合并提交 `2084f3b56e`）；随后 t3code#84（`1aa21e8689`）合并其后的 10 个上游提交到 `37e14f5c81`，只有 `pnpm-lock.yaml` 冲突并重新生成；t3code#85（`e2ba4a4ede`）再合并 10 个上游提交到 `c7157d376d`，无冲突。主仓库锁定 `e2ba4a4ede`。镜像的上游合并 PR 一律使用 merge commit，**不得 squash / rebase**，否则下一轮合并会丢失祖先。`runtime/Dockerfile` 的 npm 回退版本改为 `t3@0.1.11`；`engines.node` 仍为 26.13.1，构建 Dockerfile 不变。
- 合并要点：冲突均以上游新结构为准并补回 OpenGent 改动：Codex 线程沙箱参数接到上游新增的 stdio MCP 参数；ACP Registry 的平台选项加入上游新增的 `runtimeTempDir`；Cursor 文本生成的 `disableNestedSandbox` 放在上游新增的 `getSdkModels` 参数之后；`ProviderHost` 同时保留平台嵌套沙箱开关与上游的 `compatibility`；`pnpm-lock.yaml` 用 pnpm 12.14 重新生成。逐文件 `grep -ci opengent` 计数无减少。TypeScript SDK 副本已重新同步（`make t3code-sdk CHECK=1` 通过）。
- 验证：typecheck、lint、knip、Web 默认构建与 `OPENGENT_REMOTE=1` 构建通过。逐包测试中 `apps/server`（17 个文件）、`apps/web`（2 个浏览器测试文件）、`packages/ssh`、`packages/provider-fx`、`packages/shared` 的失败在纯上游工作树上同样失败（本机环境）；`apps/desktop` 只有 APFS 图标大小写的 2 个用例失败；移动端 `checkout-new-task-branch` 与 Web `FilePreviewPanel` 单独复跑通过（偶发）。PRD §11.6 的真实实例回归与 Runtime 制品发布另行执行。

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

## D-099 模型网关的 ChatGPT 订阅账户暂缓实施（2026-11-06，已废弃，见 D-145）

- 背景：D-096 计划让租户管理员把 ChatGPT 订阅登记到模型网关，经路由组分给成员使用。D-098 之后成员自己的机器走本地模式，T3 Code 原生支持个人 ChatGPT 登录（Codex CLI 的 ChatGPT 登录与 T3 的 managed Codex 账户），平台不需要参与；D-096 只剩"组织共享订阅给平台实例使用"这一个场景，且有订阅条款风险（个人订阅不得多人共用，Business / Enterprise 按席位）。
- 决策（产品负责人 2026-11-06）：D-096 暂缓，不实施。平台实例的模型仍只来自 API Key 供应商（D-095）；成员要用自己的 ChatGPT 订阅，在本地模式中登录。方案 `plan-model-gateway-chatgpt.md` 保留为草稿，需要时重新评估后再推进。
- 影响：已开始的 G1 / G2 代码未合并，已删除；第 393 项与 ChatGPT 测试账户需求撤回。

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

## D-062 E2B 协议驱动：按 E2B 官方行为实现、方言在驱动内识别，Runtime 镜像自带 CubeSandbox 的 envd（2026-10-19，已废弃，见 D-128）

- 背景：M2 U7。E2B 协议的平台（E2B 云 / Embed、CubeSandbox）在模板构建接口、沙箱流量路由与 envd 注入上有差异；模板的启动命令在构建期执行并随快照保存，看不到创建时的变量，og-init 只能在沙箱创建后经沙箱内的 envd 以 root 启动。E2B 构建模板时注入自己的 envd，CubeSandbox 的公开接口不注入（只有它的命令行工具能注入）。
- 决策：一个 `e2b` 驱动，按 E2B 官方行为实现；方言按平台的应答自动识别（`/v3/templates` 不存在时改用 CubeSandbox 的 `POST /templates`，沙箱流量入口拒绝请求头路由时改按 Host 路由），不增加目标配置项。Runtime 镜像自带 CubeSandbox 的 envd（`ghcr.io/tencentcloud/cubesandbox-base` 中的 `/usr/bin/envd`，Apache-2.0，按 digest 固定），E2B 上被 E2B 的 envd 覆盖。
- 理由：方言只有两处、都能从应答判断，增加配置项会让租户管理员需要了解实现差异；为 CubeSandbox 单独发布镜像要多维护一条发布线，而 envd 只有约 10 MB 且不在其他目标上运行。
- 影响：E2B 固定拒绝沙箱访问私有地址段（放行规则不能覆盖），平台地址必须是公网地址；CubeSandbox 的私有地址段可被显式放行。两者都在 Ubuntu 24.04 虚拟机（嵌套 KVM）上通过 Provider 一致性测试。CubeSandbox 的 envd 版本随基础镜像 digest 升级。

## D-037 开发测试阶段桌面安装包使用自签名材料，正式证书到位后改为 Developer ID / Authenticode（2026-10-14，已废弃，见 D-087）

- 背景：PRD §11.9 与 M3 计划 D2 要求签名与公证的安装包，但 Apple Developer ID、Windows Authenticode 证书需要公司主体，尚在申请。M3 其余工作（登录、实例、更新）需要可安装的包；未签名的 macOS 包每次更新的签名身份都不同，钥匙串条目与隐私权限会失效。
- 决策：
  1. 正式证书到位前，开发测试包使用自签名材料：`scripts/desktop-dev-signing.sh init` 生成仅限代码签名用途的自签证书（独立钥匙串文件，不修改登录钥匙串）与 GPG 签名密钥（独立 GNUPGHOME）。
  2. macOS：镜像的 afterPack 钩子在设置 `OPENGENT_MAC_SIGN_IDENTITY`（与 `OPENGENT_MAC_SIGN_KEYCHAIN`）时用该身份签名整个应用，否则 ad-hoc 签名；不做 Hardened Runtime 与公证。Linux：`SHA256SUMS` + 开发 GPG 密钥的分离签名。Windows：打包验证与签名一起暂缓（2026-10-14 决定）。
  3. 自签材料只用于开发测试，不对外分发，不提交到仓库；CI 中以密钥库保存 `signing.p12` 与密码。
- 放弃：继续只用 ad-hoc 签名（每次构建签名身份不同，更新后钥匙串与权限失效）；在登录钥匙串中信任自签证书（改变系统信任设置，范围过大）。
- 影响：Gatekeeper / SmartScreen 仍会拦截这些包（测试者需右键打开或在系统设置中允许）；D2 的完成标准仍以正式证书与公证为准，届时只替换签名身份与 CI 密钥，不改流程。

## D-035 T3 Code 基线升级到带 npm 制品的 nightly 3042，源码与 Runtime 同版本（2026-10-13，有效）

- 背景：D-009 选定的 M0 基线为 `bd2346eda`；上游正式版仍为 v0.0.45，不包含当前所需能力。
- 决策：选择 `v0.0.46-nightly.20261013.3042`（`5d6e4192bfcf9eca09741605e12c72b5970025e4`）为本地升级目标，子模块与 `runtime/Dockerfile` 的 `t3@0.0.46-nightly.20261013.3042` 同步更新。延续 D-009 的固定版本策略；目标选择不等于镜像 `main` 已更新或升级验收完成，合入步骤见 `docs/runtime/dev-t3code-sync.md`。
- 理由：该标签是旧基线的后继，且 npm 已发布对应制品；核对时上游 main 另有 12 个提交，不作为本次 Runtime 安装目标。
- 影响：启动、配对 / 会话 CLI、编排协议 v2 和平台 Provider 配置的静态契约保持兼容；每次升级仍须执行 Runtime 冒烟与 PRD §11.6 的客户端回归。M0 实测记录不改写，版本更新不代表这些历史验证已在新基线上重跑，也不改变已部署实例。
