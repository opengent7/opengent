#!/usr/bin/env bash
# 卸载 OpenGent Node Agent（需求文档 §8.7"卸载"）。默认保留实例容器、卷与节点身份；
# --purge 同时删除节点身份与本机全部 OpenGent 实例（Docker 模式：容器、卷、网络；SSH 模式：实例单元、网络命名空间、
# 实例数据、展平的 Runtime 与实例用户），不可恢复。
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
  if command -v docker >/dev/null; then
    docker ps -aq --filter label=opengent.managed=true | xargs -r docker rm -f
    docker volume ls -q --filter label=opengent.managed=true | xargs -r docker volume rm -f
    docker network ls -q --filter label=opengent.managed=true | xargs -r docker network rm
  fi
  # SSH 模式（D-065）：实例单元、网络命名空间、实例用户与数据目录。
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
    # runtimes-unreferenced.json：展平 rootfs 回收记录的未引用起始时间（provider/systemd/rootfs_gc.go）。
    rm -rf "${DATA_DIR}/instances" "${DATA_DIR}/runtimes" "${DATA_DIR}/systemd-instances.json" \
      "${DATA_DIR}/runtimes-unreferenced.json" /var/lib/opengent-egress
    # 安装时为 SELinux 添加的 fcontext 规则（见 install-node.sh）。
    if command -v semanage >/dev/null && semanage fcontext -l -C 2>/dev/null | grep -qF "${DATA_DIR%/}/runtimes(/.*)?"; then
      semanage fcontext -d "${DATA_DIR%/}/runtimes(/.*)?" || true
    fi
  fi
  rm -rf "$STATE_DIR"
  echo "opengent-node removed together with all OpenGent instances on this host"
else
  echo "opengent-node removed; instances and ${STATE_DIR} were kept (use --purge to delete them)"
fi
