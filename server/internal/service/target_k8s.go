package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	AccessModeAgent = "agent"
	AccessModeAPI   = "api"
)

type K8sCredentialInput struct {
	Kind       string
	Kubeconfig string
	APIServer  string
	CAPEM      string
	Token      string
	Insecure   bool
}

type K8sCheckWarning = k8s.CheckWarning

type K8sCredentialView struct {
	Kind       string
	APIServer  string
	TokenLast4 string
	Insecure   bool
	Check      k8s.CheckResult
	UpdatedAt  time.Time
}

type K8sChecker func(ctx context.Context, p *k8s.Parsed, now time.Time) k8s.CheckResult

func (s *TargetService) SetK8sCredentials(box *secret.Box) { s.box = box }

func k8sCredentialPurpose(tenantID, targetID string) string {
	return "target_k8s_credential:" + tenantID + ":" + targetID
}

func (s *TargetService) checkK8s(ctx context.Context, p *k8s.Parsed) k8s.CheckResult {
	if s.k8sCheck != nil {
		return s.k8sCheck(ctx, p, s.clock.Now())
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return k8s.Check(cctx, p.Config, s.clock.Now())
}

func apiTarget(ctx context.Context, q *sqlc.Queries, tenantID, targetID string) (sqlc.ExecutionTarget, error) {
	t, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: tenantID, ID: targetID})
	if errors.Is(err, pgx.ErrNoRows) {
		return t, errs.NotFound("target")
	}
	if err != nil {
		return t, err
	}
	if t.AccessMode != AccessModeAPI {
		return t, errs.New(errs.CodeInvalidState, "the target is not connected through the Kubernetes API").
			WithDetails(map[string]any{"access_mode": t.AccessMode})
	}
	return t, nil
}

// 每次按最新凭据现建客户端，不缓存以保证换密即时生效；非 API 目标返回 nil。
func (s *TargetService) K8sAPIClient(ctx context.Context, tenantID, targetID string) (client.Client, error) {
	var row *sqlc.TargetK8sCredential
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		t, err := q.GetTarget(ctx, sqlc.GetTargetParams{TenantID: tenantID, ID: targetID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || t.AccessMode != AccessModeAPI {
			return err
		}
		c, err := q.GetTargetK8sCredential(ctx, sqlc.GetTargetK8sCredentialParams{TenantID: tenantID, TargetID: targetID})
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("kubernetes api target %s has no credential", targetID)
		}
		row = &c
		return err
	})
	if err != nil || row == nil {
		return nil, err
	}
	p, err := s.openK8sCredential(*row)
	if err != nil {
		return nil, err
	}
	scheme, err := k8s.ClientScheme()
	if err != nil {
		return nil, err
	}
	return client.New(p.Config, client.Options{Scheme: scheme})
}

// 生产禁跳 TLS；首存失败可落库以便补权限，替换健康凭据须先通过校验。
func (s *TargetService) SetK8sCredential(ctx context.Context, targetID string, in K8sCredentialInput) (*K8sCredentialView, error) {
	if s.box == nil || !s.box.Configured() {
		return nil, errs.New(errs.CodeUnavailable, "secret storage is not configured")
	}
	parsed, err := k8s.Parse(k8s.Credential{
		Kind: in.Kind, Kubeconfig: in.Kubeconfig, APIServer: in.APIServer, CAPEM: in.CAPEM, Token: in.Token, Insecure: in.Insecure,
	}, s.install.Development)
	if errors.Is(err, k8s.ErrInsecureCredential) {
		return nil, invalidArgument("insecure_skip_tls_verify", err)
	}
	if errors.Is(err, egress.ErrForbiddenDestination) {
		field := "api_server"
		if in.Kind == k8s.CredentialKubeconfig {
			field = "kubeconfig"
		}
		return nil, invalidArgument(field, err)
	}
	if err != nil {
		return nil, invalidArgument("kind", err)
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	var out *K8sCredentialView
	err = s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		t, err := apiTarget(ctx, q, sc.tenantID, targetID)
		if err != nil {
			return err
		}
		current, err := q.GetTargetK8sCredentialForUpdate(ctx, sqlc.GetTargetK8sCredentialForUpdateParams{TenantID: sc.tenantID, TargetID: t.ID})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		enc, err := s.box.Seal(raw, k8sCredentialPurpose(sc.tenantID, t.ID))
		if err != nil {
			return err
		}
		// 校验访问外部集群，可能较慢；在事务中进行，保证保存的结果与凭据一致。
		res := s.checkK8s(ctx, parsed)
		if err == nil && current.Healthy && !res.OK() {
			return errs.New(errs.CodeInvalidArgument, "the new credential failed the check; the current credential is kept").
				WithDetails(map[string]any{"field": "credential", "check": res})
		}
		check, _ := json.Marshal(res)
		row, err := q.UpsertTargetK8sCredential(ctx, sqlc.UpsertTargetK8sCredentialParams{
			TargetID: t.ID, TenantID: sc.tenantID, Kind: in.Kind, ApiServer: parsed.APIServer, TokenLast4: parsed.TokenLast4,
			Insecure: parsed.Insecure, CredentialEnc: enc, CheckResult: check, CheckedAt: ts(res.CheckedAt), CreatedBy: text(sc.userID),
			Healthy: res.OK(),
		})
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "setTargetK8sCredential", ResourceType: "target", ResourceID: t.ID,
			Params: map[string]any{"kind": in.Kind, "api_server": parsed.APIServer, "insecure": parsed.Insecure, "check_ok": res.OK()},
		}); err != nil {
			return err
		}
		out, err = k8sCredentialView(row)
		return err
	})
	return out, err
}

