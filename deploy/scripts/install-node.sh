#!/usr/bin/env bash
# OpenGent Node Agent 安装脚本（Docker 模式与 SSH 模式，需求文档 §8.4.1、§8.5.2）。由 Admin Web / API 生成的安装命令调用：
#
#   curl -fsSL https://{domain}/install/node.sh | sudo bash -s -- \
#     --url https://{domain} --mode docker|ssh --enroll HOST:PORT --hub HOST:PORT \
#     --server-name NAME --ca-fingerprint HEX --token-file /root/opengent-node.token
#
# 步骤：环境检查 → 下载 opengent-node → 用一次性令牌注册（换取 mTLS 证书）→ 安装并启动 systemd 服务。
# 重复执行是安全的：已注册的节点不会重复注册（除非 --force），服务会被更新并重启。
# 容器型主机（systemd-detect-virt 为 lxc / openvz 等）默认拒绝 Docker 模式；确认嵌套 Docker 可用（例如 OrbStack 的 Linux 机器）时
# 加 --allow-container-host，脚本改为警告，并在安装二进制后实际运行一个探测容器，失败时仍然拒绝。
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
    --token) TOKEN="$2"; shift 2 ;; # 向后兼容；新安装命令使用 --token-file，避免令牌出现在进程参数中。
    --token-file) TOKEN_FILE="$2"; shift 2 ;;
    --development) DEVELOPMENT=1; shift ;;
    --binary) BINARY="$2"; shift 2 ;;          # 使用本地已有的 opengent-node（离线安装）
    --subnet-pool) SUBNET_POOL="$2"; shift 2 ;; # 租户网络地址池，避免与宿主机所在网段冲突（例如 10.213.0.0/16）
    --state-dir) STATE_DIR="$2"; shift 2 ;;
    --egress-image) EGRESS_IMAGE="$2"; shift 2 ;; # 出站代理镜像（需求文档 §8.6.7），节点需要能拉取
    --data-dir) DATA_DIR="$2"; shift 2 ;;      # SSH 模式：Runtime 镜像与实例数据目录
    --force) FORCE=1; shift ;;                 # 已注册时重新注册（需要新的令牌）
    --allow-container-host) ALLOW_CONTAINER_HOST=1; shift ;; # 容器型主机上仍以 Docker 模式安装（管理员确认，需通过探测）
    -h|--help) sed -n '2,11p' "$0"; exit 0 ;;
    *) fail "unknown option: $1" ;;
  esac
done

# ---------- 环境检查 ----------
[ "$(id -u)" -eq 0 ] || fail "must run as root (use sudo)"
[ "$(uname -s)" = "Linux" ] || fail "only Linux hosts are supported"
case "$MODE" in docker|ssh) ;; *) fail "unsupported mode '$MODE' (use --mode docker or --mode ssh)" ;; esac
command -v systemctl >/dev/null || fail "systemd is required"

# ---------- SSH 模式的环境检查（D-065：实例是 systemd 单元，各自在独立的网络命名空间中）----------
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
  # SELinux（Rocky / RHEL / Alma 等）：systemd 只执行可执行类型的文件，/var/lib 下默认的 var_lib_t 会让实例单元
  # 以 203/EXEC 失败。把 Runtime 镜像的展平目录标为 bin_t（持久的 fcontext 规则，之后新展平的镜像继承该标签）；
  # 由 bin_t 启动的实例单元与普通系统服务一样不受限制，家目录与工作区保持原有标签。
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
# 路由实例的主隔离边界（nftables 表 inet opengent）需要 nft；缺少时尝试用系统包管理器安装。
if ! command -v nft >/dev/null; then
  if command -v apt-get >/dev/null; then apt-get install -y -q nftables >/dev/null
  elif command -v dnf >/dev/null; then dnf install -y -q nftables >/dev/null
  elif command -v yum >/dev/null; then yum install -y -q nftables >/dev/null
  fi
  command -v nft >/dev/null || fail "nft (nftables) is required for the host firewall; install the nftables package"
fi
command -v docker >/dev/null || fail "Docker Engine >= ${MIN_DOCKER_MAJOR} is required (https://docs.docker.com/engine/install/)"

