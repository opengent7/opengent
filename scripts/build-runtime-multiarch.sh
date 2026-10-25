#!/usr/bin/env bash
# 用 buildx 一次构建 linux/amd64 + linux/arm64 的 Runtime 镜像（make runtime-image-multiarch 调用，og-init 与 runtime-agent
# 已由 make 交叉编译到 runtime/.build/linux-<arch>/）。同一平台既有 amd64 又有 arm64 机器时，Runtime 版本必须登记多架构 index 的
# digest，否则其中一种机器会拉到另一种架构的镜像。
#
#   scripts/build-runtime-multiarch.sh --image REPO:TAG [--platforms linux/amd64,linux/arm64] [--builder NAME] [--push] [--dry-run]
#
# 不带 --push 时只构建（结果留在 buildx 缓存中，用于验证两种架构都能构建）；--push 推送 index 并输出 REPO@sha256:<index digest>，
# 即登记 Runtime 版本用的镜像引用。推送前先 docker login（不要把仓库密码写进文件）。--dry-run 只做检查并打印 buildx 命令。
# 额外的构建参数取自环境变量 RUNTIME_BUILD_ARGS（与 make runtime-image 相同，例如代理）。
set -euo pipefail
cd "$(dirname "$0")/.."

IMAGE="" PLATFORMS="linux/amd64,linux/arm64" BUILDER="${BUILDX_BUILDER:-}" PUSH=0 DRY_RUN=0
while [ $# -gt 0 ]; do
  case "$1" in
    --image) IMAGE=$2; shift 2 ;;
    --platforms) PLATFORMS=$2; shift 2 ;;
    --builder) BUILDER=$2; shift 2 ;;
    --push) PUSH=1; shift ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) sed -n '2,11p' "$0"; exit 0 ;;
    *) echo "unknown option: $1" >&2; exit 2 ;;
  esac
done
[ -n "$IMAGE" ] || { echo "--image is required" >&2; exit 2; }
case "$IMAGE" in *@*) echo "--image must be REPO:TAG (the digest is printed after the push)" >&2; exit 2 ;; esac
case "${IMAGE##*/}" in *:*) ;; *) echo "--image must include a tag (REPO:TAG)" >&2; exit 2 ;; esac

# 每种架构都要有 og-init / runtime-agent，以及当前 t3code 提交的 CLI 归档。没有归档时 Dockerfile 会退回 npm 上的上游 t3
# （没有平台模式改动），发布的镜像不能这样构建；目录中有其他提交的归档时 Dockerfile 可能选错，也拒绝。
rev=${T3_REV:-$(git ls-tree HEAD t3code | awk '{print substr($3, 1, 10)}')}
[ -n "$rev" ] || { echo "t3code is not a submodule at HEAD (set T3_REV)" >&2; exit 1; }
IFS=, read -r -a platforms <<< "$PLATFORMS"
for p in "${platforms[@]}"; do
  arch=${p#linux/}
  case "$arch" in amd64) key=x64 ;; arm64) key=arm64 ;; *) echo "unsupported platform $p (linux/amd64 or linux/arm64)" >&2; exit 2 ;; esac
  for c in og-init runtime-agent; do
    [ -x "runtime/.build/linux-$arch/$c" ] || { echo "missing runtime/.build/linux-$arch/$c (run through make runtime-image-multiarch)" >&2; exit 1; }
  done
  found=$(find runtime/.build/t3-archive -maxdepth 1 -name "t3-*-linux-$key.tar.gz" 2>/dev/null | sort)
  echo "$found" | grep -q -- "og-$rev-linux-$key.tar.gz" || { echo "missing the linux-$key T3 archive for t3code $rev (make t3-fetch)" >&2; exit 1; }
  stale=$(echo "$found" | grep -v -- "og-$rev-linux-$key.tar.gz" || true)
  [ -z "$stale" ] || { echo "runtime/.build/t3-archive has archives of other t3code commits; remove them first:" >&2; echo "$stale" >&2; exit 1; }
done

# 默认的 docker 驱动（OrbStack、未启用 containerd 镜像存储的 Docker）不能构建多架构 index，需要 docker-container 驱动的 builder。
builder_args=()
[ -z "$BUILDER" ] || builder_args=(--builder "$BUILDER")
driver=$(docker buildx inspect ${builder_args[@]+"${builder_args[@]}"} 2>/dev/null | awk '$1 == "Driver:" { print $2; exit }')
if [ "$driver" = docker ]; then
  cat >&2 <<'EOF'
the selected buildx builder uses the "docker" driver, which cannot build a multi-platform index. Create one, e.g.:
  docker buildx create --name og-multiarch --driver docker-container [--driver-opt env.https_proxy=http://proxy.orb.internal:8305]
and pass RUNTIME_BUILDER=og-multiarch (remove it afterwards with docker buildx rm og-multiarch).
EOF
  exit 1
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# 阿里云容器镜像服务不接受 OCI attestation manifest：关闭 provenance / SBOM，index 中只有两个镜像 manifest。
cmd=(docker buildx build ${builder_args[@]+"${builder_args[@]}"} --platform "$PLATFORMS" --provenance=false --sbom=false
  --metadata-file "$work/metadata.json" -f runtime/Dockerfile -t "$IMAGE")
# shellcheck disable=SC2206 # RUNTIME_BUILD_ARGS 是多个参数
[ -z "${RUNTIME_BUILD_ARGS:-}" ] || cmd+=(${RUNTIME_BUILD_ARGS})
if [ "$PUSH" = 1 ]; then cmd+=(--push); else cmd+=(--output type=cacheonly); fi
cmd+=(runtime)

if [ "$DRY_RUN" = 1 ]; then
  echo "builder driver: ${driver:-unknown}; t3code: $rev"
  printf '%q ' "${cmd[@]}"; echo
  exit 0
fi
"${cmd[@]}"
if [ "$PUSH" = 1 ]; then
  digest=$(sed -n 's/.*"containerimage.digest": *"\(sha256:[0-9a-f]*\)".*/\1/p' "$work/metadata.json" | head -n 1)
  [ -n "$digest" ] || { echo "push finished but the index digest is missing from the build metadata" >&2; exit 1; }
  echo "${IMAGE%:*}@$digest"
else
  echo "built $PLATFORMS without pushing (add PUSH=1 to publish the index)"
fi
