#!/usr/bin/env bash
# 从 t3code 子模块（已提交的源码）构建 Linux CLI 归档，经排他锁与暂存目录校验后原子发布到 runtime/.build/t3-archive（M3 R-B）。
# 用法：scripts/build-t3-runtime.sh [linux/amd64|linux/arm64]，默认本机 Docker 的架构。
# Web 构建需要代理下载许可证数据时设置 T3_BUILD_PROXY（构建容器可访问的地址，例如 OrbStack / Docker Desktop 中的 http://host.docker.internal:6152）。
# 版本号规则见 scripts/t3-version.sh（D-101，与 ops-release.md 一致）。
set -euo pipefail
script_path="$(cd "$(dirname "$0")" && pwd)/$(basename "$0")"
cd "$(dirname "$0")/.."
# shellcheck source=scripts/t3-version.sh
. scripts/t3-version.sh
exec_t3_archive_writer /usr/bin/env bash "$script_path" "$@"

platform=${1:-linux/$(docker version -f '{{.Server.Arch}}')}
resolve_t3_version HEAD
mkdir -p runtime/.build
work=${_T3_WORK_DIR:?_T3_WORK_DIR must be provided by exec_t3_archive_writer}
stage=${_T3_STAGE_DIR:?_T3_STAGE_DIR must be provided by exec_t3_archive_writer}

git -C t3code archive --format=tar "$t3_sha" -- . ':!.repos' | tar -x -C "$work"
cp runtime/t3/build.Dockerfile "$work/.opengent-build.Dockerfile"
echo "==> building t3 $t3_version ($platform) from t3code $t3_rev"
docker build --platform "$platform" -f "$work/.opengent-build.Dockerfile" \
  --build-arg T3_VERSION="$t3_version" ${NPM_CONFIG_REGISTRY:+--build-arg NPM_CONFIG_REGISTRY="$NPM_CONFIG_REGISTRY"} \
  ${T3_BUILD_PROXY:+--build-arg T3_BUILD_PROXY="$T3_BUILD_PROXY"} \
  --output "type=local,dest=$stage" "$work"

# 同一提交分两次构建 amd64 与 arm64 时保留已有的另一架构归档；提交或版本变化时自动丢弃旧提交产物。
existing_rev=$(cat runtime/.build/t3-archive/.t3code-rev 2>/dev/null || true)
existing_ver=$(cat runtime/.build/t3-archive/.t3code-version 2>/dev/null || true)
if [ "$existing_rev" = "$t3_rev" ] && [ "$existing_ver" = "$t3_version" ] && [ -d runtime/.build/t3-archive ]; then
  for sibling in "runtime/.build/t3-archive/t3-${t3_version}-linux-x64.tar.gz" \
                 "runtime/.build/t3-archive/t3-${t3_version}-linux-arm64.tar.gz" \
                 "runtime/.build/t3-archive/t3-web-opengent-${t3_version}.tar.gz"; do
    base=$(basename "$sibling")
    if [ -f "$sibling" ] && [ ! -f "$stage/$base" ]; then
      cp "$sibling" "$stage/$base"
    fi
  done
fi

shopt -s nullglob
built_cli=("$stage"/t3-"${t3_version}"-linux-*.tar.gz)
[ "${#built_cli[@]}" -ge 1 ] || { echo "expected CLI archive for $t3_version in $stage, got none" >&2; exit 1; }
for archive in "${built_cli[@]}"; do
  verify_t3_archive_file "$archive" cli "$t3_rev"
done
if [ -f "$stage/t3-web-opengent-${t3_version}.tar.gz" ]; then
  verify_t3_archive_file "$stage/t3-web-opengent-${t3_version}.tar.gz" web "$t3_rev"
fi

printf '%s\n' "$t3_rev" > "$stage/.t3code-rev"
printf '%s\n' "$t3_version" > "$stage/.t3code-version"
commit_t3_archive_stage "$stage"
