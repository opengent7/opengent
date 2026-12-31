package eval

import (
	"context"
	"errors"
	"fmt"
	"math/bits"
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

type CaptureEpochSnapshot struct {
	PlatformBodyCaptureEpoch   int64
	TenantEvalBodyCaptureEpoch int64
	SuiteCaptureEpoch          int64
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
	name        string
	replacement string
	re          *regexp.Regexp
}{
	{"openai_key", "[REDACTED:openai_key]", regexp.MustCompile(`\bsk-(?:proj-|ant-)?[A-Za-z0-9_-]{12,}\b`)},
	{"github_token", "[REDACTED:github_token]", regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{16,}\b`)},
	{"aws_access_key", "[REDACTED:aws_access_key]", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)},
	{"bearer_token", "[REDACTED:bearer_token]", regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{12,}`)},
	{"opengent_auth_header", "[REDACTED:opengent_auth_header]", regexp.MustCompile(`(?i)X-OpenGent-Authorization\s*[:=]\s*[^\s,;"]+`)},
	{"opengent_gateway_cookie", "[REDACTED:opengent_gateway_cookie]", regexp.MustCompile(`(?i)\b(?:og_gw|og_ticket)\s*=\s*[^\s;"]+`)},
	{"opengent_virtual_key", "[REDACTED:opengent_virtual_key]", regexp.MustCompile(`\bogk_[A-Za-z0-9_-]{12,}\b`)},
	{"private_key_block", "[REDACTED:private_key_block]", regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)},
	{"synthetic_secret_marker", "[REDACTED:synthetic_secret_marker]", regexp.MustCompile(`\bOPENGENT_SYNTH_SECRET_[A-Za-z0-9_-]+\b`)},
	{"opengent_opaque_token", "[REDACTED:opengent_opaque_token]", regexp.MustCompile(`\b(?:ogt|ogsa|ogr|ogi|ogn)_[A-Za-z0-9_-]{12,}\b`)},
	{"opengent_virtual_key_v2", "[REDACTED:opengent_virtual_key_v2]", regexp.MustCompile(`\bogvk\.[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{12,}\b`)},
	{"github_pat", "[REDACTED:github_pat]", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}\b`)},
	{"gitlab_pat", "[REDACTED:gitlab_pat]", regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{16,}\b`)},
	{"slack_token", "[REDACTED:slack_token]", regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{12,}\b`)},
	{"google_api_key", "[REDACTED:google_api_key]", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
	{"jwt_token", "[REDACTED:jwt_token]", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`)},
}

const (
	evalClsWord uint8 = 1 << iota
	evalClsAlnum
	evalClsUpperAlnum
	evalClsToken
	evalClsSpace
)

const (
	evalTrigDash uint8 = iota + 1
	evalTrigUnderscore
	evalTrigUpperK
	evalTrigB
	evalTrigDot
	evalTrigUpperI
)

var (
	evalCharClass   [256]uint8
	evalTriggerByte [256]uint8
)

func init() {
	for c := range 256 {
		b := byte(c)
		var m uint8
		isDigit := '0' <= b && b <= '9'
		isLower := 'a' <= b && b <= 'z'
		isUpper := 'A' <= b && b <= 'Z'
		if isDigit || isLower || isUpper {
			m |= evalClsAlnum | evalClsWord | evalClsToken
		}
		if isDigit || isUpper {
			m |= evalClsUpperAlnum
		}
		if b == '_' {
			m |= evalClsWord | evalClsToken
		}
		if b == '-' {
			m |= evalClsToken
		}
		if b == ' ' || b == '\t' || b == '\n' || b == '\f' || b == '\r' {
			m |= evalClsSpace
		}
		evalCharClass[c] = m
	}
	evalTriggerByte['-'] = evalTrigDash
	evalTriggerByte['_'] = evalTrigUnderscore
	evalTriggerByte['K'] = evalTrigUpperK
	evalTriggerByte['b'] = evalTrigB
	evalTriggerByte['B'] = evalTrigB
	evalTriggerByte['.'] = evalTrigDot
	evalTriggerByte['I'] = evalTrigUpperI
}

func isEvalWordByte(c byte) bool   { return evalCharClass[c]&evalClsWord != 0 }
func isEvalAlnumByte(c byte) bool  { return evalCharClass[c]&evalClsAlnum != 0 }
func isEvalUpperAlnum(c byte) bool { return evalCharClass[c]&evalClsUpperAlnum != 0 }
func isEvalTokenByte(c byte) bool  { return evalCharClass[c]&evalClsToken != 0 }
func isEvalSpaceByte(c byte) bool  { return evalCharClass[c]&evalClsSpace != 0 }
func isEvalGHPousr(c byte) bool    { return c == 'p' || c == 'o' || c == 'u' || c == 's' || c == 'r' }

