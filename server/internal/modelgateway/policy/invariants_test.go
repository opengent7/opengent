package policy

import (
	"bytes"
	"fmt"
	"math"
	"math/big"
	"math/rand/v2"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
)

var reRFC8259Number = regexp.MustCompile(`^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$`)

// Exact rational reference oracle for classifyTokenField over RFC 8259 numbers with bounded exponents.
func oracleClassifyTokenField(raw []byte, capTokens int) tokenFieldState {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return fieldNull
	}
	if !reRFC8259Number.Match(trimmed) {
		return fieldNonNumber
	}
	r, ok := new(big.Rat).SetString(string(trimmed))
	if !ok {
		return fieldNonNumber
	}
	if r.Sign() <= 0 {
		return fieldNonPositive
	}
	capRat := new(big.Rat).SetInt64(int64(capTokens))
	if r.Cmp(capRat) > 0 {
		return fieldExceedsCap
	}
	return fieldWithinCap
}

// Differential proof: classifyTokenField matches exact math/big.Rat semantics on boundary mantissas,
// exponents, multi-precision tails (>20 significant digits), and non-RFC-8259 tokens.
func TestInvariantClassifyTokenFieldDifferentialBigRat(t *testing.T) {
	caps := []int{1, 2, 9, 10, 99, 100, 128, 512, 1024, 999999, 2147483647, math.MaxInt}

	// Deterministic boundary suite around every cap value.
	for _, capVal := range caps {
		capStr := strconv.Itoa(capVal)
		samples := []string{
			"",
			"null",
			"  null \t ",
			"0",
			"-0",
			"0.0",
			"-0.0000000000000000000000000e+50",
			"-1",
			"-" + capStr,
			"0.0000000000000000000000001",
			"1e-30",
			"1e-1",
			"0.9999999999999999999999999999",
			capStr,
			" " + capStr + " ",
			capStr + ".0",
			capStr + "." + strings.Repeat("0", 30),
			capStr + "." + strings.Repeat("0", 25) + "1",
			capStr + "e0",
			capStr + "e+0",
			capStr + "E-0",
			capStr + "0e-1",
			capStr + "0000000000000000000000e-22",
			capStr + "0000000000000000000001e-22",
			"0." + strings.Repeat("0", 25) + capStr + fmt.Sprintf("e+%d", 25+len(capStr)),
			"0." + strings.Repeat("0", 25) + capStr + "1" + fmt.Sprintf("e+%d", 25+len(capStr)),
			// Non-RFC-8259 rejections.
			"+" + capStr,
			"01",
			"-01",
			".5",
			"5.",
			"1e",
			"1e+",
			"1e-",
			"NaN",
			"Infinity",
			"-Infinity",
			`"` + capStr + `"`,
			"true",
			"false",
			"[]",
			"{}",
			"1 2",
			"1_000",
		}
		if capVal > 1 {
			prev := strconv.Itoa(capVal - 1)
			samples = append(samples,
				prev,
				prev+".99999999999999999999999999",
				prev+"9999999999999999999999e-22",
			)
		}
		if capVal < math.MaxInt {
			next := strconv.Itoa(capVal + 1)
			samples = append(samples, next, next+".0", next+"e0")
		} else {
			// MaxInt + 1 in decimal (9223372036854775808 on 64-bit).
			nextBig := new(big.Int).Add(big.NewInt(int64(capVal)), big.NewInt(1))
			samples = append(samples, nextBig.String(), nextBig.String()+".0")
		}

		for _, s := range samples {
			got := classifyTokenField([]byte(s), capVal)
			want := oracleClassifyTokenField([]byte(s), capVal)
			if got != want {
				t.Fatalf("cap=%d raw=%q: classifyTokenField=%v, big.Rat oracle=%v", capVal, s, got, want)
			}
		}
	}

	// Huge saturating exponents beyond big.Rat practical precision (checked analytically).
	for _, tc := range []struct {
		raw  string
		want tokenFieldState
	}{
		{"1e10000000000000000000", fieldExceedsCap},
		{"0.0000000001e+999999999999999999", fieldExceedsCap},
		{"1e-10000000000000000000", fieldWithinCap},
		{"99999999999999999999999999e-999999999999999999", fieldWithinCap},
		{"-1e10000000000000000000", fieldNonPositive},
		{"0e10000000000000000000", fieldNonPositive},
	} {
		if got := classifyTokenField([]byte(tc.raw), 512); got != tc.want {
			t.Fatalf("huge exponent raw=%q: got %v, want %v", tc.raw, got, tc.want)
		}
	}

	// Seeded differential fuzzing: 3,000 random valid RFC 8259 numbers with 1..35 digits and exponents -40..+40.
	rng := rand.New(rand.NewPCG(20261207, 1337)) //nolint:gosec // deterministic PRNG for differential proof
	const digits = "0123456789"
	for i := range 3000 {
		capVal := caps[rng.IntN(len(caps))]
		var b strings.Builder
		if rng.IntN(6) == 0 {
			b.WriteByte('-')
		}
		if rng.IntN(4) == 0 {
			b.WriteByte('0')
		} else {
			intDigits := 1 + rng.IntN(25)
			b.WriteByte(digits[1+rng.IntN(9)])
			for range intDigits - 1 {
				b.WriteByte(digits[rng.IntN(10)])
			}
		}
		if rng.IntN(2) == 0 {
			b.WriteByte('.')
			fracDigits := 1 + rng.IntN(25)
			for range fracDigits {
				b.WriteByte(digits[rng.IntN(10)])
			}
		}
		if rng.IntN(2) == 0 {
			if rng.IntN(2) == 0 {
				b.WriteByte('e')
			} else {
				b.WriteByte('E')
			}
			exp := rng.IntN(81) - 40
			if exp >= 0 && rng.IntN(2) == 0 {
				b.WriteByte('+')
			}
			b.WriteString(strconv.Itoa(exp))
		}
		raw := []byte(b.String())
		got := classifyTokenField(raw, capVal)
		want := oracleClassifyTokenField(raw, capVal)
		if got != want {
			t.Fatalf("iter %d cap=%d raw=%q: classifyTokenField=%v, big.Rat oracle=%v", i, capVal, raw, got, want)
		}
	}
}

