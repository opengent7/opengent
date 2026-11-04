# T3 Code 私有镜像与上游同步

> 状态：有效
> 最后核对：2026-11-04（上游同步到 `bb4afa5425c52104a9261fa2d022cb8ba2fcc099`；最新 nightly `v0.1.7-nightly.20261104.4151` 落后 25 个提交，选择上游 main；镜像合并分支 PR #67；本轮本地验证与制品门状态见报告）
> 关联代码：scripts/sync-t3code-upstream.sh、scripts/build-t3-runtime.sh、scripts/publish-t3-runtime.sh、scripts/fetch-t3-runtime.sh、t3code/、.gitmodules、runtime/Dockerfile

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

当前升级目标为上游 `main` 的 `bb4afa5425c52104a9261fa2d022cb8ba2fcc099`（上游镜像 `upstream/main`）；最新 nightly `v0.1.7-nightly.20261104.4151`（`322f6544dfad0a3c8a0c8cbecf2c7f7874b14268`）虽已发布，但比 main 少 25 个提交，因此不作为源码基线。Runtime Dockerfile 的 npm 回退版本更新为 `t3@0.1.7`；正常平台 Runtime 仍从私有镜像源码构建并使用 `make t3-publish` 的制品。此次合并保留 OpenGent 平台扩展，镜像分支 `chore/merge-upstream-main` 的 PR 为 https://github.com/opengent7/t3code/pull/67。

`t3code/` 默认以 detached HEAD 锁定提交。工作区切换、主仓库提交的 gitlink、镜像 `main`、镜像 `upstream/main` 是不同状态；以 `git submodule status`、`git ls-tree HEAD t3code` 和远端引用分别核对，不能把刷新镜像当作已完成基线升级。

镜像仓库的 GitHub Actions 处于**关闭**状态：上游自带的工作流在我们的仓库里会因缺少上游密钥而失败，并消耗额度。M3 需要为客户端建 CI 时，只启用 OpenGent 自己的工作流（按工作流文件路径或在仓库设置中限制）。

## 同步上游（每月一次，或按需）

```bash
scripts/sync-t3code-upstream.sh
```

脚本把上游 main 推到镜像的 `upstream/main`，并推送全部标签；不会改动 `main`。默认缓存目录为 `~/.cache/opengent/t3code-upstream.git`。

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

   若当前基线没有 OpenGent 补丁，并且 `git merge-base --is-ancestor <基点> <标签>` 对当前 HEAD、本地 `main` 和 `origin/main` 均成功，可直接 `git switch --detach <标签>`，不需要创建合并提交。任一检查失败时，先审查独有提交并合并，不能跳过本地改动。镜像中必须已有目标标签，确保其他开发者能够获取该 gitlink。

3. 同步修改 `runtime/Dockerfile` 的 `T3_VERSION`，避免源码和实例 Runtime 版本分离。检查 og-init 的启动、配对与会话 CLI，Runtime Agent 的编排协议、活跃度读取和 Provider 设置是否兼容。构建新镜像后运行 `OPENGENT_TEST_RUNTIME_IMAGE=<镜像> go test -tags=integration -run '^TestRealRuntimeImage$' -count=1 ./test/`（在 `server/` 中）。这是 Runtime 冒烟检查；PRD §11.6 的真实实例 Web / Electron 回归仍需单独执行。
4. 按 PRD §11.6 完成回归后，再合并镜像的 `main` 并推送；主仓库提交 submodule 指针、Runtime 版本和文档。只切换工作区不会更新已提交的 gitlink，也不会改变已部署实例。
5. 更新本文的当前基线与核对日期；在 `docs/design/decisions.md` 追加基线选择，保留 D-009 的历史记录。PRD 的当前基线引用与版本记录一并更新；M0 调研、归档、PoC 镜像、API 示例和版本格式测试中的旧版本不代表当前运行版本，无需逐一替换。

## 构建与发布 Runtime 用的 t3（M3 R-B）

Runtime 镜像安装从私有镜像源码构建的 `t3`（含平台模式等改动），不使用 npm 上的上游包。子模块指针每次更新（镜像 PR 合并后）都要构建并发布对应的制品：

1. 两种架构各构建一次 Linux CLI 归档（`node-pty` 需要在目标架构上编译，不交叉编译）：
   ```bash
   make t3-runtime T3_PLATFORM=linux/arm64                              # 本机（Apple Silicon）
   DOCKER_HOST=ssh://<amd64 主机> make t3-runtime T3_PLATFORM=linux/amd64  # 或任意 amd64 Docker
   ```
   归档写到 `runtime/.build/t3-archive/t3-<上游标签>.og-<提交>-linux-{x64,arm64}.tar.gz`；同时生成用户 Web（`OPENGENT_REMOTE=1` 构建的 Web 客户端，带 OpenGent 图标、不含 source map）`t3-web-opengent-<版本>.tar.gz`，与架构无关。构建容器需要访问 npm、Debian、crates.io 与 raw.githubusercontent.com；本机网络需要代理时设置 `T3_BUILD_PROXY`（构建容器能访问的地址，只用于许可证数据与 crates.io 的下载）。
   CLI 归档的运行时外部依赖（node-pty 等）在归档阶段按 `apps/server/package.json` 的版本范围重新安装，不使用锁文件。node-pty 发布新的预发布版本后，`^1.2.0-beta.15` 会解析到新版本，pnpm 因 `node-pty@1.2.0-beta.15` 补丁未被使用而失败（`ERR_PNPM_UNUSED_PATCH`，2026-10-24 遇到）。t3code#55（2026-10-24 合并，提交 `cd43ca2ea`）已在 `apps/server/package.json` 中把 node-pty 固定为锁文件与补丁使用的 `1.2.0-beta.15`，此后的提交（e94b3e9e4 起）按已提交的构建 Dockerfile 直接构建即可。只有构建早于该修复的提交（例如 92e397cef）时，才需要在临时的构建 Dockerfile 副本中、归档步骤之前把版本范围改为精确版本（不修改已提交的 Dockerfile）。以后升级 node-pty 时，补丁（`patches/node-pty@*.patch` 与 `pnpm-workspace.yaml` 的 `patchedDependencies`）、锁文件与 `apps/server/package.json` 的精确版本要一起改。

镜像源：`scripts/build-t3-runtime.sh` 传入的 `NPM_CONFIG_REGISTRY` 同时写入 `pnpm_config_registry` 与构建阶段的 `/root/.npmrc`，因为 pnpm 11 不读 `NPM_CONFIG_REGISTRY`；国内网络下用 `NPM_CONFIG_REGISTRY=https://registry.npmmirror.com/` 即可让 pnpm 也走镜像（2026-10-24 前需要临时 Dockerfile 副本）。
2. `docker login registry.cn-hangzhou.aliyuncs.com` 后执行 `make t3-publish`，发布 `registry.cn-hangzhou.aliyuncs.com/opengent/t3code:<子模块提交前 10 位>`（只含归档文件的 scratch 镜像：两种架构的 CLI 归档与用户 Web）。Gateway 镜像以 `--build-arg T3_ARTIFACT=<该制品镜像>` 取出用户 Web（`make dev` 按子模块提交自动设置）。
3. CI 与其他环境不需要私有源码仓库的权限：`make t3-fetch` 按主仓库记录的子模块提交（`git ls-tree`）拉取制品并放到 `runtime/.build/t3-archive`，随后 `make runtime-image` 安装它。镜像中 `/opt/t3/SOURCE` 记录 t3 的来源。
