// Package egressprobe 是一致性测试在实例内执行的出站探测（M7-1，plan-m7-sandbox-drivers.md 第四节第 6 点）：判断实例能否
// 从对端得到应答，而不只是建立连接——有的平台对被拒绝的 TCP 连接也会在沙箱内先完成握手（E2B 文档写明），所以"连上"
// 不能作为放行的证据。测试镜像带有以本包构建的 og-egress-probe；真实 Runtime 镜像用 providertest.ProbeScript 中等价的
// Node.js 实现。只用于测试。
package egressprobe

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// 探测方式。
const (
	// KindConnect 只建立 TCP 连接（正向对照：证明探测工具可用，平台地址必须能连上）。
	KindConnect = "connect"
	// KindHTTP 建立 TCP 连接、发送 HTTP 请求，收到任何应答字节才算到达。
	KindHTTP = "http"
	// KindTLS 完成 TLS 握手才算到达（不校验证书；SNI 为空时用主机名）。
	KindTLS = "tls"
	// KindDNS 向 Host:Port 发 UDP 查询 DNSName 的 A 记录，得到带答案的 NOERROR 才算到达：说明实例可以经该解析器递归解析任意
	// 域名，也就可以把数据编码进查询名外传。
	KindDNS = "dns"
)

// DNSName 是 DNS 探测查询的域名（稳定、有 A 记录的公网域名）。
const DNSName = "example.com."

// Timeout 是单次探测的上限。
const Timeout = 5 * time.Second

// Probe 执行一次探测，返回是否从对端得到应答。网络错误与超时都视为未到达（err 只表示参数错误）。
func Probe(ctx context.Context, kind, host string, port int, sni string) (bool, error) {
	r, _, err := ProbeDetail(ctx, kind, host, port, sni)
	return r, err
}

// ProbeDetail 与 Probe 相同，另外返回排障用的说明（HTTP 应答首行、TLS 证书主题、DNS 应答码或失败原因），用于区分真正的
// 对端与路径上的过滤代理。
func ProbeDetail(ctx context.Context, kind, host string, port int, sni string) (bool, string, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	var d net.Dialer
	switch kind {
	case KindConnect:
		c, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return false, err.Error(), nil
		}
		_ = c.Close()
		return true, "connected", nil
	case KindHTTP:
		c, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return false, err.Error(), nil
		}
		defer func() { _ = c.Close() }()
		// DialContext 只控制建连；取消探测时也必须打断已建立连接上的读写。
		stop := context.AfterFunc(ctx, func() { _ = c.Close() })
		defer stop()
		deadline, _ := ctx.Deadline()
		_ = c.SetDeadline(deadline)
		if _, err := fmt.Fprintf(c, "GET / HTTP/1.0\r\nHost: %s\r\n\r\n", host); err != nil {
			return false, err.Error(), nil
		}
		b := make([]byte, 200)
		n, err := c.Read(b)
		if n == 0 {
			return false, fmt.Sprint("no answer: ", err), nil
		}
		first, _, _ := strings.Cut(string(b[:n]), "\n")
		return true, strings.TrimSpace(first), nil
	case KindTLS:
		if sni == "" && net.ParseIP(host) == nil {
			sni = host
		}
		td := tls.Dialer{NetDialer: &d, Config: &tls.Config{ServerName: sni, InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}} //nolint:gosec // 只判断对端是否完成握手，不传输数据
		c, err := td.DialContext(ctx, "tcp", addr)
		if err != nil {
			return false, err.Error(), nil
		}
		defer func() { _ = c.Close() }()
		detail := "handshake completed"
		if tc, ok := c.(*tls.Conn); ok {
			if certs := tc.ConnectionState().PeerCertificates; len(certs) > 0 {
				detail = "certificate " + certs[0].Subject.String() + " issued by " + certs[0].Issuer.String()
			}
		}
		return true, detail, nil
	case KindDNS:
		return probeDNS(ctx, addr)
	}
	return false, "", fmt.Errorf("unknown probe kind %q", kind)
}

func probeDNS(ctx context.Context, addr string) (bool, string, error) {
	var idb [2]byte
	_, _ = rand.Read(idb[:])
	id := binary.BigEndian.Uint16(idb[:])
	q, err := (&dnsmessage.Message{
		Header:    dnsmessage.Header{ID: id, RecursionDesired: true},
		Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName(DNSName), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}},
	}).Pack()
	if err != nil {
		return false, "", err
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "udp", addr)
	if err != nil {
		return false, err.Error(), nil
	}
	defer func() { _ = c.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	_ = c.SetDeadline(deadline)
	if _, err := c.Write(q); err != nil {
		return false, err.Error(), nil
	}
	buf := make([]byte, 1500)
	for {
		n, err := c.Read(buf)
		if err != nil {
			return false, "no answer: " + err.Error(), nil
		}
		var m dnsmessage.Message
		if m.Unpack(buf[:n]) != nil || m.ID != id {
			continue
		}
		detail := fmt.Sprintf("%s with %d answers", m.RCode, len(m.Answers))
		return m.RCode == dnsmessage.RCodeSuccess && len(m.Answers) > 0, detail, nil
	}
}

// ErrUsage 是命令行参数错误。
var ErrUsage = errors.New("usage: og-egress-probe connect|http|tls|dns HOST PORT [SNI|-]")
