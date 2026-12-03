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
# shellcheck source=scripts/t3-version.sh
. scripts/t3-version.sh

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
expected_version=""
base_version=""
if git -C t3code rev-parse --verify "${rev}^{commit}" >/dev/null 2>&1; then
  resolve_t3_version "$rev"
  expected_version=$t3_version
  base_version=$(git -C t3code show "${t3_sha}:apps/server/package.json" | sed -n 's/^  "version": "\([^"]*\)",\{0,1\}$/\1/p' | head -n 1)
fi

mkdir -p runtime/.build
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
context_dir="$work/context"

# 在共享锁内一次性完成修订校验与不可变构建上下文组装（$work/context）：
# 任何并发 fetch / build 排他替换都无法在校验与复制之间介入；后续 buildx 只读取私有 $work/context，即使共享目录在构建期间被原子交换也不受影响。
python3 - "$rev" "$expected_version" "$base_version" "$PLATFORMS" "$context_dir" <<'PY'
import fcntl, glob, os, re, shutil, sys

rev, expected_version, base_version, platforms_csv, context_dir = (
    sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4], sys.argv[5]
)
if not re.fullmatch(r"[0-9a-f]{10}", rev):
    sys.stderr.write(f"invalid t3code short revision {rev!r}: expected 10 lowercase hex chars\n")
    sys.exit(1)

# 与 scripts/t3-version.sh 中 verify_t3_archive_version 保持相同校验规则（本脚本在共享锁内的单次 Python 进程中完成校验与复制）。
def archive_version_matches_rev(ver, target_rev, commit_proven):
    if not ver:
        return False
    for m in re.finditer(r"[-.]og-([0-9a-f]{10})(?=$|[^0-9a-zA-Z])", ver):
        if m.group(1) != target_rev:
            return False
    if re.search(r"[-.]og-[0-9a-f]{10}$", ver):
        return True
    return bool(commit_proven)
platforms = [p for p in platforms_csv.split(",") if p]
if not platforms:
    sys.stderr.write("at least one platform is required\n")
    sys.exit(2)

arch_keys = []
for p in platforms:
    arch = p[len("linux/"):] if p.startswith("linux/") else ""
    if arch == "amd64":
        key = "x64"
    elif arch == "arm64":
        key = "arm64"
    else:
        sys.stderr.write(f"unsupported platform {p} (linux/amd64 or linux/arm64)\n")
        sys.exit(2)
    for binary in ("og-init", "runtime-agent"):
        bpath = f"runtime/.build/linux-{arch}/{binary}"
        if not (os.path.isfile(bpath) and os.access(bpath, os.X_OK)):
            sys.stderr.write(f"missing {bpath} (run through make runtime-image-multiarch)\n")
            sys.exit(1)
    arch_keys.append((arch, key))

def read_trimmed(path):
    try:
        with open(path, encoding="utf-8") as fh:
            return fh.read().strip()
    except FileNotFoundError:
        return ""

