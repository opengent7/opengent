# T3 Code 私有镜像与上游同步

> 状态：有效
> 最后核对：2027-01-01（上游基线 f35ab6058a / v0.1.18 + t3code#235–#236，gitlink 锁定 9b4165f7bb）
> 关联代码：scripts/sync-t3code-upstream.sh、scripts/sync-t3code-sdk.sh、scripts/t3code-preflight.sh、scripts/pr-prep.sh、scripts/build-t3-runtime.sh、scripts/publish-t3-runtime.sh、scripts/fetch-t3-runtime.sh、scripts/build-runtime-multiarch.sh、runtime/t3/build.Dockerfile、runtime/Dockerfile、t3code/、.gitmodules

## 仓库布局

| 仓库 | 可见性 | 用途 |
| --- | --- | --- |
| `pingdotgg/t3code` | 公开 | 上游 |
| `opengent7/t3code` | **私有** | OpenGent 的 T3 Code 仓库，主仓库以 submodule 引入（`t3code/`） |
| `opengent7/t3code-public-fork` | 公开 | 早期创建的 GitHub Fork，不再使用，确认后可删除 |

GitHub 不允许把公开仓库的 Fork 设为私有，因此 `opengent7/t3code` 不是 Fork，而是上游的镜像加上 OpenGent 的改动。

私有镜像中的分支：

| 分支 / 标签 | 内容 | 谁来更新 |
| --- | --- | --- |
| `main` | OpenGent 开发分支；同步脚本不会推进此分支 | 开发者 |
| `upstream/main` | 上游 main 的镜像 | 同步脚本 |
| 上游标签（`v*`） | 与上游同名 | 同步脚本 |

当前上游基线为上游 `main` 的 `f35ab6058a`（2027-01-01，版本 `0.1.18`，较上一轮基线 `1b60a98bcd` 新增 298 个提交），经 t3code#235（`8f381adb57`）以 merge commit 合并进镜像 `main`，后续叠加 t3code#236（`9b4165f7bb`，休眠云线程离线 settle/unsettle/snooze/unsnooze 同步与原生 Find/Copy/快捷键/Command Palette 全链路对齐），主仓库 gitlink 锁定 `9b4165f7bb`。`runtime/Dockerfile` 的 npm 回退版本维持 `t3@0.1.18`；上游 `apps/server/package.json` `engines.node` 维持 `^24.24 || >=26.15`（与 `runtime/t3/build.Dockerfile` 嵌入式 `node:26.15.1-bookworm` SEA 及 `deploy/docker/Dockerfile` `node:26-bookworm-slim` 对齐）、`packageManager` 维持 `pnpm@12.26.0`；SQLite 迁移保留已合入的 `190`–`195`（`LATEST_DEADLINE_BREAKING_MIGRATION_ID = 194`）并将上游新增 `RunInstanceExecutionOrder` 顺延编号为 `196_RunInstanceExecutionOrder`；平台模式 `connectSessionRenewal` 维持 fail-closed 缺省、`ServerEnvironment.ts` 接入上游 `scratchHandoffGzip`、`McpGatewayHttp.ts` 补齐 `thread.deletedAt !== null` 拒绝与完整 scope/binding/body 校验、三端 W1 草稿/附件/outbox 信任域边界完整保留；`httpCors.ts` 与 `build-desktop-artifact.ts` 零差异（`TestDesktopOriginAndHeadersCORSContract` 实时校验与 `build-desktop-artifact.test.ts` 通过）；平台 Runtime 使用 `make t3-publish` 发布的源码归档制品（`registry.cn-hangzhou.aliyuncs.com/opengent/t3code:9b4165f7bb`）。

`t3code/` 默认以 detached HEAD 锁定提交。工作区切换、主仓库提交的 gitlink、镜像 `main`、镜像 `upstream/main` 是不同状态；以 `git submodule status`、`git ls-tree HEAD t3code` 和远端引用分别核对，不能把刷新镜像当作已完成基线升级。

镜像仓库的 GitHub Actions 处于**关闭**状态：上游自带的工作流在我们的仓库里会因缺少上游密钥而失败，并消耗额度。主仓库 CI（`.github/workflows/ci.yml` 的 `t3-submodule-tests` 任务）已支持通过只读仓库密钥 `T3CODE_SUBMODULE_TOKEN`（授予 `opengent7/t3code` `contents: read`）在 `t3code` 指针或 `server/internal/gateway/**` 变更时自动检出私有子模块，执行 `t3code` 的 OpenGent 客户端单测（`src/opengent/`、`src/i18n/locales.test.ts`）与主仓 `TestDesktopOriginAndHeadersCORSContract` 实时 `httpCors.ts` 契约校验；未配置该密钥时仅打印告警提示跳过，不阻断外部/Fork PR。

## 同步上游（每月一次，或按需）

```bash
scripts/sync-t3code-upstream.sh
```

