package runtimeagent

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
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
	if err != nil || port < MinPreviewPort || port > MaxPreviewPort {
		return 0, false
	}
	return port, true
}

func addrPort(addr string) int {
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
	reservedAddrs := []string{a.cfg.RuntimeAddr, a.cfg.ForwardAddr, a.cfg.ControlAddr, a.cfg.ModelAddr, a.cfg.AgentProxy, DefaultConnectAddr}
	if a.mdl != nil {
		reservedAddrs = append(reservedAddrs, a.mdl.Addr().String())
	}
	for _, reserved := range reservedAddrs {
		if reserved != "" && addrPort(reserved) == port {
			return "", fmt.Errorf("port %d is reserved", port)
		}
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), nil
}
