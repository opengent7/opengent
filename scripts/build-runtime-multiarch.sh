#!/usr/bin/env bash
# 用 buildx 构建多架构 Runtime 镜像（make runtime-image-multiarch 调用；双架构二进制由 make 交叉编译到 runtime/.build/linux-<arch>/）。
#
#   scripts/build-runtime-multiarch.sh --image REPO:TAG [--target full|base] [--runtime-version VER] [--platforms linux/amd64,linux/arm64] [--builder NAME] [--load|--push] [--update-bootstrap] [--register] [--no-auto-verify] [--token-file FILE] [--dry-run]
#
# 默认只构建验证；--push 推送多架构 index 并输出 REPO@sha256:<digest>；--dry-run 仅校验并打印命令。
# --update-bootstrap（需 --push）同步回填 Helm values.yaml 与 Compose .env.example 中的启动引导摘要；
# --register（需 --push）在推送后立即调用 ogctl platform runtime register --from-image 幂等登记到平台。
# 额外构建参数取自 RUNTIME_BUILD_ARGS。
set -euo pipefail
cd "$(dirname "$0")/.."
# shellcheck source=scripts/t3-version.sh
. scripts/t3-version.sh

IMAGE="" TARGET="${RUNTIME_TARGET:-full}" requested_version="${RUNTIME_VERSION:-}" PLATFORMS="linux/amd64,linux/arm64" BUILDER="${BUILDX_BUILDER:-}" LOAD=0 PUSH=0 DRY_RUN=0 UPDATE_BOOTSTRAP=0 REGISTER=0 NO_AUTO_VERIFY=0 TOKEN_FILE=""
while [ $# -gt 0 ]; do
  case "$1" in
    --image) IMAGE=$2; shift 2 ;;
    --target) TARGET=$2; shift 2 ;;
    --runtime-version) requested_version=$2; shift 2 ;;
    --platforms) PLATFORMS=$2; shift 2 ;;
    --builder) BUILDER=$2; shift 2 ;;
    --load) LOAD=1; shift ;;
    --push) PUSH=1; shift ;;
    --update-bootstrap) UPDATE_BOOTSTRAP=1; shift ;;
    --register) REGISTER=1; shift ;;
    --no-auto-verify) NO_AUTO_VERIFY=1; shift ;;
    --token-file) TOKEN_FILE=$2; shift 2 ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) sed -n '2,9p' "$0"; exit 0 ;;
    *) echo "unknown option: $1" >&2; exit 2 ;;
  esac
done
[ -n "$IMAGE" ] || { echo "--image is required" >&2; exit 2; }
if [ "$LOAD" = 1 ] && { [ "$PUSH" = 1 ] || [[ "$PLATFORMS" == *,* ]]; }; then
  echo "--load requires one local platform without --push" >&2; exit 2
fi
validate_target() {
  case "$TARGET" in full|base) ;; *) echo "--target must be full or base (got: $TARGET)" >&2; exit 2 ;; esac
  if [ "$TARGET" = "base" ] && { [ "$UPDATE_BOOTSTRAP" = 1 ] || [ "$REGISTER" = 1 ]; }; then
    echo "--target base cannot be combined with --update-bootstrap or --register (only full images may be registered as official Runtime versions)" >&2
    exit 2
  fi
}
validate_target
case "$IMAGE" in *@*) echo "--image must be REPO:TAG (the digest is printed after the push)" >&2; exit 2 ;; esac
case "${IMAGE##*/}" in *:*) ;; *) echo "--image must include a tag (REPO:TAG)" >&2; exit 2 ;; esac
img_tag="${IMAGE##*:}"
case "$(printf '%s' "$img_tag" | tr '[:upper:]' '[:lower:]')" in
  ""|latest|main|master) echo "--image tag '$img_tag' must not be empty or reserved (latest/main/master)" >&2; exit 2 ;;
esac
if [ -z "$requested_version" ] && [ -n "${VERSION:-}" ]; then
  requested_version=$VERSION
fi
if [ -n "$requested_version" ]; then
  case "$(printf '%s' "$requested_version" | tr '[:upper:]' '[:lower:]')" in
    latest|main|master) echo "--runtime-version '$requested_version' must not be a reserved tag (latest/main/master)" >&2; exit 2 ;;
  esac
fi
if [ "$UPDATE_BOOTSTRAP" = 1 ] && [ "$PUSH" != 1 ]; then
  echo "--update-bootstrap requires --push" >&2; exit 2
