package service

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const (
	InstanceTunnelTokenTTL    = 30 * time.Minute
	defaultOperationWakeDelay = 40 * time.Millisecond
)

var tunnelClosedStates = []string{string(domain.StateDeletePending), string(domain.StateDeleting), string(domain.StatePurged)}

const (
	EnvTunnelEnroll        = sandbox.EnrollEnv
	EnvTunnelHub           = sandbox.HubEnv
	EnvTunnelServerName    = "OPENGENT_TUNNEL_SERVER_NAME"
	EnvTunnelCAFingerprint = "OPENGENT_TUNNEL_CA_FINGERPRINT"
	EnvTunnelToken         = "OPENGENT_TUNNEL_TOKEN" //nolint:gosec // 环境变量名，不是凭据
	EnvCredentialEndpoint  = sandbox.CredentialEnv
	EnvInstanceTunnel      = "OPENGENT_INSTANCE_TUNNEL"
	EnvEgressMode          = "OPENGENT_EGRESS_MODE"
)

var errInstanceTunnelClosed = errors.New("instance tunnel is closed")

type InstanceTunnelService struct {
	store              Store
	audit              *audit.Recorder
	clock              clock.Clock
	install            InstallInfo
	logger             *slog.Logger
	egressSync         func(ctx context.Context) error
	operationWake      func(ctx context.Context, operationID string)
	operationWakeDelay time.Duration
}

func (s *InstanceTunnelService) SetEgressSync(f func(ctx context.Context) error) { s.egressSync = f }

func (s *InstanceTunnelService) SetOperationWake(f func(ctx context.Context, operationID string)) {
	s.operationWake = f
}