脚本把上游 main 推到镜像的 `upstream/main`，并推送全部标签；不会改动 `main`。默认缓存目录为 `~/.cache/opengent/t3code-upstream.git`。脚本用 HTTPS 拉取上游，git 不读取系统代理：本机直连 `github.com:443` 不通时，以 `HTTPS_PROXY=http://127.0.0.1:<端口>` 运行脚本（推送镜像走 SSH，不受影响）。

## 把上游新版本合并进 OpenGent

1. 先检查主仓库和子模块的 `git status`、分支与工作树，保留未提交工作；运行同步脚本，选定包含所需能力的目标标签（优先正式标签，否则选 nightly）。用 `npm view t3@<版本> version optionalDependencies --registry=https://registry.npmjs.org` 确认对应制品已发布。
2. 在 `t3code/` 子模块中：

   ```bash
   git fetch origin --tags
   git log --left-right --oneline main...origin/main
   # 先核对本地与远端独有提交，再选择包含全部 OpenGent 改动的开发基点
   git switch -c chore/merge-upstream-<标签> <已核对的开发基点>
   git merge <标签>
   # 解决冲突；OpenGent 改动应集中在 packages/opengent-* 与 PRD §11.7 的扩展点中
   ```

   镜像的合并 PR 必须用 merge commit 合并，不能 squash 或 rebase：t3code#79 被 squash 后镜像 `main` 不含上游提交，下一轮合并从旧的合并基点重放了数百个提交。合并前用 `git merge-base --is-ancestor <上一轮基线> origin/main` 确认；失败时先 `git merge -s ours <上一轮基线>` 补记祖先（确认树与 `origin/main` 相同），再合并新的上游（D-107）。

   **冲突解决后的双向完整性与校验清单**：

   - **核对 OpenGent 改动不丢失（D-094）**：对合并前后都存在且 OpenGent 改过的上游文件，比较 `grep -ci opengent` 计数，对比基准为**上一轮正确合并之前**的 OpenGent 树（不只对比 `main`），计数减少的文件须逐个说明或补回。
   - **核对上游改动不丢失（D-113）**：将上一轮上游基线到本轮上游的新增行与合并结果比对，缺失较多的文件逐个说明或补回（避免整文件采用 OpenGent 一侧而丢掉上游修复）。
   - **锁文件与安全 overrides**：安全 overrides 用 `^` 范围写法，被打 CVE 补丁的包在 overrides 中固定到补丁版本（防无锁文件安装报 `ERR_PNPM_UNUSED_PATCH`）。安装依赖指定 `--registry=https://registry.npmjs.org/`（npmmirror 存在同步滞后）；上游 `packageManager` 为 pnpm 12，本机 pnpm 11 自动切换。
   - **General Translation v12 i18n 冲突处理**：OpenGent 文案改写为 `` gt`… ${{ name }}` `` 标签模板；翻译目录取上游版本后在 `apps/web`、`apps/mobile` 运行 `node node_modules/gt/bin/main.js generate` 与 `vp fmt`，再按英文原文从合并前目录补回 OpenGent 各语种译文，确保 `node scripts/i18n-check.ts` 通过。
   - **全量检查与逐包测试**：测试前务必取消 `OPENGENT_REMOTE`（`env -u OPENGENT_REMOTE …`，否则上游测试挂起）。依次跑 `pnpm check`（或 `typecheck` / `lint`）、`pnpm knip:check`、默认与 `OPENGENT_REMOTE=1` Web 构建，以及**逐包运行** `apps/*` 与 `packages/*` 测试（根 `pnpm run test` 遇首个失败即停，且不要跑 `.repos/` 参考仓）。失败用例在纯上游工作树复跑区分环境问题（如 macOS APFS 大小写不敏感导致的 2 个 Linux 图标用例）；Electron 下载受限时用 `ELECTRON_MIRROR=https://npmmirror.com/mirrors/electron/` 执行 `electron/install.js`。

   若当前基线没有 OpenGent 补丁，并且 `git merge-base --is-ancestor <基点> <标签>` 对当前 HEAD、本地 `main` 和 `origin/main` 均成功，可直接 `git switch --detach <标签>`，不需要创建合并提交。任一检查失败时，先审查独有提交并合并，不能跳过本地改动。镜像中必须已有目标标签，确保其他开发者能够获取该 gitlink。

   **无冲突跨仓边界专项审查与 SDK 同步（3a–3d）**：

   - 执行 `git diff <上一轮上游基线>..<本轮目标> -- apps/desktop scripts/build-desktop-artifact.ts apps/server/src/httpCors.ts packages/client-runtime apps/web/src/components/CommandPalette.tsx apps/web/src/state/shell.ts`，核对桌面端自定义协议与 `Origin`（如 `t3code://app`）、CORS 白名单（`browserApiCorsAllowedHeaders` 须与主仓 `server/internal/gateway/instance.go` 及 `cors_contract_test.go` 一致）、安装包产物校验脚本（`isOpengentDesktopBuild()` 兼容 `OPENGENT_REMOTE=1`），以及 `OPENGENT_REMOTE=1` 无本地主环境时的命令面板/侧栏空状态闭环。
   - 在主仓库执行 `make t3code-sdk` 将 `sdk/typescript` 同步至子模块 `packages/opengent-sdk/lib` 并随合并提交，确保 `make t3code-sdk CHECK=1` 通过（**每次同步必做**，主仓 SDK 有成员端所需改动时亦可独立执行）。

