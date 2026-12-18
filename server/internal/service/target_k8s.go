package service

import (
	"bytes"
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
	"github.com/opengent7/opengent/server/internal/pkg/ids"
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

type (
	K8sCheckWarning = k8s.CheckWarning
	K8sCheckResult  = k8s.CheckResult
)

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
	if err != nil {
		return t, notFoundOr(err, "target")
	}
	if t.AccessMode != AccessModeAPI {
		return t, errs.New(errs.CodeInvalidState, "the target is not connected through the Kubernetes API").
			WithDetails(map[string]any{"access_mode": t.AccessMode})
	}
	return t, nil
}

func apiTargetForUpdate(ctx context.Context, q *sqlc.Queries, tenantID, targetID string) (sqlc.ExecutionTarget, error) {
	t, err := q.LockTarget(ctx, sqlc.LockTargetParams{TenantID: tenantID, ID: targetID})
	if err != nil {
		return t, notFoundOr(err, "target")
	}
	if t.AccessMode != AccessModeAPI {
		return t, errs.New(errs.CodeInvalidState, "the target is not connected through the Kubernetes API").
			WithDetails(map[string]any{"access_mode": t.AccessMode})
	}
	return t, nil
}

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

func (s *TargetService) k8sParseOptions() k8s.ParseOptions {
	return k8s.ParseOptions{
		AllowInsecure:       s.install.Development,
		BlockLoopback:       s.blockLoopback,
		BlockPrivate:        s.blockPrivateTargets,
		AllowedPrivateCIDRs: s.allowedPrivateCIDRs,
		AllowedPrivateHosts: s.allowedPrivateHosts,
	}
}

func parseK8sCredentialInput(in K8sCredentialInput, opts k8s.ParseOptions) (*k8s.Parsed, error) {
	parsed, err := k8s.ParseWithOptions(k8s.Credential{
		Kind: in.Kind, Kubeconfig: in.Kubeconfig, APIServer: in.APIServer, CAPEM: in.CAPEM, Token: in.Token, Insecure: in.Insecure,
	}, opts)
	if err == nil {
		return parsed, nil
	}
	var fe *k8s.CredentialFieldError
	if errors.As(err, &fe) && fe.Field != "" {
		return nil, invalidArgument(fe.Field, err)
	}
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
	return nil, invalidArgument("kind", err)
}

func (s *TargetService) K8sRBACManifestDefault(ctx context.Context) (string, error) {
	if err := s.manage(ctx, func(_ *sqlc.Queries, sc tenantScope) error {
		if sc.tenantID == ids.PoolTenant {
			return invalidArgument("type", errors.New("platform pool targets do not support Kubernetes API mode"))
		}
		return nil
	}); err != nil {
		return "", err
	}
	return k8s.RBACManifest(), nil
}

func (s *TargetService) CheckK8sCredential(ctx context.Context, in K8sCredentialInput) (*k8s.CheckResult, error) {
	var tenantID string
	if err := s.manage(ctx, func(_ *sqlc.Queries, sc tenantScope) error {
		if sc.tenantID == ids.PoolTenant {
			return invalidArgument("type", errors.New("platform pool targets do not support Kubernetes API mode"))
		}
		tenantID = sc.tenantID
		return nil
	}); err != nil {
		return nil, err
	}
	parsed, err := parseK8sCredentialInput(in, s.k8sParseOptions())
	if err != nil {
		return nil, err
	}
	res, err := s.runK8sProbe(ctx, tenantID, parsed)
	if err != nil {
		return nil, err
	}
	if err := s.recordProbeAudit(ctx, audit.Entry{
		Action: "checkK8sCredential", ResourceType: "target",
		Params: map[string]any{
			"kind": in.Kind, "api_server": sanitizeAuditURL(parsed.APIServer),
			"insecure": parsed.Insecure, "check_ok": res.OK(), "reachable": res.Reachable,
		},
	}); err != nil {
		return nil, err
	}
	return &res, nil
}

func (s *TargetService) SetK8sCredential(ctx context.Context, targetID string, in K8sCredentialInput) (*K8sCredentialView, error) {
	if s.box == nil || !s.box.Configured() {
		return nil, errs.New(errs.CodeUnavailable, "secret storage is not configured")
	}
	var tenantID string
	if err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		if _, err := apiTarget(ctx, q, sc.tenantID, targetID); err != nil {
			return err
		}
		tenantID = sc.tenantID
		return nil
	}); err != nil {
		return nil, err
	}
	parsed, err := parseK8sCredentialInput(in, s.k8sParseOptions())
	if err != nil {
		return nil, err
	}
	res, err := s.runK8sProbe(ctx, tenantID, parsed)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	defer clear(raw)

	var out *K8sCredentialView
	var pendingMails []pendingMail
	err = s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		t, err := apiTargetForUpdate(ctx, q, sc.tenantID, targetID)
		if err != nil {
			return err
		}
		current, curErr := q.GetTargetK8sCredentialForUpdate(ctx, sqlc.GetTargetK8sCredentialForUpdateParams{TenantID: sc.tenantID, TargetID: t.ID})
		if curErr != nil && !errors.Is(curErr, pgx.ErrNoRows) {
			return curErr
		}
		if curErr == nil && current.Healthy && !res.OK() {
			return &K8sCheckFailedError{
				Field:   "credential",
				Message: "the new credential failed the check; the current credential is kept",
				Check:   res,
			}
		}
		enc, err := s.box.Seal(raw, k8sCredentialPurpose(sc.tenantID, t.ID))
		if err != nil {
			return err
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
		if res.OK() {
			var prevCheck []byte
			if curErr == nil {
				prevCheck = current.CheckResult
			}
			mails, err := s.recordK8sWarnings(ctx, q, sqlc.ListK8sAPITargetsRow{ID: t.ID, TenantID: sc.tenantID, Name: t.Name}, prevCheck, res)
			if err != nil {
				return err
			}
			pendingMails = append(pendingMails, mails...)
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "setTargetK8sCredential", ResourceType: "target", ResourceID: t.ID,
			Params: map[string]any{"kind": in.Kind, "api_server": sanitizeAuditURL(parsed.APIServer), "insecure": parsed.Insecure, "check_ok": res.OK()},
		}); err != nil {
			return err
		}
		out, err = k8sCredentialView(row)
		return err
	})
	if err == nil {
		s.sendPendingMails(ctx, pendingMails)
	}
	return out, err
}

