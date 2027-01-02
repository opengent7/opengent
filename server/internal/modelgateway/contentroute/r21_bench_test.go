package contentroute

import (
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
)

func BenchmarkR21MatchRuleWithIndex(b *testing.B) {
	largeUser := strings.Repeat("Review the Model Gateway hot path for CPU cliffs and excessive allocations. ", (1<<20)/76+1)
	if len(largeUser) > 1<<20 {
		largeUser = largeUser[:1<<20]
	}

	hasToolsTrue := true
	hasToolsFalse := false
	hasImagesTrue := true
	minLarge := 2 << 20

	metaRules := []domain.ContentRoutingRule{
		{ID: "r1", Name: "images-only", HasImages: &hasImagesTrue, TargetMemberIndex: 1},
		{ID: "r2", Name: "huge-chars", MinMessageChars: &minLarge, TargetMemberIndex: 2},
		{ID: "r3", Name: "no-tools-kw", HasTools: &hasToolsFalse, Keywords: []string{"refactor", "architecture"}, TargetMemberIndex: 3},
		{ID: "r4", Name: "tools-route", HasTools: &hasToolsTrue, TargetMemberIndex: 1},
	}

	f := Features{
		HasTools:     true,
		HasImages:    false,
		MessageChars: len(largeUser),
		LastUserText: largeUser,
	}

	b.Run("1MB_MetadataRuleMatchedBeforeKeyword", func(b *testing.B) {
		b.SetBytes(int64(len(largeUser)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			dec, idx, ok := MatchRuleWithIndex(metaRules, f)
			if !ok || idx != 3 || dec.MemberIndex != 1 {
				b.Fatalf("unexpected match: dec=%+v idx=%d ok=%v", dec, idx, ok)
			}
		}
	})

	noMatchRules := metaRules[:3]
	b.Run("1MB_NoRuleReachedKeyword", func(b *testing.B) {
		b.SetBytes(int64(len(largeUser)))
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			_, _, ok := MatchRuleWithIndex(noMatchRules, f)
			if ok {
				b.Fatal("unexpected match")
			}
		}
	})
}
