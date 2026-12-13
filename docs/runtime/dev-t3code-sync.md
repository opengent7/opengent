# T3 Code 私有镜像与上游同步

> 状态：有效
> 最后核对：2026-12-13（基线 main@950094de；同步上游 2f9b3d97e9 / v0.1.16+100，按 D-140 记录于本文基线台账与 Commit Trailer）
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

当前上游基线为上游 `main` 的 `2f9b3d97e9`（2026-12-13，版本已升至 `0.1.16`，`v0.1.16`（`64fe9a63cd`）之后 100 个提交、`v0.1.17-nightly.20261212.6120`（`5637ac704f`）之后 30 个提交），经 t3code#119（`a67ff93a60`）以 merge commit 合并进镜像 `main`，后续补充 `OPENGENT_REMOTE` 禁 star 提示（`158780d211`）并同步 `0.1.16` TypeScript SDK 副本（`a3855417bf`，`make t3code-sdk CHECK=1`），主仓库 gitlink 锁定 `a3855417bf`。`runtime/Dockerfile` 的 npm 回退版本同步更新为 `t3@0.1.16`；平台 Runtime 使用 `make t3-publish` 发布的源码归档制品（`registry.cn-hangzhou.aliyuncs.com/opengent/t3code:a3855417bf`）。

`t3code/` 默认以 detached HEAD 锁定提交。工作区切换、主仓库提交的 gitlink、镜像 `main`、镜像 `upstream/main` 是不同状态；以 `git submodule status`、`git ls-tree HEAD t3code` 和远端引用分别核对，不能把刷新镜像当作已完成基线升级。

镜像仓库的 GitHub Actions 处于**关闭**状态：上游自带的工作流在我们的仓库里会因缺少上游密钥而失败，并消耗额度。M3 需要为客户端建 CI 时，只启用 OpenGent 自己的工作流（按工作流文件路径或在仓库设置中限制）。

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

   解决冲突后逐文件核对 OpenGent 改动没有丢失：对合并前后都存在、且 OpenGent 改过的上游文件，比较 `grep -ci opengent` 的计数，减少的逐个说明（上游删除了该文件、逻辑移到了别处）或补回。比较对象是**上一轮正确合并之前**的 OpenGent 树，而不只是镜像 `main`：v0.1.5 合并（t3code#66）在上游重构过的文件里丢失过 OpenGent 改动，只和 `main` 比较发现不了（D-094）。反过来也要核对上游改动没有丢失：把上一轮上游基线到本轮上游的新增行，与合并结果比较，缺失较多的文件逐个说明或补回；t3code#90 解决冲突时整体保留 OpenGent 一侧，丢掉了 4 个文件的上游修复，直到下一轮合并才发现（D-113）。安全 overrides 用 `^` 范围写法，被打补丁的包在 overrides 中固定到补丁版本，否则不带锁文件的安装会报 `ERR_PNPM_UNUSED_PATCH`。随后运行 `pnpm typecheck`、`pnpm lint`、`pnpm knip:check`、各包测试以及 Web 的默认构建与 `OPENGENT_REMOTE=1` 构建；失败的测试在纯上游工作树上复跑，区分环境问题和合并回归。运行测试前取消 `OPENGENT_REMOTE`（`env -u OPENGENT_REMOTE …`）：shell 中导出的 `OPENGENT_REMOTE=1` 会让上游测试挂起。上游 `packageManager` 为 pnpm 12，本机的 pnpm 11 会按它自动切换。依赖安装使用 `--registry=https://registry.npmjs.org/`：npmmirror 同步滞后，可能缺少锁文件中的新版本（2026-11-13 缺 `gt@2.27.0`）。根目录的 `pnpm run test`（`vp run -r test`）在第一个失败处停止其余包，需要逐包运行才能看到全部结果（只运行 `apps/*` 与 `packages/*`，`.repos/` 下是上游引入的参考仓库）。上游自 2026-12-01 起使用 General Translation v12（`gt`、`msg` 为标签模板，目录键随之改变）：解决冲突时 OpenGent 文案改写为 `` gt`… ${{ name }}` `` 形式，翻译目录取上游版本后在 `apps/web`、`apps/mobile` 执行 `node node_modules/gt/bin/main.js generate` 与 `vp fmt`，再把 OpenGent 文案按英文原文从合并前的目录补回各语言译文，`node scripts/i18n-check.ts` 应通过。Electron 二进制下载走 GitHub，本机不通时用 `ELECTRON_MIRROR=https://npmmirror.com/mirrors/electron/` 执行 `electron/install.js`，否则 `apps/desktop` 测试会卡在安装。macOS 的 APFS 不区分大小写，`apps/desktop` 中断言 `com.t3tools.T3Code.png` 与 `com.t3tools.t3code.png` 同时存在的两个 Linux 图标用例在本机必然失败，属于环境问题。

   若当前基线没有 OpenGent 补丁，并且 `git merge-base --is-ancestor <基点> <标签>` 对当前 HEAD、本地 `main` 和 `origin/main` 均成功，可直接 `git switch --detach <标签>`，不需要创建合并提交。任一检查失败时，先审查独有提交并合并，不能跳过本地改动。镜像中必须已有目标标签，确保其他开发者能够获取该 gitlink。

   合并完成后（直接切到标签时也一样），除冲突文件外还须对**无冲突的跨仓边界改动**做一次专项 `git diff <上一轮上游基线>..<本轮目标> -- apps/desktop scripts/build-desktop-artifact.ts apps/server/src/httpCors.ts packages/client-runtime apps/web/src/components/CommandPalette.tsx apps/web/src/state/shell.ts` 审查：核对桌面端自定义协议与 `Origin`（如 `t3code://app`）、浏览器/桌面请求头白名单（`browserApiCorsAllowedHeaders`，须与主仓 `server/internal/gateway/instance.go` 及 `cors_contract_test.go` 一致）、安装包产物校验脚本（`build-desktop-artifact.ts` 的文件数/体积上限是否按 `isOpengentDesktopBuild()` 兼容 `OPENGENT_REMOTE=1` 产物），以及命令面板/侧栏空状态入口在 `OPENGENT_REMOTE=1` 无本地主环境时是否仍闭环。随后在主仓库执行 `make t3code-sdk`，把 `sdk/typescript` 的当前构建产物同步到子模块的 `packages/opengent-sdk/lib`（成员客户端使用这份副本），并在子模块中随合并一起提交；`make t3code-sdk CHECK=1` 应通过。**每次跟随上游更新都要做这一步**（产品负责人 2026-11-18 要求）：副本不会自动跟随 SDK 的修改，曾经在 SDK 修复幂等重试之后仍保留旧行为（opengent#395、t3code#78）。主仓库的 SDK 有成员客户端需要的修改时，不等上游同步也单独执行一次。

