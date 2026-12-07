package relay

import (
	"bytes"
	"crypto/tls"
	"errors"
	"net"
	"slices"
	"strings"
)

var (
	errBadHello    = errors.New("bad ClientHello")
	errSNIMismatch = errors.New("SNI does not match server_name")

	errHelloTooLarge = errors.New("ClientHello exceeds the size limit")
	errHelloCaptured = errors.New("ClientHello captured")
	errReadOnly      = errors.New("relay never writes during ClientHello inspection")
)

type helloInfo struct {
	ServerName        string
	SupportedVersions []uint16
	ALPN              []string
}

// 只读记录连接：留存字节供回放上游，拒绝所有写入以防 crypto/tls 向沙箱发送告警字节。
type helloRecorder struct {
	net.Conn
	buf bytes.Buffer
	max int
}

func (r *helloRecorder) Read(p []byte) (int, error) {
	remaining := r.max - r.buf.Len()
	if remaining <= 0 {
		return 0, errHelloTooLarge
	}
	if len(p) > remaining {
		p = p[:remaining]
	}
	n, err := r.Conn.Read(p)
	r.buf.Write(p[:n])
	return n, err
}

func (r *helloRecorder) Write([]byte) (int, error) { return 0, errReadOnly }

// 借 crypto/tls 解析 ClientHello 后中止（不终止 TLS）；返回的 raw 须原样回放上游，超时由调用方设。
func readClientHello(conn net.Conn, maxBytes int) (*helloInfo, []byte, error) {
	rec := &helloRecorder{Conn: conn, max: maxBytes}
	var info *helloInfo
	srv := tls.Server(rec, &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			info = &helloInfo{
				ServerName:        h.ServerName,
				SupportedVersions: slices.Clone(h.SupportedVersions),
				ALPN:              slices.Clone(h.SupportedProtos),
			}
			return nil, errHelloCaptured
		},
	})
	// 不用 HandshakeContext：它在 ctx 结束时会关闭底层连接。
	err := srv.Handshake()
	if info == nil {
		if err == nil {
			err = errBadHello
		}
		return nil, nil, errors.Join(errBadHello, err)
	}
	return info, rec.buf.Bytes(), nil
}

// 仅允许 TLS 1.3；注册与 Hub 为 gRPC，要求 ALPN 含 h2。
func (h *helloInfo) check(serverName string, requireH2 bool) error {
	if !strings.EqualFold(h.ServerName, serverName) {
		return errSNIMismatch
	}
	if !slices.Contains(h.SupportedVersions, tls.VersionTLS13) {
		return errBadHello
	}
	if requireH2 && !slices.Contains(h.ALPN, "h2") {
		return errBadHello
	}
	return nil
}
