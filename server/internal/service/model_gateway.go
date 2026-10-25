package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/gateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/catalog"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// ModelGatewayService 管理模型网关的自有供应商配置、外部连接、账户与模型目录（M6 L 阶段 1，plan-model-gateway-plugins.md
// §5.1、§8）。凭据保存为模型网关用途的租户级 api_key 密钥（信封加密，只写不读），接口只返回末 4 位；本服务不接入请求路由。
type ModelGatewayService struct {
	store  Store
	audit  *audit.Recorder
	box    *secret.Box
	tester ModelConnectionTester
	// 管理通道（plan §6.1.1）：Gateway 上的管理读取与插件目录（计算连接的有效能力）。
	manager ModelManagementReader
	catalog map[string]catalog.Entry
	// 模型目录定期同步（WithModelSync）。
	notifier     *notify.Notifier
	clock        clock.Clock
	syncInterval time.Duration
	// backendCostInterval 是后端费用周期同步的间隔（第 202 项，部署配置 model_gateway.backend_cost_sync_interval；0 表示不做周期同步）。
	backendCostInterval time.Duration
	logger              *slog.Logger
	// failedPlugins 是本进程摘要校验失败而停用的插件（D-084 第 92 项）：不能新建 / 修改它们的连接。
	failedPlugins []string
	// instanceSync 把模型变更推送到运行中的实例（SetInstanceSyncer）。
	instanceSync CapabilitySyncer
	// bundledKeys 是平台自带的 Sub2API 的地址比较键（WithBundledBackends）。
	bundledKeys []string
	// opQueue 放入推进模型网关操作（托管轮换推理 Key）的任务（WithOperationQueue）。
	opQueue ModelGatewayOperationQueue
}

// WithPluginIntegrityFailures 设置本进程摘要校验失败的插件（plugin_key）；组装时调用一次。
func (s *ModelGatewayService) WithPluginIntegrityFailures(keys []string) *ModelGatewayService {
	s.failedPlugins = slices.Clone(keys)
	return s
}

// NewModelGatewayService 创建 ModelGatewayService。
func NewModelGatewayService(s Store, rec *audit.Recorder, box *secret.Box) *ModelGatewayService {
	return &ModelGatewayService{store: s, audit: rec, box: box}
}

// ModelConnectionTester 经 Gateway 测试连接与读取上游模型目录（*gateway.ConnectionTestClient 满足）：控制面没有到外部后端的
// 出站路径，也不持有上游凭据，两者都在 Gateway 上执行。
type ModelConnectionTester interface {
	// TestModelConnection 验证当前租户连接的推理凭据，不返回凭据或上游响应正文。
	TestModelConnection(ctx context.Context, tenantID, providerID string) (gateway.ConnectionTestResult, error)
	// ListUpstreamModels 读取上游模型元数据，结果尚未发布到租户模型目录。
	ListUpstreamModels(ctx context.Context, tenantID, providerID string) (gateway.ModelDiscoveryResult, error)
}

// WithConnectionTester 设置连接测试的执行方（部署开启模型网关且配置了 tunnel.credential_addr 时由 app 注入）；未设置时
// TestProvider 返回 UNAVAILABLE。
func (s *ModelGatewayService) WithConnectionTester(t ModelConnectionTester) *ModelGatewayService {
	s.tester = t
	return s
}

// errGatewayTestUnavailable 是部署未开启模型网关或 Gateway 不可达时的错误。
var errGatewayTestUnavailable = errs.New(errs.CodeUnavailable, "the model gateway is not available for connection tests or model discovery")

// TestProvider 测试供应商配置或外部连接（租户管理员，`:test`）：确认连接属于当前租户（否则 404）后经 Gateway 测试，写审计
// testModelGatewayProvider（参数只有结果分类与耗时，不含凭据与上游信息）。测试失败（凭据被拒、不可达等）不是错误，结果在
// ConnectionTestResult 中；部署未开启模型网关或 Gateway 不可达时返回 UNAVAILABLE。
func (s *ModelGatewayService) TestProvider(ctx context.Context, id string) (gateway.ConnectionTestResult, error) {
	var out gateway.ConnectionTestResult
	tenantID, scope, err := s.beforeGatewayCall(ctx, id)
	if err != nil {
		return out, err
	}
	out, err = s.tester.TestModelConnection(ctx, tenantID, id)
	if err := gatewayCallError(err); err != nil {
		return gateway.ConnectionTestResult{}, err
	}
	params := map[string]any{"ok": out.OK, "latency_ms": out.LatencyMS}
	if out.ErrorClass != "" {
		params["error_class"] = out.ErrorClass
	}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "testModelGatewayProvider", ResourceType: "model_gateway_provider", ResourceID: id, Params: params,
		})
	}); err != nil {
		return gateway.ConnectionTestResult{}, fmt.Errorf("model gateway: %w", err)
	}
	return out, nil
}

// ListUpstreamModels 读取连接的上游模型目录（租户管理员，`GET …/upstream-models`）：确认连接属于当前租户（否则 404）后经
// Gateway 调用插件的 models 能力，写审计 listModelGatewayProviderUpstreamModels（参数只有数量、是否截断与分类，不含模型 ID、
// 凭据与上游信息）。读取失败不是错误，分类在 ModelDiscoveryResult.ErrorClass 中；部署未开启模型网关或 Gateway 不可达时返回
// UNAVAILABLE。结果不写入模型目录。
func (s *ModelGatewayService) ListUpstreamModels(ctx context.Context, id string) (gateway.ModelDiscoveryResult, error) {
	var out gateway.ModelDiscoveryResult
	tenantID, scope, err := s.beforeGatewayCall(ctx, id)
	if err != nil {
		return out, err
	}
	out, err = s.tester.ListUpstreamModels(ctx, tenantID, id)
	if err := gatewayCallError(err); err != nil {
		return gateway.ModelDiscoveryResult{}, err
	}
	params := map[string]any{"models": len(out.Models), "truncated": out.Truncated}
	if out.ErrorClass != "" {
		params["error_class"] = out.ErrorClass
	}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "listModelGatewayProviderUpstreamModels", ResourceType: "model_gateway_provider", ResourceID: id, Params: params,
		})
	}); err != nil {
		return gateway.ModelDiscoveryResult{}, fmt.Errorf("model gateway: %w", err)
	}
	return out, nil
}

// beforeGatewayCall is the common part of the calls that run on the Gateway: the caller is a tenant admin, a
// tester is configured, and the connection belongs to the caller's tenant (404 otherwise).
func (s *ModelGatewayService) beforeGatewayCall(ctx context.Context, id string) (string, store.Scope, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return "", store.Scope{}, err
	}
	if err := authz.CanTenant(p, authz.ModelGatewayManage); err != nil {
		return "", store.Scope{}, fmt.Errorf("model gateway: %w", err)
	}
	if s.tester == nil {
		return "", store.Scope{}, errGatewayTestUnavailable
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: p.UserID}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		_, err := loadGatewayProvider(ctx, q, sc.TenantID, id, false)
		return err
	}); err != nil {
		return "", store.Scope{}, fmt.Errorf("model gateway: %w", err)
	}
	return sc.TenantID, scope, nil
}

// gatewayCallError maps the Gateway client's errors: a connection deleted between the check and the call is
// 404, an unreachable Gateway UNAVAILABLE.
func gatewayCallError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, gateway.ErrModelConnectionNotFound):
		return errs.NotFound("model gateway provider")
	default:
		return errs.Wrap(errs.CodeUnavailable, errGatewayTestUnavailable.Message, err)
	}
}

// Page 是一页结果。
type Page[T any] struct {
	Items         []T
	NextPageToken string
}

// GatewayProvider 是供应商配置或外部连接（不含凭据，只有末 4 位）。
type GatewayProvider struct {
	sqlc.ModelGatewayProvider
	InferenceKeyLast4, ManagementKeyLast4 string
}

// GatewayAccount 是账户（不含凭据，只有末 4 位）。
type GatewayAccount struct {
	sqlc.ModelGatewayAccount
	CredentialLast4 string
}

// gatewayFieldErr 把领域校验错误映射为 INVALID_ARGUMENT（带字段）。
func gatewayFieldErr(err error) error {
	var fe *domain.GatewayFieldError
	if errors.As(err, &fe) {
		return invalidArgument(fe.Field, err)
	}
	return err
}

// withGatewayAction 校验租户级动作后在租户作用域的事务中执行 fn。
func withGatewayAction(ctx context.Context, st Store, action authz.TenantAction, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanTenant(p, action); err != nil {
		return err
	}
	return st.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		return fn(q, sc.TenantID, p.UserID)
	})
}

// withGatewayChange 同 withGatewayAction，并在同一事务中放入本租户运行中实例的同步（syncer 不为 nil 时）：实例可用的模型网关
// 条目随连接、账户、目录与路由组变化（InstanceGatewayModels），能力同步任务把新的模型列表推送给运行中的实例。
func withGatewayChange(ctx context.Context, st Store, syncer CapabilitySyncer, action authz.TenantAction, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return err
	}
	if err := authz.CanTenant(p, action); err != nil {
		return err
	}
	return st.WithScopeTx(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		if err := fn(q, sc.TenantID, p.UserID); err != nil {
			return err
		}
		if syncer == nil {
			return nil
		}
		return syncer.EnqueueCapabilitySync(ctx, tx, sc.TenantID, "")
	})
}