3. 同步修改 `runtime/Dockerfile` 的 `T3_VERSION`，避免源码和实例 Runtime 版本分离。检查 og-init 的启动、配对与会话 CLI，Runtime Agent 的编排协议、活跃度读取和 Provider 设置是否兼容。构建新镜像后运行 `OPENGENT_TEST_RUNTIME_IMAGE=<镜像> go test -tags=integration -run '^TestRealRuntimeImage$' -count=1 ./test/`（在 `server/` 中）。这是 Runtime 冒烟检查；PRD §11.6 的真实实例 Web / Electron 回归仍需单独执行。
4. 按 PRD §11.6 完成回归后，再合并镜像的 `main` 并推送；主仓库提交 submodule 指针、Runtime 版本和文档，提交后执行 `make check-t3-sync` 确认 `t3code` 工作区干净且已推送、SDK 副本一致、主仓 gitlink 对齐且对应 `opengent/t3code:<rev>` 制品镜像已在仓库可查。只切换工作区不会更新已提交的 gitlink，也不会改变已部署实例。
5. **更新台账与提交信息（D-140）**：更新本文的「当前上游基线」、下方的「同步基线台账」表与核对日期，并在主仓更新子模块指针的提交信息中写入标准 Commit Trailer：
   ```text
   Upstream-Baseline: <upstream-sha> (<tag-or-version>)
   T3-Fork-PR: t3code#<pr> (<gitlink-sha>)
   Cross-Repo-Audit: clean | <brief note>
   SDK-Sync: checked
   ```
   **常规上游同步不再追加 `docs/design/decisions.md` 记录，也不再递增 PRD 版本号**（D-140）；仅当同步改动了跨仓契约（`OPENGENT_REMOTE` 门控、配对、环境 ID、Gateway CORS/协议头、客户端最小版本要求）时，才在 `decisions.md` 写入 ADR 并更新 PRD。M0 调研、归档、PoC 镜像、API 示例和版本格式测试中的旧版本不代表当前运行版本，无需逐一替换。