fi
if [ "$REGISTER" = 1 ] && [ "$PUSH" != 1 ]; then
  echo "--register requires --push" >&2; exit 2
fi
if { [ "$NO_AUTO_VERIFY" = 1 ] || [ -n "$TOKEN_FILE" ]; } && [ "$REGISTER" != 1 ]; then
  echo "--no-auto-verify and --token-file require --register" >&2; exit 2
fi

ogctl_bin=""
if [ "$REGISTER" = 1 ]; then
  if [ -n "${OGCTL_BIN:-}" ]; then
    ogctl_bin=$OGCTL_BIN
  elif [ -x ./bin/ogctl ]; then
    ogctl_bin=./bin/ogctl
  elif command -v ogctl >/dev/null 2>&1; then
    ogctl_bin=$(command -v ogctl)
  fi
  if [ "$DRY_RUN" != 1 ]; then
    if [ -z "$ogctl_bin" ] || [ ! -x "$ogctl_bin" ]; then
      echo "--register requires an executable ogctl binary (run make ogctl or set OGCTL_BIN)" >&2; exit 1
    fi
    if [ -z "$TOKEN_FILE" ] && [ -z "${OPENGENT_PLATFORM_TOKEN:-}" ]; then
      echo "--register requires OPENGENT_PLATFORM_TOKEN or --token-file" >&2; exit 1
    fi
  fi
fi

bootstrap_helm="deploy/helm/opengent/values.yaml"
bootstrap_compose="deploy/compose/.env.example"
if [ "$UPDATE_BOOTSTRAP" = 1 ] && [ "$DRY_RUN" != 1 ]; then
  for f in "$bootstrap_helm" "$bootstrap_compose"; do
    [ -f "$f" ] || { echo "--update-bootstrap missing target file $f" >&2; exit 1; }
  done
fi

# 校验双架构二进制与当前 t3code 归档，防止 Dockerfile 退回无平台改动的上游 npm 包或选错提交。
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

# 在共享锁内原子完成校验并复制到私有 $work/context，隔绝构建期间的并发归档交换。
python3 - "$rev" "$expected_version" "$base_version" "$PLATFORMS" "$context_dir" "$work/t3-version" "$LOAD" <<'PY'
import fcntl, glob, os, re, shutil, sys

rev, expected_version, base_version, platforms_csv, context_dir, t3_ver_out, load = sys.argv[1:]
if not re.fullmatch(r"[0-9a-f]{10}", rev):
    sys.stderr.write(f"invalid t3code short revision {rev!r}: expected 10 lowercase hex chars\n")
    sys.exit(1)

# 校验规则同 scripts/t3-version.sh 的 verify_t3_archive_version。
def archive_version_matches_rev(ver, target_rev, commit_proven):
    if not ver:
        return False
    for m in re.finditer(r"[-.]og-([0-9a-f]{10})(?=$|[^0-9a-zA-Z])", ver):
        if m.group(1) != target_rev:
            return False
    if re.search(r"[-.]og-[0-9a-f]{10}$", ver):
        return True
    return bool(commit_proven)
platforms = platforms_csv.split(",")
if "" in platforms or len(set(platforms)) != len(platforms):
    sys.stderr.write("platforms must be nonempty and unique\n")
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

        # Local builds also support an unstamped development archive or npm fallback.
        if load == "1" and not recorded_rev and not recorded_ver:
            if not found:
                continue
            target = found[0]
            stale = found[1:]
        elif recorded_rev == rev and recorded_ver:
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
            shutil.copytree(src, dst, symlinks=True, ignore=shutil.ignore_patterns("__pycache__"))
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

    with open(t3_ver_out, "w", encoding="utf-8") as fh:
        fh.write(next(iter(selected_versions), ""))
PY

archive_ca_v2=""
shopt -s nullglob
for staged_cli in "$context_dir/.build/t3-archive"/t3-*-linux-*.tar.gz; do
  verify_t3_archive_file "$staged_cli" cli "$rev"
  detected=$(python3 "$context_dir/scripts/detect-controlled-access-v2.py" --archive "$staged_cli")
  case "$detected" in true|false) ;; *) echo "invalid controlled_access_v2 detector result" >&2; exit 1 ;; esac
  if [ -n "$archive_ca_v2" ] && [ "$archive_ca_v2" != "$detected" ]; then
    echo "controlled_access_v2 differs across T3 archives" >&2; exit 1
  fi
  archive_ca_v2=$detected
done
shopt -u nullglob

