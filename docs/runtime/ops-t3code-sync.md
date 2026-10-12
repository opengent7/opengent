# T3 Code 私有镜像与上游同步

> 状态：有效
> 最后核对：2026-10-11（基线提交 f40a16d）
> 关联代码：scripts/sync-t3code-upstream.sh、t3code/、.gitmodules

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
| `main` | OpenGent 开发分支，基于锁定的上游提交（当前 nightly `v0.0.46-nightly.20261010.2922`，`bd2346eda`） | 开发者 |
| `upstream/main` | 上游 main 的镜像 | 同步脚本 |
| 上游标签（`v*`） | 与上游同名 | 同步脚本 |

镜像仓库的 GitHub Actions 处于**关闭**状态：上游自带的工作流在我们的仓库里会因缺少上游密钥而失败，并消耗额度。M3 需要为客户端建 CI 时，只启用 OpenGent 自己的工作流（按工作流文件路径或在仓库设置中限制）。

## 同步上游（每月一次，或按需）

```bash
scripts/sync-t3code-upstream.sh
```

脚本把上游 main 推到镜像的 `upstream/main`，并推送全部标签；不会改动 `main`。默认缓存目录为 `~/.cache/opengent/t3code-upstream.git`。

## 把上游新版本合并进 OpenGent

1. 运行同步脚本，选定目标标签（优先正式标签，没有时选 nightly 标签）。
2. 在 `t3code/` 子模块中：

   ```bash
   git fetch origin --tags
   git switch main
   git switch -c chore/merge-upstream-<标签>
   git merge <标签>
   # 解决冲突；OpenGent 改动应集中在 packages/opengent-* 与 PRD §11.7 的扩展点中
   ```

3. 按 PRD §11.6 运行回归用例，通过后合并到镜像的 `main` 并推送。
4. 在主仓库更新 submodule 指针并提交：`git add t3code && git commit -m "chore(t3code): bump to <标签>"`。
5. 同步更新 `docs/design/decisions.md` 中 D-009 记录的基线版本（追加新条目）。