func isEvalSlackType(c byte) bool { return c == 'b' || c == 'a' || c == 'p' || c == 'r' || c == 's' }
func isEvalOGOpaque(c byte) bool  { return c == 't' || c == 'r' || c == 'i' || c == 'n' }

func evalEqualFoldASCII(s, lo string) bool {
	if len(s) != len(lo) {
		return false
	}
	for i := range len(lo) {
		c := s[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lo[i] {
			return false
		}
	}
	return true
}

func scanEvalSecretTriggers(s string) uint32 {
	n := len(s)
	var mask uint32
	i := 0
	for i+8 <= n {
		if evalTriggerByte[s[i]]|evalTriggerByte[s[i+1]]|evalTriggerByte[s[i+2]]|evalTriggerByte[s[i+3]]|
			evalTriggerByte[s[i+4]]|evalTriggerByte[s[i+5]]|evalTriggerByte[s[i+6]]|evalTriggerByte[s[i+7]] == 0 {
			i += 8
			continue
		}
		end := i + 8
		for ; i < end; i++ {
			if t := evalTriggerByte[s[i]]; t != 0 {
				mask = checkEvalTriggerAt(s, i, t, mask)
			}
		}
	}
	for ; i < n; i++ {
		if t := evalTriggerByte[s[i]]; t != 0 {
			mask = checkEvalTriggerAt(s, i, t, mask)
		}
	}
	return mask
}

func checkEvalTriggerAt(s string, i int, t uint8, mask uint32) uint32 {
	n := len(s)
	switch t {
	case evalTrigDash:
		if mask&(1<<0) == 0 && i >= 2 && i+12 < n && s[i-2] == 's' && s[i-1] == 'k' &&
			(i == 2 || !isEvalWordByte(s[i-3])) && isEvalTokenByte(s[i+1]) {
			mask |= 1 << 0
		}
		if mask&(1<<4) == 0 && i >= 1 && i+25 <= n && (s[i-1]|0x20) == 'x' &&
			evalEqualFoldASCII(s[i+1:i+23], "opengent-authorization") {
			mask |= 1 << 4
		}
		if mask&(1<<7) == 0 && i >= 4 && i+48 <= n &&
			s[i-1] == '-' && s[i-2] == '-' && s[i-3] == '-' && s[i-4] == '-' &&
			s[i+1:i+7] == "BEGIN " {
			mask |= 1 << 7
		}
		if mask&(1<<12) == 0 && i >= 5 && i+16 < n && s[i-5:i] == "glpat" &&
			(i == 5 || !isEvalWordByte(s[i-6])) && isEvalTokenByte(s[i+1]) {
			mask |= 1 << 12
		}
		if mask&(1<<13) == 0 && i >= 4 && i+12 < n &&
			s[i-4] == 'x' && s[i-3] == 'o' && s[i-2] == 'x' && isEvalSlackType(s[i-1]) &&
			(i == 4 || !isEvalWordByte(s[i-5])) && isEvalTokenByte(s[i+1]) {
			mask |= 1 << 13
		}
	case evalTrigUnderscore:
		if mask&(1<<1) == 0 && i >= 3 && i+16 < n &&
			s[i-3] == 'g' && s[i-2] == 'h' && isEvalGHPousr(s[i-1]) &&
			(i == 3 || !isEvalWordByte(s[i-4])) && isEvalAlnumByte(s[i+1]) {
			mask |= 1 << 1
		}
		if mask&(1<<5) == 0 && i >= 2 && (s[i-2]|0x20) == 'o' && (s[i-1]|0x20) == 'g' &&
			(i == 2 || !isEvalWordByte(s[i-3])) {
			if (i+5 <= n && (s[i+1]|0x20) == 'g' && (s[i+2]|0x20) == 'w') ||
				(i+9 <= n && evalEqualFoldASCII(s[i+1:i+7], "ticket")) ||
				(i+11 <= n && evalEqualFoldASCII(s[i+1:i+4], "tic") && s[i+4] == 0xE2 && s[i+5] == 0x84 && s[i+6] == 0xAA && evalEqualFoldASCII(s[i+7:i+9], "et")) {
				mask |= 1 << 5
			}
		}
		if mask&(1<<6) == 0 && i >= 3 && i+12 < n &&
			s[i-3] == 'o' && s[i-2] == 'g' && s[i-1] == 'k' &&
			(i == 3 || !isEvalWordByte(s[i-4])) && isEvalTokenByte(s[i+1]) {
			mask |= 1 << 6
		}
		if mask&(1<<8) == 0 && i >= 8 && i+15 <= n &&
			s[i-8:i] == "OPENGENT" && (i == 8 || !isEvalWordByte(s[i-9])) &&
			s[i+1:i+14] == "SYNTH_SECRET_" && isEvalTokenByte(s[i+14]) {
			mask |= 1 << 8
		}
		if mask&(1<<9) == 0 && i+12 < n && isEvalTokenByte(s[i+1]) {
			if i >= 3 && s[i-3] == 'o' && s[i-2] == 'g' && isEvalOGOpaque(s[i-1]) &&
				(i == 3 || !isEvalWordByte(s[i-4])) {
				mask |= 1 << 9
			} else if i >= 4 && s[i-4:i] == "ogsa" && (i == 4 || !isEvalWordByte(s[i-5])) {
				mask |= 1 << 9
			}
		}
		if mask&(1<<11) == 0 && i >= 10 && i+20 < n && s[i-10:i] == "github_pat" &&
			(i == 10 || !isEvalWordByte(s[i-11])) && isEvalWordByte(s[i+1]) {
			mask |= 1 << 11
		}
	case evalTrigUpperK:
		if mask&(1<<2) == 0 && i >= 1 && i+18 < n &&
			s[i-1] == 'A' && s[i+1] == 'I' && s[i+2] == 'A' &&
			(i == 1 || !isEvalWordByte(s[i-2])) && isEvalUpperAlnum(s[i+3]) {
			mask |= 1 << 2
		}
	case evalTrigB:
		if mask&(1<<3) == 0 && i+19 <= n && (i == 0 || !isEvalWordByte(s[i-1])) &&
			(s[i+1]|0x20) == 'e' && (s[i+2]|0x20) == 'a' && (s[i+3]|0x20) == 'r' &&
			(s[i+4]|0x20) == 'e' && (s[i+5]|0x20) == 'r' && isEvalSpaceByte(s[i+6]) {
			mask |= 1 << 3
		}
	case evalTrigDot:
		if mask&(1<<10) == 0 && i >= 4 && i+17 < n && s[i-4:i] == "ogvk" &&
			(i == 4 || !isEvalWordByte(s[i-5])) && isEvalTokenByte(s[i+1]) {
			mask |= 1 << 10
		}
		if mask&(1<<15) == 0 && i >= 13 && i+24 < n &&
			s[i+1] == 'e' && s[i+2] == 'y' && s[i+3] == 'J' && isEvalTokenByte(s[i+4]) {
			mask |= 1 << 15
		}
	case evalTrigUpperI:
		if mask&(1<<14) == 0 && i >= 1 && i+37 < n &&
			s[i-1] == 'A' && s[i+1] == 'z' && s[i+2] == 'a' &&
			(i == 1 || !isEvalWordByte(s[i-2])) && isEvalTokenByte(s[i+3]) {
			mask |= 1 << 14
		}
	}
	return mask
}

func ScrubEvalPayloadSecrets(raw string) string {
	mask := scanEvalSecretTriggers(raw)
	if mask == 0 {
		return raw
	}
	out := raw
	for mask != 0 {
		p := bits.TrailingZeros32(mask)
		mask &= mask - 1
		pat := evalSecretPatterns[p]
		out = pat.re.ReplaceAllString(out, pat.replacement)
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

func loadPlatformGatewaySettingsStep(ctx context.Context, dst *domain.ModelGatewaySettings) func(q *sqlc.Queries) error {
	return func(q *sqlc.Queries) error {
		rawPlat, err := q.GetModelGatewaySettings(ctx)
		if err != nil {
			return err
		}
		plat, err := domain.ParseModelGatewaySettings(rawPlat)
		if err != nil {
			return err
		}
		*dst = plat
		return nil
	}
}

func loadTenantSecurityPolicyStep(ctx context.Context, tenantID string, dst *domain.SecurityPolicy) func(q *sqlc.Queries) error {
	return func(q *sqlc.Queries) error {
		rawSec, err := q.GetTenantSecurityPolicy(ctx, tenantID)
		if err != nil {
			return err
		}
		sec, err := domain.ParseSecurityPolicy(rawSec)
		if err != nil {
			return err
		}
		*dst = sec
		return nil
	}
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

func evalCaptureGateError(platformAllowBodyCapture bool) error {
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

func (s *Service) SetSuiteCaptureEnabled(ctx context.Context, tenantID, suiteID, actorID string, enabled bool) (Suite, int64, error) {
	var (
		out         Suite
		purgedCount int64
	)
	scope := store.Scope{TenantID: tenantID, UserID: actorID}
	err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		var (
			cur  sqlc.EvalSuite
			plat domain.ModelGatewaySettings
			sec  domain.SecurityPolicy
		)
		if err := store.Batch(ctx, tx, q,
			func(bq *sqlc.Queries) error {
				return bq.LockPlatformD129RetentionShared(ctx)
			},
			func(bq *sqlc.Queries) error {
				return bq.LockTenantD129RetentionShared(ctx, tenantID)
			},
			func(bq *sqlc.Queries) error {
				row, err := bq.LockEvalSuiteForCapture(ctx, sqlc.LockEvalSuiteForCaptureParams{
					TenantID: tenantID,
					ID:       suiteID,
				})
				if err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						return errs.New(errs.CodeNotFound, "eval suite not found")
					}
					return err
				}
				cur = row
				return nil
			},
			loadPlatformGatewaySettingsStep(ctx, &plat),
			loadTenantSecurityPolicyStep(ctx, tenantID, &sec),
		); err != nil {
			return err
		}
		if enabled && (!plat.AllowBodyCapture || !sec.EvalBodyCapture) {
			return evalCaptureGateError(plat.AllowBodyCapture)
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

func (s *Service) RecordEvalTrialPayload(ctx context.Context, in RecordEvalPayloadInput) (bool, error) {
	if in.CallerKind != domain.LLMCallerInstance {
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
	err := s.store.WithScopeTx(ctx, store.Scope{TenantID: in.TenantID}, func(q *sqlc.Queries, tx pgx.Tx) error {
		var (
			plat       domain.ModelGatewaySettings
			sec        domain.SecurityPolicy
			suite      sqlc.EvalSuite
			suiteFound bool
		)
		if err := store.Batch(ctx, tx, q,
			func(bq *sqlc.Queries) error {
				return bq.LockPlatformD129RetentionShared(ctx)
			},
			func(bq *sqlc.Queries) error {
				return bq.LockTenantD129RetentionShared(ctx, in.TenantID)
			},
			loadPlatformGatewaySettingsStep(ctx, &plat),
			loadTenantSecurityPolicyStep(ctx, in.TenantID, &sec),
			func(bq *sqlc.Queries) error {
				row, err := bq.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: in.TenantID, ID: in.SuiteID})
				if err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						return nil
					}
					return err
				}
				suite = row
				suiteFound = true
				return nil
			},
		); err != nil {
			return err
		}
		if !suiteFound {
			return nil
		}
		trial, err := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: in.TenantID, ID: in.TrialID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		if trial.RunKind == RunKindRuntimeVerification {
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

func (s *Service) ReadTrialPayloads(ctx context.Context, tenantID, trialID, actorID string) ([]TrialPayloadView, error) {
	if s.box == nil || !s.box.Configured() {
		return nil, errs.New(errs.CodeUnavailable, "encryption box is required to read eval trial payloads")
	}
	var out []TrialPayloadView
	scope := store.Scope{TenantID: tenantID, UserID: actorID}
	err := s.store.WithScopeTx(ctx, scope, func(q *sqlc.Queries, tx pgx.Tx) error {
		trial, err := q.GetEvalTrial(ctx, sqlc.GetEvalTrialParams{TenantID: tenantID, ID: trialID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errs.New(errs.CodeNotFound, "eval trial not found")
			}
			return err
		}
		var (
			suite sqlc.EvalSuite
			plat  domain.ModelGatewaySettings
			sec   domain.SecurityPolicy
		)
		if err := store.Batch(ctx, tx, q,
			func(bq *sqlc.Queries) error {
				row, err := bq.GetEvalSuite(ctx, sqlc.GetEvalSuiteParams{TenantID: tenantID, ID: trial.SuiteID})
				if err != nil {
					return err
				}
				suite = row
				return nil
			},
			loadPlatformGatewaySettingsStep(ctx, &plat),
			loadTenantSecurityPolicyStep(ctx, tenantID, &sec),
		); err != nil {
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
