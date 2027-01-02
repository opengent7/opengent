#!/usr/bin/env bash
# 通过 SSH 安全流式传输指定架构的 Docker 镜像到远端主机（用于跨境或离线目标无法直连镜像仓库时的受控回退）。
# 机械校验远端实际 Docker 架构、本机 Daemon API 能力与目标变体架构、跨 containerd/classic 存储一致的 RootFS.Layers 摘要，
# 拒绝无法安全校验的多架构 OCI Index / 旧 Daemon containerd 存储导出与无标签 @digest 引用，拦截含内嵌凭据的参数并强制 COPYFILE_DISABLE=1。
#
# 用法：
#   scripts/stream-images-ssh.sh --host <user@host> [选项] <image-ref>...
#     --host HOST             目标 SSH 主机（必填，格式 [user@]host，禁止含 URI 协议或内嵌密码）
#     --platform PLATFORM     期望目标平台（linux/amd64 | linux/arm64 | amd64 | arm64；仍会探测远端架构并在冲突时拒绝）
#     --compressor CODEC      流式压缩器（auto | zstd | pigz | gzip；默认 auto：双端具备 zstd 时优先多线程 zstd -T0 -3，否则回退 pigz / gzip）
#     --pull-missing          若本机缺失目标架构变体，先自动执行 docker pull --platform linux/<arch>
#     --ssh-opt OPT           透传给 ssh 的额外参数（可重复，如 --ssh-opt -J --ssh-opt jump-host）
#     --dry-run               探测远端架构、校验本机镜像并打印流式传输/待拉取计划，不执行拉取或传输
set -euo pipefail

export COPYFILE_DISABLE=1

HOST=""
PLATFORM_RAW=""
COMPRESSOR_MODE="auto"
PULL_MISSING=0
DRY_RUN=0
SSH_OPTS=()
IMAGES=()

usage() {
  sed -n '2,14p' "$0"
}

normalize_arch() {
  case "$1" in
    amd64|x86_64|linux/amd64) echo "amd64" ;;
    arm64|aarch64|linux/arm64) echo "arm64" ;;
    *) return 1 ;;
  esac
}

posix_quote() {
  printf "'%s'" "$(printf '%s' "$1" | sed "s/'/'\\\\''/g")"
}

is_valid_ssh_host() {
  local val=$1
  [ -n "$val" ] || return 1
  case "$val" in
    -*|*"://"*|*"/"*|*"?"*|*"#"*|*" "*|*$'\t'*|*$'\r'*|*$'\n'*)
      return 1
      ;;
  esac
  if [[ "$val" =~ ^([A-Za-z0-9._-]+@)?[A-Za-z0-9._-]+$ ]]; then
    return 0
  fi
  return 1
}

is_valid_image_ref() {
  local ref=$1
  [ -n "$ref" ] || return 1
  case "$ref" in
    -*|*"://"*|*"@"*|*"?"*|*"#"*|*" "*|*$'\t'*|*$'\r'*|*$'\n'*)
      return 1
      ;;
  esac
  if [[ "$ref" =~ ^[A-Za-z0-9._-]+(:[0-9]+)?(/[A-Za-z0-9._-]+)+(:[A-Za-z0-9._-]+)?$ ]] || \
     [[ "$ref" =~ ^[A-Za-z0-9._-]+(:[A-Za-z0-9._-]+)?$ ]]; then
    return 0
  fi
  return 1
}

normalize_image_ref() {
  local ref=$1 last_seg
  last_seg=${ref##*/}
  if [[ "$last_seg" == *":"* ]]; then
    printf '%s' "$ref"
    return 0
  fi
  printf '%s:latest' "$ref"
}

api_version_at_least() {
  local LC_ALL=C ver=$1 req_maj=$2 req_min=$3 maj_str min_str
  case "$ver" in
    ""|*$'\n'*|*$'\r'*|*[[:space:]]*|*[[:cntrl:]]*) return 1 ;;
  esac
  [[ "$ver" =~ ^([0-9]+)\.([0-9]+)(\.[0-9]+)?$ ]] || return 1
  maj_str=${BASH_REMATCH[1]}
  min_str=${BASH_REMATCH[2]}
  if [ "$((10#$maj_str))" -gt "$req_maj" ]; then
    return 0
  fi
  if [ "$((10#$maj_str))" -eq "$req_maj" ] && [ "$((10#$min_str))" -ge "$req_min" ]; then
    return 0
  fi
  return 1
}

is_valid_layers_csv() {
  local csv=$1
  [[ "$csv" =~ ^sha256:[0-9a-f]{64}(,sha256:[0-9a-f]{64})*$ ]]
}

is_multiplatform_index_mediatype() {
  case "$1" in
    application/vnd.oci.image.index.v1+json|application/vnd.docker.distribution.manifest.list.v2+json)
      return 0
      ;;
  esac
  return 1
}

is_singleplatform_manifest_mediatype() {
  case "$1" in
    application/vnd.oci.image.manifest.v1+json|application/vnd.docker.distribution.manifest.v2+json)
      return 0
      ;;
  esac
  return 1
}

