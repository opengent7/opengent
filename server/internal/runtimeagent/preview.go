package runtimeagent

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// 端口预览（需求文档 §7.2，M6 P）：Gateway 连接转发端口时以 ALPN 声明预览，并在 SNI 中给出端口，Runtime Agent
// 把这条连接转到沙箱内的 127.0.0.1:<端口>。旧版 Runtime Agent 不协商这个 ALPN，Gateway 据此拒绝，不会误连到 T3。
const (
	// PreviewALPN 用于区分端口预览连接与普通 Runtime 转发连接。
	PreviewALPN         = "opengent-preview"
	previewServerPrefix = "port-"
	previewServerSuffix = ".preview.opengent"
	// MinPreviewPort 是允许预览的最小端口，排除特权端口。
	MinPreviewPort = 1024
	// MaxPreviewPort 是允许预览的最大 TCP 端口。
	MaxPreviewPort = 65535
)

// PreviewServerName 是预览连接的 SNI。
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

// previewTarget 校验预览连接（只允许平台组件证书）并返回目标地址。T3 与 Runtime Agent 自己的端口不能预览。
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