func (s *ModelGatewayService) manage(ctx context.Context, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	if err := withGatewayAction(ctx, s.store, authz.ModelGatewayManage, fn); err != nil {
		return fmt.Errorf("model gateway: %w", err)
	}
	return nil
}

// change 是会改变实例可用模型的写操作（连接、账户与目录）：同 manage，并推送到运行中的实例（withGatewayChange）。
func (s *ModelGatewayService) change(ctx context.Context, fn func(q *sqlc.Queries, tenantID, userID string) error) error {
	if err := withGatewayChange(ctx, s.store, s.instanceSync, authz.ModelGatewayManage, fn); err != nil {
		return fmt.Errorf("model gateway: %w", err)
	}
	return nil
}

// SetInstanceSyncer 设置运行中实例的模型列表推送（应用组装时注入；为 nil 时只在实例启动时生效）。
func (s *ModelGatewayService) SetInstanceSyncer(syncer CapabilitySyncer) { s.instanceSync = syncer }

// paginate 截取一页并生成下一页的 page_token（rows 多取一条用于判断是否还有下一页）。
func paginate[T any](rows []T, size int, key func(T) (time.Time, string)) ([]T, string) {
	if len(rows) <= size {
		return rows, ""
	}
	rows = rows[:size]
	at, id := key(rows[size-1])
	return rows, pagination.Encode(pagination.Cursor{CreatedAt: at.Format(time.RFC3339Nano), ID: id})
}

// gatewaySecretName 是模型网关自动创建的密钥名称（密钥接口看不到，名称只用于排障）。
func gatewaySecretName(ownerID, purpose string) string { return ownerID + "." + purpose }

// newGatewaySecret 加密并写入模型网关用途的密钥，并写审计（参数不含明文）。
func (s *ModelGatewayService) newGatewaySecret(ctx context.Context, q *sqlc.Queries, tenantID, userID, ownerID, purpose, value string) (string, error) {
	id := ids.New(ids.Secret)
	enc, err := sealSecret(s.box, tenantID, id, value)
	if err != nil {
		return "", fmt.Errorf("seal model gateway secret %s: %w", id, err)
	}
	if _, err := q.CreateModelGatewaySecret(ctx, sqlc.CreateModelGatewaySecretParams{
		ID: id, TenantID: tenantID, Name: gatewaySecretName(ownerID, purpose), Description: "managed by the model gateway",
		ValueEnc: enc, Last4: secret.Last4(value), CreatedBy: pgtype.Text{String: userID, Valid: userID != ""}, Purpose: purpose,
	}); err != nil {
		return "", fmt.Errorf("create model gateway secret %s: %w", id, err)
	}
	return id, s.audit.Record(ctx, q, audit.Entry{
		Action: "createSecret", ResourceType: "secret", ResourceID: id,
		Params: map[string]any{"scope": domain.SecretScopeTenant, "type": domain.SecretTypeAPIKey, "purpose": purpose, "owner_id": ownerID},
	})
}

// rotateGatewaySecret 轮换模型网关用途的密钥。
func (s *ModelGatewayService) rotateGatewaySecret(ctx context.Context, q *sqlc.Queries, tenantID, secretID, purpose, value string) error {
	enc, err := sealSecret(s.box, tenantID, secretID, value)
	if err != nil {
		return err
	}
	if _, err := q.RotateModelGatewaySecret(ctx, sqlc.RotateModelGatewaySecretParams{
		TenantID: tenantID, ID: secretID, Purpose: purpose, ValueEnc: enc, Last4: secret.Last4(value),
	}); err != nil {
		return fmt.Errorf("rotate secret %s: %w", secretID, err)
	}
	return s.audit.Record(ctx, q, audit.Entry{
		Action: "updateSecret", ResourceType: "secret", ResourceID: secretID,
		Params: map[string]any{"purpose": purpose, "value_rotated": true},
	})
}

// deleteGatewaySecrets 删除不再被引用的模型网关密钥。
func (s *ModelGatewayService) deleteGatewaySecrets(ctx context.Context, q *sqlc.Queries, tenantID string, secretIDs ...string) error {
	for _, id := range secretIDs {
		if id == "" {
			continue
		}
		if _, err := q.DeleteModelGatewaySecret(ctx, sqlc.DeleteModelGatewaySecretParams{TenantID: tenantID, ID: id}); err != nil {
			return fmt.Errorf("delete secret %s: %w", id, err)
		}
		if err := s.audit.Record(ctx, q, audit.Entry{Action: "deleteSecret", ResourceType: "secret", ResourceID: id}); err != nil {
			return err
		}
	}
	return nil
}

func secretLast4(ctx context.Context, q *sqlc.Queries, tenantID string, id pgtype.Text) (string, error) {
	if !id.Valid {
		return "", nil
	}
	l4, err := q.GetModelGatewaySecretLast4(ctx, sqlc.GetModelGatewaySecretLast4Params{TenantID: tenantID, ID: id.String})
	if err != nil {
		return "", fmt.Errorf("load secret %s: %w", id.String, err)
	}
	return l4, nil
}

func gatewayProviderView(ctx context.Context, q *sqlc.Queries, p sqlc.ModelGatewayProvider) (*GatewayProvider, error) {
	v := &GatewayProvider{ModelGatewayProvider: p}
	var err error
	if v.InferenceKeyLast4, err = secretLast4(ctx, q, p.TenantID, p.InferenceSecretID); err != nil {
		return nil, err
	}
	if v.ManagementKeyLast4, err = secretLast4(ctx, q, p.TenantID, p.ManagementSecretID); err != nil {
		return nil, err
	}
	return v, nil
}

func loadGatewayProvider(ctx context.Context, q *sqlc.Queries, tenantID, id string, forUpdate bool) (sqlc.ModelGatewayProvider, error) {
	var p sqlc.ModelGatewayProvider
	var err error
	if forUpdate {
		p, err = q.GetModelGatewayProviderForUpdate(ctx, sqlc.GetModelGatewayProviderForUpdateParams{TenantID: tenantID, ID: id})
	} else {
		p, err = q.GetModelGatewayProvider(ctx, sqlc.GetModelGatewayProviderParams{TenantID: tenantID, ID: id})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return p, errs.NotFound("model gateway provider")
	}
	if err != nil {
		return p, fmt.Errorf("load model gateway provider %s: %w", id, err)
	}
	return p, nil
}

// GatewayProviderInput 是新建或修改供应商配置 / 外部连接的参数；修改时 nil 表示不修改。PluginKey 与 UpstreamProvider
// 只在新建时使用。InferenceAPIKey / ManagementAPIKey 提供即写入或轮换；修改时把 ManagementBaseURL 设为空串即移除管理连接。
type GatewayProviderInput struct {
	PluginKey, UpstreamProvider string
	Conversion                  *string
	Name                        *string
	UpstreamBaseURL             *string
	BackendVersion              *string
	InferenceBaseURL            *string
	InferenceAPIKey             *string
	ManagementBaseURL           *string
	ManagementAPIKey            *string
	ExternalScopeRef            *string
	Status                      *string
	AllowedProjectIDs           *[]string
	// ModelSync 与 AutoDisableMissing 是模型目录的定期同步与"上游已下线自动停用"。
	ModelSync          *string
	AutoDisableMissing *bool
	// DisableOnEmptyList 与 NotifyEmail 细化自动停用（确认事项 47）：列表为空时也停用、自动停用时另发邮件。
	DisableOnEmptyList *bool
	NotifyEmail        *bool
	// EffortRounding 是连接对推理强度取舍方向的覆盖（inherit / up / down，D-084 第 155 项）。
	EffortRounding *string
	// ManagementScope 是管理凭据申请的级别（none / self / dedicated，plan §6.1.1 PR E.3、E.5）。
	ManagementScope *string
	// DedicatedAttestation 是租户管理员为 dedicated 级别输入的连接名（确认"该后端只服务本租户"，PR E.5）：申请 dedicated、或 dedicated
	// 连接修改推理 / 管理地址时必须给出，且与连接名相同。
	DedicatedAttestation *string
	// ReconcileQuotaPerUnit、ReconcileScope 与 RotationDeleteOriginalKey 是外部连接管理通道的连接选项（第 179、180、182 项，
	// domain.ConnectionManagementOptions）。
	ReconcileQuotaPerUnit     *bool
	ReconcileScope            *string
	RotationDeleteOriginalKey *bool
	// SingleUpstreamAccount 是租户管理员对“这个连接的模型在后端只有一个上游账户”的确认（第 195 项）：开启后为该连接登记 Responses
	// 的 continuation 绑定。只有 New API 与 Sub2API 的外部连接可以开启（domain.SingleUpstreamAccountPlugin）。
	SingleUpstreamAccount *bool
}

// managementOptions are the connection's management options after the input's changes.
func (in GatewayProviderInput) managementOptions(cur domain.ConnectionManagementOptions) domain.ConnectionManagementOptions {
	if in.ReconcileQuotaPerUnit != nil {
		cur.ReconcileQuotaPerUnit = *in.ReconcileQuotaPerUnit
	}
	if in.ReconcileScope != nil {
		cur.ReconcileScope = *in.ReconcileScope
	}
	if in.RotationDeleteOriginalKey != nil {
		cur.RotationDeleteOriginalKey = *in.RotationDeleteOriginalKey
	}
	return cur
}

// providerManagementOptions are a stored connection's management options.
func providerManagementOptions(p sqlc.ModelGatewayProvider) domain.ConnectionManagementOptions {
	return domain.ConnectionManagementOptions{
		ReconcileQuotaPerUnit: p.ReconcileQuotaPerUnit, ReconcileScope: p.ReconcileScope, RotationDeleteOriginalKey: p.RotationDeleteOriginalKey,
	}
}

