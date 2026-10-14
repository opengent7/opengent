#!/usr/bin/env bash
# 从 t3code 子模块（已提交的源码）构建 Linux CLI 归档，输出到 runtime/.build/（M3 R-B）。Runtime 镜像从这里安装 t3。
# 用法：scripts/build-t3-runtime.sh [linux/amd64|linux/arm64]，默认本机 Docker 的架构。
# Web 构建需要代理下载许可证数据时设置 T3_BUILD_PROXY（构建容器可访问的地址，例如 OrbStack / Docker Desktop 中的 http://host.docker.internal:6152）。
# 版本号：子模块 HEAD 正好是上游标签时取该标签（去掉 v 前缀）；否则为"最近的上游标签.og-<短提交号>"（semver 预发布段）。
set -euo pipefail
cd "$(dirname "$0")/.."
platform=${1:-linux/$(docker version -f '{{.Server.Arch}}')}
rev=$(git -C t3code rev-parse --short=10 HEAD)
version=$(git -C t3code describe --tags --exact-match HEAD 2>/dev/null | sed 's/^v//' || true)
if [ -z "$version" ]; then
  base=$(git -C t3code describe --tags --abbrev=0 HEAD 2>/dev/null | sed 's/^v//' || true)
  base=${base:-0.0.0}
  case "$base" in *-*) version="$base.og-$rev" ;; *) version="$base-og-$rev" ;; esac
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
git -C t3code archive --format=tar HEAD -- . ':!.repos' | tar -x -C "$work"
cp runtime/t3/build.Dockerfile "$work/.opengent-build.Dockerfile"
mkdir -p runtime/.build
echo "==> building t3 $version ($platform) from t3code $rev"
docker build --platform "$platform" -f "$work/.opengent-build.Dockerfile" \
  --build-arg T3_VERSION="$version" ${NPM_CONFIG_REGISTRY:+--build-arg NPM_CONFIG_REGISTRY="$NPM_CONFIG_REGISTRY"} \
  ${T3_BUILD_PROXY:+--build-arg T3_BUILD_PROXY="$T3_BUILD_PROXY"} \
  --output "type=local,dest=runtime/.build/t3-archive" "$work"
ls -la runtime/.build/t3-archive