// Algebraic proof of Evaluate:
// 1. Permutation invariance across all 5! = 120 permutations and random shuffles with tied priorities.
// 2. Deny-overrides clears all non-deny enforced actions and keeps only the earliest winning deny rule.
// 3. audit_only non-interference: adding arbitrary audit_only policies never alters any enforcement outcome.
// 4. Non-deny merge laws: CapMaxTokens = min, SetReasoningEffort / PreferProviderIDs = first wins, RequirePIIRedaction = OR.
func TestInvariantPolicyEvaluationAlgebra(t *testing.T) {
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	in := Input{
		CallerKind:       domain.LLMCallerInstance,
		ProjectID:        "prj_1",
		RouteGroupID:     "mrg_1",
		ModelSlug:        "claude-sonnet-4-5",
		Protocol:         domain.GatewayProtocolAnthropic,
		Stream:           true,
		RequestBytes:     4096,
		NowUTC:           now,
		ContentAvailable: true,
		HasTools:         true,
		HasImages:        false,
		MessageChars:     256,
	}

	t.Run("permutation invariance over all 5! = 120 permutations", func(t *testing.T) {
		base := []domain.ModelGatewayPolicy{
			{
				ID: "p_cap_hi", Name: "cap-4096", Enabled: true, Priority: 10, Mode: domain.PolicyModeEnforce,
				Actions: domain.ModelGatewayPolicyActions{CapMaxTokens: intPtr(4096), SetReasoningEffort: "high", PreferProviderIDs: []string{"prov_a"}},
			},
			{
				ID: "p_audit", Name: "audit-deny", Enabled: true, Priority: 5, Mode: domain.PolicyModeAuditOnly,
				Actions: domain.ModelGatewayPolicyActions{Deny: true, CapMaxTokens: intPtr(64), RequirePIIRedaction: true},
			},
			{
				ID: "p_cap_lo", Name: "cap-1024", Enabled: true, Priority: 20, Mode: domain.PolicyModeEnforce,
				Actions: domain.ModelGatewayPolicyActions{CapMaxTokens: intPtr(1024), SetReasoningEffort: "low", PreferProviderIDs: []string{"prov_b"}, RequirePIIRedaction: true},
			},
			{
				ID: "p_disabled", Name: "disabled-deny", Enabled: false, Priority: 1, Mode: domain.PolicyModeEnforce,
				Actions: domain.ModelGatewayPolicyActions{Deny: true},
			},
			{
				ID: "p_tie", Name: "tie-priority", Enabled: true, Priority: 20, Mode: domain.PolicyModeEnforce,
				Actions: domain.ModelGatewayPolicyActions{CapMaxTokens: intPtr(2048)},
			},
		}
		want := Evaluate(base, in)

		// Exhaustive Heap's algorithm over all 120 permutations.
		work := slices.Clone(base)
		c := make([]int, len(work))
		checked := 1
		for i := 0; i < len(work); {
			if c[i] < i {
				if i%2 == 0 {
					work[0], work[i] = work[i], work[0]
				} else {
					work[c[i]], work[i] = work[i], work[c[i]]
				}
				checked++
				got := Evaluate(work, in)
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("permutation #%d broke invariance:\n got: %+v\nwant: %+v", checked, got, want)
				}
				c[i]++
				i = 0
			} else {
				c[i] = 0
				i++
			}
		}
		if checked != 120 {
			t.Fatalf("expected 120 permutations checked, got %d", checked)
		}
	})

	t.Run("deny-overrides clears all enforced actions regardless of order", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(7, 42)) //nolint:gosec // deterministic PRNG for invariant test
		for trial := range 100 {
			denyPrio := 10 + rng.IntN(30)
			policies := []domain.ModelGatewayPolicy{
				{
					ID: "pol_before_1", Name: "before-cap", Enabled: true, Priority: denyPrio - 5, Mode: domain.PolicyModeEnforce,
					Actions: domain.ModelGatewayPolicyActions{
						CapMaxTokens:        intPtr(512),
						SetReasoningEffort:  "medium",
						PreferProviderIDs:   []string{"prov_1"},
						RequirePIIRedaction: true,
					},
				},
				{
					ID: "pol_deny_win", Name: "deny-win", Enabled: true, Priority: denyPrio, Mode: domain.PolicyModeEnforce,
					Actions: domain.ModelGatewayPolicyActions{Deny: true},
				},
				{
					ID: "pol_deny_later", Name: "deny-later", Enabled: true, Priority: denyPrio, Mode: domain.PolicyModeEnforce,
					Actions: domain.ModelGatewayPolicyActions{Deny: true},
				},
				{
					ID: "pol_after", Name: "after-actions", Enabled: true, Priority: denyPrio + 5, Mode: domain.PolicyModeEnforce,
					Actions: domain.ModelGatewayPolicyActions{
						CapMaxTokens:        intPtr(128),
						SetReasoningEffort:  "low",
						PreferProviderIDs:   []string{"prov_2"},
						RequirePIIRedaction: true,
					},
				},
				{
					ID: "pol_audit_early", Name: "audit-deny", Enabled: true, Priority: denyPrio - 10, Mode: domain.PolicyModeAuditOnly,
					Actions: domain.ModelGatewayPolicyActions{Deny: true},
				},
			}
			// Ensure deterministic winner by ID on equal priority: "pol_deny_later" < "pol_deny_win" lexicographically!
			wantDenyID := "pol_deny_later"
			rng.Shuffle(len(policies), func(i, j int) { policies[i], policies[j] = policies[j], policies[i] })

			res := Evaluate(policies, in)
			if !res.Denied || res.DeniedByPolicyID != wantDenyID {
				t.Fatalf("trial %d: Denied=%v DeniedBy=%q want %q", trial, res.Denied, res.DeniedByPolicyID, wantDenyID)
			}
			if res.CapMaxTokens != nil || res.SetReasoningEffort != "" || len(res.PreferProviderIDs) != 0 || res.RequirePIIRedaction {
				t.Fatalf("trial %d: deny failed to clear non-deny actions: %+v", trial, res)
			}
			if len(res.Enforced) != 1 || res.Enforced[0].PolicyID != wantDenyID || !res.Enforced[0].Actions.Deny {
				t.Fatalf("trial %d: Enforced must contain only winning deny policy, got %+v", trial, res.Enforced)
			}
			if len(res.Matched) != 5 {
				t.Fatalf("trial %d: Matched should record all 5 matched policies, got %d", trial, len(res.Matched))
			}
		}
	})

	t.Run("audit_only non-interference and non-deny merge laws", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(99, 2026)) //nolint:gosec // deterministic PRNG for invariant test
		efforts := []string{"", "low", "medium", "high"}
		providers := [][]string{nil, {"p1"}, {"p2", "p3"}, {"p4"}}

		randActions := func(allowDeny bool) domain.ModelGatewayPolicyActions {
			var a domain.ModelGatewayPolicyActions
			if allowDeny && rng.IntN(6) == 0 {
				a.Deny = true
				return a
			}
			if rng.IntN(2) == 0 {
				a.CapMaxTokens = intPtr(64 + rng.IntN(4096))
			}
			a.SetReasoningEffort = efforts[rng.IntN(len(efforts))]
			a.PreferProviderIDs = providers[rng.IntN(len(providers))]
			a.RequirePIIRedaction = rng.IntN(3) == 0
			return a
		}

		for trial := range 100 {
			nBase := 1 + rng.IntN(8)
			base := make([]domain.ModelGatewayPolicy, nBase)
			for i := range nBase {
				base[i] = domain.ModelGatewayPolicy{
					ID:       fmt.Sprintf("enf_%02d", i),
					Name:     fmt.Sprintf("enf-%d", i),
					Enabled:  rng.IntN(5) != 0,
					Priority: rng.IntN(20),
					Mode:     domain.PolicyModeEnforce,
					Actions:  randActions(true),
				}
			}
			nAudit := 1 + rng.IntN(6)
			combined := slices.Clone(base)
			for i := range nAudit {
				combined = append(combined, domain.ModelGatewayPolicy{
					ID:       fmt.Sprintf("aud_%02d", i),
					Name:     fmt.Sprintf("aud-%d", i),
					Enabled:  true,
					Priority: rng.IntN(20),
					Mode:     domain.PolicyModeAuditOnly,
					Actions:  randActions(true),
				})
			}
			rng.Shuffle(len(combined), func(i, j int) { combined[i], combined[j] = combined[j], combined[i] })

			rBase := Evaluate(base, in)
			rComb := Evaluate(combined, in)

			// Enforcement outcome must be strictly identical despite arbitrary audit_only rules.
			if rBase.Denied != rComb.Denied ||
				rBase.DeniedByPolicyID != rComb.DeniedByPolicyID ||
				rBase.DeniedByPolicyName != rComb.DeniedByPolicyName ||
				!reflect.DeepEqual(rBase.CapMaxTokens, rComb.CapMaxTokens) ||
				rBase.SetReasoningEffort != rComb.SetReasoningEffort ||
				!slices.Equal(rBase.PreferProviderIDs, rComb.PreferProviderIDs) ||
				rBase.RequirePIIRedaction != rComb.RequirePIIRedaction ||
				!reflect.DeepEqual(rBase.Enforced, rComb.Enforced) {
				t.Fatalf("trial %d: audit_only interfered with enforcement:\n base: %+v\n comb: %+v", trial, rBase, rComb)
			}

			// When not denied, verify exact merge laws and single-winner CapMaxTokens attribution in Enforced.
			if !rBase.Denied {
				sorted := make([]domain.ModelGatewayPolicy, 0, len(base))
				for _, p := range base {
					if p.Enabled {
						sorted = append(sorted, p)
					}
				}
				slices.SortFunc(sorted, func(a, b domain.ModelGatewayPolicy) int {
					if a.Priority != b.Priority {
						return a.Priority - b.Priority
					}
					return strings.Compare(a.ID, b.ID)
				})
				var wantCap *int
				var wantEffort string
				var wantProv []string
				wantPII := false
				for _, p := range sorted {
					if p.Actions.CapMaxTokens != nil && (wantCap == nil || *p.Actions.CapMaxTokens < *wantCap) {
						v := *p.Actions.CapMaxTokens
						wantCap = &v
					}
					if wantEffort == "" && p.Actions.SetReasoningEffort != "" {
						wantEffort = p.Actions.SetReasoningEffort
					}
					if len(wantProv) == 0 && len(p.Actions.PreferProviderIDs) > 0 {
						wantProv = p.Actions.PreferProviderIDs
					}
					wantPII = wantPII || p.Actions.RequirePIIRedaction
				}
				if !reflect.DeepEqual(rBase.CapMaxTokens, wantCap) ||
					rBase.SetReasoningEffort != wantEffort ||
					!slices.Equal(rBase.PreferProviderIDs, wantProv) ||
					rBase.RequirePIIRedaction != wantPII {
					t.Fatalf("trial %d: merge law mismatch: got %+v", trial, rBase)
				}
				capWinners := 0
				for _, ep := range rBase.Enforced {
					if ep.Actions.CapMaxTokens != nil {
						capWinners++
					}
				}
				wantCapWinners := 0
				if wantCap != nil {
					wantCapWinners = 1
				}
				if capWinners != wantCapWinners {
					t.Fatalf("trial %d: expected %d CapMaxTokens winners in Enforced, got %d (%+v)", trial, wantCapWinners, capWinners, rBase.Enforced)
				}
			}
		}
	})
}