SINGLE_RECORD_VAL=""
parse_single_record_file() {
  local LC_ALL=C file=$1 allow_spaces=${2:-0} raw=""
  SINGLE_RECORD_VAL=""
  raw=$(cat "$file" 2>/dev/null && printf 'X') || return 1
  raw=${raw%X}
  raw=${raw%$'\n'}
  raw=${raw%$'\r'}
  case "$raw" in
    ""|*$'\n'*|*$'\r'*|*[[:cntrl:]]*)
      return 1
      ;;
  esac
  if [ "$allow_spaces" != "1" ]; then
    case "$raw" in
      *[[:space:]]*) return 1 ;;
    esac
  fi
  SINGLE_RECORD_VAL="$raw"
  return 0
}

while [ $# -gt 0 ]; do
  case "$1" in
    --host)
      [ $# -ge 2 ] || { echo "stream-images-ssh: --host requires a value" >&2; exit 2; }
      HOST=$2
      shift 2
      ;;
    --platform)
      [ $# -ge 2 ] || { echo "stream-images-ssh: --platform requires a value" >&2; exit 2; }
      PLATFORM_RAW=$2
      shift 2
      ;;
    --compressor)
      [ $# -ge 2 ] || { echo "stream-images-ssh: --compressor requires a value" >&2; exit 2; }
      COMPRESSOR_MODE=$2
      shift 2
      ;;
    --pull-missing)
      PULL_MISSING=1
      shift
      ;;
    --ssh-opt)
      [ $# -ge 2 ] || { echo "stream-images-ssh: --ssh-opt requires a value" >&2; exit 2; }
      SSH_OPTS+=("$2")
      shift 2
      ;;
    --dry-run)
      DRY_RUN=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    --)
      shift
      while [ $# -gt 0 ]; do
        IMAGES+=("$1")
        shift
      done
      ;;
    -*)
      echo "stream-images-ssh: unknown option flag" >&2
      exit 2
      ;;
    *)
      IMAGES+=("$1")
      shift
      ;;
  esac
done

if ! is_valid_ssh_host "$HOST"; then
  echo "stream-images-ssh: invalid --host destination (expected [user@]host without URI scheme, password/port colon, or path)" >&2
  exit 2
fi
if [ "${#IMAGES[@]}" -eq 0 ]; then
  echo "stream-images-ssh: at least one <image-ref> is required" >&2
  exit 2
fi
img_pos=1
NORMALIZED_IMAGES=()
for img in "${IMAGES[@]}"; do
  if ! is_valid_image_ref "$img"; then
    echo "stream-images-ssh: rejected invalid, credential-bearing, or digest-only image reference at image argument #${img_pos} (pass repository[:tag] without credentials or @digest)" >&2
    exit 2
  fi
  NORMALIZED_IMAGES+=("$(normalize_image_ref "$img")")
  img_pos=$((img_pos + 1))
done
IMAGES=("${NORMALIZED_IMAGES[@]}")

EXPLICIT_ARCH=""
if [ -n "$PLATFORM_RAW" ]; then
  if ! EXPLICIT_ARCH=$(normalize_arch "$PLATFORM_RAW"); then
    echo "stream-images-ssh: unsupported --platform value (expected linux/amd64 or linux/arm64)" >&2
    exit 2
  fi
fi

case "$COMPRESSOR_MODE" in
  auto|zstd|pigz|gzip) ;;
  *)
    echo "stream-images-ssh: unsupported --compressor value (expected auto, zstd, pigz, or gzip)" >&2
    exit 2
    ;;
esac

if ! command -v docker >/dev/null 2>&1; then
  echo "stream-images-ssh: 'docker' CLI not found in PATH" >&2
  exit 2
fi
if ! command -v ssh >/dev/null 2>&1; then
  echo "stream-images-ssh: 'ssh' CLI not found in PATH" >&2
  exit 2
fi

RUN_TMPDIR=""
cleanup_run_tmpdir() {
  if [ -n "${RUN_TMPDIR:-}" ] && [ -d "$RUN_TMPDIR" ]; then
    rm -rf "$RUN_TMPDIR"
  fi
}
on_interrupt_signal() {
  local sig=$1 code=$2
  cleanup_run_tmpdir
  trap - "$sig" EXIT
  kill -s "$sig" "$$" 2>/dev/null || exit "$code"
  exit "$code"
}
trap 'cleanup_run_tmpdir' EXIT
trap 'on_interrupt_signal INT 130' INT
trap 'on_interrupt_signal TERM 143' TERM
trap 'on_interrupt_signal HUP 129' HUP
RUN_TMPDIR=$(mktemp -d "${TMPDIR:-/tmp}/og-stream-ssh.XXXXXXXX")
chmod 700 "$RUN_TMPDIR"

run_ssh() {
  if [ "${#SSH_OPTS[@]}" -gt 0 ]; then
    ssh "${SSH_OPTS[@]}" -o BatchMode=yes "$HOST" "$@"
  else
    ssh -o BatchMode=yes "$HOST" "$@"
  fi
}

