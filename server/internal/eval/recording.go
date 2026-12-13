package eval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	FixtureSourceEvalTrial = "eval_trial"

	SecretScanPending = "pending"
	SecretScanClean   = "clean"
	SecretScanBlocked = "blocked"
)

var (
	ErrInteractiveSessionRecordingRejected = errors.New("recording interactive member sessions into replay fixtures is forbidden in MVP (eval_trial only)")
	ErrTenantFixtureForbiddenInRV          = errors.New("tenant-recorded fixtures must never be used in platform RuntimeVerification")
	ErrFixtureSecretScanBlocked            = errors.New("recorded fixture candidate blocked by secret scan; cannot approve")
)

// SecretScanFinding records ONLY rule name and turn index (NEVER the matched secret text).
type SecretScanFinding struct {
	Rule      string `json:"rule"`
	TurnIndex int    `json:"turn_index"`
	Field     string `json:"field"`
}

// RecordedFixtureTurn represents one deterministic turn inside a tenant-private replay fixture.
type RecordedFixtureTurn struct {
	Index        int    `json:"index"`
	RequestBody  string `json:"request_body"`
	ResponseBody string `json:"response_body"`
}

// RecordedFixturePayload is the canonical JSON structure hashed for digest pinning.
type RecordedFixturePayload struct {
	TenantID      string                `json:"tenant_id"`
	SuiteID       string                `json:"suite_id"`
	SourceTrialID string                `json:"source_trial_id"`
	Turns         []RecordedFixtureTurn `json:"turns"`
}

// RecordedFixture is the metadata view of one tenant-private recorded fixture row.
type RecordedFixture struct {
	ID                 string              `json:"id"`
	TenantID           string              `json:"tenant_id"`
	SuiteID            string              `json:"suite_id"`
	SourceTrialID      string              `json:"source_trial_id"`
	SourceKind         string              `json:"source_kind"`
	Name               string              `json:"name"`
	SecretScanStatus   string              `json:"secret_scan_status"`
	SecretScanFindings []SecretScanFinding `json:"secret_scan_findings"`
	ApprovedBy         string              `json:"approved_by,omitempty"`
	ApprovedAt         *time.Time          `json:"approved_at,omitempty"`
	FixtureDigest      string              `json:"fixture_digest,omitempty"`
	CreatedBy          string              `json:"created_by"`
	CreatedAt          time.Time           `json:"created_at"`
	UpdatedAt          time.Time           `json:"updated_at"`
}

// ScanSecretsForFixture inspects candidate fixture turns for any unredacted credentials/secret
// markers and returns metadata-only findings (never echoing the secret value).
func ScanSecretsForFixture(turns []RecordedFixtureTurn) []SecretScanFinding {
	var findings []SecretScanFinding
	checkField := func(idx int, field, text string) {
		for _, p := range evalSecretPatterns {
			if p.re.MatchString(text) {
				findings = append(findings, SecretScanFinding{
					Rule:      p.name,
					TurnIndex: idx,
					Field:     field,
				})
			}
		}
	}
	for _, t := range turns {
		checkField(t.Index, "request_body", t.RequestBody)
		checkField(t.Index, "response_body", t.ResponseBody)
	}
	return findings
}

func recordedFixturePurpose(tenantID, fixtureID string) string {
	return "eval_recorded_fixture:" + tenantID + ":" + fixtureID
}

type CreateRecordedFixtureInput struct {
	TenantID      string
	SuiteID       string
	SourceTrialID string
	SourceKind    string
	Name          string
	ActorID       string
	// OverrideTurns is optional for unit/pipeline verification; production reads decrypted trial payloads.
	OverrideTurns []RecordedFixtureTurn
}

