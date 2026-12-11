package magpieplugin

import (
	"net/http"
	"net/url"
	"testing"
)

func TestInstallProxyRequiresAuthAndBlocksPrivateAndMetadata(t *testing.T) {
	px, err := startInstallProxy()
	if err != nil {
		t.Fatalf("startInstallProxy: %v", err)
	}
	defer px.close()

	pu, err := url.Parse(px.url)
	if err != nil {
		t.Fatalf("parse proxy url: %v", err)
	}
	unauthURL := &url.URL{Scheme: pu.Scheme, Host: pu.Host}

	// Unauthenticated request must be rejected with 407.
	unauthClient := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(unauthURL)}}
	resp, err := unauthClient.Get("http://169.254.169.254/latest/meta-data/")
	if err != nil {
		t.Fatalf("unauth GET error: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusProxyAuthRequired {
		t.Fatalf("unauth status = %d, want 407", resp.StatusCode)
	}

	// Authenticated request to metadata/private/loopback must be blocked with 403.
	authClient := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu)}}
	for _, target := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/pkg.tgz",
		"http://127.0.0.1:8080/pkg.tgz",
	} {
		r, gerr := authClient.Get(target)
		if gerr != nil {
			t.Fatalf("GET %s via proxy error: %v", target, gerr)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusForbidden {
			t.Errorf("GET %s status = %d, want 403", target, r.StatusCode)
		}
	}

	// CONNECT to metadata/private must also be blocked.
	for _, target := range []string{"https://169.254.169.254/secret", "https://10.0.0.1:443/pkg.tgz"} {
		r, gerr := authClient.Get(target)
		if gerr == nil {
			_ = r.Body.Close()
			t.Errorf("CONNECT %s unexpectedly succeeded with status %d", target, r.StatusCode)
		}
	}
}