classify_ssh_error() {
  local err=$1 rc=${2:-1} stage=${3:-probe}
  case "$err" in
    *"Host key verification failed"*|*"REMOTE HOST IDENTIFICATION HAS CHANGED"*)
      printf 'host_key_verification_failed'
      return 0
      ;;
    *"Docker daemon socket"*|*"Cannot connect to the Docker daemon"*|*"docker: command not found"*|*"command not found: docker"*|*"docker: not found"*)
      printf 'remote_docker_unavailable'
      return 0
      ;;
    *"zstd: command not found"*|*"command not found: zstd"*|*"zstd: not found"*)
      printf 'remote_zstd_unavailable'
      return 0
      ;;
    *"gzip: command not found"*|*"command not found: gzip"*|*"gzip: not found"*)
      printf 'remote_gzip_unavailable'
      return 0
      ;;
  esac
  if [ "$rc" -eq 127 ]; then
    printf 'remote_command_unavailable'
    return 0
  fi
  case "$err" in
    *"Permission denied"*|*"permission denied"*|*"Authentication failed"*|*"authentication failed"*)
      printf 'ssh_auth_or_permission_denied'
      ;;
    *"Could not resolve hostname"*|*"Connection refused"*|*"Operation timed out"*|*"Connection timed out"*|*"No route to host"*)
      printf 'ssh_connection_failed'
      ;;
    *)
      if [ "$stage" = "load" ]; then
        if [ "$rc" -eq 255 ]; then
          printf 'ssh_failed'
        else
          printf 'remote_load_failed'
        fi
      else
        printf 'ssh_or_remote_docker_probe_failed'
      fi
      ;;
  esac
}

classify_docker_pull_error() {
  case "$1" in
    *"unauthorized"*|*"authentication required"*|*"denied: requested access"*|*"pull access denied"*)
      printf 'registry_auth_or_access_denied'
      ;;
    *"manifest unknown"*|*"not found"*|*"does not exist"*|*"no match for platform"*)
      printf 'image_or_platform_not_found'
      ;;
    *"Cannot connect to the Docker daemon"*|*"Docker daemon socket"*)
      printf 'local_docker_daemon_unavailable'
      ;;
    *"timeout"*|*"Timeout"*|*"TLS handshake"*|*"connection refused"*|*"no such host"*)
      printf 'registry_network_failed'
      ;;
    *)
      printf 'docker_pull_failed'
      ;;
  esac
}

probe_out_file="$RUN_TMPDIR/probe.out"
probe_err_file="$RUN_TMPDIR/probe.err"
probe_rc=0
REMOTE_PROBE_CMD='sh -c '\''docker info --format "{{.Architecture}}" && { command -v zstd >/dev/null 2>&1 && printf "__OG_CODEC__:zstd\n" || printf "__OG_CODEC__:gzip\n"; }'\'''
if run_ssh "$REMOTE_PROBE_CMD" >"$probe_out_file" 2>"$probe_err_file"; then
  probe_rc=0
else
  probe_rc=$?
fi
if [ "$probe_rc" -ne 0 ]; then
  probe_err_raw=$(cat "$probe_err_file" 2>/dev/null || true)
  rm -f "$probe_out_file" "$probe_err_file"
  probe_reason=$(classify_ssh_error "$probe_err_raw" "$probe_rc" "probe")
  echo "stream-images-ssh: failed to detect remote Docker architecture on '$HOST' (category=$probe_reason, exit=$probe_rc)" >&2
  exit 1
fi
rm -f "$probe_err_file"
if [ ! -s "$probe_out_file" ]; then
  rm -f "$probe_out_file"
  echo "stream-images-ssh: failed to detect remote Docker architecture on '$HOST' (empty output)" >&2
  exit 1
fi
REMOTE_ZSTD_STATUS="unknown"
probe_raw=$(cat "$probe_out_file" 2>/dev/null && printf 'X') || probe_raw=""
probe_raw=${probe_raw%X}
case "$probe_raw" in
  *$'\n__OG_CODEC__:zstd\n')
    probe_raw="${probe_raw%$'\n__OG_CODEC__:zstd\n'}"$'\n'
    REMOTE_ZSTD_STATUS="yes"
    ;;
  *$'\n__OG_CODEC__:gzip\n')
    probe_raw="${probe_raw%$'\n__OG_CODEC__:gzip\n'}"$'\n'
    REMOTE_ZSTD_STATUS="no"
    ;;
esac
printf '%s' "$probe_raw" >"$probe_out_file"
if ! parse_single_record_file "$probe_out_file" 0; then
  rm -f "$probe_out_file"
  echo "stream-images-ssh: unsupported remote Docker architecture returned on '$HOST' (expected single-line amd64/x86_64 or arm64/aarch64)" >&2
  exit 1
fi
rm -f "$probe_out_file"
remote_raw="$SINGLE_RECORD_VAL"
if ! REMOTE_ARCH=$(normalize_arch "$remote_raw"); then
  echo "stream-images-ssh: unsupported remote Docker architecture returned on '$HOST' (expected amd64/x86_64 or arm64/aarch64)" >&2
  exit 1
fi

SELECTED_COMPRESSOR="gzip"
case "$COMPRESSOR_MODE" in
  zstd)
    if ! command -v zstd >/dev/null 2>&1; then
      echo "stream-images-ssh: --compressor zstd requested, but local 'zstd' CLI was not found in PATH" >&2
      exit 2
    fi
    if [ "$REMOTE_ZSTD_STATUS" = "no" ]; then
      echo "stream-images-ssh: --compressor zstd requested, but remote host '$HOST' does not have 'zstd' installed (category=remote_zstd_unavailable)" >&2
      exit 1
    fi
    SELECTED_COMPRESSOR="zstd"
    ;;
  pigz)
    if ! command -v pigz >/dev/null 2>&1; then
      echo "stream-images-ssh: --compressor pigz requested, but local 'pigz' CLI was not found in PATH" >&2
      exit 2
    fi
    SELECTED_COMPRESSOR="pigz"
    ;;
  gzip)
    SELECTED_COMPRESSOR="gzip"
    ;;
  auto)
    if [ "$REMOTE_ZSTD_STATUS" = "yes" ] && command -v zstd >/dev/null 2>&1; then
      SELECTED_COMPRESSOR="zstd"
    elif command -v pigz >/dev/null 2>&1; then
      SELECTED_COMPRESSOR="pigz"
    else
      SELECTED_COMPRESSOR="gzip"
    fi
    ;;