// setManagementOptions stores the connection's management options and adds the changed ones to the audit params.
func setManagementOptions(ctx context.Context, q *sqlc.Queries, tenantID, id string, cur, next domain.ConnectionManagementOptions, changed map[string]any) (sqlc.ModelGatewayProvider, error) {
	if next.ReconcileQuotaPerUnit != cur.ReconcileQuotaPerUnit {
		changed["reconcile_quota_per_unit"] = next.ReconcileQuotaPerUnit
	}
	if next.ReconcileScope != cur.ReconcileScope {
		changed["reconcile_scope"] = next.ReconcileScope
	}
	if next.RotationDeleteOriginalKey != cur.RotationDeleteOriginalKey {
		changed["rotation_delete_original_key"] = next.RotationDeleteOriginalKey
	}
	return q.SetModelGatewayProviderManagementOptions(ctx, sqlc.SetModelGatewayProviderManagementOptionsParams{
		TenantID: tenantID, ID: id, ReconcileQuotaPerUnit: next.ReconcileQuotaPerUnit, ReconcileScope: next.ReconcileScope,
		RotationDeleteOriginalKey: next.RotationDeleteOriginalKey,
	})
}

// checkSingleUpstreamAccount 校验第 195 项的确认：开启只对 New API 与 Sub2API 的外部连接有意义（CLIProxyAPI 丢弃
// previous_response_id，自有连接本身就登记绑定），关闭总是可以。
func checkSingleUpstreamAccount(v *bool, kind, pluginKey string) error {
	if v == nil || !*v || (kind == domain.GatewayKindExternal && domain.SingleUpstreamAccountPlugin(pluginKey)) {
		return nil
	}
	return invalidArgument("single_upstream_account", errors.New("only New API and Sub2API connections can attest a single upstream account"))
}

func validKeys(in GatewayProviderInput) error {
	for field, k := range map[string]*string{"inference_api_key": in.InferenceAPIKey, "management_api_key": in.ManagementAPIKey} {
		if k != nil {
			if err := domain.ValidateAPIKey(*k); err != nil {
				return invalidArgument(field, err)
			}
		}
	}
	if in.Status != nil {
		if err := domain.ValidateGatewayStatus(*in.Status); err != nil {
			return gatewayFieldErr(err)
		}
	}
	if in.ModelSync != nil {
		if err := domain.ValidateModelSync(*in.ModelSync); err != nil {
			return gatewayFieldErr(err)
		}
	}
	if in.EffortRounding != nil && !domain.ValidConnectionEffortRounding(*in.EffortRounding) {
		return invalidArgument("effort_rounding", errors.New("effort_rounding must be inherit, up or down"))
	}
	if in.ReconcileScope != nil && *in.ReconcileScope != domain.ReconcileScopeBackendUser && *in.ReconcileScope != domain.ReconcileScopeCurrentToken {
		return invalidArgument("reconcile_scope", errors.New("reconcile_scope must be backend_user or current_token"))
	}
	return nil
}

func assign(dst *string, src *string) {
	if src != nil {
		*dst = *src
	}
}

func derefString(src *string) string {
	if src == nil {
		return ""
	}
	return *src
}

// ListProviders 返回租户的供应商配置与外部连接。
func (s *ModelGatewayService) ListProviders(ctx context.Context, pageSize int, pageToken string) (*Page[*GatewayProvider], error) {
	at, after, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	out := &Page[*GatewayProvider]{}
	err = s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		rows, err := q.ListModelGatewayProviders(ctx, sqlc.ListModelGatewayProvidersParams{
			TenantID: tenantID, AfterCreatedAt: at, AfterID: after, PageLimit: int32(size + 1), //nolint:gosec // bounded by pagination.MaxPageSize
		})
		if err != nil {
			return err
		}
		rows, out.NextPageToken = paginate(rows, size, func(r sqlc.ModelGatewayProvider) (time.Time, string) { return r.CreatedAt.Time, r.ID })
		out.Items = make([]*GatewayProvider, 0, len(rows))
		for _, r := range rows {
			v, err := gatewayProviderView(ctx, q, r)
			if err != nil {
				return err
			}
			out.Items = append(out.Items, v)
		}
		return nil
	})
	return out, err
}

// GetProvider 返回供应商配置或外部连接。
func (s *ModelGatewayService) GetProvider(ctx context.Context, id string) (*GatewayProvider, error) {
	var out *GatewayProvider
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, id, false)
		if err != nil {
			return err
		}
		out, err = gatewayProviderView(ctx, q, p)
		return err
	})
	return out, err
}

// CreateProvider 新建供应商配置或外部连接（租户管理员）。同一插件 / 上游类型可以有多条，名称在租户内唯一。插件必须对租户可用
// （租户已启用且平台允许，checkGatewayPlugin）。
func (s *ModelGatewayService) CreateProvider(ctx context.Context, in GatewayProviderInput) (*GatewayProvider, error) {
	if err := validKeys(in); err != nil {
		return nil, err
	}
	spec := domain.GatewayProviderSpec{
		PluginKey: in.PluginKey, Conversion: derefString(in.Conversion), UpstreamProvider: in.UpstreamProvider,
		HasInferenceKey: in.InferenceAPIKey != nil, HasManagementKey: in.ManagementAPIKey != nil,
	}
	assign(&spec.Name, in.Name)
	assign(&spec.UpstreamBaseURL, in.UpstreamBaseURL)
	assign(&spec.BackendVersion, in.BackendVersion)
	assign(&spec.InferenceBaseURL, in.InferenceBaseURL)
	assign(&spec.ManagementBaseURL, in.ManagementBaseURL)
	assign(&spec.ExternalScopeRef, in.ExternalScopeRef)
	spec, kind, err := spec.Normalize()
	if err != nil {
		return nil, gatewayFieldErr(err)
	}
	opts := in.managementOptions(domain.DefaultConnectionManagementOptions())
	if err := domain.ValidateConnectionManagementOptions(kind, spec.PluginKey, opts); err != nil {
		return nil, gatewayFieldErr(err)
	}
	mscope := domain.GatewayManagementScopeNone
	assign(&mscope, in.ManagementScope)
	if err := domain.ValidateManagementScope(domain.ManagementScopeInput{
		Scope: mscope, External: kind == domain.GatewayKindExternal, OfferedTiers: s.offeredTiers(spec.PluginKey),
		HasManagement: in.ManagementAPIKey != nil, ScopeRef: spec.ExternalScopeRef,
		ScopeRefRequired: domain.DedicatedScopeRefRequired(spec.PluginKey),
	}); err != nil {
		return nil, gatewayFieldErr(err)
	}
	dedicated := mscope == domain.GatewayManagementScopeDedicated
	if dedicated {
		if err := s.dedicatedPrecheck(derefString(in.DedicatedAttestation), spec.Name, spec.InferenceBaseURL, spec.ManagementBaseURL); err != nil {
			return nil, err
		}
	}
	if err := checkSingleUpstreamAccount(in.SingleUpstreamAccount, kind, spec.PluginKey); err != nil {
		return nil, err
	}
	status := domain.GatewayStatusActive
	assign(&status, in.Status)
	modelSync := domain.ModelSyncOff
	assign(&modelSync, in.ModelSync)
	autoDisable := in.AutoDisableMissing != nil && *in.AutoDisableMissing
	syncOpts, field, err := domain.ResolveModelSyncOptions(autoDisable, domain.ModelSyncOptions{}, in.DisableOnEmptyList, in.NotifyEmail, s.notifier.MailEnabled())
	if err != nil {
		return nil, invalidArgument(field, err)
	}
	var out *GatewayProvider
	err = s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		if err := checkGatewayPlugin(ctx, q, tenantID, spec.PluginKey, s.failedPlugins); err != nil {
			return err
		}
		if dedicated {
			if err := s.dedicatedAllowed(ctx, q, tenantID, spec.PluginKey, spec.InferenceBaseURL, spec.ManagementBaseURL); err != nil {
				return err
			}
		}
		allowed := []string{}
		if in.AllowedProjectIDs != nil {
			if allowed, err = checkAllowedProjects(ctx, q, tenantID, *in.AllowedProjectIDs); err != nil {
				return err
			}
		}
		id := ids.New(ids.ModelGatewayProvider)
		var inferenceSecret, managementSecret pgtype.Text
		if in.InferenceAPIKey != nil {
			sid, err := s.newGatewaySecret(ctx, q, tenantID, userID, id, domain.SecretPurposeBackendInference, *in.InferenceAPIKey)
			if err != nil {
				return err
			}
			inferenceSecret = text(sid)
		}
		if in.ManagementAPIKey != nil {
			sid, err := s.newGatewaySecret(ctx, q, tenantID, userID, id, domain.SecretPurposeBackendManagement, *in.ManagementAPIKey)
			if err != nil {
				return err
			}
			managementSecret = text(sid)
		}
		p, err := q.CreateModelGatewayProvider(ctx, sqlc.CreateModelGatewayProviderParams{
			ID: id, TenantID: tenantID, PluginKey: spec.PluginKey, ProviderKind: kind, Name: spec.Name,
			UpstreamProvider: spec.UpstreamProvider, UpstreamBaseUrl: spec.UpstreamBaseURL, BackendVersion: spec.BackendVersion,
			InferenceBaseUrl: spec.InferenceBaseURL, InferenceSecretID: inferenceSecret, ManagementBaseUrl: spec.ManagementBaseURL,
			ManagementSecretID: managementSecret, ExternalScopeRef: spec.ExternalScopeRef, Status: status,
			AllowedProjectIds: allowed, CreatedBy: text(userID), Conversion: spec.Conversion,
			ModelSync: modelSync, AutoDisableMissing: autoDisable,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a model gateway provider with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		if syncOpts != (domain.ModelSyncOptions{}) {
			if p, err = setModelSyncOptions(ctx, q, tenantID, id, syncOpts); err != nil {
				return err
			}
		}
		if in.EffortRounding != nil && *in.EffortRounding != p.EffortRounding {
			if p, err = q.SetModelGatewayProviderEffortRounding(ctx, sqlc.SetModelGatewayProviderEffortRoundingParams{
				TenantID: tenantID, ID: id, EffortRounding: *in.EffortRounding,
			}); err != nil {
				return err
			}
		}
		if def := domain.DefaultConnectionManagementOptions(); opts != def {
			if p, err = setManagementOptions(ctx, q, tenantID, id, def, opts, map[string]any{}); err != nil {
				return err
			}
		}
		if mscope != domain.GatewayManagementScopeNone {
			if p, err = q.SetModelGatewayProviderManagementScope(ctx, sqlc.SetModelGatewayProviderManagementScopeParams{
				TenantID: tenantID, ID: id, ManagementScope: mscope, ManagementResult: domain.GatewayManagementProbePending,
			}); err != nil {
				return err
			}
		}
		if in.SingleUpstreamAccount != nil && *in.SingleUpstreamAccount {
			if p, err = q.SetModelGatewayProviderSingleUpstreamAccount(ctx, sqlc.SetModelGatewayProviderSingleUpstreamAccountParams{
				TenantID: tenantID, ID: id, SingleUpstreamAccount: true,
			}); err != nil {
				return err
			}
		}
		if dedicated {
			if p, err = q.SetModelGatewayProviderDedicatedAttestation(ctx, sqlc.SetModelGatewayProviderDedicatedAttestationParams{
				TenantID: tenantID, ID: id, DedicatedAttestedBy: text(userID), DedicatedAttestedAt: ts(s.now().UTC()),
			}); err != nil {
				return err
			}
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "createModelGatewayProvider", ResourceType: "model_gateway_provider", ResourceID: id,
			Params: map[string]any{
				"plugin_key": spec.PluginKey, "provider_kind": kind, "conversion": spec.Conversion, "name": spec.Name, "upstream_provider": spec.UpstreamProvider,
				"upstream_base_url": spec.UpstreamBaseURL, "inference_base_url": spec.InferenceBaseURL,
				"management_base_url": spec.ManagementBaseURL, "external_scope_ref": spec.ExternalScopeRef, "status": status,
				"allowed_project_ids": allowed, "inference_key_set": inferenceSecret.Valid, "management_key_set": managementSecret.Valid,
				"model_sync": modelSync, "auto_disable_missing": autoDisable,
				"disable_on_empty_list": syncOpts.DisableOnEmptyList, "notify_email": syncOpts.NotifyEmail,
				"effort_rounding": p.EffortRounding, "management_scope": mscope, "dedicated_attested": dedicated,
				"reconcile_quota_per_unit": opts.ReconcileQuotaPerUnit, "reconcile_scope": opts.ReconcileScope,
				"rotation_delete_original_key": opts.RotationDeleteOriginalKey,
				"single_upstream_account":      p.SingleUpstreamAccount,
			},
		}); err != nil {
			return err
		}
		out, err = gatewayProviderView(ctx, q, p)
		return err
	})
	if err != nil || mscope == domain.GatewayManagementScopeNone {
		return out, err
	}
	return s.probeAfterSave(ctx, out)
}

