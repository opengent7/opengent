#!/usr/bin/env bash
# 卸载 OpenGent Node Agent。默认保留实例与节点身份；--purge 同时删除节点身份与本机全部托管实例（不可恢复）。
set -euo pipefail
PURGE=0 STATE_DIR="/var/lib/opengent-node" DATA_DIR="/var/lib/opengent"
UNIT="/etc/systemd/system/opengent-node.service"
BIN_PATH="/usr/local/bin/opengent-node"
while [ $# -gt 0 ]; do
  case "$1" in
    --purge) PURGE=1; shift ;;
    --state-dir) STATE_DIR="$2"; shift 2 ;;
    --data-dir) DATA_DIR="$2"; shift 2 ;;
    *) echo "unknown option: $1" >&2; exit 1 ;;
  esac
done
[ "$(id -u)" -eq 0 ] || { echo "must run as root" >&2; exit 1; }

check_no_symlink_components() {
  local label=$1 path=$2 cur="" part
  local IFS=/
  for part in $path; do
    [ -n "$part" ] || continue
    cur="${cur}/${part}"
    if [ -L "$cur" ]; then
      echo "refusing symlink path component '${cur}' in ${label}: '${path}'" >&2
      exit 1
    fi
  done
}

normalize_safe_dir() {
  local label=$1 raw=$2 norm="" probe="" suffix=""
  case "$raw" in
    *[[:space:]]*|*\"*|*\'*|*\\*)
      echo "refusing unsafe ${label}: '${raw}'" >&2
      exit 1
      ;;
    /*) ;;
    *)
      echo "${label} must be an absolute path: '${raw}'" >&2
      exit 1
      ;;
  esac
  norm=$(printf '%s' "$raw" | sed -E 's#/+#/#g; s#/$##')
  [ -n "$norm" ] || norm="/"
  case "/${norm}/" in
    */./*|*/../*)
      echo "refusing non-normalized ${label}: '${raw}'" >&2
      exit 1
      ;;
  esac
  check_no_symlink_components "$label" "$norm"
  probe="$norm"
  while [ ! -e "$probe" ] && [ "$probe" != "/" ]; do
    suffix="/$(basename "$probe")${suffix}"
    probe="$(dirname "$probe")"
  done
  if [ -e "$probe" ]; then
    command -v realpath >/dev/null 2>&1 || { echo "realpath is required to validate ${label}: '${raw}'" >&2; exit 1; }
    probe=$(realpath "$probe") || { echo "failed to resolve ${label}: '${raw}'" >&2; exit 1; }
    [ "$probe" = "/" ] && norm="${suffix:-/}" || norm="${probe}${suffix}"
  fi
  case "$norm" in
    ""|"/"|"/bin"|"/boot"|"/dev"|"/etc"|"/home"|"/lib"|"/lib64"|"/media"|"/mnt"|"/opt"|"/proc"|"/root"|"/run"|"/sbin"|"/srv"|"/sys"|"/tmp"|"/usr"|"/var"|"/var/lib"|"/var/log"|"/var/run")
      echo "refusing unsafe system directory for ${label}: '${raw}' (resolved '${norm}')" >&2
      exit 1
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
  # 严格匹配 nodeagent/state.go 真实节点身份文件（node.json 含 node_id），不以通用 ca.pem 放行。
  [ -f "${dir}/node.json" ] && grep -q '"node_id"' "${dir}/node.json" 2>/dev/null
}

# 在停止服务或删除任何二进制之前先完成全部目录合法性校验与运行模式识别。
STATE_DIR=$(normalize_safe_dir "--state-dir" "$STATE_DIR")
DATA_DIR=$(normalize_safe_dir "--data-dir" "$DATA_DIR")
if [ "$PURGE" -eq 1 ] && ! is_opengent_state_dir "$STATE_DIR"; then
  echo "refusing to purge ${STATE_DIR}: directory does not contain an OpenGent node.json identity" >&2
  exit 1
fi

# 读取 systemd 实际生效配置（含 drop-in 覆盖），严格按 server/cmd/node/main.go 的 Go flag.FlagSet 语义解析 ExecStart=：
# - 处理注释、行续接、空 ExecStart= 重置、单/双短横线（-mode / --mode / -mode= / --mode=）、遇首个位置参数或 -- 立即停止解析；
# - 识别 opengent-node run 全部已知选项；遇引号/变量/未知选项/非 run 子命令一律 fail-closed 为 unknown（强制执行 Docker 核验）。
parse_unit_mode() {
  awk '
    function is_valid_go_bool(v) {
      return (v == "1" || v == "0" || v == "t" || v == "f" || v == "T" || v == "F" ||
              v == "true" || v == "false" || v == "TRUE" || v == "FALSE" || v == "True" || v == "False")
    }
    function is_valid_go_duration(v,    s, seg, num, unit, mult, total, dot, intpart) {
      if (v == "0" || v == "+0" || v == "-0") return 1
      if (v !~ /^[+-]?(([0-9]+(\.[0-9]*)?|\.[0-9]+)(ns|us|ms|s|m|h|µs|μs))+$/) return 0
      s = v
      sub(/^[+-]/, "", s)
      total = 0
      # 按段累加并保守限制在 1e15 ns（~11.5 天，远低于 int64 上限 9.22e18 ns 且在 IEEE-754 53 位精确整数范围内），
      # 任何接近或超出 Go time.Duration int64 范围的超大值均 fail-closed 返回无效（触发 Docker 核验）。
      while (s != "") {
        if (!match(s, /^([0-9]+(\.[0-9]*)?|\.[0-9]+)(ns|us|ms|s|m|h|µs|μs)/)) return 0
        seg = substr(s, 1, RLENGTH)
        s = substr(s, RLENGTH + 1)
        match(seg, /(ns|us|ms|s|m|h|µs|μs)$/)
        num = substr(seg, 1, RSTART - 1)
        unit = substr(seg, RSTART)
        dot = index(num, ".")
        intpart = dot > 0 ? substr(num, 1, dot - 1) : num
        sub(/^0+/, "", intpart)
        if (length(intpart) > 15) return 0
        if (unit == "ns") mult = 1
        else if (unit == "us" || unit == "µs" || unit == "μs") mult = 1000
        else if (unit == "ms") mult = 1000000
        else if (unit == "s") mult = 1000000000
        else if (unit == "m") mult = 60000000000
        else if (unit == "h") mult = 3600000000000
        else return 0
        if ((num + 0) * mult > 1000000000000000) return 0
        total += (num + 0) * mult
        if (total > 1000000000000000) return 0
      }
      return 1
    }
    BEGIN {
      all_ssh = 1
      section = ""
      # 与 server/cmd/node/main.go case "run" 的 FlagSet 保持严格一致。
      val_flags["state-dir"] = 1
      val_flags["subnet-pool"] = 1
      val_flags["egress"] = 1
      val_flags["egress-image"] = 1
      val_flags["egress-dir"] = 1
      val_flags["host-firewall"] = 1
      val_flags["egress-volume"] = 1
      val_flags["mode"] = 1
      val_flags["data-dir"] = 1
      val_flags["buildkit-image"] = 1
      val_flags["trivy-image"] = 1
      val_flags["scope"] = 1
      val_flags["agent-package-dir"] = 1
      val_flags["agent-package-volume"] = 1
      val_flags["agent-package-connect-timeout"] = 1
      val_flags["agent-package-header-timeout"] = 1
      val_flags["insecure-registries"] = 1
      dur_flags["agent-package-connect-timeout"] = 1
      dur_flags["agent-package-header-timeout"] = 1
      bool_flags["agent-package-reverify"] = 1
    }
    /^[[:space:]]*[#;]/ { next }
    {
      if (cont != "") {
        $0 = cont " " $0
        cont = ""
      }
      if (sub(/\\[[:space:]]*$/, "")) {
        cont = $0
        next
      }
    }
    # systemd 仅在 [Service] 区段解析 ExecStart=；忽略 [Unit]/[Install] 等其它区段。
    /^[[:space:]]*\[[^]]+\][[:space:]]*$/ {
      sec = $0
      sub(/^[[:space:]]*\[/, "", sec)
      sub(/\][[:space:]]*$/, "", sec)
      section = sec
      next
    }
    section == "Service" && /^[[:space:]]*ExecStart[[:space:]]*=/ {
      line = $0
      sub(/^[[:space:]]*ExecStart[[:space:]]*=[[:space:]]*/, "", line)
      if (line == "") {
        seen = 0
        all_ssh = 1
        last_mode = ""
        next
      }
      seen++
      # 含引号、反斜杠转义或 systemd 环境变量展开时无法静态保证解析与实际一致，fail-closed 为 unknown。
      if (line ~ /["'\''\\$]/) {
        all_ssh = 0
        last_mode = "unknown"
        next
      }
      n = split(line, tok, /[[:space:]]+/)
      if (n < 2 || tok[2] != "run") {
        all_ssh = 0
        last_mode = "unknown"
        next
      }
      cur = "default"
      for (i = 3; i <= n; i++) {
        t = tok[i]
        if (t == "--" || t == "-" || substr(t, 1, 1) != "-") {
          # Go flag 包在遇到 -- 或首个非选项位置参数时立刻停止解析后续参数。
          break
        }
        # Go flag 接受 1 个或 2 个前导短横线（---x 非法）。
        if (substr(t, 1, 3) == "---") {
          cur = "unknown"
          break
        }
        arg = substr(t, 1, 2) == "--" ? substr(t, 3) : substr(t, 2)
        eq = index(arg, "=")
        if (eq > 0) {
          fname = substr(arg, 1, eq - 1)
          fval = substr(arg, eq + 1)
          if (fname == "mode") {
            cur = fval
          } else if (fname in bool_flags) {
            if (!is_valid_go_bool(fval)) {
              cur = "unknown"
              break
            }
          } else if (fname in dur_flags) {
            if (!is_valid_go_duration(fval)) {
              cur = "unknown"
              break
            }
          } else if (!(fname in val_flags)) {
            cur = "unknown"
            break
          }
        } else {
          fname = arg
          if (fname in bool_flags) {
            continue
          } else if (fname in val_flags) {
            if (i >= n) {
              cur = "unknown"
              break
            }
            fval = tok[++i]
            if (fname in dur_flags && !is_valid_go_duration(fval)) {
              cur = "unknown"
              break
            }
            if (fname == "mode") {
              cur = fval
            }
          } else {
            cur = "unknown"
            break
          }
        }
      }
      last_mode = cur
      if (cur != "ssh") {
        all_ssh = 0
      }
    }
    END {
      if (seen > 0 && all_ssh == 1) print "ssh"
      else if (seen > 0 && last_mode == "docker") print "docker"
      else print "unknown"
    }
  '
}

