// Package i18n 提供后端文案的本地化（AGENTS.md §5）：错误 message、邮件与站内通知。
//
// 文案放在 locales/<语言>.toml，键名按用途分组（error.*、mail.*、notification.*）；
// 新增键必须同时补齐 zh-CN 与 en-US（单元测试检查）。错误码本身永不翻译。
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
	// DefaultLocale 是没有受支持的语言偏好时使用的兜底语言。
	DefaultLocale = "zh-CN"
	// English 标识平台支持的美式英语文案。
	English = "en-US"
)

// Supported 是支持的语言列表。
var Supported = []string{DefaultLocale, English}

// Translator 按语言渲染文案。
type Translator struct {
	bundle *goi18n.Bundle
}

// New 加载内嵌的文案。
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

// MustNew 与 New 相同，文案加载失败时 panic（内嵌文件，失败属于构建错误）。
func MustNew() *Translator {
	t, err := New()
	if err != nil {
		panic(err)
	}
	return t
}

// T 渲染文案。prefs 依次为候选语言（用户设置、租户默认、Accept-Language 头等），都不匹配时用 zh-CN。
// 键不存在时返回 ok=false。
func (t *Translator) T(id string, data map[string]any, prefs ...string) (string, bool) {
	// 先按本包规则选定语言（无可信匹配时用 zh-CN），go-i18n 自身的匹配会把未知语言落到英文。
	loc := goi18n.NewLocalizer(t.bundle, Resolve(prefs...))
	s, err := loc.Localize(&goi18n.LocalizeConfig{MessageID: id, TemplateData: data})
	if err != nil {
		return "", false
	}
	return s, true
}

// Resolve 返回 prefs 中第一个受支持的语言，都不支持时返回 zh-CN。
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
