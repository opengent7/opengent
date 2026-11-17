package gateway

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/connector"
)

// 托管轮换推理 Key（plan-model-gateway-plugins.md §6.1.1，PR E.7）：控制面的 River 任务经内部端点（op tokens.rotate，带操作 ID）请
// Gateway 执行一次轮换。Gateway 在租户作用域内解密凭据、编排 connector 的三步，并在每一步之间把托管对象登记到 model_gateway_managed_refs；
// 新 Key 只在 Gateway 内存中出现一次，验证后直接存入连接的推理密钥（Secret Box，只在密钥自轮换开始后没有被修改时写入），从不返回、
// 不记录。任何一步失败时旧 Key 保持可用，已新建的 Key 被清理（清理失败时登记为 cleanup_pending，下次轮换重试）。

// RotationTimeout 是一次轮换在 Gateway 上的总上限（含新 Key 生效前的推理探测重试）。
const RotationTimeout = 2 * time.Minute

// DefaultRotationVerifyWindow 是新 Key 推理探测的重试时间（CLIProxyAPI 保存配置后异步重新加载）。
const DefaultRotationVerifyWindow = 20 * time.Second

// ErrRotationConflict 表示存入新 Key 时连接的推理密钥已被修改（或连接已没有推理密钥）：不覆盖。
var ErrRotationConflict = errors.New("the connection's inference key changed during the rotation")

// ManagedRef 是 model_gateway_managed_refs 的一行（非秘密）。
type ManagedRef struct {
	ID         string
	Seq        int32
	Origin     string
	Name       string
	ExternalID string
	KeyHash    string
	Status     string
}

func (r ManagedRef) backend() modelgateway.BackendTokenRef {
	return modelgateway.BackendTokenRef{ExternalID: r.ExternalID, KeyHash: r.KeyHash, Name: r.Name}
}

// holds reports whether the ref is the backend object cur: the same key digest, or (a ref recorded before its key
// was known, e.g. a New API token whose reveal failed) the same backend object ID and name — the name too, since an
// ID alone may be another backend's object after the connection was pointed elsewhere.
func (r ManagedRef) holds(cur modelgateway.BackendTokenRef) bool {
	switch {
	case cur.KeyHash != "" && r.KeyHash == cur.KeyHash:
		return true
	case r.KeyHash == "" && cur.ExternalID != "" && r.ExternalID == cur.ExternalID && r.Name == cur.Name:
		return true
	}
	return false
}

// KeyRotationState 是轮换开始时连接的推理密钥版本与已登记的托管对象。
type KeyRotationState struct {
	SecretID      string
	SecretVersion time.Time
	Refs          []ManagedRef
}

// ModelKeyRotationStore 是 Gateway 在轮换中读写的托管对象与推理密钥（service 层实现，租户作用域）。
type ModelKeyRotationStore interface {
	// KeyRotationState 读取连接推理密钥的版本与托管对象；连接没有推理密钥时返回 ErrRotationConflict。
	KeyRotationState(ctx context.Context, tenantID, providerID string) (KeyRotationState, error)
	// CreateManagedRef 登记一个托管对象（分配 ID 与序号；issued 的名称为 domain.ManagedTokenName）。
	CreateManagedRef(ctx context.Context, tenantID, providerID, operationID string, ref ManagedRef) (ManagedRef, error)
	// UpdateManagedRef 写入对象的外部 ID、Key 摘要与状态。
	UpdateManagedRef(ctx context.Context, tenantID string, ref ManagedRef) error
	// StoreRotatedKey 在一个事务中把新 Key 加密写入连接的推理密钥（只在版本仍为 state、值仍为轮换开始时的 oldKey 时，否则
	// ErrRotationConflict）、把 newRef 标为 active、oldRef 标为 revoking。
	StoreRotatedKey(ctx context.Context, tenantID string, state KeyRotationState, newRef, oldRef ManagedRef, oldKey, key string) error
}

