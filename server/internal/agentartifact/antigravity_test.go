package agentartifact

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAntigravityManifestDiscovererOfficial(t *testing.T) {
	x64Sum := strings.Repeat("A", 128)
	armSum := strings.Repeat("b", 128)
	x64URL := "https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.27-5842117080252417/linux-x64/cli_linux_x64.tar.gz"
	armURL := "https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.27-5842117080252417/linux-arm/cli_linux_arm64.tar.gz"

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifests/linux_amd64.json":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"version": "1.5.27",
				"url":     x64URL,
				"sha512":  x64Sum,
			})
		case "/manifests/linux_arm64.json":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"version": "1.5.27",
				"url":     armURL,
				"sha512":  armSum,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	d := &AntigravityManifestDiscoverer{
		ManifestBase: srv.URL + "/manifests",
		HTTP:         srv.Client(),
	}

	got, skipped, err := d.DiscoverManifestVersions(t.Context(), ManifestSourceAntigravity, ">=1.5.26 <2.0.0", map[string]bool{"1.5.26": true})
	if err != nil {
		t.Fatalf("DiscoverManifestVersions: %v", err)
	}
	if skipped != 0 || len(got) != 1 {
		t.Fatalf("got=%+v skipped=%d, want 1 discovered", got, skipped)
	}
	v := got[0]
	if v.Version != "1.5.27" {
		t.Fatalf("version = %q, want 1.5.27", v.Version)
	}
	if b := v.Binary["linux-x64"]; b.URL != x64URL || b.SHA512 != strings.ToLower(x64Sum) || b.Command != "antigravity" {
		t.Fatalf("linux-x64 = %+v", b)
	}
	if b := v.Binary["linux-arm64"]; b.URL != armURL || b.SHA512 != armSum || b.Command != "antigravity" {
		t.Fatalf("linux-arm64 = %+v", b)
	}

	// Already existing version is skipped (tombstone).
	got, skipped, err = d.DiscoverManifestVersions(t.Context(), ManifestSourceAntigravity, ">=1.5.26 <2.0.0", map[string]bool{"1.5.27": true})
	if err != nil || len(got) != 0 || skipped != 1 {
		t.Fatalf("existing tombstone: got=%+v skipped=%d err=%v", got, skipped, err)
	}

	// Out-of-range version is skipped.
	got, skipped, err = d.DiscoverManifestVersions(t.Context(), ManifestSourceAntigravity, ">=2.0.0", nil)
	if err != nil || len(got) != 0 || skipped != 1 {
		t.Fatalf("out of range: got=%+v skipped=%d err=%v", got, skipped, err)
	}
}

func TestAntigravityManifestDiscovererCustomMirrorAndGuards(t *testing.T) {
	sum := strings.Repeat("c", 128)
	var mode string
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "mirror":
			file := "cli_linux_x64.tar.gz"
			if strings.HasSuffix(r.URL.Path, "linux_arm64.json") {
				file = "cli_linux_arm64.tar.gz"
			}
			_ = json.NewEncoder(w).Encode(map[string]string{
				"version": "1.6.0",
				"url":     srv.URL + "/releases/1.6.0/" + file,
				"sha512":  sum,
			})
		case "mismatch":
			ver := "1.6.0"
			folder, file := "linux-x64", "cli_linux_x64.tar.gz"
			if strings.HasSuffix(r.URL.Path, "linux_arm64.json") {
				ver = "1.5.27"
				folder, file = "linux-arm", "cli_linux_arm64.tar.gz"
			}
			_ = json.NewEncoder(w).Encode(map[string]string{
				"version": ver,
				"url":     "https://storage.googleapis.com/antigravity-public/antigravity-cli/" + ver + "-123/" + folder + "/" + file,
				"sha512":  sum,
			})
		case "evil-url":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"version": "1.6.0",
				"url":     "https://evil.example.com/cli_linux_x64.tar.gz",
				"sha512":  sum,
			})
		case "bad-sha":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"version": "1.6.0",
				"url":     "https://storage.googleapis.com/antigravity-public/antigravity-cli/1.6.0-123/linux-x64/cli_linux_x64.tar.gz",
				"sha512":  "not-a-sha512",
			})
		}
	}))
	defer srv.Close()

	d := &AntigravityManifestDiscoverer{ManifestBase: srv.URL + "/manifests", HTTP: srv.Client()}

	mode = "mirror"
	got, skipped, err := d.DiscoverManifestVersions(t.Context(), ManifestSourceAntigravity, "", nil)
	if err != nil || skipped != 0 || len(got) != 1 || got[0].Version != "1.6.0" {
		t.Fatalf("custom mirror failed: got=%+v skipped=%d err=%v", got, skipped, err)
	}

	mode = "mismatch"
	got, skipped, err = d.DiscoverManifestVersions(t.Context(), ManifestSourceAntigravity, "", nil)
	if err != nil || len(got) != 0 || skipped != 1 {
		t.Fatalf("arch version mismatch must skip safely: got=%+v skipped=%d err=%v", got, skipped, err)
	}

	mode = "evil-url"
	if _, _, err := d.DiscoverManifestVersions(t.Context(), ManifestSourceAntigravity, "", nil); err == nil {
		t.Fatal("expected error for unexpected download host")
	}

	mode = "bad-sha"
	if _, _, err := d.DiscoverManifestVersions(t.Context(), ManifestSourceAntigravity, "", nil); err == nil {
		t.Fatal("expected error for malformed sha512")
	}

	if _, _, err := d.DiscoverManifestVersions(t.Context(), "other", "", nil); err == nil {
		t.Fatal("expected error for unsupported manifest key")
	}
}
