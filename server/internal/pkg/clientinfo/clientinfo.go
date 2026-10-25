// Package clientinfo 在 context 中携带请求来源信息（客户端 IP、User-Agent），
// 供审计与登录会话记录使用，使 service 层不依赖 HTTP 框架。
package clientinfo

import (
	"context"
	"unicode/utf8"
)

// maxUserAgent 限制保存的 User-Agent 长度，避免超长请求头写入数据库。
const maxUserAgent = 512

// Info 是请求来源信息。
type Info struct {
	IP        string
	UserAgent string
	// AcceptLanguage 是请求的 Accept-Language 头，用于本地化响应中的说明文字（错误 message 以外，例如告警）。
	AcceptLanguage string
}

type ctxKey struct{}

// With 返回携带 info 的 context。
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
	// PostgreSQL 的 text 列要求合法 UTF-8；截断不能把原本完整的多字节字符拆开。
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end]
}

// From 返回 context 中的来源信息；不存在时返回零值。
func From(ctx context.Context) Info {
	info, _ := ctx.Value(ctxKey{}).(Info)
	return info
}