## 同步基线台账（D-140）

常规上游同步以本表与 Git 子模块提交历史作为唯一审计链（仅保留最近 10 次记录，更早历史可查阅 `git log -- t3code` 与 D-009–D-139）：

| 日期 | 上游基线（`pingdotgg/t3code`） | 私有镜像 PR / gitlink | 跨仓边界 / 备注 |
| --- | --- | --- | --- |
| 2026-12-13 | `2f9b3d97e9`（v0.1.16+100 / nightly.20261212+30） | t3code#119 / `a67ff93a60` | 常规同步（D-140）；`apps/server` 升级 `0.1.16` 同步 `runtime/Dockerfile` 回退版本，跨仓边界 3a–3c 无变更 |
| 2026-12-12 | `726c83dd12`（0.1.15 / nightly.20261211+47） | t3code#118 / `dde1fef17e` | 重构 `runtime/t3/build.Dockerfile` 单图双架构构建 + `make pr-prep`（D-139） |
| 2026-12-11 | `5693969761` | t3code#115 / `3d7a131205` | 常规同步（D-138） |
| 2026-12-10 | `03aa57aa65` | t3code#114 / `53977ef5e2` | 桌面端 Origin 保留、平台模式修复 + `make check-t3-sync`（D-135） |
| 2026-12-09 | `378973a2e0` | t3code#113 / `b3c4968a84` | 常规同步（D-132） |
| 2026-12-08 | `d6af543d8f`（v0.1.15） | t3code#110-111 / `11aa99c1fb` | 上游升级 Node 26.14.0 / pnpm 12.26.0，平台发布 v0.1.15（D-130） |
| 2026-12-07 | `5f8c017426` | t3code#107 / `84ade993dc` | 常规同步（D-125） |
| 2026-12-06 | `67bcb9f534`（v0.1.14） | t3code#106 / `f67a8e740e` | 常规同步（D-124） |

## 构建与发布 Runtime 用的 t3（M3 R-B）

Runtime 镜像安装从私有镜像源码构建的 `t3`（含平台模式等改动），不使用 npm 上的上游包。子模块指针每次更新（镜像 PR 合并后）都要构建并发布对应的制品：