esac

if [ -n "$EXPLICIT_ARCH" ] && [ "$EXPLICIT_ARCH" != "$REMOTE_ARCH" ]; then
  echo "stream-images-ssh: explicit --platform 'linux/$EXPLICIT_ARCH' conflicts with remote host '$HOST' Docker architecture 'linux/$REMOTE_ARCH'" >&2
  exit 1
fi

TARGET_ARCH="$REMOTE_ARCH"
TARGET_PLATFORM="linux/${TARGET_ARCH}"

CLI_INSPECT_HAS_PLATFORM=0
if inspect_help=$(docker image inspect --help 2>&1); then
  case "$inspect_help" in
    *--platform*) CLI_INSPECT_HAS_PLATFORM=1 ;;
  esac
fi

# Validates a conservative subset of valid ASCII JSON string pairs [[k,v],...]:
# rejects invalid backslash escapes (\q), incomplete \uXXXX escapes, control/non-ASCII bytes,
# and empty or whitespace-only decoded strings (including "\u0020" or "\t\n") by requiring
# at least one literal printable non-space ASCII character outside escape sequences.
# Note: drivers reporting empty values (e.g. devicemapper ["Metadata file",""]) intentionally
# remain LOCAL_STORE_KIND="unknown" and fail closed when --platform is unavailable.
is_valid_driver_status_json() {
  local LC_ALL=C raw=$1 str_atom vis_ch str_re pair_re full_re
  [[ ! "$raw" =~ [^[:print:]] ]] || return 1
  str_atom='([^"\\]|\\["\\/bfnrt]|\\u[0-9A-Fa-f]{4})'
  vis_ch='[^"\\ ]'
  str_re="\"${str_atom}*${vis_ch}${str_atom}*\""
  pair_re="\[${str_re},${str_re}\]"
  full_re="^\[${pair_re}(,${pair_re})*\]$"
  [[ "$raw" =~ $full_re ]]
}

SERVER_API_VER=""
ver_out_file="$RUN_TMPDIR/server-api.out"
if docker version --format '{{.Server.APIVersion}}' >"$ver_out_file" 2>/dev/null; then
  if parse_single_record_file "$ver_out_file" 0; then
    if [[ "$SINGLE_RECORD_VAL" =~ ^[0-9]+\.[0-9]+(\.[0-9]+)?$ ]]; then
      SERVER_API_VER="$SINGLE_RECORD_VAL"
    fi
  fi
fi
rm -f "$ver_out_file"

LOCAL_STORE_KIND="unknown"
drv_out_file="$RUN_TMPDIR/driver-info.out"
if docker info --format '{{.Driver}}|{{json .DriverStatus}}' >"$drv_out_file" 2>/dev/null; then
  if parse_single_record_file "$drv_out_file" 1; then
    local_driver_line="$SINGLE_RECORD_VAL"
    case "$local_driver_line" in
      *"|"*)
        drv_name=${local_driver_line%%|*}
        drv_status=${local_driver_line#*|}
        if [[ "$drv_name" =~ ^[a-z0-9][a-z0-9._-]*$ ]]; then
          case "$local_driver_line" in
            *io.containerd.snapshotter*|*containerd-snapshotter*|*containerd*|*snapshotter*)
              LOCAL_STORE_KIND="containerd"
              ;;
            *)
              case "$drv_name" in
                overlay2|fuse-overlayfs|btrfs|zfs|vfs|devicemapper|aufs)
                  if is_valid_driver_status_json "$drv_status"; then
                    LOCAL_STORE_KIND="classic"
                  fi
                  ;;
              esac
              ;;
          esac
        fi
        ;;
    esac
  fi
fi
rm -f "$drv_out_file"

DAEMON_HAS_DESCRIPTOR=0
DAEMON_SAVE_HAS_PLATFORM=0
INSPECT_HAS_PLATFORM=0
if [ -n "$SERVER_API_VER" ]; then
  if api_version_at_least "$SERVER_API_VER" 1 48; then
    DAEMON_HAS_DESCRIPTOR=1
    DAEMON_SAVE_HAS_PLATFORM=1
  fi
  if api_version_at_least "$SERVER_API_VER" 1 49; then
    if [ "$CLI_INSPECT_HAS_PLATFORM" -eq 1 ]; then
      INSPECT_HAS_PLATFORM=1
    fi
  fi
fi

if [ "$DAEMON_HAS_DESCRIPTOR" -eq 1 ]; then
  INSPECT_FMT='{{.Architecture}}|{{if .RootFS}}{{range $i, $d := .RootFS.Layers}}{{if $i}},{{end}}{{$d}}{{end}}{{end}}|{{if .Descriptor}}{{.Descriptor.MediaType}}{{end}}'
else
  INSPECT_FMT='{{.Architecture}}|{{if .RootFS}}{{range $i, $d := .RootFS.Layers}}{{if $i}},{{end}}{{$d}}{{end}}{{end}}|'
fi

