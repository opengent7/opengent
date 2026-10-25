package service

import (
	"context"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
)

// 名称、描述与原因的上限按字符计（与 openapi.yaml 的 maxLength 一致），不按 UTF-8 字节计。
func invalidField(err error) string {
	e := errs.From(err)
	if e.Code != errs.CodeInvalidArgument {
		return ""
	}
	f, _ := e.Details["field"].(string)
	return f
}

func TestNameLimitsCountCharacters(t *testing.T) {
	ctx := context.Background()
	han := func(n int) string { return strings.Repeat("名", n) }

	// 名称合规时校验继续到 expires_in_days（0 无效），不触达数据库。
	_, _, err := (&AuthService{}).CreateAPIToken(ctx, auth.Identity{}, CreateAPITokenInput{Name: han(100)})
	if got := invalidField(err); got != "expires_in_days" {
		t.Fatalf("CreateAPIToken(100 characters) field = %q, want expires_in_days (%v)", got, err)
	}
	_, _, err = (&AuthService{}).CreateAPIToken(ctx, auth.Identity{}, CreateAPITokenInput{Name: han(101)})
	if got := invalidField(err); got != "name" {
		t.Fatalf("CreateAPIToken(101 characters) field = %q, want name", got)
	}

	_, _, err = (&SAService{}).CreateKey(ctx, "sa_x", SAKeyInput{Name: han(100)})
	if got := invalidField(err); got != "expires_in_days" {
		t.Fatalf("CreateKey(100 characters) field = %q, want expires_in_days (%v)", got, err)
	}

	name, desc := han(100), han(500)
	role := SARoleTenantAdmin
	if _, err := normalizeServiceAccount(normalized{}, SAInput{Name: &name, Description: &desc, Role: &role}); invalidField(err) == "name" || invalidField(err) == "description" {
		t.Fatalf("normalizeServiceAccount(100 / 500 characters) = %v", err)
	}
	long := han(501)
	if _, err := normalizeServiceAccount(normalized{}, SAInput{Name: &name, Description: &long, Role: &role}); invalidField(err) != "description" {
		t.Fatalf("normalizeServiceAccount(501-character description) = %v, want description", err)
	}

	// 原因合规时校验继续到 Idempotency-Key（超长无效）。
	_, err = (&InstanceService{}).Archive(ctx, "ins_x", han(500), strings.Repeat("k", 129))
	if got := invalidField(err); got != "Idempotency-Key" {
		t.Fatalf("Archive(500 characters) field = %q, want Idempotency-Key (%v)", got, err)
	}
	_, err = (&InstanceService{}).Archive(ctx, "ins_x", han(501), "")
	if got := invalidField(err); got != "reason" {
		t.Fatalf("Archive(501 characters) field = %q, want reason", got)
	}
}
