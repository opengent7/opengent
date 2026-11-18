package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// TenantDomainView 是 TenantDomainService 返回给 HTTP 层的域名所有权证明。VerificationToken 是写入 DNS TXT 记录的公开证明值，
// 不是凭据；TXTRecordName / TXTRecordValue 是需要添加的完整记录。时间为 UTC，未验证时 VerifiedAt 为 nil。
type TenantDomainView struct {
	ID                string
	TenantID          string
	Domain            string
	VerificationToken string
	Status            string
	VerifiedAt        *time.Time
	AutoJoin          bool
	RequireSSO        bool
	CreatedBy         string
	CreatedAt         time.Time
	UpdatedAt         time.Time
	TXTRecordName     string
	TXTRecordValue    string
}

// SSORouteView 是按邮箱域名发现的租户 SSO 入口。
type SSORouteView struct {
	TenantSlug string
	RequireSSO bool
}

func newTenantDomainView(d sqlc.TenantDomain) TenantDomainView {
	name, value := tenantDomainTXT(d)
	return TenantDomainView{
		ID: d.ID, TenantID: d.TenantID, Domain: d.Domain, VerificationToken: d.VerificationToken, Status: d.Status,
		VerifiedAt: utcTimePtr(d.VerifiedAt), AutoJoin: d.AutoJoin, RequireSSO: d.RequireSso, CreatedBy: d.CreatedBy,
		CreatedAt: d.CreatedAt.Time.UTC(), UpdatedAt: d.UpdatedAt.Time.UTC(), TXTRecordName: name, TXTRecordValue: value,
	}
}
