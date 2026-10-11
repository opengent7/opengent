#!/usr/bin/env bash
# 卸载 OpenGent Node Agent（需求文档 §8.7"卸载"）。默认保留实例容器、卷与节点身份；
# --purge 同时删除节点身份与本机全部 OpenGent 实例（容器、卷、网络），不可恢复。
set -euo pipefail
PURGE=0 STATE_DIR="/var/lib/opengent-node"
while [ $# -gt 0 ]; do
  case "$1" in
    --purge) PURGE=1; shift ;;
    --state-dir) STATE_DIR="$2"; shift 2 ;;
    *) echo "unknown option: $1" >&2; exit 1 ;;
  esac
done
[ "$(id -u)" -eq 0 ] || { echo "must run as root" >&2; exit 1; }
systemctl disable --now opengent-node 2>/dev/null || true
rm -f /etc/systemd/system/opengent-node.service /usr/local/bin/opengent-node
systemctl daemon-reload
if [ "$PURGE" -eq 1 ]; then
  docker ps -aq --filter label=opengent.managed=true | xargs -r docker rm -f
  docker volume ls -q --filter label=opengent.managed=true | xargs -r docker volume rm -f
  docker network ls -q --filter label=opengent.managed=true | xargs -r docker network rm
  rm -rf "$STATE_DIR"
  echo "opengent-node removed together with all OpenGent instances on this host"
else
  echo "opengent-node removed; instances and ${STATE_DIR} were kept (use --purge to delete them)"
fi