func (s *InstanceTunnelService) RecordEgressBlocks(ctx context.Context, msg *tunnelv1.AgentMessage) error {
	instBatch, _ := prepareEgressBlockBatches(msg.GetEgressBlocks(), false)
	if len(instBatch.ids) == 0 {
		return nil
	}
	err := s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		_, err := q.InsertTunnelEgressBlocksBatch(ctx, sqlc.InsertTunnelEgressBlocksBatchParams{
			Ids: instBatch.ids, TenantIds: instBatch.tenantIDs, InstanceIds: instBatch.targetIDs,
			Hosts: instBatch.hosts, Addrs: instBatch.addrs, Ports: instBatch.ports, Reasons: instBatch.reasons,
			Counts: instBatch.counts, FirstSeenAts: instBatch.firstSeenAts, LastSeenAts: instBatch.lastSeenAts,
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("store egress block: %w", err)
	}
	return nil
}

func NewInstanceTunnelService(st Store, clk clock.Clock, install InstallInfo, logger *slog.Logger) *InstanceTunnelService {
	return &InstanceTunnelService{store: st, audit: audit.NewRecorder(clk), clock: clk, install: install, logger: logger}
}

func (s *InstanceTunnelService) WithAudit(rec *audit.Recorder) *InstanceTunnelService {
	if rec != nil {
		s.audit = rec
	}
	return s
}

var (
	_ tunnel.InstanceRedeemer                = (*InstanceTunnelService)(nil)
	_ tunnel.PlacementRedeemer               = (*InstanceTunnelService)(nil)
	_ tunnel.InstanceHandler                 = (*InstanceTunnelService)(nil)
	_ tunnel.InstanceReadyHandler            = (*InstanceTunnelService)(nil)
	_ tunnel.InstanceSessionValidator        = (*InstanceTunnelService)(nil)
	_ tunnel.InstanceBindingSessionValidator = (*InstanceTunnelService)(nil)
)

func (s *InstanceTunnelService) BootstrapEnv(ctx context.Context, inst sqlc.AgentInstance, tunneled bool) (map[string]string, error) {
	i := s.install
	if i.EnrollAddr == "" || i.ServerName == "" || i.CAFingerprint == "" {
		return nil, fmt.Errorf("%w: set tunnel.enroll_public_addr, tunnel.server_name and the platform CA", lifecycle.ErrIdentityUnconfigured)
	}
	raw, hash, err := auth.NewOpaqueToken(tunnel.InstanceTokenPrefix)
	if err != nil {
		return nil, err
	}
	var addrs PlatformAddrs
	egressMode := ""
	err = s.store.WithScope(ctx, store.Scope{TenantID: inst.TenantID}, func(q *sqlc.Queries) error {
		ps, err := q.LockPlatformSettingsForShare(ctx)
		if err != nil {
			return err
		}
		entry, err := instancePlatformEntry(ctx, q, inst)
		if err != nil {
			return err
		}
		if tunneled && inst.TargetID.Valid {
			mode, err := q.GetSandboxTargetEgressMode(ctx, sqlc.GetSandboxTargetEgressModeParams{TenantID: inst.TenantID, TargetID: inst.TargetID.String})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("load egress mode of target %s: %w", inst.TargetID.String, err)
			}
			egressMode = mode
		}
		if addrs, err = i.PlatformEntry(entry); err != nil {
			return fmt.Errorf("%w: instance %s uses the public relay but tunnel.relay_entry is not set", lifecycle.ErrIdentityUnconfigured, inst.ID)
		}
		if tunneled && addrs.Hub == "" {
			return errors.New("instance tunnels need tunnel.hub_public_addr")
		}
		if domain.MultiCloudRollout(ps.MultiCloudV1Rollout) == domain.MultiCloudRolloutDisabled {
			_, err = q.CreateInstanceTunnelToken(ctx, sqlc.CreateInstanceTunnelTokenParams{
				ID: ids.New(ids.InstanceTunnelToken), TenantID: inst.TenantID, InstanceID: inst.ID, TokenHash: hash,
				ExpiresAt: ts(s.clock.Now().Add(InstanceTunnelTokenTTL)),
			})
		} else {
			if !inst.TargetID.Valid || inst.TargetID.String == "" {
				return fmt.Errorf("instance %s has no target_id for v1 bound tunnel token", inst.ID)
			}
			var plmID pgtype.Text
			activePlm, perr := q.GetActiveSandboxPlacementForInstance(ctx, inst.ID)
			if perr != nil && !errors.Is(perr, pgx.ErrNoRows) {
				return fmt.Errorf("load active placement for %s: %w", inst.ID, perr)
			}
			if perr == nil && activePlm.ID != "" {
				plmID = pgtype.Text{String: activePlm.ID, Valid: true}
			}
			_, err = q.CreateBoundInstanceTunnelToken(ctx, sqlc.CreateBoundInstanceTunnelTokenParams{
				ID:             ids.New(ids.InstanceTunnelToken),
				TenantID:       inst.TenantID,
				InstanceID:     inst.ID,
				TokenHash:      hash,
				ExpiresAt:      ts(s.clock.Now().Add(InstanceTunnelTokenTTL)),
				TokenRole:      "instance_active",
				TargetID:       inst.TargetID,
				DataGeneration: pgtype.Int4{Int32: inst.DataGeneration, Valid: true},
				PlacementID:    plmID,
			})
		}
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, q, audit.Entry{
			TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "instance-tunnel",
			Action: "issueInstanceTunnelToken", ResourceType: "instance", ResourceID: inst.ID,
		})
	})
	if err != nil {
		return nil, fmt.Errorf("issue instance tunnel token for %s: %w", inst.ID, err)
	}
	env := map[string]string{
		EnvTunnelEnroll: addrs.Enroll, EnvTunnelServerName: i.ServerName, EnvTunnelCAFingerprint: i.CAFingerprint, EnvTunnelToken: raw,
	}
	if tunneled {
		env[EnvTunnelHub], env[EnvInstanceTunnel] = addrs.Hub, "1"
		if egressMode == domain.SandboxEgressModePlatform {
			env[EnvEgressMode] = domain.SandboxEgressModePlatform
		}
	}
	if addrs.Credential != "" {
		env[EnvCredentialEndpoint] = addrs.Credential
	}
	return env, nil
}

func instancePlatformEntry(ctx context.Context, q *sqlc.Queries, inst sqlc.AgentInstance) (string, error) {
	if !inst.TargetID.Valid {
		return domain.PlatformEntryDirect, nil
	}
	current, err := q.GetSandboxTargetPlatformEntry(ctx, sqlc.GetSandboxTargetPlatformEntryParams{TenantID: inst.TenantID, TargetID: inst.TargetID.String})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PlatformEntryDirect, nil
	}
	if err != nil {
		return "", fmt.Errorf("load platform entry of target %s: %w", inst.TargetID.String, err)
	}
	entry, err := q.ClaimInstancePlatformEntry(ctx, sqlc.ClaimInstancePlatformEntryParams{TenantID: inst.TenantID, ID: inst.ID, PlatformEntry: current})
	if err != nil {
		return "", fmt.Errorf("record platform entry of %s: %w", inst.ID, err)
	}
	return entry, nil
}

