package handler

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func TestClientVersionSurvivesGinReuse(t *testing.T) {
	c, engine := gin.CreateTestContext(httptest.NewRecorder())
	engine.ContextWithFallback = true
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	parent = auth.WithIdentity(parent, auth.Identity{UserID: "original"})
	parent = tenant.With(parent, tenant.Scope{TenantID: "tenant"})
	c.Request = httptest.NewRequestWithContext(parent, http.MethodGet, "/", nil)
	c.Request.Header.Add(service.ClientVersionHeader, "1.0")
	c.Request.Header.Add(service.ClientVersionHeader, "2.0")
	ctx := attachClientVersion(c)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	cancel()
	id, ok := auth.FromContext(ctx)
	scope, scoped := tenant.FromContext(ctx)
	if !ok || id.UserID != "original" || !scoped || scope.TenantID != "tenant" || ctx.Err() != context.Canceled {
		t.Fatal("client version context lost original identity, tenant or cancellation after Gin reuse")
	}
	if got := service.ClientVersionFromContext(ctx); got != "1.0,2.0" {
		t.Fatalf("client version = %q", got)
	}
}

type discoveryProbe struct {
	gen.StrictServerInterface
	client *http.Client
	last   context.Context
}

func (p *discoveryProbe) DiscoverMcpServerOAuth(ctx context.Context, _ gen.DiscoverMcpServerOAuthRequestObject) (gen.DiscoverMcpServerOAuthResponseObject, error) {
	p.last = ctx
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://discovery.invalid/", nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	return gen.DiscoverMcpServerOAuth200JSONResponse{}, resp.Body.Close()
}

func TestStrictHandlerKeepAliveContext(t *testing.T) {
	client, server := net.Pipe()
	defer func() { _ = client.Close() }()
	if err := client.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer func() { _ = server.Close() }()
		reader := bufio.NewReader(server)
		for {
			req, err := http.ReadRequest(reader)
			if err != nil {
				return
			}
			_ = req.Body.Close()
			if _, err := io.WriteString(server, "HTTP/1.1 204 No Content\r\n\r\n"); err != nil {
				return
			}
		}
	}()
	dial := make(chan net.Conn, 1)
	dial <- client
	close(dial)
	transport := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		conn, ok := <-dial
		if !ok {
			return nil, errors.New("expected HTTP keep-alive")
		}
		return conn, nil
	}}
	defer transport.CloseIdleConnections()
	probe := &discoveryProbe{client: &http.Client{Transport: transport}}
	strict := gen.NewStrictHandler(probe, []gen.StrictMiddlewareFunc{IsolateRequestContext})
	engine := gin.New()
	engine.ContextWithFallback = true
	engine.GET("/", func(c *gin.Context) {
		strict.DiscoverMcpServerOAuth(c, "mcp", gen.DiscoverMcpServerOAuthParams{})
		if probe.last == c {
			t.Fatal("strict handler received the pooled Gin context")
		}
	})
	for i := range 64 {
		parent, cancel := context.WithCancel(t.Context())
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, httptest.NewRequestWithContext(parent, http.MethodGet, "/", nil))
		cancel()
		if w.Code != http.StatusOK || w.Body.Len() == 0 || probe.last.Err() != context.Canceled {
			t.Fatalf("request %d: status=%d, body length=%d, context error=%v", i, w.Code, w.Body.Len(), probe.last.Err())
		}
	}
}
