package e2bwire

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
)

const KeepPinsEnv = "OG_KEEP_PINS"

const PinScript = `if [ "${OG_KEEP_PINS:-0}" != "1" ]; then
  {
    if [ -f /etc/hosts ]; then
      grep -v ' # opengent-platform$' /etc/hosts 2>/dev/null
      rc=$?
      if [ "$rc" -gt 1 ]; then exit 1; fi
    fi
    for l in "$@"; do printf '%s # opengent-platform\n' "$l"; done
  } >/etc/hosts.opengent || exit 1
  cat /etc/hosts.opengent >/etc/hosts || exit 1
  rm -f /etc/hosts.opengent
fi`

const MountTmpfsScript = `og_mount_tmpfs() {
  d="$1"; opts="$2"; label="$3"; uid="$4"; gid="$5"
  case "$d" in
    /var/lib/opengent-runtime) for p in /var /var/lib "$d"; do [ ! -L "$p" ] || exit 1; done ;;
    /run/opengent/*) for p in /run /run/opengent "$d"; do [ ! -L "$p" ] || exit 1; done ;;
    *) [ ! -L "$d" ] || exit 1 ;;
  esac
  if ! grep -Fqs " $d tmpfs " /proc/mounts; then
    mkdir -p "$d" || exit 1
    [ ! -L "$d" ] || exit 1
    mount -t tmpfs -o "$opts" "$label" "$d" || exit 1
  fi
  grep -Fqs " $d tmpfs " /proc/mounts || exit 1
  opts_seen=$(awk -v d="$d" '$2==d && $3=="tmpfs" {print $4; count++} index($2,d"/")==1 {count++} END {if (count!=1) exit 1}' /proc/mounts) || exit 1
  for required in nosuid nodev noexec; do case ",$opts_seen," in *,"$required",*) ;; *) exit 1;; esac; done
  case ",$opts_seen," in *,ro,*) exit 1;; esac
  df -Pk "$d" | awk 'END {if ($2 < 1 || $2 > 16384) exit 1}' || exit 1
  chmod 0700 "$d" && chown "$uid:$gid" "$d" || exit 1
  [ "$(stat -c %a "$d")" = 700 ] && [ "$(stat -c %u "$d")" = "$uid" ] && [ "$(stat -c %g "$d")" = "$gid" ] || exit 1
}
og_mount_tmpfs /var/lib/opengent-runtime mode=0700,uid=10002,gid=10002,size=16m,nosuid,nodev,noexec og-runtime 10002 10002
og_mount_tmpfs /run/opengent/secrets mode=0700,uid=10001,gid=10001,size=16m,nosuid,nodev,noexec og-secrets 10001 10001
og_mount_tmpfs /run/opengent/t3-ephemeral mode=0700,uid=10001,gid=10001,size=16m,nosuid,nodev,noexec og-t3-ephemeral 10001 10001`

const TokenDeliveryEnv = "OG_BOOTSTRAP_TOKEN" //nolint:gosec // 环境变量名，不是凭据

const DeliverBootstrapTokenScript = `d=/var/lib/opengent-runtime/identity
f="$d/bootstrap-token"
t="$d/.bootstrap-token.tmp"
for p in /var /var/lib /var/lib/opengent-runtime /var/lib/opengent-runtime/identity "$f" "$t"; do [ ! -L "$p" ] || exit 2; done
grep -Fqs ' /var/lib/opengent-runtime tmpfs ' /proc/mounts || exit 3
opts_seen=$(awk '$2=="/var/lib/opengent-runtime" && $3=="tmpfs" {print $4; count++} index($2,"/var/lib/opengent-runtime/")==1 {count++} END {if (count!=1) exit 1}' /proc/mounts) || exit 3
case ",$opts_seen," in *,nosuid,*) ;; *) exit 3;; esac
case ",$opts_seen," in *,nodev,*) ;; *) exit 3;; esac
case ",$opts_seen," in *,noexec,*) ;; *) exit 3;; esac
case ",$opts_seen," in *,ro,*) exit 3;; esac
df -Pk /var/lib/opengent-runtime | awk 'END {if ($2 < 1 || $2 > 16384) exit 1}' || exit 3
if [ -s "$d/instance.pem" ] && [ ! -e "$d/.needs-token" ]; then exit 0; fi
install -d -m 0700 -o 10002 -g 10002 "$d" || exit 1
chmod 0700 "$d" && chown 10002:10002 "$d" || exit 1
[ "$(stat -c %a "$d")" = 700 ] && [ "$(stat -c %u "$d")" = 10002 ] && [ "$(stat -c %g "$d")" = 10002 ] || exit 1
umask 077
rm -f "$t" || exit 1
printf %s "$` + TokenDeliveryEnv + `" >"$t" && chown 10002:10002 "$t" && chmod 0600 "$t" && mv -f "$t" "$f"`

