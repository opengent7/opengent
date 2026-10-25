package domain

import (
	"errors"
	"slices"
	"testing"
)

func TestCheckArtifactTarget(t *testing.T) {
	npm := AgentSource{NPM: "@openai/codex"}
	script := AgentSource{URL: "https://cursor.com/install"}
	cases := []struct {
		name   string
		kind   string
		status string
		src    AgentSource
		fetch  bool
		want   error
	}{
		{"builtin npm fetch", AgentKindBuiltin, AgentVersionDiscovered, npm, true, nil},
		{"builtin npm upload", AgentKindBuiltin, AgentVersionPublished, npm, false, nil},
		{"deprecated ok", AgentKindBuiltin, AgentVersionDeprecated, npm, true, nil},
		{"acp", AgentKindACP, AgentVersionPublished, npm, true, ErrArtifactsBuiltinOnly},
		{"acp upload", AgentKindACP, AgentVersionPublished, npm, false, ErrArtifactsBuiltinOnly},
		{"blocked fetch", AgentKindBuiltin, AgentVersionBlocked, npm, true, ErrArtifactVersionBlocked},
		{"blocked upload", AgentKindBuiltin, AgentVersionBlocked, script, false, ErrArtifactVersionBlocked},
		{"script fetch", AgentKindBuiltin, AgentVersionVerified, script, true, ErrArtifactNoNPMSource},
		{"script upload", AgentKindBuiltin, AgentVersionVerified, script, false, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := CheckArtifactTarget(c.kind, c.status, c.src, c.fetch); !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
		})
	}
}

func TestNormalizeArtifactPlatforms(t *testing.T) {
	if got, err := NormalizeArtifactPlatforms(nil); err != nil || !slices.Equal(got, []string{"linux-x64", "linux-arm64"}) {
		t.Fatalf("default: %v %v", got, err)
	}
	if got, err := NormalizeArtifactPlatforms([]string{"linux-arm64", "linux-arm64"}); err != nil || !slices.Equal(got, []string{"linux-arm64"}) {
		t.Fatalf("dedupe: %v %v", got, err)
	}
	if _, err := NormalizeArtifactPlatforms([]string{"darwin-arm64"}); !errors.Is(err, ErrInvalidArtifactPlatform) {
		t.Fatalf("invalid: %v", err)
	}
	if ArtifactFailureFinal(2) || !ArtifactFailureFinal(3) {
		t.Fatal("ArtifactFailureFinal")
	}
}

func TestParseAgentSource(t *testing.T) {
	s, err := ParseAgentSource([]byte(`{"npm":"@anthropic-ai/claude-code","entry":"node_modules/x-{platform}/claude"}`))
	if err != nil || s.NPM != "@anthropic-ai/claude-code" || s.Entry == "" {
		t.Fatalf("parse: %+v %v", s, err)
	}
	if s, err := ParseAgentSource(nil); err != nil || s != (AgentSource{}) {
		t.Fatalf("empty: %+v %v", s, err)
	}
	if _, err := ParseAgentSource([]byte(`[`)); err == nil {
		t.Fatal("bad json accepted")
	}
}