# 容器型 VPS（OpenVZ / LXC）通常无法可靠运行嵌套容器与沙箱运行时，默认拒绝并建议 SSH 模式（需求文档 §8.4.1）。
# 有的容器型主机能正常运行嵌套 Docker（例如 OrbStack 的 Linux 机器也报告 lxc）：管理员加 --allow-container-host 后改为警告，
# 并在下面的检查之后运行探测容器（probe_container_host），探测失败时仍然拒绝。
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

# 默认路由模式需要 GwPriority；确认服务端 API 能力，Node Agent 还会检查实际协商版本。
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

# ---------- 安装二进制 ----------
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
  curl -fsSL --proto '=https,http' --proto-redir '=https' "$binary_url" -o "$tmp" || fail "download failed"
  curl -fsSL --proto '=https,http' --proto-redir '=https' "${binary_url}.sha256" -o "$checksum" || fail "download checksum failed"
  expected="$(awk 'NR == 1 { print $1 }' "$checksum")"
  case "$expected" in *[!0-9a-f]*|'') fail "download checksum is invalid" ;; esac
  [ "${#expected}" -eq 64 ] || fail "download checksum is invalid"
  actual="$(sha256sum "$tmp" | awk '{ print $1 }')"
  [ "$actual" = "$expected" ] || fail "download checksum mismatch"
  install -m 0755 "$tmp" "$BIN_PATH"
fi
log "installed $("$BIN_PATH" version)"

# ---------- 容器型主机的探测（--allow-container-host）----------
# 不依赖任何镜像：把刚安装的静态二进制导入为临时镜像，在新建的网桥网络上带内存 / CPU / 进程数限制运行它，覆盖嵌套 Docker 常见的
# 失败点（存储驱动、cgroup 委派、命名空间、网桥与防火墙规则）；再确认能创建与删除 nftables 表（实例网络的主隔离边界）。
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

# ---------- 注册 ----------
if [ -f "${STATE_DIR}/node.json" ] && [ "$FORCE" -ne 1 ]; then
  log "node is already registered (${STATE_DIR}/node.json); use --force to register again"
else
  for v in ENROLL HUB SERVER_NAME CA_FP; do
    [ -n "${!v}" ] || fail "--$(echo "$v" | tr '[:upper:]_' '[:lower:]-' | sed 's/ca-fp/ca-fingerprint/') is required"
  done
  if [ -n "$TOKEN_FILE" ]; then
    [ -z "$TOKEN" ] || fail "use only one of --token or --token-file"
    [ -f "$TOKEN_FILE" ] && [ ! -L "$TOKEN_FILE" ] || fail "--token-file must be a regular file, not a symlink"
    token_mode="$(stat -c '%a' "$TOKEN_FILE")"
    [ "$token_mode" = "600" ] || [ "$token_mode" = "400" ] || fail "--token-file must have mode 0600 or 0400"
    token_args=(--token-file "$TOKEN_FILE")
  else
    [ -n "$TOKEN" ] || fail "--token-file is required"
    token_args=(--token "$TOKEN")
  fi
  [ "$FORCE" -eq 1 ] && rm -rf "${STATE_DIR}"
  "$BIN_PATH" register --enroll "$ENROLL" --hub "$HUB" --server-name "$SERVER_NAME" \
    --ca-fingerprint "$CA_FP" "${token_args[@]}" --state-dir "$STATE_DIR" --mode "$MODE" --data-dir "$DATA_DIR"
fi
chmod 0700 "$STATE_DIR"

# ---------- systemd 服务 ----------
if [ "$MODE" = "ssh" ]; then
cat > "$UNIT" <<UNIT
[Unit]
Description=OpenGent Node Agent (SSH mode)
Documentation=https://github.com/opengent7/opengent
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=${BIN_PATH} run --mode ssh --state-dir ${STATE_DIR} --data-dir ${DATA_DIR}
Restart=always
RestartSec=5
# 只终止 Node Agent 进程：实例是独立的 systemd 单元，Node Agent 重启后恢复它们的出站入口。
KillMode=process
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
UNIT
else
cat > "$UNIT" <<UNIT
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
# 只终止 Node Agent 进程；实例容器由 Docker 独立管理，路由实例由控制面对账恢复。
KillMode=process
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
UNIT
fi
systemctl daemon-reload
systemctl enable opengent-node >/dev/null
systemctl restart opengent-node
sleep 2
systemctl is-active --quiet opengent-node || fail "opengent-node failed to start; see: journalctl -u opengent-node -n 50"
log "opengent-node is running; it will appear as Ready in the console shortly"
