// Package logx 提供基于 slog 的日志：从 context 中带出公共字段（AGENTS.md §3.7）。
package logx

import (
	"context"
	"io"
	"log/slog"
	"strings"
)

type ctxKey struct{}

// With 返回附带公共日志字段的 context，例如 request_id、tenant_id、user_id。
func With(ctx context.Context, attrs ...slog.Attr) context.Context {
	existing, _ := ctx.Value(ctxKey{}).([]slog.Attr)
	merged := make([]slog.Attr, 0, len(existing)+len(attrs))
	merged = append(append(merged, existing...), attrs...)
	return context.WithValue(ctx, ctxKey{}, merged)
}

// Attrs 返回 context 中的公共日志字段。
func Attrs(ctx context.Context) []slog.Attr {
	attrs, _ := ctx.Value(ctxKey{}).([]slog.Attr)
	return attrs
}

// contextHandler 在每条日志上追加 context 中的公共字段。
type contextHandler struct{ slog.Handler }

// Handle 在交给底层处理器前附加当前请求的公共字段。
func (h contextHandler) Handle(ctx context.Context, r slog.Record) error {
	r.AddAttrs(Attrs(ctx)...)
	return h.Handler.Handle(ctx, r)
}

// WithAttrs 保留 context 字段注入，让派生的日志器继续携带请求信息。
func (h contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return contextHandler{h.Handler.WithAttrs(attrs)}
}

// WithGroup 保留 context 字段注入，让分组日志器继续携带请求信息。
func (h contextHandler) WithGroup(name string) slog.Handler {
	return contextHandler{h.Handler.WithGroup(name)}
}

// New 创建日志器。format 为 "json"（默认）或 "text"；level 为 debug / info / warn / error。
func New(w io.Writer, format, level string) *slog.Logger {
	opts := &slog.HandlerOptions{Level: parseLevel(level)}
	var h slog.Handler
	if strings.EqualFold(format, "text") {
		h = slog.NewTextHandler(w, opts)
	} else {
		h = slog.NewJSONHandler(w, opts)
	}
	return slog.New(contextHandler{h})
}

func parseLevel(s string) slog.Level {
	var l slog.Level
	if err := l.UnmarshalText([]byte(s)); err != nil {
		return slog.LevelInfo
	}
	return l
}