// UpdateProvider 修改供应商配置或外部连接（租户管理员）。插件对租户不可用时拒绝修改（连接保留，仍可删除）。插件与上游类型不能原地切换；被路由组草稿或当前发布版本引用时，
// 不能修改上游 / 推理地址与外部范围（不能用原 ID 静默指向另一个后端，§5.2），应新建连接再调整路由组。
func (s *ModelGatewayService) UpdateProvider(ctx context.Context, id string, in GatewayProviderInput) (*GatewayProvider, error) {
	if err := validKeys(in); err != nil {
		return nil, err
	}
	var out *GatewayProvider
	var reprobe bool
	err := s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		cur, err := loadGatewayProvider(ctx, q, tenantID, id, true)
		if err != nil {
			return err
		}
		// terminated 是因连接改指向另一个后端而终止的 continuation 绑定数（写入审计）
		var terminated int64
		// the plugin is disabled for the tenant (or denied by the platform): the connection is kept but not changed
		if err := checkGatewayPlugin(ctx, q, tenantID, cur.PluginKey, s.failedPlugins); err != nil {
			return err
		}
		// the inference key is not changed under a key rotation (which reads it, revokes keys by it and replaces
		// it); RotateInferenceKey creates its operation under the same row lock
		if in.InferenceAPIKey != nil {
			if _, err := q.GetActiveModelGatewayOperation(ctx, sqlc.GetActiveModelGatewayOperationParams{TenantID: tenantID, ProviderID: id}); err == nil {
				return errs.New(errs.CodeOperationPending, "a key rotation of this connection is in progress")
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		if err := checkSingleUpstreamAccount(in.SingleUpstreamAccount, cur.ProviderKind, cur.PluginKey); err != nil {
			return err
		}
		removeManagement := in.ManagementBaseURL != nil && *in.ManagementBaseURL == "" && in.ManagementAPIKey == nil
		spec := domain.GatewayProviderSpec{
			PluginKey: cur.PluginKey, Name: cur.Name, Conversion: cur.Conversion, UpstreamProvider: cur.UpstreamProvider, UpstreamBaseURL: cur.UpstreamBaseUrl,
			BackendVersion: cur.BackendVersion, ExternalScopeRef: cur.ExternalScopeRef, InferenceBaseURL: cur.InferenceBaseUrl,
			ManagementBaseURL: cur.ManagementBaseUrl, HasInferenceKey: cur.InferenceSecretID.Valid || in.InferenceAPIKey != nil,
			HasManagementKey: (cur.ManagementSecretID.Valid && !removeManagement) || in.ManagementAPIKey != nil,
		}
		assign(&spec.Name, in.Name)
		assign(&spec.Conversion, in.Conversion)
		assign(&spec.UpstreamBaseURL, in.UpstreamBaseURL)
		assign(&spec.BackendVersion, in.BackendVersion)
		assign(&spec.InferenceBaseURL, in.InferenceBaseURL)
		assign(&spec.ManagementBaseURL, in.ManagementBaseURL)
		assign(&spec.ExternalScopeRef, in.ExternalScopeRef)
		spec, _, err = spec.Normalize()
		if err != nil {
			return gatewayFieldErr(err)
		}
		curOptions := providerManagementOptions(cur)
		options := in.managementOptions(curOptions)
		if options != curOptions {
			if err := domain.ValidateConnectionManagementOptions(cur.ProviderKind, cur.PluginKey, options); err != nil {
				return gatewayFieldErr(err)
			}
		}
		mscope := cur.ManagementScope
		assign(&mscope, in.ManagementScope)
		if mscope != cur.ManagementScope || mscope != domain.GatewayManagementScopeNone {
			if err := domain.ValidateManagementScope(domain.ManagementScopeInput{
				Scope: mscope, External: cur.ProviderKind == domain.GatewayKindExternal, OfferedTiers: s.offeredTiers(cur.PluginKey),
				HasManagement: spec.HasManagementKey, ScopeRef: spec.ExternalScopeRef,
				ScopeRefRequired: domain.DedicatedScopeRefRequired(cur.PluginKey),
			}); err != nil {
				return gatewayFieldErr(err)
			}
		}
		dedicated := mscope == domain.GatewayManagementScopeDedicated
		// the attestation is typed again when the connection becomes dedicated or a dedicated connection points
		// at another address; leaving dedicated clears it
		attest := dedicated && (cur.ManagementScope != mscope || spec.InferenceBaseURL != cur.InferenceBaseUrl ||
			spec.ManagementBaseURL != cur.ManagementBaseUrl || in.DedicatedAttestation != nil)
		clearAttest := !dedicated && cur.DedicatedAttestedAt.Valid
		if attest {
			if err := s.dedicatedPrecheck(derefString(in.DedicatedAttestation), spec.Name, spec.InferenceBaseURL, spec.ManagementBaseURL); err != nil {
				return err
			}
			if err := s.dedicatedAllowed(ctx, q, tenantID, cur.PluginKey, spec.InferenceBaseURL, spec.ManagementBaseURL); err != nil {
				return err
			}
		}
		// a requested scope is probed again whenever what it rests on changes (the scope, the management key,
		// address or the backend identity it must match; for dedicated also the inference address and a new
		// attestation); none clears the probe state
		reprobe = mscope != domain.GatewayManagementScopeNone && (mscope != cur.ManagementScope || in.ManagementAPIKey != nil ||
			spec.ManagementBaseURL != cur.ManagementBaseUrl || spec.ExternalScopeRef != cur.ExternalScopeRef || attest)
		clearProbe := mscope == domain.GatewayManagementScopeNone && (cur.ManagementScope != mscope || cur.ManagementResult != "")
		if spec.UpstreamBaseURL != cur.UpstreamBaseUrl || spec.InferenceBaseURL != cur.InferenceBaseUrl || spec.ExternalScopeRef != cur.ExternalScopeRef {
			inUse, err := q.ModelGatewayProviderInUse(ctx, sqlc.ModelGatewayProviderInUseParams{TenantID: tenantID, ProviderID: id})
			if err != nil {
				return err
			}
			if inUse {
				return errs.New(errs.CodeConflict, "the provider is used by a route group; create a new provider to point to another backend").
					WithDetails(map[string]any{"field": "inference_base_url"})
			}
			// continuations of replies stored by the old backend cannot follow the connection to another backend (plan §5.2):
			// end them explicitly (they then answer CONTINUATION_EXPIRED) instead of silently sending them elsewhere
			ended, err := q.DeleteModelContinuationBindingsForProvider(ctx, sqlc.DeleteModelContinuationBindingsForProviderParams{
				TenantID: tenantID, ProviderID: id,
			})
			if err != nil {
				return err
			}
			terminated = ended
		}
		allowed := cur.AllowedProjectIds
		if in.AllowedProjectIDs != nil {
			if allowed, err = checkAllowedProjects(ctx, q, tenantID, *in.AllowedProjectIDs); err != nil {
				return err
			}
		}
		status := cur.Status
		assign(&status, in.Status)
		modelSync := cur.ModelSync
		assign(&modelSync, in.ModelSync)
		autoDisable := cur.AutoDisableMissing
		if in.AutoDisableMissing != nil {
			autoDisable = *in.AutoDisableMissing
		}
		changed := map[string]any{}
		if autoDisable != cur.AutoDisableMissing {
			changed["auto_disable_missing"] = autoDisable
		}
		curOpts := domain.ModelSyncOptions{DisableOnEmptyList: cur.DisableOnEmptyList, NotifyEmail: cur.NotifyEmail}
		syncOpts, field, err := domain.ResolveModelSyncOptions(autoDisable, curOpts, in.DisableOnEmptyList, in.NotifyEmail, s.notifier.MailEnabled())
		if err != nil {
			return invalidArgument(field, err)
		}
		if syncOpts.DisableOnEmptyList != curOpts.DisableOnEmptyList {
			changed["disable_on_empty_list"] = syncOpts.DisableOnEmptyList
		}
		if syncOpts.NotifyEmail != curOpts.NotifyEmail {
			changed["notify_email"] = syncOpts.NotifyEmail
		}
		for k, v := range map[string][2]string{
			"name": {cur.Name, spec.Name}, "conversion": {cur.Conversion, spec.Conversion}, "upstream_base_url": {cur.UpstreamBaseUrl, spec.UpstreamBaseURL},
			"backend_version": {cur.BackendVersion, spec.BackendVersion}, "inference_base_url": {cur.InferenceBaseUrl, spec.InferenceBaseURL},
			"management_base_url": {cur.ManagementBaseUrl, spec.ManagementBaseURL}, "external_scope_ref": {cur.ExternalScopeRef, spec.ExternalScopeRef},
			"status": {cur.Status, status}, "model_sync": {cur.ModelSync, modelSync},
		} {
			if v[0] != v[1] {
				changed[k] = v[1]
			}
		}
		if !slices.Equal(allowed, cur.AllowedProjectIds) {
			changed["allowed_project_ids"] = allowed
		}
		if terminated > 0 {
			changed["continuations_terminated"] = terminated
		}
		inferenceSecret, managementSecret := cur.InferenceSecretID, cur.ManagementSecretID
		var orphan string
		if in.InferenceAPIKey != nil {
			if err := s.rotateGatewaySecret(ctx, q, tenantID, inferenceSecret.String, domain.SecretPurposeBackendInference, *in.InferenceAPIKey); err != nil {
				return err
			}
			changed["inference_key_rotated"] = true
		}
		switch {
		case in.ManagementAPIKey != nil && managementSecret.Valid:
			if err := s.rotateGatewaySecret(ctx, q, tenantID, managementSecret.String, domain.SecretPurposeBackendManagement, *in.ManagementAPIKey); err != nil {
				return err
			}
			changed["management_key_rotated"] = true
		case in.ManagementAPIKey != nil:
			sid, err := s.newGatewaySecret(ctx, q, tenantID, userID, id, domain.SecretPurposeBackendManagement, *in.ManagementAPIKey)
			if err != nil {
				return err
			}
			managementSecret, changed["management_key_set"] = text(sid), true
		case removeManagement && managementSecret.Valid:
			orphan, managementSecret, changed["management_key_removed"] = managementSecret.String, pgtype.Text{}, true
		}
		p, err := q.UpdateModelGatewayProvider(ctx, sqlc.UpdateModelGatewayProviderParams{
			TenantID: tenantID, ID: id, Name: spec.Name, Conversion: spec.Conversion, UpstreamBaseUrl: spec.UpstreamBaseURL, BackendVersion: spec.BackendVersion,
			InferenceBaseUrl: spec.InferenceBaseURL, InferenceSecretID: inferenceSecret, ManagementBaseUrl: spec.ManagementBaseURL,
			ManagementSecretID: managementSecret, ExternalScopeRef: spec.ExternalScopeRef, Status: status, AllowedProjectIds: allowed,
			ModelSync: modelSync, AutoDisableMissing: autoDisable,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "a model gateway provider with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		if err := s.deleteGatewaySecrets(ctx, q, tenantID, orphan); err != nil {
			return err
		}
		if syncOpts != curOpts {
			if p, err = setModelSyncOptions(ctx, q, tenantID, id, syncOpts); err != nil {
				return err
			}
		}
		if in.EffortRounding != nil && *in.EffortRounding != cur.EffortRounding {
			if p, err = q.SetModelGatewayProviderEffortRounding(ctx, sqlc.SetModelGatewayProviderEffortRoundingParams{
				TenantID: tenantID, ID: id, EffortRounding: *in.EffortRounding,
			}); err != nil {
				return err
			}
			changed["effort_rounding"] = *in.EffortRounding
		}
		if options != curOptions {
			if p, err = setManagementOptions(ctx, q, tenantID, id, curOptions, options, changed); err != nil {
				return err
			}
		}
		if in.SingleUpstreamAccount != nil && *in.SingleUpstreamAccount != cur.SingleUpstreamAccount {
			// withdrawing the attestation keeps the existing bindings: continuing them answers CONTINUATION_UNSUPPORTED
			// (no call) and they work again if it is given back within their TTL
			if p, err = q.SetModelGatewayProviderSingleUpstreamAccount(ctx, sqlc.SetModelGatewayProviderSingleUpstreamAccountParams{
				TenantID: tenantID, ID: id, SingleUpstreamAccount: *in.SingleUpstreamAccount,
			}); err != nil {
				return err
			}
			changed["single_upstream_account"] = *in.SingleUpstreamAccount
		}
		if reprobe || clearProbe {
			result := ""
			if reprobe {
				result = domain.GatewayManagementProbePending
			}
			if p, err = q.SetModelGatewayProviderManagementScope(ctx, sqlc.SetModelGatewayProviderManagementScopeParams{
				TenantID: tenantID, ID: id, ManagementScope: mscope, ManagementResult: result,
			}); err != nil {
				return err
			}
			if mscope != cur.ManagementScope {
				changed["management_scope"] = mscope
			}
		}
		if attest || clearAttest {
			by, at := pgtype.Text{}, pgtype.Timestamptz{}
			if attest {
				by, at = text(userID), ts(s.now().UTC())
			}
			if p, err = q.SetModelGatewayProviderDedicatedAttestation(ctx, sqlc.SetModelGatewayProviderDedicatedAttestationParams{
				TenantID: tenantID, ID: id, DedicatedAttestedBy: by, DedicatedAttestedAt: at,
			}); err != nil {
				return err
			}
			changed["dedicated_attested"] = attest
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelGatewayProvider", ResourceType: "model_gateway_provider", ResourceID: id, Params: changed,
		}); err != nil {
			return err
		}
		out, err = gatewayProviderView(ctx, q, p)
		return err
	})
	if err != nil || !reprobe {
		return out, err
	}
	return s.probeAfterSave(ctx, out)
}