1. 单次 BuildKit 图原生构建双架构 Linux CLI 与用户 Web 归档（`make pr-prep` 或 `make t3-ensure` 会在远端缺失 `opengent/t3code:<rev>` 时自动调用；日常提交 PR 无需构建/推送 3.6 GB 的 `opengent/runtime` 多架构镜像或平台组件镜像）：
   ```bash
   make pr-prep                                                          # 提 PR 前推荐：按改动范围按需构建并发布 t3code:<rev>
   make t3-runtime                                                       # 单次并行产出 linux/arm64 + linux/amd64 + 用户 Web（本地已校验则秒级复用）
   make t3-runtime T3_PLATFORM=native                                    # 仅本机架构联调
   DOCKER_HOST=ssh://<amd64 主机> make t3-runtime T3_PLATFORM=linux/amd64  # 可选：在远端 amd64 主机单独构建
   ```
   构建镜像的 Node 版本跟随上游 `package.json` 的 `engines.node`（当前 26.14.0，单可执行文件构建要求完全一致）；升级上游时同步修改 `runtime/t3/build.Dockerfile` 的基础镜像与 `VP_NODE_VERSION`。`runtime/t3/build.Dockerfile` 将依赖清单（`manifests`）、纯 Rust `t3-resource-monitor` 双架构交叉编译、JS bundle、用户 Web 与双架构 SEA 生成（Apple Silicon 原生 `arm64` + 交叉 `--target linux-x64`）全部收敛到 `$BUILDPLATFORM` 原生执行一次，目标架构阶段仅挂载 BuildKit `pnpm` / `ccache` 持久化缓存组装外部原生依赖并以 `pigz` 多核压缩。
   归档写到 `runtime/.build/t3-archive/t3-<版本>-linux-{x64,arm64}.tar.gz`（版本由 `scripts/t3-version.sh` 推导：精确匹配标签 `v<base>` 时为 `<base>`，普通未打标签提交为 `<base>-og-<10位提交>`，`base` 已含预发布段时为 `<base>.og-<10位提交>`）；同时生成用户 Web（`OPENGENT_REMOTE=1` 构建的 Web 客户端，带 OpenGent 图标、不含 source map）`t3-web-opengent-<版本>.tar.gz`，与架构无关。构建容器需要访问 npm、Debian、crates.io 与 raw.githubusercontent.com；本机网络需要代理时设置 `T3_BUILD_PROXY`（构建容器能访问的地址，只用于许可证数据与 crates.io 的下载）。
   CLI 归档的运行时外部依赖（node-pty 等）在归档阶段按 `apps/server/package.json` 的版本范围重新安装，不使用锁文件。node-pty 发布新的预发布版本后，`^1.2.0-beta.15` 会解析到新版本，pnpm 因 `node-pty@1.2.0-beta.15` 补丁未被使用而失败（`ERR_PNPM_UNUSED_PATCH`，2026-10-24 遇到）。t3code#55（2026-10-24 合并，提交 `cd43ca2ea`）已在 `apps/server/package.json` 中把 node-pty 固定为锁文件与补丁使用的 `1.2.0-beta.15`，此后的提交（e94b3e9e4 起）按已提交的构建 Dockerfile 直接构建即可。只有构建早于该修复的提交（例如 92e397cef）时，才需要在临时的构建 Dockerfile 副本中、归档步骤之前把版本范围改为精确版本（不修改已提交的 Dockerfile）。以后升级 node-pty 时，补丁（`patches/node-pty@*.patch` 与 `pnpm-workspace.yaml` 的 `patchedDependencies`）、锁文件与 `apps/server/package.json` 的精确版本要一起改。

镜像源：`scripts/build-t3-runtime.sh` 传入的 `NPM_CONFIG_REGISTRY` 同时写入 `pnpm_config_registry` 与构建阶段的 `/root/.npmrc`，因为 pnpm 11 不读 `NPM_CONFIG_REGISTRY`；国内网络下用 `NPM_CONFIG_REGISTRY=https://registry.npmmirror.com/` 即可让 pnpm 也走镜像（2026-10-24 前需要临时 Dockerfile 副本）。
2. `docker login registry.cn-hangzhou.aliyuncs.com` 后执行 `make t3-publish`（内部先通过 `scripts/t3code-preflight.sh --require-pushed --require-sdk-sync` 校验 `t3code` HEAD 已推送至 `origin/main` 且已提交最新的 TypeScript SDK 副本；远端已存在同名制品镜像时默认秒级跳过，`T3_PUBLISH_OVERWRITE=1` 强制重推），在共享文件锁保护下校验修订元数据并复制归档到私有目录，拆分为用户 Web、arm64 CLI、x64 CLI 三层并发发布 `registry.cn-hangzhou.aliyuncs.com/opengent/t3code:<子模块提交前 10 位>`（附 `org.opengent.t3code.commit` 标签）。Gateway 镜像以 `--build-arg T3_ARTIFACT=<该制品镜像>` 按需挂载取出用户 Web（`make dev` 与 CI `images.yml` 按子模块提交自动设置）。
3. CI 与其他环境不需要私有源码仓库的权限：`make t3-fetch` 与 `make t3-runtime` 共用 `runtime/.build/.t3-archive.lock` 排他锁；本地 `runtime/.build/t3-archive` 已命中当前提交且校验通过时 `make t3-fetch` 默认秒级复用缓存（强制重拉传 `T3_FORCE_FETCH=1`），未命中时在暂存目录完成镜像 ID 固定、`org.opengent.t3code.commit` 标签校验（旧无标签镜像校验归档名中的 `og-<rev>`）与归档内容完整性校验后，以内核级目录交换无空窗发布到 `runtime/.build/t3-archive`；`make runtime-image-multiarch`（`scripts/build-runtime-multiarch.sh`）在共享锁内一次性校验修订并组装绑定修订的私有不可变构建上下文 `$work/context` 后交给 buildx。镜像中 `/opt/t3/SOURCE` 记录 t3 的来源。
