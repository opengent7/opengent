package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// 执行目标的接入方式（需求文档 §8.3.1）。
const (
	// AccessModeAgent 表示由目标上的 Node Agent 或 Operator 接入平台。
	AccessModeAgent = "agent"
	// AccessModeAPI 表示控制面通过集群凭据直接访问 Kubernetes API。
	AccessModeAPI = "api"
)

// K8sCredentialInput 是 K8s API 直连（模式 B）的凭据（明文，只在本次请求中使用）。
type K8sCredentialInput struct {
	Kind       string
	Kubeconfig string
	APIServer  string
	CAPEM      string
	Token      string
	Insecure   bool
}

// K8sCredentialView 是凭据摘要：不含凭据本身。
type K8sCredentialView struct {
	Kind       string
	APIServer  string
	TokenLast4 string
	Insecure   bool
	Check      k8s.CheckResult
	UpdatedAt  time.Time
}

// K8sChecker 以凭据校验集群（默认 k8s.Check）。
type K8sChecker func(ctx context.Context, p *k8s.Parsed, now time.Time) k8s.CheckResult

// SetK8sCredentials 启用 K8s API 直连凭据（应用组装时注入主密钥）。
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

// apiTarget 读取 access_mode=api 的 kubernetes 目标。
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

// K8sAPIClient 返回模式 B（API 直连）目标的集群客户端，供控制面在下发 Ensure 前写入实例的引导 Secret（k8s.APIBootstrap，
// 待确认第 199 项）。目标不是 API 直连的 K8s 目标（或已不存在）时返回 nil。客户端每次按当前凭据创建（与组件部署相同），
// 凭据更换后立即生效。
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
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return nil, err
	}
	return client.New(p.Config, client.Options{Scheme: scheme})
}

// SetK8sCredential 保存（或更换）模式 B 的集群凭据并立即校验（租户管理员，需求文档 §8.3.1）。生产模式拒绝跳过 TLS 校验；
// 首次保存时校验未通过也保存，管理员补齐权限后可以重新校验；更换健康的凭据时新凭据必须通过校验。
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
		// 在线轮换（M2 B3）：当前凭据健康时，新凭据必须先通过校验才替换，避免一次填错让集群停止调和。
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

// GetK8sCredential 返回凭据摘要（租户管理员）。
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

// VerifyK8sCredential 用已保存的凭据重新校验（租户管理员；定期健康检查见 K8sAPIRunner）。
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

// openK8sCredential 解密并解析已保存的凭据（保存时已校验过 TLS 策略）。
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

// K8sRBACManifest 返回模式 B 的最小权限 RBAC 清单（租户管理员；目标必须是 API 直连的 K8s 目标）。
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