func (s *InstanceTunnelService) RedeemInstance(ctx context.Context, token string, sign func(string) (*x509.Certificate, error)) (string, string, *x509.Certificate, error) {
	return s.RedeemPlacement(ctx, token, func(instanceID, _ string, _ bool) (*x509.Certificate, error) {
		return sign(instanceID)
	})
}

func (s *InstanceTunnelService) RedeemPlacement(ctx context.Context, token string, signWithBinding func(instanceID, bindingClaim string, isCandidate bool) (*x509.Certificate, error)) (string, string, *x509.Certificate, error) {
	if !strings.HasPrefix(token, tunnel.InstanceTokenPrefix) || len(token) > 256 {
		return "", "", nil, tunnel.ErrInvalidToken
	}
	var (
		tenantID, instanceID, targetID string
		cert                           *x509.Certificate
	)
	err := withDeadlockRetry(ctx, func() error {
		return s.store.WithScopeTx(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries, tx pgx.Tx) error {
			ps, err := q.LockPlatformSettingsForShare(ctx)
			if err != nil {
				return err
			}
			tokenHash := auth.HashToken(token)
			meta, err := q.LookupInstanceTunnelTokenMetaByHash(ctx, tokenHash)
			if errors.Is(err, pgx.ErrNoRows) {
				return tunnel.ErrInvalidToken
			}
			if err != nil {
				return err
			}
			inst, err := q.LockInstanceTunnelIdentity(ctx, meta.InstanceID)
			if errors.Is(err, pgx.ErrNoRows) {
				return tunnel.ErrInvalidToken
			}
			if err != nil {
				return err
			}
			if inst.TenantID != meta.TenantID || slices.Contains(tunnelClosedStates, inst.State) {
				return tunnel.ErrInvalidToken
			}

			var (
				lockedOp      sqlc.Operation
				hasLockedOp   bool
				lockedIntents []sqlc.SandboxCreationIntent
				lockedCandPlm sqlc.SandboxInstancePlacement
				hasCandPlm    bool
			)
			switch meta.TokenRole {
			case "instance_create_hop":
				if meta.IntentID.Valid && meta.IntentID.String != "" {
					if opID, oerr := q.GetSandboxCreationIntentOperationID(ctx, sqlc.GetSandboxCreationIntentOperationIDParams{
						TenantID: inst.TenantID,
						ID:       meta.IntentID.String,
					}); oerr == nil && opID != "" {
						op, lerr := q.LockOperation(ctx, sqlc.LockOperationParams{TenantID: inst.TenantID, ID: opID})
						if lerr != nil && !errors.Is(lerr, pgx.ErrNoRows) {
							return lerr
						}
						if lerr == nil {
							lockedOp = op
							hasLockedOp = true
						}
					} else if oerr != nil && !errors.Is(oerr, pgx.ErrNoRows) {
						return oerr
					}
					intents, ierr := q.LockSandboxCreationIntentsForInstance(ctx, sqlc.LockSandboxCreationIntentsForInstanceParams{
						TenantID:   inst.TenantID,
						InstanceID: inst.ID,
					})
					if ierr != nil {
						return ierr
					}
					lockedIntents = intents
				}
			case "placement_candidate":
				if meta.PlacementID.Valid && meta.PlacementID.String != "" {
					plm, perr := q.LockSandboxPlacementByID(ctx, sqlc.LockSandboxPlacementByIDParams{
						TenantID: inst.TenantID,
						ID:       meta.PlacementID.String,
					})
					if perr != nil && !errors.Is(perr, pgx.ErrNoRows) {
						return perr
					}
					if perr == nil {
						lockedCandPlm = plm
						hasCandPlm = true
					}
				}
			}

			openTokens, lerr := q.LockInstanceUnconsumedTunnelTokensForUpdate(ctx, sqlc.LockInstanceUnconsumedTunnelTokensForUpdateParams{
				TenantID:   inst.TenantID,
				InstanceID: inst.ID,
			})
			if lerr != nil {
				return lerr
			}
			var t sqlc.InstanceTunnelToken
			foundToken := false
			for idx := range openTokens {
				if openTokens[idx].ID == meta.ID && openTokens[idx].TokenHash == tokenHash {
					t = openTokens[idx]
					foundToken = true
					break
				}
			}
			if !foundToken {
				return tunnel.ErrInvalidToken
			}
			now := s.clock.Now()
			if t.UsedAt.Valid || t.RevokedAt.Valid || !t.ExpiresAt.Time.After(now) || t.TenantID != inst.TenantID {
				return tunnel.ErrInvalidToken
			}
			if t.TokenRole != meta.TokenRole || t.IntentID != meta.IntentID || t.PlacementID != meta.PlacementID {
				return tunnel.ErrInvalidToken
			}

			var bindingClaim string
			effectiveTargetID := inst.TargetID.String
			switch t.TokenRole {
			case "placement_candidate":
				if !hasCandPlm || !t.PlacementID.Valid || t.PlacementID.String == "" ||
					!t.TargetID.Valid || t.TargetID.String == "" ||
					!t.DataGeneration.Valid {
					return tunnel.ErrInvalidToken
				}
				plm := lockedCandPlm
				if plm.FinishedAt.Valid || plm.InstanceID != inst.ID || plm.Role != "migration_candidate" {
					return tunnel.ErrInvalidToken
				}
				if t.TargetID.String != plm.TargetID || t.DataGeneration.Int32 != plm.DataGeneration {
					return tunnel.ErrInvalidToken
				}
				claim, cerr := domain.FormatSandboxCertBindingClaim(plm.ID)
				if cerr != nil {
					return cerr
				}
				if cert, err = signWithBinding(inst.ID, claim, true); err != nil {
					return err
				}
				if _, uerr := tx.Exec(ctx, `
					UPDATE sandbox_instance_placements
					SET peer_placement_issued = true, candidate_identity_purged_at = NULL, updated_at = now()
					WHERE tenant_id = $1 AND id = $2 AND finished_at IS NULL`,
					inst.TenantID, plm.ID); uerr != nil {
					return uerr
				}
				if err := q.MarkInstanceTunnelTokenUsed(ctx, sqlc.MarkInstanceTunnelTokenUsedParams{ID: t.ID, UsedAt: ts(now)}); err != nil {
					return err
				}
				tenantID, instanceID, targetID = inst.TenantID, inst.ID, plm.TargetID
				return s.audit.Record(ctx, q, audit.Entry{
					TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: "instance-tunnel",
					Action: "redeemInstanceTunnelToken", ResourceType: "instance", ResourceID: instanceID,
					Params: map[string]any{"token_role": "placement_candidate", "placement_id": plm.ID},
				})

			case "instance_create_hop":
				if inst.CreationClosed {
					return tunnel.ErrInvalidToken
				}
				if !t.IntentID.Valid || t.IntentID.String == "" ||
					!t.TargetID.Valid || t.TargetID.String == "" ||
					!t.DataGeneration.Valid || !t.CreateAttemptSeq.Valid {
					return tunnel.ErrInvalidToken
				}
				var winner *sqlc.SandboxCreationIntent
				for idx := range lockedIntents {
					if lockedIntents[idx].ID == t.IntentID.String {
						winner = &lockedIntents[idx]
						break
					}
				}
				if winner == nil || winner.FinishedAt.Valid || (winner.State != "reserved" && winner.State != "dispatched") {
					return tunnel.ErrInvalidToken
				}
				if t.TargetID.String != winner.TargetID ||
					t.DataGeneration.Int32 != winner.DataGeneration ||
					t.CreateAttemptSeq.Int32 != winner.AttemptSeq {
					return tunnel.ErrInvalidToken
				}
				if !hasLockedOp || lockedOp.ID != winner.OperationID || lockedOp.Status != lifecycle.OpStatusRunning || lockedOp.CancelRequestedAt.Valid {
					return tunnel.ErrInvalidToken
				}
				if winner.ProviderHandle == "" {
					return tunnel.ErrHandlePersistPending
				}
				if _, perr := q.CreateSandboxInstancePlacement(ctx, sqlc.CreateSandboxInstancePlacementParams{
					ID:                     winner.ID,
					TenantID:               winner.TenantID,
					OriginalProjectID:      winner.OriginalProjectID,
					ProjectID:              winner.ProjectID,
					InstanceID:             winner.InstanceID,
					TargetID:               winner.TargetID,
					Role:                   "active",
					CleanupState:           "none",
					CreateOutcomeState:     "created_verified",
					DataClass:              winner.DataClass,
					DataGeneration:         winner.DataGeneration,
					ProviderHandle:         winner.ProviderHandle,
					ExpectedSshHostPubkey:  winner.ExpectedSshHostPubkey,
					DestinationFingerprint: winner.DestinationFingerprint,
					AccountScopeDigest:     winner.AccountScopeDigest,
					CredentialVersionID:    winner.CredentialVersionID,
					QuotaOwner:             winner.QuotaOwner,
					ReservedCompute:        winner.ReservedCompute,
					ReservedInstances:      winner.ReservedInstances,
					ReservedDiskBytes:      winner.ReservedDiskBytes,
					FenceSeq:               winner.FenceSeq,
				}); perr != nil {
					return perr
				}
				if _, perr := q.PromoteSandboxCreationIntentTerminal(ctx, sqlc.PromoteSandboxCreationIntentTerminalParams{
					TenantID: winner.TenantID,
					ID:       winner.ID,
				}); perr != nil {
					return perr
				}
				for _, sib := range lockedIntents {
					if sib.ID == winner.ID || sib.FinishedAt.Valid {
						continue
					}
					if _, aerr := q.AbandonSandboxCreationIntent(ctx, sqlc.AbandonSandboxCreationIntentParams{
						TenantID:         sib.TenantID,
						ID:               sib.ID,
						RetirementReason: "lost_creation_race",
					}); aerr != nil {
						return aerr
					}
				}
				if _, uerr := tx.Exec(ctx, `
					UPDATE agent_instances
					SET target_id = $3,
					    winning_create_attempt_seq = $4,
					    creation_closed = true,
					    data_generation = GREATEST(data_generation, $5),
					    updated_at = now()
					WHERE tenant_id = $1 AND id = $2`,
					inst.TenantID, inst.ID, winner.TargetID, winner.AttemptSeq, winner.DataGeneration); uerr != nil {
					return uerr
				}
				effectiveTargetID = winner.TargetID
				claim, cerr := domain.FormatSandboxCertBindingClaim(winner.ID)
				if cerr != nil {
					return cerr
				}
				bindingClaim = claim

			case "", "instance_active":
				if (t.IntentID.Valid && t.IntentID.String != "") || t.CreateAttemptSeq.Valid {
					return tunnel.ErrInvalidToken
				}
				activePlm, perr := q.GetActiveSandboxPlacementForInstance(ctx, inst.ID)
				if perr != nil && !errors.Is(perr, pgx.ErrNoRows) {
					return perr
				}
				hasActivePlm := perr == nil && activePlm.ID != ""
				hasTarget := t.TargetID.Valid && t.TargetID.String != ""
				hasGen := t.DataGeneration.Valid
				hasPlm := t.PlacementID.Valid && t.PlacementID.String != ""
				rollout := domain.MultiCloudRollout(ps.MultiCloudV1Rollout)
				legacyUnboundAllowed := (rollout == domain.MultiCloudRolloutDisabled || rollout == domain.MultiCloudRolloutUpgrading) &&
					inst.TunnelCertV1Serial == "" &&
					!hasTarget && !hasGen && !hasPlm && !hasActivePlm
				if !legacyUnboundAllowed {
					if !hasTarget || !inst.TargetID.Valid || inst.TargetID.String != t.TargetID.String {
						return tunnel.ErrInvalidToken
					}
					if !hasGen || inst.DataGeneration != t.DataGeneration.Int32 {
						return tunnel.ErrInvalidToken
					}
					if hasActivePlm {
						if !hasPlm || activePlm.ID != t.PlacementID.String ||
							activePlm.TargetID != inst.TargetID.String ||
							activePlm.DataGeneration != inst.DataGeneration {
							return tunnel.ErrInvalidToken
						}
						claim, cerr := domain.FormatSandboxCertBindingClaim(activePlm.ID)
						if cerr != nil {
							return cerr
						}
						bindingClaim = claim
					} else {
						if hasPlm {
							return tunnel.ErrInvalidToken
						}
						if !inst.NodeID.Valid || inst.NodeID.String == "" {
							return tunnel.ErrInvalidToken
						}
						claim, cerr := domain.FormatNodeCertBindingClaim(inst.TargetID.String, inst.NodeID.String, inst.DataGeneration)
						if cerr != nil {
							return cerr
						}
						bindingClaim = claim
					}
				}

			default:
				return tunnel.ErrInvalidToken
			}

			if cert, err = signWithBinding(inst.ID, bindingClaim, false); err != nil {
				return err
			}
			serialHex := cert.SerialNumber.Text(16)
			if bindingClaim != "" {
				if err := q.SetInstanceTunnelCertSerialV1(ctx, sqlc.SetInstanceTunnelCertSerialV1Params{
					TenantID: inst.TenantID, ID: inst.ID, TunnelCertSerial: serialHex,
				}); err != nil {
					return err
				}
			} else {
				if err := q.SetInstanceTunnelCertSerial(ctx, sqlc.SetInstanceTunnelCertSerialParams{
					TenantID: inst.TenantID, ID: inst.ID, TunnelCertSerial: serialHex,
				}); err != nil {
					return err
				}
			}
			if err := q.MarkInstanceTunnelTokenUsed(ctx, sqlc.MarkInstanceTunnelTokenUsedParams{ID: t.ID, UsedAt: ts(now)}); err != nil {
				return err
			}
			if (t.TokenRole == "" || t.TokenRole == "instance_active" || t.TokenRole == "instance_create_hop") && len(openTokens) > 1 {
				siblingIDs := make([]string, 0, len(openTokens)-1)
				for _, ot := range openTokens {
					if ot.ID != t.ID {
						siblingIDs = append(siblingIDs, ot.ID)
					}
				}
				if len(siblingIDs) > 0 {
					if _, rerr := q.RevokeInstanceTunnelTokensByIDs(ctx, sqlc.RevokeInstanceTunnelTokensByIDsParams{
						TenantID: inst.TenantID,
						Ids:      siblingIDs,
					}); rerr != nil {
						return rerr
					}
				}
			}
			if err := q.ClearInstanceTunnelRenewal(ctx, sqlc.ClearInstanceTunnelRenewalParams{TenantID: inst.TenantID, InstanceID: inst.ID}); err != nil {
				return err
			}
			tenantID, instanceID, targetID = inst.TenantID, inst.ID, effectiveTargetID
			return s.audit.Record(ctx, q, audit.Entry{
				TenantID: tenantID, ActorType: audit.ActorSystem, ActorID: "instance-tunnel",
				Action: "redeemInstanceTunnelToken", ResourceType: "instance", ResourceID: instanceID,
			})
		})
	})
	if err != nil {
		return "", "", nil, err
	}
	s.wakeActiveOperation(tenantID, instanceID, s.wakeDelay())
	return instanceID, targetID, cert, nil
}

