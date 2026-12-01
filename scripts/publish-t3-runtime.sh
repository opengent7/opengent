#!/usr/bin/env bash
# 把 t3code 子模块当前提交构建出的 Linux CLI 归档发布为制品镜像（M3 R-B）：
#   registry.cn-hangzhou.aliyuncs.com/opengent/t3code:<子模块提交前 10 位>
# 镜像是只含文件的 scratch 镜像（/t3-archive/*.tar.gz：两种架构的 CLI 归档与用户 Web），CI 不需要私有源码仓库的访问权限，按主仓库记录的
# 子模块提交拉取（scripts/fetch-t3-runtime.sh）。先用 make t3-runtime 在两种架构上构建归档，并已 docker login。
set -euo pipefail
cd "$(dirname "$0")/.."
repo=${T3_ARTIFACT_REPO:-registry.cn-hangzhou.aliyuncs.com/opengent/t3code}
rev=$(git -C t3code rev-parse --short=10 HEAD)
archives=$(find runtime/.build/t3-archive -maxdepth 1 -name "t3-*og-$rev-linux-*.tar.gz" | sort)
for arch in x64 arm64; do
  echo "$archives" | grep -q -- "-linux-$arch.tar.gz" || { echo "missing linux-$arch archive for t3code $rev (make t3-runtime T3_PLATFORM=linux/...)" >&2; exit 1; }
done
# 用户 Web（OPENGENT_REMOTE=1 构建，M3 P2），与架构无关。
web=$(find runtime/.build/t3-archive -maxdepth 1 -name "t3-web-opengent-*og-$rev.tar.gz" | sort | tail -n 1)
[ -n "$web" ] || { echo "missing the user web bundle for t3code $rev (rebuild with make t3-runtime)" >&2; exit 1; }
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/t3-archive"
cp $archives "$web" "$work/t3-archive/"
printf 'FROM scratch\nCOPY t3-archive/ /t3-archive/\n' > "$work/Dockerfile"
# 阿里云镜像仓库不接受 BuildKit 默认附带的证明清单（application/vnd.oci.empty.v1+json），关闭 provenance 与 SBOM。
docker build -q --provenance=false --sbom=false --label "org.opengent.t3code.commit=$(git -C t3code rev-parse HEAD)" -t "$repo:$rev" "$work" >/dev/null
docker push -q "$repo:$rev"
echo "published $repo:$rev"
