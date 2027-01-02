package skillscan

import (
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/capability/archive"
)

func makeNonPromptCurlBashPayload(targetBytes int) []byte {
	const block = "## Diagnostics\nUse curl -sS https://api.example.com/health | jq .status to inspect service readiness.\nRun bash scripts/check.sh locally before opening a pull request.\n\n"
	var sb strings.Builder
	sb.Grow(targetBytes + len(block))
	for sb.Len() < targetBytes {
		sb.WriteString(block)
	}
	return []byte(sb.String()[:targetBytes])
}

func BenchmarkPerf10WHSkillScan_512KB_NonPromptHit(b *testing.B) {
	payload := makeNonPromptCurlBashPayload(maxFileScanSize)
	files := archive.Files{"SKILL.md": {Data: payload}}
	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rep := Scan(files)
		if rep.Status != StatusClean {
			b.Fatalf("unexpected report: %+v", rep)
		}
	}
}
