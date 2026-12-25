package runtimeagent

import (
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pki"
)

func newBenchIdentity(b *testing.B) (*pki.CA, *Identity) {
	b.Helper()
	ca, _, _, err := pki.GenerateCA("Bench CA", clock.Real{})
	if err != nil {
		b.Fatal(err)
	}
	instID := ids.New(ids.Instance)
	key, csr, err := pki.NewKeyAndCSR(instID)
	if err != nil {
		b.Fatal(err)
	}
	leaf, err := ca.SignInstance(csr, instID, time.Hour)
	if err != nil {
		b.Fatal(err)
	}
	id := &Identity{
		dir: b.TempDir(),
		CA:  ca.Certificate(),
		crt: tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf},
	}
	if _, err := id.Placeholder(); err != nil {
		b.Fatal(err)
	}
	return ca, id
}

func BenchmarkIdentityPlaceholderSeq(b *testing.B) {
	_, id := newBenchIdentity(b)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		ph, err := id.Placeholder()
		if err != nil || ph == "" {
			b.Fatalf("Placeholder failed: %q %v", ph, err)
		}
	}
}

func BenchmarkIdentityPlaceholderPar(b *testing.B) {
	_, id := newBenchIdentity(b)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			ph, err := id.Placeholder()
			if err != nil || ph == "" {
				b.Errorf("Placeholder failed: %q %v", ph, err)
				return
			}
		}
	})
}

func BenchmarkIdentityPlaceholderReadOnlySeq(b *testing.B) {
	_, id := newBenchIdentity(b)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		ph, err := id.PlaceholderReadOnly()
		if err != nil || ph == "" {
			b.Fatalf("PlaceholderReadOnly failed: %q %v", ph, err)
		}
	}
}

func BenchmarkModelProxyMTLSConcurrent(b *testing.B) {
	ca, id := newBenchIdentity(b)
	var handshakes atomic.Int64
	payload := strings.Repeat("data: chunk\n\n", 1024)
	cred := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, payload)
	}))
	serverCert, err := ca.IssueServer([]string{"credentials.test"}, time.Hour)
	if err != nil {
		b.Fatal(err)
	}
	cred.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    ca.Pool(),
	}
	cred.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			handshakes.Add(1)
		}
	}
	cred.StartTLS()
	defer cred.Close()

	a, err := New(Config{
		ForwardAddr: "127.0.0.1:0", ControlAddr: "127.0.0.1:0", RuntimeAddr: "127.0.0.1:1",
		CA: ca.Certificate(), Init: &fakeInit{}, Version: "bench", Logger: quiet,
		ModelAddr: "127.0.0.1:0", CredentialEndpoint: strings.TrimPrefix(cred.URL, "https://"),
		CredentialServerName: "credentials.test",
	})
	if err != nil {
		b.Fatal(err)
	}
	a.SetIdentity(id)
	ph, err := id.Placeholder()
	if err != nil {
		b.Fatal(err)
	}
	proxy := &modelProxy{a: a}
	front := httptest.NewServer(proxy)
	defer front.Close()

	client := &http.Client{
		Transport: &http.Transport{
			MaxIdleConns:        64,
			MaxIdleConnsPerHost: 64,
		},
	}
	defer client.CloseIdleConnections()

	const concurrency = 16
	doWave := func() {
		var wg sync.WaitGroup
		wg.Add(concurrency)
		for range concurrency {
			go func() {
				defer wg.Done()
				req, err := http.NewRequest(http.MethodPost, front.URL+"/m/anthropic/v1/messages", strings.NewReader(`{"stream":true}`))
				if err != nil {
					b.Errorf("new req: %v", err)
					return
				}
				req.Header.Set("X-Api-Key", ph)
				resp, err := client.Do(req)
				if err != nil {
					b.Errorf("do req: %v", err)
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					b.Errorf("status = %d", resp.StatusCode)
				}
			}()
		}
		wg.Wait()
	}

	doWave()
	handshakes.Store(0)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		doWave()
	}
	b.StopTimer()
	b.ReportMetric(float64(handshakes.Load())/float64(b.N), "mtls_handshakes/wave")
}
