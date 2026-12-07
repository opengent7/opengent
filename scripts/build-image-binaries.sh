#!/usr/bin/env bash
# 交叉编译平台 Go 二进制到 .build/images/（供 Dockerfile GO_BINARIES=go-prebuilt 复用宿主机/CI 构建缓存）。
# 用法：scripts/build-image-binaries.sh [架构...]（默认 amd64 arm64；Gateway 安装物始终编译双架构）。
set -euo pipefail
cd "$(dirname "$0")/.."
archs=("$@")
[ ${#archs[@]} -gt 0 ] || archs=(amd64 arm64)
version=${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}
commit=${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo none)}
ldflags="-s -w -X github.com/opengent7/opengent/server/internal/version.Version=${version} -X github.com/opengent7/opengent/server/internal/version.Commit=${commit}"
out=$PWD/.build/images
rm -rf "$out"
cmds=(server gateway node egress operator relay)
build() { # 架构 输出目录 组件...（一次 go build 并行链接多个组件）
  local arch=$1 dir=$2
  shift 2
  (cd server && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags "$ldflags" -o "$dir/" "${@/#/./cmd/}")
}
for arch in "${archs[@]}"; do build "$arch" "$out/linux-$arch" "${cmds[@]}"; done
mkdir -p "$out/install"
for arch in amd64 arm64; do
  [ -f "$out/linux-$arch/node" ] || build "$arch" "$out/node-$arch" node
  cp "$out/linux-$arch/node" "$out/install/opengent-node-linux-$arch" 2>/dev/null || mv "$out/node-$arch/node" "$out/install/opengent-node-linux-$arch"
  (cd "$out/install" && sha256sum "opengent-node-linux-$arch" > "opengent-node-linux-$arch.sha256")
done
rm -rf "$out"/node-*
echo "binaries in $out (version $version)"