with open("runtime/.build/.t3-archive.lock", "a") as lock_file:
    if os.environ.get("_T3_ARCHIVE_LOCKED") != "ex":
        fcntl.flock(lock_file.fileno(), fcntl.LOCK_SH)

    archive_dir = "runtime/.build/t3-archive"
    if not os.path.isdir(archive_dir):
        sys.stderr.write(f"missing T3 archive directory {archive_dir} for t3code {rev} (make t3-fetch)\n")
        sys.exit(1)
    dir_stat_before = os.stat(archive_dir)
    recorded_rev = read_trimmed(os.path.join(archive_dir, ".t3code-rev"))
    recorded_ver = read_trimmed(os.path.join(archive_dir, ".t3code-version"))
    if recorded_rev and recorded_rev != rev:
        sys.stderr.write(f"{archive_dir} belongs to t3code {recorded_rev}, expected {rev} (make t3-fetch)\n")
        sys.exit(1)
    if recorded_ver and not archive_version_matches_rev(recorded_ver, rev, recorded_rev == rev):
        sys.stderr.write(f"{archive_dir} version {recorded_ver} does not match t3code {rev} (make t3-fetch)\n")
        sys.exit(1)
    if recorded_ver and base_version:
        dev_version = f"{base_version}.og-{rev}" if "-" in base_version else f"{base_version}-og-{rev}"
        if recorded_ver not in (base_version, dev_version):
            sys.stderr.write(
                f"{archive_dir} version {recorded_ver} does not match t3code {rev} package version {base_version} (make t3-fetch)\n"
            )
            sys.exit(1)

    selected_archives = []
    selected_versions = set()
    for _, key in arch_keys:
        prefix, suffix = "t3-", f"-linux-{key}.tar.gz"
        found = sorted(glob.glob(os.path.join(archive_dir, f"{prefix}*{suffix}")))
        def extract_ver(path):
            base = os.path.basename(path)
            return base[len(prefix):-len(suffix)] if base.startswith(prefix) and base.endswith(suffix) else ""

        if recorded_rev == rev and recorded_ver:
            target = os.path.join(archive_dir, f"t3-{recorded_ver}-linux-{key}.tar.gz")
            if not os.path.isfile(target):
                sys.stderr.write(f"missing the verified linux-{key} T3 archive {target} for t3code {rev} (make t3-fetch)\n")
                sys.exit(1)
            stale = [f for f in found if f != target]
        elif expected_version:
            if not archive_version_matches_rev(expected_version, rev, True):
                sys.stderr.write(f"resolved T3 version {expected_version} does not match t3code {rev}\n")
                sys.exit(1)
            target = os.path.join(archive_dir, f"t3-{expected_version}-linux-{key}.tar.gz")
            if not os.path.isfile(target):
                sys.stderr.write(f"missing the linux-{key} T3 archive {target} for t3code {rev} (make t3-fetch)\n")
                sys.exit(1)
            stale = [f for f in found if f != target]
        else:
            matches = [f for f in found if archive_version_matches_rev(extract_ver(f), rev, False)]
            if not matches:
                sys.stderr.write(f"missing the linux-{key} T3 archive for t3code {rev} (make t3-fetch)\n")
                sys.exit(1)
            target = matches[-1]
            stale = [f for f in found if f != target]
        if stale:
            sys.stderr.write("runtime/.build/t3-archive has archives of other t3code commits; remove them first:\n")
            sys.stderr.write("\n".join(stale) + "\n")
            sys.exit(1)
        selected_archives.append(target)
        selected_versions.add(extract_ver(target))
    if len(selected_versions) > 1:
        sys.stderr.write(f"mismatched T3 archive versions across platforms: {sorted(selected_versions)}\n")
        sys.exit(1)

    os.makedirs(context_dir, exist_ok=True)
    for entry in os.listdir("runtime"):
        if entry == ".build":
            continue
        src = os.path.join("runtime", entry)
        dst = os.path.join(context_dir, entry)
        if os.path.isdir(src) and not os.path.islink(src):
            shutil.copytree(src, dst, symlinks=True)
        else:
            shutil.copy2(src, dst, follow_symlinks=False)

    for arch, _ in arch_keys:
        dst_bin_dir = os.path.join(context_dir, ".build", f"linux-{arch}")
        os.makedirs(dst_bin_dir, exist_ok=True)
        for binary in ("og-init", "runtime-agent"):
            shutil.copy2(f"runtime/.build/linux-{arch}/{binary}", os.path.join(dst_bin_dir, binary))

    dst_archive_dir = os.path.join(context_dir, ".build", "t3-archive")
    os.makedirs(dst_archive_dir, exist_ok=True)
    for target in selected_archives:
        dst_file = os.path.join(dst_archive_dir, os.path.basename(target))
        shutil.copy2(target, dst_file)

    dir_stat_after = os.stat(archive_dir)
    after_rev = read_trimmed(os.path.join(archive_dir, ".t3code-rev"))
    if (dir_stat_after.st_dev, dir_stat_after.st_ino) != (dir_stat_before.st_dev, dir_stat_before.st_ino) or after_rev != recorded_rev:
        sys.stderr.write("runtime/.build/t3-archive changed concurrently while staging the build context; retry after T3 archive update finishes\n")
        sys.exit(1)
PY

shopt -s nullglob
for staged_cli in "$context_dir/.build/t3-archive"/t3-*-linux-*.tar.gz; do
  verify_t3_archive_file "$staged_cli" cli "$rev"
done
shopt -u nullglob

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

# 阿里云容器镜像服务不接受 OCI attestation manifest：关闭 provenance / SBOM，index 中只有两个镜像 manifest。
cmd=(docker buildx build ${builder_args[@]+"${builder_args[@]}"} --platform "$PLATFORMS" --provenance=false --sbom=false
  --metadata-file "$work/metadata.json" -f "$context_dir/Dockerfile" -t "$IMAGE")
# shellcheck disable=SC2206 # RUNTIME_BUILD_ARGS 是多个参数
[ -z "${RUNTIME_BUILD_ARGS:-}" ] || cmd+=(${RUNTIME_BUILD_ARGS})
if [ "$PUSH" = 1 ]; then cmd+=(--push); else cmd+=(--output type=cacheonly); fi
cmd+=("$context_dir")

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