INSPECT_RC_MISSING=3

is_missing_image_or_platform_file() {
  local ref=$1 err_file=$2 body="" plat_mismatch_prefix actual_suffix plat_re
  parse_single_record_file "$err_file" 1 || return 1
  body="$SINGLE_RECORD_VAL"
  case "$body" in
    "Error response from daemon: "*) body=${body#"Error response from daemon: "} ;;
    "Error: "*) body=${body#"Error: "} ;;
  esac
  case "$body" in
    "No such image: ${ref}"|"no such image: ${ref}"|"No such object: ${ref}"|"no such object: ${ref}"|"${ref}: image not known"|"reference does not exist"|"manifest for ${ref} not found"|"manifest for ${ref} not found: manifest unknown"|"manifest for ${ref} not found: manifest unknown: manifest unknown")
      return 0
      ;;
    "image was found but does not provide the specified platform (${TARGET_PLATFORM})"|"image with reference ${ref} was found but does not provide the specified platform (${TARGET_PLATFORM})"|"no match for platform in manifest: not found")
      return 0
      ;;
  esac
  plat_mismatch_prefix="image with reference ${ref} was found but does not match the specified platform: wanted ${TARGET_PLATFORM}, actual: "
  case "$body" in
    "${plat_mismatch_prefix}"*)
      actual_suffix=${body#"$plat_mismatch_prefix"}
      plat_re='^([a-z0-9]+/)?[a-z0-9][a-z0-9._-]*(/v[0-9]+)?$'
      if [[ "$actual_suffix" =~ $plat_re ]]; then
        return 0
      fi
      ;;
  esac
  return 1
}

inspect_local_arch_layers() {
  local ref=$1 out_file="$RUN_TMPDIR/inspect.out" err_file="$RUN_TMPDIR/inspect.err" err_text=""
  if [ "$INSPECT_HAS_PLATFORM" -eq 1 ]; then
    if docker image inspect --platform "$TARGET_PLATFORM" --format "$INSPECT_FMT" "$ref" >"$out_file" 2>"$err_file"; then
      rm -f "$err_file"
      if ! parse_single_record_file "$out_file" 0; then
        rm -f "$out_file"
        return 1
      fi
      rm -f "$out_file"
      printf '0|%s' "$SINGLE_RECORD_VAL"
      return 0
    else
      rm -f "$out_file"
      err_text=$(cat "$err_file" 2>/dev/null || true)
      case "$err_text" in
        *"unknown flag: --platform"*|*"--platform"*"not supported"*|*"requires API version"*)
          rm -f "$err_file"
          ;;
        *)
          if is_missing_image_or_platform_file "$ref" "$err_file"; then
            rm -f "$err_file"
            return "$INSPECT_RC_MISSING"
          fi
          rm -f "$err_file"
          return 1
          ;;
      esac
    fi
  fi

  if docker image inspect --format "$INSPECT_FMT" "$ref" >"$out_file" 2>"$err_file"; then
    rm -f "$err_file"
    if ! parse_single_record_file "$out_file" 0; then
      rm -f "$out_file"
      return 1
    fi
    rm -f "$out_file"
    printf '1|%s' "$SINGLE_RECORD_VAL"
    return 0
  fi
  rm -f "$out_file"
  if is_missing_image_or_platform_file "$ref" "$err_file"; then
    rm -f "$err_file"
    return "$INSPECT_RC_MISSING"
  fi
  rm -f "$err_file"
  return 1
}

reject_if_unverifiable_unqualified_inspect() {
  local ref=$1 unq=$2 mt=$3
  if [ "$unq" != "1" ]; then
    if [ -n "$mt" ] && ! is_singleplatform_manifest_mediatype "$mt" && ! is_multiplatform_index_mediatype "$mt"; then
      echo "stream-images-ssh: refusing unrecognized descriptor media type for '$ref'; refusing to pull or stream" >&2
      exit 1
    fi
    return 0
  fi
  if is_multiplatform_index_mediatype "$mt"; then
    echo "stream-images-ssh: refusing unverified multi-platform index image '$ref' without 'docker image inspect --platform' (daemon API >= 1.49) support" >&2
    exit 1
  fi
  if [ -n "$mt" ]; then
    if ! is_singleplatform_manifest_mediatype "$mt"; then
      echo "stream-images-ssh: refusing unqualified inspect with unrecognized descriptor media type for '$ref'; refusing to pull or stream" >&2
      exit 1
    fi
    return 0
  fi
  if [ "$LOCAL_STORE_KIND" != "classic" ]; then
    echo "stream-images-ssh: refusing unverifiable $LOCAL_STORE_KIND-store image '$ref' without daemon API >= 1.49 'docker image inspect --platform' support" >&2
    exit 1
  fi
}

