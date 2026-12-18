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

var supportedMatcher = func() language.Matcher {
	tags := make([]language.Tag, 0, len(Supported))
	for _, s := range Supported {
		tags = append(tags, language.MustParse(s))
	}
	return language.NewMatcher(tags)
}()

type Translator struct {
	bundle     *goi18n.Bundle
	localizers map[string]*goi18n.Localizer
}

func New() (*Translator, error) {
	b := goi18n.NewBundle(language.MustParse(DefaultLocale))
	b.RegisterUnmarshalFunc("toml", toml.Unmarshal)
	locs := make(map[string]*goi18n.Localizer, len(Supported))
	for _, l := range Supported {
		if _, err := b.LoadMessageFileFS(locales, "locales/"+l+".toml"); err != nil {
			return nil, fmt.Errorf("load locale %s: %w", l, err)
		}
		locs[l] = goi18n.NewLocalizer(b, l)
	}
	return &Translator{bundle: b, localizers: locs}, nil
}

func MustNew() *Translator {
	t, err := New()
	if err != nil {
		panic(err)
	}
	return t
}

func (t *Translator) T(id string, data map[string]any, prefs ...string) (string, bool) {
	// external: go-i18n falls back to English for unknown locales, so resolve against our default zh-CN first.
	lang := Resolve(prefs...)
	loc := t.localizers[lang]
	if loc == nil {
		loc = goi18n.NewLocalizer(t.bundle, lang)
	}
	s, err := loc.Localize(&goi18n.LocalizeConfig{MessageID: id, TemplateData: data})
	if err != nil {
		return "", false
	}
	return s, true
}

func Resolve(prefs ...string) string {
	for _, p := range prefs {
		if p == "" {
			continue
		}
		switch p {
		case DefaultLocale:
			return DefaultLocale
		case English:
			return English
		}
		parsed, _, err := language.ParseAcceptLanguage(p)
		if err != nil || len(parsed) == 0 {
			continue
		}
		_, idx, conf := supportedMatcher.Match(parsed...)
		if conf != language.No {
			return Supported[idx]
		}
	}
	return DefaultLocale
}
