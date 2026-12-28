package pii

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func nestJSON(depth int, leaf string) string {
	return strings.Repeat(`{"n":`, depth) + leaf + strings.Repeat(`}`, depth)
}

func TestDeeplyNestedToolArgumentsMaskAndRestoreAcrossProtocols(t *testing.T) {
	const secretEmail = "alice.secret@example.com"
	depths := []int{127, 128, 129, 512}
	cases := []struct {
		name  string
		proto wire.Protocol
		build func(depth int) string
	}{
		{
			name:  "anthropic tool_use.input",
			proto: wire.Anthropic,
			build: func(depth int) string {
				return fmt.Sprintf(`{"model":"claude-sonnet-5","max_tokens":64,"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"tu_1","name":"lookup","input":%s}]}]}`,
					nestJSON(depth, `"`+secretEmail+`"`))
			},
		},
		{
			name:  "gemini functionCall.args",
			proto: wire.Gemini,
			build: func(depth int) string {
				return fmt.Sprintf(`{"contents":[{"role":"model","parts":[{"functionCall":{"name":"lookup","args":%s}}]}]}`,
					nestJSON(depth, `"`+secretEmail+`"`))
			},
		},
		{
			name:  "responses function_call arguments and input",
			proto: wire.Responses,
			build: func(depth int) string {
				return fmt.Sprintf(`{"model":"gpt-5","input":[{"type":"function_call","name":"lookup","arguments":%s}]}`,
					nestJSON(depth, `"`+secretEmail+`"`))
			},
		},
	}

	for _, tc := range cases {
		for _, depth := range depths {
			t.Run(fmt.Sprintf("%s/depth=%d", tc.name, depth), func(t *testing.T) {
				reg := NewRegistry(16)
				sess := reg.NewSession("tnt_depth")
				raw := []byte(tc.build(depth))
				masked, changed := MaskRequestBodyWithConfig(tc.proto, raw, sess, DefaultConfig())
				if !changed {
					t.Fatalf("expected PII at depth %d to be masked", depth)
				}
				if bytes.Contains(masked, []byte(secretEmail)) {
					t.Fatalf("plaintext PII leaked at depth %d", depth)
				}
				restored := restoreJSONBody(masked, sess)
				if !bytes.Contains(restored, []byte(secretEmail)) {
					t.Fatalf("expected PII at depth %d to round-trip restore", depth)
				}
			})
		}
	}
}
