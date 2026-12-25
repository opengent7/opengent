package service

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

func TestEncodeNullableText(t *testing.T) {
	cases := []struct {
		name string
		in   pgtype.Text
		want string
	}{
		{name: "null", in: pgtype.Text{Valid: false}, want: ""},
		{name: "null_with_ignored_string", in: pgtype.Text{String: "ignored", Valid: false}, want: ""},
		{name: "empty_valid", in: pgtype.Text{String: "", Valid: true}, want: "+"},
		{name: "plus_prefix", in: pgtype.Text{String: "+abc", Valid: true}, want: "++abc"},
		{name: "plain_ascii", in: pgtype.Text{String: "gpt-5-codex", Valid: true}, want: "+gpt-5-codex"},
		{name: "utf8", in: pgtype.Text{String: "模型-v1", Valid: true}, want: "+模型-v1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := encodeNullableText(tc.in); got != tc.want {
				t.Fatalf("encodeNullableText(%+v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
