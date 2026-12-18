// external: Some sandbox platforms (e.g. E2B) complete the TCP handshake before rejecting blocked connections, so require a peer response.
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

const (
	KindConnect = "connect"
	KindHTTP    = "http"
	KindTLS     = "tls"
	KindDNS     = "dns"
)

const DNSName = "example.com."

var Timeout = 5 * time.Second

func Probe(ctx context.Context, kind, host string, port int, sni string) (bool, error) {
	r, _, err := ProbeDetail(ctx, kind, host, port, sni)
	return r, err
}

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

var ErrUsage = errors.New("usage: og-egress-probe connect|http|tls|dns HOST PORT [SNI|-]")
