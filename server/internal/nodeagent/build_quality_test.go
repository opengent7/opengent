package nodeagent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type failingRegistryTransport struct{ token string }

func (f failingRegistryTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("registry rejected token " + f.token)
}

func TestBuildLogRedactsTokenAtChunkBoundary(t *testing.T) {
	a := New(nil, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	r := &recorder{}
	a.SetSender(r)
	secret := "registry-token-0123456789abcdef"
	log := newBuildLog(a, "cib_redacted", "tnt_a", 1<<20, []string{secret})
	input := strings.Repeat("a", domain.MaxBuildLogChunk-1024-len(secret)/2) + secret + "\n"
	_, _ = log.Write([]byte(input))
	log.Close()
	got, _ := r.logs()
	if strings.Contains(got, secret) || !strings.Contains(got, "[redacted]") {
		t.Fatal("build log did not redact the token spanning the chunk boundary")
	}
}

func TestBuildFailureStatusRedactsRegistryToken(t *testing.T) {
	env := newBuildEnv(t, "ok")
	m := buildMsg(t, env, "cib_redacted", testSpec)
	m.BaseAuth = &tunnelv1.RegistryAuth{Token: "base-token-0123456789abcdef"}
	env.agent.builds.opts.Transport = failingRegistryTransport{token: m.BaseAuth.Token}
	env.agent.runBuild(context.Background(), m)
	st := env.rec.final(t)
	if st.GetErrorCode() != domain.BuildErrPrepareFailed {
		t.Fatalf("error code = %q", st.GetErrorCode())
	}
	if strings.Contains(st.GetMessage(), m.BaseAuth.Token) || !strings.Contains(st.GetMessage(), "[redacted]") {
		t.Fatalf("unsanitized failure message: %q", st.GetMessage())
	}
}
