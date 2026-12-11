#!/usr/bin/env bash
# 卸载 OpenGent Node Agent。默认保留实例与节点身份；--purge 同时删除节点身份与本机全部托管实例（不可恢复）。
set -euo pipefail
PURGE=0 STATE_DIR="/var/lib/opengent-node" DATA_DIR="/var/lib/opengent"
while [ $# -gt 0 ]; do
  case "$1" in
    --purge) PURGE=1; shift ;;
    --state-dir) STATE_DIR="$2"; shift 2 ;;
    --data-dir) DATA_DIR="$2"; shift 2 ;;
    *) echo "unknown option: $1" >&2; exit 1 ;;
  esac
done
[ "$(id -u)" -eq 0 ] || { echo "must run as root" >&2; exit 1; }
systemctl disable --now opengent-node 2>/dev/null || true
rm -f /etc/systemd/system/opengent-node.service /usr/local/bin/opengent-node
systemctl daemon-reload
if [ "$PURGE" -eq 1 ]; then
  for pair in "STATE_DIR:$STATE_DIR" "DATA_DIR:$DATA_DIR"; do
    label="${pair%%:*}"
    val="${pair#*:}"
    case "$val" in
      ""|"/"|"/var"|"/var/lib"|"/etc"|"/usr"|"/root"|"/home"|*[[:space:]]*)
        echo "refusing unsafe ${label}: '${val}'" >&2
        exit 1
        ;;
      /*) ;;
      *) echo "${label} must be an absolute path: '${val}'" >&2; exit 1 ;;
    esac
  done
  if command -v docker >/dev/null && docker info >/dev/null 2>&1; then
    docker ps -aq --filter label=opengent.managed=true | xargs -r docker rm -f || true
    docker volume ls -q --filter label=opengent.managed=true | xargs -r docker volume rm -f || true
    docker network ls -q --filter label=opengent.managed=true | xargs -r docker network rm || true
  fi
  if command -v nft >/dev/null; then
    nft delete table inet opengent 2>/dev/null || true
  fi
  # SSH 模式实例资源清理
  for unit in /etc/systemd/system/opengent-instance-*.service; do
    [ -e "$unit" ] || continue
    systemctl stop "$(basename "$unit")" 2>/dev/null || true
    rm -f "$unit"
  done
  systemctl daemon-reload
  for ns in /run/netns/opengent-*; do
    [ -e "$ns" ] || continue
    umount "$ns" 2>/dev/null || true
    rm -f "$ns"
  done
  if [ -f "${DATA_DIR}/systemd-instances.json" ]; then
    getent passwd | awk -F: '$1 ~ /^og-[a-z0-9]+(-rt)?$/ && $3 >= 200000 {print $1}' | xargs -r -n1 userdel 2>/dev/null || true
    rm -rf "${DATA_DIR}/instances" "${DATA_DIR}/runtimes" "${DATA_DIR}/systemd-instances.json" \
      "${DATA_DIR}/runtimes-unreferenced.json"
    # 清理安装时添加的 SELinux fcontext 规则。
    if command -v semanage >/dev/null && semanage fcontext -l -C 2>/dev/null | grep -qF "${DATA_DIR%/}/runtimes(/.*)?"; then
      semanage fcontext -d "${DATA_DIR%/}/runtimes(/.*)?" || true
    fi
  fi
  rm -rf /var/lib/opengent-egress "$STATE_DIR"
  echo "opengent-node removed together with all OpenGent instances on this host"
else
  echo "opengent-node removed; instances and ${STATE_DIR} were kept (use --purge to delete them)"
fi