3. 同步修改 `runtime/Dockerfile` 的 `T3_VERSION`，避免源码和实例 Runtime 版本分离。检查 og-init 的启动、配对与会话 CLI，Runtime Agent 的编排协议、活跃度读取和 Provider 设置是否兼容。构建新镜像后运行 `OPENGENT_TEST_RUNTIME_IMAGE=<镜像> go test -tags=integration -run '^TestRealRuntimeImage$' -count=1 ./test/`（在 `server/` 中）。这是 Runtime 冒烟检查；PRD §11.6 的真实实例 Web / Electron 回归仍需单独执行。
4. 按 PRD §11.6 完成回归后，再合并镜像的 `main` 并推送；主仓库提交 submodule 指针、Runtime 版本和文档，提交后执行 `make check-t3-sync` 确认 `t3code` 工作区干净且已推送、SDK 副本一致、主仓 gitlink 与本文 D-140 同步基线台账对齐且对应 `opengent/t3code:<rev>` 制品镜像已在仓库可查。只切换工作区不会更新已提交的 gitlink，也不会改变已部署实例。
5. **更新台账与提交信息（D-140）**：更新本文的「当前上游基线」、下方的「同步基线台账」表与核对日期，并在主仓更新子模块指针的提交信息中写入标准 Commit Trailer：
   ```text
   Upstream-Baseline: <upstream-sha> (<tag-or-version>)
   T3-Fork-PR: t3code#<pr> (<gitlink-sha>)
   Cross-Repo-Audit: clean | <brief note>
   SDK-Sync: checked
   ```
   **常规上游同步不再追加 `docs/design/decisions.md` 记录，也不再递增 PRD 版本号**（D-140）；仅当同步改动了跨仓契约（`OPENGENT_REMOTE` 门控、配对、环境 ID、Gateway CORS/协议头、客户端最小版本要求）时，才在 `decisions.md` 写入 ADR 并更新 PRD。M0 调研、归档、PoC 镜像、API 示例和版本格式测试中的旧版本不代表当前运行版本，无需逐一替换。

## 同步基线台账（D-140）

常规上游同步以本表与 Git 子模块提交历史作为唯一审计链（仅保留最近 10 次记录，更早历史可查阅 `git log -- t3code` 与 [decisions-archive.md](../archive/decisions-archive.md) 中的 D-035–D-139 历史记录）：