// dedicatedPrecheck checks a request for the dedicated scope before the save: the tenant admin typed the
// connection's name (the attestation that the backend serves this tenant only), and the connection does not
// point at the platform-bundled Sub2API (decision 165).
func (s *ModelGatewayService) dedicatedPrecheck(attestation, name, inferenceURL, managementURL string) error {
	if !domain.ValidDedicatedAttestation(attestation, name) {
		return invalidArgument("dedicated_attestation", errors.New("type the connection's name to confirm that the backend serves this tenant only"))
	}
	if s.bundledHost(domain.BackendHostKey(inferenceURL), domain.BackendHostKey(managementURL)) {
		return errs.New(errs.CodeModelGatewayDedicatedNotAllowed, "the connection points at the backend bundled with the platform").
			WithDetails(map[string]any{"reason": domain.GatewayManagementProbeBundledBackend})
	}
	return nil
}

// dedicatedAllowed checks inside the save transaction that the platform allows dedicated management for the
// plugin, then runs the cross-tenant uniqueness check on the connection's addresses (a boolean only).
func (s *ModelGatewayService) dedicatedAllowed(ctx context.Context, q *sqlc.Queries, tenantID, pluginKey, inferenceURL, managementURL string) error {
	row, err := q.GetTenantModelGatewayPluginState(ctx, sqlc.GetTenantModelGatewayPluginStateParams{TenantID: tenantID, PluginKey: pluginKey})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if !row.AllowDedicatedManagement {
		return errs.New(errs.CodeModelGatewayDedicatedNotAllowed, "the platform does not allow dedicated management for this plugin").
			WithDetails(map[string]any{"reason": "platform_disallowed", "plugin_key": pluginKey})
	}
	var keys []string
	for _, k := range []string{domain.BackendHostKey(inferenceURL), domain.BackendHostKey(managementURL)} {
		if k != "" && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	shared, err := s.backendShared(ctx, tenantID, keys)
	if err != nil {
		return err
	}
	if shared {
		return errs.New(errs.CodeModelGatewayBackendShared, "a connection of another tenant points at the same backend")
	}
	return nil
}

// ProviderDeletion 是删除连接时尽力删除 OpenGent 在后端新建的推理 Key 的结果（第 186 项）；不删除 Key 时为 nil。
type ProviderDeletion struct {
	ManagedKeys gateway.KeyCleanupOutcome
}

// DeleteProvider 删除供应商配置或外部连接及其账户、模型目录与凭据；被路由组草稿或当前发布版本引用时返回 CONFLICT。deleteManagedKeys
// （第 186 项，默认 false）时先经 Gateway 尽力删除连接登记过的、OpenGent 新建的推理 Key（domain.CleanupCandidate；管理员原有的 Key 永远
// 不删除），后端失败不阻止删除连接，结果写审计并返回。连接必须具备 tokens.issue（同托管轮换，否则 MODEL_GATEWAY_CAPABILITY_UNAVAILABLE），
// 不能有进行中的轮换（OPERATION_IN_PROGRESS）。
//
// 顺序（第 331 项）：删除后端 Key 需要连接的凭据，只能在删除连接之前进行；为了不让"Key 已删、连接还在"的连接继续承接流量，删除 Key 之前
// 先在加锁的事务中再次确认没有引用与进行中的轮换，并把连接停用（DisableModelGatewayProviderForDeletion）。之后删除连接失败时连接保持停用，
// 管理员可以重试删除，或轮换 / 填入新 Key 后重新启用。
func (s *ModelGatewayService) DeleteProvider(ctx context.Context, id string, deleteManagedKeys bool) (*ProviderDeletion, error) {
	var out *ProviderDeletion
	if deleteManagedKeys {
		res, err := s.cleanupManagedKeys(ctx, id)
		if err != nil {
			return nil, err
		}
		out = &ProviderDeletion{ManagedKeys: res}
	}
	err := s.change(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		cur, err := loadGatewayProvider(ctx, q, tenantID, id, true)
		if err != nil {
			return err
		}
		inUse, err := q.ModelGatewayProviderInUse(ctx, sqlc.ModelGatewayProviderInUseParams{TenantID: tenantID, ProviderID: id})
		if err != nil {
			return err
		}
		if inUse {
			return errs.New(errs.CodeConflict, "the provider is used by a route group")
		}
		// bindings of the connection's stored replies go with it (their continuations then answer CONTINUATION_EXPIRED)
		if _, err := q.DeleteModelContinuationBindingsForProvider(ctx, sqlc.DeleteModelContinuationBindingsForProviderParams{
			TenantID: tenantID, ProviderID: id,
		}); err != nil {
			return err
		}
		secrets, err := q.ListModelGatewayAccountSecretIDs(ctx, sqlc.ListModelGatewayAccountSecretIDsParams{TenantID: tenantID, ProviderID: id})
		if err != nil {
			return err
		}
		secrets = append(secrets, cur.InferenceSecretID.String, cur.ManagementSecretID.String)
		if _, err := q.DeleteModelGatewayProvider(ctx, sqlc.DeleteModelGatewayProviderParams{TenantID: tenantID, ID: id}); err != nil {
			return err
		}
		if err := s.deleteGatewaySecrets(ctx, q, tenantID, secrets...); err != nil {
			return err
		}
		params := map[string]any{"plugin_key": cur.PluginKey, "name": cur.Name, "delete_managed_keys": deleteManagedKeys}
		if out != nil {
			params["managed_keys_deleted"], params["managed_keys_failed"] = out.ManagedKeys.Deleted, out.ManagedKeys.Failed
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteModelGatewayProvider", ResourceType: "model_gateway_provider", ResourceID: id, Params: params,
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// cleanupManagedKeys runs the best-effort deletion of the keys OpenGent created on the backend before the
// connection is deleted (it needs the connection's credentials): the caller is a tenant admin and the connection
// belongs to the tenant (404 otherwise), is not used by a route group (CONFLICT: nothing is deleted on the backend
// for a deletion that will be refused), has tokens.issue (and, for the global credential, passes the isolation
// check) and no rotation in progress; the Gateway deletes what it can (op tokens.cleanup) and the outcome is
// audited on its own, so it is kept even if the deletion that follows fails.
func (s *ModelGatewayService) cleanupManagedKeys(ctx context.Context, id string) (gateway.KeyCleanupOutcome, error) {
	sc, pr, err := scopeAndPrincipal(ctx)
	if err != nil {
		return gateway.KeyCleanupOutcome{}, err
	}
	if err := authz.CanTenant(pr, authz.ModelGatewayManage); err != nil {
		return gateway.KeyCleanupOutcome{}, fmt.Errorf("model gateway: %w", err)
	}
	scope := store.Scope{TenantID: sc.TenantID, UserID: pr.UserID}
	var capability domain.ConnectionCapability
	var dedicated bool
	var keys []string
	// deletable checks, on the connection read in q, that nothing references it and no rotation is in progress
	deletable := func(q *sqlc.Queries) error {
		inUse, err := q.ModelGatewayProviderInUse(ctx, sqlc.ModelGatewayProviderInUseParams{TenantID: sc.TenantID, ProviderID: id})
		if err != nil {
			return err
		}
		if inUse {
			return errs.New(errs.CodeConflict, "the provider is used by a route group")
		}
		if _, err := q.GetActiveModelGatewayOperation(ctx, sqlc.GetActiveModelGatewayOperationParams{TenantID: sc.TenantID, ProviderID: id}); err == nil {
			return errs.New(errs.CodeOperationPending, "a key rotation of this connection is in progress")
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		p, err := loadGatewayProvider(ctx, q, sc.TenantID, id, false)
		if err != nil {
			return err
		}
		if err := deletable(q); err != nil {
			return err
		}
		// the connection is disabled before the cleanup (below): judge the capability as for an active connection, so a
		// connection the admin disabled earlier can have its keys deleted too
		p.Status = domain.GatewayStatusActive
		capability, dedicated, keys, err = s.tokensIssue(ctx, q, sc.TenantID, p)
		return err
	}); err != nil {
		return gateway.KeyCleanupOutcome{}, fmt.Errorf("model gateway: %w", err)
	}
	if capability.Status != domain.GatewayCapabilitySupported {
		return gateway.KeyCleanupOutcome{}, capabilityUnavailable(capability.Reason)
	}
	if dedicated {
		shared, err := s.backendShared(ctx, sc.TenantID, keys)
		if err != nil {
			return gateway.KeyCleanupOutcome{}, err
		}
		if shared {
			return gateway.KeyCleanupOutcome{}, capabilityUnavailable(domain.GatewayManagementProbeSharedBackend)
		}
	}
	if s.manager == nil {
		return gateway.KeyCleanupOutcome{}, errGatewayTestUnavailable
	}
	// locked: the checks again (a route group or a rotation may have appeared meanwhile), then the connection is
	// disabled so that it carries no traffic and starts no rotation while its keys are deleted (item 331)
	disabled := false
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		if _, err := loadGatewayProvider(ctx, q, sc.TenantID, id, true); err != nil {
			return err
		}
		if err := deletable(q); err != nil {
			return err
		}
		n, err := q.DisableModelGatewayProviderForDeletion(ctx, sqlc.DisableModelGatewayProviderForDeletionParams{TenantID: sc.TenantID, ID: id})
		disabled = n > 0
		return err
	}); err != nil {
		return gateway.KeyCleanupOutcome{}, fmt.Errorf("model gateway: %w", err)
	}
	res, err := s.manager.ManageModelConnection(ctx, gateway.ManagementRequest{
		ConnectionTestRequest: gateway.ConnectionTestRequest{TenantID: sc.TenantID, ProviderID: id},
		Op:                    domain.GatewayManageTokensCleanup, Dedicated: dedicated,
	})
	callErr := gatewayCallError(err)
	out := gateway.KeyCleanupOutcome{Code: res.ErrorClass}
	if res.Cleanup != nil {
		out = *res.Cleanup
	}
	params := map[string]any{"deleted": out.Deleted, "failed": out.Failed, "disabled_for_deletion": disabled}
	if out.Code != "" {
		params["error_code"] = out.Code
	}
	entry := audit.Entry{Action: "cleanupModelGatewayProviderManagedKeys", ResourceType: "model_gateway_provider", ResourceID: id, Params: params}
	if callErr != nil {
		// the Gateway was not reached (or did not answer): the connection stays disabled and is not deleted
		params = map[string]any{"disabled_for_deletion": disabled, "error_code": "gateway_unavailable"}
		entry.Params, entry.Result = params, audit.ResultFailure
	}
	if err := s.store.WithScope(ctx, scope, func(q *sqlc.Queries) error { return s.audit.Record(ctx, q, entry) }); err != nil {
		return gateway.KeyCleanupOutcome{}, fmt.Errorf("model gateway: %w", err)
	}
	if callErr != nil {
		return gateway.KeyCleanupOutcome{}, callErr
	}
	return out, nil
}

// GatewayAccountInput 是新建或修改账户的参数；修改时 nil 表示不修改。AuthKind 只在新建时使用。Limits 不为 nil 时整体替换
// 调度限制（其中为 nil 的字段使用配置的默认值）。
type GatewayAccountInput struct {
	AuthKind     string
	AccountLabel *string
	APIKey       *string
	Status       *string
	Limits       *domain.AccountLimits
}

// Limits 返回账户的调度限制；其中为 nil 的字段使用配置的默认值。
func (a *GatewayAccount) Limits() domain.AccountLimits {
	return domain.AccountLimits{MaxConcurrency: int4Ptr(a.MaxConcurrency), MaxRPM: int4Ptr(a.MaxRpm)}
}

func int4Ptr(v pgtype.Int4) *int32 {
	if !v.Valid {
		return nil
	}
	return &v.Int32
}

func int4Of(v *int32) pgtype.Int4 {
	if v == nil {
		return pgtype.Int4{}
	}
	return pgtype.Int4{Int32: *v, Valid: true}
}

// accountLimitsParam 是审计参数中的调度限制（未设置的字段为 nil，表示默认值）。
func accountLimitsParam(l domain.AccountLimits) map[string]any {
	return map[string]any{"max_concurrency": l.MaxConcurrency, "max_rpm": l.MaxRPM}
}

func loadGatewayAccount(ctx context.Context, q *sqlc.Queries, tenantID, providerID, id string) (*GatewayAccount, error) {
	r, err := q.GetModelGatewayAccount(ctx, sqlc.GetModelGatewayAccountParams{TenantID: tenantID, ProviderID: providerID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errs.NotFound("model gateway account")
	}
	if err != nil {
		return nil, fmt.Errorf("load model gateway account %s: %w", id, err)
	}
	return &GatewayAccount{ModelGatewayAccount: r.ModelGatewayAccount, CredentialLast4: r.CredentialLast4}, nil
}

// ListAccounts 返回供应商配置的账户。
func (s *ModelGatewayService) ListAccounts(ctx context.Context, providerID string, pageSize int, pageToken string) (*Page[*GatewayAccount], error) {
	at, after, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	out := &Page[*GatewayAccount]{}
	err = s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		if _, err := loadGatewayProvider(ctx, q, tenantID, providerID, false); err != nil {
			return err
		}
		rows, err := q.ListModelGatewayAccounts(ctx, sqlc.ListModelGatewayAccountsParams{
			TenantID: tenantID, ProviderID: providerID, AfterCreatedAt: at, AfterID: after, PageLimit: int32(size + 1), //nolint:gosec // bounded
		})
		if err != nil {
			return err
		}
		rows, out.NextPageToken = paginate(rows, size, func(r sqlc.ListModelGatewayAccountsRow) (time.Time, string) {
			return r.ModelGatewayAccount.CreatedAt.Time, r.ModelGatewayAccount.ID
		})
		out.Items = make([]*GatewayAccount, 0, len(rows))
		for _, r := range rows {
			out.Items = append(out.Items, &GatewayAccount{ModelGatewayAccount: r.ModelGatewayAccount, CredentialLast4: r.CredentialLast4})
		}
		return nil
	})
	return out, err
}

// GetAccount 返回账户。
func (s *ModelGatewayService) GetAccount(ctx context.Context, providerID, id string) (*GatewayAccount, error) {
	var out *GatewayAccount
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		var err error
		out, err = loadGatewayAccount(ctx, q, tenantID, providerID, id)
		return err
	})
	return out, err
}

