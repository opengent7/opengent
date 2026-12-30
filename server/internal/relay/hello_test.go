package relay

import (
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const testServerName = "tunnel.example.com"

func readClientHello(conn net.Conn, maxBytes int) (*helloInfo, []byte, error) {
	info, buf, err := readClientHelloPooled(conn, maxBytes)
	if err != nil {
		return nil, nil, err
	}
	raw := bytes.Clone(buf.bytes())
	sniCopy := bytes.Clone(info.sni)
	buf.release()
	info.sni = sniCopy
	return &info, raw, nil
}

type recordingConn struct {
	net.Conn
	mu  sync.Mutex
	out bytes.Buffer
}

func (c *recordingConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.out.Write(p)
	c.mu.Unlock()
	return c.Conn.Write(p)
}

func (c *recordingConn) written() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Clone(c.out.Bytes())
}

func helloFrom(t *testing.T, cfg *tls.Config, maxBytes int) (*helloInfo, []byte, []byte, error) {
	t.Helper()
	client, server := net.Pipe()
	rec := &recordingConn{Conn: client}
	go func() { _ = tls.Client(rec, cfg).Handshake() }()
	_ = server.SetReadDeadline(time.Now().Add(2 * time.Second))
	info, raw, err := readClientHello(server, maxBytes)
	_ = server.Close()
	_ = client.Close()
	return info, raw, rec.written(), err
}

func clientConfig(serverName string, alpn ...string) *tls.Config {
	return &tls.Config{ServerName: serverName, NextProtos: alpn, MinVersion: tls.VersionTLS12, InsecureSkipVerify: true} //nolint:gosec // 只发送 ClientHello
}

func TestReadClientHelloAcceptsTLS13AndReplaysBytesExactly(t *testing.T) {
	info, raw, written, err := helloFrom(t, clientConfig(testServerName, "h2"), 16*1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := info.check(testServerName, true); err != nil {
		t.Fatalf("valid TLS 1.3 ClientHello with h2 must pass: %v", err)
	}
	if len(raw) == 0 || !bytes.Equal(raw, written[:len(raw)]) {
		t.Fatal("replayed bytes must be exactly what the client sent")
	}
	if raw[0] != 0x16 {
		t.Fatalf("first byte must be a TLS handshake record, got %#x", raw[0])
	}
	if err := info.check("TUNNEL.example.com", true); err != nil {
		t.Fatal(err)
	}
}

func TestClientHelloChecks(t *testing.T) {
	tls12 := clientConfig(testServerName, "h2")
	tls12.MaxVersion = tls.VersionTLS12
	cases := []struct {
		name      string
		cfg       *tls.Config
		requireH2 bool
		want      error
	}{
		{"sni_mismatch", clientConfig("evil.example.com", "h2"), true, errSNIMismatch},
		{"no_sni", clientConfig("", "h2"), true, errSNIMismatch},
		{"ip_sni", clientConfig("127.0.0.1", "h2"), true, errSNIMismatch},
		{"tls12_only", tls12, true, errBadHello},
		{"missing_h2", clientConfig(testServerName, "http/1.1"), true, errBadHello},
		{"credential_without_h2", clientConfig(testServerName, "http/1.1"), false, nil},
		{"credential_no_alpn", clientConfig(testServerName), false, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info, _, _, err := helloFrom(t, tc.cfg, 16*1024)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.check(testServerName, tc.requireH2); !errors.Is(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReadClientHelloRejectsNonTLSTimeoutAndOversize(t *testing.T) {
	t.Run("http", func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = client.Close() }()
		go func() { _, _ = io.WriteString(client, "GET / HTTP/1.1\r\nHost: tunnel.example.com\r\n\r\n") }()
		_ = server.SetReadDeadline(time.Now().Add(time.Second))
		if _, _, err := readClientHello(server, 16*1024); !errors.Is(err, errBadHello) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = client.Close() }()
		_ = server.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		start := time.Now()
		if _, _, err := readClientHello(server, 16*1024); !errors.Is(err, errBadHello) {
			t.Fatalf("got %v", err)
		}
		if time.Since(start) > time.Second {
			t.Fatal("the hello timeout must bound the inspection")
		}
	})
	t.Run("oversize", func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = client.Close() }()
		go func() {
			_, _ = client.Write([]byte{0x16, 0x03, 0x01, 0x40, 0x00})
			_, _ = client.Write(make([]byte, 16*1024))
		}()
		_ = server.SetReadDeadline(time.Now().Add(time.Second))
		_, _, err := readClientHello(server, 1024)
		if !errors.Is(err, errBadHello) || !errors.Is(err, errHelloTooLarge) {
			t.Fatalf("got %v", err)
		}
	})
}