| 日期 | 上游基线（`pingdotgg/t3code`） | 私有镜像 PR / gitlink | 跨仓边界 / 备注 |
| --- | --- | --- | --- |
| 2027-01-01 | `f35ab6058a`（v0.1.18 / +298 提交） | t3code#235 / `8f381adb57` | 常规同步（D-140），合并上游 `f35ab6058a`（+298 提交）；解决 53 处合并冲突并保留 OpenGent 全部引用与扩展点（D-094 引用计数 `7384 → 7384`，D-113 覆盖 210 份重叠文件审查零误丢）；SQLite 迁移保留已合入的 `190`–`195`（`LATEST_DEADLINE_BREAKING_MIGRATION_ID = 194`）并将上游 `192_RunInstanceExecutionOrder` 顺延编号为 `196_RunInstanceExecutionOrder`；整合上游 `McpGatewayHttp.ts` `thread.deletedAt !== null` 拒绝、`serverSettings.ts` `reloadDecodedSettings`（补充 `unexpectedlyMissing` 保护）、`EventSink.ts` 血缘缓存与 `ProjectionStore.ts` `readableRunPayload`/`readableRuns`（保留覆盖索引表达与 `INDEXED BY`）、`storageCleanup.ts` 目录 `stat` 校验、`threadShell.ts` 多跳 `movedCopyKeys` 隐藏（保留 O(1) 增量索引差）、`supervisor.ts` `replacement.fiber.pollUnsafe()`、`terminalOutput.ts` 跨行截断 `linePen` 重置及 `provider-{acp,opencode,pi}` / `GitLabCli` / Web·Mobile·Nitro 三端草稿保存告警与 W1 信任域隔离；独立 Codex（`auto/gpt-6.3-astra`，`medium`，`reviewMode: "single"`）盲审 1 轮直接 `approved`（0 blocker / 0 should_fix）；`engines.node`（`^24.24 \|\| >=26.15`）、`packageManager`（`pnpm@12.26.0`）、`apps/server`（`0.1.18`）、`httpCors.ts`、`build-desktop-artifact.ts` 及 `@opengent/sdk` 零跨仓契约漂移（`TestDesktopOriginAndHeadersCORSContract`、`build-desktop-artifact.test.ts` 与 `make t3code-sdk CHECK=1` 通过）；完成 PRD §11.6 预发站 Web（`https://opengent.191027.xyz/`）+ 隔离平台模式服务端 + 隔离 `OPENGENT_REMOTE=1` Electron Desktop 实机验收（196/196 迁移落库、`databaseMigration: 196`、`connectSessionRenewal` 缺省、`t3code://app/#/welcome` 16/16 `window.opengentDesktop` 方法就绪、零残留清理），并完成双架构 `t3-runtime` 制品发布（`registry.cn-hangzhou.aliyuncs.com/opengent/t3code:8f381adb57`，`sha256:3d142351b338...`）与 `T3_FORCE_FETCH=1` 往返校验；后续叠加 t3code#236（`9b4165f7bb`，休眠云线程离线 settle/unsettle/snooze/unsnooze 同步与原生 Find/Copy/快捷键/Command Palette 全链路对齐，零跨仓契约漂移，独立盲审通过并完成 `registry.cn-hangzhou.aliyuncs.com/opengent/t3code:9b4165f7bb` 双架构制品发布与 `T3_FORCE_FETCH=1` 往返校验） |
| 2026-12-31 | `1b60a98bcd`（v0.1.18 / +251 提交） | t3code#233 / `503bdb6221` | 常规同步（D-140），合并上游 `1b60a98bcd`（+251 提交）并无损保留 `t3code#231`–`#234`（含休眠线程原生侧栏与统一只读视图改造）；解决 23 处合并冲突并保留 OpenGent 全部引用与扩展点（D-094 引用计数 `7346 → 7364`）；针对上游新增 T3 Connect 离线续签路径（`publicConfig.ts`、`AccountSignIn.ts`、`ConnectRenewal.ts`、`ServerEnvironment.ts`、`server.ts`）按 `isT3ConnectDisabled() \|\| opengentPlatform` fail-closed 门控并移除平台模式 `connectSessionRenewal` 能力字段；修复 SQLite 3.55.0 查询计划回归（`ProjectionStore.ts` `extra_run` 分支 `+run.thread_id` 保持 `run_id=?` O(1) 主键查找及覆盖索引断言）、修复既有的 `AgentSessionScanner.ts`（`808fa3c439`）`decodeTranscriptRecordFast` 与 `canSkipClaudeTranscriptLine` 遗漏 Claude `compactMetadata` / `message.usage` 解码与跳过回归、修复 `064_CanonicalizeThreadPullRequestLinks.test.ts` 重建前迁移完备性与 `sharedCheckoutGuard.test.ts` macOS `/var` 符号链接规范化；独立 Codex（`auto/gpt-6.3-astra`，`medium`）盲审 2 轮收敛至 `approved`（0 blocker / 0 should_fix）；`engines.node`（`^24.24 \|\| >=26.15`）、`packageManager`（`pnpm@12.26.0`）、`apps/server`（`0.1.18`）、SQLite 迁移（`193`–`195`）、`httpCors.ts`、`build-desktop-artifact.ts`（兼容新增 macOS `stageMacModifierPair`）及 `@opengent/sdk` 零跨仓契约漂移（`TestDesktopOriginAndHeadersCORSContract` 与 `make t3code-sdk CHECK=1` 通过）；完成 PRD §11.6 预发站 Web（`https://opengent.191027.xyz/`）+ 隔离平台模式服务端 + 隔离 `OPENGENT_REMOTE=1` Electron Desktop 实机验收（195/195 迁移落库、`databaseMigration: 195`、`connectSessionRenewal` 缺省、16 项 `window.opengentDesktop` 方法就绪、零残留清理），并完成双架构 `t3-runtime` 制品发布（`registry.cn-hangzhou.aliyuncs.com/opengent/t3code:503bdb6221`）与 `T3_FORCE_FETCH=1` 往返校验 |
| 2026-12-30 | `d16198f5c8`（v0.1.18 / +325 提交） | t3code#227 / `c24f90c108` | 常规同步（D-140），合并上游 `d16198f5c8`（+325 提交）并无损集成 `t3code#194–#226`（33 个 10WH 性能优化 PR）与 `t3code#228`（桌面登录与云连接唤醒修复）；SQLite 迁移保留已合并的 `193_HotQueryIndexes` / `194_SparseActiveLookupIndexes` 并将上游 `SubagentThreadIndex` 顺延编号为 `195_SubagentThreadIndex`（`LATEST_DEADLINE_BREAKING_MIGRATION_ID = 194`）；独立 Codex 盲审清零至 `approved`（0 blocker / 0 should_fix），加固 Mobile/Nitro 混合环境 `enableProviderUpdateChecks` 目标过滤、Nitro 平台更新与 Provider 安装/managed Codex 守卫、Web/Mobile/Nitro W1 peer-link 候选（含 discovery 刷新、同账号空令牌、间接路由、地图预填）与 handoff 克隆延续全链路（零微任务同步授权、三端 post-clone `checkAppAccess` 复核、Web `threadHandoffEnvironment.start` 本地 `pinnedBinding` 透传与线载荷剥离、`addProjectToMachine` `completed/failed/superseded` 与目标 tracker 身份复核、`CloneOperationGuard` 延续至弹窗异步授权后同步复核与全路径释放）；无损合并 `storageCleanup.ts`（`leasedHead` + `candidateEntries` + `removeKeepingHead`）、`threadFeed.ts`（WeakMap 缓存 + post-steer wake 目标）、`markdownRenderer.ts` / `ChatMarkdown.tsx`（节点复用 + 链接来源 + 流式 heading slug 缓存）与 `patches/` 锁文件哈希；`engines.node`（`^24.24 \|\| >=26.15`）与 `node:26.15.1-bookworm` SEA 对齐，`httpCors.ts` / `build-desktop-artifact.ts` 零跨仓契约漂移（`TestDesktopOriginAndHeadersCORSContract` 与 TS SDK 副本校验通过），完成 PRD §11.6 预发站 Web 与隔离 Electron 实机验收及双架构 `t3-runtime` 制品发布与 `T3_FORCE_FETCH=1` 往返校验；后续叠加 t3code#229（`3bae93bb9c`，`[Theo #6]` Batch 6b 清理未使用的冲突跟踪器、统一 metadata getter、合并单调用包装层并移除历史评审标签，零跨仓契约漂移）及 t3code#230（`fc521eb788`，发送消息自动重连/唤醒续发与跨视图云端连接状态同步，零跨仓契约漂移） |
| 2026-12-29 | `fbbdfed2db`（v0.1.18 / nightly.20261228.6939+27 / +289 提交） | t3code#189 / `5aff863b67` | 常规同步（D-140）；解决 22 处合并冲突并保留 OpenGent 全部引用与扩展点（D-094 引用计数 `7425 → 7425`）；独立盲审 7 轮收敛至 `approved`（0 blocker / 0 should_fix），将 Nitro W1 PR 评审草稿迁入扁平 Documents 文件 `pull-request-drafts-partitioned.json`（兼容 iOS `documentURL` / Android `documentFile`）并建立同步云撤权迁移屏障、持久旧云迁移截断标记与删除墓碑，统一 `documentFile.ts` 旧缓存幂等清理，打通 `EnvironmentOwnedData.layer` → `EnvironmentRegistry.clearEnvironmentStores` 错误传播，加固 `composerDrafts.ts` / `reviewComments.ts` / `threadOutbox.ts` 读盘异常与非空损坏文档 fail-closed 及非严格写盘失败重试，提取 `apps/mobile/src/features/pull-requests/pullRequestParams.ts` 消除既有 Mobile 六模块依赖环；保留上游 Windows server 打包与 `isOpengentDesktopBuild()` 分层守卫、`OrchestrationV2DynamicToolInput` 编码默认值与 `GitVcsDriverCore` 优化；`httpCors.ts`、`http.ts`、`packages/opengent-*`、`engines.node`（`26.15.1`）、`packageManager`（`pnpm@12.26.0`）、SQLite 迁移（`185`–`192`）与 `runtime/Dockerfile`（`t3@0.1.18`）零跨仓契约漂移（`TestDesktopOriginAndHeadersCORSContract` 实时校验与 TS SDK 副本校验通过）；后续叠加 t3code#190（`a8d98b2b91`）与 t3code#191（`f4cd2bb8e3`）新增成员端工作区随机名称生成、规格/节点/自定义镜像双向兼容性校验（严格对齐后端 `TargetTypeAllowed` 与 sandbox 能力/开关规则）、跨账号/API/分区/项目移除提交隔离、W5 `CreationIntentLedger` 平台源命名空间隔离及重试显式选择保护（独立盲审 4 轮收敛至 `approved`，0 blocker / 0 should_fix，零跨仓契约变更），t3code#192（`55da938ac8`）修复休眠云环境缓存线程列表展示（侧栏与空态混合检索、统一 W1 过期计时与只读护栏）及 `maxRuntimeMode` 下 `qwen-code` 托管投影拦截，及 t3code#193（`c47cabbc2f`）同步 `@opengent/sdk` `0.1.18` 构建产物（TS SDK 副本校验通过） |
| 2026-12-28 | `fb230fa425`（v0.1.18 / nightly.20261227.6885+38 / +121 提交） | t3code#186 / `ca22e6a855` | 常规同步（D-140）；解决 4 处合并冲突（`CodexAdapter.ts`、`EffectOutbox.ts`、`ProjectDefaultsSettings.tsx`、`terminalOutput.ts`），保留 OpenGent SQLite 迁移 `190`/`191` 并将上游 `LaunchNotices` 迁移顺延编号为 `192_LaunchNotices`；独立盲审 6 轮收敛至 `approved`（0 blocker / 0 should_fix），补齐 `LaunchNotices.ts` R6 `RuntimeDrainingError` 排空保留与重启/租约过期重试、Web/Mobile 实时 `EnvironmentRegistry.entries` W1 triage outbox 分层与 `initialScope === null` fail-closed 拦截、Nitro 追踪配对状态（`outboxPairingsTracked`）与升级前 `remove` 保留、Mobile `CloudPartitionLedger` 清理注册与冷启动 `signOut()`、Android `HybridT3Platform.removeCacheFiles` 失败抛出与 Nitro `_cloud-index.json` 严格解码、PR 草稿 `expectedScopeToken` 跨代防陈旧回调、Mobile cloud revoke 仅清理 `og1:` 分区并保留同环境本地/Relay 草稿，以及显式 `clearEnvironment` 精确环境归属判定防后缀碰撞误删；`httpCors.ts`、`http.ts`、`build-desktop-artifact.ts`、`packages/opengent-*`、`engines.node`（`26.15.1`）与 `runtime/Dockerfile`（`t3@0.1.18`）零跨仓契约漂移（`TestDesktopOriginAndHeadersCORSContract` 实时校验与 TS SDK 副本校验通过）；后续叠加 t3code#187（`81940a1525`）修复跨机云端忽略文件复制、`waitForClone` 断连/30s 驱逐有界恢复与后台复制异常捕获并对齐本地与 W1 授权自有云容器的原生 T3 侧栏项目分组及 React Compiler `cloudMetaVersion` 缓存联动，及 t3code#188（`c25a23d5d3`）同步主仓 Phase 1A TS SDK 构建产物（无跨仓契约漂移） |
| 2026-12-27 | `7742143d41`（v0.1.18 / nightly.20261227.6859 / +395 提交） | t3code#185 / `b80591218c` | 常规同步（D-140），叠加 t3code#170–#184；保留已合并的 SQLite 迁移 `185_LatestAuthoredMessageIndex` 与 `186_OrchestrationEventPromptSequence` 并将上游新增 5 项迁移顺延编号为 `187_FewerEventIndexWrites`–`191_SharedSessionSubagentIndexes`（`LATEST_DEADLINE_BREAKING_MIGRATION_ID = 188`）；独立盲审 8 轮收敛至 `approved`（0 blocker / 0 should_fix），补齐项目移除 W1 拒绝跨域迁移时的 Web/Mobile/Nitro 草稿与附件保留、受管云环境三端查询存储与内存 Atom/`writableQuery`/`skillMentions`/`pullRequests`/自定义持久化适配器的 W1 物理分区所有权与动态失效隔离、Mobile 共享授权到期检验及按逻辑环境跨代清理聚合、Nitro 串行化写后复核与中断安全清理，保留 OpenGent 命令面板与平台门控；`apps/server` 升至 `0.1.18` 同步更新 `runtime/Dockerfile` 回退版本 `T3_VERSION=0.1.18`，`httpCors.ts` 与 `build-desktop-artifact.ts` 零差异（`TestDesktopOriginAndHeadersCORSContract` 通过），`engines.node` 维持 `26.15.1`，TS SDK 副本校验通过 |
| 2026-12-26 | `865f3e1fb7`（v0.1.17 / nightly.20261225.6787 / +187 提交） | t3code#169 / `27c10c0d2d` | 常规同步（D-140），叠加 t3code#143–#168；保留已合并的 SQLite 迁移 `183_StepRetentionAndShellMessageIndexes` 与 `BaselineSchema`（上游新增迁移顺延编号为 `184_DeletedThreadCleanupClaims`、`185_LatestAuthoredMessageIndex`）；在 `WorkspaceFileSystem` 整合 `encoding: "base64"` 与 `replaceHandleContents` 崩溃安全写入（保留 `O_NOFOLLOW`/`O_NONBLOCK` FIFO `ENXIO` 与原子 `link(2)` 发布），新增 `expectedOriginSubdirectory` 与 `verifyNestedWorkspaceGitOwnership` 跨阶段固定嵌套目录链 `(path, dev, ino)` 防止绕过与符号链接/内层 `.git` 逃逸；在 `addProjectToMachine` 统一每次写入及根目录回退前 W1 授权/任务归属/目标身份/`exclusiveOriginCheckedFileWrite`/`base64FileTransfer` 复核并仅在确认根目录时允许回退；在 `composerDraftStore` 隔离本地图片分键存储与 `OPENGENT_REMOTE=1` W1 分区草稿桶，适配上游 Provider Settings 重构并保留 R8 登录/URL Auth/ACP 门控及 `CommandPaletteOverlay` 行为同步；`httpCors.ts` 零差异（`TestDesktopOriginAndHeadersCORSContract` 通过），`build-desktop-artifact.ts` 门控不变，`engines.node` 维持 `26.15.1`、`runtime/Dockerfile` 维持 `t3@0.1.17`，TS SDK 副本校验通过 |
| 2026-12-25 | `34f0f06a61`（v0.1.17 / +654 提交） | t3code#142 / `ee0bb0e538` | 常规同步（D-140），叠加企业版 t3code#141；解决 106 处上游合并冲突并加固 MCP 网关/会话管理器跨项目凭据轮换、并发撤销/关闭与设置快照原子校验，保留 C12 遥测隔离与 W1/D-151 边界；实机 Web/Electron E2E 发现并修复三处生产回归（`PlatformSessionState` 暴露不可变 `sid`/`loginGen` 并在 `useOpengentCloudRuntime` effect 内捕获 `tenantEpoch` 避免 React Compiler 静态缓存、`projectFaviconCache` 走 `opengentGateway.fetch` 且禁止云端回退裸 URL、`ThreadRouteView` 与 `OpengentDesktopPlatform`/`OpengentPlatformAuth` 补齐有界云端草稿水合等待、强制 W1 重试与主进程 15s HTTP 超时）；`httpCors.ts` 响应/请求头契约无变化，同步主仓 `cors_contract_test.go` 导入路径为 `@t3tools/contracts/environment`；`runtime/Dockerfile` 维持 `t3@0.1.17`、`engines.node` 维持 `26.15.1`，TS SDK 副本校验通过 |
| 2026-12-23 | `88f3b6b23f`（v0.1.17 / nightly.20261222+16） | t3code#140 / `78128623bc` | 常规同步（D-140），上游 +338 提交；保持 C12 遥测隔离（平台模式及 `OPENGENT_REMOTE=1` 默认关闭 `AnalyticsService`/`HealthTelemetry`/`relayTracing`/`telemetryFleet`/`clientErrorReporting` 并隐藏设置项），在 `@t3tools/client-runtime/mcp-server-form` 统一云端 MCP URL 与加密密钥存储前置校验（R40-B2/R25-B1/R40-B1/R43-B1）覆盖 Web/Mobile/Mobile-Nitro 三端，在 `WorkspaceFileSystem` 整合 `ifRevisions` 乐观并发与无死锁 `[inode, path]` 两级写锁、无阻塞临时 inode 锁及原子 `link(2)` 发布，保留移动/Nitro 云端发送许可与附件预传守卫；上游 `engines.node` 升至 `26.15.1` 同步更新 `runtime/t3/build.Dockerfile`，`httpCors.ts` 与 `build-desktop-artifact.ts` 零差异（`TestDesktopOriginAndHeadersCORSContract` 通过），`runtime/Dockerfile` 维持 `t3@0.1.17`，TS SDK 同步并通过 `--check`（归类 3 个新增错误码） |
| 2026-12-22 | `650fd63981`（v0.1.17 / nightly.20261221+20） | t3code#137 / `38da340385` | 常规同步（D-140），叠加 PR #135–#139；加固平台模式 `WorkspaceFolders`/`TaskFolders` 传递 Git 元数据边界（链式 `[include]`/`[includeIf]`、`config.worktree`、`%(prefix)`/`~user` 与空路径拒绝、全键续行解析、链式 `alternates`、`refs`/`objects` 符号链接检查）、`TaskFolders` 清理/恢复 `.git` 保守保护与 `linkedGitDir` 浏览前置校验、共享固定 `--git-dir` 的 `probeFolderHeadCommit`、云端语音录音 W1 分区隔离与托管桌面通知门控；上游 `#61922` 在 `httpCors.ts` 响应暴露头新增 `content-encoding`（Gateway 已透传，`TestDesktopOriginAndHeadersCORSContract` 通过）；`runtime/Dockerfile` 维持 `t3@0.1.17`，TS SDK 副本校验通过 |

