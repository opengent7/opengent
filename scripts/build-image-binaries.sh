#!/usr/bin/env bash
# 交叉编译平台 Go 二进制到 .build/images/（供 Dockerfile GO_BINARIES=go-prebuilt 复用宿主机/CI 构建缓存）。
# 用法：
#   scripts/build-image-binaries.sh [--targets "server gateway"] [架构...]
#   也可通过环境变量 IMAGE_TARGETS 指定待编译组件（空格或逗号分隔）；默认全部 6 个组件、双架构 amd64 arm64。
#   仅当目标包含 gateway / gateway-plugins 时生成 .build/images/install/ 双架构 Node 安装二进制。
set -euo pipefail
cd "$(dirname "$0")/.."

targets_raw=${IMAGE_TARGETS:-}
archs=()
while [ $# -gt 0 ]; do
  case "$1" in
    --targets) targets_raw=$2; shift 2 ;;
    -h|--help) sed -n '2,6p' "$0"; exit 0 ;;
    --) shift; archs+=("$@"); break ;;
    -*) echo "build-image-binaries: unknown option: $1" >&2; exit 2 ;;
    *) archs+=("$1"); shift ;;
  esac
done

[ ${#archs[@]} -gt 0 ] || archs=(amd64 arm64)

cmds=()
need_install=0
add_cmd() {
  local name=$1 existing
  for existing in "${cmds[@]+"${cmds[@]}"}"; do
    [ "$existing" = "$name" ] && return 0
  done
  cmds+=("$name")
}

if [ -z "$targets_raw" ] || [ "$targets_raw" = "all" ]; then
  cmds=(server gateway node egress operator relay)
  need_install=1
else
  # 支持逗号或空格分隔
  normalized=${targets_raw//,/ }
  for t in $normalized; do
    case "$t" in
      server|node|egress|operator|relay)
        add_cmd "$t"
        ;;
      gateway|gateway-plugins)
        add_cmd gateway
        need_install=1
        ;;
      *)
        echo "build-image-binaries: unknown target '$t' (expected server, gateway, gateway-plugins, node, egress, operator, relay)" >&2
        exit 2
        ;;
    esac
  done
fi

if [ ${#cmds[@]} -eq 0 ]; then
  echo "build-image-binaries: no targets selected; nothing to build"
  exit 0
fi

version=${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}
commit=${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo none)}
ldflags="-s -w -X github.com/opengent7/opengent/server/internal/version.Version=${version} -X github.com/opengent7/opengent/server/internal/version.Commit=${commit}"
out=$PWD/.build/images
rm -rf "$out"

build() { # 架构 输出目录 组件...（一次 go build 并行链接多个组件）
  local arch=$1 dir=$2
  shift 2
  mkdir -p "$dir"
  (cd server && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags "$ldflags" -o "$dir/" "${@/#/./cmd/}")
}

for arch in "${archs[@]}"; do
  build "$arch" "$out/linux-$arch" "${cmds[@]}"
done

if [ "$need_install" -eq 1 ]; then
  mkdir -p "$out/install"
  for arch in amd64 arm64; do
    if [ -f "$out/linux-$arch/node" ]; then
      cp "$out/linux-$arch/node" "$out/install/opengent-node-linux-$arch"
    else
      build "$arch" "$out/node-$arch" node
      mv "$out/node-$arch/node" "$out/install/opengent-node-linux-$arch"
    fi
    (cd "$out/install" && sha256sum "opengent-node-linux-$arch" > "opengent-node-linux-$arch.sha256")
  done
  rm -rf "$out"/node-*
fi

echo "binaries in $out (targets: ${cmds[*]}; archs: ${archs[*]}; version $version)"