func TestReadClientHelloNeverWrites(t *testing.T) {
	for _, cfg := range []*tls.Config{clientConfig(testServerName, "h2"), clientConfig("evil.example.com")} {
		client, server := net.Pipe()
		go func() { _ = tls.Client(client, cfg).Handshake() }()
		got := make(chan []byte, 1)
		readSide, writeSide := net.Pipe()
		probe := &writeProbe{Conn: server, w: writeSide}
		go func() { b, _ := io.ReadAll(readSide); got <- b }()
		_ = server.SetReadDeadline(time.Now().Add(time.Second))
		_, _, _ = readClientHello(probe, 16*1024)
		_ = writeSide.Close()
		if b := <-got; len(b) != 0 {
			t.Fatalf("relay wrote %d bytes during inspection", len(b))
		}
		_ = server.Close()
		_ = client.Close()
	}
}

type writeProbe struct {
	net.Conn
	w net.Conn
}

func (p *writeProbe) Write(b []byte) (int, error) { return p.w.Write(b) }

type refHelloInfo struct {
	ServerName        string
	SupportedVersions []uint16
	ALPN              []string
}

func (h *refHelloInfo) check(serverName string, requireH2 bool) error {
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

type refHelloRecorder struct {
	net.Conn
	buf bytes.Buffer
	max int
}

func (r *refHelloRecorder) Read(p []byte) (int, error) {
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

func (*refHelloRecorder) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func readClientHelloRef(conn net.Conn, maxBytes int) (*refHelloInfo, []byte, error) {
	rec := &refHelloRecorder{Conn: conn, max: maxBytes}
	var info *refHelloInfo
	captured := errors.New("captured")
	srv := tls.Server(rec, &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			info = &refHelloInfo{
				ServerName:        h.ServerName,
				SupportedVersions: slices.Clone(h.SupportedVersions),
				ALPN:              slices.Clone(h.SupportedProtos),
			}
			return nil, captured
		},
	})
	err := srv.Handshake()
	if info == nil {
		if err == nil {
			err = errBadHello
		}
		return nil, nil, errors.Join(errBadHello, err)
	}
	return info, rec.buf.Bytes(), nil
}

type rawExt struct {
	typ  uint16
	data []byte
}

type sniTestEntry struct {
	typ  byte
	name string
}

func buildSNIExt(entries ...sniTestEntry) rawExt {
	var list []byte
	for _, e := range entries {
		list = append(list, e.typ)
		list = binary.BigEndian.AppendUint16(list, uint16(len(e.name))) //nolint:gosec // test fixture name fits in uint16
		list = append(list, e.name...)
	}
	var data []byte
	data = binary.BigEndian.AppendUint16(data, uint16(len(list))) //nolint:gosec // test fixture list fits in uint16
	data = append(data, list...)
	return rawExt{typ: extServerName, data: data}
}

func buildALPNExt(protos ...string) rawExt {
	var list []byte
	for _, p := range protos {
		list = append(list, byte(len(p))) //nolint:gosec // test fixture proto fits in uint8
		list = append(list, p...)
	}
	var data []byte
	data = binary.BigEndian.AppendUint16(data, uint16(len(list))) //nolint:gosec // test fixture list fits in uint16
	data = append(data, list...)
	return rawExt{typ: extALPN, data: data}
}