## 构建与发布 Runtime 用的 t3（M3 R-B）

Runtime 镜像安装从私有镜像源码构建的 `t3`（含平台模式等改动），不使用 npm 上的上游包。子模块指针每次更新（镜像 PR 合并后）都要构建并发布对应的制品：

1. 单次 BuildKit 图原生构建双架构 Linux CLI 与用户 Web 归档（`make pr-prep` 或 `make t3-ensure` 会在远端缺失 `opengent/t3code:<rev>` 时自动调用；日常提交 PR 无需构建/推送 3.6 GB 的 `opengent/runtime` 多架构镜像或平台组件镜像）：
   ```bash
   make pr-prep                                                          # 提 PR 前推荐：按改动范围按需构建并发布 t3code:<rev>
   make t3-runtime                                                       # 单次并行产出 linux/arm64 + linux/amd64 + 用户 Web（本地已校验则秒级复用）
   make t3-runtime T3_PLATFORM=native                                    # 仅本机架构联调
   DOCKER_HOST=ssh://<amd64 主机> make t3-runtime T3_PLATFORM=linux/amd64  # 可选：在远端 amd64 主机单独构建
   ```
   构建镜像的 Node 版本跟随上游 `package.json` 的 `engines.node`（当前 26.15.1，单可执行文件构建要求完全一致）；升级上游时同步修改 `runtime/t3/build.Dockerfile` 的基础镜像与 `VP_NODE_VERSION`。`runtime/t3/build.Dockerfile` 将依赖清单（`manifests`）、纯 Rust `t3-resource-monitor` 双架构交叉编译、JS bundle、用户 Web 与双架构 SEA 生成（Apple Silicon 原生 `arm64` + 交叉 `--target linux-x64`）全部收敛到 `$BUILDPLATFORM` 原生执行一次，目标架构阶段仅挂载 BuildKit `pnpm` / `ccache` 持久化缓存组装外部原生依赖并以 `pigz` 多核压缩。
   归档写到 `runtime/.build/t3-archive/t3-<版本>-linux-{x64,arm64}.tar.gz`（版本由 `scripts/t3-version.sh` 推导：精确匹配标签 `v<base>` 时为 `<base>`，普通未打标签提交为 `<base>-og-<10位提交>`，`base` 已含预发布段时为 `<base>.og-<10位提交>`）；同时生成用户 Web（`OPENGENT_REMOTE=1` 构建的 Web 客户端，带 OpenGent 图标、不含 source map）`t3-web-opengent-<版本>.tar.gz`，与架构无关。构建容器需要访问 npm、Debian、crates.io 与 raw.githubusercontent.com；本机网络需要代理时设置 `T3_BUILD_PROXY`（构建容器能访问的地址，只用于许可证数据与 crates.io 的下载）。
   CLI 归档的运行时外部依赖（node-pty 等）在归档阶段按 `apps/server/package.json` 的版本范围重新安装，不使用锁文件。node-pty 发布新的预发布版本后，`^1.2.0-beta.15` 会解析到新版本，pnpm 因 `node-pty@1.2.0-beta.15` 补丁未被使用而失败（`ERR_PNPM_UNUSED_PATCH`，2026-10-24 遇到）。t3code#55（2026-10-24 合并，提交 `cd43ca2ea`）已在 `apps/server/package.json` 中把 node-pty 固定为锁文件与补丁使用的 `1.2.0-beta.15`，此后的提交（e94b3e9e4 起）按已提交的构建 Dockerfile 直接构建即可。只有构建早于该修复的提交（例如 92e397cef）时，才需要在临时的构建 Dockerfile 副本中、归档步骤之前把版本范围改为精确版本（不修改已提交的 Dockerfile）。以后升级 node-pty 时，补丁（`patches/node-pty@*.patch` 与 `pnpm-workspace.yaml` 的 `patchedDependencies`）、锁文件与 `apps/server/package.json` 的精确版本要一起改。

