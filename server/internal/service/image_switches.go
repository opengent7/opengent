package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/proto"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func tenantImageSwitches(ctx context.Context, q *sqlc.Queries, tenantID string) (domain.ImagePolicy, domain.ImageSwitches, error) {
	settings, err := imageBuildSettings(ctx, q)
	if err != nil {
		return domain.ImagePolicy{}, domain.ImageSwitches{}, err
	}
	t, err := q.GetTenant(ctx, tenantID)
	if err != nil {
		return domain.ImagePolicy{}, domain.ImageSwitches{}, err
	}
	p, err := domain.ParseImagePolicy(t.ImagePolicy)
	if err != nil {
		return domain.ImagePolicy{}, domain.ImageSwitches{}, err
	}
	return p, domain.EffectiveImageSwitches(settings, p), nil
}

func loadTenantImageSwitches(ctx context.Context, st Store, scope store.Scope) (domain.ImagePolicy, domain.ImageSwitches, error) {
	var (
		settings domain.ImageBuildSettings
		t        sqlc.Tenant
	)
	if err := withScopeReadBatch(ctx, st, scope,
		func(q *sqlc.Queries) error {
			got, err := imageBuildSettings(ctx, q)
			if err != nil {
				return err
			}
			settings = got
			return nil
		},
		func(q *sqlc.Queries) error {
			got, err := q.GetTenant(ctx, scope.TenantID)
			if err != nil {
				return err
			}
			t = got
			return nil
		},
	); err != nil {
		return domain.ImagePolicy{}, domain.ImageSwitches{}, err
	}
	p, err := domain.ParseImagePolicy(t.ImagePolicy)
	if err != nil {
		return domain.ImagePolicy{}, domain.ImageSwitches{}, err
	}
	return p, domain.EffectiveImageSwitches(settings, p), nil
}

func errSuperAdminReadOnly() error {
	return errs.New(errs.CodePermissionDenied, "super admins have read-only access to custom images in tenant view").
		WithDetails(map[string]any{"reason": "super_admin_read_only"})
}

func superAdminViewer(p authz.Principal) bool {
	return p.SuperAdmin && p.TenantRole != authz.TenantAdmin
}

func checkImageWritable(ctx context.Context, q *sqlc.Queries, p authz.Principal) error {
	if !superAdminViewer(p) {
		return nil
	}
	settings, err := imageBuildSettings(ctx, q)
	if err != nil {
		return err
	}
	if settings.SuperAdminTenantImageAccess == domain.SuperAdminImageAccessReadOnly {
		return errSuperAdminReadOnly()
	}
	return nil
}

func (s *CustomImageService) withWrite(ctx context.Context, fn func(q *sqlc.Queries, a imageAccess) error) error {
	return s.withAccess(ctx, func(q *sqlc.Queries, a imageAccess) error {
		if err := checkImageWritable(ctx, q, a.p); err != nil {
			return err
		}
		return fn(q, a)
	})
}

func imagePolicyAuditParams(p domain.ImagePolicy) map[string]any {
	return map[string]any{
		"require_project_approval": p.RequireProjectApproval, "scan_block_severity": p.ScanBlockSeverity,
		"scan_block_unfixed": p.ScanBlockUnfixed, "allow_scan_waiver": p.AllowScanWaiver,
		"build_before_approval": p.BuildBeforeApproval, "secret_scan_scope": p.SecretScanScope,
		"verification_mode": p.VerificationMode, "require_tenant_image_verification": p.RequireTenantImageVerification,
		"blocked_runtime_action": p.BlockedRuntimeAction, "blocked_runtime_grace_hours": p.BlockedRuntimeGraceHours,
		"upgrade_when_image_not_ready": p.UpgradeWhenImageNotReady, "revision_rollout": p.RevisionRollout,
	}
}

func (s *RuntimeRolloutService) sweepWhenIdleImages(ctx context.Context, now time.Time) error {
	after := ""
	for {
		var rows []sqlc.AgentInstance
		params := sqlc.ListWhenIdleImageInstancesParams{AfterID: after, MaxRows: runtimeRolloutBatch}
		err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
			r, err := q.ListWhenIdleImageInstances(ctx, params)
			if err != nil {
				return err
			}
			rows = r
			return nil
		})
		if err != nil {
			return fmt.Errorf("list when-idle image instances: %w", err)
		}
		if len(rows) == 1 {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.restartForImage(ctx, rows[0], now); err != nil {
				return fmt.Errorf("restart instance %s for its image: %w", rows[0].ID, err)
			}
		} else if len(rows) > 1 {
			eg, gctx := errgroup.WithContext(ctx)
			eg.SetLimit(runtimeRolloutSweeperConcurrency)
			for _, inst := range rows {
				candidate := inst
				eg.Go(func() error {
					if err := gctx.Err(); err != nil {
						return err
					}
					if err := s.restartForImage(gctx, candidate, now); err != nil {
						return fmt.Errorf("restart instance %s for its image: %w", candidate.ID, err)
					}
					return nil
				})
			}
			if err := eg.Wait(); err != nil {
				return err
			}
		}
		if len(rows) < runtimeRolloutBatch {
			return nil
		}
		after = rows[len(rows)-1].ID
	}
}

