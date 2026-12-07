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

// 新 Key 仅驻留内存不返回不记录；任一步失败保留旧 Key 并清理新建 Key（失败标 cleanup_pending）。

const RotationTimeout = 2 * time.Minute

// CLIProxyAPI 保存配置后异步重载，需重试窗口等待新 Key 生效。
const DefaultRotationVerifyWindow = 20 * time.Second

var ErrRotationConflict = errors.New("the connection's inference key changed during the rotation")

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

// 密钥摘要未知（如 New API reveal 失败）时同时匹配 ID 与 Name，防连接改址后误删另一后端同 ID 对象。
func (r ManagedRef) holds(cur modelgateway.BackendTokenRef) bool {
	switch {
	case cur.KeyHash != "" && r.KeyHash == cur.KeyHash:
		return true
	case r.KeyHash == "" && cur.ExternalID != "" && r.ExternalID == cur.ExternalID && r.Name == cur.Name:
		return true
	}
	return false
}

type KeyRotationState struct {
	SecretID      string
	SecretVersion time.Time
	Refs          []ManagedRef
}

type ModelKeyRotationStore interface {
	KeyRotationState(ctx context.Context, tenantID, providerID string) (KeyRotationState, error)
	CreateManagedRef(ctx context.Context, tenantID, providerID, operationID string, ref ManagedRef) (ManagedRef, error)
	UpdateManagedRef(ctx context.Context, tenantID string, ref ManagedRef) error
	// 单事务 CAS 写入新 Key（校验版本与 oldKey 未变），将 newRef 标 active、oldRef 标 revoking。
	StoreRotatedKey(ctx context.Context, tenantID string, state KeyRotationState, newRef, oldRef ManagedRef, oldKey, key string) error
}

type KeyRotationOutcome struct {
	Code     string   `json:"code,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	Cleaned  int      `json:"cleaned,omitempty"`
	NewRefID string   `json:"new_ref_id,omitempty"`
}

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

	cur, err := issuer.CurrentToken(ctx, target, oldCred)
	if err != nil {
		return fail(err), tier
	}
	// 人工替换的旧 active ref 仅标 detached，绝不删除。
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
		// 若之前待清理的 Key 被人工恢复使用，须重新接管以免误删。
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
	// Register the successor before creating anything on the backend so failures can still be cleaned up.
	next, err := g.KeyRotations.CreateManagedRef(ctx, req.TenantID, req.ProviderID, req.OperationID, ManagedRef{
		Origin: domain.ManagedRefIssued, Status: domain.ManagedRefCreating,
	})
	if err != nil {
		return internal("register the new key", err), tier
	}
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
	if err := g.verifyKey(ctx, plugin, probe, cred); err != nil {
		out.Code = domain.RotationVerificationFailed
		res := done(domain.GatewayTestUnhealthy)
		cleanup()
		return res, tier
	}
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

type KeyCleanupOutcome struct {
	Deleted int    `json:"deleted"`
	Failed  int    `json:"failed"`
	Code    string `json:"code,omitempty"`
}

// 仅删 OpenGent 签发的 issued Key（绝不删 adopted/未登记 Key），版本不符即中止；支持在已停用连接上执行。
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
		return done(""), tier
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
	// 脱离请求取消更新清理状态，防超时丢弃已删除记录。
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