# docker 驱动在开启 containerd 镜像存储（io.containerd.snapshotter.v1，如 OrbStack）时支持多架构 index；
# 否则需 docker-container 驱动的 builder。
builder_args=()
[ -z "$BUILDER" ] || builder_args=(--builder "$BUILDER")
inspect_output="$work/buildx-inspect.txt"
docker buildx inspect ${builder_args[@]+"${builder_args[@]}"} >"$inspect_output" || {
  inspect_rc=$?
  echo "docker buildx inspect failed ($inspect_rc)" >&2
  exit "$inspect_rc"
}
driver=$(awk '$1 == "Driver:" && !found { value=$2; found=1 } END { print value }' "$inspect_output")
[ -n "$driver" ] || { echo "docker buildx inspect returned no Driver" >&2; exit 1; }
if [ "$driver" = docker ] && [[ "$PLATFORMS" == *,* ]]; then
  snapshotter=$(docker info --format '{{.DriverStatus}}' 2>/dev/null || true)
  case "$snapshotter" in
    *io.containerd.snapshotter.v1*) ;;
    *)
      cat >&2 <<'EOF'
the selected buildx builder uses the "docker" driver without the containerd image store, which cannot build a multi-platform index. Create one, e.g.:
  docker buildx create --name og-multiarch --driver docker-container [--driver-opt env.https_proxy=http://proxy.orb.internal:8305]
and pass RUNTIME_BUILDER=og-multiarch (remove it afterwards with docker buildx rm og-multiarch).
EOF
      exit 1
      ;;
  esac
fi

# Resolve bare --build-arg values from the caller before applying our defaults.
python3 "$context_dir/scripts/verify-runtime-build-inputs.py" --build-args >"$work/extra-args"
t3_manifest_version=$(cat "$work/t3-version")
RUNTIME_VERSION=$requested_version
if [ -z "$RUNTIME_VERSION" ]; then
  RUNTIME_VERSION=$(git describe --tags --always --dirty 2>/dev/null || true)
fi
if [ -z "$RUNTIME_VERSION" ]; then
  RUNTIME_VERSION=$t3_manifest_version
fi
case "$(printf '%s' "$RUNTIME_VERSION" | tr '[:upper:]' '[:lower:]')" in
  ""|latest|main|master)
    echo "invalid runtime version: $RUNTIME_VERSION (pass --runtime-version with a valid non-reserved version)" >&2
    exit 2
    ;;
esac
if ! printf '%s' "$RUNTIME_VERSION" | grep -Eq '^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$'; then
  echo "invalid runtime version: $RUNTIME_VERSION (pass --runtime-version with a valid version, not latest)" >&2
  exit 2
fi
if [ "$PUSH" = 1 ] && [[ "$RUNTIME_VERSION" == *-dirty ]]; then
  echo "refusing to push a dirty runtime version ($RUNTIME_VERSION); commit changes or pass --runtime-version" >&2
  exit 2
fi

RUNTIME_AGENT_VERSION=${RUNTIME_AGENT_VERSION:-$RUNTIME_VERSION}
RUNTIME_FEATURES=ide:code-server,acp:qwen-code,agent-packages,managed_policy,provider_hot_reload
if [ -n "$t3_manifest_version" ]; then
  T3_VERSION=$t3_manifest_version
  RUNTIME_FEATURES="trusted_issuer,mcp_assertion,$RUNTIME_FEATURES"
else
  T3_VERSION=$(sed -n 's/^ARG T3_VERSION=//p' "$context_dir/Dockerfile")
fi

