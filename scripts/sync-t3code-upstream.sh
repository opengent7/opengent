#!/usr/bin/env bash
# 把上游 pingdotgg/t3code 同步到私有镜像 opengent7/t3code：
#   上游 main  -> 镜像的 upstream/main 分支
#   上游标签   -> 镜像的同名标签
# 不会改动镜像的 main（OpenGent 开发分支）。合并上游到 main 的步骤见 docs/runtime/dev-t3code-sync.md。
set -euo pipefail

UPSTREAM="https://github.com/pingdotgg/t3code.git"
MIRROR="${T3CODE_MIRROR_URL:-git@github.com:opengent7/t3code.git}"
CACHE="${T3CODE_MIRROR_CACHE:-$HOME/.cache/opengent/t3code-upstream.git}"

if [ ! -d "$CACHE" ]; then
  mkdir -p "$(dirname "$CACHE")"
  git clone --bare "$UPSTREAM" "$CACHE"
fi

git -C "$CACHE" fetch --prune --tags "$UPSTREAM" "+refs/heads/main:refs/heads/main"
git -C "$CACHE" push "$MIRROR" "refs/heads/main:refs/heads/upstream/main"
git -C "$CACHE" push "$MIRROR" --tags

echo "upstream/main -> $(git -C "$CACHE" rev-parse --short main)"
echo "最新的 nightly 标签："
git -C "$CACHE" tag --sort=-creatordate --list 'v*-nightly.*' | head -3
echo "最新的正式标签："
git -C "$CACHE" tag --sort=-creatordate --list 'v[0-9]*' | grep -v -- '-' | head -3
echo "合并到镜像 main 时别忘了：在主仓库执行 make t3code-sdk 同步 TypeScript SDK 副本（docs/runtime/dev-t3code-sync.md）。"