func buildSupportedVersionsExt(versions ...uint16) rawExt {
	data := []byte{byte(len(versions) * 2)} //nolint:gosec // test fixture version list fits in uint8
	for _, v := range versions {
		data = binary.BigEndian.AppendUint16(data, v)
	}
	return rawExt{typ: extSupportedVers, data: data}
}

func buildRawClientHello(legacyVer uint16, cipherSuites []uint16, includeExtLen bool, exts ...rawExt) []byte {
	var body []byte
	body = binary.BigEndian.AppendUint16(body, legacyVer)
	body = append(body, make([]byte, 32)...)
	body = append(body, 0)
	body = binary.BigEndian.AppendUint16(body, uint16(len(cipherSuites)*2)) //nolint:gosec // test fixture cipher suites fit in uint16
	for _, cs := range cipherSuites {
		body = binary.BigEndian.AppendUint16(body, cs)
	}
	body = append(body, 1, 0)
	if includeExtLen {
		var extBytes []byte
		for _, e := range exts {
			extBytes = binary.BigEndian.AppendUint16(extBytes, e.typ)
			extBytes = binary.BigEndian.AppendUint16(extBytes, uint16(len(e.data))) //nolint:gosec // test fixture ext fits in uint16
			extBytes = append(extBytes, e.data...)
		}
		body = binary.BigEndian.AppendUint16(body, uint16(len(extBytes))) //nolint:gosec // test fixture exts fit in uint16
		body = append(body, extBytes...)
	}
	hs := make([]byte, 4+len(body))
	hs[0] = tlsHandshakeClient
	hs[1] = byte(len(body) >> 16) //nolint:gosec // test fixture handshake fits in uint24
	hs[2] = byte(len(body) >> 8)  //nolint:gosec // test fixture handshake fits in uint24
	hs[3] = byte(len(body))       //nolint:gosec // test fixture handshake fits in uint24
	copy(hs[4:], body)

	rec := make([]byte, 5+len(hs))
	rec[0] = tlsRecordHandshake
	rec[1] = 0x03
	rec[2] = 0x01
	binary.BigEndian.PutUint16(rec[3:5], uint16(len(hs))) //nolint:gosec // test fixture record fits in uint16
	copy(rec[5:], hs)
	return rec
}