func (s *InstanceTunnelService) wakeDelay() time.Duration {
	if s.operationWakeDelay > 0 {
		return s.operationWakeDelay
	}
	return defaultOperationWakeDelay
}

func (s *InstanceTunnelService) wakeActiveOperation(tenantID, instanceID string, delay time.Duration) {
	if s.operationWake == nil || tenantID == "" || instanceID == "" {
		return
	}
	wake := s.operationWake
	if delay < 0 {
		delay = 0
	}
	time.AfterFunc(delay, func() {
		wctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var opID string
		if qerr := s.store.WithScope(wctx, store.Scope{TenantID: tenantID, ReadOnly: true}, func(q *sqlc.Queries) error {
			ops, err := q.ListInstanceOperationsPage(wctx, sqlc.ListInstanceOperationsPageParams{
				TenantID: tenantID, InstanceID: instanceID, PageLimit: 1,
			})
			if err == nil && len(ops) > 0 && (ops[0].Status == lifecycle.OpStatusPending || ops[0].Status == lifecycle.OpStatusRunning) {
				opID = ops[0].ID
			}
			return nil
		}); qerr == nil && opID != "" {
			wake(wctx, opID)
		}
	})
}

func (s *InstanceTunnelService) InstanceConnected(ctx context.Context, instanceID, serial string) error {
	inst, err := s.identity(ctx, instanceID)
	if err != nil {
		return err
	}
	if inst.TunnelCertSerial == "" || inst.TunnelCertSerial != serial {
		return fmt.Errorf("%w: certificate of %s was replaced", errInstanceTunnelClosed, instanceID)
	}
	s.logger.InfoContext(ctx, "instance tunnel connected", "instance_id", instanceID, "tenant_id", inst.TenantID)
	s.wakeActiveOperation(inst.TenantID, instanceID, s.wakeDelay())
	return nil
}