PARSED_UNQUALIFIED="0"
PARSED_ARCH=""
PARSED_LAYERS=""
PARSED_MEDIATYPE=""
validate_inspected_quad() {
  local LC_ALL=C ref=$1 quad_val=$2 quad_re triple arch_raw rest
  quad_val=${quad_val%$'\r'}
  case "$quad_val" in
    ""|*$'\n'*|*$'\r'*|*[[:space:]]*|*[[:cntrl:]]*)
      echo "stream-images-ssh: local docker image inspect returned multi-line or whitespace-containing metadata for '$ref'; refusing to pull or stream" >&2
      exit 1
      ;;
  esac
  quad_re='^[01]\|[^|]*\|[^|]*\|[^|]*$'
  if [[ ! "$quad_val" =~ $quad_re ]]; then
    echo "stream-images-ssh: local docker image inspect returned malformed metadata for '$ref'; refusing to pull or stream" >&2
    exit 1
  fi
  PARSED_UNQUALIFIED=${quad_val%%|*}
  triple=${quad_val#*|}
  arch_raw=${triple%%|*}
  rest=${triple#*|}
  PARSED_LAYERS=${rest%%|*}
  PARSED_MEDIATYPE=${rest#*|}
  reject_if_unverifiable_unqualified_inspect "$ref" "$PARSED_UNQUALIFIED" "$PARSED_MEDIATYPE"
  if [ -z "$arch_raw" ] || ! PARSED_ARCH=$(normalize_arch "$arch_raw"); then
    echo "stream-images-ssh: local docker image inspect returned unrecognized architecture metadata for '$ref'; refusing to pull or stream" >&2
    exit 1
  fi
  if ! is_valid_layers_csv "$PARSED_LAYERS"; then
    echo "stream-images-ssh: local image '$ref' returned missing or invalid RootFS.Layers digest identity; refusing to pull or stream" >&2
    exit 1
  fi
}

EXPECTED_LAYERS=()
NEEDS_SINGLE_ARCH_SAVE_GUARD=()
VERIFIED_COUNT=0
PLANNED_PULL_COUNT=0

for img in "${IMAGES[@]}"; do
  quad=""
  inspect_rc=0
  local_arch=""
  local_layers=""
  local_mediatype=""
  if quad=$(inspect_local_arch_layers "$img"); then
    inspect_rc=0
    validate_inspected_quad "$img" "$quad"
    local_arch="$PARSED_ARCH"
    local_layers="$PARSED_LAYERS"
    local_mediatype="$PARSED_MEDIATYPE"
  else
    inspect_rc=$?
    if [ "$inspect_rc" -ne "$INSPECT_RC_MISSING" ]; then
      echo "stream-images-ssh: local docker image inspect failed unexpectedly for '$img'; refusing to pull or stream" >&2
      exit 1
    fi
  fi

  if [ "$local_arch" != "$TARGET_ARCH" ]; then
    if [ "$PULL_MISSING" -eq 1 ]; then
      if [ "$DRY_RUN" -eq 1 ]; then
        echo "==> [dry-run] planned pull: docker pull --platform $TARGET_PLATFORM $img (local arch=${local_arch:-missing})"
        EXPECTED_LAYERS+=("")
        NEEDS_SINGLE_ARCH_SAVE_GUARD+=("0")
        PLANNED_PULL_COUNT=$((PLANNED_PULL_COUNT + 1))
        continue
      fi
      echo "==> pulling $img for $TARGET_PLATFORM (local arch=${local_arch:-missing})"
      pull_out_file="$RUN_TMPDIR/pull.out"
      pull_err_file="$RUN_TMPDIR/pull.err"
      pull_rc=0
      if docker pull --platform "$TARGET_PLATFORM" "$img" >"$pull_out_file" 2>"$pull_err_file"; then
        pull_rc=0
      else
        pull_rc=$?
      fi
      if [ "$pull_rc" -ne 0 ]; then
        pull_err_raw=$(cat "$pull_err_file" 2>/dev/null || true)
        rm -f "$pull_out_file" "$pull_err_file"
        pull_reason=$(classify_docker_pull_error "$pull_err_raw")
        echo "stream-images-ssh: docker pull failed for '$img' ($TARGET_PLATFORM) (category=$pull_reason, exit=$pull_rc)" >&2
        exit 1
      fi
      rm -f "$pull_out_file" "$pull_err_file"
      quad=""
      inspect_rc=0
      local_arch=""
      local_layers=""
      local_mediatype=""
      if quad=$(inspect_local_arch_layers "$img"); then
        inspect_rc=0
        validate_inspected_quad "$img" "$quad"
        local_arch="$PARSED_ARCH"
        local_layers="$PARSED_LAYERS"
        local_mediatype="$PARSED_MEDIATYPE"
      else
        inspect_rc=$?
        if [ "$inspect_rc" -ne "$INSPECT_RC_MISSING" ]; then
          echo "stream-images-ssh: local docker image inspect failed unexpectedly after pull for '$img'; refusing to stream" >&2
          exit 1
        fi
      fi
    fi
  fi

  if [ "$local_arch" != "$TARGET_ARCH" ]; then
    echo "stream-images-ssh: refusing to stream '$img' (local arch='${local_arch:-missing}') to '$HOST' (target '$TARGET_PLATFORM'). Build/pull with --platform $TARGET_PLATFORM or pass --pull-missing." >&2
    exit 1
  fi
  EXPECTED_LAYERS+=("$local_layers")
  NEEDS_SINGLE_ARCH_SAVE_GUARD+=("${local_mediatype}")
  VERIFIED_COUNT=$((VERIFIED_COUNT + 1))
done

if [ "$DRY_RUN" -eq 1 ]; then
  if [ "$PLANNED_PULL_COUNT" -gt 0 ]; then
    echo "==> [dry-run] verified $VERIFIED_COUNT local image(s), planned pull for $PLANNED_PULL_COUNT unverified image(s) for '$HOST' ($TARGET_PLATFORM, compressor=$SELECTED_COMPRESSOR, COPYFILE_DISABLE=$COPYFILE_DISABLE)"
  else
    echo "==> [dry-run] verified $VERIFIED_COUNT image(s) match $TARGET_PLATFORM for '$HOST' (compressor=$SELECTED_COMPRESSOR, COPYFILE_DISABLE=$COPYFILE_DISABLE): ${IMAGES[*]}"
  fi
  exit 0
fi

SAVE_HAS_PLATFORM=0
if [ "$DAEMON_SAVE_HAS_PLATFORM" -eq 1 ]; then
  if save_help=$(docker save --help 2>&1); then
    case "$save_help" in
      *--platform*) SAVE_HAS_PLATFORM=1 ;;
    esac
  fi
fi

if [ "$SAVE_HAS_PLATFORM" -ne 1 ]; then
  idx=0
  for img in "${IMAGES[@]}"; do
    mt=${NEEDS_SINGLE_ARCH_SAVE_GUARD[$idx]}
    if is_multiplatform_index_mediatype "$mt"; then
      echo "stream-images-ssh: refusing unqualified 'docker save' for multi-platform index image '$img' without 'docker save --platform' (daemon API >= 1.48) support" >&2
      exit 1
    fi
    if [ -n "$mt" ] && ! is_singleplatform_manifest_mediatype "$mt"; then
      echo "stream-images-ssh: refusing unqualified 'docker save' with unrecognized descriptor media type for '$img'" >&2
      exit 1
    fi
    if [ "$LOCAL_STORE_KIND" != "classic" ]; then
      echo "stream-images-ssh: refusing unqualified 'docker save' from $LOCAL_STORE_KIND image store for '$img' without 'docker save --platform' (daemon API >= 1.48) support" >&2
      exit 1
    fi
    idx=$((idx + 1))
  done
fi

echo "==> streaming ${#IMAGES[@]} verified $TARGET_PLATFORM image(s) to '$HOST' (compressor=$SELECTED_COMPRESSOR)"
stream_out_file="$RUN_TMPDIR/load.out"
stream_err_file="$RUN_TMPDIR/load.err"
save_err_file="$RUN_TMPDIR/save.err"
comp_err_file="$RUN_TMPDIR/comp.err"
# Portable POSIX sh remote pipeline that propagates both decompressor and docker load exit codes without remote temp files.
REMOTE_GZIP_LOAD_CMD='sh -c '\''exec 4>&1; st=$( { { gzip -dc; printf "gz=%d\n" "$?" >&3; } | { docker load >&4; printf "dl=%d\n" "$?" >&3; }; } 3>&1 ); gz_rc=1; dl_rc=1; for tok in $st; do case "$tok" in gz=*) gz_rc=${tok#gz=} ;; dl=*) dl_rc=${tok#dl=} ;; esac; done; if [ "$dl_rc" -ne 0 ]; then exit "$dl_rc"; fi; if [ "$gz_rc" -ne 0 ]; then exit "$gz_rc"; fi; exit 0'\'''
REMOTE_ZSTD_LOAD_CMD='sh -c '\''exec 4>&1; st=$( { { zstd -dc; printf "dc=%d\n" "$?" >&3; } | { docker load >&4; printf "dl=%d\n" "$?" >&3; }; } 3>&1 ); dc_rc=1; dl_rc=1; for tok in $st; do case "$tok" in dc=*) dc_rc=${tok#dc=} ;; dl=*) dl_rc=${tok#dl=} ;; esac; done; if [ "$dl_rc" -ne 0 ]; then exit "$dl_rc"; fi; if [ "$dc_rc" -ne 0 ]; then exit "$dc_rc"; fi; exit 0'\'''
case "$SELECTED_COMPRESSOR" in
  zstd)
    LOCAL_COMP_CMD=(zstd -T0 -3 -q -c)
    LOCAL_COMP_ERR_CATEGORY="local_zstd_failed"
    REMOTE_LOAD_CMD="$REMOTE_ZSTD_LOAD_CMD"
    ;;
  pigz)
    LOCAL_COMP_CMD=(pigz -1)
    LOCAL_COMP_ERR_CATEGORY="local_pigz_failed"
    REMOTE_LOAD_CMD="$REMOTE_GZIP_LOAD_CMD"
    ;;
  *)
    LOCAL_COMP_CMD=(gzip -1)
    LOCAL_COMP_ERR_CATEGORY="local_gzip_failed"
    REMOTE_LOAD_CMD="$REMOTE_GZIP_LOAD_CMD"
    ;;
