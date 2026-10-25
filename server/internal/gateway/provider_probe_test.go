package gateway

import (
	"net/url"
	"testing"
)

func TestProviderProbeAddressAllowed(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://api.openai.com/v1":            true,
		"http://10.0.0.8:8080":                 true, // 内网供应商（私有化部署）
		"http://127.0.0.1:3000":                true, // 与代换路径一致
		"http://169.254.169.254/latest":        false,
		"http://[fd00:ec2::254]/":              false,
		"http://metadata.google.internal/v1":   false,
		"http://0.0.0.0:80":                    false,
		"http://[ff02::1]/":                    false,
		"http://METADATA./computeMetadata/v1/": false,
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := providerProbeAddressAllowed(u); got != want {
			t.Errorf("%s: got %v, want %v", raw, got, want)
		}
	}
}