func TestReadClientHelloDifferentialAgainstCryptoTLS(t *testing.T) {
	sniEntry := func(typ byte, name string) sniTestEntry {
		return sniTestEntry{typ: typ, name: name}
	}

	validTLS13H2 := captureClientHelloBytes(t, clientConfig(testServerName, "h2"))
	tls12Cfg := clientConfig(testServerName, "h2")
	tls12Cfg.MaxVersion = tls.VersionTLS12
	tls12Only := captureClientHelloBytes(t, tls12Cfg)
	nonH2ALPN := captureClientHelloBytes(t, clientConfig(testServerName, "http/1.1"))
	multiALPN := captureClientHelloBytes(t, clientConfig(testServerName, "http/1.1", "h2"))
	noSNI := captureClientHelloBytes(t, clientConfig("", "h2"))
	ipLiteralFromTLS := captureClientHelloBytes(t, clientConfig("127.0.0.1", "h2"))
	uppercaseSNI := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, "TuNnEl.ExAmPlE.cOm")),
		buildSupportedVersionsExt(tls.VersionTLS13, tls.VersionTLS12),
		buildALPNExt("h2"),
	)
	trailingDotSNI := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName+".")),
		buildSupportedVersionsExt(tls.VersionTLS13),
		buildALPNExt("h2"),
	)
	duplicateSNI := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName), sniEntry(0, "other.example.com")),
		buildSupportedVersionsExt(tls.VersionTLS13),
		buildALPNExt("h2"),
	)
	duplicateExtID := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		buildALPNExt("h2"),
	)
	ipLiteralRawSNI := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, "127.0.0.1")),
		buildSupportedVersionsExt(tls.VersionTLS13),
		buildALPNExt("h2"),
	)
	nonZeroSNITypePlusHost := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(1, "ignored"), sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		buildALPNExt("h2"),
	)
	greaseHello := buildRawClientHello(tls.VersionTLS12, []uint16{0x0a0a, 0x1301, 0xfafa}, true,
		rawExt{typ: 0x0a0a, data: []byte{0x00}},
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(0x2a2a, tls.VersionTLS13, 0x3a3a, tls.VersionTLS12),
		buildALPNExt("http/1.1", "h2"),
		rawExt{typ: 0x4a4a, data: []byte{0x01, 0x02}},
	)
	noExtensions := buildRawClientHello(tls.VersionTLS12, []uint16{0x002f}, false)
	emptySNIList := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		rawExt{typ: extServerName, data: []byte{0x00, 0x00}},
		buildSupportedVersionsExt(tls.VersionTLS13),
		buildALPNExt("h2"),
	)
	emptySNIName := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, "")),
		buildSupportedVersionsExt(tls.VersionTLS13),
		buildALPNExt("h2"),
	)
	trailingSNIByte := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		rawExt{typ: extServerName, data: append(buildSNIExt(sniEntry(0, testServerName)).data, 0xff)},
		buildSupportedVersionsExt(tls.VersionTLS13),
		buildALPNExt("h2"),
	)
	emptyALPNProto := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		buildALPNExt("", "h2"),
	)
	oddSupportedVersions := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		rawExt{typ: extSupportedVers, data: []byte{0x03, 0x03, 0x04, 0x00}},
		buildALPNExt("h2"),
	)
	emptySupportedVersions := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		rawExt{typ: extSupportedVers, data: []byte{0x00}},
		buildALPNExt("h2"),
	)
	pskNotLast := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		rawExt{typ: extPreSharedKey, data: []byte{0x00, 0x09, 0x00, 0x03, 'p', 's', 'k', 0, 0, 0, 1, 0x00, 0x05, 0x04, 1, 2, 3, 4}},
		buildSupportedVersionsExt(tls.VersionTLS13),
	)
	pskValidSingle := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		buildALPNExt("h2"),
		rawExt{typ: extPreSharedKey, data: []byte{0x00, 0x09, 0x00, 0x03, 'p', 's', 'k', 0, 0, 0, 1, 0x00, 0x05, 0x04, 1, 2, 3, 4}},
	)
	pskValidMulti := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		buildALPNExt("h2"),
		rawExt{typ: extPreSharedKey, data: []byte{
			0x00, 0x10,
			0x00, 0x02, 'a', '1', 0, 0, 0, 1,
			0x00, 0x02, 'b', '2', 0, 0, 0, 2,
			0x00, 0x08,
			0x03, 1, 2, 3,
			0x03, 4, 5, 6,
		}},
	)
	pskEmptyIdentities := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extPreSharedKey, data: []byte{0x00, 0x00, 0x00, 0x02, 0x01, 0xaa}},
	)
	pskZeroLenIdentity := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extPreSharedKey, data: []byte{0x00, 0x06, 0x00, 0x00, 0, 0, 0, 1, 0x00, 0x02, 0x01, 0xaa}},
	)
	pskTruncatedIdentityAge := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extPreSharedKey, data: []byte{0x00, 0x06, 0x00, 0x02, 'a', 'b', 0, 0, 0x00, 0x02, 0x01, 0xaa}},
	)
	pskMissingBinders := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extPreSharedKey, data: []byte{0x00, 0x08, 0x00, 0x02, 'a', 'b', 0, 0, 0, 1}},
	)
	pskEmptyBinders := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extPreSharedKey, data: []byte{0x00, 0x08, 0x00, 0x02, 'a', 'b', 0, 0, 0, 1, 0x00, 0x00}},
	)
	pskZeroLenBinder := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extPreSharedKey, data: []byte{0x00, 0x08, 0x00, 0x02, 'a', 'b', 0, 0, 0, 1, 0x00, 0x01, 0x00}},
	)
	pskTruncatedBinder := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extPreSharedKey, data: []byte{0x00, 0x08, 0x00, 0x02, 'a', 'b', 0, 0, 0, 1, 0x00, 0x03, 0x04, 1, 2}},
	)
	pskTrailingGarbage := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extPreSharedKey, data: []byte{0x00, 0x08, 0x00, 0x02, 'a', 'b', 0, 0, 0, 1, 0x00, 0x02, 0x01, 0xaa, 0xff}},
	)
	knownExtsValid := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		buildALPNExt("h2"),
		rawExt{typ: extSupportedGroups, data: []byte{0x00, 0x04, 0x00, 0x1d, 0x00, 0x17}},
		rawExt{typ: extSupportedPoints, data: []byte{0x01, 0x00}},
		rawExt{typ: extSignatureAlgorithms, data: []byte{0x00, 0x04, 0x04, 0x03, 0x08, 0x04}},
		rawExt{typ: extSignatureAlgsCert, data: []byte{0x00, 0x02, 0x04, 0x03}},
		rawExt{typ: extStatusRequest, data: []byte{0x01, 0x00, 0x00, 0x00, 0x00}},
		rawExt{typ: extExtendedMasterSecret, data: nil},
		rawExt{typ: extSCT, data: nil},
		rawExt{typ: extEarlyData, data: nil},
		rawExt{typ: extRenegotiationInfo, data: []byte{0x00}},
		rawExt{typ: extCookie, data: []byte{0x00, 0x02, 0xde, 0xad}},
		rawExt{typ: extPSKModes, data: []byte{0x01, 0x01}},
		rawExt{typ: extKeyShare, data: []byte{0x00, 0x08, 0x00, 0x1d, 0x00, 0x04, 1, 2, 3, 4}},
	)
	keyShareEmptyValid := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		buildALPNExt("h2"),
		rawExt{typ: extKeyShare, data: []byte{0x00, 0x00}},
	)
	keyShareTruncated := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extKeyShare, data: []byte{0x00, 0x06, 0x00, 0x1d, 0x00, 0x04, 1, 2}},
	)
	keyShareZeroKeyLen := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extKeyShare, data: []byte{0x00, 0x04, 0x00, 0x1d, 0x00, 0x00}},
	)
	keyShareTrailingByte := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extKeyShare, data: []byte{0x00, 0x05, 0x00, 0x1d, 0x00, 0x01, 0xaa, 0xff}},
	)
	supportedGroupsEmpty := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extSupportedGroups, data: []byte{0x00, 0x00}},
	)
	supportedGroupsOdd := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extSupportedGroups, data: []byte{0x00, 0x03, 0x00, 0x1d, 0x00}},
	)
	supportedGroupsTrailing := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extSupportedGroups, data: []byte{0x00, 0x02, 0x00, 0x1d, 0xff}},
	)
	sigAlgsEmpty := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extSignatureAlgorithms, data: []byte{0x00, 0x00}},
	)
	sigAlgsOdd := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extSignatureAlgorithms, data: []byte{0x00, 0x03, 0x04, 0x03, 0x00}},
	)
	sigAlgsCertTruncated := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extSignatureAlgsCert, data: []byte{0x00, 0x04, 0x04, 0x03}},
	)
	pskModesTruncated := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extPSKModes, data: []byte{0x02, 0x01}},
	)
	pskModesTrailing := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extPSKModes, data: []byte{0x01, 0x01, 0xff}},
	)
	ecPointsEmpty := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extSupportedPoints, data: []byte{0x00}},
	)
	emsNonEmpty := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extExtendedMasterSecret, data: []byte{0x00}},
	)
	statusReqTruncated := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extStatusRequest, data: []byte{0x01, 0x00, 0x02, 0xaa}},
	)
	cookieEmpty := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extCookie, data: []byte{0x00, 0x00}},
	)
	renegTrailing := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extRenegotiationInfo, data: []byte{0x00, 0xff}},
	)
	echInnerValid := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extEncryptedClientHello, data: []byte{0x01}},
	)
	echInnerTrailing := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extEncryptedClientHello, data: []byte{0x01, 0x00}},
	)
	echOuterValid := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extEncryptedClientHello, data: []byte{0x00, 0x00, 0x01, 0x00, 0x01, 0x07, 0x00, 0x02, 0xaa, 0xbb, 0x00, 0x02, 0xcc, 0xdd}},
	)
	echOuterTruncated := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extEncryptedClientHello, data: []byte{0x00, 0x00, 0x01, 0x00, 0x01, 0x07, 0x00, 0x04, 0xaa}},
	)
	echInvalidType := buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniEntry(0, testServerName)),
		buildSupportedVersionsExt(tls.VersionTLS13),
		rawExt{typ: extEncryptedClientHello, data: []byte{0x02}},
	)
	fragHighSecondRecordVer := func() []byte {
		b := splitIntoTLSRecords(validTLS13H2, 37)
		b[5+37+1] = 0x30
		return b
	}()
	emptyHandshakeRec := []byte{0x16, 0x03, 0x01, 0x00, 0x00}
	wrongHandshakeType := func() []byte {
		b := bytes.Clone(validTLS13H2)
		b[5] = 0x02
		return b
	}()
	trailingBodyByte := func() []byte {
		b := bytes.Clone(validTLS13H2)
		b = append(b, 0x00)
		recLen := int(binary.BigEndian.Uint16(b[3:5])) + 1
		binary.BigEndian.PutUint16(b[3:5], uint16(recLen)) //nolint:gosec // test fixture record fits in uint16
		hsLen := (int(b[6])<<16 | int(b[7])<<8 | int(b[8])) + 1
		b[6] = byte(hsLen >> 16) //nolint:gosec // test fixture handshake fits in uint24
		b[7] = byte(hsLen >> 8)  //nolint:gosec // test fixture handshake fits in uint24
		b[8] = byte(hsLen)       //nolint:gosec // test fixture handshake fits in uint24
		return b
	}()

	cases := []struct {
		name      string
		raw       []byte
		maxBytes  int
		chunkSize int
	}{
		{"valid_tls13_h2", validTLS13H2, 16 * 1024, 0},
		{"valid_tls13_h2_byte_by_byte", validTLS13H2, 16 * 1024, 1},
		{"tls12_only", tls12Only, 16 * 1024, 0},
		{"non_h2_alpn", nonH2ALPN, 16 * 1024, 0},
		{"multi_alpn", multiALPN, 16 * 1024, 0},
		{"missing_sni", noSNI, 16 * 1024, 0},
		{"ip_literal_from_tls", ipLiteralFromTLS, 16 * 1024, 0},
		{"ip_literal_raw_sni", ipLiteralRawSNI, 16 * 1024, 0},
		{"uppercase_sni", uppercaseSNI, 16 * 1024, 0},
		{"trailing_dot_sni", trailingDotSNI, 16 * 1024, 0},
		{"duplicate_sni", duplicateSNI, 16 * 1024, 0},
		{"duplicate_extension_id", duplicateExtID, 16 * 1024, 0},
		{"non_zero_sni_type_plus_host", nonZeroSNITypePlusHost, 16 * 1024, 0},
		{"grease_values", greaseHello, 16 * 1024, 0},
		{"no_extensions", noExtensions, 16 * 1024, 0},
		{"fragmented_37B", splitIntoTLSRecords(validTLS13H2, 37), 16 * 1024, 19},
		{"fragmented_2B_splits_handshake_hdr", splitIntoTLSRecords(validTLS13H2, 2), 16 * 1024, 3},
		{"oversized_exact_minus_1", validTLS13H2, len(validTLS13H2) - 1, 0},
		{"oversized_fragmented", splitIntoTLSRecords(validTLS13H2, 37), 64, 0},
		{"truncated_record_header", validTLS13H2[:3], 16 * 1024, 0},
		{"truncated_record_body", validTLS13H2[:20], 16 * 1024, 0},
		{"truncated_extension", validTLS13H2[:len(validTLS13H2)-5], 16 * 1024, 0},
		{"empty_sni_list", emptySNIList, 16 * 1024, 0},
		{"empty_sni_name", emptySNIName, 16 * 1024, 0},
		{"trailing_sni_byte", trailingSNIByte, 16 * 1024, 0},
		{"empty_alpn_proto", emptyALPNProto, 16 * 1024, 0},
		{"odd_supported_versions", oddSupportedVersions, 16 * 1024, 0},
		{"empty_supported_versions", emptySupportedVersions, 16 * 1024, 0},
		{"psk_not_last", pskNotLast, 16 * 1024, 0},
		{"psk_valid_single", pskValidSingle, 16 * 1024, 0},
		{"psk_valid_multi", pskValidMulti, 16 * 1024, 0},
		{"psk_empty_identities", pskEmptyIdentities, 16 * 1024, 0},
		{"psk_zero_len_identity", pskZeroLenIdentity, 16 * 1024, 0},
		{"psk_truncated_identity_age", pskTruncatedIdentityAge, 16 * 1024, 0},
		{"psk_missing_binders", pskMissingBinders, 16 * 1024, 0},
		{"psk_empty_binders", pskEmptyBinders, 16 * 1024, 0},
		{"psk_zero_len_binder", pskZeroLenBinder, 16 * 1024, 0},
		{"psk_truncated_binder", pskTruncatedBinder, 16 * 1024, 0},
		{"psk_trailing_garbage", pskTrailingGarbage, 16 * 1024, 0},
		{"known_exts_valid", knownExtsValid, 16 * 1024, 0},
		{"key_share_empty_valid", keyShareEmptyValid, 16 * 1024, 0},
		{"key_share_truncated", keyShareTruncated, 16 * 1024, 0},
		{"key_share_zero_key_len", keyShareZeroKeyLen, 16 * 1024, 0},
		{"key_share_trailing_byte", keyShareTrailingByte, 16 * 1024, 0},
		{"supported_groups_empty", supportedGroupsEmpty, 16 * 1024, 0},
		{"supported_groups_odd", supportedGroupsOdd, 16 * 1024, 0},
		{"supported_groups_trailing", supportedGroupsTrailing, 16 * 1024, 0},
		{"sig_algs_empty", sigAlgsEmpty, 16 * 1024, 0},
		{"sig_algs_odd", sigAlgsOdd, 16 * 1024, 0},
		{"sig_algs_cert_truncated", sigAlgsCertTruncated, 16 * 1024, 0},
		{"psk_modes_truncated", pskModesTruncated, 16 * 1024, 0},
		{"psk_modes_trailing", pskModesTrailing, 16 * 1024, 0},
		{"ec_points_empty", ecPointsEmpty, 16 * 1024, 0},
		{"ems_non_empty", emsNonEmpty, 16 * 1024, 0},
		{"status_req_truncated", statusReqTruncated, 16 * 1024, 0},
		{"cookie_empty", cookieEmpty, 16 * 1024, 0},
		{"reneg_trailing", renegTrailing, 16 * 1024, 0},
		{"ech_inner_valid", echInnerValid, 16 * 1024, 0},
		{"ech_inner_trailing", echInnerTrailing, 16 * 1024, 0},
		{"ech_outer_valid", echOuterValid, 16 * 1024, 0},
		{"ech_outer_truncated", echOuterTruncated, 16 * 1024, 0},
		{"ech_invalid_type", echInvalidType, 16 * 1024, 0},
		{"frag_high_second_record_ver", fragHighSecondRecordVer, 16 * 1024, 0},
		{"empty_handshake_record", emptyHandshakeRec, 16 * 1024, 0},
		{"wrong_handshake_type", wrongHandshakeType, 16 * 1024, 0},
		{"trailing_body_byte", trailingBodyByte, 16 * 1024, 0},
		{"garbage_http", []byte("GET / HTTP/1.1\r\nHost: tunnel.example.com\r\n\r\n"), 16 * 1024, 0},
		{"garbage_zeros", make([]byte, 64), 16 * 1024, 0},
		{"wrong_record_version_high", []byte{0x16, 0x10, 0x00, 0x00, 0x05, 1, 2, 3, 4, 5}, 16 * 1024, 0},
		{"empty_input", nil, 16 * 1024, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cGot, cRef sliceConn
			cGot.reset(tc.raw, tc.chunkSize)
			cRef.reset(tc.raw, tc.chunkSize)

			gotInfo, gotRaw, gotErr := readClientHello(&cGot, tc.maxBytes)
			refInfo, refRaw, refErr := readClientHelloRef(&cRef, tc.maxBytes)

			if (gotErr == nil) != (refErr == nil) {
				t.Fatalf("parse mismatch: gotErr=%v refErr=%v", gotErr, refErr)
			}
			if gotErr != nil {
				if !errors.Is(gotErr, errBadHello) {
					t.Fatalf("gotErr=%v must wrap errBadHello", gotErr)
				}
				return
			}
			if !bytes.Equal(gotRaw, refRaw) {
				t.Fatalf("raw bytes mismatch: got %d bytes, ref %d bytes", len(gotRaw), len(refRaw))
			}
			if string(gotInfo.sni) != refInfo.ServerName {
				t.Fatalf("SNI mismatch: got %q, ref %q", gotInfo.sni, refInfo.ServerName)
			}
			for _, requireH2 := range []bool{true, false} {
				gotCheck := gotInfo.check(testServerName, requireH2)
				refCheck := refInfo.check(testServerName, requireH2)
				if !errors.Is(gotCheck, refCheck) || !errors.Is(refCheck, gotCheck) {
					t.Fatalf("check(requireH2=%v) mismatch: got=%v ref=%v", requireH2, gotCheck, refCheck)
				}
			}
		})
	}
}