// KeyRotationOutcome 是一次轮换的结果（没有 Key、地址与后端正文）。
type KeyRotationOutcome struct {
	// Code 是失败代码（domain.Rotation* 或管理读取的失败分类）；成功时为空。
	Code     string   `json:"code,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	// Cleaned 是本次清理掉的之前遗留的托管对象数。
	Cleaned int `json:"cleaned,omitempty"`
	// NewRefID 是新 Key 的托管对象（成功时）。
	NewRefID string `json:"new_ref_id,omitempty"`
}

// rotationCode maps a connector error to the rotation's failure code.
func rotationCode(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, modelgateway.ErrBackendTokenNotFound):
		return domain.RotationOldKeyNotFound
	case errors.Is(err, modelgateway.ErrBackendTokenAmbiguous):
		return domain.RotationOldKeyAmbiguous
	case errors.Is(err, connector.ErrVersionMismatch):
		return domain.RotationVersionMismatch
	}
	return managementErrorClass(ctx, err)
}

// rotateKey runs one managed rotation (op tokens.rotate) for req.OperationID.
func (g *ModelGateway) rotateKey(ctx context.Context, p *CredentialProxy, req ManagementRequest, probe ModelConnectionProbe) (ManagementResult, modelgateway.ManagementTier) {
	out := &KeyRotationOutcome{}
	done := func(class string) ManagementResult {
		res := ManagementResult{OK: class == "", ErrorClass: class, CheckedAt: p.now().UTC(), Rotation: out}
		if class != "" && out.Code == "" {
			out.Code = class
		}
		return res
	}
	plugin, ok := g.Plugins[probe.PluginKey]
	switch {
	case !probe.Active:
		return done(domain.GatewayTestDisabled), ""
	case !ok:
		return done(domain.GatewayTestPluginUnavailable), ""
	}
	issuer, ok := plugin.(modelgateway.TokenIssuerPlugin)
	manifest := plugin.Manifest()
	tier := manifest.CapabilityTiers[modelgateway.CapabilityTokensIssue]
	if !ok || !probe.External || tier == "" || manifest.CapabilityStatus(modelgateway.CapabilityTokensIssue) != modelgateway.CapabilitySupported ||
		g.KeyRotations == nil || probe.BaseURL == nil {
		return done(domain.GatewayTestUnsupported), tier
	}
	ctx, cancel := context.WithTimeout(ctx, RotationTimeout)
	defer cancel()
	target, class := g.resolveTarget(ctx, p, req, probe, tier)
	if class != "" {
		return done(class), tier
	}
	target.KeySalt = req.ProviderID
	const op = modelgateway.CapabilityTokensIssue
	key := breakerKey(req.TenantID, req.ProviderID, target.Tier, target.Credential)
	if g.breaker.tripped(key, op) {
		return done(domain.GatewayManagementForbidden), tier
	}
	fail := func(err error) ManagementResult {
		out.Code = rotationCode(ctx, err)
		class := managementErrorClass(ctx, err)
		if class == domain.GatewayManagementForbidden {
			g.breaker.tripOn(key, op, err)
		}
		return done(class)
	}
	internal := func(msg string, err error) ManagementResult {
		p.Logger.ErrorContext(ctx, msg, "tenant_id", req.TenantID, "provider_id", req.ProviderID, "operation_id", req.OperationID, "error", err)
		return done(domain.GatewayTestInternal)
	}
	oldCred, err := g.Routes.ModelCredential(ctx, req.TenantID, req.ProviderID, "")
	switch {
	case errors.Is(err, ErrCredentialDenied):
		return done(domain.GatewayTestNoCredential), tier
	case err != nil:
		return internal("load the inference credential for a key rotation", err), tier
	}
	state, err := g.KeyRotations.KeyRotationState(ctx, req.TenantID, req.ProviderID)
	switch {
	case errors.Is(err, ErrRotationConflict):
		out.Code = domain.RotationConnectionChanged
		return done(domain.GatewayTestNoCredential), tier
	case err != nil:
		return internal("load the key rotation state", err), tier
	}

	// 1. the connection's current key on the backend (read only; the version gate)
	cur, err := issuer.CurrentToken(ctx, target, oldCred)
	if err != nil {
		return fail(err), tier
	}
	// 2. adopt it as a managed ref (the first rotation) or find it among the refs; other active refs are no longer
	// the connection's key (replaced by hand meanwhile): detached, never deleted
	var current ManagedRef
	for _, r := range state.Refs {
		switch {
		case r.Status == domain.ManagedRefActive && r.KeyHash == cur.KeyHash:
			current = r
		case r.Status == domain.ManagedRefActive:
			r.Status = domain.ManagedRefDetached
			if err := g.KeyRotations.UpdateManagedRef(ctx, req.TenantID, r); err != nil {
				return internal("detach a managed key", err), tier
			}
		}
	}
	if current.ID == "" {
		// a key an earlier rotation left to clean up, put back in use since: it is the connection's key again
		for _, r := range slices.Backward(state.Refs) {
			if r.Status != domain.ManagedRefActive && r.holds(cur) {
				r.Status, r.KeyHash = domain.ManagedRefActive, cur.KeyHash
				if r.ExternalID == "" {
					r.ExternalID = cur.ExternalID
				}
				if err := g.KeyRotations.UpdateManagedRef(ctx, req.TenantID, r); err != nil {
					return internal("reinstate the current key", err), tier
				}
				current = r
				break
			}
		}
	}
	if current.ID == "" {
		current, err = g.KeyRotations.CreateManagedRef(ctx, req.TenantID, req.ProviderID, req.OperationID, ManagedRef{
			Origin: domain.ManagedRefAdopted, Name: cur.Name, ExternalID: cur.ExternalID, KeyHash: cur.KeyHash, Status: domain.ManagedRefActive,
		})
		if err != nil {
			return internal("adopt the current key", err), tier
		}
	}
	// 3. clean up what earlier rotations left behind (only registered refs, never the current key); the admin's
	// original key the connection chose to keep (item 182) is detached instead of deleted
	for _, r := range state.Refs {
		if r.ID == current.ID || (r.Status != domain.ManagedRefCreating && r.Status != domain.ManagedRefCleanupPending && r.Status != domain.ManagedRefRevoking) {
			continue
		}
		if r.holds(cur) {
			continue
		}
		if r.Origin == domain.ManagedRefAdopted && req.KeepOriginalKey {
			r.Status = domain.ManagedRefDetached
			if err := g.KeyRotations.UpdateManagedRef(ctx, req.TenantID, r); err != nil {
				return internal("keep the original key", err), tier
			}
			continue
		}
		if r.KeyHash == "" && r.ExternalID == "" && r.Name == "" {
			continue
		}
		if err := issuer.RevokeToken(ctx, target, r.backend()); err != nil {
			if r.Status != domain.ManagedRefCleanupPending {
				r.Status = domain.ManagedRefCleanupPending
				// best effort: if this write fails the ref keeps creating / revoking, which the next rotation retries too
				_ = g.KeyRotations.UpdateManagedRef(ctx, req.TenantID, r)
			}
			out.Warnings = appendOnce(out.Warnings, domain.RotationWarnCleanupPending)
			continue
		}
		if r.Status == domain.ManagedRefRevoking {
			r.Status = domain.ManagedRefRevoked
		} else {
			r.Status = domain.ManagedRefFailed
		}
		if err := g.KeyRotations.UpdateManagedRef(ctx, req.TenantID, r); err != nil {
			return internal("record a cleaned managed key", err), tier
		}
		out.Cleaned++
	}
	// 4. register the successor before anything is created on the backend
	next, err := g.KeyRotations.CreateManagedRef(ctx, req.TenantID, req.ProviderID, req.OperationID, ManagedRef{
		Origin: domain.ManagedRefIssued, Status: domain.ManagedRefCreating,
	})
	if err != nil {
		return internal("register the new key", err), tier
	}
	// cleanup removes a successor that will not be used; a failed removal stays registered for the next rotation
	cleanup := func() {
		if next.KeyHash == "" && next.ExternalID == "" && next.Name == "" {
			return
		}
		cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), DefaultManagementTimeout)
		defer ccancel()
		if err := issuer.RevokeToken(cctx, target, next.backend()); err != nil {
			next.Status = domain.ManagedRefCleanupPending
			out.Warnings = appendOnce(out.Warnings, domain.RotationWarnCleanupPending)
		} else {
			next.Status = domain.ManagedRefFailed
		}
		if err := g.KeyRotations.UpdateManagedRef(cctx, req.TenantID, next); err != nil {
			p.Logger.ErrorContext(cctx, "record the cleanup of a new key", "tenant_id", req.TenantID, "provider_id", req.ProviderID,
				"operation_id", req.OperationID, "error", err)
		}
	}
	// 5. create it; the connector reports the new object as soon as it can identify it
	issued, cred, err := issuer.IssueToken(ctx, target, next.Name, cur, func(r modelgateway.BackendTokenRef) error {
		next.ExternalID, next.KeyHash = r.ExternalID, r.KeyHash
		return g.KeyRotations.UpdateManagedRef(ctx, req.TenantID, next)
	})
	if err != nil {
		if next.ExternalID == "" && issued.ExternalID != "" {
			next.ExternalID = issued.ExternalID
		}
		res := fail(err)
		cleanup()
		return res, tier
	}
	next.ExternalID, next.KeyHash = issued.ExternalID, issued.KeyHash
	// 6. verify it with an inference probe (it may take a moment to become valid)
	if err := g.verifyKey(ctx, plugin, probe, cred); err != nil {
		out.Code = domain.RotationVerificationFailed
		res := done(domain.GatewayTestUnhealthy)
		cleanup()
		return res, tier
	}
	// 7. store it in Secret Box (the connection's inference secret, if unchanged since the start)
	if err := g.KeyRotations.StoreRotatedKey(ctx, req.TenantID, state, next, current, oldCred.Value, cred.Value); err != nil {
		if errors.Is(err, ErrRotationConflict) {
			out.Code = domain.RotationConnectionChanged
			res := done(domain.GatewayBackendPrecondition)
			cleanup()
			return res, tier
		}
		res := internal("store the rotated key", err)
		cleanup()
		return res, tier
	}
	next.Status, current.Status = domain.ManagedRefActive, domain.ManagedRefRevoking
	out.NewRefID = next.ID
	// 8. remove the old key; it stays usable (and registered for the next rotation) if that fails. The admin's
	// original key is kept when the connection says so (item 182): detached, never deleted afterwards
	switch {
	case current.Origin == domain.ManagedRefAdopted && req.KeepOriginalKey:
		current.Status = domain.ManagedRefDetached
		out.Warnings = appendOnce(out.Warnings, domain.RotationWarnOriginalKeyKept)
	case issuer.RevokeToken(ctx, target, current.backend()) != nil:
		current.Status = domain.ManagedRefCleanupPending
		out.Warnings = appendOnce(out.Warnings, domain.RotationWarnOldKeyNotRevoked)
	default:
		current.Status = domain.ManagedRefRevoked
	}
	if err := g.KeyRotations.UpdateManagedRef(ctx, req.TenantID, current); err != nil {
		p.Logger.ErrorContext(ctx, "record the old key's removal", "tenant_id", req.TenantID, "provider_id", req.ProviderID,
			"operation_id", req.OperationID, "error", err)
	}
	return done(""), tier
}

// KeyCleanupOutcome 是删除连接时删除 OpenGent 新建的推理 Key（op tokens.cleanup，第 186 项）的结果：只有数量与失败代码，没有 Key、地址
// 与后端正文。
type KeyCleanupOutcome struct {
	// Deleted 是在后端删除（或已不存在）的 Key 数；Failed 是没有删除的数量（Key 仍在后端）。
	Deleted int `json:"deleted"`
	Failed  int `json:"failed"`
	// Code 是没有全部删除时第一个失败的代码（domain.RotationVersionMismatch 或管理读取的失败分类）。
	Code string `json:"code,omitempty"`
}

// cleanupKeys deletes the keys OpenGent created on the backend for the connection (op tokens.cleanup, item 186):
// only registered refs of origin issued that may still exist (domain.CleanupCandidate) — never the admin's
// original key (adopted) nor any key OpenGent never registered. Best effort: each ref is tried once (a version
// mismatch stops the rest, every write would be refused alike); deleted refs are recorded revoked, the others
// cleanup_pending. The capability, tier and version gate are those of tokens.issue. The connection may be disabled:
// the control plane disables it before the cleanup, so that a connection whose deletion then fails does not keep
// serving with a deleted key (item 331).
func (g *ModelGateway) cleanupKeys(ctx context.Context, p *CredentialProxy, req ManagementRequest, probe ModelConnectionProbe) (ManagementResult, modelgateway.ManagementTier) {
	out := &KeyCleanupOutcome{}
	done := func(class string) ManagementResult {
		if class != "" && out.Code == "" {
			out.Code = class
		}
		return ManagementResult{OK: class == "", ErrorClass: class, CheckedAt: p.now().UTC(), Cleanup: out}
	}
	plugin, ok := g.Plugins[probe.PluginKey]
	if !ok {
		return done(domain.GatewayTestPluginUnavailable), ""
	}
	issuer, ok := plugin.(modelgateway.TokenIssuerPlugin)
	manifest := plugin.Manifest()
	tier := manifest.CapabilityTiers[modelgateway.CapabilityTokensIssue]
	if !ok || !probe.External || tier == "" || manifest.CapabilityStatus(modelgateway.CapabilityTokensIssue) != modelgateway.CapabilitySupported ||
		g.KeyRotations == nil {
		return done(domain.GatewayTestUnsupported), tier
	}
	state, err := g.KeyRotations.KeyRotationState(ctx, req.TenantID, req.ProviderID)
	if err != nil && !errors.Is(err, ErrRotationConflict) {
		p.Logger.ErrorContext(ctx, "load the managed keys for a cleanup", "tenant_id", req.TenantID, "provider_id", req.ProviderID, "error", err)
		return done(domain.GatewayTestInternal), tier
	}
	var refs []ManagedRef
	for _, r := range state.Refs {
		if domain.CleanupCandidate(r.Origin, r.Status) && (r.KeyHash != "" || r.ExternalID != "" || r.Name != "") {
			refs = append(refs, r)
		}
	}
	if len(refs) == 0 {
		return done(""), tier // nothing OpenGent created is left: no credential is decrypted, the backend is not called
	}
	ctx, cancel := context.WithTimeout(ctx, RotationTimeout)
	defer cancel()
	target, class := g.resolveTarget(ctx, p, req, probe, tier)
	if class != "" {
		out.Failed = len(refs)
		return done(class), tier
	}
	target.KeySalt = req.ProviderID
	const op = modelgateway.CapabilityTokensIssue
	key := breakerKey(req.TenantID, req.ProviderID, target.Tier, target.Credential)
	if g.breaker.tripped(key, op) {
		out.Failed = len(refs)
		return done(domain.GatewayManagementForbidden), tier
	}
	// the records outlive the call's deadline (the control plane deletes them with the connection right after)
	sctx := context.WithoutCancel(ctx)
	for i, r := range refs {
		err := issuer.RevokeToken(ctx, target, r.backend())
		if err == nil {
			r.Status = domain.ManagedRefRevoked
			out.Deleted++
		} else {
			code := rotationCode(ctx, err)
			if managementErrorClass(ctx, err) == domain.GatewayManagementForbidden {
				g.breaker.tripOn(key, op, err)
			}
			if out.Code == "" {
				out.Code = code
			}
			r.Status = domain.ManagedRefCleanupPending
			out.Failed++
			if code == domain.RotationVersionMismatch || ctx.Err() != nil {
				// every other write would be refused alike: the rest stay on the backend
				out.Failed += len(refs) - i - 1
				_ = g.KeyRotations.UpdateManagedRef(sctx, req.TenantID, r)
				break
			}
		}
		if err := g.KeyRotations.UpdateManagedRef(sctx, req.TenantID, r); err != nil {
			p.Logger.ErrorContext(sctx, "record a cleaned managed key", "tenant_id", req.TenantID, "provider_id", req.ProviderID, "error", err)
		}
	}
	res := done("")
	res.OK = out.Failed == 0
	if !res.OK {
		res.ErrorClass = out.Code
	}
	return res, tier
}

// verifyKey probes the backend's inference API with the new key until it answers (or the window ends).
func (g *ModelGateway) verifyKey(ctx context.Context, plugin modelgateway.Plugin, probe ModelConnectionProbe, cred modelgateway.Credential) error {
	window := g.RotationVerifyWindow
	if window <= 0 {
		window = DefaultRotationVerifyWindow
	}
	ctx, cancel := context.WithTimeout(ctx, window)
	defer cancel()
	up := modelgateway.Upstream{BaseURL: probe.BaseURL, Protocol: probe.Protocol, Credential: cred}
	for {
		err := plugin.ValidateConnection(ctx, up)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func appendOnce(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}
