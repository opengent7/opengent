package agentartifact

import (
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func testSHA512(seed string) string {
	sum := sha512.Sum512([]byte(seed))
	return "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
}

func TestDiscoverVersionsFiltersAndPinsPlatformDeps(t *testing.T) {
	main340 := testSHA512("main-340")
	main330 := testSHA512("main-330")
	x64Sum := testSHA512("linux-x64-340")
	armSum := testSHA512("linux-arm64-340")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/@anthropic-ai%2fclaude-code", "/@anthropic-ai/claude-code":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"dist-tags": map[string]string{"latest": "2.1.340"},
				"time": map[string]string{
					"2.1.340": "2026-12-10T00:00:00Z",
					"2.1.330": "2026-12-08T00:00:00Z",
				},
				"versions": map[string]any{
					"2.1.340": map[string]any{
						"name":    "@anthropic-ai/claude-code",
						"version": "2.1.340",
						"dist":    map[string]string{"integrity": main340},
						"optionalDependencies": map[string]string{
							"@anthropic-ai/claude-code-linux-x64":   "2.1.340",
							"@anthropic-ai/claude-code-linux-arm64": "2.1.340",
							"@anthropic-ai/claude-code-darwin-x64":  "2.1.340",
						},
					},
					"2.1.330": map[string]any{
						"name":    "@anthropic-ai/claude-code",
						"version": "2.1.330",
						"dist":    map[string]string{"integrity": main330},
					},
					"2.1.335": map[string]any{
						"name":       "@anthropic-ai/claude-code",
						"version":    "2.1.335",
						"deprecated": "broken build",
						"dist":       map[string]string{"integrity": testSHA512("dep")},
					},
					"2.2.0-beta.1": map[string]any{
						"name":    "@anthropic-ai/claude-code",
						"version": "2.2.0-beta.1",
						"dist":    map[string]string{"integrity": testSHA512("pre")},
					},
					"3.0.0": map[string]any{
						"name":    "@anthropic-ai/claude-code",
						"version": "3.0.0",
						"dist":    map[string]string{"integrity": testSHA512("v3")},
					},
				},
			})
		case "/@anthropic-ai%2fclaude-code-linux-x64/2.1.340", "/@anthropic-ai/claude-code-linux-x64/2.1.340":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "@anthropic-ai/claude-code-linux-x64", "version": "2.1.340",
				"os": []string{"linux"}, "cpu": []string{"x64"}, "libc": []string{"glibc"},
				"dist": map[string]string{"integrity": x64Sum},
			})
		case "/@anthropic-ai%2fclaude-code-linux-arm64/2.1.340", "/@anthropic-ai/claude-code-linux-arm64/2.1.340":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "@anthropic-ai/claude-code-linux-arm64", "version": "2.1.340",
				"os": []string{"linux"}, "cpu": []string{"arm64"}, "libc": []string{"glibc"},
				"dist": map[string]string{"integrity": armSum},
			})
		case "/@anthropic-ai%2fclaude-code-darwin-x64/2.1.340", "/@anthropic-ai/claude-code-darwin-x64/2.1.340":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "@anthropic-ai/claude-code-darwin-x64", "version": "2.1.340",
				"os": []string{"darwin"}, "cpu": []string{"x64"},
				"dist": map[string]string{"integrity": testSHA512("darwin")},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	builder := &NPMBuilder{Registry: srv.URL, HTTP: srv.Client()}
	existing := map[string]bool{"2.1.330": true}
	got, skipped, err := builder.DiscoverVersions(t.Context(), "@anthropic-ai/claude-code", ">=2.1.300 <3.0.0", existing, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 new version, got %+v (skipped=%d)", got, skipped)
	}
	v := got[0]
	if v.Version != "2.1.340" || v.Integrity != main340 || v.PublishedAt == nil {
		t.Fatalf("unexpected discovered version: %+v", v)
	}
	if len(v.PlatformPackages["linux-x64"]) != 1 || v.PlatformPackages["linux-x64"][0].Integrity != x64Sum {
		t.Fatalf("unexpected linux-x64 platform packages: %+v", v.PlatformPackages)
	}
	if len(v.PlatformPackages["linux-arm64"]) != 1 || v.PlatformPackages["linux-arm64"][0].Integrity != armSum {
		t.Fatalf("unexpected linux-arm64 platform packages: %+v", v.PlatformPackages)
	}
}

func TestExtractSHA512TokenSkipsInvalidPrefixTokens(t *testing.T) {
	valid := testSHA512("valid-token")
	cases := []struct {
		name   string
		in     string
		want   string
		wantOK bool
	}{
		{name: "leading invalid sha512 skipped", in: "sha512-invalid " + valid, want: valid, wantOK: true},
		{name: "strips query suffix", in: "sha512-invalid " + valid + "?algo=sri", want: valid, wantOK: true},
		{name: "skips sha256", in: "sha256-deadbeef " + valid, want: valid, wantOK: true},
		{name: "rejects only invalid", in: "sha512-invalid sha512-alsobad", want: "", wantOK: false},
		{name: "rejects empty", in: "", want: "", wantOK: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := extractSHA512Token(tc.in)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("extractSHA512Token(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}
