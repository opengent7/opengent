#!/usr/bin/env bash
# 拉取主仓库记录的 t3code 子模块提交对应的制品镜像，校验不可变镜像 ID、来源标签与三份归档完整性后原子交换 runtime/.build/t3-archive（M3 R-B）。
# 只读取 gitlink（git ls-tree），不需要检出私有子模块；T3_REV 可指定其他提交（前 10 位）；CI 中先 docker login registry.cn-hangzhou.aliyuncs.com。
set -euo pipefail
script_path="$(cd "$(dirname "$0")" && pwd)/$(basename "$0")"
cd "$(dirname "$0")/.."
# shellcheck source=scripts/t3-version.sh
. scripts/t3-version.sh
exec_t3_archive_writer /usr/bin/env bash "$script_path" "$@"

repo=${T3_ARTIFACT_REPO:-registry.cn-hangzhou.aliyuncs.com/opengent/t3code}
rev=${T3_REV:-$(git ls-tree HEAD t3code | awk '{print substr($3, 1, 10)}')}
[ -n "$rev" ] || { echo "t3code is not a submodule at HEAD" >&2; exit 1; }
docker pull -q "$repo:$rev" >/dev/null

# 一次读取不可变镜像 ID 与提交标签，后续按同一镜像 ID 创建容器，消除可变标签在校验与复制之间漂移的竞态。
meta=$(docker image inspect -f '{{.Id}}|{{if .Config.Labels}}{{index .Config.Labels "org.opengent.t3code.commit"}}{{end}}' "$repo:$rev")
image_id=${meta%%|*}
commit_label=${meta#*|}
[ -n "$image_id" ] || { echo "failed to resolve image ID for $repo:$rev" >&2; exit 1; }
if [ -n "$commit_label" ] && [ "${commit_label:0:10}" != "$rev" ]; then
  echo "artifact $repo:$rev ($image_id) records commit $commit_label, expected prefix $rev" >&2
  exit 1
fi

stage=${_T3_STAGE_DIR:?_T3_STAGE_DIR must be provided by exec_t3_archive_writer}
id=""
cleanup() {
  [ -z "$id" ] || docker rm "$id" >/dev/null 2>&1 || true
}
trap cleanup EXIT

id=$(docker create "$image_id" /none)
docker cp "$id:/t3-archive/." "$stage/"

shopt -s nullglob
x64_list=("$stage"/t3-*-linux-x64.tar.gz)
arm64_list=("$stage"/t3-*-linux-arm64.tar.gz)
web_list=("$stage"/t3-web-opengent-*.tar.gz)
[ "${#x64_list[@]}" -eq 1 ] || { echo "expected 1 linux-x64 archive in $repo:$rev, got ${#x64_list[@]}" >&2; exit 1; }
[ "${#arm64_list[@]}" -eq 1 ] || { echo "expected 1 linux-arm64 archive in $repo:$rev, got ${#arm64_list[@]}" >&2; exit 1; }
[ "${#web_list[@]}" -eq 1 ] || { echo "expected 1 user web archive in $repo:$rev, got ${#web_list[@]}" >&2; exit 1; }

x64_base=$(basename "${x64_list[0]}")
ver=${x64_base#t3-}
ver=${ver%-linux-x64.tar.gz}
[ "$(basename "${arm64_list[0]}")" = "t3-${ver}-linux-arm64.tar.gz" ] || {
  echo "mismatched archive versions: $x64_base vs $(basename "${arm64_list[0]}")" >&2
  exit 1
}
[ "$(basename "${web_list[0]}")" = "t3-web-opengent-${ver}.tar.gz" ] || {
  echo "mismatched web archive version: expected t3-web-opengent-${ver}.tar.gz, got $(basename "${web_list[0]}")" >&2
  exit 1
}

# 归档版本带 -og-<rev> 或 .og-<rev> 时，无论镜像是否带提交标签，末尾修订号都必须精确等于 $rev；
# 精确发布标签产生的纯版本号（不含 og- 后缀）则必须由镜像的 org.opengent.t3code.commit 标签证明属于 $rev。
commit_proven=0
[ -n "$commit_label" ] && commit_proven=1
if ! verify_t3_archive_version "$ver" "$rev" "$commit_proven"; then
  echo "archive version $ver in $repo:$rev does not match expected commit $rev (commit label: ${commit_label:-<none>})" >&2
  exit 1
fi

verify_t3_archive_contents "$stage" "$ver" "$rev"

printf '%s\n' "$rev" > "$stage/.t3code-rev"
printf '%s\n' "$ver" > "$stage/.t3code-version"
commit_t3_archive_stage "$stage"
