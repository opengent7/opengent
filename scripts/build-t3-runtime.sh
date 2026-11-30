#!/usr/bin/env bash
# 从 t3code 子模块（已提交的源码）构建 Linux CLI 归档，输出到 runtime/.build/（M3 R-B）。Runtime 镜像从这里安装 t3。
# 用法：scripts/build-t3-runtime.sh [linux/amd64|linux/arm64]，默认本机 Docker 的架构。
# Web 构建需要代理下载许可证数据时设置 T3_BUILD_PROXY（构建容器可访问的地址，例如 OrbStack / Docker Desktop 中的 http://host.docker.internal:6152）。
# 版本号：基线版本取 t3code/apps/server/package.json 的 version（D-101，与 ops-release.md 一致；不按标签推断，上游另有 mobile-*-build/…
# 与 nightly 标签）。子模块 HEAD 正好是 v<基线版本> 标签时就是基线版本，否则为"<基线版本>-og-<短提交号>"（semver 预发布段）。
set -euo pipefail
cd "$(dirname "$0")/.."
platform=${1:-linux/$(docker version -f '{{.Server.Arch}}')}
sha=$(git -C t3code rev-parse HEAD)
rev=${sha:0:10}
base=$(git -C t3code show "$sha:apps/server/package.json" | sed -n 's/^  "version": "\(.*\)",$/\1/p' | head -n 1)
[ -n "$base" ] || { echo "cannot read the version from t3code/apps/server/package.json at $rev" >&2; exit 1; }
if git -C t3code tag --points-at "$sha" | grep -qxF "v$base"; then
  version=$base
else
  case "$base" in *-*) version="$base.og-$rev" ;; *) version="$base-og-$rev" ;; esac
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
git -C t3code archive --format=tar "$sha" -- . ':!.repos' | tar -x -C "$work"
cp runtime/t3/build.Dockerfile "$work/.opengent-build.Dockerfile"
mkdir -p runtime/.build
echo "==> building t3 $version ($platform) from t3code $rev"
docker build --platform "$platform" -f "$work/.opengent-build.Dockerfile" \
  --build-arg T3_VERSION="$version" ${NPM_CONFIG_REGISTRY:+--build-arg NPM_CONFIG_REGISTRY="$NPM_CONFIG_REGISTRY"} \
  ${T3_BUILD_PROXY:+--build-arg T3_BUILD_PROXY="$T3_BUILD_PROXY"} \
  --output "type=local,dest=runtime/.build/t3-archive" "$work"
ls -la runtime/.build/t3-archive