func (s *InstanceTunnelService) InstanceReady(ctx context.Context, instanceID string) {
	if s.egressSync == nil || ctx.Err() != nil {
		return
	}
	if err := s.egressSync(ctx); err != nil {
		s.logger.WarnContext(ctx, "trigger egress policy sync", "instance_id", instanceID, "error", err)
	}
}

func (s *InstanceTunnelService) InstanceMessage(ctx context.Context, instanceID string, msg *tunnelv1.AgentMessage) error {
	if msg.GetHeartbeat() != nil {
		// external: tunnel agents emit Heartbeat every 15s; InstanceTunnelService
		// implements tunnel.InstanceSessionValidator, so Hub.watchInstance continuously
		// validates instance state, tunnel_cert_serial, and the Redis owner lease at
		// <= 2s cadence while synchronous fences guard non-heartbeat inbound/outbound
		// messages and streams.
		return nil
	}
	s.logger.DebugContext(ctx, "instance tunnel message", "instance_id", instanceID, "type", fmt.Sprintf("%T", msg.GetPayload()))
	return nil
}

func (s *InstanceTunnelService) InstanceDisconnected(ctx context.Context, instanceID string) {
	s.logger.InfoContext(ctx, "instance tunnel disconnected", "instance_id", instanceID)
}

