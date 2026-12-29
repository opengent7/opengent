package egress

import (
	"bytes"
	"crypto/tls"
	"testing"
)

var benchSNISink string

func tls13ClientHello(tb testing.TB, serverName string) []byte {
	tb.Helper()
	var rec bytes.Buffer
	conn := scriptConn{r: bytes.NewReader(nil), w: &rec}
	_ = tls.Client(conn, &tls.Config{
		ServerName:         serverName,
		InsecureSkipVerify: true, //nolint:gosec // benchmark captures ClientHello wire bytes only
		MinVersion:         tls.VersionTLS13,
		NextProtos:         []string{"h2", "http/1.1"},
	}).Handshake()
	if rec.Len() == 0 {
		tb.Fatal("no TLS 1.3 ClientHello recorded")
	}
	return rec.Bytes()
}

func BenchmarkTLSServerName(b *testing.B) {
	hello13 := tls13ClientHello(b, "api.github.com")
	hello12 := clientHello(b, "raw.githubusercontent.com")
	noSNI := tls13ClientHello(b, "")
	truncated := hello13[:len(hello13)/2]

	cases := []struct {
		name string
		raw  []byte
	}{
		{"tls13_sni", hello13},
		{"tls12_sni", hello12},
		{"tls13_no_sni", noSNI},
		{"truncated", truncated},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var r bytes.Reader
			var s string
			for b.Loop() {
				r.Reset(tc.raw)
				var sb *tlsSniffBuf
				s, _, sb = sniffHostPooled(scriptConn{r: &r})
				if sb != nil {
					putTLSSniffBuf(sb)
				}
			}
			benchSNISink = s
		})
	}
}