esac
set +e
if [ "$SAVE_HAS_PLATFORM" -eq 1 ]; then
  docker save --platform "$TARGET_PLATFORM" "${IMAGES[@]}" 2>"$save_err_file" | "${LOCAL_COMP_CMD[@]}" 2>"$comp_err_file" | run_ssh "$REMOTE_LOAD_CMD" >"$stream_out_file" 2>"$stream_err_file"
else
  docker save "${IMAGES[@]}" 2>"$save_err_file" | "${LOCAL_COMP_CMD[@]}" 2>"$comp_err_file" | run_ssh "$REMOTE_LOAD_CMD" >"$stream_out_file" 2>"$stream_err_file"
fi
pipe_rcs=("${PIPESTATUS[@]}")
set -e
save_rc=${pipe_rcs[0]:-1}
comp_rc=${pipe_rcs[1]:-1}
ssh_load_rc=${pipe_rcs[2]:-1}
if [ "$save_rc" -ne 0 ] || [ "$comp_rc" -ne 0 ] || [ "$ssh_load_rc" -ne 0 ]; then
  stream_err_raw=$(cat "$stream_err_file" 2>/dev/null || true)
  rm -f "$stream_out_file" "$stream_err_file" "$save_err_file" "$comp_err_file"
  if [ "$ssh_load_rc" -ne 0 ] && { [ "$save_rc" -eq 0 ] || [ "$save_rc" -eq 141 ]; } && { [ "$comp_rc" -eq 0 ] || [ "$comp_rc" -eq 141 ]; }; then
    stream_reason=$(classify_ssh_error "$stream_err_raw" "$ssh_load_rc" "load")
    echo "stream-images-ssh: streaming docker save/load pipeline failed for '$HOST' (category=$stream_reason, exit=$ssh_load_rc)" >&2
  elif [ "$comp_rc" -ne 0 ] && { [ "$save_rc" -eq 0 ] || [ "$save_rc" -eq 141 ]; }; then
    echo "stream-images-ssh: streaming docker save/load pipeline failed for '$HOST' (category=$LOCAL_COMP_ERR_CATEGORY, exit=$comp_rc)" >&2
  elif [ "$save_rc" -ne 0 ]; then
    echo "stream-images-ssh: streaming docker save/load pipeline failed for '$HOST' (category=local_docker_save_failed, exit=$save_rc)" >&2
  elif [ "$comp_rc" -ne 0 ]; then
    echo "stream-images-ssh: streaming docker save/load pipeline failed for '$HOST' (category=$LOCAL_COMP_ERR_CATEGORY, exit=$comp_rc)" >&2
  else
    stream_reason=$(classify_ssh_error "$stream_err_raw" "$ssh_load_rc" "load")
    echo "stream-images-ssh: streaming docker save/load pipeline failed for '$HOST' (category=$stream_reason, exit=$ssh_load_rc)" >&2
  fi
  exit 1
