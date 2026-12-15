package eval

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/telemetry"
)

// CaptureEpochSnapshot pins all three D-142/D-144 body-capture epochs at request start so a late
// async write cannot resurrect payloads purged while the request was in flight.
type CaptureEpochSnapshot struct {
	PlatformBodyCaptureEpoch   int64
	TenantEvalBodyCaptureEpoch int64
	SuiteCaptureEpoch          int64
	MaxBytes                   int
	RetentionDays              int
}

type RecordEvalPayloadInput struct {
	TenantID       string
	SuiteID        string
	RunID          string
	TrialID        string
	RequestID      string
	CallerKind     string
	Snapshot       CaptureEpochSnapshot
	RequestBody    string
	ResponseBody   string
	JudgeRationale string
	JudgeScore     *float64
	OccurredAt     time.Time
}

type TrialPayloadView struct {
	ID             string    `json:"id"`
	TrialID        string    `json:"trial_id"`
	RequestID      string    `json:"request_id"`
	RequestBody    string    `json:"request_body"`
	ResponseBody   string    `json:"response_body"`
	JudgeRationale string    `json:"judge_rationale,omitempty"`
	JudgeScore     *float64  `json:"judge_score,omitempty"`
	Truncated      bool      `json:"truncated"`
	OccurredAt     time.Time `json:"occurred_at"`
	ExpiresAt      time.Time `json:"expires_at"`
}

var evalSecretPatterns = []struct {
	name string
	re   *regexp.Regexp
}{
	{"openai_key", regexp.MustCompile(`\bsk-(?:proj-|ant-)?[A-Za-z0-9_-]{12,}\b`)},
	{"github_token", regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{16,}\b`)},
	{"aws_access_key", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)},
	{"bearer_token", regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{12,}`)},
	{"opengent_auth_header", regexp.MustCompile(`(?i)X-OpenGent-Authorization\s*[:=]\s*[^\s,;"]+`)},
	{"opengent_gateway_cookie", regexp.MustCompile(`(?i)\b(?:og_gw|og_ticket)\s*=\s*[^\s;"]+`)},
	{"opengent_virtual_key", regexp.MustCompile(`\bogk_[A-Za-z0-9_-]{12,}\b`)},
	{"private_key_block", regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)},
	{"synthetic_secret_marker", regexp.MustCompile(`\bOPENGENT_SYNTH_SECRET_[A-Za-z0-9_-]+\b`)},
}

// ScrubEvalPayloadSecrets redacts credentials, tokens, cookies, and private keys before any
// Eval body or LLM-as-judge rationale is encrypted and persisted (D-144 / AGENTS.md red line).
func ScrubEvalPayloadSecrets(raw string) string {
	out := raw
	for _, p := range evalSecretPatterns {
		out = p.re.ReplaceAllString(out, "[REDACTED:"+p.name+"]")
	}
	return out
}

