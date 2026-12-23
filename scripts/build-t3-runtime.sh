#!/usr/bin/env bash
# 从 t3code 子模块构建 Linux CLI 与用户 Web 归档，校验后经排他锁原子发布到 runtime/.build/t3-archive。
# 用法：scripts/build-t3-runtime.sh [all|linux/amd64,linux/arm64|linux/amd64|linux/arm64|native]
#   默认 all：在单次 BuildKit 图内原生完成 JS/Web/SEA/Rust 打包并并行产出双架构归档（可直接衔接 make t3-publish）；
#   native / 单架构：仅产出对应架构与用户 Web（同提交分次构建时自动保留另一架构归档）；
#   本地归档已是当前 t3code 提交且校验通过时直接复用（设置 T3_FORCE_REBUILD=1 强制重编）；代理经 T3_BUILD_PROXY 传入。
set -euo pipefail
script_path="$(cd "$(dirname "$0")" && pwd)/$(basename "$0")"
cd "$(dirname "$0")/.."
# shellcheck source=scripts/t3-version.sh
. scripts/t3-version.sh
exec_t3_archive_writer /usr/bin/env bash "$script_path" "$@"

req=${1:-all}
if [ "$req" = "native" ]; then
  req="linux/$(docker version -f '{{.Server.Arch}}')"
fi
case "$req" in
  all|linux/amd64,linux/arm64|linux/arm64,linux/amd64)
    target="out-all"
    want_x64=1
    want_arm64=1
    ;;
  linux/amd64)
    target="out-amd64"
    want_x64=1
    want_arm64=0
    ;;
  linux/arm64)
    target="out-arm64"
    want_x64=0
    want_arm64=1
    ;;
  *)
    echo "unsupported platform '$req' (expected all, native, linux/amd64, linux/arm64, or linux/amd64,linux/arm64)" >&2
    exit 2
    ;;
esac

resolve_t3_version HEAD
mkdir -p runtime/.build
work=${_T3_WORK_DIR:?_T3_WORK_DIR must be provided by exec_t3_archive_writer}
stage=${_T3_STAGE_DIR:?_T3_STAGE_DIR must be provided by exec_t3_archive_writer}

existing_dir="runtime/.build/t3-archive"
existing_rev=$(cat "$existing_dir/.t3code-rev" 2>/dev/null || true)
existing_ver=$(cat "$existing_dir/.t3code-version" 2>/dev/null || true)
existing_recipe=$(cat "$existing_dir/.t3code-recipe-sha" 2>/dev/null || true)
recipe_sha=$(if command -v sha256sum >/dev/null 2>&1; then sha256sum runtime/t3/build.Dockerfile; else shasum -a 256 runtime/t3/build.Dockerfile; fi | awk '{print $1}')

stage_file() {
  local src=$1 dst=$2
  ln -f "$src" "$dst" 2>/dev/null || cp -p "$src" "$dst"
}

if [ "${T3_FORCE_REBUILD:-}" != "1" ] && [ "$existing_rev" = "$t3_rev" ] && [ "$existing_ver" = "$t3_version" ] && [ "$existing_recipe" = "$recipe_sha" ] && [ -d "$existing_dir" ]; then
  cache_ok=1
  [ "$want_x64" -eq 1 ] && [ ! -f "$existing_dir/t3-${t3_version}-linux-x64.tar.gz" ] && cache_ok=0
  [ "$want_arm64" -eq 1 ] && [ ! -f "$existing_dir/t3-${t3_version}-linux-arm64.tar.gz" ] && cache_ok=0
  [ ! -f "$existing_dir/t3-web-opengent-${t3_version}.tar.gz" ] && cache_ok=0
  if [ "$cache_ok" -eq 1 ]; then
    [ "$want_x64" -eq 1 ] && { verify_t3_archive_file "$existing_dir/t3-${t3_version}-linux-x64.tar.gz" cli "$t3_rev" || cache_ok=0; }
    [ "$want_arm64" -eq 1 ] && [ "$cache_ok" -eq 1 ] && { verify_t3_archive_file "$existing_dir/t3-${t3_version}-linux-arm64.tar.gz" cli "$t3_rev" || cache_ok=0; }
    [ "$cache_ok" -eq 1 ] && { verify_t3_archive_file "$existing_dir/t3-web-opengent-${t3_version}.tar.gz" web "$t3_rev" || cache_ok=0; }
  fi
  if [ "$cache_ok" -eq 1 ]; then
    echo "==> reusing verified local t3 $t3_version archives for t3code $t3_rev (set T3_FORCE_REBUILD=1 to rebuild)"
    for existing in "$existing_dir/t3-${t3_version}-linux-x64.tar.gz" \
                    "$existing_dir/t3-${t3_version}-linux-arm64.tar.gz" \
                    "$existing_dir/t3-web-opengent-${t3_version}.tar.gz"; do
      if [ -f "$existing" ]; then
        stage_file "$existing" "$stage/$(basename "$existing")"
      fi
    done
    printf '%s\n' "$t3_rev" > "$stage/.t3code-rev"
    printf '%s\n' "$t3_version" > "$stage/.t3code-version"
    printf '%s\n' "$recipe_sha" > "$stage/.t3code-recipe-sha"
    commit_t3_archive_stage "$stage"
    exit 0
  fi
