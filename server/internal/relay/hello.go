package relay

import (
	"bytes"
	"crypto/tls"
	"errors"
	"net"
	"slices"
	"strings"
)

// 检查 ClientHello 的结果（与指标 result 标签对应）。
var (
	// errBadHello 表示不是合法的 TLS ClientHello、读取超时，或不满足 TLS 1.3 / ALPN 要求。
	errBadHello = errors.New("bad ClientHello")
	// errSNIMismatch 表示 SNI 不等于配置的 server_name。
	errSNIMismatch = errors.New("SNI does not match server_name")

	errHelloTooLarge = errors.New("ClientHello exceeds the size limit")
	errHelloCaptured = errors.New("ClientHello captured")
	errReadOnly      = errors.New("relay never writes during ClientHello inspection")
)

// helloInfo 是从 ClientHello 中取出的、中继据以过滤的字段。中继只看这些，不终止 TLS。
type helloInfo struct {
	ServerName        string
	SupportedVersions []uint16
	ALPN              []string
}

// helloRecorder 是只读的记录连接：记下读到的每个字节（之后原样回放给上游），拒绝任何写入，
// 保证检查阶段不会向沙箱发出任何字节（包括 crypto/tls 中止握手时的告警）。
type helloRecorder struct {
	net.Conn
	buf bytes.Buffer
	max int
}

// Read 在限制内保存已读取的 TLS 字节，供检查通过后原样回放。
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

// Write 禁止 TLS 检查器向沙箱发送握手或告警字节。
func (r *helloRecorder) Write([]byte) (int, error) { return 0, errReadOnly }

// readClientHello 只读取客户端的第一段 TLS 握手，直到 crypto/tls 解析出 ClientHello，然后中止握手：
// GetConfigForClient 回调拿到 ClientHelloInfo 后返回错误，中继从不产生 ServerHello，也就不终止 TLS。
// 返回值 raw 是读到的全部字节（可能多于 ClientHello 本身），转发时必须先原样写给上游。
// 调用方负责在 conn 上设置读超时；读超时、非 TLS 数据、超过 maxBytes 都返回 errBadHello。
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
	// 不用 HandshakeContext：它在 context 结束时会关闭底层连接。超时由调用方的读超时控制。
	err := srv.Handshake()
	if info == nil {
		if err == nil {
			err = errBadHello
		}
		return nil, nil, errors.Join(errBadHello, err)
	}
	return info, rec.buf.Bytes(), nil
}

// check 校验 ClientHello：SNI 必须等于 serverName（不区分大小写），必须支持 TLS 1.3；requireH2 时 ALPN 必须含 h2。
// 平台的三个服务都只接受 TLS 1.3（tunnel.ServerTLSConfig），注册与 Hub 是 gRPC（HTTP/2）。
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
