package e2b

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
)

func TestStartProcessRedactsEnvdAccessToken(t *testing.T) {
	const token = "envd-private-access-token-0001" //nolint:gosec // 脱敏回归专用的虚构令牌，不用于认证。
	for _, streamed := range []bool{false, true} {
		t.Run(map[bool]string{false: "routing error", true: "stream error"}[streamed], func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/octet-stream")
				message := "rejected access token " + r.Header.Get("X-Access-Token")
				if !streamed {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadGateway)
					if err := json.NewEncoder(w).Encode(map[string]string{"message": message}); err != nil {
						t.Error(err)
					}
					return
				}
				raw, err := json.Marshal(map[string]any{"error": map[string]string{"code": "unauthenticated", "message": message}})
				if err != nil {
					t.Error(err)
					return
				}
				var frame bytes.Buffer
				frame.WriteByte(2)
				if err := binary.Write(&frame, binary.BigEndian, uint32(len(raw))); err != nil { //nolint:gosec // 固定大小的测试消息。
					t.Error(err)
					return
				}
				frame.Write(raw)
				_, _ = w.Write(frame.Bytes())
			}))
			defer srv.Close()
			d := &Driver{HTTP: srv.Client()}
			err := d.wire().RunScript(context.Background(), sandbox.Target{SandboxURL: srv.URL}, e2bwire.Session{SandboxID: "sbx_test", EnvdAccessToken: token}, "true", nil, nil, e2bwire.RouteHeader)
			if err == nil || strings.Contains(err.Error(), token) || !strings.Contains(err.Error(), "[redacted]") {
				t.Fatalf("expected redacted process error, got %v", err)
			}
		})
	}
}

func TestCheckDoesNotEchoTheAPIKey(t *testing.T) {
	const key = "sk-REDLINE-sandbox-api-key-0001"
	for _, status := range []int{http.StatusUnauthorized, http.StatusBadRequest} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var seen []string
			for _, v := range r.Header {
				seen = append(seen, v...)
			}
			msg, _ := json.Marshal("rejected credential " + strings.Join(seen, " "))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"code":%d,"message":%s}`, status, msg)
		}))
		d := &Driver{HTTP: srv.Client()}
		res := d.Check(context.Background(), sandbox.Target{ID: "tgt_1", Endpoint: srv.URL, APIKey: key, Options: nil})
		srv.Close()
		if res.OK() || strings.Contains(fmt.Sprint(res), key) {
			t.Fatalf("HTTP %d: %+v", status, res)
		}
	}
}
