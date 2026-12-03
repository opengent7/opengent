#!/usr/bin/env bash
# 把 t3code 子模块当前提交构建出的 Linux CLI 归档发布为制品镜像（M3 R-B）：
#   registry.cn-hangzhou.aliyuncs.com/opengent/t3code:<子模块提交前 10 位>
# 镜像是只含文件的 scratch 镜像（/t3-archive/*.tar.gz：两种架构的 CLI 归档与用户 Web），CI 不需要私有源码仓库的访问权限，按主仓库记录的
# 子模块提交拉取（scripts/fetch-t3-runtime.sh）。先用 make t3-runtime 在两种架构上构建归档，并已 docker login。
set -euo pipefail
cd "$(dirname "$0")/.."
# shellcheck source=scripts/t3-version.sh
. scripts/t3-version.sh
repo=${T3_ARTIFACT_REPO:-registry.cn-hangzhou.aliyuncs.com/opengent/t3code}
resolve_t3_version HEAD

mkdir -p runtime/.build
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/t3-archive"

# 在共享锁内校验修订元数据并将归档复制到私有构建目录，防止发布读取期间并发构建或拉取替换共享目录。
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

printf '%s\n' "$t3_rev" > "$work/t3-archive/.t3code-rev"
printf '%s\n' "$t3_version" > "$work/t3-archive/.t3code-version"
printf 'FROM scratch\nCOPY t3-archive/ /t3-archive/\n' > "$work/Dockerfile"
# 阿里云镜像仓库不接受 BuildKit 默认附带的证明清单（application/vnd.oci.empty.v1+json），关闭 provenance 与 SBOM。
docker build -q --provenance=false --sbom=false --label "org.opengent.t3code.commit=$t3_sha" -t "$repo:$t3_rev" "$work" >/dev/null
docker push -q "$repo:$t3_rev"
echo "published $repo:$t3_rev"
