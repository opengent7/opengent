package clientinfo

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestWithTruncatesHeadersAtCharacterBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		want  string
	}{
		{name: "short", value: "客户端", want: "客户端"},
		{name: "ascii", value: strings.Repeat("a", 513), want: strings.Repeat("a", 512)},
		{name: "split rune", value: strings.Repeat("a", 511) + "界", want: strings.Repeat("a", 511)},
		{name: "complete rune", value: strings.Repeat("a", 509) + "界more", want: strings.Repeat("a", 509) + "界"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := Info{UserAgent: tc.value, AcceptLanguage: tc.value}
			got := From(With(context.Background(), info))
			require.Equal(t, tc.want, got.UserAgent)
			require.Equal(t, tc.want, got.AcceptLanguage)
			require.True(t, utf8.ValidString(got.UserAgent))
		})
	}
}

func TestWithPreservesUntruncatedInvalidHeader(t *testing.T) {
	info := Info{UserAgent: "agent\xff", AcceptLanguage: "language\xff"}
	require.Equal(t, info, From(With(context.Background(), info)))
}