func (s *TargetService) GetK8sCredential(ctx context.Context, targetID string) (*K8sCredentialView, error) {
	var out *K8sCredentialView
	err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		row, err := q.GetTargetK8sCredential(ctx, sqlc.GetTargetK8sCredentialParams{TenantID: sc.tenantID, TargetID: targetID})
		if err != nil {
			return notFoundOr(err, "kubernetes credential")
		}
		out, err = k8sCredentialView(row)
		return err
	})
	return out, err
}

func (s *TargetService) VerifyK8sCredential(ctx context.Context, targetID string) (*K8sCredentialView, error) {
	var (
		row        sqlc.TargetK8sCredential
		targetName string
		tenantID   string
		parsed     *k8s.Parsed
		origEnc    []byte
	)
	if err := s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		t, err := apiTarget(ctx, q, sc.tenantID, targetID)
		if err != nil {
			return err
		}
		row, err = q.GetTargetK8sCredential(ctx, sqlc.GetTargetK8sCredentialParams{TenantID: sc.tenantID, TargetID: targetID})
		if err != nil {
			return notFoundOr(err, "kubernetes credential")
		}
		parsed, err = s.openK8sCredential(row)
		if err != nil {
			return err
		}
		origEnc = bytes.Clone(row.CredentialEnc)
		targetName = t.Name
		tenantID = sc.tenantID
		return nil
	}); err != nil {
		return nil, err
	}

	res, err := s.runK8sProbe(ctx, tenantID, parsed)
	if err != nil {
		return nil, err
	}

	var out *K8sCredentialView
	var pendingMails []pendingMail
	err = s.manage(ctx, func(q *sqlc.Queries, sc tenantScope) error {
		check, _ := json.Marshal(res)
		updated, err := q.SetTargetK8sCredentialCheckIfMatches(ctx, sqlc.SetTargetK8sCredentialCheckIfMatchesParams{
			TenantID: sc.tenantID, TargetID: targetID, CheckResult: check, CheckedAt: ts(res.CheckedAt), Healthy: res.OK(),
			CredentialEnc: origEnc,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			cur, curErr := q.GetTargetK8sCredential(ctx, sqlc.GetTargetK8sCredentialParams{TenantID: sc.tenantID, TargetID: targetID})
			if curErr != nil {
				return notFoundOr(curErr, "kubernetes credential")
			}
			if err := s.audit.Record(ctx, q, audit.Entry{
				Action: "verifyTargetK8sCredential", ResourceType: "target", ResourceID: targetID,
				Params: map[string]any{"check_ok": res.OK(), "stale_credential": true},
			}); err != nil {
				return err
			}
			out, err = k8sCredentialView(cur)
			return err
		}
		if err != nil {
			return err
		}
		mails, err := s.recordK8sWarnings(ctx, q, sqlc.ListK8sAPITargetsRow{ID: targetID, TenantID: sc.tenantID, Name: targetName}, updated.WasCheckResult, res)
		if err != nil {
			return err
		}
		pendingMails = append(pendingMails, mails...)
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "verifyTargetK8sCredential", ResourceType: "target", ResourceID: targetID, Params: map[string]any{"check_ok": res.OK()},
		}); err != nil {
			return err
		}
		out, err = k8sCredentialView(sqlc.TargetK8sCredential{
			TargetID: updated.TargetID, TenantID: updated.TenantID, Kind: updated.Kind, ApiServer: updated.ApiServer,
			TokenLast4: updated.TokenLast4, Insecure: updated.Insecure, CredentialEnc: updated.CredentialEnc,
			CheckResult: updated.CheckResult, CheckedAt: updated.CheckedAt, CreatedBy: updated.CreatedBy,
			CreatedAt: updated.CreatedAt, UpdatedAt: updated.UpdatedAt, Healthy: updated.Healthy,
		})
		return err
	})
	if err == nil {
		s.sendPendingMails(ctx, pendingMails)
	}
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
	defer clear(raw)
	var in K8sCredentialInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	return k8s.ParseWithOptions(k8s.Credential{
		Kind: in.Kind, Kubeconfig: in.Kubeconfig, APIServer: in.APIServer, CAPEM: in.CAPEM, Token: in.Token, Insecure: in.Insecure,
	}, s.k8sParseOptions())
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
