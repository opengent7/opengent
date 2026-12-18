package eval

import (
	"context"
	"errors"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/tenant"
)

func authorizeTenantAdmin(ctx context.Context) (tenantID, actorID string, err error) {
	sc, ok := tenant.FromContext(ctx)
	p, ok2 := tenant.Principal(ctx)
	if !ok || !ok2 {
		return "", "", errors.New("tenant scope missing from context")
	}
	if err := authz.CanTenant(p, authz.EvalManage); err != nil {
		return "", "", err
	}
	return sc.TenantID, p.UserID, nil
}
