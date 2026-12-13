#!/usr/bin/env bash
# OpenGent Node Agent 安装脚本（Docker / SSH 模式），由 Admin Web / API 生成的安装命令调用：
#
#   curl -fsSL https://{domain}/install/node.sh | sudo bash -s -- \
#     --url https://{domain} --mode docker|ssh --enroll HOST:PORT --hub HOST:PORT \
#     --server-name NAME --ca-fingerprint HEX --token-file /root/opengent-node.token
#
# 幂等执行：已注册节点默认跳过注册（除非 --force），更新二进制并重启 systemd 服务。
# 容器型主机默认拒绝 Docker 模式；加 --allow-container-host 可继续并在安装后运行探测容器验证嵌套 Docker。
set -euo pipefail

URL="" MODE="docker" ENROLL="" HUB="" SERVER_NAME="" CA_FP="" TOKEN="" TOKEN_FILE="" DEVELOPMENT=0
BINARY="" FORCE=0 ALLOW_CONTAINER_HOST=0 STATE_DIR="/var/lib/opengent-node" SUBNET_POOL="" EGRESS_IMAGE=""
BIN_PATH="/usr/local/bin/opengent-node" UNIT="/etc/systemd/system/opengent-node.service"
MIN_DOCKER_MAJOR=28 MIN_DOCKER_API_MINOR=48 MIN_FREE_GB=20 MIN_SYSTEMD=245 DATA_DIR="/var/lib/opengent"

log()  { printf '\033[1;34m[opengent]\033[0m %s\n' "$*"; }
fail() { printf '\033[1;31m[opengent] error:\033[0m %s\n' "$*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    --url) URL="$2"; shift 2 ;;
    --mode) MODE="$2"; shift 2 ;;
    --enroll) ENROLL="$2"; shift 2 ;;
    --hub) HUB="$2"; shift 2 ;;
    --server-name) SERVER_NAME="$2"; shift 2 ;;
    --ca-fingerprint) CA_FP="$2"; shift 2 ;;
    --token) TOKEN="$2"; shift 2 ;;            # 向后兼容；新命令使用 --token-file 避免令牌暴露在进程参数中
    --token-file) TOKEN_FILE="$2"; shift 2 ;;
    --development) DEVELOPMENT=1; shift ;;
    --binary) BINARY="$2"; shift 2 ;;          # 本地离线二进制
    --subnet-pool) SUBNET_POOL="$2"; shift 2 ;;
    --state-dir) STATE_DIR="$2"; shift 2 ;;
    --egress-image) EGRESS_IMAGE="$2"; shift 2 ;;
    --data-dir) DATA_DIR="$2"; shift 2 ;;
    --force) FORCE=1; shift ;;
    --allow-container-host) ALLOW_CONTAINER_HOST=1; shift ;;
    -h|--help) sed -n '2,9p' "$0"; exit 0 ;;
    *) fail "unknown option: $1" ;;
  esac
done

[ "$(id -u)" -eq 0 ] || fail "must run as root (use sudo)"
[ "$(uname -s)" = "Linux" ] || fail "only Linux hosts are supported"
case "$MODE" in docker|ssh) ;; *) fail "unsupported mode '$MODE' (use --mode docker or --mode ssh)" ;; esac
command -v systemctl >/dev/null || fail "systemd is required"