# Keep output, target and evidence arguments out of the scratch export.
extra_args=()
final_args=()
local_output=0
while IFS= read -r -d '' arg; do
  case "$arg" in
    --target|--label|--cache-to|--build-arg|--output|-o)
      IFS= read -r -d '' value || { echo "missing value for $arg" >&2; exit 2; }
      case "$arg" in
        --target) TARGET=$value ;;
        --label)
          case "$value" in io.opengent.runtime.*) echo "reserved Runtime label" >&2; exit 2 ;; esac
          final_args+=("$arg" "$value") ;;
        --cache-to) final_args+=("$arg" "$value") ;;
        --output|-o)
          case "$value" in
            *,type=*|*,push=*) echo "conflicting output options" >&2; exit 2 ;;
            type=oci,*|type=docker,*|type=tar,*|type=local,*) final_args+=(--output "$value"); local_output=1 ;;
            *) echo "use a local output or the --push script option" >&2; exit 2 ;;
          esac ;;
        --build-arg)
          key=${value%%=*}
          case "$key" in
            RUNTIME_VERSION)
              if [[ "$value" == *=* ]] && [ "${value#*=}" != "$RUNTIME_VERSION" ]; then
                echo "RUNTIME_VERSION differs from --runtime-version" >&2; exit 2
              fi ;;
            T3_VERSION|RUNTIME_AGENT_VERSION|MIN_CLIENT_VERSION|SETTINGS_DEFAULTS_DIGEST|RUNTIME_FEATURES|T3_V2_MIGRATIONS|CONTROLLED_ACCESS_V2|T3_V2_MIGRATIONS_KNOWN|CONTROLLED_ACCESS_V2_KNOWN|RUNTIME_MANIFEST_SHA256)
              if [[ "$value" == *=* ]]; then printf -v "$key" '%s' "${value#*=}"; fi ;;
            *) extra_args+=("$arg" "$value") ;;
          esac ;;
      esac ;;
    --load) [ "$LOAD" = 1 ] || { echo "use --load as a script option" >&2; exit 2; } ;;
    --push*|--output*|-o*|--load=*|--platform*|-f*|--file*|--metadata-file*|--builder*|--tag*|-t*)
      echo "RUNTIME_BUILD_ARGS cannot override build destination, context or platform" >&2; exit 2 ;;
    *) extra_args+=("$arg") ;;
  esac
done <"$work/extra-args"
validate_target
if [ -n "$t3_manifest_version" ] && [ "$T3_VERSION" != "$t3_manifest_version" ]; then
  echo "T3_VERSION differs from the selected archive" >&2; exit 1
fi
if [ -n "$archive_ca_v2" ]; then
  if [ -n "${CONTROLLED_ACCESS_V2:-}" ] && [ "$CONTROLLED_ACCESS_V2" != "$archive_ca_v2" ]; then
    echo "CONTROLLED_ACCESS_V2 differs from the selected archive" >&2; exit 1
  fi
  CONTROLLED_ACCESS_V2=$archive_ca_v2
fi
export RUNTIME_VERSION T3_VERSION RUNTIME_AGENT_VERSION MIN_CLIENT_VERSION SETTINGS_DEFAULTS_DIGEST RUNTIME_FEATURES
export T3_V2_MIGRATIONS CONTROLLED_ACCESS_V2 T3_V2_MIGRATIONS_KNOWN CONTROLLED_ACCESS_V2_KNOWN RUNTIME_MANIFEST_SHA256

# Use identical context, builder and build inputs for every seed and final target.
build=(docker buildx build ${builder_args[@]+"${builder_args[@]}"} --provenance=false --sbom=false
  -f "$context_dir/Dockerfile" --build-arg "T3_VERSION=$T3_VERSION" --build-arg "RUNTIME_VERSION=$RUNTIME_VERSION"
  --build-arg "RUNTIME_AGENT_VERSION=$RUNTIME_AGENT_VERSION" --build-arg "RUNTIME_FEATURES=$RUNTIME_FEATURES"
  --build-arg "MIN_CLIENT_VERSION=${MIN_CLIENT_VERSION:-}" --build-arg "SETTINGS_DEFAULTS_DIGEST=${SETTINGS_DEFAULTS_DIGEST:-}"
  ${extra_args[@]+"${extra_args[@]}"})
exports=()
IFS=, read -r -a platforms <<<"$PLATFORMS"
for platform in "${platforms[@]}"; do
  dest="$work/${platform#linux/}"
  exports+=("$dest")
  seed=("${build[@]}" --platform "$platform" --target runtime-metadata --output "type=local,dest=$dest" "$context_dir")
  if [ "$DRY_RUN" = 1 ]; then
    printf '%q ' "${seed[@]}"; echo
  else
    "${seed[@]}" >&2
  fi
done
cmd=("${build[@]}" --platform "$PLATFORMS" --target "$TARGET" --metadata-file "$work/metadata.json" -t "$IMAGE"
  ${final_args[@]+"${final_args[@]}"})
if [ "$DRY_RUN" = 1 ]; then
  cmd+=(--build-arg 'T3_V2_MIGRATIONS=<from-seed>' --build-arg "CONTROLLED_ACCESS_V2=${archive_ca_v2:-<from-seed>}"
    --build-arg 'RUNTIME_MANIFEST_SHA256=<from-seed>' --build-arg T3_V2_MIGRATIONS_KNOWN=true --build-arg CONTROLLED_ACCESS_V2_KNOWN=true)
