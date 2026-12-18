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

const PinScript = `if [ "$#" -gt 0 ] && ! grep -q ' # opengent-platform$' /etc/hosts 2>/dev/null; then
  for l in "$@"; do printf '%s # opengent-platform\n' "$l"; done >>/etc/hosts || exit 1
fi`

const BaseStartScript = PinScript + `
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
if command -v tini >/dev/null 2>&1; then set -- tini -s -- "$init"; else set -- "$init"; fi
setsid "$@" </dev/null >>/var/log/opengent-init.log 2>&1 &
echo $! >"$p"`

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