node_mode="unknown"
if unit_text="$(systemctl cat opengent-node.service 2>/dev/null)" && [ -n "$unit_text" ]; then
  node_mode="$(printf '%s\n' "$unit_text" | parse_unit_mode)"
elif [ -f "$UNIT" ]; then
  node_mode="$(parse_unit_mode < "$UNIT")"
fi

if [ "$PURGE" -eq 1 ]; then
  # 先显式停止并核验 ActiveState 为 inactive/failed（覆盖 activating/deactivating/reloading 等非 active 状态），
  # 确认受管实例全部清除前保留 service unit、二进制、防火墙表与节点身份，以便失败后恢复。
  if systemctl list-unit-files opengent-node.service >/dev/null 2>&1 || [ -f "$UNIT" ]; then
    if ! systemctl stop opengent-node; then
      echo "ERROR: failed to stop opengent-node service; preserving host firewall (inet opengent), service unit, and ${STATE_DIR}" >&2
      exit 1
    fi
    active_state="$(systemctl show -p ActiveState --value opengent-node 2>/dev/null || true)"
    if [ "$active_state" != "inactive" ] && [ "$active_state" != "failed" ]; then
      echo "ERROR: opengent-node service state is '${active_state:-unknown}' after stop; preserving host firewall (inet opengent), service unit, and ${STATE_DIR}" >&2
      exit 1
    fi
  fi

  if [ "$node_mode" != "ssh" ]; then
    if ! command -v docker >/dev/null; then
      echo "ERROR: docker CLI not found while node mode is '${node_mode}'; cannot verify managed containers are stopped, preserving host firewall (inet opengent), service unit, and ${STATE_DIR}" >&2
      exit 1
    fi
    if ! docker info >/dev/null 2>&1; then
      echo "ERROR: docker daemon is unavailable; refusing to remove host firewall (inet opengent), service unit, or ${STATE_DIR} while managed containers may still be running" >&2
      exit 1
    fi
    managed_ids=$(docker ps -aq --filter label=opengent.managed=true)
    if [ -n "$managed_ids" ]; then
      if ! printf '%s\n' "$managed_ids" | xargs -r docker rm -f; then
        echo "ERROR: failed to remove all OpenGent managed containers; preserving host firewall (inet opengent), service unit, and ${STATE_DIR}" >&2
        exit 1
      fi
    fi
    remaining_ids=$(docker ps -aq --filter label=opengent.managed=true)
    if [ -n "$remaining_ids" ]; then
      echo "ERROR: OpenGent managed containers still exist after cleanup (${remaining_ids}); preserving host firewall (inet opengent), service unit, and ${STATE_DIR}" >&2
      exit 1
    fi
    docker volume ls -q --filter label=opengent.managed=true | xargs -r docker volume rm -f
    docker network ls -q --filter label=opengent.managed=true | xargs -r docker network rm
  fi

  # SSH 模式实例资源清理（先确认所有实例停止再移除宿主机网络隔离）
  for unit in /etc/systemd/system/opengent-instance-*.service; do
    [ -e "$unit" ] || continue
    unit_name=$(basename "$unit")
    if ! systemctl stop "$unit_name"; then
      echo "ERROR: failed to stop SSH instance unit ${unit_name}; preserving host firewall and node state" >&2
      exit 1
    fi
    inst_state="$(systemctl show -p ActiveState --value "$unit_name" 2>/dev/null || true)"
    if [ "$inst_state" != "inactive" ] && [ "$inst_state" != "failed" ]; then
      echo "ERROR: SSH instance unit ${unit_name} state is '${inst_state:-unknown}' after stop; preserving host firewall and node state" >&2
      exit 1
    fi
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

  # 仅在确认所有托管实例均已停止/清除后才删除宿主机防火墙、节点服务与节点身份文件。
  if command -v nft >/dev/null; then
    nft delete table inet opengent 2>/dev/null || true
  fi
  systemctl disable --now opengent-node 2>/dev/null || true
  rm -f "$UNIT" "$BIN_PATH"
  systemctl daemon-reload
  rm -rf /var/lib/opengent-egress
  if [ -d "$STATE_DIR" ]; then
    # 按白名单清理 nodeagent 实际使用的全部身份、完整 WAL 事务文件（含 .tx/.tx.abort/.*.tmp）与运行子目录，防止重注册后误判损坏或重放旧操作结果。
    rm -f "${STATE_DIR}/node.json" "${STATE_DIR}/node.pem" "${STATE_DIR}/node-key.pem" "${STATE_DIR}/ca.pem" \
      "${STATE_DIR}/node-op-state.json" "${STATE_DIR}/node-op-state.json.tmp" "${STATE_DIR}/node-op-state.json.restore.tmp" \
      "${STATE_DIR}/node-op-state.json.tx" "${STATE_DIR}/node-op-state.json.tx.tmp" "${STATE_DIR}/node-op-state.json.tx.revert.tmp" \
      "${STATE_DIR}/node-op-state.json.tx.abort" "${STATE_DIR}/node-op-state.json.tx.abort.tmp" \
      "${STATE_DIR}/node-settings.json" "${STATE_DIR}/node-settings.json.tmp"
    rm -f "${STATE_DIR}"/.tmp-*
    rm -rf "${STATE_DIR}/egress" "${STATE_DIR}/work"
    rmdir "$STATE_DIR" 2>/dev/null || true
  fi
  echo "opengent-node removed together with all OpenGent instances on this host"
else
  systemctl disable --now opengent-node 2>/dev/null || true
  rm -f "$UNIT" "$BIN_PATH"
  systemctl daemon-reload
  echo "opengent-node removed; instances and ${STATE_DIR} were kept (use --purge to delete them)"
fi
