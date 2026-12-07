package clientinfo

import (
	"context"
	"unicode/utf8"
)

const maxUserAgent = 512

type Info struct {
	IP             string
	UserAgent      string
	AcceptLanguage string
}

type ctxKey struct{}

func With(ctx context.Context, info Info) context.Context {
	info.UserAgent = truncateHeader(info.UserAgent)
	info.AcceptLanguage = truncateHeader(info.AcceptLanguage)
	return context.WithValue(ctx, ctxKey{}, info)
}

func truncateHeader(value string) string {
	if len(value) <= maxUserAgent {
		return value
	}
	end := maxUserAgent
	// PostgreSQL text 列要求合法 UTF-8，截断不可拆开多字节字符。
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end]
}

func From(ctx context.Context) Info {
	info, _ := ctx.Value(ctxKey{}).(Info)
	return info
}
