#!/usr/bin/env bash
# 按主仓库记录的 t3code gitlink 拉取制品镜像（无需检出子模块），校验后原子更新 runtime/.build/t3-archive。
# 可用 T3_REV 指定 10 位提交前缀；CI 需先登录目标镜像仓库。
set -euo pipefail
script_path="$(cd "$(dirname "$0")" && pwd)/$(basename "$0")"
cd "$(dirname "$0")/.."
# shellcheck source=scripts/t3-version.sh
. scripts/t3-version.sh
exec_t3_archive_writer /usr/bin/env bash "$script_path" "$@"

repo=${T3_ARTIFACT_REPO:-registry.cn-hangzhou.aliyuncs.com/opengent/t3code}
rev=${T3_REV:-$(git ls-tree HEAD t3code | awk '{print substr($3, 1, 10)}')}
[ -n "$rev" ] || { echo "t3code is not a submodule at HEAD" >&2; exit 1; }

expected_digest=""
if [ -n "${T3_DIGEST:-}" ]; then
  raw_expected_digest=${T3_DIGEST#sha256:}
  if [[ "$raw_expected_digest" =~ ^[0-9a-f]{64}$ ]]; then
    expected_digest=$raw_expected_digest
  else
    echo "invalid T3_DIGEST: '$T3_DIGEST' (expected 64 lowercase hex chars or sha256:<64 hex>)" >&2
    exit 1
  fi
fi

stage=${_T3_STAGE_DIR:?_T3_STAGE_DIR must be provided by exec_t3_archive_writer}

# 本地已有同提交、同配方（以及指定时的精确摘要）且校验通过的归档时直接复用，避免重复拉取 ~200 MB 制品镜像（设置 T3_FORCE_FETCH=1 强制重拉）。
existing_dir="runtime/.build/t3-archive"
existing_rev=$(cat "$existing_dir/.t3code-rev" 2>/dev/null || true)
existing_ver=$(cat "$existing_dir/.t3code-version" 2>/dev/null || true)
existing_recipe=$(cat "$existing_dir/.t3code-recipe-sha" 2>/dev/null || true)
existing_digest=$(cat "$existing_dir/.t3code-digest" 2>/dev/null || true)
recipe_sha=$(t3_recipe_sha)
if [ "${T3_FORCE_FETCH:-}" != "1" ] && [ "$existing_rev" = "$rev" ] && [ -n "$existing_ver" ] \
  && { [ -z "$recipe_sha" ] || [ "$existing_recipe" = "$recipe_sha" ]; } \
  && { [ -z "$expected_digest" ] || [ "$existing_digest" = "$expected_digest" ]; } \
  && [ -d "$existing_dir" ]; then
  if [ -f "$existing_dir/t3-${existing_ver}-linux-x64.tar.gz" ] \
    && [ -f "$existing_dir/t3-${existing_ver}-linux-arm64.tar.gz" ] \
    && [ -f "$existing_dir/t3-web-opengent-${existing_ver}.tar.gz" ] \
    && verify_t3_archive_version "$existing_ver" "$rev" 1 \
    && verify_t3_archive_contents "$existing_dir" "$existing_ver" "$rev" >/dev/null 2>&1; then
    echo "==> reusing verified local t3 $existing_ver archives for t3code $rev (set T3_FORCE_FETCH=1 to re-fetch)"
    for existing in "$existing_dir/t3-${existing_ver}-linux-x64.tar.gz" \
                    "$existing_dir/t3-${existing_ver}-linux-arm64.tar.gz" \
                    "$existing_dir/t3-web-opengent-${existing_ver}.tar.gz"; do
      ln -f "$existing" "$stage/$(basename "$existing")" 2>/dev/null || cp -p "$existing" "$stage/$(basename "$existing")"
    done
    printf '%s\n' "$rev" > "$stage/.t3code-rev"
    printf '%s\n' "$existing_ver" > "$stage/.t3code-version"
    [ -n "$recipe_sha" ] && printf '%s\n' "$recipe_sha" > "$stage/.t3code-recipe-sha"
    [ -n "$existing_digest" ] && printf '%s\n' "$existing_digest" > "$stage/.t3code-digest"
    commit_t3_archive_stage "$stage"
    exit 0
  fi
fi

pull_ref="$repo:$rev"
if [ -n "$expected_digest" ]; then
  pull_ref="$repo@sha256:$expected_digest"
fi

docker pull -q "$pull_ref" >/dev/null

# 一次读取不可变镜像 ID、摘要、提交标签与配方标签（JSON 解析防标签值含分隔符歧义），按 ID 创建容器消除可变标签竞态。
inspect_json=$(docker image inspect -f '{{json .}}' "$pull_ref")
meta_out=$(INSPECT_JSON="$inspect_json" python3 - "$rev" "$recipe_sha" "${T3_REQUIRE_RECIPE_MATCH:-0}" "$pull_ref" "$expected_digest" "$repo" <<'PY'
import json, os, re, sys
rev, recipe_sha, require_match, img_ref, expected_digest, repo = (
    sys.argv[1], sys.argv[2], sys.argv[3] == "1", sys.argv[4], sys.argv[5], sys.argv[6]
)
data = json.loads(os.environ.get("INSPECT_JSON") or "{}")
if isinstance(data, list):
    data = data[0] if data else {}
labels = (data.get("Config") or {}).get("Labels") or {}
raw_image_id = str(data.get("Id") or "")
raw_commit = str(labels.get("org.opengent.t3code.commit") or "")
raw_recipe = str(labels.get("org.opengent.t3code.recipe") or "")
if any(ch in val for val in (raw_image_id, raw_commit, raw_recipe) for ch in ("\n", "\r")):
    sys.stderr.write(f"artifact {img_ref} contains invalid multiline metadata\n")
    sys.exit(1)
image_id = raw_image_id.strip()
if not image_id:
    sys.stderr.write(f"failed to resolve image ID for {img_ref}\n")
    sys.exit(1)
repo_digests = [str(d).strip() for d in (data.get("RepoDigests") or []) if isinstance(d, str) and d.strip()]
resolved_digest = expected_digest
if expected_digest:
    want_suffix = f"@sha256:{expected_digest}"
    if repo_digests and not any(d.endswith(want_suffix) for d in repo_digests):
        sys.stderr.write(f"artifact {img_ref} ({image_id}) RepoDigests {repo_digests} do not match expected sha256:{expected_digest}\n")
        sys.exit(1)
else:
    for d in repo_digests:
        m = re.search(r"@sha256:([0-9a-f]{64})$", d)
        if m and (d.startswith(f"{repo}@") or not resolved_digest):
            resolved_digest = m.group(1)
            if d.startswith(f"{repo}@"):
                break
commit_label = raw_commit.strip()
recipe_label = raw_recipe.strip()
if commit_label and commit_label[:10] != rev:
    sys.stderr.write(f"artifact {img_ref} ({image_id}) records commit {commit_label}, expected prefix {rev}\n")
    sys.exit(1)
if recipe_sha:
    if recipe_label and recipe_label != recipe_sha:
        sys.stderr.write(f"artifact {img_ref} ({image_id}) records recipe {recipe_label}, expected {recipe_sha} (run make t3-runtime && T3_PUBLISH_OVERWRITE=1 make t3-publish)\n")
        sys.exit(1)
    if require_match and recipe_label != recipe_sha:
        sys.stderr.write(f"artifact {img_ref} ({image_id}) is missing matching org.opengent.t3code.recipe={recipe_sha} after build.Dockerfile change (run make t3-runtime && T3_PUBLISH_OVERWRITE=1 make t3-publish)\n")
        sys.exit(1)
sys.stdout.write(f"{image_id}\n{commit_label}\n{recipe_label}\n{resolved_digest}\n")
PY
)
{
  IFS= read -r image_id || true
  IFS= read -r commit_label || true
  IFS= read -r recipe_label || true
  IFS= read -r resolved_digest || true
} <<< "$meta_out"

id=""
cleanup() {
  [ -z "$id" ] || docker rm "$id" >/dev/null 2>&1 || true
}
trap cleanup EXIT

id=$(docker create "$image_id" /none)
docker cp "$id:/t3-archive/." "$stage/"
# 清除镜像内嵌元数据文件，防止镜像借内嵌元数据伪造严格校验或摘要缓存。
rm -f "$stage/.t3code-rev" "$stage/.t3code-version" "$stage/.t3code-recipe-sha" "$stage/.t3code-digest"

shopt -s nullglob
x64_list=("$stage"/t3-*-linux-x64.tar.gz)
arm64_list=("$stage"/t3-*-linux-arm64.tar.gz)
web_list=("$stage"/t3-web-opengent-*.tar.gz)
[ "${#x64_list[@]}" -eq 1 ] || { echo "expected 1 linux-x64 archive in $pull_ref, got ${#x64_list[@]}" >&2; exit 1; }
[ "${#arm64_list[@]}" -eq 1 ] || { echo "expected 1 linux-arm64 archive in $pull_ref, got ${#arm64_list[@]}" >&2; exit 1; }
[ "${#web_list[@]}" -eq 1 ] || { echo "expected 1 user web archive in $pull_ref, got ${#web_list[@]}" >&2; exit 1; }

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

# 带 og-<rev> 后缀时末尾修订号须匹配；纯发布版本须由镜像 commit 标签证明。
commit_proven=0
[ -n "$commit_label" ] && commit_proven=1
if ! verify_t3_archive_version "$ver" "$rev" "$commit_proven"; then
  echo "archive version $ver in $pull_ref does not match expected commit $rev (commit label: ${commit_label:-<none>})" >&2
  exit 1
fi

verify_t3_archive_contents "$stage" "$ver" "$rev"

printf '%s\n' "$rev" > "$stage/.t3code-rev"
printf '%s\n' "$ver" > "$stage/.t3code-version"
# 仅在拉取镜像真实携带 org.opengent.t3code.recipe 标签时落盘，严禁把无标签旧制品伪装为当前配方。
if [ -n "$recipe_label" ]; then
  printf '%s\n' "$recipe_label" > "$stage/.t3code-recipe-sha"
fi
if [ -n "$resolved_digest" ]; then
  printf '%s\n' "$resolved_digest" > "$stage/.t3code-digest"
fi
commit_t3_archive_stage "$stage"
