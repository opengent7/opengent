package i18n

import (
	"embed"
	"fmt"

	"github.com/BurntSushi/toml"
	goi18n "github.com/nicksnyder/go-i18n/v2/i18n"
	"golang.org/x/text/language"
)

//go:embed locales/*.toml
var locales embed.FS

const (
	DefaultLocale = "zh-CN"
	English       = "en-US"
)

var Supported = []string{DefaultLocale, English}

type Translator struct {
	bundle *goi18n.Bundle
}

func New() (*Translator, error) {
	b := goi18n.NewBundle(language.MustParse(DefaultLocale))
	b.RegisterUnmarshalFunc("toml", toml.Unmarshal)
	for _, l := range Supported {
		if _, err := b.LoadMessageFileFS(locales, "locales/"+l+".toml"); err != nil {
			return nil, fmt.Errorf("load locale %s: %w", l, err)
		}
	}
	return &Translator{bundle: b}, nil
}

func MustNew() *Translator {
	t, err := New()
	if err != nil {
		panic(err)
	}
	return t
}

func (t *Translator) T(id string, data map[string]any, prefs ...string) (string, bool) {
	// 先按本包规则选定语言（无可信匹配回退 zh-CN），避免 go-i18n 将未知语言回退英文。
	loc := goi18n.NewLocalizer(t.bundle, Resolve(prefs...))
	s, err := loc.Localize(&goi18n.LocalizeConfig{MessageID: id, TemplateData: data})
	if err != nil {
		return "", false
	}
	return s, true
}

func Resolve(prefs ...string) string {
	tags := make([]language.Tag, 0, len(Supported))
	for _, s := range Supported {
		tags = append(tags, language.MustParse(s))
	}
	m := language.NewMatcher(tags)
	for _, p := range prefs {
		if p == "" {
			continue
		}
		parsed, _, err := language.ParseAcceptLanguage(p)
		if err != nil || len(parsed) == 0 {
			continue
		}
		_, idx, conf := m.Match(parsed...)
		if conf != language.No {
			return Supported[idx]
		}
	}
	return DefaultLocale
}
