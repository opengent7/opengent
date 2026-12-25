package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateVersionAndImage(t *testing.T) {
	for v, ok := range map[string]bool{"2.1.286": true, "rt-1.3.0": true, "0.0.46-nightly.20261010.2922": true, "1.0.0+build.1": true, "": false, "-1": false, "a b": false} {
		if got := ValidateVersion(v) == nil; got != ok {
			t.Errorf("version %q: %v", v, got)
		}
	}
	digest := strings.Repeat("a", 64)
	for ref, ok := range map[string]bool{
		"ghcr.io/opengent7/runtime@sha256:" + digest: true,
		"runtime@sha256:" + digest:                   true,
		"ghcr.io/opengent7/runtime:latest":           false,
		"runtime@sha256:" + digest[:63]:              false,
		"runtime@sha256:" + strings.ToUpper(digest):  false,
	} {
		if got := ValidateImageRef(ref) == nil; got != ok {
			t.Errorf("image %q: %v", ref, got)
		}
	}
}

func TestNextAgentVersionStatus(t *testing.T) {
	all := []string{AgentVersionDiscovered, AgentVersionTesting, AgentVersionVerified, AgentVersionPublished, AgentVersionDeprecated, AgentVersionBlocked}
	want := map[string]map[string]string{
		"verify":    {AgentVersionDiscovered: AgentVersionVerified, AgentVersionTesting: AgentVersionVerified},
		"publish":   {AgentVersionVerified: AgentVersionPublished, AgentVersionDeprecated: AgentVersionPublished, AgentVersionPublished: AgentVersionPublished},
		"deprecate": {AgentVersionPublished: AgentVersionDeprecated},
		"block": {
			AgentVersionDiscovered: AgentVersionBlocked, AgentVersionTesting: AgentVersionBlocked, AgentVersionVerified: AgentVersionBlocked,
			AgentVersionPublished: AgentVersionBlocked, AgentVersionDeprecated: AgentVersionBlocked,
		},
	}
	for op, row := range want {
		for _, cur := range all {
			got, err := NextAgentVersionStatus(cur, op)
			if exp, ok := row[cur]; ok {
				if err != nil || got != exp {
					t.Errorf("%s %s: got %q %v, want %q", op, cur, got, err, exp)
				}
			} else if !errors.Is(err, ErrInvalidVersionOperation) {
				t.Errorf("%s %s must be rejected, got %q", op, cur, got)
			}
		}
	}
}

func TestNextRuntimeStatus(t *testing.T) {
	cases := []struct {
		cur, op   string
		isDefault bool
		want      string
		err       error
	}{
		{RuntimeTesting, "publish", false, RuntimePublished, nil},
		{RuntimeDeprecated, "publish", false, RuntimePublished, nil},
		{RuntimePublished, "publish", false, "", ErrInvalidVersionOperation},
		{RuntimeBlocked, "publish", false, "", ErrInvalidVersionOperation},
		{RuntimePublished, "deprecate", false, RuntimeDeprecated, nil},
		{RuntimeTesting, "deprecate", false, "", ErrInvalidVersionOperation},
		{RuntimePublished, "deprecate", true, "", ErrDefaultRuntimeBlocked},
		{RuntimeTesting, "block", false, RuntimeBlocked, nil},
		{RuntimePublished, "block", true, "", ErrDefaultRuntimeBlocked},
		{RuntimeBlocked, "block", false, "", ErrInvalidVersionOperation},
	}
	for _, tc := range cases {
		got, err := NextRuntimeStatus(tc.cur, tc.op, tc.isDefault)
		if got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("%s %s default=%v: got %q %v", tc.cur, tc.op, tc.isDefault, got, err)
		}
	}
	if ValidateChannel("stable") != nil || ValidateChannel("nightly") == nil {
		t.Error("channel validation")
	}
}

func TestRuntimeFeatureIDECodeServer(t *testing.T) {
	got, err := NormalizeRuntimeFeatures([]string{"ide:code-server", "trusted_issuer", "ide:code-server"})
	if err != nil || len(got) != 2 || got[0] != "ide:code-server" || got[1] != "trusted_issuer" {
		t.Fatalf("got %v err %v", got, err)
	}
	for _, f := range []string{"ide:vscode", "ide:", "code-server"} {
		if _, err := NormalizeRuntimeFeatures([]string{f}); !errors.Is(err, ErrUnknownRuntimeFeature) {
			t.Errorf("%q: err = %v", f, err)
		}
	}
	for _, tc := range []struct {
		features []string
		want     bool
	}{
		{nil, false},
		{[]string{"trusted_issuer", "mcp_assertion", "acp:qwen-code"}, false},
		{[]string{"ide:code-server"}, true},
		{[]string{"trusted_issuer", "ide:code-server"}, true},
	} {
		if got := RuntimeSupportsIDE(tc.features); got != tc.want {
			t.Errorf("%v: got %v", tc.features, got)
		}
	}
}

func TestClientVersionMeetsMinimum(t *testing.T) {
	cases := []struct {
		name    string
		client  string
		minimum string
		wantOK  bool
		wantErr bool
	}{
		{"empty client allowed", "", "0.2.0", true, false},
		{"empty minimum allowed", "0.1.0", "", true, false},
		{"equal allowed", "0.2.0", "0.2.0", true, false},
		{"v prefix equal allowed", "v0.2.0", "0.2.0", true, false},
		{"above allowed", "0.2.1", "0.2.0", true, false},
		{"build metadata allowed", "0.2.0+build.1", "0.2.0", true, false},
		{"below rejected", "0.1.9", "0.2.0", false, false},
		{"prerelease below release rejected", "0.2.0-rc.1", "0.2.0", false, false},
		{"higher prerelease allowed", "0.2.1-og-11aa99c1fb", "0.2.0", true, false},
		{"malformed client version returns error", "not-a-semver", "0.2.0", false, true},
		{"unparseable legacy minimum ignored", "0.1.0", "non-semver", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, err := ParseClientVersionEvidence(tc.client).MeetsMinimum(tc.minimum)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
		})
	}
}