validate_safe_arg() {
  local label=$1 val=$2
  case "$val" in
    *[[:space:]]*|*\"*|*\'*|*\\*) fail "${label} contains unsafe whitespace or quote characters" ;;
  esac
}
check_no_symlink_components() {
  local label=$1 path=$2 cur="" part
  local IFS=/
  for part in $path; do
    [ -n "$part" ] || continue
    cur="${cur}/${part}"
    [ ! -L "$cur" ] || fail "refusing symlink path component '${cur}' in ${label}: '${path}'"
  done
}
normalize_safe_dir() {
  local label=$1 raw=$2 norm="" probe="" suffix=""
  validate_safe_arg "$label" "$raw"
  case "$raw" in
    /*) ;;
    *) fail "${label} must be an absolute path: '${raw}'" ;;
  esac
  norm=$(printf '%s' "$raw" | sed -E 's#/+#/#g; s#/$##')
  [ -n "$norm" ] || norm="/"
  case "/${norm}/" in
    */./*|*/../*) fail "${label} must not contain '.' or '..' segments: '${raw}'" ;;
  esac
  check_no_symlink_components "$label" "$norm"
  probe="$norm"
  while [ ! -e "$probe" ] && [ "$probe" != "/" ]; do
    suffix="/$(basename "$probe")${suffix}"
    probe="$(dirname "$probe")"
  done
  if [ -e "$probe" ]; then
    command -v realpath >/dev/null 2>&1 || fail "realpath is required to validate ${label}: '${raw}'"
    probe=$(realpath "$probe") || fail "failed to resolve ${label}: '${raw}'"
    [ "$probe" = "/" ] && norm="${suffix:-/}" || norm="${probe}${suffix}"
  fi
  case "$norm" in
    ""|"/"|"/bin"|"/boot"|"/dev"|"/etc"|"/home"|"/lib"|"/lib64"|"/media"|"/mnt"|"/opt"|"/proc"|"/root"|"/run"|"/sbin"|"/srv"|"/sys"|"/tmp"|"/usr"|"/var"|"/var/lib"|"/var/log"|"/var/run")
      fail "refusing unsafe system directory for ${label}: '${raw}' (resolved '${norm}')"
      ;;
  esac
  printf '%s' "$norm"
}
is_opengent_state_dir() {
  local dir=$1 entries=""
  [ ! -e "$dir" ] && return 0
  [ -d "$dir" ] && [ ! -L "$dir" ] || return 1
  entries=$(ls -A "$dir") || return 1
  [ -z "$entries" ] && return 0
  # 严格匹配 nodeagent/state.go 真实节点身份文件（node.json 含 node_id，且不接受通用 ca.pem 单独充当凭证）。
  [ -f "${dir}/node.json" ] && grep -q '"node_id"' "${dir}/node.json" 2>/dev/null
}

# 在创建目录、写 SELinux fcontext 或安装二进制之前先完成全部参数、目录与注册凭据预检。
STATE_DIR=$(normalize_safe_dir "--state-dir" "$STATE_DIR")
DATA_DIR=$(normalize_safe_dir "--data-dir" "$DATA_DIR")
# 禁止 STATE_DIR 与 DATA_DIR 相同或互为父子目录，防止 --force 切换状态目录时误删 SSH 实例或 Runtime 数据。
case "${DATA_DIR}/" in
  "${STATE_DIR}/"*) fail "--data-dir (${DATA_DIR}) must not equal or be nested inside --state-dir (${STATE_DIR})" ;;
esac
case "${STATE_DIR}/" in
  "${DATA_DIR}/"*) fail "--state-dir (${STATE_DIR}) must not be nested inside --data-dir (${DATA_DIR})" ;;
esac
validate_safe_arg "BIN_PATH" "$BIN_PATH"
[ -z "${SUBNET_POOL:-}" ] || validate_safe_arg "--subnet-pool" "$SUBNET_POOL"
[ -z "${EGRESS_IMAGE:-}" ] || validate_safe_arg "--egress-image" "$EGRESS_IMAGE"
if [ "$FORCE" -eq 1 ]; then
  is_opengent_state_dir "$STATE_DIR" || fail "refusing --force wipe of ${STATE_DIR}: directory does not contain an OpenGent node.json identity"
fi

NEED_REGISTER=0
token_args=()
if [ ! -f "${STATE_DIR}/node.json" ] || [ "$FORCE" -eq 1 ]; then
  NEED_REGISTER=1
  for v in ENROLL HUB SERVER_NAME CA_FP; do
    [ -n "${!v}" ] || fail "--$(echo "$v" | tr '[:upper:]_' '[:lower:]-' | sed 's/ca-fp/ca-fingerprint/') is required"
  done
  if [ -n "$TOKEN_FILE" ]; then
    [ -z "$TOKEN" ] || fail "use only one of --token or --token-file"
    [ -f "$TOKEN_FILE" ] && [ ! -L "$TOKEN_FILE" ] && [ -r "$TOKEN_FILE" ] || fail "--token-file must be a readable regular file, not a symlink"
    token_mode="$(stat -c '%a' "$TOKEN_FILE")"
    [ "$token_mode" = "600" ] || [ "$token_mode" = "400" ] || fail "--token-file must have mode 0600 or 0400"
    token_size="$(stat -c '%s' "$TOKEN_FILE")"
    [ "$token_size" -le 4096 ] || fail "--token-file is too long (> 4096 bytes)"
    grep -q '[^[:space:]]' "$TOKEN_FILE" || fail "--token-file is empty"
    token_args=(--token-file "$TOKEN_FILE")
  else
    [ -n "$TOKEN" ] || fail "--token-file is required"
    token_bytes="$(printf '%s' "$TOKEN" | LC_ALL=C wc -c | tr -d '[:space:]')"
    [ "$token_bytes" -le 4096 ] || fail "--token is too long (> 4096 bytes)"
    printf '%s' "$TOKEN" | grep -q '[^[:space:]]' || fail "--token is empty"
    token_args=(--token "$TOKEN")
  fi
fi

if [ "$MODE" = "ssh" ]; then
  systemd_version="$(systemctl --version | awk 'NR == 1 { print $2 }')"
  [ "${systemd_version:-0}" -ge "$MIN_SYSTEMD" ] 2>/dev/null || fail "systemd >= ${MIN_SYSTEMD} is required (found ${systemd_version:-unknown})"
  [ -f /sys/fs/cgroup/cgroup.controllers ] || fail "cgroup v2 (unified hierarchy) is required for SSH mode"
  command -v unshare >/dev/null && { unshare --net true 2>/dev/null || fail "cannot create network namespaces on this host (container-based VPS without the required privileges?)"; }
  command -v docker >/dev/null && log "Docker is installed on this host; consider --mode docker for stronger isolation"
  mkdir -p "$DATA_DIR"
  free_gb="$(df -Pk "$DATA_DIR" | awk 'NR==2 {print int($4/1024/1024)}')"
  [ "${free_gb:-0}" -ge "$MIN_FREE_GB" ] || fail "at least ${MIN_FREE_GB} GiB free space is required under ${DATA_DIR} (found ${free_gb} GiB)"
  log "host checks passed: systemd ${systemd_version}, cgroup v2, ${free_gb} GiB free, virt=$(systemd-detect-virt 2>/dev/null || echo unknown)"
  # SELinux（Rocky/RHEL/Alma）下 systemd 拒执行默认的 var_lib_t（203/EXEC），将展平目录持久标为 bin_t。
  if command -v selinuxenabled >/dev/null && selinuxenabled; then
    command -v semanage >/dev/null || fail "SELinux is enabled: install semanage first (dnf install policycoreutils-python-utils)"
    mkdir -p "${DATA_DIR}/runtimes"
    rule="${DATA_DIR%/}/runtimes(/.*)?"
    semanage fcontext -a -t bin_t "$rule" 2>/dev/null || semanage fcontext -m -t bin_t "$rule"
    restorecon -R "${DATA_DIR}/runtimes"
    log "SELinux is enforcing: labeled ${DATA_DIR}/runtimes as bin_t"
  fi
fi
if [ "$MODE" = "docker" ]; then
# 路由实例主隔离边界依赖 nftables，缺失时尝试自动安装。
if ! command -v nft >/dev/null; then
  if command -v apt-get >/dev/null; then apt-get update -qq >/dev/null && apt-get install -y -q nftables >/dev/null
  elif command -v dnf >/dev/null; then dnf install -y -q nftables >/dev/null
  elif command -v yum >/dev/null; then yum install -y -q nftables >/dev/null
  fi
  command -v nft >/dev/null || fail "nft (nftables) is required for the host firewall; install the nftables package"
fi
command -v docker >/dev/null || fail "Docker Engine >= ${MIN_DOCKER_MAJOR} is required (https://docs.docker.com/engine/install/)"

# 容器型 VPS 默认拒绝 Docker 模式；--allow-container-host 改为警告并在安装后以探测容器验证。
virt="$(systemd-detect-virt 2>/dev/null || true)"
container_host=0
case "$virt" in
  openvz|lxc|lxc-libvirt|systemd-nspawn|docker|podman)
    [ "$ALLOW_CONTAINER_HOST" -eq 1 ] || fail "this host is a container-based VPS ($virt); Docker mode is not supported here, use SSH mode instead (or --allow-container-host if nested Docker is known to work)"
    container_host=1
    printf '\033[1;33m[opengent] warning:\033[0m %s\n' "this host is a container-based VPS ($virt); continuing because of --allow-container-host, a probe container will be run after the binary is installed" >&2 ;;
esac

docker_version="$(docker version --format '{{.Server.Version}}' 2>/dev/null)" || fail "cannot reach the Docker daemon; is it running?"
docker_major="${docker_version%%.*}"
[ "${docker_major:-0}" -ge "$MIN_DOCKER_MAJOR" ] 2>/dev/null || fail "Docker ${docker_version} is too old; >= ${MIN_DOCKER_MAJOR} is required"

# 路由实例网络依赖 GwPriority，要求 Docker Engine API >= 1.48。
docker_api_version="$(docker version --format '{{.Server.APIVersion}}' 2>/dev/null)" || fail "cannot read the Docker Engine API version"
IFS=. read -r docker_api_major docker_api_minor <<< "$docker_api_version"
[[ "$docker_api_major" =~ ^[0-9]+$ && "$docker_api_minor" =~ ^[0-9]+$ ]] || fail "invalid Docker Engine API version '${docker_api_version}'"
if [ "$docker_api_major" -lt 1 ] || { [ "$docker_api_major" -eq 1 ] && [ "$docker_api_minor" -lt "$MIN_DOCKER_API_MINOR" ]; }; then
  fail "Docker Engine API ${docker_api_version} is too old; >= 1.${MIN_DOCKER_API_MINOR} is required for routed instance networks"
fi

cgroup="$(docker info --format '{{.CgroupVersion}}' 2>/dev/null || true)"
[ "$cgroup" = "2" ] || fail "cgroup v2 is required (Docker reports cgroup version '${cgroup:-unknown}')"

docker_root="$(docker info --format '{{.DockerRootDir}}' 2>/dev/null || echo /var/lib/docker)"
free_gb="$(df -Pk "$docker_root" | awk 'NR==2 {print int($4/1024/1024)}')"
[ "${free_gb:-0}" -ge "$MIN_FREE_GB" ] || fail "at least ${MIN_FREE_GB} GiB free space is required under ${docker_root} (found ${free_gb} GiB)"

runtimes="$(docker info --format '{{range $k, $v := .Runtimes}}{{$k}} {{end}}' 2>/dev/null || true)"
log "host checks passed: docker ${docker_version}, cgroup v${cgroup}, ${free_gb} GiB free, virt=${virt:-unknown}, runtimes: ${runtimes:-runc}"
[ -e /dev/kvm ] && log "/dev/kvm is available"
fi

arch="$(uname -m)"
case "$arch" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) fail "unsupported architecture: $arch" ;;
esac
if [ -n "$BINARY" ]; then
  install -m 0755 "$BINARY" "$BIN_PATH"
else
  [ -n "$URL" ] || fail "--url is required to download opengent-node"
  command -v sha256sum >/dev/null || fail "sha256sum is required to verify the downloaded binary"
  case "$URL" in
    https://*) ;;
    http://localhost|http://localhost:*|http://127.0.0.1|http://127.0.0.1:*)
      [ "$DEVELOPMENT" -eq 1 ] || fail "HTTP localhost requires the explicit --development flag"
      ;;
    *) fail "--url must use HTTPS (HTTP is allowed only for explicit localhost development)" ;;
  esac
  tmp="$(mktemp)"
  checksum="${tmp}.sha256"
  trap 'rm -f "$tmp" "$checksum"' EXIT
  log "downloading opengent-node (${arch})"
  binary_url="${URL%/}/install/opengent-node-linux-${arch}"
  curl -fsSL --connect-timeout 15 --max-time 300 --retry 3 --retry-delay 2 --proto '=https,http' --proto-redir '=https' "$binary_url" -o "$tmp" || fail "download failed"
  curl -fsSL --connect-timeout 15 --max-time 60 --retry 3 --retry-delay 2 --proto '=https,http' --proto-redir '=https' "${binary_url}.sha256" -o "$checksum" || fail "download checksum failed"
  expected="$(awk 'NR == 1 { print $1 }' "$checksum")"
  case "$expected" in *[!0-9a-f]*|'') fail "download checksum is invalid" ;; esac
  [ "${#expected}" -eq 64 ] || fail "download checksum is invalid"
  actual="$(sha256sum "$tmp" | awk '{ print $1 }')"
  [ "$actual" = "$expected" ] || fail "download checksum mismatch"
  install -m 0755 "$tmp" "$BIN_PATH"
fi
log "installed $("$BIN_PATH" version)"

# 将已装二进制导入为临时镜像，无外部依赖地验证嵌套容器、资源限制、网桥与 nftables。
probe_container_host() {
  local dir tag="opengent-node-probe:install" net="opengent-node-probe" rc=0
  dir="$(mktemp -d)"
  cp "$BIN_PATH" "$dir/opengent-node"
  docker network rm "$net" >/dev/null 2>&1 || true
  if ! tar -C "$dir" -cf - opengent-node | docker import - "$tag" >/dev/null; then
    rc=1; log "probe: docker import failed"
  elif ! docker network create "$net" >/dev/null; then
    rc=1; log "probe: cannot create a bridge network"
  elif ! docker run --rm --network "$net" --memory 64m --cpus 0.5 --pids-limit 32 "$tag" /opengent-node version >/dev/null; then
    rc=1; log "probe: cannot run a container with resource limits"
  elif ! { nft add table inet opengent_probe && nft delete table inet opengent_probe; }; then
    rc=1; log "probe: cannot manage nftables tables"
  fi
  docker network rm "$net" >/dev/null 2>&1 || true
  docker image rm -f "$tag" >/dev/null 2>&1 || true
  rm -rf "$dir"
  return "$rc"
}
if [ "$MODE" = "docker" ] && [ "$container_host" -eq 1 ]; then
  probe_container_host || fail "nested Docker does not work on this container-based host ($virt); use SSH mode instead"
  log "probe container ran on this container-based host ($virt)"
fi

backup_dir=""
unit_backup=""
rollback_force_swap() {
  local reason="$1"
  set +e
  if [ -n "$backup_dir" ] && [ -d "$backup_dir" ]; then
    local failed_dir unit_restore_err="" n=0
    if failed_dir="$(mktemp -d "${STATE_DIR}.failed.XXXXXX" 2>/dev/null)"; then
      rmdir "$failed_dir" 2>/dev/null || true
    else
      # 磁盘/inode 耗尽导致 mktemp 失败时挑选尚不存在的确定性同级路径，绝不覆盖或嵌入已有目录。
      failed_dir="${STATE_DIR}.failed.$$"
      while [ -e "$failed_dir" ] || [ -L "$failed_dir" ]; do
        n=$((n + 1))
        failed_dir="${STATE_DIR}.failed.$$.${n}"
      done
    fi
    if [ ! -e "$failed_dir" ] && [ ! -L "$failed_dir" ] && mv "$STATE_DIR" "$failed_dir" && mv "$backup_dir" "$STATE_DIR"; then
      rm -rf "$failed_dir"
      if [ -n "$unit_backup" ]; then
        if [ ! -f "$unit_backup" ]; then
          unit_restore_err="expected unit backup ${unit_backup} is missing"
        elif ! mv -f "$unit_backup" "$UNIT"; then
          unit_restore_err="failed to restore ${UNIT} from ${unit_backup}"
        elif ! systemctl daemon-reload >/dev/null 2>&1; then
          unit_restore_err="systemctl daemon-reload failed after restoring ${UNIT}"
        fi
      fi
      if [ -n "$unit_restore_err" ]; then
        fail "CRITICAL: ${reason}; restored previous identity in ${STATE_DIR}, BUT ${unit_restore_err}; service may remain DOWN or run mismatched unit config (see: journalctl -u opengent-node -n 50)"
      fi
      if systemctl restart opengent-node >/dev/null 2>&1 && { sleep 2; systemctl is-active --quiet opengent-node; }; then
        fail "${reason}; rolled back previous identity and restarted opengent-node (see: journalctl -u opengent-node -n 50)"
      fi
      fail "CRITICAL: ${reason}; restored previous identity in ${STATE_DIR}, BUT opengent-node failed to restart and remains DOWN (see: journalctl -u opengent-node -n 50)"
    fi
    fail "CRITICAL: ${reason}; automatic rollback failed, previous identity preserved at ${backup_dir}"
  fi
  fail "${reason}; see: journalctl -u opengent-node -n 50"
}

if [ "$NEED_REGISTER" -eq 0 ]; then
  log "node is already registered (${STATE_DIR}/node.json); use --force to register again"
else
  if [ "$FORCE" -eq 1 ] && [ -d "$STATE_DIR" ]; then
    is_opengent_state_dir "$STATE_DIR" || fail "refusing --force wipe of ${STATE_DIR}: directory does not contain an OpenGent node.json identity"
    # 先向同级临时目录完成新注册，再停掉旧守护进程并以同文件系统目录切换；保留备份直至新服务启动验证通过后才清理。
    mkdir -p "$(dirname "$STATE_DIR")"
    stage_dir="$(mktemp -d "${STATE_DIR}.stage.XXXXXX")"
    chmod 0700 "$stage_dir"
    if ! "$BIN_PATH" register --enroll "$ENROLL" --hub "$HUB" --server-name "$SERVER_NAME" \
      --ca-fingerprint "$CA_FP" "${token_args[@]}" --state-dir "$stage_dir" --mode "$MODE" --data-dir "$DATA_DIR"; then
      rm -rf "$stage_dir"
      fail "node re-registration failed; existing node identity in ${STATE_DIR} was preserved"
    fi
    if systemctl list-unit-files opengent-node.service >/dev/null 2>&1 || [ -f "$UNIT" ]; then
      if ! systemctl stop opengent-node; then
        rm -rf "$stage_dir"
        fail "failed to stop running opengent-node before swapping identity; existing node identity in ${STATE_DIR} was preserved"
      fi
      stop_state="$(systemctl show -p ActiveState --value opengent-node 2>/dev/null || true)"
      if [ "$stop_state" != "inactive" ] && [ "$stop_state" != "failed" ]; then
        rm -rf "$stage_dir"
        fail "opengent-node state is '${stop_state:-unknown}' after stop; existing node identity in ${STATE_DIR} was preserved"
      fi
    fi
    if [ -f "$UNIT" ]; then
      unit_backup="$(mktemp "${UNIT}.bak.XXXXXX")"
      if ! cp -p "$UNIT" "$unit_backup"; then
        rm -f "$unit_backup"
        rm -rf "$stage_dir"
        fail "failed to back up ${UNIT}; existing node identity in ${STATE_DIR} was preserved"
      fi
    fi
    backup_dir="$(mktemp -d "${STATE_DIR}.bak.XXXXXX")"
    rmdir "$backup_dir"
    if ! mv "$STATE_DIR" "$backup_dir"; then
      [ -n "$unit_backup" ] && rm -f "$unit_backup"
      rm -rf "$stage_dir"
      fail "failed to back up ${STATE_DIR}; existing node identity was preserved"
    fi
    if ! mv "$stage_dir" "$STATE_DIR"; then
      if mv "$backup_dir" "$STATE_DIR"; then
        [ -n "$unit_backup" ] && rm -f "$unit_backup"
        rm -rf "$stage_dir"
        fail "failed to activate new node identity in ${STATE_DIR}; restored previous identity"
      fi
      fail "CRITICAL: failed to activate ${stage_dir} and failed to restore ${backup_dir} back to ${STATE_DIR}; manual recovery required from ${backup_dir}"
    fi
  else
    "$BIN_PATH" register --enroll "$ENROLL" --hub "$HUB" --server-name "$SERVER_NAME" \
      --ca-fingerprint "$CA_FP" "${token_args[@]}" --state-dir "$STATE_DIR" --mode "$MODE" --data-dir "$DATA_DIR"
  fi
fi
chmod 0700 "$STATE_DIR" || rollback_force_swap "failed to set permissions on ${STATE_DIR}"

if [ "$MODE" = "ssh" ]; then
cat > "$UNIT" <<UNIT || rollback_force_swap "failed to write ${UNIT}"
[Unit]
Description=OpenGent Node Agent (SSH mode)
Documentation=https://github.com/opengent7/opengent
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=${BIN_PATH} run --mode ssh --state-dir ${STATE_DIR} --data-dir ${DATA_DIR}
Restart=always
RestartSec=5
# 仅终止 Node Agent，不影响独立管理的实例单元。
KillMode=process
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
UNIT
else
cat > "$UNIT" <<UNIT || rollback_force_swap "failed to write ${UNIT}"
[Unit]
Description=OpenGent Node Agent
Documentation=https://github.com/opengent7/opengent
After=network-online.target docker.service
Wants=network-online.target
Requires=docker.service

[Service]
ExecStart=${BIN_PATH} run --state-dir ${STATE_DIR}${SUBNET_POOL:+ --subnet-pool ${SUBNET_POOL}}${EGRESS_IMAGE:+ --egress-image ${EGRESS_IMAGE}}
Restart=always
RestartSec=5
# 仅终止 Node Agent，不影响 Docker 托管的实例容器。
KillMode=process
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
UNIT
fi
systemctl daemon-reload || rollback_force_swap "systemctl daemon-reload failed"
systemctl enable opengent-node >/dev/null || rollback_force_swap "systemctl enable opengent-node failed"
if ! systemctl restart opengent-node || ! { sleep 2; systemctl is-active --quiet opengent-node; }; then
  rollback_force_swap "opengent-node failed to start with new identity"
fi
if [ -n "$backup_dir" ] && [ -d "$backup_dir" ]; then
  rm -rf "$backup_dir"
fi
if [ -n "$unit_backup" ] && [ -f "$unit_backup" ]; then
  rm -f "$unit_backup"
fi
log "opengent-node is running; it will appear as Ready in the console shortly"
