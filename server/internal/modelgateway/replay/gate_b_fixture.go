package replay

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/modelgateway/meter"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	DefaultGateBFixtureVersion = "gate-b-v1"
	DefaultGateBModel          = "replay-gate-b"
)

// GateBStepRequestBody returns the canonical synthetic request body pinned for a single CLI's
// deterministic Gate B replay interaction (zero secrets, zero real prompts).
func GateBStepRequestBody(cli string) []byte {
	c := strings.TrimSpace(cli)
	if c == "" {
		c = "t3"
	}
	return fmt.Appendf(nil,
		`{"messages":[{"content":"gate-b-verify","role":"user"}],"model":%q,"opengent_cli":%q,"stream":true}`,
		DefaultGateBModel, c,
	)
}

// DefaultGateBFixtureForCLIs builds the deterministic, digest-pinned synthetic Gate B fixture
// matching a RuntimeVersion variant's declared CLI list (D-143 / D-144).
func DefaultGateBFixtureForCLIs(clis []string) Fixture {
	norm := make([]string, 0, len(clis))
	for _, c := range clis {
		c = strings.TrimSpace(c)
		if c != "" && !slices.Contains(norm, c) {
			norm = append(norm, c)
		}
	}
	if len(norm) == 0 {
		norm = []string{"t3"}
	}
	slices.Sort(norm)

	steps := make([]Step, 0, len(norm))
	for i, cli := range norm {
		body := GateBStepRequestBody(cli)
		steps = append(steps, Step{
			Seq:                   i,
			Method:                http.MethodPost,
			Path:                  "v1/chat/completions",
			ExpectedRequestDigest: CanonicalRequestDigest(wire.Chat, http.MethodPost, "v1/chat/completions", body),
			StatusCode:            http.StatusOK,
			ContentType:           "text/event-stream; charset=utf-8",
			SSEChunks: []string{
				fmt.Sprintf("data: {\"id\":\"replay-gateb-%s-%d\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"gate-b-%s-ok\"},\"finish_reason\":\"stop\"}]}\n\n", cli, i, cli),
				"data: [DONE]\n\n",
			},
			Usage:          meter.Usage{Input: 16, Output: 8},
			RestartT3After: true,
		})
	}
	return Fixture{
		FixtureVersion:     DefaultGateBFixtureVersion,
		FixtureID:          "gate-b-" + strings.Join(norm, "-"),
		Protocol:           wire.Chat,
		RequiredT3Restarts: len(norm),
		Steps:              steps,
	}
}

// StandardD143CLIs lists all canonical modular CLI keys defined by D-143 in deterministic sorted order.
var StandardD143CLIs = []string{"antigravity", "claude-code", "codex", "opencode", "pi"}

// DefaultGateBFixtures returns the canonical built-in synthetic Gate B fixtures registered in
// Model Gateway's replay plugin for all standard D-143 runtime variants (base + all 2^5 CLI
// subsets including full) as well as legacy test aliases (claude, claude+codex).
func DefaultGateBFixtures() []Fixture {
	n := len(StandardD143CLIs)
	totalSubsets := 1 << n
	fixtures := make([]Fixture, 0, totalSubsets+2)
	seen := make(map[string]struct{}, totalSubsets+2)
	add := func(clis []string) {
		f := DefaultGateBFixtureForCLIs(clis)
		if _, dup := seen[f.FixtureID]; dup {
			return
		}
		seen[f.FixtureID] = struct{}{}
		fixtures = append(fixtures, f)
	}
	for mask := range totalSubsets {
		var subset []string
		for bit := range n {
			if mask&(1<<bit) != 0 {
				subset = append(subset, StandardD143CLIs[bit])
			}
		}
		add(subset)
	}
	// Legacy aliases retained for existing unit/integration tests.
	add([]string{"claude"})
	add([]string{"claude", "codex"})
	return fixtures
}