// CreateAccount 为自有供应商配置新建账户（本阶段只有 API Key 账户）；API Key 保存为 upstream_credential 密钥。
func (s *ModelGatewayService) CreateAccount(ctx context.Context, providerID string, in GatewayAccountInput) (*GatewayAccount, error) {
	if in.AccountLabel == nil || in.APIKey == nil {
		return nil, invalidArgument("api_key", errors.New("account_label and api_key are required"))
	}
	label, err := domain.NormalizeAccountLabel(*in.AccountLabel)
	if err != nil {
		return nil, gatewayFieldErr(err)
	}
	if err := domain.ValidateAPIKey(*in.APIKey); err != nil {
		return nil, invalidArgument("api_key", err)
	}
	status := domain.AccountStatusActive
	if in.Status != nil {
		if err := domain.ValidateAccountStatus(*in.Status); err != nil {
			return nil, gatewayFieldErr(err)
		}
		status = *in.Status
	}
	var limits domain.AccountLimits
	if in.Limits != nil {
		if err := in.Limits.Validate(); err != nil {
			return nil, gatewayFieldErr(err)
		}
		limits = *in.Limits
	}
	var out *GatewayAccount
	err = s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, providerID, true)
		if err != nil {
			return err
		}
		if err := domain.ValidateNewAccount(p.ProviderKind, in.AuthKind); err != nil {
			return gatewayFieldErr(err)
		}
		id := ids.New(ids.ModelGatewayAccount)
		sid, err := s.newGatewaySecret(ctx, q, tenantID, userID, id, domain.SecretPurposeUpstreamCredential, *in.APIKey)
		if err != nil {
			return err
		}
		a, err := q.CreateModelGatewayAccount(ctx, sqlc.CreateModelGatewayAccountParams{
			ID: id, TenantID: tenantID, ProviderID: providerID, SecretID: text(sid), AccountLabel: label, AuthKind: in.AuthKind,
			Status: status, CreatedBy: text(userID), MaxConcurrency: int4Of(limits.MaxConcurrency), MaxRpm: int4Of(limits.MaxRPM),
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "an account with this label already exists").WithDetails(map[string]any{"field": "account_label"})
		}
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "createModelGatewayAccount", ResourceType: "model_gateway_account", ResourceID: id,
			Params: map[string]any{
				"provider_id": providerID, "account_label": label, "auth_kind": in.AuthKind, "status": status, "limits": accountLimitsParam(limits),
			},
		}); err != nil {
			return err
		}
		out = &GatewayAccount{ModelGatewayAccount: a, CredentialLast4: secret.Last4(*in.APIKey)}
		return nil
	})
	return out, err
}

