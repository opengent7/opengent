package domain

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

// SupportedLocales 是平台支持的语言（AGENTS.md §5）。
var SupportedLocales = []string{"zh-CN", "en-US"}

// 名称与描述长度限制（按字符计）。
const (
	MaxNameLength        = 100
	MaxDescriptionLength = 1000
)

// 字段校验错误。
var (
	ErrInvalidName        = errors.New("name must be 1-100 characters")
	ErrInvalidDescription = errors.New("description must be at most 1000 characters")
	ErrInvalidLocale      = errors.New("unsupported locale")
	ErrInvalidTimezone    = errors.New("unknown timezone")
)

// NormalizeName 去除首尾空白并校验长度。
func NormalizeName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if n := utf8.RuneCountInString(name); n == 0 || n > MaxNameLength {
		return "", ErrInvalidName
	}
	return name, nil
}

// ValidateDescription 校验描述长度。
func ValidateDescription(d string) error {
	if utf8.RuneCountInString(d) > MaxDescriptionLength {
		return ErrInvalidDescription
	}
	return nil
}

// ValidateLocale 校验语言是否受支持。
func ValidateLocale(locale string) error {
	for _, l := range SupportedLocales {
		if l == locale {
			return nil
		}
	}
	return ErrInvalidLocale
}

// ValidateTimezone 校验 IANA 时区名。"Local" 依赖服务器环境，不接受。
func ValidateTimezone(tz string) error {
	if tz == "" || tz == "Local" {
		return ErrInvalidTimezone
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return ErrInvalidTimezone
	}
	return nil
}
