package opensandbox

import "github.com/opengent7/opengent/server/internal/provider/sandbox"

const checkTmpfsMountShellFn = `check_tmpfs_mount() {
  dir="$1"
  awk -v dir="$dir" '
    $2 == dir { fs=$3; opts=$4; found++ }
    index($2, dir "/") == 1 { has_sub=1 }
    END {
      if (found != 1 || fs != "tmpfs" || has_sub) exit 1
      n = split(opts, a, ",")
      nosuid=0; nodev=0; noexec=0; size_ok=0; rw=0
      for (i = 1; i <= n; i++) {
        if (a[i] == "rw") rw=1
        else if (a[i] == "nosuid") nosuid=1
        else if (a[i] == "nodev") nodev=1
        else if (a[i] == "noexec") noexec=1
        else if (a[i] ~ /^size=[0-9]+[kKmMgG]?$/) {
          val = substr(a[i], 6)
          unit = substr(val, length(val), 1)
          if (unit ~ /[kKmMgG]/) {
            num = substr(val, 1, length(val) - 1) + 0
            if (unit == "k" || unit == "K") bytes = num * 1024
            else if (unit == "m" || unit == "M") bytes = num * 1024 * 1024
            else if (unit == "g" || unit == "G") bytes = num * 1024 * 1024 * 1024
          } else {
            bytes = val + 0
          }
          if (bytes > 0 && bytes <= 16777216) size_ok=1
        }
      }
      if (!rw || !nosuid || !nodev || !noexec || !size_ok) exit 1
    }
  ' /proc/self/mounts
}`

const prepareDirectoriesScript = `set -eu
umask 077
[ "${OPENGENT_AGENT_UID:-10001}:${OPENGENT_AGENT_GID:-10001}" = 10001:10001 ] || exit 4
[ "${OPENGENT_RUNTIME_UID:-10002}:${OPENGENT_RUNTIME_GID:-10002}" = 10002:10002 ] || exit 4
[ "$(id -u agent):$(id -g agent)" = 10001:10001 ] || exit 4
[ "$(id -u og-runtime):$(id -g og-runtime)" = 10002:10002 ] || exit 4
` + checkTmpfsMountShellFn + `
check_path() {
  [ ! -L "$1" ] || exit 2
}
check_dir() {
  check_path "$1"
  [ -d "$1" ] && [ "$(stat -c '%a:%u:%g' "$1")" = "700:$2:$2" ] || exit 4
}
check_mount() {
  check_tmpfs_mount "$1" || exit 3
  awk -v dir="$1" '
    { count[$3]++ }
    $5 == dir && $4 == "/" { dev=$3 }
    END { if (!dev || count[dev] != 1) exit 1 }
  ' /proc/self/mountinfo || exit 3
  fs=$(stat -f -c '%T %S %b' "$1") || exit 3
  echo "$fs" | awk '$1 == "tmpfs" && $2 > 0 && $3 > 0 && $2*$3 <= 16777216 { ok=1 }
                    END { exit !ok }' || exit 3
}
prepare_mount() {
  check_path "$1"
  if awk -v dir="$1" '$2 == dir { found=1 } END { exit !found }' /proc/self/mounts; then
    check_mount "$1"
  else
    mkdir -p "$1"
    check_path "$1"
    entries=$(ls -A "$1") || exit 3
    [ -z "$entries" ] || exit 3
    mount -t tmpfs -o "mode=0700,uid=$2,gid=$2,size=16m,nosuid,nodev,noexec" og-tmpfs "$1" || exit 3
    check_mount "$1"
  fi
  if [ "$(stat -c '%a:%u:%g' "$1")" != "700:$2:$2" ]; then
    chown "$2:$2" "$1" || exit 4
    chmod 0700 "$1" || exit 4
  fi
  check_dir "$1" "$2"
}
for p in /var /var/lib /run; do
  check_path "$p"
  [ "$(stat -c '%u' "$p")" = 0 ] || exit 4
  [ "$((0$(stat -c '%a' "$p") & 022))" = 0 ] || exit 4
done
if [ -e /run/opengent ] || [ -L /run/opengent ]; then
  check_path /run/opengent
else
  mkdir /run/opengent
fi
check_path /run/opengent
# execd can become reachable before the entrypoint has finished mounting.
(
  flock -xn 9 || exit 75
  prepare_mount /var/lib/opengent-runtime 10002
  prepare_mount /run/opengent/secrets 10001
  prepare_mount /run/opengent/t3-ephemeral 10001
) 9</var/lib
`

// external: OpenSandbox prepends execd to the explicit create entrypoint.
const openSandboxBootstrapScript = prepareDirectoriesScript + `exec tini -- /opt/opengent/runtime/og-init`

const verifyTokenMountScript = prepareDirectoriesScript + `
id=/var/lib/opengent-runtime/identity
f=` + sandbox.TokenFile + `
for p in "$id" "$f" "$f.pending" "$f.claimed" "$id/.needs-token" "$id/instance.pem" "$id/instance-key.pem" "$id/ca.pem"; do
  check_path "$p"
done
if [ ! -d "$id" ]; then
  install -d -m 0700 -o og-runtime -g og-runtime "$id" || exit 4
fi
check_dir "$id" 10002
if [ -e "$f" ]; then
  [ -f "$f" ] && [ "$(stat -c '%a:%u:%g:%h' "$f")" = 600:10002:10002:1 ] || exit 4
fi
`