// UpdateAccount 修改账户名称、状态或轮换 API Key。
func (s *ModelGatewayService) UpdateAccount(ctx context.Context, providerID, id string, in GatewayAccountInput) (*GatewayAccount, error) {
	arg := sqlc.UpdateModelGatewayAccountParams{TenantID: "", ProviderID: providerID, ID: id}
	changed := map[string]any{}
	if in.AccountLabel != nil {
		label, err := domain.NormalizeAccountLabel(*in.AccountLabel)
		if err != nil {
			return nil, gatewayFieldErr(err)
		}
		arg.AccountLabel, changed["account_label"] = text(label), label
	}
	if in.Status != nil {
		if err := domain.ValidateAccountStatus(*in.Status); err != nil {
			return nil, gatewayFieldErr(err)
		}
		arg.Status, changed["status"] = text(*in.Status), *in.Status
	}
	if in.APIKey != nil {
		if err := domain.ValidateAPIKey(*in.APIKey); err != nil {
			return nil, invalidArgument("api_key", err)
		}
	}
	if in.Limits != nil {
		if err := in.Limits.Validate(); err != nil {
			return nil, gatewayFieldErr(err)
		}
		arg.SetLimits, arg.MaxConcurrency, arg.MaxRpm = true, int4Of(in.Limits.MaxConcurrency), int4Of(in.Limits.MaxRPM)
		changed["limits"] = accountLimitsParam(*in.Limits)
	}
	var out *GatewayAccount
	err := s.change(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		cur, err := loadGatewayAccount(ctx, q, tenantID, providerID, id)
		if err != nil {
			return err
		}
		if in.APIKey != nil {
			if !cur.SecretID.Valid {
				return invalidArgument("api_key", errors.New("this account has no OpenGent-managed credential"))
			}
			if err := s.rotateGatewaySecret(ctx, q, tenantID, cur.SecretID.String, domain.SecretPurposeUpstreamCredential, *in.APIKey); err != nil {
				return err
			}
			changed["value_rotated"] = true
		}
		arg.TenantID = tenantID
		if _, err := q.UpdateModelGatewayAccount(ctx, arg); isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "an account with this label already exists").WithDetails(map[string]any{"field": "account_label"})
		} else if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelGatewayAccount", ResourceType: "model_gateway_account", ResourceID: id, Params: changed,
		}); err != nil {
			return err
		}
		out, err = loadGatewayAccount(ctx, q, tenantID, providerID, id)
		return err
	})
	return out, err
}

// DeleteAccount 删除账户与其凭据。
func (s *ModelGatewayService) DeleteAccount(ctx context.Context, providerID, id string) error {
	return s.change(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		cur, err := loadGatewayAccount(ctx, q, tenantID, providerID, id)
		if err != nil {
			return err
		}
		if _, err := q.DeleteModelGatewayAccount(ctx, sqlc.DeleteModelGatewayAccountParams{TenantID: tenantID, ProviderID: providerID, ID: id}); err != nil {
			return err
		}
		if err := s.deleteGatewaySecrets(ctx, q, tenantID, cur.SecretID.String); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteModelGatewayAccount", ResourceType: "model_gateway_account", ResourceID: id,
			Params: map[string]any{"provider_id": providerID, "account_label": cur.AccountLabel},
		})
	})
}