func (s *RuntimeRolloutService) restartForImage(ctx context.Context, candidate sqlc.AgentInstance, now time.Time) error {
	permit, perr := s.prepareIdleRestart(ctx, candidate, now)
	if perr != nil {
		return perr
	}
	var attemptedOpID string
	txErr := s.store.WithScopeTx(ctx, store.Scope{TenantID: candidate.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		attemptedOpID = ""
		inst, err := q.LockInstance(ctx, sqlc.LockInstanceParams{TenantID: candidate.TenantID, ID: candidate.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		pending, err := domain.ParsePendingImage(inst.PendingImage)
		if err != nil || pending == nil || !pending.WhenIdle || inst.State != string(domain.StateRunning) {
			return err
		}
		ready, err := pendingChangeApplies(ctx, q, inst)
		if err != nil || !ready {
			return err
		}
		inUse := permit.inUse || !lifecycle.SameRuntimeRun(candidate, inst, permit.runOpID)
		op, err := s.restartIdle(ctx, q, tx, inst, inUse, now)
		if err != nil || op == nil {
			return err
		}
		if err := claimIdleRestartHolder(ctx, q, inst.TenantID, permit.holder, op.ID); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "system", Action: "applyCustomImageWhenIdle",
			ResourceType: "instance", ResourceID: inst.ID,
			Params: map[string]any{"operation_id": op.ID, "custom_image_id": inst.CustomImageID.String},
		}); err != nil {
			return err
		}
		attemptedOpID = op.ID
		return nil
	})
	if errors.Is(txErr, errIdleDrainHolderLost) {
		return nil
	}
	if rerr := s.releaseUnusedIdleRestart(ctx, candidate, permit, attemptedOpID, txErr); rerr != nil && txErr == nil {
		return rerr
	}
	return txErr
}

type NodeSettingsSyncer struct {
	store  Store
	nodes  NodeSender
	logger *slog.Logger
}

func NewNodeSettingsSyncer(s Store, nodes NodeSender, logger *slog.Logger) *NodeSettingsSyncer {
	return &NodeSettingsSyncer{store: s, nodes: nodes, logger: logger}
}

func nodeSettingsMessage(s domain.ImageBuildSettings) (*tunnelv1.NodeSettings, string, error) {
	gc := s.NodeImageGC
	msg := &tunnelv1.NodeSettings{ImageGc: &tunnelv1.NodeImageGC{
		MinIdleSeconds: int64(gc.MinIdle().Seconds()), MaxIdleSeconds: int64(gc.MaxIdle().Seconds()),
		MaxCacheBytes: gc.MaxCacheBytes(), RootfsUnreferencedSeconds: int64(gc.RootfsTTL().Seconds()),
	}}
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(msg)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(b)
	msg.Version = hex.EncodeToString(sum[:16])
	return msg, msg.Version, nil
}

const nodeSettingsSyncConcurrency = 16

