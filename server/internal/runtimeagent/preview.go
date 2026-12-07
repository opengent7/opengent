package runtimeagent

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// 端口预览：Gateway 以 ALPN 声明预览并在 SNI 传端口；旧版不协商该 ALPN，Gateway 据此拒绝以防误连 T3。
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

// 仅允许平台组件证书，禁止预览 T3 与 Runtime Agent 自身端口。
func (a *Agent) previewTarget(cs tls.ConnectionState) (string, error) {
	if !isPlatformClient(&cs) {
		return "", errors.New("preview requires a platform client certificate")
	}
	port, ok := parsePreviewServerName(cs.ServerName)
	if !ok {
		return "", fmt.Errorf("invalid preview server name %q", cs.ServerName)
	}
	for _, reserved := range []string{a.cfg.RuntimeAddr, a.cfg.ForwardAddr, a.cfg.ControlAddr, a.cfg.ModelAddr} {
		if reserved != "" && addrPort(reserved) == port {
			return "", fmt.Errorf("port %d is reserved", port)
		}
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), nil
}