func (s *InstanceTunnelService) ValidateInstanceTunnel(ctx context.Context, instanceID, serial string) error {
	return s.ValidateInstanceTunnelWithBinding(ctx, instanceID, serial, "")
}

func (s *InstanceTunnelService) ValidateInstanceTunnelWithBinding(ctx context.Context, instanceID, serial, bindingClaim string) error {
	if bindingClaim == "" {
		inst, err := s.identity(ctx, instanceID)
		if err != nil {
			return err
		}
		if serial == "" || inst.TunnelCertSerial != serial {
			return errInstanceTunnelClosed
		}
		if inst.TunnelCertV1Serial != "" && inst.TunnelCertV1Serial == serial {
			return errInstanceTunnelClosed
		}
		return nil
	}
	return s.store.WithScope(ctx, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		inst, err := q.GetInstanceTunnelIdentity(ctx, instanceID)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: %s does not exist", errInstanceTunnelClosed, instanceID)
		}
		if err != nil {
			return err
		}
		if slices.Contains(tunnelClosedStates, inst.State) {
			return fmt.Errorf("%w: %s is being deleted", errInstanceTunnelClosed, instanceID)
		}
		if serial == "" || inst.TunnelCertSerial != serial {
			return errInstanceTunnelClosed
		}
		return verifyTopologyBindingClaim(ctx, q, inst.ID, inst.TargetID, inst.NodeID, inst.DataGeneration, bindingClaim)
	})
}

