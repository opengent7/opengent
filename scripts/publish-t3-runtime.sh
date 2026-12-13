#!/usr/bin/env bash
# 将当前 t3code 提交的双架构 CLI 与用户 Web 归档打包为 scratch 制品镜像并推送（<repo>:<10位提交号>）。
# 需先通过 make t3-runtime 构建归档并登录镜像仓库。
set -euo pipefail
cd "$(dirname "$0")/.."
# shellcheck source=scripts/t3-version.sh
. scripts/t3-version.sh
repo=${T3_ARTIFACT_REPO:-registry.cn-hangzhou.aliyuncs.com/opengent/t3code}

if [ "${T3_PUBLISH_FORCE:-}" = "1" ]; then
  echo "WARNING: T3_PUBLISH_FORCE=1 set — bypassing t3code push and SDK sync preflight checks!" >&2
elif [ "${T3_PUBLISH_SKIP_SDK_CHECK:-}" = "1" ]; then
  echo "NOTE: T3_PUBLISH_SKIP_SDK_CHECK=1 set — skipping pnpm SDK build comparison while enforcing pushed HEAD check." >&2
  ./scripts/t3code-preflight.sh --require-pushed
else
  ./scripts/t3code-preflight.sh --require-pushed --require-sdk-sync
fi
resolve_t3_version HEAD

mkdir -p runtime/.build
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/t3-archive"

# 共享锁内校验并复制到私有目录，防止发布期间并发替换。
python3 - "$t3_rev" "$t3_version" "$work/t3-archive" <<'PY'
import fcntl, os, shutil, sys

t3_rev, t3_version, dst_dir = sys.argv[1], sys.argv[2], sys.argv[3]
with open("runtime/.build/.t3-archive.lock", "a") as lock_file:
    if os.environ.get("_T3_ARCHIVE_LOCKED") != "ex":
        fcntl.flock(lock_file.fileno(), fcntl.LOCK_SH)
    rev_path = "runtime/.build/t3-archive/.t3code-rev"
    if os.path.isfile(rev_path):
        recorded_rev = open(rev_path, encoding="utf-8").read().strip()
        if recorded_rev and recorded_rev != t3_rev:
            sys.stderr.write(f"runtime/.build/t3-archive belongs to t3code {recorded_rev}, expected {t3_rev}\n")
            sys.exit(1)
    ver_path = "runtime/.build/t3-archive/.t3code-version"
    if os.path.isfile(ver_path):
        recorded_ver = open(ver_path, encoding="utf-8").read().strip()
        if recorded_ver and recorded_ver != t3_version:
            sys.stderr.write(f"runtime/.build/t3-archive version is {recorded_ver}, expected {t3_version}\n")
            sys.exit(1)
    required = [
        (f"runtime/.build/t3-archive/t3-{t3_version}-linux-x64.tar.gz", "linux-x64 archive"),
        (f"runtime/.build/t3-archive/t3-{t3_version}-linux-arm64.tar.gz", "linux-arm64 archive"),
        (f"runtime/.build/t3-archive/t3-web-opengent-{t3_version}.tar.gz", "the user web bundle"),
    ]
    for src, label in required:
        if not os.path.isfile(src):
            sys.stderr.write(f"missing {label} {src} for t3code {t3_rev} (make t3-runtime)\n")
            sys.exit(1)
        shutil.copy2(src, os.path.join(dst_dir, os.path.basename(src)))
PY

verify_t3_archive_contents "$work/t3-archive" "$t3_version" "$t3_rev"
recipe_sha=$(t3_recipe_sha)
if [ -n "$recipe_sha" ] && [ -f runtime/.build/t3-archive/.t3code-recipe-sha ]; then
  recorded_recipe=$(cat runtime/.build/t3-archive/.t3code-recipe-sha 2>/dev/null || true)
  if [ -n "$recorded_recipe" ] && [ "$recorded_recipe" != "$recipe_sha" ]; then
    echo "runtime/.build/t3-archive belongs to recipe $recorded_recipe, expected $recipe_sha (run make t3-runtime)" >&2
    exit 1
  fi
fi

if [ "${T3_PUBLISH_FORCE:-}" != "1" ] && [ "${T3_PUBLISH_OVERWRITE:-}" != "1" ]; then
  if remote_recipe=$(t3_remote_artifact_recipe "$repo:$t3_rev"); then
    if [ -z "$recipe_sha" ] || [ "$remote_recipe" = "$recipe_sha" ]; then
      echo "already published $repo:$t3_rev (set T3_PUBLISH_OVERWRITE=1 to push again)"
      exit 0
    fi
    echo "==> remote $repo:$t3_rev recipe (${remote_recipe:-<unlabelled>}) differs from current $recipe_sha; republishing"
  fi
fi

printf '%s\n' "$t3_rev" > "$work/t3-archive/.t3code-rev"
printf '%s\n' "$t3_version" > "$work/t3-archive/.t3code-version"
printf '%s\n' "$recipe_sha" > "$work/t3-archive/.t3code-recipe-sha"
# 拆分为用户 Web、arm64 CLI、x64 CLI 三层：Docker push 三路并发上传（提速约 2.5–3 倍），且 Gateway 构建按需只拉 Web 层。
cat > "$work/Dockerfile" <<'EOF'
FROM scratch
COPY t3-archive/.t3code-rev t3-archive/.t3code-version t3-archive/.t3code-recipe-sha t3-archive/t3-web-opengent-*.tar.gz /t3-archive/
COPY t3-archive/t3-*-linux-arm64.tar.gz /t3-archive/
COPY t3-archive/t3-*-linux-x64.tar.gz /t3-archive/
EOF
# 阿里云仓库不接受 OCI attestation manifest，关闭 provenance/SBOM。
docker build -q --provenance=false --sbom=false \
  --label "org.opengent.t3code.commit=$t3_sha" \
  --label "org.opengent.t3code.recipe=$recipe_sha" \
  -t "$repo:$t3_rev" "$work" >/dev/null
docker push -q "$repo:$t3_rev"
echo "published $repo:$t3_rev"
