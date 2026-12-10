#!/usr/bin/env bash
# t3code 子模块跨仓一致性与出包前门禁检查（防止未提交改动、未推送提交、过期 SDK 副本或缺失制品镜像进入发布链路）。
#
# 用法：
#   scripts/t3code-preflight.sh [选项]
#     --require-clean          要求 t3code 工作区无未提交或未跟踪改动（git status --porcelain 为空）
#     --require-pushed         要求 t3code HEAD 已推送至 origin/main（fetch 后为 origin/main 的祖先）
#     --require-sdk-sync       要求 t3code/packages/opengent-sdk 已提交且与主仓 sdk/typescript 构建产物一致
#     --require-gitlink-match  要求主仓库 HEAD 记录的 t3code gitlink 与当前 t3code HEAD 一致
#     --require-artifact       要求镜像仓库中已存在对应的 opengent/t3code:<10位提交号> 制品镜像
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd -P)
cd "$root"

require_clean=0
require_pushed=0
require_sdk_sync=0
require_gitlink_match=0
require_artifact=0

while [ $# -gt 0 ]; do
  case "$1" in
    --require-clean) require_clean=1 ;;
    --require-pushed) require_pushed=1 ;;
    --require-sdk-sync) require_sdk_sync=1 ;;
    --require-gitlink-match) require_gitlink_match=1 ;;
    --require-artifact) require_artifact=1 ;;
    -h|--help)
      sed -n '2,10p' "$0"
      exit 0
      ;;
    *)
      echo "unknown option: $1" >&2
      exit 2
      ;;
  esac
  shift
done

t3_dir="$root/t3code"
if [ ! -d "$t3_dir" ]; then
  echo "t3code-preflight: directory $t3_dir does not exist" >&2
  exit 1
fi
t3_real=$(cd "$t3_dir" && pwd -P)
t3_top_raw=$(git -C "$t3_real" rev-parse --show-toplevel 2>/dev/null || true)
t3_top=""
if [ -n "$t3_top_raw" ] && [ -d "$t3_top_raw" ]; then
  t3_top=$(cd "$t3_top_raw" && pwd -P)
fi
if [ "$t3_top" != "$t3_real" ]; then
  echo "t3code-preflight: submodule t3code is not initialized (expected worktree at $t3_real, got '${t3_top:-none}')" >&2
  echo "run: git submodule update --init t3code" >&2
  exit 1
fi
t3_dir="$t3_real"

t3_sha=$(git -C "$t3_dir" rev-parse "HEAD^{commit}")
t3_rev=${t3_sha:0:10}
gitlink_sha=""
if gitlink_tree=$(git ls-tree HEAD t3code 2>/dev/null); then
  gitlink_sha=$(printf '%s\n' "$gitlink_tree" | awk '{print $3}')
fi
gitlink_rev=${gitlink_sha:0:10}
main_sha=$(git rev-parse --short=10 HEAD 2>/dev/null || echo "none")

echo "t3code-preflight: opengent=$main_sha gitlink=${gitlink_rev:-none} t3code=$t3_rev ($t3_sha)"

if [ "$require_clean" -eq 1 ]; then
  dirty=$(git -C "$t3_dir" status --porcelain)
  if [ -n "$dirty" ]; then
    echo "t3code-preflight: t3code working tree has uncommitted changes:" >&2
    printf '%s\n' "$dirty" >&2
    echo "commit and push changes to opengent7/t3code main before packaging." >&2
    exit 1
  fi
fi

if [ "$require_sdk_sync" -eq 1 ]; then
  if ! git -C "$t3_dir" diff --quiet HEAD -- packages/opengent-sdk || \
     [ -n "$(git -C "$t3_dir" ls-files --others --exclude-standard -- packages/opengent-sdk)" ]; then
    echo "t3code-preflight: t3code/packages/opengent-sdk has uncommitted changes; commit the synced SDK copy first." >&2
    exit 1
  fi
  ./scripts/sync-t3code-sdk.sh --check
fi

if [ "$require_pushed" -eq 1 ]; then
  if ! git -C "$t3_dir" fetch -q origin main; then
    echo "t3code-preflight: failed to fetch origin/main in t3code; cannot verify HEAD is pushed." >&2
    exit 1
  fi
  if ! git -C "$t3_dir" merge-base --is-ancestor "$t3_sha" FETCH_HEAD; then
    echo "t3code-preflight: t3code HEAD ($t3_rev) is not merged/pushed into origin/main." >&2
    echo "push t3code to origin/main before publishing artifacts or packaging installers." >&2
    exit 1
  fi
fi

if [ "$require_gitlink_match" -eq 1 ]; then
  if [ -z "$gitlink_sha" ]; then
    echo "t3code-preflight: main repository gitlink for t3code not found in HEAD." >&2
    exit 1
  fi
  if [ "$t3_sha" != "$gitlink_sha" ]; then
    echo "t3code-preflight: main repo HEAD gitlink ($gitlink_sha) != t3code HEAD ($t3_sha)." >&2
    echo "stage and commit the updated t3code submodule pointer in the main repository." >&2
    exit 1
  fi
elif [ -n "$gitlink_sha" ] && [ "$t3_sha" != "$gitlink_sha" ]; then
  echo "t3code-preflight: note: t3code HEAD ($t3_rev) differs from main repo HEAD gitlink ($gitlink_rev); remember to bump main repo gitlink after publishing." >&2
fi

if [ "$require_artifact" -eq 1 ]; then
  repo=${T3_ARTIFACT_REPO:-registry.cn-hangzhou.aliyuncs.com/opengent/t3code}
  image="${repo}:${t3_rev}"
  if ! docker buildx imagetools inspect "$image" >/dev/null 2>&1 && ! docker manifest inspect "$image" >/dev/null 2>&1; then
    echo "t3code-preflight: artifact image $image not found in registry (run make t3-runtime && make t3-publish)." >&2
    exit 1
  fi
  echo "t3code-preflight: verified artifact image $image"
fi

echo "t3code-preflight: ok"