const LaunchInitScript = MountTmpfsScript + `
p=/run/opengent-init.pid
if [ -f "$p" ] && kill -0 "$(cat "$p")" 2>/dev/null; then
  k="${OPENGENT_IDENTITY_DIR:-/var/lib/opengent-runtime/identity}/tunnel.kick"
  if [ -f "$k" ]; then
    kp=$(cat "$k" 2>/dev/null || true)
    case "$kp" in
      ''|*[!0-9]*|0|1) ;;
      *)
        if [ -r "/proc/$kp/comm" ] && [ "$(cat "/proc/$kp/comm" 2>/dev/null)" = "runtime-agent" ]; then
          kill -HUP "$kp" 2>/dev/null || true
        fi
        ;;
    esac
  fi
  exit 0
fi
init=/opt/opengent/runtime/og-init
export OPENGENT_TUNNEL_TOKEN_DELIVERY=file
if command -v tini >/dev/null 2>&1; then set -- tini -s -- "$init"; else set -- "$init"; fi
setsid "$@" </dev/null >>/var/log/opengent-init.log 2>&1 &
echo $! >"$p"`

const BaseStartScript = PinScript + "\n" + LaunchInitScript

type PlatformEgress struct {
	// external: E2B allowOut automatically allows 8.8.8.8 whenever domains are present and denyOut cannot block it.
	Allow []string
	Pins  []string
}

var hostnameRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,252})$`)

func Network(allow []string, policy *provider.NativeEgress) map[string]any {
	allowOut := slices.Clone(allow)
	denyOut := []string{"0.0.0.0/0"}
	if policy != nil {
		allowOut = append(allowOut, policy.AllowDomains...)
		denyOut = append(denyOut, policy.DenyCIDRs...)
	}
	if allowOut == nil {
		allowOut = []string{}
	}
	return map[string]any{"denyOut": denyOut, "allowOut": allowOut}
}

func (c *Client) PlatformEgress(ctx context.Context, addrs []string) (PlatformEgress, error) {
	var eg PlatformEgress
	add := func(list *[]string, v string) {
		if !slices.Contains(*list, v) {
			*list = append(*list, v)
		}
	}
	for _, a := range addrs {
		host, _, err := net.SplitHostPort(a)
		if err != nil {
			continue
		}
		if ip, err := netip.ParseAddr(host); err == nil {
			add(&eg.Allow, ip.Unmap().String())
			continue
		}
		if !hostnameRE.MatchString(host) {
			return PlatformEgress{}, fmt.Errorf("%s: invalid platform host %q", c.prefix(), host)
		}
		ips, err := c.resolve(ctx, host)
		if err != nil || len(ips) == 0 {
			return PlatformEgress{}, fmt.Errorf("%s: the platform host %s has no IPv4 address; sandboxes only allow platform addresses by IP: %v", c.prefix(), host, err)
		}
		for _, ip := range ips {
			add(&eg.Allow, ip.String())
		}
		add(&eg.Pins, ips[0].String()+" "+host)
	}
	return eg, nil
}

func (c *Client) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var ips []netip.Addr
	var err error
	if c.Resolve != nil {
		ips, err = c.Resolve(rctx, host)
	} else {
		ips, err = net.DefaultResolver.LookupNetIP(rctx, "ip4", host)
	}
	out := ips[:0:0]
	for _, ip := range ips {
		if ip = ip.Unmap(); ip.Is4() {
			out = append(out, ip)
		}
	}
	return out, err
}