func truncateBytes(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		maxBytes = domain.DefaultBodyCaptureMaxBytes
	}
	if len(s) <= maxBytes {
		return s, false
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

func evalPayloadPurpose(tenantID, trialID, requestID, field string) string {
	return "eval_trial_payload:" + tenantID + ":" + trialID + ":" + requestID + ":" + field
}

func loadGateSettings(ctx context.Context, q *sqlc.Queries, tenantID string) (domain.ModelGatewaySettings, domain.SecurityPolicy, error) {
	rawPlat, err := q.GetModelGatewaySettings(ctx)
	if err != nil {
		return domain.ModelGatewaySettings{}, domain.SecurityPolicy{}, err
	}
	plat, err := domain.ParseModelGatewaySettings(rawPlat)
	if err != nil {
		return domain.ModelGatewaySettings{}, domain.SecurityPolicy{}, err
	}
	rawSec, err := q.GetTenantSecurityPolicy(ctx, tenantID)
	if err != nil {
		return domain.ModelGatewaySettings{}, domain.SecurityPolicy{}, err
	}
	sec, err := domain.ParseSecurityPolicy(rawSec)
	if err != nil {
		return domain.ModelGatewaySettings{}, domain.SecurityPolicy{}, err
	}
	return plat, sec, nil
}

func evalCaptureGateError(platformAllowBodyCapture, _ bool) error {
	reason := "eval_capture_tenant_disabled"
	if !platformAllowBodyCapture {
		reason = "eval_capture_platform_disabled"
	}
	return errs.New(errs.CodeInvalidState, "eval suite body capture requires both platform allow_body_capture and tenant eval_body_capture enabled").
		WithDetails(map[string]any{
			"field":  "capture_enabled",
			"reason": reason,
		})
}

// SetSuiteCaptureEnabled toggles the 3rd-level Eval Suite body-capture gate.
// Enabling requires platform.allow_body_capture && tenant.eval_body_capture.
// Disabling follows the D-142 lock order, increments eval_suites.capture_epoch, physically purges
// all eval_trial_payloads for this suite in the SAME transaction, and audits the purged count.
func (s *Service) SetSuiteCaptureEnabled(ctx context.Context, tenantID, suiteID, actorID string, enabled bool) (Suite, int64, error) {
	var (
		out         Suite
		purgedCount int64
	)
	scope := store.Scope{TenantID: tenantID, UserID: actorID}
	err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		if err := q.LockPlatformD129RetentionShared(ctx); err != nil {
			return err
		}
		if err := q.LockTenantD129RetentionShared(ctx, tenantID); err != nil {
			return err
		}
		cur, err := q.LockEvalSuiteForCapture(ctx, sqlc.LockEvalSuiteForCaptureParams{
			TenantID: tenantID,
			ID:       suiteID,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.New(errs.CodeNotFound, "eval suite not found")
			}
			return err
		}
		plat, sec, err := loadGateSettings(ctx, q, tenantID)
		if err != nil {
			return err
		}
		if enabled && (!plat.AllowBodyCapture || !sec.EvalBodyCapture) {
			return evalCaptureGateError(plat.AllowBodyCapture, sec.EvalBodyCapture)
		}
		updated, err := q.SetEvalSuiteCaptureEnabled(ctx, sqlc.SetEvalSuiteCaptureEnabledParams{
			TenantID:       tenantID,
			ID:             suiteID,
			CaptureEnabled: enabled,
		})
		if err != nil {
			return err
		}
		if cur.CaptureEnabled && !enabled {
			purgedCount, err = q.DeleteEvalTrialPayloadsBySuite(ctx, sqlc.DeleteEvalTrialPayloadsBySuiteParams{
				TenantID: tenantID,
				SuiteID:  suiteID,
			})
			if err != nil {
				return err
			}
		}
		out = mapSuiteRow(updated)
		return s.recordAudit(ctx, q, tenantID, actorID, "setEvalSuiteCaptureEnabled", "eval_suite", suiteID, map[string]any{
			"capture_enabled":          enabled,
			"capture_epoch":            out.CaptureEpoch,
			"purged_eval_payload_rows": purgedCount,
		})
	})
	if err != nil {
		return Suite{}, 0, fmt.Errorf("set eval suite capture_enabled %s: %w", suiteID, err)
	}
	return out, purgedCount, nil
}

// SnapshotCaptureEpochs reads the live 3-level gate and epoch tuple at request start.
func (s *Service) SnapshotCaptureEpochs(ctx context.Context, tenantID, suiteID string) (bool, CaptureEpochSnapshot, error) {
	var (
		allowed bool
		snap    CaptureEpochSnapshot
	)
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		plat, sec, err := loadGateSettings(ctx, q, tenantID)
		if err != nil {
			return err
		}
		suite, err := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: tenantID, ID: suiteID})
		if err != nil {
			return err
		}
		allowed = domain.EffectiveEvalBodyCapture(plat, sec.ModelGatewayD129Switches, suite.CaptureEnabled)
		snap = CaptureEpochSnapshot{
			PlatformBodyCaptureEpoch:   plat.BodyCaptureEpoch,
			TenantEvalBodyCaptureEpoch: sec.EvalBodyCaptureEpoch,
			SuiteCaptureEpoch:          suite.CaptureEpoch,
			MaxBytes:                   plat.EffectiveBodyCaptureMaxBytes(),
			RetentionDays:              plat.EffectiveBodyCaptureRetentionDays(),
		}
		return nil
	})
	if err != nil {
		return false, CaptureEpochSnapshot{}, fmt.Errorf("snapshot eval capture epochs: %w", err)
	}
	return allowed, snap, nil
}