镜像源：`scripts/build-t3-runtime.sh` 传入的 `NPM_CONFIG_REGISTRY` 同时写入 `pnpm_config_registry` 与构建阶段的 `/root/.npmrc`，因为 pnpm 11 不读 `NPM_CONFIG_REGISTRY`；国内网络下用 `NPM_CONFIG_REGISTRY=https://registry.npmmirror.com/` 即可让 pnpm 也走镜像（2026-10-24 前需要临时 Dockerfile 副本）。
2. `docker login registry.cn-hangzhou.aliyuncs.com` 后执行 `make t3-publish`（内部先通过 `scripts/t3code-preflight.sh --require-pushed --require-sdk-sync` 校验 `t3code` HEAD 已推送至 `origin/main` 且已提交最新的 TypeScript SDK 副本；远端已存在同名制品镜像时默认秒级跳过，`T3_PUBLISH_OVERWRITE=1` 强制重推），在共享文件锁保护下校验修订元数据并复制归档到私有目录，拆分为用户 Web、arm64 CLI、x64 CLI 三层并发发布 `registry.cn-hangzhou.aliyuncs.com/opengent/t3code:<子模块提交前 10 位>`（附 `org.opengent.t3code.commit` 标签）。Gateway 镜像以 `--build-arg T3_ARTIFACT=<该制品镜像>` 按需挂载取出用户 Web（`make dev` 与 CI `images.yml` 按子模块提交自动设置）。
3. CI 与其他环境不需要私有源码仓库的权限：`make t3-fetch` 与 `make t3-runtime` 共用 `runtime/.build/.t3-archive.lock` 排他锁；本地 `runtime/.build/t3-archive` 已命中当前提交且校验通过时 `make t3-fetch` 默认秒级复用缓存（强制重拉传 `T3_FORCE_FETCH=1`），未命中时在暂存目录完成镜像 ID 固定、`org.opengent.t3code.commit` 标签校验（旧无标签镜像校验归档名中的 `og-<rev>`）与归档内容完整性校验后，以内核级目录交换无空窗发布到 `runtime/.build/t3-archive`；`make runtime-image-multiarch`（`scripts/build-runtime-multiarch.sh`）在共享锁内一次性校验修订并组装绑定修订的私有不可变构建上下文 `$work/context` 后交给 buildx。镜像中 `/opt/t3/SOURCE` 记录 t3 的来源。
