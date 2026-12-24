package runtimeagent

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

const (
	PreviewALPN         = "opengent-preview"
	previewServerPrefix = "port-"
	previewServerSuffix = ".preview.opengent"
	MinPreviewPort      = 1024
	MaxPreviewPort      = 65535
)

func PreviewServerName(port int) string {
	return previewServerPrefix + strconv.Itoa(port) + previewServerSuffix
}

func parsePreviewServerName(name string) (int, bool) {
	s, ok := strings.CutPrefix(name, previewServerPrefix)
	if !ok {
		return 0, false
	}
	s, ok = strings.CutSuffix(s, previewServerSuffix)
	if !ok {
		return 0, false
	}
	port, err := strconv.Atoi(s)
	if err != nil || port < MinPreviewPort || port > MaxPreviewPort || s != strconv.Itoa(port) {
		return 0, false
	}
	return port, true
}

func addrPort(addr string) int {
	if u, err := url.Parse(addr); err == nil && u.Host != "" {
		addr = u.Host
	}
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(p)
	return n
}

func (a *Agent) previewTarget(cs tls.ConnectionState) (string, error) {
	if !isPlatformClient(&cs) {
		return "", errors.New("preview requires a platform client certificate")
	}
	port, ok := parsePreviewServerName(cs.ServerName)
	if !ok {
		return "", fmt.Errorf("invalid preview server name %q", cs.ServerName)
	}
	reserved := a.reservedPreviewPorts()
	if len(reserved) == 0 {
		return "", errors.New("cannot determine internal listener ports")
	}
	if slices.Contains(reserved, port) {
		return "", fmt.Errorf("port %d is reserved", port)
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), nil
}

func (a *Agent) reservedPreviewPorts() []int {
	if a.fwd == nil || a.ctl == nil || (a.cfg.CredentialEndpoint != "" && a.cfg.ModelAddr != "" && a.mdl == nil) {
		return nil
	}
	var ports []int
	for _, listener := range []net.Listener{a.fwd, a.ctl, a.mdl} {
		if listener == nil {
			continue
		}
		bound, ok := listener.Addr().(*net.TCPAddr)
		if !ok || bound == nil || bound.Port <= 0 || bound.Port > MaxPreviewPort {
			return nil
		}
		ports = append(ports, bound.Port)
	}
	for _, addr := range []string{a.cfg.ForwardAddr, a.cfg.ControlAddr, a.cfg.ModelAddr} {
		if port := addrPort(addr); port > 0 && port <= MaxPreviewPort {
			ports = append(ports, port)
		}
	}
	for _, addr := range []string{
		a.cfg.RuntimeAddr,
		a.cfg.AgentProxy, a.cfg.EgressProxy, a.cfg.ObjectProxy, a.cfg.CredentialEndpoint,
		DefaultConnectAddr,
	} {
		if addr == "" {
			continue
		}
		port := addrPort(strings.TrimSpace(addr))
		if port <= 0 || port > MaxPreviewPort {
			return nil
		}
		ports = append(ports, port)
	}
	slices.Sort(ports)
	return slices.Compact(ports)
}