// CreateRecordedFixtureCandidate creates a tenant-private candidate Replay fixture strictly from
// an Eval trial with active 3-level capture. Interactive member session recording is rejected (D-144 M4).
// The candidate undergoes mandatory secret scanning before receiving a pinned SHA-256 digest and
// remains unapproved until a human admin calls ApproveRecordedFixture.
func (s *Service) CreateRecordedFixtureCandidate(ctx context.Context, in CreateRecordedFixtureInput) (RecordedFixture, error) {
	sourceKind := strings.TrimSpace(in.SourceKind)
	if sourceKind == "" {
		sourceKind = FixtureSourceEvalTrial
	}
	if sourceKind != FixtureSourceEvalTrial {
		return RecordedFixture{}, errs.Wrap(errs.CodeInvalidArgument, ErrInteractiveSessionRecordingRejected.Error(), ErrInteractiveSessionRecordingRejected)
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return RecordedFixture{}, errs.New(errs.CodeInvalidArgument, "fixture name is required")
	}
	if s.box == nil || !s.box.Configured() {
		return RecordedFixture{}, errs.New(errs.CodeUnavailable, "encryption box is required for tenant-private recorded fixtures")
	}

	var out RecordedFixture
	scope := store.Scope{TenantID: in.TenantID, UserID: in.ActorID}
	err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		trial, err := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: in.TenantID, ID: in.SourceTrialID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.New(errs.CodeNotFound, "source eval trial not found")
			}
			return err
		}
		if trial.SuiteID != in.SuiteID {
			return errs.New(errs.CodeInvalidArgument, "source trial does not belong to suite")
		}
		suite, err := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: in.TenantID, ID: in.SuiteID})
		if err != nil {
			return err
		}
		plat, sec, err := loadGateSettings(ctx, q, in.TenantID)
		if err != nil {
			return err
		}
		if !domain.EffectiveEvalBodyCapture(plat, sec.ModelGatewayD129Switches, suite.CaptureEnabled) {
			return errs.New(errs.CodeInvalidState, "cannot create recorded fixture while 3-level eval body capture is disabled")
		}

		turns := in.OverrideTurns
		if len(turns) == 0 {
			rows, err := q.ListEvalTrialPayloadsByTrial(ctx, sqlc.ListEvalTrialPayloadsByTrialParams{
				TenantID: in.TenantID,
				TrialID:  in.SourceTrialID,
			})
			if err != nil {
				return err
			}
			if len(rows) == 0 {
				return errs.New(errs.CodeInvalidState, "source eval trial has no captured payloads")
			}
			turns = make([]RecordedFixtureTurn, 0, len(rows))
			for idx, r := range rows {
				var reqStr, respStr string
				if len(r.EncryptedRequestBody) > 0 {
					b, err := s.box.Open(r.EncryptedRequestBody, evalPayloadPurpose(in.TenantID, in.SourceTrialID, r.RequestID, "req"))
					if err != nil {
						return err
					}
					reqStr = string(b)
				}
				if len(r.EncryptedResponseBody) > 0 {
					b, err := s.box.Open(r.EncryptedResponseBody, evalPayloadPurpose(in.TenantID, in.SourceTrialID, r.RequestID, "resp"))
					if err != nil {
						return err
					}
					respStr = string(b)
				}
				turns = append(turns, RecordedFixtureTurn{Index: idx, RequestBody: reqStr, ResponseBody: respStr})
			}
		}

		findings := ScanSecretsForFixture(turns)
		fixtureID := ids.New(ids.EvalRecordedFixture)
		scanStatus := SecretScanClean
		var (
			digest     string
			encPayload = []byte{}
		)
		if len(findings) > 0 {
			scanStatus = SecretScanBlocked
		} else {
			payload := RecordedFixturePayload{
				TenantID:      in.TenantID,
				SuiteID:       in.SuiteID,
				SourceTrialID: in.SourceTrialID,
				Turns:         turns,
			}
			raw, err := json.Marshal(payload)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(raw)
			digest = "sha256:" + hex.EncodeToString(sum[:])
			encPayload, err = s.box.Seal(raw, recordedFixturePurpose(in.TenantID, fixtureID))
			if err != nil {
				return err
			}
		}
		findingsJSON, _ := json.Marshal(findings)
		if len(findings) == 0 {
			findingsJSON = []byte("[]")
		}
		row, err := q.CreateEvalRecordedFixture(ctx, sqlc.CreateEvalRecordedFixtureParams{
			ID:                 fixtureID,
			TenantID:           in.TenantID,
			SuiteID:            in.SuiteID,
			SourceTrialID:      in.SourceTrialID,
			SourceKind:         FixtureSourceEvalTrial,
			Name:               name,
			SecretScanStatus:   scanStatus,
			SecretScanFindings: findingsJSON,
			FixtureDigest:      digest,
			EncryptedFixture:   encPayload,
			CreatedBy:          in.ActorID,
		})
		if err != nil {
			return err
		}
		out = mapRecordedFixtureRow(row)
		return s.recordAudit(ctx, q, in.TenantID, in.ActorID, "createEvalRecordedFixture", "eval_recorded_fixture", out.ID, map[string]any{
			"suite_id":           out.SuiteID,
			"source_trial_id":    out.SourceTrialID,
			"secret_scan_status": out.SecretScanStatus,
			"finding_count":      len(findings),
			"fixture_digest":     out.FixtureDigest,
		})
	})
	if err != nil {
		return RecordedFixture{}, fmt.Errorf("create eval recorded fixture: %w", err)
	}
	return out, nil
}