else
  python3 "$context_dir/scripts/verify-runtime-build-inputs.py" --export "${exports[@]}" >"$work/labels"
  if [ -n "${RUNTIME_LABELS_FILE:-}" ]; then
    mkdir -p "$(dirname "$RUNTIME_LABELS_FILE")"
    cp "$work/labels" "$RUNTIME_LABELS_FILE"
  fi
  while IFS= read -r label; do cmd+=(--build-arg "$label"); done <"$work/labels"
fi
if [ "$PUSH" = 1 ]; then
  cmd+=(--push)
elif [ "$LOAD" = 1 ]; then
  cmd+=(--load)
elif [ "$local_output" = 0 ]; then
  cmd+=(--output type=cacheonly)
fi
cmd+=("$context_dir")

if [ "$DRY_RUN" = 1 ]; then
  echo "builder driver: ${driver:-unknown}; t3code: $rev"
  printf '%q ' "${cmd[@]}"; echo
  if [ "$UPDATE_BOOTSTRAP" = 1 ]; then
    echo "post-push: update bootstrap image ref in $bootstrap_helm and $bootstrap_compose"
  fi
  if [ "$REGISTER" = 1 ]; then
    reg_preview=("${ogctl_bin:-./bin/ogctl}" platform runtime register --from-image "${IMAGE%:*}@sha256:<digest>")
    [ "$NO_AUTO_VERIFY" != 1 ] || reg_preview+=(--no-auto-verify)
    [ -z "$TOKEN_FILE" ] || reg_preview+=(--token-file "$TOKEN_FILE")
    printf 'post-push: '; printf '%q ' "${reg_preview[@]}"; echo
  fi
  exit 0
fi
"${cmd[@]}"
if [ "$PUSH" = 1 ]; then
  digest=$(sed -n 's/.*"containerimage.digest": *"\(sha256:[0-9a-f]*\)".*/\1/p' "$work/metadata.json" | head -n 1)
  [ -n "$digest" ] || { echo "push finished but the index digest is missing from the build metadata" >&2; exit 1; }
  pushed_ref="${IMAGE%:*}@$digest"
  if [ "$UPDATE_BOOTSTRAP" = 1 ]; then
    python3 - "$pushed_ref" "$bootstrap_helm" "$bootstrap_compose" <<'PY'
import os, re, sys

ref, helm_path, compose_path = sys.argv[1], sys.argv[2], sys.argv[3]

def replace_exact(path, pattern, repl, desc):
    with open(path, encoding="utf-8") as fh:
        src = fh.read()
    dst, count = re.subn(pattern, repl, src, count=0, flags=re.MULTILINE)
    if count != 1:
        sys.stderr.write(f"expected exactly 1 {desc} entry in {path}, found {count}\n")
        sys.exit(1)
    tmp = f"{path}.tmp.{os.getpid()}"
    with open(tmp, "w", encoding="utf-8") as fh:
        fh.write(dst)
    os.replace(tmp, path)

replace_exact(
    helm_path,
    r'^(  bootstrapImageRef:\s*)"[^"]*"$',
    lambda m: f'{m.group(1)}"{ref}"',
    "runtime.bootstrapImageRef",
)
replace_exact(
    compose_path,
    r'^((?:#\s*)?OPENGENT_RUNTIME__BOOTSTRAP_IMAGE_REF=).*$',
    lambda m: f'{m.group(1)}{ref}',
    "OPENGENT_RUNTIME__BOOTSTRAP_IMAGE_REF",
)
PY
    echo "updated bootstrap image ref in $bootstrap_helm and $bootstrap_compose" >&2
  fi
  if [ "$REGISTER" = 1 ]; then
    reg_cmd=("$ogctl_bin" platform runtime register --from-image "$pushed_ref")
    [ "$NO_AUTO_VERIFY" != 1 ] || reg_cmd+=(--no-auto-verify)
    [ -z "$TOKEN_FILE" ] || reg_cmd+=(--token-file "$TOKEN_FILE")
    "${reg_cmd[@]}" >&2
  fi
  if [ "$TARGET" = "full" ]; then
    echo "reminder: update K8s runtimePrepull DaemonSet with the new digest (keep explicit image.tag=v... matching existing operator/egress):" >&2
    echo "  helm upgrade opengent-operator deploy/helm/opengent-operator -n opengent-system --reuse-values --set runtimePrepull.enabled=true --set 'runtimePrepull.images={$pushed_ref}'" >&2
  fi
  echo "$pushed_ref"
else
  echo "built $PLATFORMS without pushing (add PUSH=1 to publish the index)"
fi
