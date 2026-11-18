package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// APITokenView 是返回给 HTTP 层的个人 API Token 或服务账号 API Key。不包含令牌哈希，只有前缀与 last4。时间为 UTC。
type APITokenView struct {
	ID         string
	Name       string
	Prefix     string
	Last4      string
	Scopes     []string
	ExpiresAt  time.Time
	LastUsedAt *time.Time
	CreatedAt  time.Time
}

func newAPITokenView(t sqlc.ApiToken) APITokenView {
	return APITokenView{
		ID: t.ID, Name: t.Name, Prefix: t.Prefix, Last4: t.Last4, Scopes: t.Scopes,
		ExpiresAt: t.ExpiresAt.Time.UTC(), LastUsedAt: utcTimePtr(t.LastUsedAt), CreatedAt: t.CreatedAt.Time.UTC(),
	}
}

func newAPITokenViews(rows []sqlc.ApiToken) []APITokenView {
	out := make([]APITokenView, 0, len(rows))
	for _, r := range rows {
		out = append(out, newAPITokenView(r))
	}
	return out
}