// ApproveRecordedFixture performs the mandatory human approval gate after secret scan passes (D-144 M4).
func (s *Service) ApproveRecordedFixture(ctx context.Context, tenantID, fixtureID, actorID string) (RecordedFixture, error) {
	if strings.TrimSpace(actorID) == "" {
		return RecordedFixture{}, errs.New(errs.CodeInvalidArgument, "human actor_id is required to approve a recorded fixture")
	}
	var out RecordedFixture
	scope := store.Scope{TenantID: tenantID, UserID: actorID}
	err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := q.GetEvalRecordedFixture(ctx, sqlc.GetEvalRecordedFixtureParams{TenantID: tenantID, ID: fixtureID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.New(errs.CodeNotFound, "recorded fixture not found")
			}
			return err
		}
		if cur.SecretScanStatus != SecretScanClean {
			return errs.Wrap(errs.CodeInvalidState, ErrFixtureSecretScanBlocked.Error(), ErrFixtureSecretScanBlocked)
		}
		updated, err := q.ApproveEvalRecordedFixture(ctx, sqlc.ApproveEvalRecordedFixtureParams{
			TenantID:   tenantID,
			ID:         fixtureID,
			ApprovedBy: actorID,
		})
		if err != nil {
			return err
		}
		out = mapRecordedFixtureRow(updated)
		return s.recordAudit(ctx, q, tenantID, actorID, "approveEvalRecordedFixture", "eval_recorded_fixture", out.ID, map[string]any{
			"fixture_digest": out.FixtureDigest,
		})
	})
	if err != nil {
		return RecordedFixture{}, fmt.Errorf("approve eval recorded fixture %s: %w", fixtureID, err)
	}
	return out, nil
}

// LoadApprovedTenantFixture decrypts and verifies the pinned digest of an approved tenant-private
// fixture. Platform RuntimeVerification is structurally forbidden from loading tenant fixtures (D-144).
func (s *Service) LoadApprovedTenantFixture(ctx context.Context, tenantID, fixtureID, runKind string) (RecordedFixturePayload, string, error) {
	if runKind == RunKindRuntimeVerification {
		return RecordedFixturePayload{}, "", errs.Wrap(errs.CodePermissionDenied, ErrTenantFixtureForbiddenInRV.Error(), ErrTenantFixtureForbiddenInRV)
	}
	if s.box == nil || !s.box.Configured() {
		return RecordedFixturePayload{}, "", errs.New(errs.CodeUnavailable, "encryption box is required")
	}
	var (
		payload RecordedFixturePayload
		digest  string
	)
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		row, err := q.GetEvalRecordedFixture(ctx, sqlc.GetEvalRecordedFixtureParams{TenantID: tenantID, ID: fixtureID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.New(errs.CodeNotFound, "recorded fixture not found")
			}
			return err
		}
		if row.SecretScanStatus != SecretScanClean || !row.ApprovedAt.Valid || row.FixtureDigest == "" {
			return errs.New(errs.CodeInvalidState, "recorded fixture is not secret-scanned and human-approved")
		}
		plain, err := s.box.Open(row.EncryptedFixture, recordedFixturePurpose(tenantID, fixtureID))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(plain)
		gotDigest := "sha256:" + hex.EncodeToString(sum[:])
		if gotDigest != row.FixtureDigest {
			return errs.New(errs.CodeInvalidState, "recorded fixture digest verification failed")
		}
		if err := json.Unmarshal(plain, &payload); err != nil {
			return err
		}
		digest = row.FixtureDigest
		return nil
	})
	if err != nil {
		return RecordedFixturePayload{}, "", fmt.Errorf("load approved tenant fixture %s: %w", fixtureID, err)
	}
	return payload, digest, nil
}

func mapRecordedFixtureRow(r sqlc.EvalRecordedFixture) RecordedFixture {
	out := RecordedFixture{
		ID:                 r.ID,
		TenantID:           r.TenantID,
		SuiteID:            r.SuiteID,
		SourceTrialID:      r.SourceTrialID,
		SourceKind:         r.SourceKind,
		Name:               r.Name,
		SecretScanStatus:   r.SecretScanStatus,
		SecretScanFindings: []SecretScanFinding{},
		ApprovedBy:         r.ApprovedBy,
		FixtureDigest:      r.FixtureDigest,
		CreatedBy:          r.CreatedBy,
		CreatedAt:          r.CreatedAt.Time.UTC(),
		UpdatedAt:          r.UpdatedAt.Time.UTC(),
	}
	if r.ApprovedAt.Valid {
		t := r.ApprovedAt.Time.UTC()
		out.ApprovedAt = &t
	}
	if len(r.SecretScanFindings) > 0 {
		_ = json.Unmarshal(r.SecretScanFindings, &out.SecretScanFindings)
	}
	return out
}