func FuzzReadClientHello(f *testing.F) {
	f.Add(buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniTestEntry{0, testServerName}),
		buildSupportedVersionsExt(tls.VersionTLS13, tls.VersionTLS12),
		buildALPNExt("h2"),
	))
	f.Add(splitIntoTLSRecords(buildRawClientHello(tls.VersionTLS12, []uint16{0x1301}, true,
		buildSNIExt(sniTestEntry{0, testServerName}),
		buildSupportedVersionsExt(tls.VersionTLS13),
		buildALPNExt("http/1.1", "h2"),
	), 17))
	f.Add([]byte("GET / HTTP/1.1\r\n\r\n"))
	f.Add([]byte{0x16, 0x03, 0x01, 0x00, 0x04, 0x01, 0x00, 0x00, 0x00})

	f.Fuzz(func(t *testing.T, data []byte) {
		const maxBytes = 4096
		var cGot, cRef sliceConn
		cGot.reset(data, 0)
		cRef.reset(data, 0)

		gotInfo, gotRaw, gotErr := readClientHello(&cGot, maxBytes)
		refInfo, _, refErr := readClientHelloRef(&cRef, maxBytes)

		if gotErr == nil {
			if len(gotRaw) == 0 || len(gotRaw) > maxBytes {
				t.Fatalf("invalid raw length %d (max %d)", len(gotRaw), maxBytes)
			}
			if !bytes.Equal(gotRaw, data[:len(gotRaw)]) {
				t.Fatal("raw bytes are not an exact prefix of input")
			}
		} else if !errors.Is(gotErr, errBadHello) {
			t.Fatalf("error %v does not wrap errBadHello", gotErr)
		}

		if refErr == nil {
			if gotErr != nil {
				t.Fatalf("parser rejected ClientHello accepted by crypto/tls: %v", gotErr)
			}
			if string(gotInfo.sni) != refInfo.ServerName {
				t.Fatalf("SNI mismatch: got %q, ref %q", gotInfo.sni, refInfo.ServerName)
			}
			refHasH2 := slices.Contains(refInfo.ALPN, "h2")
			if gotInfo.hasH2 != refHasH2 {
				t.Fatalf("hasH2 mismatch: got %v, ref %v", gotInfo.hasH2, refHasH2)
			}
			if gotInfo.hasTLS13 && !slices.Contains(refInfo.SupportedVersions, tls.VersionTLS13) {
				t.Fatal("parser reported TLS 1.3 when crypto/tls did not")
			}
		} else if gotErr == nil {
			t.Fatalf("parser accepted ClientHello rejected by crypto/tls: refErr=%v", refErr)
		}
	})
}
