package agentartifact

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBuildReusesAndClosesDefaultConnections(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "success"
		if fail {
			name = "failure"
		}
		t.Run(name, func(t *testing.T) {
			r := &fakeRegistry{versions: map[string]map[string]map[string]any{}, tarballs: map[string][]byte{}}
			r.srv = httptest.NewUnstartedServer(http.HandlerFunc(r.serve))
			var opened atomic.Int32
			closed := make(chan struct{}, 10)
			r.srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateNew {
					opened.Add(1)
				}
				if state == http.StateClosed {
					closed <- struct{}{}
				}
			}
			r.srv.Start()
			t.Cleanup(r.srv.Close)
			r.add(t, "agent", "1.0.0", map[string]any{"bin": "cli.js"}, []tarEntry{{name: "package/cli.js", body: "stub"}})
			b := &NPMBuilder{Registry: r.srv.URL}
			req := BuildRequest{Agent: "agent", Version: "1.0.0", Platform: "linux-x64", Package: "agent"}
			if fail {
				req.Agent = "invalid/agent"
			}
			_, err := b.Build(t.Context(), req, io.Discard)
			if (err != nil) != fail {
				t.Fatalf("build error: %v", err)
			}
			if b.HTTP != nil {
				t.Fatal("build mutated the shared builder")
			}
			if got := opened.Load(); got != 1 {
				t.Errorf("opened %d connections, want one reused connection", got)
			}
			select {
			case <-closed:
			case <-time.After(time.Second):
				t.Fatal("build retained an idle connection")
			}
		})
	}
}

type failingNPMTransport struct{ err error }

func (f failingNPMTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, f.err
}

func TestNPMRequestErrorsDoNotExposeURLs(t *testing.T) {
	const secret = "private-signed-download-token"
	cause := context.DeadlineExceeded
	b := &NPMBuilder{HTTP: &http.Client{Transport: failingNPMTransport{err: cause}}}
	u := "https://registry.example/package?token=" + secret
	var out map[string]any
	err := b.getJSON(t.Context(), u, false, &out)
	if err == nil || strings.Contains(err.Error(), secret) || !errors.Is(err, cause) {
		t.Fatalf("metadata error must hide the URL and preserve its cause: %v", err)
	}
	p := resolvedPackage{meta: npmVersion{Name: "agent", Version: "1.0.0"}}
	p.meta.Dist.Tarball, p.meta.Dist.Integrity = u, integrityOf(nil)
	err = b.addPackage(t.Context(), nil, p)
	if err == nil || strings.Contains(err.Error(), secret) || !errors.Is(err, cause) {
		t.Fatalf("download error must hide the URL and preserve its cause: %v", err)
	}
	b.Registry = "invalid://user:" + secret + "@registry.example"
	_, err = b.registryURL("agent")
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("registry validation exposed credentials: %v", err)
	}
	_, err = b.resolveWithCache(t.Context(), nil, "agent", "https://user:"+secret+"@registry.example/agent.git")
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("dependency validation exposed credentials: %v", err)
	}
}
