#!/usr/bin/env bash
# 在本机交叉编译平台镜像中的 Go 可执行文件，供 deploy/docker/Dockerfile 以 --build-arg GO_BINARIES=go-prebuilt 打包：
#   .build/images/linux-<架构>/{server,gateway,node,egress,operator,relay}
#   .build/images/install/opengent-node-linux-{amd64,arm64}[.sha256]（Gateway 提供的 Node Agent 下载物，总是两种架构）
# 用法：scripts/build-image-binaries.sh [架构...]（默认 amd64 arm64）；VERSION / COMMIT 与 Makefile 相同。
# 编译参数与 Dockerfile 的 go-build 阶段一致；CI 用它复用 runner 上持久的 Go 构建缓存。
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
