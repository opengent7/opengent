#!/usr/bin/env bash
# 拉取主仓库记录的 t3code 子模块提交对应的制品镜像，把 Linux CLI 归档放到 runtime/.build/t3-archive（M3 R-B）。
# 只读取 gitlink（git ls-tree），不需要检出私有子模块；T3_REV 可指定其他提交（前 10 位）；CI 中先 docker login registry.cn-hangzhou.aliyuncs.com。
set -euo pipefail
cd "$(dirname "$0")/.."
repo=${T3_ARTIFACT_REPO:-registry.cn-hangzhou.aliyuncs.com/opengent/t3code}
rev=${T3_REV:-$(git ls-tree HEAD t3code | awk "{print substr(\$3, 1, 10)}")}
[ -n "$rev" ] || { echo "t3code is not a submodule at HEAD" >&2; exit 1; }
docker pull -q "$repo:$rev" >/dev/null
id=$(docker create "$repo:$rev" /none)
trap 'docker rm "$id" >/dev/null' EXIT
mkdir -p runtime/.build/t3-archive
docker cp "$id:/t3-archive/." runtime/.build/t3-archive/
ls runtime/.build/t3-archive