// RecordEvalTrialPayload persists an envelope-encrypted Eval trial payload (and optional LLM-as-judge
// rationale) strictly when:
//  1. CallerKind == "instance" (mTLS ephemeral instance ONLY; virtual keys strictly excluded),
//  2. All 3 gates remain enabled under D-142 shared locks,
//  3. All 3 epochs still match the request-start Snapshot (late async writes dropped cleanly).
//
// Returns (recorded=true, nil) when persisted, or (recorded=false, nil) when fenced/disabled.
func (s *Service) RecordEvalTrialPayload(ctx context.Context, in RecordEvalPayloadInput) (bool, error) {
	if in.CallerKind != domain.LLMCallerInstance {
		// Virtual keys (ModelKeyEntry) and non-mTLS callers must NEVER be attributed to Eval capture (D-144).
		return false, nil
	}
	if s.box == nil || !s.box.Configured() {
		return false, errs.New(errs.CodeUnavailable, "encryption box is required for eval trial payload capture")
	}
	if strings.TrimSpace(in.RequestID) == "" {
		return false, errs.New(errs.CodeInvalidArgument, "request_id is required")
	}
	occurred := in.OccurredAt.UTC()
	if occurred.IsZero() {
		occurred = s.now().UTC()
	}

	recorded := false
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: in.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		if err := q.LockPlatformD129RetentionShared(ctx); err != nil {
			return err
		}
		if err := q.LockTenantD129RetentionShared(ctx, in.TenantID); err != nil {
			return err
		}
		plat, sec, err := loadGateSettings(ctx, q, in.TenantID)
		if err != nil {
			return err
		}
		suite, err := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: in.TenantID, ID: in.SuiteID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		trial, err := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: in.TenantID, ID: in.TrialID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		if trial.RunKind == RunKindRuntimeVerification {
			// Structural hard-off: RuntimeVerification NEVER captures bodies (D-144 M2/M4).
			return nil
		}

		gateOpen := domain.EffectiveEvalBodyCapture(plat, sec.ModelGatewayD129Switches, suite.CaptureEnabled)
		epochsMatch := plat.BodyCaptureEpoch == in.Snapshot.PlatformBodyCaptureEpoch &&
			sec.EvalBodyCaptureEpoch == in.Snapshot.TenantEvalBodyCaptureEpoch &&
			suite.CaptureEpoch == in.Snapshot.SuiteCaptureEpoch
		if !gateOpen || !epochsMatch {
			if s.invariants != nil {
				s.invariants.Inc(telemetry.InvariantBodyCaptureEpochFence)
			}
			return nil
		}

		maxBytes := plat.EffectiveBodyCaptureMaxBytes()
		reqText, reqTrunc := truncateBytes(ScrubEvalPayloadSecrets(in.RequestBody), maxBytes)
		respText, respTrunc := truncateBytes(ScrubEvalPayloadSecrets(in.ResponseBody), maxBytes)
		judgeText, judgeTrunc := truncateBytes(ScrubEvalPayloadSecrets(in.JudgeRationale), maxBytes)

		encReq, encResp, encJudge := []byte{}, []byte{}, []byte{}
		if reqText != "" {
			if encReq, err = s.box.Seal([]byte(reqText), evalPayloadPurpose(in.TenantID, in.TrialID, in.RequestID, "req")); err != nil {
				return err
			}
		}
		if respText != "" {
			if encResp, err = s.box.Seal([]byte(respText), evalPayloadPurpose(in.TenantID, in.TrialID, in.RequestID, "resp")); err != nil {
				return err
			}
		}
		if judgeText != "" {
			if encJudge, err = s.box.Seal([]byte(judgeText), evalPayloadPurpose(in.TenantID, in.TrialID, in.RequestID, "judge")); err != nil {
				return err
			}
		}

		var score pgtype.Float8
		if in.JudgeScore != nil {
			score = pgtype.Float8{Float64: *in.JudgeScore, Valid: true}
		}
		expiresAt := occurred.AddDate(0, 0, plat.EffectiveBodyCaptureRetentionDays())
		if _, err := q.InsertEvalTrialPayload(ctx, sqlc.InsertEvalTrialPayloadParams{
			ID:                      ids.New(ids.EvalTrialPayload),
			TenantID:                in.TenantID,
			SuiteID:                 in.SuiteID,
			RunID:                   in.RunID,
			TrialID:                 in.TrialID,
			RequestID:               in.RequestID,
			EncryptedRequestBody:    encReq,
			EncryptedResponseBody:   encResp,
			EncryptedJudgeRationale: encJudge,
			JudgeScore:              score,
			Truncated:               reqTrunc || respTrunc || judgeTrunc,
			OccurredAt:              pgtype.Timestamptz{Time: occurred, Valid: true},
			ExpiresAt:               pgtype.Timestamptz{Time: expiresAt, Valid: true},
		}); err != nil {
			return err
		}
		recorded = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("record eval trial payload: %w", err)
	}
	return recorded, nil
}