// CatalogEntryInput 是新建或修改模型目录条目的参数；修改时 nil 表示不修改。BackendModel 与 BackendRouteRef 只在新建时使用。
// ContextTokens 为 0 表示未知。
type CatalogEntryInput struct {
	BackendModel, BackendRouteRef string
	ModelSlug, DisplayName        *string
	Protocols                     *[]string
	ContextTokens                 *int64
	Enabled                       *bool
	// Price 是每百万 Token 的价格（整体替换）；ClearPrice 删除价格。两者不能同时提供。
	Price      *domain.ModelPrice
	ClearPrice bool
}

// catalogPrice 校验并编码目录条目的价格；price 为 nil 时为空（没有价格）。
func catalogPrice(price *domain.ModelPrice) (*domain.ModelPrice, []byte, error) {
	if price == nil {
		return nil, nil, nil
	}
	p, err := price.Normalize()
	if err != nil {
		return nil, nil, gatewayFieldErr(err)
	}
	raw, err := json.Marshal(p)
	return &p, raw, err
}

func loadCatalogEntry(ctx context.Context, q *sqlc.Queries, tenantID, providerID, id string) (sqlc.ModelCatalogEntry, error) {
	e, err := q.GetModelCatalogEntry(ctx, sqlc.GetModelCatalogEntryParams{TenantID: tenantID, ProviderID: providerID, ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return e, errs.NotFound("model catalog entry")
	}
	if err != nil {
		return e, fmt.Errorf("load model catalog entry %s: %w", id, err)
	}
	return e, nil
}

func contextTokens(n int64) pgtype.Int4 {
	return pgtype.Int4{Int32: int32(n), Valid: n > 0} //nolint:gosec // bounded by domain.MaxContextTokens
}

// ListCatalogEntries 返回供应商配置的模型目录。
func (s *ModelGatewayService) ListCatalogEntries(ctx context.Context, providerID string, pageSize int, pageToken string) (*Page[sqlc.ModelCatalogEntry], error) {
	at, after, size, err := pageArgs(pageToken, pageSize)
	if err != nil {
		return nil, err
	}
	out := &Page[sqlc.ModelCatalogEntry]{}
	err = s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		if _, err := loadGatewayProvider(ctx, q, tenantID, providerID, false); err != nil {
			return err
		}
		rows, err := q.ListModelCatalogEntries(ctx, sqlc.ListModelCatalogEntriesParams{
			TenantID: tenantID, ProviderID: providerID, AfterCreatedAt: at, AfterID: after, PageLimit: int32(size + 1), //nolint:gosec // bounded
		})
		if err != nil {
			return err
		}
		out.Items, out.NextPageToken = paginate(rows, size, func(r sqlc.ModelCatalogEntry) (time.Time, string) { return r.CreatedAt.Time, r.ID })
		return nil
	})
	return out, err
}

// GetCatalogEntry 返回模型目录条目。
func (s *ModelGatewayService) GetCatalogEntry(ctx context.Context, providerID, id string) (sqlc.ModelCatalogEntry, error) {
	var out sqlc.ModelCatalogEntry
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		var err error
		out, err = loadCatalogEntry(ctx, q, tenantID, providerID, id)
		return err
	})
	return out, err
}

// CreateCatalogEntry 由管理员将后端模型发布到模型目录；上游发现与同步不会自动发布条目。
func (s *ModelGatewayService) CreateCatalogEntry(ctx context.Context, providerID string, in CatalogEntryInput) (sqlc.ModelCatalogEntry, error) {
	spec := domain.CatalogEntrySpec{BackendModel: in.BackendModel, BackendRouteRef: in.BackendRouteRef}
	assign(&spec.ModelSlug, in.ModelSlug)
	assign(&spec.DisplayName, in.DisplayName)
	if in.Protocols != nil {
		spec.Protocols = *in.Protocols
	}
	if in.ContextTokens != nil {
		spec.ContextTokens = *in.ContextTokens
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	price, priceRaw, err := catalogPrice(in.Price)
	if err != nil {
		return sqlc.ModelCatalogEntry{}, err
	}
	var out sqlc.ModelCatalogEntry
	err = s.change(ctx, func(q *sqlc.Queries, tenantID, userID string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, providerID, false)
		if err != nil {
			return err
		}
		if spec, err = spec.Normalize(p.ProviderKind); err != nil {
			return gatewayFieldErr(err)
		}
		out, err = q.CreateModelCatalogEntry(ctx, sqlc.CreateModelCatalogEntryParams{
			ID: ids.New(ids.ModelCatalogEntry), TenantID: tenantID, ProviderID: providerID, BackendModel: spec.BackendModel,
			BackendRouteRef: spec.BackendRouteRef, ModelSlug: spec.ModelSlug, DisplayName: spec.DisplayName, Protocols: spec.Protocols,
			ContextTokens: contextTokens(spec.ContextTokens), Source: "manual", Enabled: enabled, CreatedBy: text(userID),
			PriceSnapshot: priceRaw,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "this backend model is already in the catalog").WithDetails(map[string]any{"field": "backend_model"})
		}
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "createModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: out.ID,
			Params: map[string]any{
				"provider_id": providerID, "backend_model": spec.BackendModel, "backend_route_ref": spec.BackendRouteRef,
				"model_slug": spec.ModelSlug, "protocols": spec.Protocols, "enabled": enabled, "price": price,
			},
		})
	})
	return out, err
}

// UpdateCatalogEntry 修改模型目录条目。后端模型与后端路由是条目的身份，不能修改。
func (s *ModelGatewayService) UpdateCatalogEntry(ctx context.Context, providerID, id string, in CatalogEntryInput) (sqlc.ModelCatalogEntry, error) {
	if in.ClearPrice && in.Price != nil {
		return sqlc.ModelCatalogEntry{}, invalidArgument("clear_price", errors.New("clear_price cannot be combined with price"))
	}
	price, priceRaw, err := catalogPrice(in.Price)
	if err != nil {
		return sqlc.ModelCatalogEntry{}, err
	}
	var out sqlc.ModelCatalogEntry
	err = s.change(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, providerID, false)
		if err != nil {
			return err
		}
		cur, err := loadCatalogEntry(ctx, q, tenantID, providerID, id)
		if err != nil {
			return err
		}
		spec := domain.CatalogEntrySpec{
			BackendModel: cur.BackendModel, BackendRouteRef: cur.BackendRouteRef, ModelSlug: cur.ModelSlug,
			DisplayName: cur.DisplayName, Protocols: cur.Protocols, ContextTokens: int64(cur.ContextTokens.Int32),
		}
		assign(&spec.ModelSlug, in.ModelSlug)
		assign(&spec.DisplayName, in.DisplayName)
		changed := map[string]any{}
		if in.Protocols != nil {
			spec.Protocols = *in.Protocols
		}
		if in.ContextTokens != nil {
			spec.ContextTokens = *in.ContextTokens
		}
		if spec, err = spec.Normalize(p.ProviderKind); err != nil {
			return gatewayFieldErr(err)
		}
		enabled := cur.Enabled
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		if spec.ModelSlug != cur.ModelSlug {
			changed["model_slug"] = spec.ModelSlug
		}
		if spec.DisplayName != cur.DisplayName {
			changed["display_name"] = spec.DisplayName
		}
		if !slices.Equal(spec.Protocols, cur.Protocols) {
			changed["protocols"] = spec.Protocols
		}
		if spec.ContextTokens != int64(cur.ContextTokens.Int32) {
			changed["context_tokens"] = spec.ContextTokens
		}
		if enabled != cur.Enabled {
			changed["enabled"] = enabled
		}
		// 价格只影响之后的请求：已记录的用量事件保存了当时的价格快照。
		snapshot := cur.PriceSnapshot
		switch {
		case in.ClearPrice:
			if len(snapshot) > 0 {
				changed["price"] = nil
			}
			snapshot = nil
		case price != nil:
			if old, ok := decodePrice(cur.PriceSnapshot); !ok || old != *price {
				changed["price"] = price
			}
			snapshot = priceRaw
		}
		out, err = q.UpdateModelCatalogEntry(ctx, sqlc.UpdateModelCatalogEntryParams{
			TenantID: tenantID, ProviderID: providerID, ID: id, ModelSlug: spec.ModelSlug, DisplayName: spec.DisplayName,
			Protocols: spec.Protocols, ContextTokens: contextTokens(spec.ContextTokens), Enabled: enabled,
			PriceSnapshot: snapshot,
		})
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "updateModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: id, Params: changed,
		})
	})
	return out, err
}

// DeleteCatalogEntry 删除模型目录条目；被路由组草稿或当前发布版本引用时返回 CONFLICT。
func (s *ModelGatewayService) DeleteCatalogEntry(ctx context.Context, providerID, id string) error {
	return s.change(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		cur, err := loadCatalogEntry(ctx, q, tenantID, providerID, id)
		if err != nil {
			return err
		}
		inUse, err := q.ModelCatalogEntryInUse(ctx, sqlc.ModelCatalogEntryInUseParams{
			TenantID: tenantID, ProviderID: providerID, BackendModel: cur.BackendModel, BackendRouteRef: cur.BackendRouteRef,
		})
		if err != nil {
			return err
		}
		if inUse {
			return errs.New(errs.CodeConflict, "the catalog entry is used by a route group")
		}
		if _, err := q.DeleteModelCatalogEntry(ctx, sqlc.DeleteModelCatalogEntryParams{TenantID: tenantID, ProviderID: providerID, ID: id}); err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action: "deleteModelCatalogEntry", ResourceType: "model_catalog_entry", ResourceID: id,
			Params: map[string]any{"provider_id": providerID, "backend_model": cur.BackendModel, "model_slug": cur.ModelSlug},
		})
	})
}