fi

git -C t3code archive --format=tar "$t3_sha" -- . ':!.repos' | tar -x -C "$work"
cp runtime/t3/build.Dockerfile "$work/.opengent-build.Dockerfile"
echo "==> building t3 $t3_version ($req -> $target) from t3code $t3_rev"
docker build --target "$target" -f "$work/.opengent-build.Dockerfile" \
  --build-arg T3_VERSION="$t3_version" ${NODE_IMAGE:+--build-arg NODE_IMAGE="$NODE_IMAGE"} \
  ${NPM_CONFIG_REGISTRY:+--build-arg NPM_CONFIG_REGISTRY="$NPM_CONFIG_REGISTRY"} \
  ${T3_BUILD_PROXY:+--build-arg T3_BUILD_PROXY="$T3_BUILD_PROXY"} \
  --output "type=local,dest=$stage" "$work"

# 同提交且同构建配方分次构建单架构时保留另一架构已校验归档；提交、版本或配方变化则自动丢弃旧产物。
if [ "$existing_rev" = "$t3_rev" ] && [ "$existing_ver" = "$t3_version" ] && [ "$existing_recipe" = "$recipe_sha" ] && [ -d "$existing_dir" ]; then
  for sibling in "$existing_dir/t3-${t3_version}-linux-x64.tar.gz" \
                 "$existing_dir/t3-${t3_version}-linux-arm64.tar.gz" \
                 "$existing_dir/t3-web-opengent-${t3_version}.tar.gz"; do
    base=$(basename "$sibling")
    if [ -f "$sibling" ] && [ ! -f "$stage/$base" ]; then
      stage_file "$sibling" "$stage/$base"
    fi
  done
fi

if [ "$want_x64" -eq 1 ] && [ ! -f "$stage/t3-${t3_version}-linux-x64.tar.gz" ]; then
  echo "expected linux-x64 CLI archive for $t3_version in $stage, got none" >&2
  exit 1
fi
if [ "$want_arm64" -eq 1 ] && [ ! -f "$stage/t3-${t3_version}-linux-arm64.tar.gz" ]; then
  echo "expected linux-arm64 CLI archive for $t3_version in $stage, got none" >&2
  exit 1
fi

shopt -s nullglob
built_cli=("$stage"/t3-"${t3_version}"-linux-*.tar.gz)
[ "${#built_cli[@]}" -ge 1 ] || { echo "expected CLI archive for $t3_version in $stage, got none" >&2; exit 1; }
for archive in "${built_cli[@]}"; do
  verify_t3_archive_file "$archive" cli "$t3_rev"
done
verify_t3_archive_file "$stage/t3-web-opengent-${t3_version}.tar.gz" web "$t3_rev"

printf '%s\n' "$t3_rev" > "$stage/.t3code-rev"
printf '%s\n' "$t3_version" > "$stage/.t3code-version"
printf '%s\n' "$recipe_sha" > "$stage/.t3code-recipe-sha"
commit_t3_archive_stage "$stage"