func (s *InstanceTunnelService) ClaimInstanceTunnel(ctx context.Context, id, serial string, publish func() error) error {
	return s.ClaimInstanceTunnelWithBinding(ctx, id, serial, "", publish)
}

func (s *InstanceTunnelService) ClaimInstanceTunnelWithBinding(ctx context.Context, id, serial, bindingClaim string, publish func() error) error {
	return s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		inst, err := lockTunnelIdentity(ctx, q, id)
		if err != nil {
			return err
		}
		if serial == "" || inst.TunnelCertSerial != serial {
			return errInstanceTunnelClosed
		}
		if bindingClaim == "" {
			if inst.TunnelCertV1Serial != "" && inst.TunnelCertV1Serial == serial {
				return errInstanceTunnelClosed
			}
		} else {
			if err := verifyBindingMatchesCurrentTopology(ctx, q, inst, bindingClaim); err != nil {
				return err
			}
		}
		return publish()
	})
}

func (s *InstanceTunnelService) identity(ctx context.Context, instanceID string) (sqlc.GetInstanceTunnelIdentityRow, error) {
	var inst sqlc.GetInstanceTunnelIdentityRow
	err := withScopeReadBatch(ctx, s.store, store.Scope{Platform: true, ReadOnly: true}, func(q *sqlc.Queries) error {
		var err error
		inst, err = q.GetInstanceTunnelIdentity(ctx, instanceID)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return inst, fmt.Errorf("%w: %s does not exist", errInstanceTunnelClosed, instanceID)
	}
	if err != nil {
		return inst, err
	}
	if slices.Contains(tunnelClosedStates, inst.State) {
		return inst, fmt.Errorf("%w: %s is being deleted", errInstanceTunnelClosed, instanceID)
	}
	return inst, nil
}

const instanceTunnelValidateBatchSize = 256

var _ tunnel.BatchInstanceSessionValidator = (*InstanceTunnelService)(nil)

func instanceTunnelIdentityValid(row sqlc.ListInstanceTunnelIdentitiesByIDsRow, wantSerial, bindingClaim string) bool {
	if wantSerial == "" || row.TunnelCertSerial != wantSerial || slices.Contains(tunnelClosedStates, row.State) {
		return false
	}
	if bindingClaim == "" {
		return row.TunnelCertV1Serial == "" || row.TunnelCertV1Serial != wantSerial
	}
	hasActivePlm := row.ActivePlacementID.Valid && row.ActivePlacementID.String != ""
	switch {
	case strings.HasPrefix(bindingClaim, "plm:"):
		if !hasActivePlm || bindingClaim != "plm:"+row.ActivePlacementID.String {
			return false
		}
		return row.TargetID.Valid && row.ActivePlacementTargetID.Valid &&
			row.ActivePlacementTargetID.String == row.TargetID.String &&
			row.ActivePlacementDataGeneration.Valid &&
			row.ActivePlacementDataGeneration.Int32 == row.DataGeneration
	case strings.HasPrefix(bindingClaim, "node:"):
		if hasActivePlm {
			return false
		}
		if !row.TargetID.Valid || row.TargetID.String == "" || !row.NodeID.Valid || row.NodeID.String == "" {
			return false
		}
		want := "node:" + row.TargetID.String + ":" + row.NodeID.String + ":" + strconv.FormatInt(int64(row.DataGeneration), 10)
		return bindingClaim == want
	default:
		return false
	}
}

func (s *InstanceTunnelService) ValidateInstanceTunnels(ctx context.Context, checks []tunnel.InstanceTunnelCheck) (map[tunnel.InstanceTunnelCheck]bool, error) {
	result := make(map[tunnel.InstanceTunnelCheck]bool, len(checks))
	if len(checks) == 0 {
		return result, nil
	}

	uniqueIDs := make([]string, 0, len(checks))
	seenIDs := make(map[string]struct{}, len(checks))
	for _, c := range checks {
		if c.ID == "" {
			continue
		}
		if _, ok := seenIDs[c.ID]; !ok {
			seenIDs[c.ID] = struct{}{}
			uniqueIDs = append(uniqueIDs, c.ID)
		}
	}

	identities := make(map[string]sqlc.ListInstanceTunnelIdentitiesByIDsRow, len(uniqueIDs))
	scope := store.Scope{Platform: true, ReadOnly: true}
	for start := 0; start < len(uniqueIDs); start += instanceTunnelValidateBatchSize {
		end := min(start+instanceTunnelValidateBatchSize, len(uniqueIDs))
		chunkIDs := uniqueIDs[start:end]
		var rows []sqlc.ListInstanceTunnelIdentitiesByIDsRow
		err := withScopeReadBatch(ctx, s.store, scope, func(q *sqlc.Queries) error {
			var err error
			rows, err = q.ListInstanceTunnelIdentitiesByIDs(ctx, chunkIDs)
			return err
		})
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			identities[row.ID] = row
		}
	}

	for _, c := range checks {
		if c.ID == "" {
			result[c] = false
			continue
		}
		row, ok := identities[c.ID]
		result[c] = ok && instanceTunnelIdentityValid(row, c.Serial, c.BindingClaim)
	}
	return result, nil
}