func (n *NodeSettingsSyncer) SyncNodeSettings(ctx context.Context, now time.Time) error {
	var (
		rows     []sqlc.ListNodeSettingsNodesRow
		settings domain.ImageBuildSettings
	)
	cutoff := ts(now.Add(-2 * time.Minute))
	if err := withScopeReadBatch(ctx, n.store, store.Scope{Platform: true, ReadOnly: true},
		func(q *sqlc.Queries) error {
			got, err := imageBuildSettings(ctx, q)
			if err != nil {
				return err
			}
			settings = got
			return nil
		},
		func(q *sqlc.Queries) error {
			got, err := q.ListNodeSettingsNodes(ctx, cutoff)
			if err != nil {
				return err
			}
			rows = got
			return nil
		},
	); err != nil {
		return fmt.Errorf("list nodes for settings: %w", err)
	}
	msg, version, err := nodeSettingsMessage(settings)
	if err != nil {
		return err
	}
	pending := make([]sqlc.ListNodeSettingsNodesRow, 0, len(rows))
	for _, r := range rows {
		if r.NodeSettingsHash != version {
			pending = append(pending, r)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	ctrl := &tunnelv1.ControlMessage{Payload: &tunnelv1.ControlMessage_NodeSettings{NodeSettings: msg}}
	succeeded := make([]bool, len(pending))
	if len(pending) == 1 {
		if err := n.nodes.SendControl(ctx, pending[0].ID, ctrl); err != nil {
			n.logger.DebugContext(ctx, "node settings not delivered", "node_id", pending[0].ID, "error", err)
		} else {
			succeeded[0] = true
		}
	} else {
		var eg errgroup.Group
		eg.SetLimit(nodeSettingsSyncConcurrency)
		for i, r := range pending {
			idx, row := i, r
			eg.Go(func() error {
				if err := n.nodes.SendControl(ctx, row.ID, ctrl); err != nil {
					n.logger.DebugContext(ctx, "node settings not delivered", "node_id", row.ID, "error", err)
					return nil
				}
				succeeded[idx] = true
				return nil
			})
		}
		_ = eg.Wait()
	}
	var (
		tenantIDs []string
		nodeIDs   []string
	)
	for i, ok := range succeeded {
		if !ok {
			continue
		}
		tenantIDs = append(tenantIDs, pending[i].TenantID)
		nodeIDs = append(nodeIDs, pending[i].ID)
	}
	if len(nodeIDs) == 0 {
		return nil
	}
	if err := n.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		return q.BatchSetNodeSettingsHash(ctx, sqlc.BatchSetNodeSettingsHashParams{
			NodeSettingsHash: version,
			TenantIds:        tenantIDs,
			Ids:              nodeIDs,
		})
	}); err != nil {
		return fmt.Errorf("record node settings batch (%d nodes): %w", len(nodeIDs), err)
	}
	return nil
}

func checkBuildBeforeApproval(ctx context.Context, q *sqlc.Queries, tenantID string, rev sqlc.CustomImageRevision) error {
	if rev.ApprovalStatus != domain.ApprovalPending {
		return nil
	}
	policy, _, err := tenantImageSwitches(ctx, q, tenantID)
	if err != nil {
		return err
	}
	if domain.RevisionBuildBlockedByApproval(rev.ApprovalStatus, policy.BuildBeforeApproval) {
		return errs.New(errs.CodeImageApprovalRequired, "the revision must be approved by a tenant admin before it can be built").
			WithDetails(map[string]any{"revision": rev.Revision, "approval_status": rev.ApprovalStatus, "reason": "build_before_approval_disabled"})
	}
	return nil
}

func tenantSecretScanScope(ctx context.Context, q *sqlc.Queries, tenantID string) (string, error) {
	policy, _, err := tenantImageSwitches(ctx, q, tenantID)
	if err != nil {
		return "", err
	}
	return policy.SecretScanScope, nil
}

func (s *TargetService) RecordImageBuildService(ctx context.Context, buildOn bool) (int, error) {
	var (
		mails    []pendingMail
		notified int
	)
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		changed, err := q.SetImageBuildServiceOn(ctx, buildOn)
		if err != nil || changed == 0 || !buildOn {
			return err
		}
		settings, err := imageBuildSettings(ctx, q)
		if err != nil || !settings.NotifyExistingK8sWarnings {
			return err
		}
		rows, err := q.ListK8sAPITargets(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if !row.Healthy || len(row.CheckResult) == 0 {
				continue
			}
			var res k8s.CheckResult
			if err := json.Unmarshal(row.CheckResult, &res); err != nil {
				return fmt.Errorf("decode check result of %s: %w", row.ID, err)
			}
			for _, w := range res.Warnings {
				if w.Code != k8s.WarningCustomImagePullSecret {
					continue
				}
				m, err := s.notifyK8sCredential(ctx, q, row, "k8s_custom_image_permission_missing", truncate(w.Message, 300))
				if err != nil {
					return err
				}
				mails = append(mails, m...)
				notified++
				if err := s.audit.Record(ctx, q, audit.Entry{
					TenantID: row.TenantID, ActorType: audit.ActorSystem, ActorID: "k8s-api", Action: "notifyExistingK8sCredentialWarning",
					ResourceType: "target", ResourceID: row.ID, Params: map[string]any{"warning": w.Code, "reason": "image_build_enabled"},
				}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("record image build service state: %w", err)
	}
	for _, m := range mails {
		if err := s.notifier.SendTemplate(ctx, m.to, m.locale, m.key, m.data); err != nil && s.logger != nil {
			s.logger.DebugContext(ctx, "kubernetes credential mail not sent", "template", m.key, "error", err)
		}
	}
	return notified, nil
}
