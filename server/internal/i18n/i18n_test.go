package i18n

import (
	"maps"
	"slices"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

func keys(t *testing.T, locale string) []string {
	t.Helper()
	raw, err := locales.ReadFile("locales/" + locale + ".toml")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := toml.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	var out []string
	var walk func(prefix string, v map[string]any)
	walk = func(prefix string, v map[string]any) {
		for k, child := range v {
			if sub, ok := child.(map[string]any); ok {
				if _, leaf := sub["other"]; leaf {
					out = append(out, prefix+k)
				} else {
					walk(prefix+k+".", sub)
				}
			}
		}
	}
	walk("", m)
	slices.Sort(out)
	return out
}

func TestLocalesHaveSameKeys(t *testing.T) {
	zh, en := keys(t, DefaultLocale), keys(t, English)
	if !slices.Equal(zh, en) {
		t.Fatalf("zh-CN and en-US keys differ:\nzh: %v\nen: %v", zh, en)
	}
}

func TestEveryErrorCodeIsTranslated(t *testing.T) {
	have := map[string]bool{}
	for _, k := range keys(t, DefaultLocale) {
		have[k] = true
	}
	for _, c := range errs.Codes() {
		if !have["error."+string(c)] {
			t.Errorf("missing translation for error code %s", c)
		}
	}
	_ = maps.Keys(have)
}

func TestTranslate(t *testing.T) {
	tr := MustNew()
	data := map[string]any{"TenantName": "Acme"}
	if s, _ := tr.T("mail.invitation.subject", data, "en-US"); s != "Acme invited you to OpenGent" {
		t.Fatalf("en: %q", s)
	}
	if s, _ := tr.T("mail.invitation.subject", data, "zh-CN"); s != "Acme 邀请你加入 OpenGent" {
		t.Fatalf("zh: %q", s)
	}
	if s, _ := tr.T("error.NOT_FOUND", nil, "fr-FR"); s != "资源不存在" {
		t.Fatalf("fallback: %q", s)
	}
	if s, _ := tr.T("error.NOT_FOUND", nil, "en-GB,en;q=0.9"); s != "The resource was not found" {
		t.Fatalf("accept-language: %q", s)
	}
	if _, ok := tr.T("no.such.key", nil, "en-US"); ok {
		t.Fatal("missing key must report ok=false")
	}
}

func TestResolve(t *testing.T) {
	cases := map[string][]string{
		"en-US": {"", "en-GB"},
		"zh-CN": {"fr", ""},
	}
	for want, prefs := range cases {
		if got := Resolve(prefs...); got != want {
			t.Errorf("Resolve(%v) = %s, want %s", prefs, got, want)
		}
	}
	if got := Resolve("zh-TW"); got != "zh-CN" {
		t.Errorf("zh-TW should map to zh-CN, got %s", got)
	}
}

func BenchmarkResolve(b *testing.B) {
	cases := []struct {
		name  string
		prefs []string
	}{
		{"en-US-header", []string{"en-US,en;q=0.9"}},
		{"zh-CN-exact", []string{"zh-CN"}},
		{"en-GB-fallback", []string{"", "en-GB"}},
		{"unknown-fallback", []string{"fr-FR,de;q=0.8"}},
		{"empty", []string{""}},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			for b.Loop() {
				_ = Resolve(tc.prefs...)
			}
		})
	}
}

func BenchmarkTranslate(b *testing.B) {
	tr := MustNew()
	for b.Loop() {
		_, _ = tr.T("error.NOT_FOUND", nil, "en-US,en;q=0.9")
	}
}