// ReadTrialPayloads enforces live 3-level read gating (D-142: returns 404 when any gate is off),
// decrypts payloads via secret.Box, and audits every sensitive read.
func (s *Service) ReadTrialPayloads(ctx context.Context, tenantID, trialID, actorID string) ([]TrialPayloadView, error) {
	if s.box == nil || !s.box.Configured() {
		return nil, errs.New(errs.CodeUnavailable, "encryption box is required to read eval trial payloads")
	}
	var out []TrialPayloadView
	scope := store.Scope{TenantID: tenantID, UserID: actorID}
	err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, _ pgx.Tx) error {
		trial, err := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: tenantID, ID: trialID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.New(errs.CodeNotFound, "eval trial not found")
			}
			return err
		}
		suite, err := q.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: tenantID, ID: trial.SuiteID})
		if err != nil {
			return err
		}
		plat, sec, err := loadGateSettings(ctx, q, tenantID)
		if err != nil {
			return err
		}
		if !domain.EffectiveEvalBodyCapture(plat, sec.ModelGatewayD129Switches, suite.CaptureEnabled) {
			return errs.New(errs.CodeNotFound, "eval trial payloads are unavailable while body capture is disabled")
		}
		rows, err := q.ListEvalTrialPayloadsByTrial(ctx, sqlc.ListEvalTrialPayloadsByTrialParams{
			TenantID: tenantID,
			TrialID:  trialID,
		})
		if err != nil {
			return err
		}
		out = make([]TrialPayloadView, 0, len(rows))
		for _, r := range rows {
			v := TrialPayloadView{
				ID:         r.ID,
				TrialID:    r.TrialID,
				RequestID:  r.RequestID,
				Truncated:  r.Truncated,
				OccurredAt: r.OccurredAt.Time.UTC(),
				ExpiresAt:  r.ExpiresAt.Time.UTC(),
			}
			if r.JudgeScore.Valid {
				sc := r.JudgeScore.Float64
				v.JudgeScore = &sc
			}
			if len(r.EncryptedRequestBody) > 0 {
				plain, err := s.box.Open(r.EncryptedRequestBody, evalPayloadPurpose(tenantID, trialID, r.RequestID, "req"))
				if err != nil {
					return err
				}
				v.RequestBody = string(plain)
			}
			if len(r.EncryptedResponseBody) > 0 {
				plain, err := s.box.Open(r.EncryptedResponseBody, evalPayloadPurpose(tenantID, trialID, r.RequestID, "resp"))
				if err != nil {
					return err
				}
				v.ResponseBody = string(plain)
			}
			if len(r.EncryptedJudgeRationale) > 0 {
				plain, err := s.box.Open(r.EncryptedJudgeRationale, evalPayloadPurpose(tenantID, trialID, r.RequestID, "judge"))
				if err != nil {
					return err
				}
				v.JudgeRationale = string(plain)
			}
			out = append(out, v)
		}
		return s.recordAudit(ctx, q, tenantID, actorID, "readEvalTrialPayloads", "eval_trial", trialID, map[string]any{
			"payload_count": len(out),
		})
	})
	if err != nil {
		return nil, fmt.Errorf("read eval trial payloads %s: %w", trialID, err)
	}
	return out, nil
}
