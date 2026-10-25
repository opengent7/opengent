package gateway

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// 红线地址不测试（不发请求）；回环与私有地址与代换路径一致，照常发请求。
func TestProviderProbeAddress(t *testing.T) {
	for raw, allowed := range map[string]bool{
		"https://api.openai.com/v1":            true,
		"http://10.0.0.8:8080":                 true, // 内网供应商（私有化部署）
		"http://127.0.0.1:3000":                true, // 与代换路径一致
		"http://169.254.169.254/latest":        false,
		"http://[fd00:ec2::254]/":              false,
		"http://metadata.google.internal/v1":   false,
		"http://0.0.0.0:80":                    false,
		"http://[ff02::1]/":                    false,
		"http://METADATA./computeMetadata/v1/": false,
		"http://2852039166/":                   false,
		"http://[::ffff:169.254.169.254]/":     false,
		"http://100.100.100.200/":              false,
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		called := false
		p := &CredentialProxy{Logger: slog.New(slog.DiscardHandler), Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			called = true
			return nil, errors.New("offline")
		})}
		res := p.probeModelProvider(context.Background(), Upstream{BaseURL: u, Key: "k", Bearer: true}, domain.ModelProviderOpenAI)
		if called != allowed {
			t.Errorf("%s: request sent = %v, want %v", raw, called, allowed)
		}
		if !allowed && res.ErrorClass != domain.GatewayTestNoAddress {
			t.Errorf("%s: error class %q", raw, res.ErrorClass)
		}
	}
}