fi
rm -f "$stream_out_file" "$stream_err_file" "$save_err_file" "$comp_err_file"

REMOTE_INSPECT_FMT='{{.Architecture}}|{{if .RootFS}}{{range $i, $d := .RootFS.Layers}}{{if $i}},{{end}}{{$d}}{{end}}{{end}}'
idx=0
for img in "${IMAGES[@]}"; do
  quoted_img=$(posix_quote "$img")
  quoted_fmt=$(posix_quote "$REMOTE_INSPECT_FMT")
  post_out_file="$RUN_TMPDIR/post.out"
  post_err_file="$RUN_TMPDIR/post.err"
  post_rc=0
  if run_ssh "docker image inspect --format $quoted_fmt $quoted_img" >"$post_out_file" 2>"$post_err_file"; then
    post_rc=0
  else
    post_rc=$?
  fi
  if [ "$post_rc" -ne 0 ]; then
    post_err_raw=$(cat "$post_err_file" 2>/dev/null || true)
    rm -f "$post_out_file" "$post_err_file"
    post_reason=$(classify_ssh_error "$post_err_raw" "$post_rc")
    echo "stream-images-ssh: remote post-load docker image inspect failed for '$img' on '$HOST' (category=$post_reason, exit=$post_rc)" >&2
    exit 1
  fi
  rm -f "$post_err_file"
  if ! parse_single_record_file "$post_out_file" 0; then
    rm -f "$post_out_file"
    echo "stream-images-ssh: remote post-load verification failed for '$img' on '$HOST': malformed multi-line or whitespace-containing inspect output" >&2
    exit 1
  fi
  rm -f "$post_out_file"
  loaded_pair="$SINGLE_RECORD_VAL"
  case "$loaded_pair" in
    *"|"*"|"*)
      echo "stream-images-ssh: remote post-load verification failed for '$img' on '$HOST': malformed multi-line or whitespace-containing inspect output" >&2
      exit 1
      ;;
  esac
  loaded_raw=${loaded_pair%%|*}
  loaded_layers=${loaded_pair#*|}
  if [ "$loaded_pair" = "$loaded_raw" ]; then
    loaded_layers=""
  fi
  loaded_arch=""
  loaded_arch_display="missing"
  if [ -n "$loaded_raw" ]; then
    if loaded_arch=$(normalize_arch "$loaded_raw"); then
      loaded_arch_display="$loaded_arch"
    else
      loaded_arch=""
      loaded_arch_display="unrecognized"
    fi
  fi
  if [ "$loaded_arch" != "$TARGET_ARCH" ]; then
    echo "stream-images-ssh: remote post-load verification failed for '$img' on '$HOST': expected arch '$TARGET_ARCH', got '$loaded_arch_display'" >&2
    exit 1
  fi
  if ! is_valid_layers_csv "$loaded_layers"; then
    echo "stream-images-ssh: remote post-load verification failed for '$img' on '$HOST': missing or invalid RootFS.Layers digest identity" >&2
    exit 1
  fi
  expected_layers=${EXPECTED_LAYERS[$idx]}
  if [ "$loaded_layers" != "$expected_layers" ]; then
    echo "stream-images-ssh: remote post-load RootFS.Layers mismatch for '$img' on '$HOST'" >&2
    exit 1
  fi
  idx=$((idx + 1))
done

echo "==> verified ${#IMAGES[@]} $TARGET_PLATFORM image(s) loaded on '$HOST'"