func (s *TargetService) GetK8sCredential(ctx context.Context, targetID string) (*K8sCredentialView, error) {
	var out *K8sCredentialView
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		row, err := q.GetTargetK8sCredential(ctx, sqlc.GetTargetK8sCredentialParams{TenantID: sc.tenantID, TargetID: targetID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("kubernetes credential")
		}
		if err != nil {
			return err
		}
		out, err = k8sCredentialView(row)
		return err
	})
	return out, err
}

func (s *TargetService) VerifyK8sCredential(ctx context.Context, targetID string) (*K8sCredentialView, error) {
	var out *K8sCredentialView
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		row, err := q.GetTargetK8sCredential(ctx, sqlc.GetTargetK8sCredentialParams{TenantID: sc.tenantID, TargetID: targetID})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("kubernetes credential")
		}
		if err != nil {
			return err
		}
		parsed, err := s.openK8sCredential(row)
		if err != nil {
			return err
		}
		res := s.checkK8s(ctx, parsed)
		check, _ := json.Marshal(res)
		if row, err = q.SetTargetK8sCredentialCheck(ctx, sqlc.SetTargetK8sCredentialCheckParams{
			TenantID: sc.tenantID, TargetID: targetID, CheckResult: check, CheckedAt: ts(res.CheckedAt), Healthy: res.OK(),
		}); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "verifyTargetK8sCredential", ResourceType: "target", ResourceID: targetID, Params: map[string]any{"check_ok": res.OK()},
		}); err != nil {
			return err
		}
		out, err = k8sCredentialView(row)
		return err
	})
	return out, err
}

func (s *TargetService) openK8sCredential(row sqlc.TargetK8sCredential) (*k8s.Parsed, error) {
	if s.box == nil {
		return nil, errs.New(errs.CodeUnavailable, "secret storage is not configured")
	}
	raw, err := s.box.Open(row.CredentialEnc, k8sCredentialPurpose(row.TenantID, row.TargetID))
	if err != nil {
		return nil, fmt.Errorf("decrypt kubernetes credential of %s: %w", row.TargetID, err)
	}
	var in K8sCredentialInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	return k8s.Parse(k8s.Credential{
		Kind: in.Kind, Kubeconfig: in.Kubeconfig, APIServer: in.APIServer, CAPEM: in.CAPEM, Token: in.Token, Insecure: in.Insecure,
	}, true)
}

func (s *TargetService) K8sRBACManifest(ctx context.Context, targetID string) (string, error) {
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		_, err := apiTarget(ctx, q, sc.tenantID, targetID)
		return err
	})
	if err != nil {
		return "", err
	}
	return k8s.RBACManifest(), nil
}

func k8sCredentialView(row sqlc.TargetK8sCredential) (*K8sCredentialView, error) {
	v := &K8sCredentialView{
		Kind: row.Kind, APIServer: row.ApiServer, TokenLast4: row.TokenLast4, Insecure: row.Insecure, UpdatedAt: row.UpdatedAt.Time.UTC(),
	}
	if len(row.CheckResult) > 0 {
		if err := json.Unmarshal(row.CheckResult, &v.Check); err != nil {
			return nil, fmt.Errorf("decode check result of %s: %w", row.TargetID, err)
		}
	}
	return v, nil
}
