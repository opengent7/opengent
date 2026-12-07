package service

import (
	"time"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// VerificationToken 是公开 DNS TXT 证明值，非敏感凭据。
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
