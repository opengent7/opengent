package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"
)

const (
	ledgerDirPerm  = 0o700
	ledgerFilePerm = 0o600
	eventsV2Name   = "events-v2.jsonl"
	stateV2Name    = "state-v2.json"
	lockFileName   = "factory.lock"
	v1ScoresName   = "opengent-scores.jsonl"
	v1StateName    = "state.json"

	maxIDLen           = 256
	maxTaskKeyLen      = 3*maxIDLen + 2 // <projectId>|<rootThreadId>|<runId>
	maxKindLen         = 64
	maxURLLen          = 512
	maxSummaryLen      = 600
	maxEvidenceRefLen  = 300
	maxFindingNoteLen  = 400
	maxLedgerLineBytes = 64 * 1024
	maxReadLineBytes   = 16 * 1024 * 1024
	maxSecretScanDepth = 32
	maxSecretScanOps   = 4096
)

var (
	hardSecretPatterns = []*regexp.Regexp{
		// Provider, VCS, cloud, and OpenGent platform token prefixes (aligned with internal/domain/instance_logs.go and internal/modelgateway/native/errors.go).
		regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{12,}|sk-ant-[A-Za-z0-9_-]{12,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{20,}|hf_[A-Za-z0-9]{30,}|npm_[A-Za-z0-9]{36}|xox[baprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|ASIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{20,}|ya29\.[A-Za-z0-9._-]{16,}|og-ph-[0-9a-f]{16,}|ogps2\.[A-Za-z0-9._-]{12,}|ogvk\.[A-Za-z0-9._-]{12,}|og(?:t|r|i|n|s|sa|v)_[A-Za-z0-9_-]{12,})\b`),
		regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`),
		regexp.MustCompile(`(?i)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
		// Reject ANY RFC 3986 URI scheme ([a-z][a-z0-9+.-]*://, any length >= 1) carrying userinfo before host
		// (covers http/https, postgresql/postgres, redis, 1-char and >20-char schemes, and RFC 3986 userinfo chars like `'`).
		regexp.MustCompile(`(?i)(?:^|[^a-z0-9+.-])[a-z][a-z0-9+.-]*://[^/\s?#"<>]*@`),
	}
	// R25 P1-04: Match trigger prefixes for Bearer/Basic and sensitive key[:=] assignments, then parse
	// the entire contiguous composite value with quote-aware state (`scanCompositeTokenValue`) so quoted
	// suffixes with commas/delimiters (e.g. `***"FAKE,rest"`) and truncated unclosed quotes are caught cleanly.
	authSchemePrefixRe = regexp.MustCompile(`(?i)\b(?:Bearer|Basic)\s+`)
	// Matches exact platform credential names, delimited compound keys, AND undelimited env-var / camelCase credential names
	// (e.g. PGPASSWORD, MYSQL_PWD, dbPassword, apiToken, clientSecret, awsSecretAccessKey, signingKey, authHeader, oauth2-bearer)
	// while keeping bare `signature` delimited (plus explicit auth/webhook/hmac prefixes) so benign `functionSignature` does not false-positive.
	sensitiveKeyCore        = `(?:og_ticket|og_gw|og_pv|__host-[a-z0-9_.-]+|_authtoken|x-[a-z0-9-]+-key|x[_-]?opengent[_-]?authorization|x[_-]?opengent[_-]?proxy[_-]?token|x[_-]?opengent[_-]?signature|[a-z0-9_.-]*(?:password|passwd|passphrase|secret|secret[_-]?key|secret[_-]?id|secret[_-]?access[_-]?key|access[_-]?key|management[_-]?key|signing[_-]?key|master[_-]?key|encryption[_-]?key|data[_-]?key|api[_-]?key|private[_-]?key|(?:auth|session|client|app|webhook|license|ssh|gpg|tls|ssl|hmac|aes|rsa|oauth|jwt|service|admin|root|db|pg|redis|vault|kms)[_-]?key|access[_-]?token|auth[_-]?token|api[_-]?token|security[_-]?token|session[_-]?token|proxy[_-]?token|refresh[_-]?token|id[_-]?token|bearer[_-]?token|oauth2[_-]?bearer|client[_-]?secret|pairing[_-]?credential|pairing[_-]?code|code[_-]?verifier|credential|token|authorization|auth[_-]?header|(?:hmac|webhook|request|auth|api|oauth|jwt|aws|s3|stripe|github|gitlab|slack|opengent)[_-]?signature(?:[_-][a-z0-9]+)?|(?:mysql|pg|postgres|db|database|redis|mongo|smtp|ldap|ftp|ssh|proxy|auth|user|admin|root|client|app|service|server|vault|keystore|truststore)[_-]?pwd)|(?:[a-z0-9_.-]*[_.-])?signature(?:[_-][a-z0-9]+)?)`
	kvSecretPrefixRe        = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_.-]|["'])(?:` + sensitiveKeyCore + `)["']?\s*[:=]\s*`)
	safeCLIFlagToken        = regexp.MustCompile(`^(?:-|--[a-z][a-z0-9_-]*|-[a-zA-Z])$`)
	uriSchemePrefixRe       = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*://`)
	numericPairRe           = regexp.MustCompile(`^[0-9]+:[0-9]+$`)
	yamlBlockScalarHeaderRe = regexp.MustCompile(`^[|>][+-]?[1-9]?[+-]?(?:\s+#.*)?$`)
	strictRFC3339Re         = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}[Tt][0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,9})?(?:[Zz]|([+-])([0-9]{2}):([0-9]{2}))$`)
	queryParamSecretRegexp  = regexp.MustCompile(`(?i)[?&](?:` + sensitiveKeyCore + `|key|sig|auth)=([^&\s"<>]+)`)
	sensitiveKeyNamePattern = regexp.MustCompile(`(?i)^` + sensitiveKeyCore + `$`)
	sensitiveQueryKeyRegexp = regexp.MustCompile(`(?i)^(?:` + sensitiveKeyCore + `|key|sig|auth)$`)
	safeRedactionCore       = `(?:\*{3,}|x{4,}|redacted|\[redacted\]|<redacted>|\\u003credacted\\u003e|<secret>|\\u003csecret\\u003e|<token>|\\u003ctoken\\u003e|\$\{[A-Z0-9_]+\})`
	safeRedactionValue      = regexp.MustCompile(`(?i)^(?:(?:Bearer|Basic)\s+)?(?:` + safeRedactionCore + `|"` + safeRedactionCore + `"|'` + safeRedactionCore + `')$`)
	threadProjectPrefixRe   = regexp.MustCompile(`^thread:project:([^:]+):(.+)$`)
	pullPathRe              = regexp.MustCompile(`^/[^/\s]+/[^/\s]+/pull/[1-9][0-9]*/?$`)
	commitPathRe            = regexp.MustCompile(`^/[^/\s]+/[^/\s]+/commit/[0-9a-fA-F]{7,40}/?$`)
	issuePathRe             = regexp.MustCompile(`^/[^/\s]+/[^/\s]+/issues/[1-9][0-9]*/?$`)
	yamlErrLineRe           = regexp.MustCompile(`yaml: line ([0-9]+):`)
)

// Frozen V1 historical scorer definitions (decoupled from future .factory/scorers/*/scorer.md edits).
type frozenV1Spec struct {
	slug                  string
	version               int
	passingScore          float64
	labels                map[string]float64
	excludeFromApplicable []string
}

var frozenV1Scorers = map[string]frozenV1Spec{
	"efficiency": {
		slug:         "efficiency",
		version:      1,
		passingScore: 0.5,
		labels: map[string]float64{
			"highly_efficient":   1.0,
			"mostly_efficient":   0.8,
			"mostly_inefficient": 0.4,
			"highly_inefficient": 0.2,
		},
	},
	"test-quality": {
		slug:         "test-quality",
		version:      1,
		passingScore: 0.5,
		labels: map[string]float64{
			"well_tested":                 1.0,
			"insufficient_evidence":       0.5,
			"surplus_tests":               0.4,
			"missing_or_partial_coverage": 0.2,
		},
		excludeFromApplicable: []string{"insufficient_evidence"},
	},
}

type LedgerEvent struct {
	SchemaVersion     int                    `json:"schemaVersion"`
	Event             string                 `json:"event"`
	EventID           string                 `json:"eventId"`
	RecordedAt        string                 `json:"recordedAt"`
	ProjectID         string                 `json:"projectId"`
	Source            string                 `json:"source,omitempty"`
	SupersedesEventID string                 `json:"supersedesEventId,omitempty"`
	Task              *LedgerTaskRef         `json:"task,omitempty"`
	Factory           *LedgerFactoryMeta     `json:"factory,omitempty"`
	Scores            map[string]LedgerScore `json:"scores,omitempty"`
	Signals           *LedgerSignals         `json:"signals,omitempty"`
	EvidenceComplete  *bool                  `json:"evidenceComplete,omitempty"`
	DismissReason     string                 `json:"dismissReason,omitempty"`
	Finding           *LedgerFinding         `json:"finding,omitempty"`
}

type LedgerTaskRef struct {
	RootThreadID string `json:"rootThreadId"`
	RunID        string `json:"runId"`
	Kind         string `json:"kind,omitempty"`
	FinishedAt   string `json:"finishedAt,omitempty"`
	Status       string `json:"status"`
}

type LedgerFactoryMeta struct {
	Revision    string `json:"revision,omitempty"`
	Digest      string `json:"digest,omitempty"`
	JudgeDriver string `json:"judgeDriver,omitempty"`
	JudgeModel  string `json:"judgeModel,omitempty"`
}

type LedgerScore struct {
	Version      int      `json:"version"`
	RubricDigest string   `json:"rubricDigest"`
	Label        string   `json:"label"`
	Score        float64  `json:"score"`
	PassingScore float64  `json:"passingScore"`
	Passed       bool     `json:"passed"`
	Applicable   bool     `json:"applicable"`
	Category     string   `json:"category"`
	EvidenceRefs []string `json:"evidenceRefs,omitempty"`
	Summary      string   `json:"summary,omitempty"`
}

type LedgerSignals struct {
	ToolFailures     int `json:"toolFailures,omitempty"`
	AvoidableRetries int `json:"avoidableRetries,omitempty"`
	FullSuiteReruns  int `json:"fullSuiteReruns,omitempty"`
	UserCorrections  int `json:"userCorrections,omitempty"`
}

type LedgerFinding struct {
	Category   string   `json:"category,omitempty"`
	Categories []string `json:"categories,omitempty"`
	TaskKeys   []string `json:"taskKeys,omitempty"`
	RefType    string   `json:"refType,omitempty"`
	RefURL     string   `json:"refUrl,omitempty"`
	MergedAt   string   `json:"mergedAt,omitempty"`
	Note       string   `json:"note,omitempty"`
}

type JudgeInput struct {
	ProjectID           string                    `json:"projectId"`
	RecordedAt          string                    `json:"recordedAt,omitempty"`
	RootThreadID        string                    `json:"rootThreadId"`
	RunID               string                    `json:"runId"`
	TaskFinishedAt      string                    `json:"taskFinishedAt,omitempty"`
	Kind                string                    `json:"kind,omitempty"`
	Status              string                    `json:"status"`
	Supersede           bool                      `json:"supersede,omitempty"`
	EvidenceComplete    *bool                     `json:"evidenceComplete,omitempty"`
	DismissReason       string                    `json:"dismissReason,omitempty"`
	RemainingBudget     *int                      `json:"remainingBudget,omitempty"`
	CycleBaselineEvents *int                      `json:"cycleBaselineEvents,omitempty"`
	Signals             *LedgerSignals            `json:"signals,omitempty"`
	Judgments           map[string]JudgeScoreItem `json:"judgments"`
}

type JudgeScoreItem struct {
	Label        string   `json:"label"`
	Category     string   `json:"category"`
	EvidenceRefs []string `json:"evidenceRefs,omitempty"`
	Summary      string   `json:"summary,omitempty"`
}

type FindingInput struct {
	ProjectID  string        `json:"projectId"`
	RecordedAt string        `json:"recordedAt,omitempty"`
	MergedAt   string        `json:"mergedAt,omitempty"`
	Event      string        `json:"event"`
	Finding    LedgerFinding `json:"finding"`
}

type LedgerStateV2 struct {
	SchemaVersion         int                         `json:"schemaVersion"`
	RebuiltAt             string                      `json:"rebuiltAt"`
	ProjectID             string                      `json:"projectId,omitempty"`
	TotalEvents           int                         `json:"totalEvents"`
	LedgerEventsTotal     int                         `json:"ledgerEventsTotal"`
	LedgerScoredEvents    int                         `json:"ledgerScoredEvents"`
	ScoredEventsByProject map[string]int              `json:"-"`
	CorruptLines          int                         `json:"corruptLines"`
	TotalTasksScored      int                         `json:"totalTasksScored"`
	NewTasksDelta         int                         `json:"newTasksDelta,omitempty"`
	CycleNewTasks         *int                        `json:"cycleNewTasks,omitempty"`
	CycleNewTaskKeys      *[]string                   `json:"cycleNewTaskKeys,omitempty"`
	EffectiveTasksDelta   int                         `json:"effectiveTasksDelta,omitempty"`
	ScoredOpsDelta        int                         `json:"scoredOpsDelta,omitempty"`
	LastTaskKey           string                      `json:"-"`
	EvidencePending       []string                    `json:"evidencePending,omitempty"`
	DismissedTasks        map[string]string           `json:"dismissedTasks,omitempty"`
	TaskFinishedAt        map[string]string           `json:"taskFinishedAt,omitempty"`
	LegacyCutoffs         map[string]string           `json:"legacyCutoffs,omitempty"`
	ScoredSnapshots       map[string][]string         `json:"scoredSnapshots"`
	ScoredThreads         map[string]string           `json:"scoredThreads"`
	Metrics               map[string]ScorerMetrics    `json:"metrics"`
	Windows               WindowComparison            `json:"windows"`
	Findings              map[string]FindingState     `json:"findings"`
	Gate                  SelfImprovementGateDecision `json:"gate"`
	LastImprovementRef    string                      `json:"lastImprovementRef,omitempty"`
}

type ScorerMetrics struct {
	Total              int     `json:"total"`
	RawPassed          int     `json:"rawPassed"`
	RawPassRate        float64 `json:"rawPassRate"`
	ApplicableTotal    int     `json:"applicableTotal"`
	ApplicablePassed   int     `json:"applicablePassed"`
	HasApplicable      bool    `json:"hasApplicable"`
	ApplicablePassRate float64 `json:"applicablePassRate"`
	MeanScore          float64 `json:"meanScore"`
	ApplicableMean     float64 `json:"applicableMean"`
}

type WindowComparison struct {
	WindowSize          int                      `json:"windowSize"`
	TotalTasks          int                      `json:"totalTasks"`
	InsufficientSamples bool                     `json:"insufficientSamples"`
	Latest              map[string]ScorerMetrics `json:"latest"`
	Previous            map[string]ScorerMetrics `json:"previous"`
}

type FindingState struct {
	ProjectID        string   `json:"projectId,omitempty"`
	Category         string   `json:"category"`
	Status           string   `json:"status"` // observed | proposed | pr_open | monitoring | verified | reopened
	UniqueTaskKeys   []string `json:"uniqueTaskKeys"`
	UnresolvedCount  int      `json:"unresolvedCount"`
	PostMergeTasks   int      `json:"postMergeTasks,omitempty"`
	LatestMergedAt   string   `json:"latestMergedAt,omitempty"`
	ActiveRefType    string   `json:"activeRefType,omitempty"`
	ActiveRefURL     string   `json:"activeRefUrl,omitempty"`
	OpenRefs         []string `json:"openRefs,omitempty"`
	MergedRefs       []string `json:"mergedRefs,omitempty"`
	EverMergedRefs   []string `json:"everMergedRefs,omitempty"`
	LastTransitionAt string   `json:"lastTransitionAt,omitempty"`
}

type SelfImprovementGateDecision struct {
	Mode                  string   `json:"mode"`
	ThresholdMet          bool     `json:"thresholdMet"`
	ProposalAllowed       bool     `json:"proposalAllowed"`
	Triggered             bool     `json:"triggered"`
	TriggerReason         string   `json:"triggerReason"`
	BlockedReason         string   `json:"blockedReason,omitempty"`
	SameCauseMin          int      `json:"sameCauseMin"`
	UnresolvedTasksMin    int      `json:"unresolvedTasksMin"`
	CommonCauseMin        int      `json:"commonCauseMin"`
	UnresolvedUniqueTasks int      `json:"unresolvedUniqueTasks"`
	EligibleCategories    []string `json:"eligibleCategories,omitempty"`
	CoveredByActivePR     []string `json:"coveredByActivePr,omitempty"`
	ObservationPool       []string `json:"observationPool,omitempty"`
}

type v1ScoreRecord struct {
	Timestamp   string `json:"timestamp"`
	ProjectID   string `json:"projectId"`
	ThreadID    string `json:"threadId"`
	Link        string `json:"link"`
	Title       string `json:"title"`
	Efficiency  v1Dim  `json:"efficiency"`
	TestQuality v1Dim  `json:"testQuality"`
	Resolved    bool   `json:"resolved"`
	PRURL       string `json:"prUrl"`
}

type v1Dim struct {
	Label    string   `json:"label"`
	Score    *float64 `json:"score"`
	Category string   `json:"category"`
	Reason   string   `json:"reason"`
}

func marshalJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func marshalJSONIndentNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func parseTimestamp(s string) (time.Time, error) {
	trimmed := strings.TrimSpace(s)
	m := strictRFC3339Re.FindStringSubmatch(trimmed)
	if m == nil {
		return time.Time{}, errors.New("invalid RFC3339 timestamp")
	}
	if m[2] != "" {
		hh, err1 := strconv.Atoi(m[2])
		mm, err2 := strconv.Atoi(m[3])
		if err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
			return time.Time{}, errors.New("invalid RFC3339 timezone offset")
		}
	}
	return time.Parse(time.RFC3339Nano, trimmed)
}

func validateThreadIDCanonical(field, rawID string) error {
	if err := validateIdentityComponent(field, rawID, true); err != nil {
		return err
	}
	trimmed := strings.TrimSpace(rawID)
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "thread:project:") {
		if !strings.HasPrefix(trimmed, "thread:project:") {
			return fmt.Errorf("%s has non-canonical thread:project prefix casing", field)
		}
		m := threadProjectPrefixRe.FindStringSubmatch(trimmed)
		if len(m) != 3 || strings.TrimSpace(m[1]) == "" || strings.TrimSpace(m[2]) == "" ||
			m[1] != strings.TrimSpace(m[1]) || m[2] != strings.TrimSpace(m[2]) {
			return fmt.Errorf("%s has malformed thread:project prefix", field)
		}
		if strings.Contains(strings.ToLower(m[2]), "thread:project:") || embeddedThreadProject(m[2]) != "" {
			return fmt.Errorf("%s contains nested non-canonical thread:project prefix", field)
		}
	}
	return nil
}

func canonicalThreadID(threadID string) string {
	trimmed := strings.TrimSpace(threadID)
	if m := threadProjectPrefixRe.FindStringSubmatch(trimmed); len(m) == 3 {
		return m[2]
	}
	return trimmed
}

func embeddedThreadProject(threadID string) string {
	trimmed := strings.TrimSpace(threadID)
	if m := threadProjectPrefixRe.FindStringSubmatch(trimmed); len(m) == 3 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// canonicalRefURL normalizes remediation URLs (scheme/host lowercase, numeric port normalization
// stripping default :443/:0443, percent-encoded path decoded, query/fragment/trailing-slash stripped,
// forge path canonicalized) so URL variants share ONE canonical identity across write and replay (P1-B).
func canonicalRefURL(raw string) string {
	u := strings.TrimSpace(raw)
	if u == "" {
		return ""
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return strings.TrimRight(u, "/")
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	hostname := strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
	port := parsed.Port()
	if port != "" {
		if p, perr := strconv.Atoi(port); perr == nil && p >= 1 && p <= 65535 {
			if (parsed.Scheme == "https" && p == 443) || (parsed.Scheme == "http" && p == 80) {
				parsed.Host = hostname
			} else {
				parsed.Host = net.JoinHostPort(hostname, strconv.Itoa(p))
			}
		} else {
			parsed.Host = net.JoinHostPort(hostname, port)
		}
	} else {
		parsed.Host = hostname
	}
	parsed.RawPath = ""
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.Fragment = ""
	parsed.RawFragment = ""
	cleanPath := strings.TrimRight(parsed.Path, "/")
	if pullPathRe.MatchString(cleanPath) || commitPathRe.MatchString(cleanPath) {
		parts := strings.Split(cleanPath, "/")
		if len(parts) == 5 {
			parts[1] = strings.ToLower(parts[1])
			parts[2] = strings.ToLower(parts[2])
			parts[3] = strings.ToLower(parts[3])
			parts[4] = strings.ToLower(parts[4])
			cleanPath = strings.Join(parts, "/")
		}
	}
	parsed.Path = cleanPath
	return parsed.String()
}

func splitCommitRefURL(canon string) (prefix, sha string, ok bool) {
	parsed, err := url.Parse(canon)
	if err != nil || !commitPathRe.MatchString(parsed.Path) {
		return "", "", false
	}
	idx := strings.LastIndex(canon, "/")
	if idx <= 0 || idx >= len(canon)-1 {
		return "", "", false
	}
	return canon[:idx+1], strings.ToLower(canon[idx+1:]), true
}

// sameCanonicalRef treats canonical URL equality AND same-repo Git commit long/short SHA
// prefix overlap as identical remediation identity across write, migration, and replay (P1-B).
func sameCanonicalRef(a, b string) bool {
	ca, cb := canonicalRefURL(a), canonicalRefURL(b)
	if ca == "" || cb == "" {
		return ca == cb
	}
	if ca == cb {
		return true
	}
	if pA, sA, okA := splitCommitRefURL(ca); okA {
		if pB, sB, okB := splitCommitRefURL(cb); okB && pA == pB {
			return strings.HasPrefix(sA, sB) || strings.HasPrefix(sB, sA)
		}
	}
	return false
}

type refMatchKind int

const (
	refNoMatch refMatchKind = iota
	refUniqueMatch
	refAmbiguous
)

// resolveRefInSet distinguishes no-match, unique-match, and ambiguous short commit SHA across
// write validation, disk replay integrity, and state projection (P1-B).
func resolveRefInSet(refs []string, target string) (string, refMatchKind) {
	canon := canonicalRefURL(target)
	if canon == "" {
		return "", refNoMatch
	}
	for _, r := range refs {
		if r == canon {
			return r, refUniqueMatch
		}
	}
	var matched string
	count := 0
	for _, r := range refs {
		if r != "" && sameCanonicalRef(r, canon) {
			matched = r
			count++
		}
	}
	switch count {
	case 0:
		return "", refNoMatch
	case 1:
		return matched, refUniqueMatch
	default:
		return "", refAmbiguous
	}
}

func containsCanonicalRef(list []string, target string) bool {
	_, kind := resolveRefInSet(list, target)
	return kind != refNoMatch
}

// hasAmbiguousCommitPrefix checks whether adding extraRef to existingRefs causes ANY short commit
// SHA in the combined set to match >= 2 distinct maximal commit SHAs in the same repo (covers BOTH
// long-before-short AND short-before-long orderings!).
func hasAmbiguousCommitPrefix(existingRefs []string, extraRef string) bool {
	byPrefix := map[string]map[string]bool{}
	add := func(u string) {
		if u == "" {
			return
		}
		if prefix, sha, ok := splitCommitRefURL(canonicalRefURL(u)); ok {
			if byPrefix[prefix] == nil {
				byPrefix[prefix] = map[string]bool{}
			}
			byPrefix[prefix][sha] = true
		}
	}
	for _, r := range existingRefs {
		add(r)
	}
	add(extraRef)
	for _, shaMap := range byPrefix {
		if len(shaMap) < 2 {
			continue
		}
		shas := sortedKeys(shaMap)
		slices.SortFunc(shas, func(a, b string) int {
			if len(a) != len(b) {
				return len(b) - len(a)
			}
			return strings.Compare(a, b)
		})
		var maximal []string
		for _, s := range shas {
			covered := false
			for _, m := range maximal {
				if strings.HasPrefix(m, s) {
					covered = true
					break
				}
			}
			if !covered {
				maximal = append(maximal, s)
			}
		}
		if len(maximal) < 2 {
			continue
		}
		for _, s := range shas {
			matches := 0
			for _, m := range maximal {
				if strings.HasPrefix(m, s) {
					matches++
					if matches > 1 {
						return true
					}
				}
			}
		}
	}
	return false
}

func normalizeFindingCategories(f *LedgerFinding) ([]string, error) {
	if f == nil {
		return nil, errors.New("finding payload is required")
	}
	seen := map[string]bool{}
	var out []string
	add := func(raw string) error {
		c := strings.TrimSpace(raw)
		if c == "" {
			return errors.New("finding category must not be empty")
		}
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
		return nil
	}
	if f.Category != "" {
		if err := add(f.Category); err != nil {
			return nil, err
		}
	}
	for _, raw := range f.Categories {
		if err := add(raw); err != nil {
			return nil, err
		}
	}
	slices.Sort(out)
	if len(out) == 0 {
		return nil, errors.New("finding must specify category or categories")
	}
	return out, nil
}

func validateIdentityComponent(field, val string, required bool) error {
	v := strings.TrimSpace(val)
	if v == "" {
		if required {
			return fmt.Errorf("%s is required", field)
		}
		return nil
	}
	if strings.ContainsRune(v, '|') {
		return fmt.Errorf("%s must not contain reserved delimiter '|'", field)
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s must not contain control characters", field)
		}
	}
	return nil
}

func taskKeyFor(projectID, rootThreadID, runID string) string {
	return fmt.Sprintf("%s|%s|%s", strings.TrimSpace(projectID), canonicalThreadID(rootThreadID), strings.TrimSpace(runID))
}

func legacyCutoffKey(projectID, rootThreadID string) string {
	return fmt.Sprintf("%s|%s", strings.TrimSpace(projectID), canonicalThreadID(rootThreadID))
}

func expandHome(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		if p == "~" {
			return home, nil
		}
		return filepath.Join(home, p[2:]), nil
	}
	return filepath.Clean(p), nil
}

func validateLedgerDirSafe(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("ledger directory must not be empty")
	}
	if checkNoSecrets(dir) != nil {
		return errors.New("ledger directory rejected: path matched secret pattern")
	}
	cleaned := filepath.Clean(dir)
	for _, seg := range strings.Split(filepath.ToSlash(cleaned), "/") {
		if seg != "" && checkNoSecrets(seg) != nil {
			return errors.New("ledger directory rejected: path component matched secret pattern")
		}
	}
	// P2-09: Verify joining a child backup filename cannot convert a masked dir segment (e.g. KEY=[REDACTED])
	// into a secret-matching path, ensuring dry-run and real migration agree before touching disk.
	if checkNoSecrets(filepath.Join(cleaned, "opengent-scores.v1.backup-00000000.jsonl")) != nil {
		return errors.New("ledger directory rejected: child backup path matched secret pattern")
	}
	return nil
}

func ensureLedgerDir(dir string) error {
	if err := validateLedgerDirSafe(dir); err != nil {
		return err
	}
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("ledger dir %s must be a real directory (not a symlink or file)", dir)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat ledger dir %s: %w", dir, err)
	}
	if err := os.MkdirAll(dir, ledgerDirPerm); err != nil {
		return fmt.Errorf("create ledger dir %s: %w", dir, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("lstat ledger dir %s: %w", dir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("ledger dir %s must be a real directory (not a symlink)", dir)
	}
	if err := os.Chmod(dir, ledgerDirPerm); err != nil {
		return fmt.Errorf("chmod ledger dir %s to 0700: %w", dir, err)
	}
	return nil
}

func openLedgerRoot(dir string, create bool) (*os.Root, error) {
	if err := validateLedgerDirSafe(dir); err != nil {
		return nil, err
	}
	if create {
		if err := ensureLedgerDir(dir); err != nil {
			return nil, err
		}
	} else {
		info, err := os.Lstat(dir)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, fmt.Errorf("ledger dir %s must be a real directory (not a symlink)", dir)
		}
	}
	return os.OpenRoot(dir)
}

func ensureNotSymlinkInRoot(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("ledger file %q must be a regular non-symlink file", name)
	}
	return nil
}

// validateOpenedFileSingleLink verifies on an already-opened FD (zero TOCTOU) that the file is a regular file
// with nlink == 1 so writable ledger files and V1 backups can never alias external or source files via hard links (R25 P2-06).
func validateOpenedFileSingleLink(f *os.File, label string) (*syscall.Stat_t, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", label, err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("ledger file %q must be a regular file", label)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || sys == nil {
		return nil, fmt.Errorf("inspect inode metadata for %s: unsupported stat type", label)
	}
	if uint64(sys.Nlink) > 1 {
		return nil, fmt.Errorf("ledger file %q must not have multiple hard links (nlink=%d)", label, sys.Nlink)
	}
	return sys, nil
}

func validateExistingFileSingleLinkInRoot(root *os.Root, name string) error {
	if err := ensureNotSymlinkInRoot(root, name); err != nil {
		return err
	}
	f, err := root.Open(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open %s for link check: %w", name, err)
	}
	defer func() { _ = f.Close() }()
	_, err = validateOpenedFileSingleLink(f, name)
	return err
}

// schemaValidLiveTaskStatuses matches the backward-compatible non-legacy live task status contract
// defined in opengent.schema.json (used when replaying historical events from older factory digests).
var schemaValidLiveTaskStatuses = map[string]bool{
	"completed":   true,
	"failed":      true,
	"interrupted": true,
	"cancelled":   true,
	"rolled_back": true,
}

func allowedLiveTaskStatuses(loaded *LoadedFactory) map[string]bool {
	allowed := map[string]bool{"completed": true, "failed": true, "interrupted": true}
	if loaded != nil && loaded.Manifest.XOpengent != nil && len(loaded.Manifest.XOpengent.SelfImprovement.Statuses) > 0 {
		allowed = map[string]bool{}
		for _, s := range loaded.Manifest.XOpengent.SelfImprovement.Statuses {
			if tr := strings.TrimSpace(s); tr != "" {
				allowed[tr] = true
			}
		}
	}
	return allowed
}

func withLedgerLock(dir string, fn func(root *os.Root) error) error {
	root, err := openLedgerRoot(dir, true)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	if err := ensureNotSymlinkInRoot(root, lockFileName); err != nil {
		return err
	}
	f, err := root.OpenFile(lockFileName, os.O_CREATE|os.O_RDWR, ledgerFilePerm)
	if err != nil {
		return fmt.Errorf("open lock file: %w", err)
	}
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}()
	if _, err := validateOpenedFileSingleLink(f, lockFileName); err != nil {
		return err
	}
	if err := f.Chmod(ledgerFilePerm); err != nil {
		return fmt.Errorf("chmod lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("acquire flock on %s: %w", lockFileName, err)
	}
	return fn(root)
}

func checkNoSecrets(s string) error {
	budget := maxSecretScanOps
	return checkNoSecretsDepthBudget(s, 0, &budget)
}

func hasURIWithUserinfo(s string) bool {
	if !strings.Contains(s, "://") || !strings.Contains(s, "@") {
		return false
	}
	trimmed := strings.TrimSpace(s)
	if u, err := url.Parse(trimmed); err == nil && u.Scheme != "" && u.User != nil {
		return true
	}
	for _, tok := range strings.Fields(s) {
		if !strings.Contains(tok, "://") || !strings.Contains(tok, "@") {
			continue
		}
		cand := strings.Trim(tok, `"'()[]{}<>,;`)
		if u, err := url.Parse(cand); err == nil && u.Scheme != "" && u.User != nil {
			return true
		}
	}
	return false
}

func consumeScanBudget(budget *int) error {
	if budget == nil {
		return nil
	}
	*budget--
	if *budget < 0 {
		return errors.New("payload rejected: secret inspection work limit exceeded")
	}
	return nil
}

func checkDecodedQueryStringSecrets(rawQuery string, depth int, budget *int) error {
	if rawQuery == "" {
		return nil
	}
	if depth > maxSecretScanDepth {
		return errors.New("payload rejected: query nesting depth exceeds secret inspection limit")
	}
	if err := consumeScanBudget(budget); err != nil {
		return err
	}
	vals, err := url.ParseQuery(rawQuery)
	if err != nil {
		for _, part := range strings.Split(rawQuery, "&") {
			k, v, hasEq := strings.Cut(part, "=")
			if !hasEq {
				continue
			}
			dk, err1 := url.QueryUnescape(k)
			if err1 != nil {
				dk = k
			}
			dv, err2 := url.QueryUnescape(v)
			if err2 != nil {
				dv = v
			}
			if sensitiveQueryKeyRegexp.MatchString(strings.TrimSpace(dk)) {
				tv := strings.TrimSpace(dv)
				if tv != "" && !safeRedactionValue.MatchString(tv) {
					return errors.New("payload rejected: matched credential query parameter")
				}
			}
			if serr := checkNoSecretsDepthBudget(dk, depth+1, budget); serr != nil {
				return serr
			}
			if serr := checkNoSecretsDepthBudget(dv, depth+1, budget); serr != nil {
				return serr
			}
		}
		return nil
	}
	for k, list := range vals {
		sensitive := sensitiveQueryKeyRegexp.MatchString(strings.TrimSpace(k))
		if serr := checkNoSecretsDepthBudget(k, depth+1, budget); serr != nil {
			return serr
		}
		for _, v := range list {
			tv := strings.TrimSpace(v)
			if sensitive && tv != "" && !safeRedactionValue.MatchString(tv) {
				return errors.New("payload rejected: matched credential query parameter")
			}
			if serr := checkNoSecretsDepthBudget(v, depth+1, budget); serr != nil {
				return serr
			}
		}
	}
	return nil
}

func trimUnmatchedClosingWrappers(seg string) string {
	for len(seg) > 0 {
		last := seg[len(seg)-1]
		switch last {
		case ')':
			if strings.Count(seg, ")") > strings.Count(seg, "(") {
				seg = seg[:len(seg)-1]
				continue
			}
		case ']':
			if strings.Count(seg, "]") > strings.Count(seg, "[") {
				seg = seg[:len(seg)-1]
				continue
			}
		case '}':
			if strings.Count(seg, "}") > strings.Count(seg, "{") {
				seg = seg[:len(seg)-1]
				continue
			}
		case '\'':
			if strings.Count(seg, "'")%2 == 1 {
				seg = seg[:len(seg)-1]
				continue
			}
		case ',', ';':
			seg = seg[:len(seg)-1]
			continue
		}
		break
	}
	return seg
}

func checkURLQuerySecrets(s string, depth int, budget *int) error {
	if !strings.Contains(s, "?") && !strings.Contains(s, "#") {
		return nil
	}
	if depth > maxSecretScanDepth {
		return errors.New("payload rejected: query nesting depth exceeds secret inspection limit")
	}
	extractSeg := func(start int, stopChars string) (string, int) {
		end := start
		for end < len(s) {
			if strings.ContainsRune(stopChars, rune(s[end])) {
				break
			}
			end++
		}
		return trimUnmatchedClosingWrappers(s[start:end]), end
	}
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '?':
			// Keep RFC 3986 sub-delims including apostrophes (O'Connor) and balanced ()/[]/{},
			// and advance i to end-1 so nested queries are parsed ONCE (O(d) linear, never O(2^d)!).
			q, end := extractSeg(i+1, " \t\r\n#\"<>")
			if strings.Contains(q, "=") {
				if err := checkDecodedQueryStringSecrets(q, depth, budget); err != nil {
					return err
				}
			}
			if end > i {
				i = end - 1
			}
		case '#':
			frag, end := extractSeg(i+1, " \t\r\n\"<>")
			if routePart, queryPart, hasQ := strings.Cut(frag, "?"); hasQ {
				if strings.Contains(routePart, "=") {
					if err := checkDecodedQueryStringSecrets(routePart, depth, budget); err != nil {
						return err
					}
				}
				if strings.Contains(queryPart, "=") {
					if err := checkDecodedQueryStringSecrets(queryPart, depth, budget); err != nil {
						return err
					}
				}
			} else if strings.Contains(frag, "=") {
				if err := checkDecodedQueryStringSecrets(frag, depth, budget); err != nil {
					return err
				}
			}
			if end > i {
				i = end - 1
			}
		}
	}
	return nil
}

// canonicalFoldKey maps every rune to the minimum rune in its unicode.SimpleFold equivalence class,
// matching Go encoding/json's exact strings.EqualFold struct field matching (including \u017f <-> s).
func canonicalFoldKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		minR := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < minR {
				minR = f
			}
		}
		b.WriteRune(minR)
	}
	return b.String()
}

// validateJSONNoDuplicateKeys checks raw JSON for EqualFold-colliding object keys (e.g. projectId/projectID
// or timestamp/time\u017ftamp) without rejecting secret-bearing titles that select-candidates sanitizes.
func validateJSONNoDuplicateKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := walkJSONNoDuplicateKeys(dec, 0); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("invalid trailing JSON tokens")
	}
	return nil
}

func walkJSONNoDuplicateKeys(dec *json.Decoder, depth int) error {
	if depth > maxSecretScanDepth {
		return errors.New("JSON nesting depth exceeds limit")
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			seenFold := map[string]bool{}
			for dec.More() {
				keyTok, kerr := dec.Token()
				if kerr != nil {
					return kerr
				}
				key, ok := keyTok.(string)
				if !ok {
					return errors.New("expected JSON object key string")
				}
				fk := canonicalFoldKey(key)
				if seenFold[fk] {
					return errors.New("duplicate or case-folded JSON object member")
				}
				seenFold[fk] = true
				if verr := walkJSONNoDuplicateKeys(dec, depth+1); verr != nil {
					return verr
				}
			}
			if _, err := dec.Token(); err != nil {
				return err
			}
		case '[':
			for dec.More() {
				if verr := walkJSONNoDuplicateKeys(dec, depth+1); verr != nil {
					return verr
				}
			}
			if _, err := dec.Token(); err != nil {
				return err
			}
		default:
			return errors.New("unexpected JSON delimiter")
		}
	}
	return nil
}

// scanJSONTokensNoSecrets walks every token of a JSON document in wire order without overwriting
// duplicate object keys, enforcing fail-closed recursion depth, work budget, sensitive-key containers,
// and serialized {Name/Key, Value/Raw} credential pairs (e.g. http.Cookie, env vars).
func scanJSONTokensNoSecrets(raw []byte, rejectDuplicateKeys bool, depth int) error {
	budget := maxSecretScanOps
	return scanJSONTokensNoSecretsBudget(raw, rejectDuplicateKeys, depth, &budget)
}

func scanJSONTokensNoSecretsBudget(raw []byte, rejectDuplicateKeys bool, depth int, budget *int) error {
	if depth > maxSecretScanDepth {
		return errors.New("payload rejected: JSON nesting depth exceeds secret inspection limit")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if _, err := scanJSONValue(dec, false, rejectDuplicateKeys, depth, budget); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("invalid trailing JSON tokens")
	}
	return nil
}

type containerSecretSummary struct {
	hasSensitiveName            bool
	hasNonRedactedVal           bool
	isScalarSensitiveFlag       bool
	isScalarUserPassFlag        bool
	isScalarBundledCurlUserFlag bool
	isScalarCurlCmd             bool
	isScalarCurlInlineSecret    bool
	isScalarSafeCLIFlag         bool
	isScalarNonRedactedArg      bool
	isScalarNonRedactedUserPass bool
	isScalarNumericUserPass     bool
}

func unwrapCLITokenDecorations(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	wasQuoted := false
	for len(s) >= 2 {
		if safeRedactionValue.MatchString(s) {
			return s, wasQuoted
		}
		switch {
		case (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\''):
			wasQuoted = true
			s = s[1 : len(s)-1]
		case s[0] == '`' && s[len(s)-1] == '`':
			s = s[1 : len(s)-1]
		case strings.HasPrefix(s, "**") && strings.HasSuffix(s, "**") && len(s) >= 4:
			s = s[2 : len(s)-2]
		case strings.HasPrefix(s, "__") && strings.HasSuffix(s, "__") && len(s) >= 4:
			s = s[2 : len(s)-2]
		case strings.HasPrefix(s, "~~") && strings.HasSuffix(s, "~~") && len(s) >= 4:
			s = s[2 : len(s)-2]
		case s[0] == '*' && s[len(s)-1] == '*':
			s = s[1 : len(s)-1]
		case s[0] == '_' && s[len(s)-1] == '_' && strings.HasPrefix(strings.TrimLeft(s, "_"), "-"):
			s = s[1 : len(s)-1]
		default:
			return strings.TrimSpace(s), wasQuoted
		}
		s = strings.TrimSpace(s)
	}
	return s, wasQuoted
}

func isSensitiveKeyName(s string) bool {
	if s == "" {
		return false
	}
	lower := strings.ToLower(s)
	if !mayContainSensitiveKeyCore(s, lower) {
		return false
	}
	return sensitiveKeyNamePattern.MatchString(s)
}

func isSensitiveCLIFlagToken(tok string) bool {
	clean, _ := unwrapCLITokenDecorations(tok)
	if !strings.HasPrefix(clean, "-") || clean == "-" || clean == "--" || strings.HasPrefix(clean, "---") {
		return false
	}
	body := strings.TrimPrefix(strings.TrimPrefix(clean, "-"), "-")
	if body == "" || strings.Contains(body, "=") {
		return false
	}
	return isSensitiveKeyName(body)
}

func isUserPassCLIFlagName(flagName string) bool {
	f := strings.TrimSpace(flagName)
	if f == "u" || f == "U" {
		return true
	}
	return strings.EqualFold(f, "user") || strings.EqualFold(f, "proxy-user") || strings.EqualFold(f, "proxy_user")
}

func isUserPassCLIFlagToken(tok string) bool {
	clean, _ := unwrapCLITokenDecorations(tok)
	if !strings.HasPrefix(clean, "-") || clean == "-" || clean == "--" || strings.HasPrefix(clean, "---") {
		return false
	}
	body := strings.TrimPrefix(strings.TrimPrefix(clean, "-"), "-")
	if body == "" || strings.Contains(body, "=") {
		return false
	}
	return isUserPassCLIFlagName(body)
}

func isCurlCommandToken(tok string) bool {
	clean, _ := unwrapCLITokenDecorations(tok)
	if clean == "" {
		return false
	}
	base := filepath.Base(clean)
	return strings.EqualFold(base, "curl") || strings.EqualFold(base, "curl.exe")
}

func isCurlShortFlagChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '#'
}

// isBundledCurlUserFlag detects short-flag bundles ending in `u` or `U` (e.g. `-su`, `-sSu`, `-4u`, `-6U`, `-fu`)
// when scanning a `curl` invocation.
func isBundledCurlUserFlag(tok string) bool {
	clean, _ := unwrapCLITokenDecorations(tok)
	if len(clean) < 3 || clean[0] != '-' || clean[1] == '-' {
		return false
	}
	flags := clean[1:]
	if flags[len(flags)-1] != 'u' && flags[len(flags)-1] != 'U' {
		return false
	}
	for i := 0; i < len(flags); i++ {
		if !isCurlShortFlagChar(flags[i]) {
			return false
		}
	}
	return true
}

func isNonRedactedUserPassCredential(raw string, strictNumeric bool) bool {
	clean, _ := unwrapCLITokenDecorations(raw)
	if clean == "" || safeRedactionValue.MatchString(clean) || safeCLIFlagToken.MatchString(clean) {
		return false
	}
	if strings.HasPrefix(clean, "+%") || strictRFC3339Re.MatchString(clean) || uriSchemePrefixRe.MatchString(clean) {
		return false
	}
	_, pass, hasColon := strings.Cut(clean, ":")
	if !hasColon {
		return false
	}
	if !strictNumeric && numericPairRe.MatchString(clean) {
		return false
	}
	passClean, _ := unwrapCLITokenDecorations(pass)
	if passClean == "" || safeRedactionValue.MatchString(passClean) {
		return false
	}
	return true
}

func hasCLIUserCredCue(s, lower string) bool {
	if !strings.Contains(s, "-") || !strings.Contains(s, ":") {
		return false
	}
	return strings.Contains(lower, "-u") || strings.Contains(lower, "user") || strings.Contains(lower, "curl")
}

func checkStandaloneEnvSecret(tok string) error {
	clean, _ := unwrapCLITokenDecorations(tok)
	if clean == "" || strings.HasPrefix(clean, "-") || strings.ContainsAny(clean, " \t\r\n") {
		return nil
	}
	k, v, hasEq := strings.Cut(clean, "=")
	if !hasEq || k == "" || !isSensitiveKeyName(strings.TrimSpace(k)) {
		return nil
	}
	vClean, _ := unwrapCLITokenDecorations(v)
	if vClean != "" && !safeRedactionValue.MatchString(vClean) {
		return errors.New("payload rejected: matched plaintext credential assignment")
	}
	return nil
}

func checkInlineCLIFlagSecret(tok string) error {
	return checkInlineCLIFlagSecretWithContext(tok, false)
}

func checkInlineCLIFlagSecretWithContext(tok string, strictCurl bool) error {
	clean, _ := unwrapCLITokenDecorations(tok)
	if !strings.HasPrefix(clean, "-") || len(clean) < 2 || strings.HasPrefix(clean, "---") {
		return nil
	}
	if strings.HasPrefix(clean, "--") {
		body := clean[2:]
		flagName, val, hasEq := strings.Cut(body, "=")
		if !hasEq {
			return nil
		}
		fn := strings.TrimSpace(flagName)
		if fn == "" {
			return nil
		}
		if isSensitiveKeyName(fn) {
			cleanVal, _ := unwrapCLITokenDecorations(val)
			if cleanVal != "" && !safeRedactionValue.MatchString(cleanVal) {
				return errors.New("payload rejected: matched plaintext CLI credential option")
			}
			return nil
		}
		if isUserPassCLIFlagName(fn) && isNonRedactedUserPassCredential(val, strictCurl) {
			return errors.New("payload rejected: matched plaintext CLI user:password credential option")
		}
		return nil
	}
	// Single-dash options: check named `-flag=val` first (only when flag name has no ':'),
	// then check attached `-u<cred>` / `-U<cred>` (including values containing `=`, e.g. base64 `==`),
	// and when inside a curl invocation check bundled short flags with attached credentials (`-sSualice:PASS`, `-4ualice:PASS`).
	body := clean[1:]
	if flagName, val, hasEq := strings.Cut(body, "="); hasEq {
		fn := strings.TrimSpace(flagName)
		if fn != "" && !strings.Contains(fn, ":") {
			if isSensitiveKeyName(fn) {
				cleanVal, _ := unwrapCLITokenDecorations(val)
				if cleanVal != "" && !safeRedactionValue.MatchString(cleanVal) {
					return errors.New("payload rejected: matched plaintext CLI credential option")
				}
				return nil
			}
			if isUserPassCLIFlagName(fn) {
				if isNonRedactedUserPassCredential(val, strictCurl) {
					return errors.New("payload rejected: matched plaintext CLI user:password credential option")
				}
				return nil
			}
		}
	}
	if len(clean) > 2 && (clean[1] == 'u' || clean[1] == 'U') && strings.Contains(clean[2:], ":") {
		if isNonRedactedUserPassCredential(clean[2:], strictCurl) {
			return errors.New("payload rejected: matched plaintext CLI user:password credential option")
		}
	}
	if strictCurl && len(clean) > 3 && strings.Contains(clean[2:], ":") {
		for idx := 1; idx < len(clean)-1; idx++ {
			c := clean[idx]
			if c == 'u' || c == 'U' {
				rest := clean[idx+1:]
				if rest != "" && isNonRedactedUserPassCredential(rest, true) {
					return errors.New("payload rejected: matched plaintext CLI user:password credential option")
				}
				break
			}
			if !isCurlShortFlagChar(c) {
				break
			}
		}
	}
	return nil
}

func summarizeScalarForContainers(raw string) containerSecretSummary {
	trimmed := strings.TrimSpace(raw)
	clean, _ := unwrapCLITokenDecorations(trimmed)
	nonRedacted := trimmed != "" && !safeRedactionValue.MatchString(trimmed) && !safeRedactionValue.MatchString(clean)
	return containerSecretSummary{
		hasSensitiveName:            isSensitiveKeyName(trimmed),
		hasNonRedactedVal:           nonRedacted,
		isScalarSensitiveFlag:       isSensitiveCLIFlagToken(clean),
		isScalarUserPassFlag:        isUserPassCLIFlagToken(clean),
		isScalarBundledCurlUserFlag: isBundledCurlUserFlag(clean),
		isScalarCurlCmd:             isCurlCommandToken(clean),
		isScalarCurlInlineSecret:    checkInlineCLIFlagSecretWithContext(clean, true) != nil,
		isScalarSafeCLIFlag:         safeCLIFlagToken.MatchString(clean),
		isScalarNonRedactedArg:      clean != "" && !safeRedactionValue.MatchString(clean),
		isScalarNonRedactedUserPass: isNonRedactedUserPassCredential(clean, false),
		isScalarNumericUserPass:     numericPairRe.MatchString(clean),
	}
}

func scanJSONValue(dec *json.Decoder, underSensitiveKey, rejectDuplicateKeys bool, depth int, budget *int) (containerSecretSummary, error) {
	if depth > maxSecretScanDepth {
		return containerSecretSummary{}, errors.New("payload rejected: JSON nesting depth exceeds secret inspection limit")
	}
	if err := consumeScanBudget(budget); err != nil {
		return containerSecretSummary{}, err
	}
	tok, err := dec.Token()
	if err != nil {
		return containerSecretSummary{}, err
	}
	switch v := tok.(type) {
	case json.Delim:
		switch v {
		case '{':
			seenFold := map[string]bool{}
			hasSensitivePairName := false
			hasNonRedactedPairValue := false
			var summary containerSecretSummary
			for dec.More() {
				keyTok, kerr := dec.Token()
				if kerr != nil {
					return containerSecretSummary{}, kerr
				}
				key, ok := keyTok.(string)
				if !ok {
					return containerSecretSummary{}, errors.New("expected JSON object key string")
				}
				foldKey := canonicalFoldKey(key)
				if rejectDuplicateKeys && seenFold[foldKey] {
					return containerSecretSummary{}, errors.New("payload rejected: duplicate JSON object member")
				}
				seenFold[foldKey] = true
				if serr := checkNoSecretsDepthBudget(key, depth+1, budget); serr != nil {
					return containerSecretSummary{}, serr
				}
				trimKey := strings.TrimSpace(key)
				childSensitive := underSensitiveKey || isSensitiveKeyName(trimKey)
				childSum, verr := scanJSONValue(dec, childSensitive, rejectDuplicateKeys, depth+1, budget)
				if verr != nil {
					return containerSecretSummary{}, verr
				}
				if strings.EqualFold(trimKey, "name") || strings.EqualFold(trimKey, "key") {
					if childSum.hasSensitiveName {
						hasSensitivePairName = true
					}
				}
				if strings.EqualFold(trimKey, "value") || strings.EqualFold(trimKey, "raw") {
					if childSum.hasNonRedactedVal {
						hasNonRedactedPairValue = true
					}
				}
				if childSum.hasSensitiveName {
					summary.hasSensitiveName = true
				}
				if childSum.hasNonRedactedVal {
					summary.hasNonRedactedVal = true
				}
			}
			if _, err := dec.Token(); err != nil {
				return containerSecretSummary{}, err
			}
			if hasSensitivePairName && hasNonRedactedPairValue {
				return containerSecretSummary{}, errors.New("payload rejected: sensitive credential pair holds non-redacted value")
			}
			return summary, nil
		case '[':
			var summary containerSecretSummary
			prevWasSensitiveFlag := false
			prevWasUserPassFlag := false
			sawCurlCmd := false
			for dec.More() {
				childSum, verr := scanJSONValue(dec, underSensitiveKey, rejectDuplicateKeys, depth+1, budget)
				if verr != nil {
					return containerSecretSummary{}, verr
				}
				if childSum.isScalarCurlCmd {
					sawCurlCmd = true
				}
				if sawCurlCmd && childSum.isScalarCurlInlineSecret {
					return containerSecretSummary{}, errors.New("payload rejected: matched plaintext CLI user:password credential option in argv sequence")
				}
				if prevWasSensitiveFlag && childSum.isScalarNonRedactedArg && !childSum.isScalarSafeCLIFlag {
					return containerSecretSummary{}, errors.New("payload rejected: matched plaintext CLI credential option in argv sequence")
				}
				if prevWasUserPassFlag && (childSum.isScalarNonRedactedUserPass || (sawCurlCmd && childSum.isScalarNumericUserPass)) {
					return containerSecretSummary{}, errors.New("payload rejected: matched plaintext CLI user:password credential option in argv sequence")
				}
				prevWasSensitiveFlag = childSum.isScalarSensitiveFlag
				prevWasUserPassFlag = childSum.isScalarUserPassFlag || (sawCurlCmd && childSum.isScalarBundledCurlUserFlag)
				if childSum.hasSensitiveName {
					summary.hasSensitiveName = true
				}
				if childSum.hasNonRedactedVal {
					summary.hasNonRedactedVal = true
				}
			}
			if _, err := dec.Token(); err != nil {
				return containerSecretSummary{}, err
			}
			return summary, nil
		default:
			return containerSecretSummary{}, errors.New("unexpected JSON delimiter")
		}
	case string:
		trimmed := strings.TrimSpace(v)
		nonRedacted := trimmed != "" && !safeRedactionValue.MatchString(trimmed)
		if underSensitiveKey && nonRedacted {
			return containerSecretSummary{}, errors.New("payload rejected: sensitive credential key holds non-redacted value")
		}
		if err := checkInlineCLIFlagSecret(v); err != nil {
			return containerSecretSummary{}, err
		}
		if err := checkStandaloneEnvSecret(v); err != nil {
			return containerSecretSummary{}, err
		}
		if serr := checkNoSecretsDepthBudget(v, depth+1, budget); serr != nil {
			return containerSecretSummary{}, serr
		}
		return summarizeScalarForContainers(v), nil
	case json.Number:
		trimmed := strings.TrimSpace(v.String())
		nonRedacted := trimmed != ""
		if underSensitiveKey && nonRedacted {
			return containerSecretSummary{}, errors.New("payload rejected: sensitive credential key holds non-redacted value")
		}
		return containerSecretSummary{hasNonRedactedVal: nonRedacted, isScalarNonRedactedArg: nonRedacted}, nil
	}
	return containerSecretSummary{}, nil
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func mayContainSensitiveKeyCore(s, lower string) bool {
	if !isASCII(s) {
		return true
	}
	return strings.Contains(lower, "key") ||
		strings.Contains(lower, "token") ||
		strings.Contains(lower, "secret") ||
		strings.Contains(lower, "pass") ||
		strings.Contains(lower, "auth") ||
		strings.Contains(lower, "sig") ||
		strings.Contains(lower, "cred") ||
		strings.Contains(lower, "og_") ||
		strings.Contains(lower, "__host-") ||
		strings.Contains(lower, "pairing") ||
		strings.Contains(lower, "verifier") ||
		strings.Contains(lower, "pwd") ||
		strings.Contains(lower, "bearer")
}

func unescapeControlEscapes(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	changed := false
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case 't':
				b.WriteByte('\t')
				i++
				changed = true
				continue
			case 'n':
				b.WriteByte('\n')
				i++
				changed = true
				continue
			case 'r':
				b.WriteByte('\r')
				i++
				changed = true
				continue
			case 'f':
				b.WriteByte('\f')
				i++
				changed = true
				continue
			case 'x':
				if i+3 < len(s) {
					if v, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
						b.WriteByte(byte(v))
						i += 3
						changed = true
						continue
					}
				}
			case 'u':
				if i+5 < len(s) {
					if v, err := strconv.ParseUint(s[i+2:i+6], 16, 16); err == nil {
						b.WriteRune(rune(uint16(v)))
						i += 5
						changed = true
						continue
					}
				}
			}
		}
		b.WriteByte(s[i])
	}
	if !changed {
		return s
	}
	return b.String()
}

func checkNoSecretsDepthBudget(s string, depth int, budget *int) error {
	if s == "" {
		return nil
	}
	if depth > maxSecretScanDepth {
		return errors.New("payload rejected: nesting depth exceeds secret inspection limit")
	}
	if err := consumeScanBudget(budget); err != nil {
		return err
	}
	// If string itself is a valid JSON object/array, walk its raw tokens first so JSON escapes
	// (\u0026, \u0040), arrays/pairs under sensitive keys, deeply nested objects, and duplicate keys are all scanned.
	trimmed := strings.TrimSpace(s)
	if (strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) ||
		(strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]")) {
		var probe any
		if json.Unmarshal([]byte(trimmed), &probe) == nil {
			return scanJSONTokensNoSecretsBudget([]byte(trimmed), false, depth+1, budget)
		}
	}
	// R22 P1-02 & R23 P1-01: Normalize POSIX shell line continuations (`\<newline>`, including CR-only `\r`)
	// BEFORE sensitive-key fast-paths so split options/assignments like `--pass\<newline>word DUMMY` are always inspected!
	if strings.Contains(s, "\\\n") || strings.Contains(s, "\\\r") {
		unspliced := strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(s, "\\\r\n", ""), "\\\n", ""), "\\\r", "")
		if unspliced != s {
			if err := checkNoSecretsDepthBudget(unspliced, depth+1, budget); err != nil {
				return err
			}
		}
	}
	// Also scan embedded JSON objects AND embedded JSON arrays inside log/text lines
	// (e.g. `debug: {"Name":"og_pv","Value":"..."}` or `argv=["tool","--password","DUMMY"]`).
	if (strings.Contains(s, "{") && strings.Contains(s, "}")) || (strings.Contains(s, "[") && strings.Contains(s, "]")) {
		for idx := 0; idx < len(s); idx++ {
			if s[idx] != '{' && s[idx] != '[' {
				continue
			}
			dec := json.NewDecoder(strings.NewReader(s[idx:]))
			dec.UseNumber()
			_, jerr := scanJSONValue(dec, false, false, depth+1, budget)
			if jerr != nil && strings.HasPrefix(jerr.Error(), "payload rejected:") {
				return jerr
			}
			if jerr == nil {
				if adv := int(dec.InputOffset()); adv > 1 {
					idx += adv - 1
				}
			}
		}
	}
	// Also unquote Go/slog.TextHandler/%q escaped double-quoted string values (e.g. `cookie="{\"Name\":\"og_pv\",...}"` or `"Bearer\tsecret"`),
	// and unescape control/hex/unicode escapes (e.g. jsonschema single-quoted pointers '/stages/Bearer\tsecret').
	if strings.Contains(s, `\`) {
		if strings.Contains(s, `"`) {
			for i := 0; i < len(s); i++ {
				if s[i] != '"' {
					continue
				}
				j := i + 1
				hasEsc := false
				for j < len(s) {
					if s[j] == '\\' && j+1 < len(s) {
						hasEsc = true
						j += 2
						continue
					}
					if s[j] == '"' {
						break
					}
					j++
				}
				if j < len(s) && s[j] == '"' && hasEsc {
					if unq, uerr := strconv.Unquote(s[i : j+1]); uerr == nil && unq != "" {
						if serr := checkNoSecretsDepthBudget(unq, depth+1, budget); serr != nil {
							return serr
						}
					}
					i = j
				}
			}
		}
		if unesc := unescapeControlEscapes(s); unesc != s {
			if serr := checkNoSecretsDepthBudget(unesc, depth+1, budget); serr != nil {
				return serr
			}
		}
	}
	if hasURIWithUserinfo(s) {
		return errors.New("payload rejected: matched plaintext secret or credential pattern")
	}
	if hardSecretPatterns[0].MatchString(s) {
		return errors.New("payload rejected: matched plaintext secret or credential pattern")
	}
	if strings.Contains(s, "eyJ") && strings.Contains(s, ".") && hardSecretPatterns[1].MatchString(s) {
		return errors.New("payload rejected: matched plaintext secret or credential pattern")
	}
	if strings.Contains(s, "-----") && hardSecretPatterns[2].MatchString(s) {
		return errors.New("payload rejected: matched plaintext secret or credential pattern")
	}
	if strings.Contains(s, "://") && strings.Contains(s, "@") && hardSecretPatterns[3].MatchString(s) {
		return errors.New("payload rejected: matched plaintext secret or credential pattern")
	}
	lower := strings.ToLower(s)
	if strings.ContainsAny(s, " \t\r\n\f") && (!isASCII(s) || strings.Contains(lower, "bearer") || strings.Contains(lower, "basic")) {
		for _, loc := range authSchemePrefixRe.FindAllStringIndex(s, -1) {
			if err := consumeScanBudget(budget); err != nil {
				return err
			}
			val, unclosed := scanCompositeTokenValue(s, loc[1], false)
			if unclosed && val != "" {
				return errors.New("payload rejected: matched truncated or unclosed authorization scheme token")
			}
			if val != "" && !safeRedactionValue.MatchString(val) {
				return errors.New("payload rejected: matched plaintext authorization scheme token")
			}
		}
	}
	if strings.Contains(s, "=") && strings.ContainsAny(s, "?&") && mayContainSensitiveKeyCore(s, lower) {
		for _, m := range queryParamSecretRegexp.FindAllStringSubmatch(s, -1) {
			if len(m) >= 2 {
				val := strings.TrimSpace(m[1])
				if val != "" && !safeRedactionValue.MatchString(val) {
					return errors.New("payload rejected: matched credential query parameter")
				}
			}
		}
	}
	if err := checkURLQuerySecrets(s, depth, budget); err != nil {
		return err
	}
	if err := checkLogfmtCredentialPairs(s); err != nil {
		return err
	}
	if err := checkYAMLCredentialPairs(s, depth, budget); err != nil {
		return err
	}
	if strings.ContainsAny(s, ":=") && mayContainSensitiveKeyCore(s, lower) {
		for _, loc := range kvSecretPrefixRe.FindAllStringIndex(s, -1) {
			if err := consumeScanBudget(budget); err != nil {
				return err
			}
			val, unclosed := scanCompositeTokenValue(s, loc[1], true)
			if unclosed && val != "" {
				return errors.New("payload rejected: matched truncated or unclosed secret assignment")
			}
			if strings.EqualFold(val, "Bearer") || strings.EqualFold(val, "Basic") {
				// Checked above by authSchemePrefixRe against the actual token following Bearer/Basic.
				continue
			}
			if val != "" && !safeRedactionValue.MatchString(val) {
				return errors.New("payload rejected: matched plaintext secret assignment")
			}
		}
	}
	if err := checkStandaloneEnvSecret(s); err != nil {
		return err
	}
	// P1-04 / R21 P1-02 / R23 P1-02 / R28 P1-01: Bounded token-aware CLI & shell env assignment detection.
	hasShellQuoteOrEsc := strings.ContainsAny(s, "'\"`\\")
	if (strings.Contains(s, "-") && (mayContainSensitiveKeyCore(s, lower) || hasShellQuoteOrEsc || hasCLIUserCredCue(s, lower))) ||
		(strings.Contains(s, "=") && (hasShellQuoteOrEsc || mayContainSensitiveKeyCore(s, lower))) {
		if err := checkCLICredentialFlags(s, depth, budget); err != nil {
			return err
		}
	}
	return nil
}

func isOuterQuoteFollowDelimiter(s string, nextIdx int, stopOnAmp bool) bool {
	if nextIdx >= len(s) {
		return true
	}
	switch s[nextIdx] {
	case ' ', '\t', '\r', '\n', '\f', ',', ';', '}', '{', ']':
		return true
	case '&':
		return stopOnAmp
	}
	return false
}

// scanCompositeTokenValue parses the entire contiguous token starting at pos with explicit quote state (R25 P1-04).
// It consumes quoted segments completely (including embedded commas/delimiters/spaces), stops cleanly before outer
// JSON/wrapper closing quotes (`", `, `"}`, `"]`, etc.), keeps `${ENV_VAR}` placeholders atomic, and reports
// truncated/unclosed quotes so sensitive fields with unclosed non-empty values are rejected fail-closed.
func scanCompositeTokenValue(s string, pos int, stopOnAmp bool) (string, bool) {
	n := len(s)
	if pos >= n {
		return "", false
	}
	type tokenSeg struct {
		quoted bool
		raw    string
		inner  string
	}
	var segs []tokenSeg
	i := pos
	// R28 P1-01: Do not return empty when a plaintext secret value begins with `,`, `}`, or a non-object `{`
	// (e.g. `PGPASSWORD=,Q28Demo`, `dbPassword: {Q28Demo}`, `apiToken=}Q28Demo`), while keeping valid JSON
	// objects (`{"nested":"***"}`, `{}`) and YAML flow mappings (`{name: K, value: "[REDACTED]"}`) deferred to
	// their dedicated structured scanners!
	if i < n {
		lead := s[i]
		consumeLeadingLiteral := false
		switch lead {
		case ',':
			if i+1 < n && s[i+1] != ' ' && s[i+1] != '\t' && s[i+1] != '\r' && s[i+1] != '\n' && s[i+1] != '\f' && s[i+1] != '}' && s[i+1] != ']' {
				consumeLeadingLiteral = true
			}
		case '}':
			if i+1 < n && s[i+1] != ' ' && s[i+1] != '\t' && s[i+1] != '\r' && s[i+1] != '\n' && s[i+1] != '\f' && s[i+1] != ',' && s[i+1] != '}' && s[i+1] != ']' {
				consumeLeadingLiteral = true
			}
		case '{':
			isStructuredObj := false
			dec := json.NewDecoder(strings.NewReader(s[i:]))
			var probe map[string]any
			if dec.Decode(&probe) == nil {
				isStructuredObj = true
			} else if closeIdx := strings.IndexByte(s[i:], '}'); closeIdx > 0 {
				inner := strings.TrimSpace(s[i+1 : i+closeIdx])
				if inner == "" || strings.Contains(inner, ":") {
					isStructuredObj = true
				}
			}
			if !isStructuredObj {
				consumeLeadingLiteral = true
			}
		}
		if consumeLeadingLiteral {
			start := i
			for i < n {
				c := s[i]
				if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == ';' || (stopOnAmp && c == '&') {
					break
				}
				i++
			}
			return strings.TrimSpace(s[start:i]), false
		}
	}
	for i < n {
		ch := s[i]
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' || ch == '\f' || ch == ',' || ch == ';' || ch == '}' || ch == '{' || (stopOnAmp && ch == '&') {
			break
		}
		if ch == '"' || ch == '\'' {
			// If a quote is immediately followed by an outer delimiter or EOS (e.g. `{"a":"Bearer ***"}` or
			// `{"a":"Bearer '${TOKEN}'"}`), treat it as the outer closing quote and stop here.
			if isOuterQuoteFollowDelimiter(s, i+1, stopOnAmp) {
				break
			}
			q := ch
			segStart := i
			i++
			var inner strings.Builder
			closed := false
			for i < n {
				c := s[i]
				if c == '\n' || c == '\r' {
					break
				}
				if q == '"' && c == '\\' && i+1 < n {
					inner.WriteByte(s[i+1])
					i += 2
					continue
				}
				if c == q {
					closed = true
					i++
					break
				}
				inner.WriteByte(c)
				i++
			}
			if !closed {
				var rawAll strings.Builder
				for _, seg := range segs {
					rawAll.WriteString(seg.raw)
				}
				rawAll.WriteString(inner.String())
				return strings.TrimSpace(rawAll.String()), true
			}
			segs = append(segs, tokenSeg{quoted: true, raw: s[segStart:i], inner: inner.String()})
			continue
		}
		segStart := i
		for i < n {
			c := s[i]
			// Keep `${ENV_VAR}` placeholders intact so `{`/`}` inside `${TOKEN}` do not split the token.
			if c == '$' && i+1 < n && s[i+1] == '{' {
				j := i + 2
				for j < n && ((s[j] >= 'A' && s[j] <= 'Z') || (s[j] >= '0' && s[j] <= '9') || s[j] == '_') {
					j++
				}
				if j > i+2 && j < n && s[j] == '}' {
					i = j + 1
					continue
				}
			}
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == ',' || c == ';' || c == '}' || c == '{' || c == '"' || c == '\'' || (stopOnAmp && c == '&') {
				break
			}
			i++
		}
		if i > segStart {
			raw := s[segStart:i]
			segs = append(segs, tokenSeg{quoted: false, raw: raw, inner: raw})
		}
	}
	if len(segs) == 0 {
		return "", false
	}
	if len(segs) == 1 {
		return strings.TrimSpace(segs[0].inner), false
	}
	var full strings.Builder
	for _, seg := range segs {
		full.WriteString(seg.raw)
	}
	return strings.TrimSpace(full.String()), false
}

type cliParsedToken struct {
	raw           string
	val           string
	quoted        bool
	isRedirOp     bool
	redirConsumes bool
}

func isCLISepByte(ch byte) bool {
	return ch == ' ' || ch == '\t' || ch == ';' || ch == '|' || ch == '&' || ch == '(' || ch == ')'
}

// isAnglePlaceholderAt returns the end index if line[pos:] starts an unquoted angle-bracket token
// like `<secret>` or `<FAKEVAL>` (never a POSIX redirection like `<token.txt`, `<"token.txt"`, `<>`, or `<(cmd)`).
func isAnglePlaceholderAt(line string, pos int) (int, bool) {
	n := len(line)
	if pos >= n || line[pos] != '<' {
		return 0, false
	}
	if pos+1 >= n || line[pos+1] == '<' || line[pos+1] == '>' || line[pos+1] == '(' || line[pos+1] == '&' || isCLISepByte(line[pos+1]) {
		return 0, false
	}
	j := pos + 1
	for j < n && !isCLISepByte(line[j]) {
		c := line[j]
		if c == '<' || c == '"' || c == '\'' || c == '`' || c == '\\' {
			return 0, false
		}
		if c == '>' {
			// Must end the token (next char is EOS or separator) and have at least 1 char inside `<...>`.
			if j > pos+1 && (j+1 == n || isCLISepByte(line[j+1])) {
				return j + 1, true
			}
			return 0, false
		}
		j++
	}
	return 0, false
}

// scanUnquotedPOSIXRedirOp recognizes genuine unquoted POSIX file/FD redirection operators at line[pos:]
// (e.g. `<`, `>`, `>>`, `<>`, `&>`, `&>>`, `2>`, `2>>`, `2>&1`, `>&2`, `2>&-`), while explicitly
// excluding here-docs (`<<`), here-strings (`<<<`, `0<<<`), and process substitutions (`<(`, `>(`).
func scanUnquotedPOSIXRedirOp(line string, pos int) (end int, consumesNext bool, ok bool) {
	n := len(line)
	if pos >= n {
		return 0, false, false
	}
	j := pos
	hasAmpPrefix := false
	if line[j] == '&' {
		if j+1 < n && line[j+1] == '>' {
			hasAmpPrefix = true
			j++
		} else {
			return 0, false, false
		}
	} else if line[j] >= '0' && line[j] <= '9' {
		dStart := j
		for j < n && j-dStart < 2 && line[j] >= '0' && line[j] <= '9' {
			j++
		}
		if j >= n || (line[j] != '<' && line[j] != '>') {
			return 0, false, false
		}
	}
	if j >= n || (line[j] != '<' && line[j] != '>') {
		return 0, false, false
	}
	opCh := line[j]
	j++
	if opCh == '<' {
		if j < n && (line[j] == '<' || line[j] == '(') {
			// `<<`, `<<<`, `0<<<`, `<(` — NOT safe file redirections!
			return 0, false, false
		}
		if j < n && line[j] == '>' {
			// `<>` read-write file redirection.
			return j + 1, true, true
		}
		if j < n && line[j] == '&' {
			// `<&N` or `<&-` FD duplication (only when followed by digits/`-` up to delimiter/EOS).
			k := j + 1
			for k < n && ((line[k] >= '0' && line[k] <= '9') || line[k] == '-') {
				k++
			}
			if k > j+1 && (k == n || isCLISepByte(line[k]) || line[k] == '<' || line[k] == '>') {
				return k, false, true
			}
			return 0, false, false
		}
		return j, true, true
	}
	// opCh == '>'
	if j < n && line[j] == '(' {
		// `>(` process substitution — NOT a safe file redirection!
		return 0, false, false
	}
	if j < n && (line[j] == '>' || line[j] == '|') {
		// `>>`, `&>>` append, or POSIX `>|` noclobber redirection.
		return j + 1, true, true
	}
	if !hasAmpPrefix && j < n && line[j] == '&' {
		k := j + 1
		for k < n && ((line[k] >= '0' && line[k] <= '9') || line[k] == '-') {
			k++
		}
		if k > j+1 && (k == n || isCLISepByte(line[k]) || line[k] == '<' || line[k] == '>') {
			return k, false, true
		}
		// Bash `>&file` redirection.
		return j + 1, true, true
	}
	return j, true, true
}

func tokenizeCLILine(line string) []cliParsedToken {
	var out []cliParsedToken
	n := len(line)
	i := 0
	for i < n {
		for i < n && isCLISepByte(line[i]) {
			// Do not swallow `&` when it starts a Bash `&>` / `&>>` redirection operator.
			if line[i] == '&' && i+1 < n && line[i+1] == '>' {
				break
			}
			i++
		}
		if i >= n {
			break
		}
		// 1. Preserve unquoted angle-bracket placeholders (`<secret>`, `<FAKEVAL>`) as literal tokens.
		if endAngle, isAngle := isAnglePlaceholderAt(line, i); isAngle {
			rawTok := line[i:endAngle]
			out = append(out, cliParsedToken{raw: rawTok, val: rawTok})
			i = endAngle
			continue
		}
		// 2. R25 P1-03: Tokenize unquoted POSIX file/FD redirection operators separately from target filenames
		//    and from adjacent flags (`--password>out.log`, `--password</dev/null`, `<"token.txt"`).
		if redirEnd, consumesNext, isRedir := scanUnquotedPOSIXRedirOp(line, i); isRedir {
			rawOp := line[i:redirEnd]
			out = append(out, cliParsedToken{raw: rawOp, val: rawOp, isRedirOp: true, redirConsumes: consumesNext})
			i = redirEnd
			continue
		}

		var b strings.Builder
		quoted := false
		endedQuoted := false
		var quote byte
		start := i
		for i < n {
			ch := line[i]
			if quote != 0 {
				if quote == '"' && ch == '\\' && i+1 < n {
					b.WriteByte(line[i+1])
					i += 2
					continue
				}
				if ch == quote {
					quote = 0
					endedQuoted = true
					i++
					continue
				}
				b.WriteByte(ch)
				i++
				continue
			}
			if isCLISepByte(ch) {
				break
			}
			// R25 P1-03: Split before an unquoted POSIX redirection operator attached directly to a word/flag
			// (e.g. `--password>out.log`, `--password</dev/null`), leaving the operator for the next token.
			if ch == '<' || ch == '>' {
				if _, _, isRedir := scanUnquotedPOSIXRedirOp(line, i); isRedir {
					break
				}
			}
			if ch == '"' || ch == '\'' || ch == '`' {
				if ch == '"' || ch == '\'' {
					quoted = true
				}
				endedQuoted = false
				quote = ch
				i++
				continue
			}
			endedQuoted = false
			if ch == '\\' && i+1 < n {
				b.WriteByte(line[i+1])
				i += 2
				continue
			}
			b.WriteByte(ch)
			i++
		}
		rawTok := line[start:i]
		val := strings.TrimSpace(b.String())
		clean, innerQuoted := unwrapCLITokenDecorations(val)
		if innerQuoted {
			quoted = true
		}
		// R25 P1-02: Separate outer unquoted Markdown punctuation (`,`, `;`, `:`) and emphasis wrappers
		// (`**`, `__`, `_`, `~~`) from inner shell-quoted flag tokens (e.g. `__tool "--password"__, FAKE`,
		// `**tool '--password'**, FAKE`) while preserving quoted literal values!
		if !endedQuoted && !strings.HasPrefix(clean, "${") {
			clean = strings.TrimRight(clean, ",;")
		}
		if !safeRedactionValue.MatchString(clean) {
			cand := clean
			if !endedQuoted {
				cand = strings.TrimRight(cand, ",;:")
			}
			if trimmedLeft := strings.TrimLeft(cand, "*_~"); strings.HasPrefix(trimmedLeft, "-") {
				trimmedRight := strings.TrimRight(trimmedLeft, "*_~")
				if !endedQuoted {
					trimmedRight = strings.TrimRight(trimmedRight, ",;:")
					trimmedRight = strings.TrimRight(trimmedRight, "*_~")
				}
				clean = trimmedRight
			}
		}
		if clean != "" {
			// R22 P1-02: Flatten backtick-wrapped multi-word Markdown spans (e.g. `` `tool --password` `DUMMY` ``)
			// into adjacent tokens so trailing flags remain adjacent to following values across Markdown boundaries!
			if !quoted && strings.ContainsAny(clean, " \t") && strings.Contains(rawTok, "`") {
				out = append(out, tokenizeCLILine(clean)...)
			} else {
				out = append(out, cliParsedToken{raw: rawTok, val: clean, quoted: quoted})
			}
		}
	}
	return out
}

func checkCLICredentialFlags(s string, depth int, budget *int) error {
	if depth > maxSecretScanDepth {
		return errors.New("payload rejected: CLI inspection nesting depth exceeded")
	}
	// Fold POSIX backslash line continuations (CRLF, LF, and CR-only) and normalize line breaks.
	folded := strings.ReplaceAll(s, "\\\r\n", "")
	folded = strings.ReplaceAll(folded, "\\\n", "")
	folded = strings.ReplaceAll(folded, "\\\r", "")
	folded = strings.ReplaceAll(folded, "\r\n", "\n")
	folded = strings.ReplaceAll(folded, "\r", "\n")
	for _, line := range strings.Split(folded, "\n") {
		if !strings.Contains(line, "-") && !strings.Contains(line, "=") && !strings.Contains(line, ":") {
			continue
		}
		if err := consumeScanBudget(budget); err != nil {
			return err
		}
		rawTokens := tokenizeCLILine(line)
		isCurlLine := false
		for _, tok := range rawTokens {
			if !tok.isRedirOp && isCurlCommandToken(tok.val) {
				isCurlLine = true
				break
			}
		}
		// Inspect every raw token for inline flags, env assignments, and nested quoted commands first
		// so secrets can never hide inside a redirection target (e.g. `tool > "sh -c 'tool --password DUMMY'"`).
		for _, tok := range rawTokens {
			if tok.isRedirOp {
				continue
			}
			if err := checkInlineCLIFlagSecretWithContext(tok.val, isCurlLine); err != nil {
				return err
			}
			// Also catch quote-spliced shell env assignments like `password=''DUMMY` or `pass'w'ord=DUMMY`.
			if !strings.HasPrefix(tok.val, "-") && strings.Contains(tok.val, "=") {
				if k, v, hasEq := strings.Cut(tok.val, "="); hasEq {
					kClean, _ := unwrapCLITokenDecorations(k)
					vClean, _ := unwrapCLITokenDecorations(v)
					if kClean != "" && isSensitiveKeyName(kClean) && vClean != "" && !safeRedactionValue.MatchString(vClean) {
						return errors.New("payload rejected: matched plaintext shell credential assignment")
					}
				}
			}
			// R24 P1-02 & R25 P1-02: Recursively inspect nested quoted command strings including
			// semicolon/pipe/operator-separated spaceless commands (e.g. `sh -c "export;PASSWORD=''DUMMY"`,
			// `sh -c "PASS''WORD=DUMMY"`) as well as multi-word commands!
			if tok.val != line && (strings.ContainsAny(tok.val, " \t\r\n;|&()") || (tok.quoted && strings.ContainsAny(tok.val, "'\"`\\=:"))) {
				if err := checkNoSecretsDepthBudget(tok.val, depth+1, budget); err != nil {
					return err
				}
			}
		}
		// R24 P1-03 & R25 P1-03: Strip lexer-classified unquoted POSIX shell redirection operators (and their
		// immediate target filename token) BEFORE scanning adjacent (flag, arg) pairs so
		// `gh auth login --with-token <"token.txt"` and `< token.txt` remain safe while
		// `tool --password>out.log FAKE`, `tool --password</dev/null FAKE`, and `tool --password >out.txt FAKE`
		// all preserve `FAKE` immediately after `--password`!
		argvTokens := make([]cliParsedToken, 0, len(rawTokens))
		for i := 0; i < len(rawTokens); i++ {
			tok := rawTokens[i]
			if tok.isRedirOp {
				if tok.redirConsumes && i+1 < len(rawTokens) && !rawTokens[i+1].isRedirOp {
					nextRaw := strings.TrimSpace(rawTokens[i+1].raw)
					if !strings.HasPrefix(nextRaw, "<<") && !strings.HasPrefix(nextRaw, "<(") && !strings.HasPrefix(nextRaw, ">(") {
						i++
					}
				}
				continue
			}
			argvTokens = append(argvTokens, tok)
		}
		for i := 0; i < len(argvTokens); i++ {
			tok := argvTokens[i]
			if isSensitiveCLIFlagToken(tok.val) && i+1 < len(argvTokens) {
				next := argvTokens[i+1]
				if next.val == "" || safeRedactionValue.MatchString(next.val) {
					continue
				}
				// R22 P2-12 & R24 P1-03: Recognize standard benign adjacent flags consistently (`--hostname` / `"--hostname"`),
				// without exempting `<`/`>` literal arguments like `">DUMMY"`.
				if safeCLIFlagToken.MatchString(next.val) {
					continue
				}
				return errors.New("payload rejected: matched plaintext CLI credential option")
			}
			if (isUserPassCLIFlagToken(tok.val) || (isCurlLine && isBundledCurlUserFlag(tok.val))) && i+1 < len(argvTokens) {
				next := argvTokens[i+1]
				if isNonRedactedUserPassCredential(next.val, isCurlLine) {
					return errors.New("payload rejected: matched plaintext CLI user:password credential option")
				}
			}
		}
	}
	return nil
}

// checkLogfmtCredentialPairs detects structured text log lines (e.g. slog.TextHandler, including quoted and dotted slog.Group keys)
// containing both <group.>name=<SENSITIVE_KEY> (or key=...) and <group.>value=<NON_REDACTED> (or raw=...).
// Inspects BOTH strict slog.TextHandler double-quote grammar (treating literal apostrophes as ordinary chars so they never swallow
// subsequent fields) AND single-quote-delimited logfmt syntax.
func checkLogfmtCredentialPairs(s string) error {
	for _, line := range strings.Split(s, "\n") {
		lower := strings.ToLower(line)
		if !strings.Contains(lower, "=") ||
			(!strings.Contains(lower, "name") && !strings.Contains(lower, "key")) ||
			(!strings.Contains(lower, "value") && !strings.Contains(lower, "raw")) {
			continue
		}
		if err := checkLogfmtLineMode(line, false); err != nil {
			return err
		}
		if strings.Contains(line, "'") {
			if err := checkLogfmtLineMode(line, true); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkLogfmtLineMode(line string, allowSingleQuote bool) error {
	sensitiveByGroup := map[string]bool{}
	valsByGroup := map[string][]string{}
	i := 0
	n := len(line)
	for i < n {
		for i < n && (line[i] == ' ' || line[i] == '\t' || line[i] == '\r' || line[i] == ',' || line[i] == ';') {
			i++
		}
		if i >= n {
			break
		}
		var rawKey string
		if line[i] == '"' || (allowSingleQuote && line[i] == '\'') {
			q := line[i]
			kStart := i
			i++
			for i < n {
				if q == '"' && line[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if line[i] == q {
					i++
					break
				}
				i++
			}
			rawQuotedKey := line[kStart:i]
			if q == '"' {
				if unq, err := strconv.Unquote(rawQuotedKey); err == nil {
					rawKey = unq
				} else {
					rawKey = strings.Trim(rawQuotedKey, `"`)
				}
			} else {
				rawKey = strings.Trim(rawQuotedKey, `'`)
			}
			if i >= n || line[i] != '=' {
				for i < n && line[i] != ' ' && line[i] != '\t' && line[i] != '\r' {
					i++
				}
				continue
			}
		} else {
			kStart := i
			for i < n && line[i] != '=' && line[i] != ' ' && line[i] != '\t' && line[i] != '\r' {
				i++
			}
			if i >= n || line[i] != '=' {
				for i < n && line[i] != ' ' && line[i] != '\t' && line[i] != '\r' {
					i++
				}
				continue
			}
			rawKey = line[kStart:i]
			if allowSingleQuote {
				rawKey = strings.Trim(rawKey, `"'`)
			} else {
				rawKey = strings.Trim(rawKey, `"`)
			}
		}
		groupPrefix := ""
		leafKey := rawKey
		if dot := strings.LastIndexByte(rawKey, '.'); dot >= 0 {
			groupPrefix = strings.ToLower(rawKey[:dot])
			leafKey = rawKey[dot+1:]
		}
		i++ // skip '='
		var v string
		if i < n && (line[i] == '"' || (allowSingleQuote && line[i] == '\'')) {
			q := line[i]
			vStart := i
			i++
			for i < n {
				if q == '"' && line[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if line[i] == q {
					i++
					break
				}
				i++
			}
			rawQuoted := line[vStart:i]
			if q == '"' {
				if unq, err := strconv.Unquote(rawQuoted); err == nil {
					v = unq
				} else {
					v = strings.Trim(rawQuoted, `"`)
				}
			} else {
				v = strings.Trim(rawQuoted, `'`)
			}
		} else {
			vStart := i
			for i < n && line[i] != ' ' && line[i] != '\t' && line[i] != '\r' {
				i++
			}
			v = line[vStart:i]
		}
		if strings.EqualFold(leafKey, "name") || strings.EqualFold(leafKey, "key") {
			tv := strings.TrimSpace(v)
			if !allowSingleQuote && len(tv) >= 2 && tv[0] == '\'' && tv[len(tv)-1] == '\'' {
				tv = strings.TrimSpace(tv[1 : len(tv)-1])
			}
			if isSensitiveKeyName(tv) {
				sensitiveByGroup[groupPrefix] = true
			}
		}
		if strings.EqualFold(leafKey, "value") || strings.EqualFold(leafKey, "raw") {
			valsByGroup[groupPrefix] = append(valsByGroup[groupPrefix], v)
		}
	}
	for grp := range sensitiveByGroup {
		for _, v := range valsByGroup[grp] {
			tv := strings.TrimSpace(v)
			if !allowSingleQuote && len(tv) >= 2 && tv[0] == '\'' && tv[len(tv)-1] == '\'' {
				unquoted := strings.TrimSpace(tv[1 : len(tv)-1])
				if unquoted == "" || safeRedactionValue.MatchString(unquoted) {
					continue
				}
			}
			if tv != "" && !safeRedactionValue.MatchString(tv) {
				return errors.New("payload rejected: structured log credential pair holds non-redacted value")
			}
		}
	}
	return nil
}

func parseYAMLScalarValue(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}
	if v[0] == '"' {
		for i := 1; i < len(v); i++ {
			if v[i] == '\\' && i+1 < len(v) {
				i++
				continue
			}
			if v[i] == '"' {
				if unq, err := strconv.Unquote(v[:i+1]); err == nil {
					return unq
				}
				return v[1:i]
			}
		}
		return strings.Trim(v, `"`)
	}
	if v[0] == '\'' {
		var b strings.Builder
		for i := 1; i < len(v); i++ {
			if v[i] == '\'' {
				if i+1 < len(v) && v[i+1] == '\'' {
					b.WriteByte('\'')
					i++
					continue
				}
				return b.String()
			}
			b.WriteByte(v[i])
		}
		return b.String()
	}
	if idx := strings.Index(v, " #"); idx >= 0 {
		v = strings.TrimSpace(v[:idx])
	}
	if idx := strings.Index(v, "\t#"); idx >= 0 {
		v = strings.TrimSpace(v[:idx])
	}
	return v
}

func resolveYAMLAlias(node *yaml.Node, budget *int) (*yaml.Node, error) {
	cur := node
	for hops := 0; cur != nil && cur.Kind == yaml.AliasNode; hops++ {
		if hops >= 16 {
			return nil, errors.New("payload rejected: YAML alias chain exceeds secret inspection limit")
		}
		if err := consumeScanBudget(budget); err != nil {
			return nil, err
		}
		cur = cur.Alias
	}
	return cur, nil
}

type yamlKV struct {
	k *yaml.Node
	v *yaml.Node
}

func flattenYAMLMapping(node *yaml.Node, depth int, budget *int) ([]yamlKV, error) {
	if depth > maxSecretScanDepth {
		return nil, errors.New("payload rejected: YAML merge depth exceeds secret inspection limit")
	}
	if err := consumeScanBudget(budget); err != nil {
		return nil, err
	}
	var pairs []yamlKV
	for i := 0; i+1 < len(node.Content); i += 2 {
		kNode, kerr := resolveYAMLAlias(node.Content[i], budget)
		if kerr != nil {
			return nil, kerr
		}
		vNode, verr := resolveYAMLAlias(node.Content[i+1], budget)
		if verr != nil {
			return nil, verr
		}
		if kNode != nil && kNode.Kind == yaml.ScalarNode && kNode.Value == "<<" {
			if vNode == nil {
				continue
			}
			switch vNode.Kind {
			case yaml.MappingNode:
				merged, merr := flattenYAMLMapping(vNode, depth+1, budget)
				if merr != nil {
					return nil, merr
				}
				pairs = append(pairs, merged...)
			case yaml.SequenceNode:
				for _, item := range vNode.Content {
					resolved, rerr := resolveYAMLAlias(item, budget)
					if rerr != nil {
						return nil, rerr
					}
					if resolved != nil && resolved.Kind == yaml.MappingNode {
						merged, merr := flattenYAMLMapping(resolved, depth+1, budget)
						if merr != nil {
							return nil, merr
						}
						pairs = append(pairs, merged...)
					}
				}
			}
			continue
		}
		pairs = append(pairs, yamlKV{k: kNode, v: vNode})
	}
	return pairs, nil
}

func scanYAMLNodeNoSecrets(node *yaml.Node, underSensitiveKey bool, depth int, budget *int) (containerSecretSummary, error) {
	if node == nil {
		return containerSecretSummary{}, nil
	}
	if depth > maxSecretScanDepth {
		return containerSecretSummary{}, errors.New("payload rejected: YAML nesting depth exceeds secret inspection limit")
	}
	if err := consumeScanBudget(budget); err != nil {
		return containerSecretSummary{}, err
	}
	resolved, rerr := resolveYAMLAlias(node, budget)
	if rerr != nil {
		return containerSecretSummary{}, rerr
	}
	if resolved == nil {
		return containerSecretSummary{}, nil
	}
	node = resolved
	switch node.Kind {
	case yaml.DocumentNode:
		var summary containerSecretSummary
		for _, ch := range node.Content {
			childSum, err := scanYAMLNodeNoSecrets(ch, underSensitiveKey, depth+1, budget)
			if err != nil {
				return containerSecretSummary{}, err
			}
			if childSum.hasSensitiveName {
				summary.hasSensitiveName = true
			}
			if childSum.hasNonRedactedVal {
				summary.hasNonRedactedVal = true
			}
		}
		return summary, nil
	case yaml.SequenceNode:
		var summary containerSecretSummary
		prevWasSensitiveFlag := false
		prevWasUserPassFlag := false
		sawCurlCmd := false
		for _, ch := range node.Content {
			childSum, err := scanYAMLNodeNoSecrets(ch, underSensitiveKey, depth+1, budget)
			if err != nil {
				return containerSecretSummary{}, err
			}
			if childSum.isScalarCurlCmd {
				sawCurlCmd = true
			}
			if sawCurlCmd && childSum.isScalarCurlInlineSecret {
				return containerSecretSummary{}, errors.New("payload rejected: matched plaintext CLI user:password credential option in YAML sequence")
			}
			if prevWasSensitiveFlag && childSum.isScalarNonRedactedArg && !childSum.isScalarSafeCLIFlag {
				return containerSecretSummary{}, errors.New("payload rejected: matched plaintext CLI credential option in YAML sequence")
			}
			if prevWasUserPassFlag && (childSum.isScalarNonRedactedUserPass || (sawCurlCmd && childSum.isScalarNumericUserPass)) {
				return containerSecretSummary{}, errors.New("payload rejected: matched plaintext CLI user:password credential option in YAML sequence")
			}
			prevWasSensitiveFlag = childSum.isScalarSensitiveFlag
			prevWasUserPassFlag = childSum.isScalarUserPassFlag || (sawCurlCmd && childSum.isScalarBundledCurlUserFlag)
			if childSum.hasSensitiveName {
				summary.hasSensitiveName = true
			}
			if childSum.hasNonRedactedVal {
				summary.hasNonRedactedVal = true
			}
		}
		return summary, nil
	case yaml.MappingNode:
		pairs, ferr := flattenYAMLMapping(node, depth+1, budget)
		if ferr != nil {
			return containerSecretSummary{}, ferr
		}
		hasSensitivePairName := false
		hasNonRedactedPairValue := false
		var summary containerSecretSummary
		for _, kv := range pairs {
			kStr := ""
			if kv.k != nil && kv.k.Kind == yaml.ScalarNode {
				kStr = strings.TrimSpace(kv.k.Value)
				if kv.k.Value != "" {
					if serr := checkNoSecretsDepthBudget(kv.k.Value, depth+1, budget); serr != nil {
						return containerSecretSummary{}, serr
					}
				}
			} else if kv.k != nil {
				if _, kerr := scanYAMLNodeNoSecrets(kv.k, false, depth+1, budget); kerr != nil {
					return containerSecretSummary{}, kerr
				}
			}
			childSensitive := underSensitiveKey || (kStr != "" && isSensitiveKeyName(kStr))
			childSum, err := scanYAMLNodeNoSecrets(kv.v, childSensitive, depth+1, budget)
			if err != nil {
				return containerSecretSummary{}, err
			}
			if strings.EqualFold(kStr, "name") || strings.EqualFold(kStr, "key") {
				if childSum.hasSensitiveName {
					hasSensitivePairName = true
				}
			}
			if strings.EqualFold(kStr, "value") || strings.EqualFold(kStr, "raw") {
				if childSum.hasNonRedactedVal {
					hasNonRedactedPairValue = true
				}
			}
			if childSum.hasSensitiveName {
				summary.hasSensitiveName = true
			}
			if childSum.hasNonRedactedVal {
				summary.hasNonRedactedVal = true
			}
		}
		if hasSensitivePairName && hasNonRedactedPairValue {
			return containerSecretSummary{}, errors.New("payload rejected: YAML credential pair holds non-redacted value")
		}
		return summary, nil
	case yaml.ScalarNode:
		if node.Tag == "!!null" {
			return containerSecretSummary{}, nil
		}
		tv := strings.TrimSpace(node.Value)
		nonRedacted := tv != "" && !safeRedactionValue.MatchString(tv)
		if underSensitiveKey && nonRedacted {
			return containerSecretSummary{}, errors.New("payload rejected: YAML sensitive key holds non-redacted value")
		}
		// P1-01: Recursively inspect scalar contents (including YAML block scalars like `log: |` / `data.config.yaml: |`)
		// under the shared depth and operation budgets so nested YAML/JSON/CLI credentials cannot hide inside scalars.
		if node.Value != "" {
			if err := checkInlineCLIFlagSecret(node.Value); err != nil {
				return containerSecretSummary{}, err
			}
			if err := checkStandaloneEnvSecret(node.Value); err != nil {
				return containerSecretSummary{}, err
			}
			if serr := checkNoSecretsDepthBudget(node.Value, depth+1, budget); serr != nil {
				return containerSecretSummary{}, serr
			}
		}
		return summarizeScalarForContainers(node.Value), nil
	}
	return containerSecretSummary{}, nil
}

func stripMarkdownQuotePrefix(line string) (string, bool) {
	cur := line
	hadQuote := false
	for {
		trimmed := strings.TrimLeft(cur, " \t")
		if !strings.HasPrefix(trimmed, ">") {
			break
		}
		hadQuote = true
		cur = trimmed[1:]
		if strings.HasPrefix(cur, " ") || strings.HasPrefix(cur, "\t") {
			cur = cur[1:]
		}
	}
	return cur, hadQuote
}

func scanYAMLStreamNoSecrets(raw string, depth int, budget *int) (bool, error, error) {
	if strings.TrimSpace(raw) == "" {
		return false, nil, nil
	}
	dec := yaml.NewDecoder(strings.NewReader(raw))
	decodedNonScalar := false
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return decodedNonScalar, nil, nil
		}
		if err != nil {
			return decodedNonScalar, err, nil
		}
		if err := consumeScanBudget(budget); err != nil {
			return decodedNonScalar, nil, err
		}
		if doc.Kind == yaml.DocumentNode && len(doc.Content) > 0 {
			if doc.Content[0].Kind != yaml.ScalarNode {
				decodedNonScalar = true
				if _, serr := scanYAMLNodeNoSecrets(&doc, false, depth+1, budget); serr != nil {
					return decodedNonScalar, nil, serr
				}
			} else if doc.Content[0].Value != "" && doc.Content[0].Value != raw {
				// R22 P1-01: Inspect EVERY decoded scalar whose YAML value differs from raw input
				// (literal `|`, folded `>`, quoted/escaped scalars, AND plain multi-line folded scalars!).
				if _, serr := scanYAMLNodeNoSecrets(&doc, false, depth+1, budget); serr != nil {
					return decodedNonScalar, nil, serr
				}
			}
		}
	}
}

func scanYAMLStreamTrimTrailing(raw string, depth int, budget *int) (bool, error, error) {
	decoded, parseErr, secretErr := scanYAMLStreamNoSecrets(raw, depth, budget)
	if secretErr != nil {
		return decoded, nil, secretErr
	}
	if parseErr == nil {
		return decoded, nil, nil
	}
	firstParseErr := parseErr
	lines := strings.Split(raw, "\n")
	curLines := lines
	for attempt := 0; attempt < 4 && parseErr != nil; attempt++ {
		m := yamlErrLineRe.FindStringSubmatch(parseErr.Error())
		if len(m) < 2 {
			break
		}
		errLine, convErr := strconv.Atoi(m[1])
		if convErr != nil || errLine < 2 || errLine > len(curLines) {
			break
		}
		curLines = curLines[:errLine-1]
		if len(curLines) == 0 {
			break
		}
		d2, p2, s2 := scanYAMLStreamNoSecrets(strings.Join(curLines, "\n"), depth, budget)
		if s2 != nil {
			return d2, nil, s2
		}
		if d2 {
			decoded = true
		}
		parseErr = p2
	}
	return decoded, firstParseErr, nil
}

func leadingIndentWidth(line string) int {
	w := 0
	for w < len(line) && (line[w] == ' ' || line[w] == '\t') {
		w++
	}
	return w
}

func dedentContiguousBlock(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	baseIndent := leadingIndentWidth(lines[0])
	if baseIndent == 0 {
		return strings.Join(lines, "\n")
	}
	var out []string
	for _, ln := range lines {
		if strings.TrimSpace(ln) == "" {
			out = append(out, "")
			continue
		}
		if leadingIndentWidth(ln) < baseIndent {
			break
		}
		out = append(out, ln[baseIndent:])
	}
	return strings.Join(out, "\n")
}

func looksLikeYAMLKeyOrSeqStart(line string) bool {
	tr := strings.TrimSpace(line)
	if tr == "" || strings.HasPrefix(tr, "#") {
		return false
	}
	if tr == "---" || tr == "?" || strings.HasPrefix(tr, "? ") || tr == ":" || strings.HasPrefix(tr, ": ") ||
		strings.HasPrefix(tr, "- ") || tr == "-" ||
		strings.HasPrefix(tr, "{") || strings.HasPrefix(tr, "[") ||
		strings.HasPrefix(tr, `"`) || strings.HasPrefix(tr, `'`) ||
		strings.HasPrefix(tr, "&") || strings.HasPrefix(tr, "*") ||
		yamlBlockScalarHeaderRe.MatchString(tr) {
		return true
	}
	// YAML 1.2 block mapping keys require ':' followed by whitespace or EOL (skipping prose timestamps like "10:30").
	for i := 0; i < len(tr); i++ {
		if tr[i] == ':' {
			if i+1 == len(tr) || tr[i+1] == ' ' || tr[i+1] == '\t' {
				return true
			}
		}
	}
	return false
}

func mayContainYAMLCredentialCue(s string) bool {
	lower := strings.ToLower(s)
	hasAnchorOrMerge := strings.Contains(s, "&") || strings.Contains(s, "*") || strings.Contains(s, "<<")
	hasEscapeOrFlag := strings.Contains(s, `\`) || strings.Contains(s, "--")
	hasNameOrKey := strings.Contains(lower, "name") || strings.Contains(lower, "key")
	hasValue := strings.Contains(lower, "value") || strings.Contains(lower, "raw")
	return hasAnchorOrMerge || hasEscapeOrFlag || mayContainSensitiveKeyCore(s, lower) || hasCLIUserCredCue(s, lower) || (hasNameOrKey && hasValue)
}

func scanYAMLStreamWithTrim(raw string, depth int, budget *int) (bool, error) {
	decoded, parseErr, secretErr := scanYAMLStreamTrimTrailing(raw, depth, budget)
	if secretErr != nil {
		return decoded, secretErr
	}
	if parseErr == nil && decoded {
		return decoded, nil
	}
	// P1-01: When leading prose (including colons/timestamps) causes YAML parsing to fail before an embedded
	// or indented YAML snippet, retry bounded candidate start lines (dedenting indented blocks) and fail closed
	// if inspection limits are exhausted while uninspected lines still carry YAML credential cues.
	const maxYAMLStartRetries = 32
	lines := strings.Split(raw, "\n")
	tried := 0
	for start := 1; start < len(lines); start++ {
		if !looksLikeYAMLKeyOrSeqStart(lines[start]) {
			continue
		}
		if tried >= maxYAMLStartRetries {
			remaining := strings.Join(lines[start:], "\n")
			if mayContainYAMLCredentialCue(remaining) {
				return decoded, errors.New("payload rejected: YAML credential inspection limit exceeded")
			}
			break
		}
		tried++
		candidate := dedentContiguousBlock(lines[start:])
		d2, p2, s2 := scanYAMLStreamTrimTrailing(candidate, depth, budget)
		if s2 != nil {
			return d2, s2
		}
		if d2 {
			decoded = true
			if p2 == nil && leadingIndentWidth(lines[start]) == 0 {
				return decoded, nil
			}
		}
	}
	return decoded, nil
}

func extractFencedBlocksFromLines(lines []string) []string {
	var blocks []string
	var cur []string
	inFence := false
	var fenceChar byte
	fenceLen := 0
	for _, rawLine := range lines {
		trimmed := strings.TrimLeft(rawLine, " \t")
		if !inFence {
			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				ch := trimmed[0]
				cnt := 0
				for cnt < len(trimmed) && trimmed[cnt] == ch {
					cnt++
				}
				if cnt >= 3 {
					inFence = true
					fenceChar = ch
					fenceLen = cnt
					cur = nil
				}
			}
			continue
		}
		closeTrim := strings.TrimSpace(trimmed)
		if len(closeTrim) >= fenceLen {
			allMatch := true
			for i := 0; i < len(closeTrim); i++ {
				if closeTrim[i] != fenceChar {
					allMatch = false
					break
				}
			}
			if allMatch {
				if len(cur) > 0 {
					blocks = append(blocks, strings.Join(cur, "\n"))
				}
				inFence = false
				cur = nil
				continue
			}
		}
		cur = append(cur, rawLine)
	}
	if inFence && len(cur) > 0 {
		blocks = append(blocks, strings.Join(cur, "\n"))
	}
	return blocks
}

func extractMarkdownFencedBlocks(s string) []string {
	if !strings.Contains(s, "```") && !strings.Contains(s, "~~~") {
		return nil
	}
	rawLines := strings.Split(s, "\n")
	blocks := extractFencedBlocksFromLines(rawLines)
	if strings.Contains(s, ">") {
		stripped := make([]string, len(rawLines))
		anyQuoted := false
		for i, ln := range rawLines {
			st, had := stripMarkdownQuotePrefix(ln)
			stripped[i] = st
			if had {
				anyQuoted = true
			}
		}
		if anyQuoted {
			blocks = append(blocks, extractFencedBlocksFromLines(stripped)...)
		}
	}
	return blocks
}

func isYAMLLikeLine(line string) bool {
	if strings.TrimSpace(line) == "" {
		return true
	}
	if line[0] == ' ' || line[0] == '\t' {
		return true
	}
	tr := strings.TrimSpace(line)
	if strings.HasPrefix(tr, "#") || tr == "---" || tr == "..." ||
		tr == "?" || strings.HasPrefix(tr, "? ") || tr == ":" || strings.HasPrefix(tr, ": ") ||
		strings.HasPrefix(tr, "- ") || tr == "-" ||
		strings.HasPrefix(tr, "{") || strings.HasPrefix(tr, "}") ||
		strings.HasPrefix(tr, "[") || strings.HasPrefix(tr, "]") ||
		strings.HasPrefix(tr, "&") || strings.HasPrefix(tr, "*") ||
		yamlBlockScalarHeaderRe.MatchString(tr) {
		return true
	}
	return strings.Contains(tr, ":")
}

func extractContiguousYAMLSpansFromLines(lines []string) []string {
	var spans []string
	start := -1
	colonCount := 0
	seqOrStructCount := 0
	nonEmpty := 0
	flush := func(end int) {
		// R25 P1-01: Do NOT silently drop spans after a fixed cap; caller governs inspection with the shared fail-closed budget.
		if start >= 0 && (colonCount > 0 || seqOrStructCount > 0) && nonEmpty >= 2 {
			spans = append(spans, strings.Join(lines[start:end], "\n"))
		}
		start = -1
		colonCount = 0
		seqOrStructCount = 0
		nonEmpty = 0
	}
	for i, ln := range lines {
		if isYAMLLikeLine(ln) {
			if start < 0 {
				if strings.TrimSpace(ln) == "" {
					continue
				}
				start = i
			}
			tr := strings.TrimSpace(ln)
			if tr != "" {
				nonEmpty++
				if tr == "?" || strings.HasPrefix(tr, "? ") || tr == ":" || strings.HasPrefix(tr, ": ") ||
					strings.HasPrefix(tr, "- ") || tr == "-" || strings.HasPrefix(tr, "[") || strings.HasPrefix(tr, "{") ||
					strings.HasPrefix(tr, "&") || strings.HasPrefix(tr, "*") || yamlBlockScalarHeaderRe.MatchString(tr) {
					seqOrStructCount++
				}
			}
			if strings.Contains(ln, ":") {
				colonCount++
			}
		} else {
			flush(i)
		}
	}
	flush(len(lines))
	return spans
}

func stripMarkdownQuoteLayers(line string, maxLayers int) (string, int) {
	cur := line
	depth := 0
	for maxLayers < 0 || depth < maxLayers {
		trimmed := strings.TrimLeft(cur, " \t")
		if !strings.HasPrefix(trimmed, ">") {
			break
		}
		depth++
		cur = trimmed[1:]
		if strings.HasPrefix(cur, " ") || strings.HasPrefix(cur, "\t") {
			cur = cur[1:]
		}
	}
	return cur, depth
}

// extractMarkdownQuoteBlocks extracts every contiguous Markdown quote block at EVERY nesting depth k >= 1
// (without silent truncation; callers enforce the shared fail-closed scan budget) so outer-prose + inner-quote
// blocks (e.g. `> note\n> > tool\n> > --password\n> > SECRET`) and >32 blocks are all inspected cleanly (R25 P1-01).
func extractMarkdownQuoteBlocks(s string) ([]string, error) {
	if !strings.Contains(s, ">") {
		return nil, nil
	}
	lines := strings.Split(s, "\n")
	depths := make([]int, len(lines))
	maxDepth := 0
	for i, ln := range lines {
		_, d := stripMarkdownQuoteLayers(ln, -1)
		if d > maxSecretScanDepth {
			return nil, errors.New("payload rejected: markdown blockquote nesting depth exceeds secret inspection limit")
		}
		depths[i] = d
		if d > maxDepth {
			maxDepth = d
		}
	}
	if maxDepth == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	var blocks []string
	addBlock := func(blk string) {
		if blk != "" && !seen[blk] {
			seen[blk] = true
			blocks = append(blocks, blk)
		}
	}
	for k := 1; k <= maxDepth; k++ {
		var cur []string
		flush := func() {
			if len(cur) > 0 {
				addBlock(strings.Join(cur, "\n"))
			}
			cur = nil
		}
		for i, ln := range lines {
			if depths[i] >= k {
				stripped, _ := stripMarkdownQuoteLayers(ln, k)
				cur = append(cur, stripped)
			} else {
				flush()
			}
		}
		flush()
	}
	return blocks, nil
}

// splitBlankLineParagraphs splits text on ANY blank line (including whitespace-only lines like "   \t ")
// and returns all multi-line paragraphs without silent truncation (R25 P1-01).
func splitBlankLineParagraphs(s string) []string {
	lines := strings.Split(s, "\n")
	var paras []string
	var cur []string
	flush := func() {
		if len(cur) >= 2 {
			paras = append(paras, strings.Join(cur, "\n"))
		}
		cur = nil
	}
	for _, ln := range lines {
		if strings.TrimSpace(ln) == "" {
			flush()
			continue
		}
		cur = append(cur, ln)
	}
	flush()
	return paras
}

func extractContiguousYAMLSpans(s string) []string {
	rawLines := strings.Split(s, "\n")
	spans := extractContiguousYAMLSpansFromLines(rawLines)
	if strings.Contains(s, ">") {
		stripped := make([]string, len(rawLines))
		anyQuoted := false
		for i, ln := range rawLines {
			st, had := stripMarkdownQuotePrefix(ln)
			stripped[i] = st
			if had {
				anyQuoted = true
			}
		}
		if anyQuoted {
			spans = append(spans, extractContiguousYAMLSpansFromLines(stripped)...)
		}
	}
	return spans
}

// checkYAMLCredentialPairs detects YAML mapping entries (both block and flow syntax, multi-document streams,
// Markdown-fenced & blockquoted YAML snippets, prose-surrounded YAML blocks, aliases, and merge keys, e.g. Kubernetes env items)
// where a sensitive `name:`/`key:` field has a sibling `value:`/`raw:` field holding a non-redacted scalar.
// Safe references like `valueFrom: { secretKeyRef: ... }` and redacted values like `"[REDACTED]"` are allowed.
func checkYAMLCredentialPairs(s string, depth int, budget *int) error {
	// R23 P1-01: Normalize YAML 1.2 line breaks (CRLF and CR-only `\r`) BEFORE any detection or size/AST pass.
	if strings.Contains(s, "\r") {
		s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	}
	hasColon := strings.Contains(s, ":")
	hasNewline := strings.Contains(s, "\n")
	hasBlockScalarHeader := hasNewline && (strings.Contains(s, "|") || strings.Contains(s, ">"))
	hasYAMLStructCue := strings.Contains(s, "&") || strings.Contains(s, "*") || strings.Contains(s, "\n---")
	hasQuotedOrEscaped := strings.ContainsAny(s, "\"'") && (hasNewline || strings.Contains(s, `\`))
	hasYAMLSeq := (hasNewline && (strings.HasPrefix(strings.TrimLeft(s, " \t"), "-") || strings.Contains(s, "\n-") || strings.Contains(s, "- "))) || (strings.Contains(s, "[") && strings.Contains(s, "]"))
	hasFlowObj := strings.Contains(s, "{") && strings.Contains(s, "}")
	// R22 P1-01: Recognize standalone-dash YAML sequences, escaped/multiline quoted scalars, and plain folded
	// scalars BEFORE any early return, and fail closed on >32KB suspected structured YAML independently of
	// literal sensitive-key detection (prevents comment-padding + hex-escape / standalone-dash / folded-scalar bypasses).
	if len(s) > 32768 {
		if hasNewline || hasColon || hasBlockScalarHeader || hasYAMLStructCue || hasYAMLSeq || hasFlowObj || hasQuotedOrEscaped || strings.Contains(s, `\`) {
			return errors.New("payload rejected: structured YAML payload exceeds secret inspection size limit")
		}
		return nil
	}
	if !hasColon && !hasBlockScalarHeader && !hasYAMLStructCue && !hasQuotedOrEscaped && !hasYAMLSeq && !hasNewline {
		return nil
	}
	// 1. Bounded multi-document YAML 1.2 AST pass (handles streams, aliases, merges, block & flow syntax,
	// standalone-dash sequences, Markdown blockquotes, and colon-free folded/literal/quoted/plain-folded scalars).
	if hasFlowObj || hasNewline || hasQuotedOrEscaped || hasYAMLSeq {
		if _, serr := scanYAMLStreamWithTrim(s, depth, budget); serr != nil {
			return serr
		}
		// R23 P1-01, R24 P1-01 & R25 P1-01: Inspect EVERY contiguous Markdown `> ...` quote block at every
		// nesting depth (plus whitespace-blank-line paragraphs inside each quote block), governed by the shared
		// fail-closed scan budget with zero silent block truncation!
		if strings.Contains(s, ">") {
			qBlocks, qErr := extractMarkdownQuoteBlocks(s)
			if qErr != nil {
				return qErr
			}
			for _, qb := range qBlocks {
				if err := consumeScanBudget(budget); err != nil {
					return err
				}
				if _, qerr := scanYAMLStreamWithTrim(qb, depth, budget); qerr != nil {
					return qerr
				}
				if strings.Contains(qb, "\n") {
					for _, para := range splitBlankLineParagraphs(qb) {
						if para == qb {
							continue
						}
						if err := consumeScanBudget(budget); err != nil {
							return err
						}
						if _, perr := scanYAMLStreamWithTrim(para, depth, budget); perr != nil {
							return perr
						}
					}
				}
			}
		}
		// R24 P1-01 & R25 P1-01: Inspect ALL blank-line-delimited multi-line paragraphs (including whitespace-only
		// blank lines like "   \t "), governed by the shared fail-closed budget (no silent 32-paragraph cutoff).
		if hasNewline {
			for _, para := range splitBlankLineParagraphs(s) {
				if para == s {
					continue
				}
				if err := consumeScanBudget(budget); err != nil {
					return err
				}
				if _, perr := scanYAMLStreamWithTrim(para, depth, budget); perr != nil {
					return perr
				}
			}
		}
		// Inspect Markdown fenced code blocks (``` / ~~~, including inside > blockquotes) with full YAML anchor & merge context.
		for _, block := range extractMarkdownFencedBlocks(s) {
			if err := consumeScanBudget(budget); err != nil {
				return err
			}
			if _, berr := scanYAMLStreamWithTrim(block, depth, budget); berr != nil {
				return berr
			}
		}
		// Inspect subsequent `---` documents even if leading/trailing prose prevented decoding from offset 0.
		if strings.Contains(s, "\n---") {
			for idx := strings.Index(s, "\n---"); idx >= 0; {
				if err := consumeScanBudget(budget); err != nil {
					return err
				}
				seg := s[idx+1:]
				if _, derr := scanYAMLStreamWithTrim(seg, depth, budget); derr != nil {
					return derr
				}
				next := strings.Index(seg[3:], "\n---")
				if next < 0 {
					break
				}
				idx += 4 + next
			}
		}
		// Inspect contiguous YAML spans surrounded by leading and/or trailing prose (both raw and blockquote-stripped).
		if strings.Contains(s, "\n") {
			for _, span := range extractContiguousYAMLSpans(s) {
				if err := consumeScanBudget(budget); err != nil {
					return err
				}
				if _, perr := scanYAMLStreamWithTrim(span, depth, budget); perr != nil {
					return perr
				}
			}
		}
		// Also inspect embedded flow mappings `{...}` and flow sequences `[...]` inside prose where full-string YAML unmarshal fails.
		if strings.ContainsAny(s, "{[") {
			for idx := 0; idx < len(s); idx++ {
				openCh := s[idx]
				var closeCh byte
				switch openCh {
				case '{':
					closeCh = '}'
				case '[':
					closeCh = ']'
				default:
					continue
				}
				braceDepth := 0
				inQuote := byte(0)
				end := -1
				for j := idx; j < len(s); j++ {
					ch := s[j]
					if inQuote != 0 {
						if inQuote == '"' && ch == '\\' && j+1 < len(s) {
							j++
							continue
						}
						if ch == inQuote {
							inQuote = 0
						}
						continue
					}
					if ch == '"' || ch == '\'' {
						inQuote = ch
						continue
					}
					if ch == openCh {
						braceDepth++
					} else if ch == closeCh {
						braceDepth--
						if braceDepth == 0 {
							end = j
							break
						}
					}
				}
				if end > idx {
					if err := consumeScanBudget(budget); err != nil {
						return err
					}
					var sub yaml.Node
					if err := yaml.Unmarshal([]byte(s[idx:end+1]), &sub); err == nil && sub.Kind == yaml.DocumentNode && len(sub.Content) > 0 &&
						(sub.Content[0].Kind == yaml.MappingNode || sub.Content[0].Kind == yaml.SequenceNode) {
						if _, serr := scanYAMLNodeNoSecrets(&sub, false, depth+1, budget); serr != nil {
							return serr
						}
						// R23 P1-01: Only jump past `end` when the outer container parsed & scanned completely;
						// invalid outer brackets (e.g. `[bad [tool, --password, DUMMY]]`) continue scanning inner containers!
						idx = end
					}
				}
			}
		}
	}
	// 2. Fallback line-based block scanner for embedded YAML snippets inside prose.
	type yamlBlock struct {
		indent           int
		hasSensitiveName bool
		values           []string
	}
	var stack []yamlBlock
	flushBlock := func(b yamlBlock) error {
		if b.hasSensitiveName {
			for _, v := range b.values {
				tv := strings.TrimSpace(v)
				if tv != "" && !safeRedactionValue.MatchString(tv) {
					return errors.New("payload rejected: YAML credential pair holds non-redacted value")
				}
			}
		}
		return nil
	}
	for _, rawLine := range strings.Split(s, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if trimmed == "---" || trimmed == "..." {
			for len(stack) > 0 {
				if err := flushBlock(stack[len(stack)-1]); err != nil {
					return err
				}
				stack = stack[:len(stack)-1]
			}
			continue
		}
		indent := 0
		pos := 0
		for pos < len(rawLine) && (rawLine[pos] == ' ' || rawLine[pos] == '\t') {
			if rawLine[pos] == '\t' {
				indent += 2
			} else {
				indent++
			}
			pos++
		}
		isListItem := false
		if pos < len(rawLine) && rawLine[pos] == '-' && (pos+1 == len(rawLine) || rawLine[pos+1] == ' ' || rawLine[pos+1] == '\t') {
			isListItem = true
			pos++
			indent++
			for pos < len(rawLine) && (rawLine[pos] == ' ' || rawLine[pos] == '\t') {
				if rawLine[pos] == '\t' {
					indent += 2
				} else {
					indent++
				}
				pos++
			}
		}
		rest := strings.TrimSpace(rawLine[pos:])
		colonIdx := strings.IndexByte(rest, ':')
		if colonIdx <= 0 {
			continue
		}
		if colonIdx+1 < len(rest) && rest[colonIdx+1] != ' ' && rest[colonIdx+1] != '\t' {
			continue
		}
		key := strings.Trim(strings.TrimSpace(rest[:colonIdx]), `"'`)
		val := parseYAMLScalarValue(rest[colonIdx+1:])

		for len(stack) > 0 {
			top := stack[len(stack)-1]
			if top.indent > indent || (isListItem && top.indent >= indent) {
				if err := flushBlock(top); err != nil {
					return err
				}
				stack = stack[:len(stack)-1]
			} else {
				break
			}
		}
		if len(stack) == 0 || stack[len(stack)-1].indent < indent {
			stack = append(stack, yamlBlock{indent: indent})
		}
		cur := &stack[len(stack)-1]
		if strings.EqualFold(key, "name") || strings.EqualFold(key, "key") {
			if val != "" && isSensitiveKeyName(strings.TrimSpace(val)) {
				cur.hasSensitiveName = true
			}
		}
		if strings.EqualFold(key, "value") || strings.EqualFold(key, "raw") {
			if val != "" {
				cur.values = append(cur.values, val)
			}
		}
	}
	for len(stack) > 0 {
		if err := flushBlock(stack[len(stack)-1]); err != nil {
			return err
		}
		stack = stack[:len(stack)-1]
	}
	return nil
}

func checkDecodedValueNoSecrets(v any, depth int) error {
	budget := maxSecretScanOps
	_, err := checkDecodedValueNoSecretsFlag(v, false, depth, &budget)
	return err
}

func checkDecodedValueNoSecretsFlag(v any, underSensitiveKey bool, depth int, budget *int) (containerSecretSummary, error) {
	if depth > maxSecretScanDepth {
		return containerSecretSummary{}, errors.New("payload rejected: nesting depth exceeds secret inspection limit")
	}
	if err := consumeScanBudget(budget); err != nil {
		return containerSecretSummary{}, err
	}
	switch val := v.(type) {
	case string:
		trimmed := strings.TrimSpace(val)
		nonRedacted := trimmed != "" && !safeRedactionValue.MatchString(trimmed)
		if underSensitiveKey && nonRedacted {
			return containerSecretSummary{}, errors.New("payload rejected: sensitive credential key holds non-redacted value")
		}
		if err := checkInlineCLIFlagSecret(val); err != nil {
			return containerSecretSummary{}, err
		}
		if err := checkStandaloneEnvSecret(val); err != nil {
			return containerSecretSummary{}, err
		}
		if err := checkNoSecretsDepthBudget(val, depth, budget); err != nil {
			return containerSecretSummary{}, err
		}
		return summarizeScalarForContainers(val), nil
	case json.Number:
		trimmed := strings.TrimSpace(val.String())
		nonRedacted := trimmed != ""
		if underSensitiveKey && nonRedacted {
			return containerSecretSummary{}, errors.New("payload rejected: sensitive credential key holds non-redacted value")
		}
		return containerSecretSummary{hasNonRedactedVal: nonRedacted, isScalarNonRedactedArg: nonRedacted}, nil
	case float64:
		if underSensitiveKey {
			return containerSecretSummary{}, errors.New("payload rejected: sensitive credential key holds non-redacted value")
		}
		return containerSecretSummary{hasNonRedactedVal: true, isScalarNonRedactedArg: true}, nil
	case []any:
		var summary containerSecretSummary
		prevWasSensitiveFlag := false
		prevWasUserPassFlag := false
		sawCurlCmd := false
		for _, item := range val {
			childSum, err := checkDecodedValueNoSecretsFlag(item, underSensitiveKey, depth+1, budget)
			if err != nil {
				return containerSecretSummary{}, err
			}
			if childSum.isScalarCurlCmd {
				sawCurlCmd = true
			}
			if sawCurlCmd && childSum.isScalarCurlInlineSecret {
				return containerSecretSummary{}, errors.New("payload rejected: matched plaintext CLI user:password credential option in argv sequence")
			}
			if prevWasSensitiveFlag && childSum.isScalarNonRedactedArg && !childSum.isScalarSafeCLIFlag {
				return containerSecretSummary{}, errors.New("payload rejected: matched plaintext CLI credential option in argv sequence")
			}
			if prevWasUserPassFlag && (childSum.isScalarNonRedactedUserPass || (sawCurlCmd && childSum.isScalarNumericUserPass)) {
				return containerSecretSummary{}, errors.New("payload rejected: matched plaintext CLI user:password credential option in argv sequence")
			}
			prevWasSensitiveFlag = childSum.isScalarSensitiveFlag
			prevWasUserPassFlag = childSum.isScalarUserPassFlag || (sawCurlCmd && childSum.isScalarBundledCurlUserFlag)
			if childSum.hasSensitiveName {
				summary.hasSensitiveName = true
			}
			if childSum.hasNonRedactedVal {
				summary.hasNonRedactedVal = true
			}
		}
		return summary, nil
	case map[string]any:
		hasSensitivePairName := false
		hasNonRedactedPairValue := false
		var summary containerSecretSummary
		for k, item := range val {
			if err := checkNoSecretsDepthBudget(k, depth+1, budget); err != nil {
				return containerSecretSummary{}, err
			}
			tk := strings.TrimSpace(k)
			childSensitive := underSensitiveKey || isSensitiveKeyName(tk)
			childSum, err := checkDecodedValueNoSecretsFlag(item, childSensitive, depth+1, budget)
			if err != nil {
				return containerSecretSummary{}, err
			}
			if strings.EqualFold(tk, "name") || strings.EqualFold(tk, "key") {
				if childSum.hasSensitiveName {
					hasSensitivePairName = true
				}
			}
			if strings.EqualFold(tk, "value") || strings.EqualFold(tk, "raw") {
				if childSum.hasNonRedactedVal {
					hasNonRedactedPairValue = true
				}
			}
			if childSum.hasSensitiveName {
				summary.hasSensitiveName = true
			}
			if childSum.hasNonRedactedVal {
				summary.hasNonRedactedVal = true
			}
		}
		if hasSensitivePairName && hasNonRedactedPairValue {
			return containerSecretSummary{}, errors.New("payload rejected: sensitive credential pair holds non-redacted value")
		}
		return summary, nil
	}
	return containerSecretSummary{}, nil
}

func checkJudgeInputNoSecrets(in JudgeInput) error {
	for _, s := range []string{in.ProjectID, in.RecordedAt, in.RootThreadID, in.RunID, in.TaskFinishedAt, in.Kind, in.Status, in.DismissReason} {
		if err := checkNoSecrets(s); err != nil {
			return err
		}
	}
	for slug, item := range in.Judgments {
		if err := checkNoSecrets(slug); err != nil {
			return err
		}
		for _, s := range []string{item.Label, item.Category, item.Summary} {
			if err := checkNoSecrets(s); err != nil {
				return err
			}
		}
		for _, ref := range item.EvidenceRefs {
			if err := checkNoSecrets(ref); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkFindingInputNoSecrets(in FindingInput) error {
	for _, s := range []string{in.ProjectID, in.RecordedAt, in.MergedAt, in.Event, in.Finding.Category, in.Finding.RefType, in.Finding.RefURL, in.Finding.MergedAt, in.Finding.Note} {
		if err := checkNoSecrets(s); err != nil {
			return err
		}
	}
	for _, c := range in.Finding.Categories {
		if err := checkNoSecrets(c); err != nil {
			return err
		}
	}
	for _, tk := range in.Finding.TaskKeys {
		if err := checkNoSecrets(tk); err != nil {
			return err
		}
	}
	return nil
}

func checkEventNoSecretsAndBounds(ev LedgerEvent) error {
	checkLen := func(name, val string, maxLen int) error {
		if len(val) > maxLen {
			return fmt.Errorf("%s exceeds max length %d", name, maxLen)
		}
		return checkNoSecrets(val)
	}

	if err := checkLen("projectId", ev.ProjectID, maxIDLen); err != nil {
		return err
	}
	if err := checkLen("dismissReason", ev.DismissReason, maxKindLen); err != nil {
		return err
	}
	if err := checkLen("eventId", ev.EventID, maxIDLen); err != nil {
		return err
	}
	if err := checkLen("supersedesEventId", ev.SupersedesEventID, maxIDLen); err != nil {
		return err
	}
	if ev.Task != nil {
		if err := checkLen("task.rootThreadId", ev.Task.RootThreadID, maxIDLen); err != nil {
			return err
		}
		if err := checkLen("task.runId", ev.Task.RunID, maxIDLen); err != nil {
			return err
		}
		if err := checkLen("task.kind", ev.Task.Kind, maxKindLen); err != nil {
			return err
		}
		if err := checkLen("task.status", ev.Task.Status, maxKindLen); err != nil {
			return err
		}
	}
	if ev.Factory != nil {
		if err := checkLen("factory.revision", ev.Factory.Revision, maxIDLen); err != nil {
			return err
		}
		if err := checkLen("factory.digest", ev.Factory.Digest, maxIDLen); err != nil {
			return err
		}
		if err := checkLen("factory.judgeDriver", ev.Factory.JudgeDriver, maxIDLen); err != nil {
			return err
		}
		if err := checkLen("factory.judgeModel", ev.Factory.JudgeModel, maxIDLen); err != nil {
			return err
		}
	}
	for slug, sc := range ev.Scores {
		if err := checkLen("scorer."+slug+".rubricDigest", sc.RubricDigest, maxIDLen); err != nil {
			return err
		}
		if err := checkLen("scorer."+slug+".label", sc.Label, maxIDLen); err != nil {
			return err
		}
		if err := checkLen("scorer."+slug+".category", sc.Category, maxIDLen); err != nil {
			return err
		}
		if err := checkLen("scorer."+slug+".summary", sc.Summary, maxSummaryLen); err != nil {
			return err
		}
		for _, ref := range sc.EvidenceRefs {
			if err := checkLen("scorer."+slug+".evidenceRef", ref, maxEvidenceRefLen); err != nil {
				return err
			}
		}
	}
	if ev.Finding != nil {
		if err := checkLen("finding.category", ev.Finding.Category, maxIDLen); err != nil {
			return err
		}
		if err := checkLen("finding.refType", ev.Finding.RefType, maxKindLen); err != nil {
			return err
		}
		if err := checkLen("finding.refUrl", ev.Finding.RefURL, maxURLLen); err != nil {
			return err
		}
		if err := checkLen("finding.mergedAt", ev.Finding.MergedAt, maxIDLen); err != nil {
			return err
		}
		if err := checkLen("finding.note", ev.Finding.Note, maxFindingNoteLen); err != nil {
			return err
		}
		for _, c := range ev.Finding.Categories {
			if err := checkLen("finding.categories[]", c, maxIDLen); err != nil {
				return err
			}
		}
		for _, tk := range ev.Finding.TaskKeys {
			if err := checkLen("finding.taskKeys[]", tk, maxTaskKeyLen); err != nil {
				return err
			}
		}
	}

	raw, err := marshalJSONNoEscape(ev)
	if err != nil {
		return err
	}
	if len(raw) > maxLedgerLineBytes {
		return fmt.Errorf("serialized event size %d bytes exceeds max single-line limit %d bytes", len(raw), maxLedgerLineBytes)
	}
	if err := checkNoSecrets(string(raw)); err != nil {
		return err
	}
	var obj any
	if json.Unmarshal(raw, &obj) == nil {
		if err := checkDecodedValueNoSecrets(obj, 0); err != nil {
			return err
		}
	}
	return nil
}

// validateRawLedgerEventLine validates RAW JSON bytes against ledger-event.schema.json FIRST,
// then verifies semantic consistency (finishedAt format, rubricDigest bounds, score vs passed consistency).
func validateRawLedgerEventLine(loaded *LoadedFactory, rawLine []byte) (LedgerEvent, error) {
	if len(rawLine) > maxLedgerLineBytes {
		return LedgerEvent{}, fmt.Errorf("ledger line size %d exceeds max %d bytes", len(rawLine), maxLedgerLineBytes)
	}
	if err := scanJSONTokensNoSecrets(rawLine, true, 0); err != nil {
		return LedgerEvent{}, err
	}
	var rawObj any
	dec := json.NewDecoder(bytes.NewReader(rawLine))
	dec.UseNumber()
	if err := dec.Decode(&rawObj); err != nil {
		return LedgerEvent{}, fmt.Errorf("invalid JSON: %w", err)
	}
	if _, isMap := rawObj.(map[string]any); !isMap {
		return LedgerEvent{}, errors.New("ledger line must be a JSON object")
	}
	if loaded != nil && loaded.Schemas != nil && loaded.Schemas.ledgerEvent != nil {
		if err := loaded.Schemas.ledgerEvent.Validate(rawObj); err != nil {
			return LedgerEvent{}, fmt.Errorf("ledger-event schema validation failed: %w", err)
		}
	}

	var ev LedgerEvent
	if err := json.Unmarshal(rawLine, &ev); err != nil {
		return LedgerEvent{}, err
	}
	if ev.SchemaVersion != 2 {
		return LedgerEvent{}, fmt.Errorf("unsupported schemaVersion %d", ev.SchemaVersion)
	}
	if strings.TrimSpace(ev.EventID) == "" || len(ev.EventID) < 8 {
		return LedgerEvent{}, errors.New("missing or too-short eventId")
	}
	if err := validateIdentityComponent("projectId", ev.ProjectID, true); err != nil {
		return LedgerEvent{}, err
	}
	if ev.Task != nil {
		if err := validateThreadIDCanonical("task.rootThreadId", ev.Task.RootThreadID); err != nil {
			return LedgerEvent{}, err
		}
		if err := validateIdentityComponent("task.runId", ev.Task.RunID, true); err != nil {
			return LedgerEvent{}, err
		}
	}
	recTime, err := parseTimestamp(ev.RecordedAt)
	if err != nil {
		return LedgerEvent{}, errors.New("invalid recordedAt timestamp")
	}
	var finTime time.Time
	hasFinTime := false
	if ev.Task != nil && strings.TrimSpace(ev.Task.FinishedAt) != "" {
		ft, ferr := parseTimestamp(ev.Task.FinishedAt)
		if ferr != nil {
			return LedgerEvent{}, errors.New("invalid task.finishedAt timestamp")
		}
		finTime = ft
		hasFinTime = true
	}
	if ev.SupersedesEventID != "" && ev.SupersedesEventID == ev.EventID {
		return LedgerEvent{}, errors.New("supersedesEventId must not equal eventId")
	}
	isV1Source := ev.Source == "v1_migration"
	if isV1Source && ev.SupersedesEventID != "" {
		return LedgerEvent{}, errors.New("v1_migration events must not set supersedesEventId")
	}
	if ev.Event != "evidence_dismissed" && strings.TrimSpace(ev.DismissReason) != "" {
		return LedgerEvent{}, fmt.Errorf("%s must not set dismissReason", ev.Event)
	}
	switch ev.Event {
	case "task_scored":
		if ev.Finding != nil {
			return LedgerEvent{}, errors.New("task_scored must not include finding payload")
		}
		if ev.Task == nil || strings.TrimSpace(ev.Task.RootThreadID) == "" || strings.TrimSpace(ev.Task.RunID) == "" {
			return LedgerEvent{}, errors.New("task_scored requires task.rootThreadId and task.runId")
		}
		if embProj := embeddedThreadProject(ev.Task.RootThreadID); embProj != "" && embProj != strings.TrimSpace(ev.ProjectID) {
			return LedgerEvent{}, errors.New("task_scored task.rootThreadId project prefix does not match event projectId")
		}
		// P1-E: task_scored MUST have evidenceComplete == true and non-migration events MUST NOT use reserved runId "legacy".
		if ev.EvidenceComplete == nil || !*ev.EvidenceComplete {
			return LedgerEvent{}, errors.New("task_scored requires evidenceComplete=true")
		}
		if isV1Source {
			if ev.Task.RunID != "legacy" || ev.Task.Status != "legacy" || !hasFinTime {
				return LedgerEvent{}, errors.New(`v1_migration task_scored requires runId="legacy", status="legacy", and non-empty finishedAt`)
			}
			if !recTime.Equal(finTime) {
				return LedgerEvent{}, errors.New("v1_migration task_scored recordedAt must match task.finishedAt instant")
			}
			if len(ev.Scores) != len(frozenV1Scorers) {
				return LedgerEvent{}, fmt.Errorf("v1_migration task_scored must contain all %d frozen V1 scorers", len(frozenV1Scorers))
			}
			for reqSlug := range frozenV1Scorers {
				if _, ok := ev.Scores[reqSlug]; !ok {
					return LedgerEvent{}, fmt.Errorf("v1_migration task_scored missing required frozen V1 scorer %q", reqSlug)
				}
			}
		} else if strings.EqualFold(strings.TrimSpace(ev.Task.RunID), "legacy") {
			return LedgerEvent{}, errors.New(`non-migration task_scored must not use reserved runId "legacy"`)
		} else if strings.EqualFold(strings.TrimSpace(ev.Task.RunID), "latest") {
			return LedgerEvent{}, errors.New(`task_scored must not use synthetic runId "latest"`)
		}
		claimsCurrentFactory := !isV1Source && loaded != nil && ev.Factory != nil && strings.TrimSpace(ev.Factory.Digest) == loaded.Digest
		if !isV1Source {
			// R25 P2-05 & R26 P1-01: Reserve "legacy" strictly for V1 migration, always validate live statuses
			// against the backward-compatible schema ledger contract, and enforce the CURRENT factory's narrowed
			// selfImprovement.statuses only when the event claims the current Factory Digest!
			taskStatus := strings.TrimSpace(ev.Task.Status)
			if strings.EqualFold(taskStatus, "legacy") {
				return LedgerEvent{}, errors.New(`non-migration task_scored must not use reserved status "legacy"`)
			}
			if !schemaValidLiveTaskStatuses[taskStatus] {
				return LedgerEvent{}, fmt.Errorf("live task_scored status %q is not a valid live task status", safeDiagValue(taskStatus))
			}
			if claimsCurrentFactory && !allowedLiveTaskStatuses(loaded)[taskStatus] {
				return LedgerEvent{}, fmt.Errorf("live task_scored status %q is not in configured selfImprovement.statuses", safeDiagValue(taskStatus))
			}
			// R25 P1-06: Require complete factory and judge attribution on every live task_scored event.
			if ev.Factory == nil || strings.TrimSpace(ev.Factory.Digest) == "" ||
				strings.TrimSpace(ev.Factory.JudgeDriver) == "" || strings.TrimSpace(ev.Factory.JudgeModel) == "" {
				return LedgerEvent{}, errors.New("live task_scored requires factory.digest, factory.judgeDriver, and factory.judgeModel")
			}
		}
		if len(ev.Scores) == 0 {
			return LedgerEvent{}, errors.New("task_scored requires non-empty scores")
		}
		for slug, sc := range ev.Scores {
			if math.IsNaN(sc.Score) || math.IsInf(sc.Score, 0) || sc.Score < 0 || sc.Score > 1 ||
				math.IsNaN(sc.PassingScore) || math.IsInf(sc.PassingScore, 0) || sc.PassingScore < 0 || sc.PassingScore > 1 {
				return LedgerEvent{}, fmt.Errorf("scorer %q score/passingScore out of range [0,1]", slug)
			}
			expectedPassed := sc.Score >= sc.PassingScore
			if sc.Passed != expectedPassed {
				return LedgerEvent{}, fmt.Errorf("scorer %q passed=%v inconsistent with score=%.4f passingScore=%.4f", slug, sc.Passed, sc.Score, sc.PassingScore)
			}
			if strings.TrimSpace(sc.Category) == "" {
				return LedgerEvent{}, fmt.Errorf("scorer %q requires non-empty category", slug)
			}
			if !sc.Passed && sc.Applicable && strings.TrimSpace(sc.Category) == "pass" {
				return LedgerEvent{}, fmt.Errorf("scorer %q failing applicable score must not use category \"pass\"", slug)
			}
			if isV1Source || strings.HasPrefix(sc.RubricDigest, "v1-legacy-frozen:") {
				if !isV1Source {
					return LedgerEvent{}, fmt.Errorf("scorer %q uses frozen V1 rubricDigest on non-migration event", slug)
				}
				spec, ok := frozenV1Scorers[slug]
				if !ok {
					return LedgerEvent{}, fmt.Errorf("scorer %q is not a known frozen V1 scorer", slug)
				}
				if sc.RubricDigest != "v1-legacy-frozen:"+slug {
					return LedgerEvent{}, fmt.Errorf("scorer %q has mismatched frozen V1 rubricDigest", slug)
				}
				if sc.Version != spec.version {
					return LedgerEvent{}, fmt.Errorf("scorer %q version=%d inconsistent with frozen V1 version=%d", slug, sc.Version, spec.version)
				}
				expectedLabelScore, validLabel := spec.labels[sc.Label]
				if !validLabel {
					return LedgerEvent{}, fmt.Errorf("scorer %q has invalid frozen V1 label", slug)
				}
				if math.Abs(sc.PassingScore-spec.passingScore) > 1e-6 {
					return LedgerEvent{}, fmt.Errorf("scorer %q passingScore=%.4f inconsistent with frozen V1 passingScore=%.4f", slug, sc.PassingScore, spec.passingScore)
				}
				if sc.Passed != (expectedLabelScore >= spec.passingScore) {
					return LedgerEvent{}, fmt.Errorf("scorer %q passed=%v contradicts frozen V1 label %q", slug, sc.Passed, sc.Label)
				}
				expectedApplicable := !slices.Contains(spec.excludeFromApplicable, sc.Label)
				if sc.Applicable != expectedApplicable {
					return LedgerEvent{}, fmt.Errorf("scorer %q applicable=%v inconsistent with frozen V1 rubric", slug, sc.Applicable)
				}
			} else {
				if strings.TrimSpace(sc.RubricDigest) == "" || strings.TrimSpace(sc.Label) == "" || sc.Version < 1 {
					return LedgerEvent{}, fmt.Errorf("scorer %q requires non-empty rubricDigest, label, and version >= 1", slug)
				}
				if loaded != nil {
					activeSc, activeExists := loaded.Scorers[slug]
					// R25 P1-06: Events claiming the CURRENT Factory Digest MUST bind strictly to known active
					// scorers and exact active rubricDigest so unknown scorers or forged rubricDigest values
					// cannot bypass rubric verification on replay!
					if claimsCurrentFactory {
						if !activeExists {
							return LedgerEvent{}, fmt.Errorf("scorer %q is not defined in current factory %s", slug, loaded.Digest)
						}
						if sc.RubricDigest != activeSc.RubricDigest {
							return LedgerEvent{}, fmt.Errorf("scorer %q rubricDigest %q does not match current factory rubric %s", slug, safeDiagValue(sc.RubricDigest), activeSc.RubricDigest)
						}
					}
					// Verify version, label, score, passingScore, and applicable consistency whenever rubric digest matches active scorer definition.
					if activeExists && sc.RubricDigest == activeSc.RubricDigest {
						expectedVersion := 1
						expectedApplicable := true
						if activeSc.XOpengent != nil {
							if activeSc.XOpengent.Version > 0 {
								expectedVersion = activeSc.XOpengent.Version
							}
							if slices.Contains(activeSc.XOpengent.ExcludeFromApplicable, sc.Label) {
								expectedApplicable = false
							}
						}
						var matched *ScorerLabel
						for i := range activeSc.Labels {
							if activeSc.Labels[i].Value == sc.Label {
								matched = &activeSc.Labels[i]
								break
							}
						}
						if matched == nil ||
							sc.Version != expectedVersion ||
							math.Abs(sc.Score-matched.Score) > 1e-6 ||
							math.Abs(sc.PassingScore-activeSc.PassingScore) > 1e-6 ||
							sc.Applicable != expectedApplicable {
							return LedgerEvent{}, fmt.Errorf("scorer %q fields inconsistent with active rubric %s", slug, activeSc.RubricDigest)
						}
					}
				}
			}
		}
	case "evidence_pending":
		if isV1Source {
			return LedgerEvent{}, errors.New("v1_migration must not emit evidence_pending")
		}
		if ev.SupersedesEventID != "" {
			return LedgerEvent{}, errors.New("evidence_pending must not set supersedesEventId")
		}
		if ev.Finding != nil || len(ev.Scores) > 0 {
			return LedgerEvent{}, errors.New("evidence_pending must not include finding or scores")
		}
		if ev.EvidenceComplete != nil && *ev.EvidenceComplete {
			return LedgerEvent{}, errors.New("evidence_pending must not set evidenceComplete=true")
		}
		if ev.Task == nil || strings.TrimSpace(ev.Task.RootThreadID) == "" || strings.TrimSpace(ev.Task.RunID) == "" {
			return LedgerEvent{}, errors.New("evidence_pending requires task.rootThreadId and task.runId")
		}
		if embProj := embeddedThreadProject(ev.Task.RootThreadID); embProj != "" && embProj != strings.TrimSpace(ev.ProjectID) {
			return LedgerEvent{}, errors.New("evidence_pending task.rootThreadId project prefix does not match event projectId")
		}
		if strings.EqualFold(strings.TrimSpace(ev.Task.RunID), "legacy") {
			return LedgerEvent{}, errors.New(`non-migration evidence_pending must not use reserved runId "legacy"`)
		}
		if strings.EqualFold(strings.TrimSpace(ev.Task.RunID), "latest") {
			return LedgerEvent{}, errors.New(`evidence_pending must not use synthetic runId "latest"`)
		}
		if st := strings.TrimSpace(ev.Task.Status); st != "" {
			if strings.EqualFold(st, "legacy") {
				return LedgerEvent{}, errors.New(`non-migration evidence_pending must not use reserved status "legacy"`)
			}
			if !schemaValidLiveTaskStatuses[st] {
				return LedgerEvent{}, fmt.Errorf("evidence_pending status %q is not a valid live task status", safeDiagValue(st))
			}
			claimsCur := loaded != nil && ev.Factory != nil && strings.TrimSpace(ev.Factory.Digest) == loaded.Digest
			if claimsCur && !allowedLiveTaskStatuses(loaded)[st] {
				return LedgerEvent{}, fmt.Errorf("evidence_pending status %q is not in configured selfImprovement.statuses", safeDiagValue(st))
			}
		}
	case "evidence_dismissed":
		if isV1Source {
			return LedgerEvent{}, errors.New("v1_migration must not emit evidence_dismissed")
		}
		if ev.SupersedesEventID != "" {
			return LedgerEvent{}, errors.New("evidence_dismissed must not set supersedesEventId")
		}
		if ev.Finding != nil || len(ev.Scores) > 0 {
			return LedgerEvent{}, errors.New("evidence_dismissed must not include finding or scores")
		}
		if ev.EvidenceComplete != nil && *ev.EvidenceComplete {
			return LedgerEvent{}, errors.New("evidence_dismissed must not set evidenceComplete=true")
		}
		if ev.Task == nil || strings.TrimSpace(ev.Task.RootThreadID) == "" || strings.TrimSpace(ev.Task.RunID) == "" {
			return LedgerEvent{}, errors.New("evidence_dismissed requires task.rootThreadId and task.runId")
		}
		if embProj := embeddedThreadProject(ev.Task.RootThreadID); embProj != "" && embProj != strings.TrimSpace(ev.ProjectID) {
			return LedgerEvent{}, errors.New("evidence_dismissed task.rootThreadId project prefix does not match event projectId")
		}
		if strings.EqualFold(strings.TrimSpace(ev.Task.RunID), "legacy") {
			return LedgerEvent{}, errors.New(`non-migration evidence_dismissed must not use reserved runId "legacy"`)
		}
		if strings.EqualFold(strings.TrimSpace(ev.Task.RunID), "latest") {
			return LedgerEvent{}, errors.New(`evidence_dismissed must not use synthetic runId "latest"`)
		}
		if st := strings.TrimSpace(ev.Task.Status); st != "" {
			if strings.EqualFold(st, "legacy") {
				return LedgerEvent{}, errors.New(`non-migration evidence_dismissed must not use reserved status "legacy"`)
			}
			if !schemaValidLiveTaskStatuses[st] {
				return LedgerEvent{}, fmt.Errorf("evidence_dismissed status %q is not a valid live task status", safeDiagValue(st))
			}
			claimsCur := loaded != nil && ev.Factory != nil && strings.TrimSpace(ev.Factory.Digest) == loaded.Digest
			if claimsCur && !allowedLiveTaskStatuses(loaded)[st] {
				return LedgerEvent{}, fmt.Errorf("evidence_dismissed status %q is not in configured selfImprovement.statuses", safeDiagValue(st))
			}
		}
		switch ev.DismissReason {
		case "covered_by_v1_legacy_cutoff":
			if !hasFinTime {
				return LedgerEvent{}, errors.New("evidence_dismissed with covered_by_v1_legacy_cutoff requires task.finishedAt")
			}
		case "excluded_self_improvement", "not_applicable":
		default:
			return LedgerEvent{}, errors.New("evidence_dismissed requires valid dismissReason")
		}
	case "finding_observed", "proposal_created", "pr_opened", "pr_merged", "pr_closed", "verification_completed", "finding_reopened":
		if ev.SupersedesEventID != "" {
			return LedgerEvent{}, fmt.Errorf("%s must not set supersedesEventId", ev.Event)
		}
		isAllowedV1Issue := ev.Event == "finding_observed" && ev.Finding != nil && ev.Finding.RefType == "issue"
		if isV1Source && ev.Event != "pr_opened" && ev.Event != "pr_merged" && !isAllowedV1Issue {
			return LedgerEvent{}, fmt.Errorf("v1_migration must not emit %s", ev.Event)
		}
		if ev.Task != nil || len(ev.Scores) > 0 {
			return LedgerEvent{}, fmt.Errorf("%s must not include task or scores", ev.Event)
		}
		if ev.Finding == nil {
			return LedgerEvent{}, fmt.Errorf("%s requires finding payload", ev.Event)
		}
		if _, err := normalizeFindingCategories(ev.Finding); err != nil {
			return LedgerEvent{}, fmt.Errorf("%s: %w", ev.Event, err)
		}
		if len(ev.Finding.Categories) > 0 {
			seen := make(map[string]bool, len(ev.Finding.Categories))
			for _, rawCat := range ev.Finding.Categories {
				c := strings.TrimSpace(rawCat)
				if c == "" || seen[c] {
					return LedgerEvent{}, fmt.Errorf("%s finding.categories contains empty or duplicate entry", ev.Event)
				}
				seen[c] = true
			}
		}
		if isV1Source && len(ev.Finding.TaskKeys) == 0 {
			return LedgerEvent{}, fmt.Errorf("v1_migration %s requires non-empty finding.taskKeys", ev.Event)
		}
		seenTK := make(map[string]bool, len(ev.Finding.TaskKeys))
		evProj := strings.TrimSpace(ev.ProjectID)
		for _, tk := range ev.Finding.TaskKeys {
			parts := strings.Split(tk, "|")
			if len(parts) != 3 {
				return LedgerEvent{}, fmt.Errorf("%s finding.taskKeys entry must have exact 3-part format <projectId>|<rootThreadId>|<runId>", ev.Event)
			}
			if err := validateIdentityComponent("finding.taskKeys.projectId", parts[0], true); err != nil {
				return LedgerEvent{}, err
			}
			if len(parts[0]) > maxIDLen || len(parts[1]) > maxIDLen || len(parts[2]) > maxIDLen {
				return LedgerEvent{}, fmt.Errorf("%s finding.taskKeys component exceeds max length %d", ev.Event, maxIDLen)
			}
			if err := validateThreadIDCanonical("finding.taskKeys.rootThreadId", parts[1]); err != nil {
				return LedgerEvent{}, err
			}
			if err := validateIdentityComponent("finding.taskKeys.runId", parts[2], true); err != nil {
				return LedgerEvent{}, err
			}
			if parts[0] != evProj {
				return LedgerEvent{}, fmt.Errorf("%s finding.taskKeys entry does not match projectId", ev.Event)
			}
			if embProj := embeddedThreadProject(parts[1]); embProj != "" && embProj != evProj {
				return LedgerEvent{}, fmt.Errorf("%s finding.taskKeys entry embeds foreign project prefix", ev.Event)
			}
			if seenTK[tk] {
				return LedgerEvent{}, fmt.Errorf("%s finding.taskKeys contains duplicate entry", ev.Event)
			}
			seenTK[tk] = true
			if isV1Source && parts[2] != "legacy" {
				return LedgerEvent{}, fmt.Errorf("v1_migration %s finding.taskKeys must reference legacy tasks", ev.Event)
			}
		}
		if strings.TrimSpace(ev.Finding.MergedAt) != "" {
			if ev.Event != "pr_merged" {
				return LedgerEvent{}, fmt.Errorf("%s must not set finding.mergedAt", ev.Event)
			}
			if _, merr := parseTimestamp(ev.Finding.MergedAt); merr != nil {
				return LedgerEvent{}, errors.New("invalid finding.mergedAt timestamp")
			}
		}
		// P1-E: Replay validates remediation refType/refUrl identically to write side (including explicit refType)!
		refType := ev.Finding.RefType
		if (ev.Event == "pr_opened" || ev.Event == "pr_merged" || ev.Event == "pr_closed") && refType == "" {
			return LedgerEvent{}, fmt.Errorf("%s requires explicit finding.refType", ev.Event)
		}
		if refType == "" && ev.Finding.RefURL != "" {
			refType = classifyRefURL(ev.Finding.RefURL)
		}
		if isV1Source && ev.Event == "pr_merged" && refType != "commit" && refType != "legacy" {
			return LedgerEvent{}, errors.New(`v1_migration pr_merged requires refType in commit|legacy`)
		}
		if err := validateRefURLForFinding(ev.Source, ev.Event, refType, ev.Finding.RefURL); err != nil {
			return LedgerEvent{}, err
		}
	default:
		return LedgerEvent{}, fmt.Errorf("unknown ledger event type %q", ev.Event)
	}
	if err := checkEventNoSecretsAndBounds(ev); err != nil {
		return LedgerEvent{}, err
	}
	return ev, nil
}

func validateLedgerEventStruct(loaded *LoadedFactory, ev LedgerEvent) ([]byte, error) {
	if err := checkEventNoSecretsAndBounds(ev); err != nil {
		return nil, err
	}
	raw, err := marshalJSONNoEscape(ev)
	if err != nil {
		return nil, err
	}
	if _, err := validateRawLedgerEventLine(loaded, raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func deterministicEventID(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = h.Write([]byte(p))
		_, _ = h.Write([]byte{0})
	}
	return "evt_" + hex.EncodeToString(h.Sum(nil))[:24]
}

// encodeCanonicalCategoriesForID encodes a canonical category slice unambiguously for deterministicEventID
// while preserving byte-for-byte idempotency with historical comma-free category arrays (R24 P2-04).
func encodeCanonicalCategoriesForID(cats []string) string {
	joined := strings.Join(cats, ",")
	needsTagged := strings.HasPrefix(joined, "v2:")
	if !needsTagged {
		for _, c := range cats {
			if strings.Contains(c, ",") {
				needsTagged = true
				break
			}
		}
	}
	if !needsTagged {
		return joined
	}
	raw, err := marshalJSONNoEscape(cats)
	if err != nil {
		return "v2:" + joined
	}
	return "v2:" + string(raw)
}

func readLedgerEvents(dir string, loaded *LoadedFactory) ([]LedgerEvent, int, error) {
	root, err := openLedgerRoot(dir, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = root.Close() }()
	events, corrupt, _, rerr := readLedgerEventsFromRoot(root, loaded)
	return events, corrupt, rerr
}

type replayCauseKey struct {
	projectID string
	category  string
}

type liveTaskWatermark struct {
	hasFin    bool
	finTime   time.Time
	isPending bool
}

type replayRefRec struct {
	refKey     string
	refURL     string
	status     string // pr_open | merged | closed | reopened
	everMerged bool
	mergedAt   time.Time
}

type replayCauseState struct {
	refs         map[string]*replayRefRec
	refOrder     []string
	activeRefKey string
}

type replayIntegrityState struct {
	seenIDs              map[string]LedgerEvent
	taskScores           map[string]map[string]LedgerScore
	latestScorerEvent    map[string]map[string]string
	taskFinishedAt       map[string]time.Time
	taskEffectiveTime    map[string]time.Time
	hasScoredFinishedAt  map[string]bool
	latestTimestampEvent map[string]string
	supersededPendingIDs map[string]bool
	failedByCause        map[replayCauseKey]map[string]bool
	knownRefsByCause     map[replayCauseKey][]string
	causes               map[replayCauseKey]*replayCauseState
	legacyCutoffs        map[string]time.Time
	liveByThread         map[string][]liveTaskWatermark
	dismissedTasks       map[string]string
}

func newReplayIntegrityState() *replayIntegrityState {
	return &replayIntegrityState{
		seenIDs:              map[string]LedgerEvent{},
		taskScores:           map[string]map[string]LedgerScore{},
		latestScorerEvent:    map[string]map[string]string{},
		taskFinishedAt:       map[string]time.Time{},
		taskEffectiveTime:    map[string]time.Time{},
		hasScoredFinishedAt:  map[string]bool{},
		latestTimestampEvent: map[string]string{},
		supersededPendingIDs: map[string]bool{},
		failedByCause:        map[replayCauseKey]map[string]bool{},
		knownRefsByCause:     map[replayCauseKey][]string{},
		causes:               map[replayCauseKey]*replayCauseState{},
		legacyCutoffs:        map[string]time.Time{},
		liveByThread:         map[string][]liveTaskWatermark{},
		dismissedTasks:       map[string]string{},
	}
}

func ensureReplayCause(rs *replayIntegrityState, ck replayCauseKey) *replayCauseState {
	cs, ok := rs.causes[ck]
	if !ok {
		cs = &replayCauseState{refs: map[string]*replayRefRec{}}
		rs.causes[ck] = cs
	}
	return cs
}

func findMatchingReplayRef(cs *replayCauseState, targetURL string) (string, *replayRefRec, refMatchKind) {
	if cs == nil || targetURL == "" {
		return "", nil, refNoMatch
	}
	if rr, ok := cs.refs[targetURL]; ok {
		return targetURL, rr, refUniqueMatch
	}
	var matchedKey string
	var matchedRec *replayRefRec
	matchCount := 0
	for _, rk := range cs.refOrder {
		rr := cs.refs[rk]
		if rr.refURL != "" && sameCanonicalRef(rr.refURL, targetURL) {
			matchedKey = rk
			matchedRec = rr
			matchCount++
		}
	}
	switch matchCount {
	case 0:
		return "", nil, refNoMatch
	case 1:
		return matchedKey, matchedRec, refUniqueMatch
	default:
		return "", nil, refAmbiguous
	}
}

func selectLatestMergedReplayRef(cs *replayCauseState) (*replayRefRec, bool) {
	if cs == nil {
		return nil, false
	}
	var best *replayRefRec
	for _, rk := range cs.refOrder {
		rr := cs.refs[rk]
		if rr.status != "merged" {
			continue
		}
		if best == nil || rr.mergedAt.After(best.mergedAt) {
			best = rr
			continue
		}
		if rr.mergedAt.Equal(best.mergedAt) {
			aID := rr.refURL
			if aID == "" {
				aID = rr.refKey
			}
			bID := best.refURL
			if bID == "" {
				bID = best.refKey
			}
			if aID > bID {
				best = rr
			}
		}
	}
	return best, best != nil
}

func hasOpenReplayRef(cs *replayCauseState) bool {
	if cs == nil {
		return false
	}
	for _, rk := range cs.refOrder {
		if cs.refs[rk].status == "pr_open" {
			return true
		}
	}
	return false
}

func hasActiveOpenOrMergedReplayRef(cs *replayCauseState) bool {
	if cs == nil {
		return false
	}
	for _, rk := range cs.refOrder {
		st := cs.refs[rk].status
		if st == "pr_open" || st == "merged" {
			return true
		}
	}
	return false
}

func reconcileReplayActiveRef(cs *replayCauseState, fallbackReopened bool) {
	if cs == nil {
		return
	}
	nextOpen := ""
	for _, rk := range cs.refOrder {
		if cs.refs[rk].status == "pr_open" {
			nextOpen = rk
		}
	}
	if nextOpen != "" {
		cs.activeRefKey = nextOpen
		return
	}
	if !fallbackReopened {
		if lm, ok := selectLatestMergedReplayRef(cs); ok {
			cs.activeRefKey = lm.refKey
			return
		}
	}
	cs.activeRefKey = ""
}

func (rs *replayIntegrityState) applyAndValidate(ev LedgerEvent) error {
	evProj := strings.TrimSpace(ev.ProjectID)
	if _, dup := rs.seenIDs[ev.EventID]; dup {
		return fmt.Errorf("duplicate eventId %s", ev.EventID)
	}
	if ev.SupersedesEventID != "" {
		if ev.Event != "task_scored" || ev.Source == "v1_migration" {
			return errors.New("supersedesEventId is only valid on live task_scored events")
		}
		pred, ok := rs.seenIDs[ev.SupersedesEventID]
		if !ok {
			return fmt.Errorf("supersedesEventId %s does not reference a prior event", ev.SupersedesEventID)
		}
		validPred := pred.Task != nil && (pred.Event == "task_scored" ||
			(pred.Event == "evidence_pending" && strings.TrimSpace(pred.Task.FinishedAt) != ""))
		if !validPred || ev.Task == nil {
			return fmt.Errorf("supersedesEventId %s must reference a prior task_scored or timestamped evidence_pending event", ev.SupersedesEventID)
		}
		predKey := taskKeyFor(pred.ProjectID, pred.Task.RootThreadID, pred.Task.RunID)
		curKey := taskKeyFor(evProj, ev.Task.RootThreadID, ev.Task.RunID)
		if strings.TrimSpace(pred.ProjectID) != evProj || predKey != curKey {
			return fmt.Errorf("supersedesEventId %s references a different project or task", ev.SupersedesEventID)
		}
		// R23 P1-04: Once a timestamped evidence_pending event has been superseded OR a task_scored event has
		// established an authoritative timestamp for this task, stale pending predecessors can NEVER be reused!
		if pred.Event == "evidence_pending" {
			if rs.supersededPendingIDs[pred.EventID] || rs.hasScoredFinishedAt[curKey] {
				return fmt.Errorf("supersedesEventId %s references a stale evidence_pending predecessor for %s", ev.SupersedesEventID, curKey)
			}
		}
	}

	// Stage all state mutations and commit ONLY after EVERY validation check passes (P2-03).
	switch ev.Event {
	case "evidence_pending":
		if ev.Task != nil {
			tKey := taskKeyFor(evProj, ev.Task.RootThreadID, ev.Task.RunID)
			if _, dismissed := rs.dismissedTasks[tKey]; dismissed {
				return fmt.Errorf("evidence_pending for %s conflicts with prior dismissal", tKey)
			}
			ck := legacyCutoffKey(evProj, ev.Task.RootThreadID)
			wm := liveTaskWatermark{isPending: true}
			if strings.TrimSpace(ev.Task.FinishedAt) != "" {
				if ft, err := parseTimestamp(ev.Task.FinishedAt); err == nil {
					wm.hasFin = true
					wm.finTime = ft
				}
			}
			// evidence_pending without finishedAt is allowed (deferring until completedAt is confirmed),
			// but an explicit finishedAt at/before V1 cutoff or contradicting a previously confirmed timestamp is rejected!
			if cutoff, hasCutoff := rs.legacyCutoffs[ck]; hasCutoff && wm.hasFin && !wm.finTime.After(cutoff) {
				return fmt.Errorf("live evidence_pending for thread %s has finishedAt at/before V1 legacy cutoff", ck)
			}
			if wm.hasFin {
				if prevFin, hadFin := rs.taskFinishedAt[tKey]; hadFin && !wm.finTime.Equal(prevFin) {
					return fmt.Errorf("conflicting evidence_pending task.finishedAt for %s", tKey)
				}
				rs.taskFinishedAt[tKey] = wm.finTime
				// R24 P1-05 & R28 P2-08: Synchronize late-confirmed evidence_pending timestamp onto taskEffectiveTime
				// (identical to ComputeLedgerState) and track latestTimestampEvent until task_scored records finishedAt!
				if !rs.hasScoredFinishedAt[tKey] {
					rs.taskEffectiveTime[tKey] = wm.finTime
					rs.latestTimestampEvent[tKey] = ev.EventID
				}
			}
			rs.liveByThread[ck] = append(rs.liveByThread[ck], wm)
		}
	case "evidence_dismissed":
		if ev.Task != nil {
			tKey := taskKeyFor(evProj, ev.Task.RootThreadID, ev.Task.RunID)
			// P2-02a: Historical dismissal validity MUST stay independent of currently loaded rubric digests
			// so future rubric edits or rollbacks never corrupt valid ledger history!
			if prevReason, dismissed := rs.dismissedTasks[tKey]; dismissed && prevReason != ev.DismissReason {
				return fmt.Errorf("evidence_dismissed for %s contradicts prior reason %q", tKey, prevReason)
			}
			// R22 P1-05: Reject any dismissal whose task.finishedAt contradicts an authoritative ledger timestamp!
			var dismissFin time.Time
			hasDismissFin := false
			if strings.TrimSpace(ev.Task.FinishedAt) != "" {
				ft, ferr := parseTimestamp(ev.Task.FinishedAt)
				if ferr != nil {
					return errors.New("evidence_dismissed has invalid task.finishedAt")
				}
				if prevFin, hadFin := rs.taskFinishedAt[tKey]; hadFin && !ft.Equal(prevFin) {
					return fmt.Errorf("evidence_dismissed for %s has task.finishedAt contradicting prior ledger timestamp", tKey)
				}
				dismissFin = ft
				hasDismissFin = true
			}
			if ev.DismissReason == "covered_by_v1_legacy_cutoff" {
				ck := legacyCutoffKey(evProj, ev.Task.RootThreadID)
				if !hasDismissFin {
					return errors.New("evidence_dismissed covered_by_v1_legacy_cutoff requires valid task.finishedAt")
				}
				cutoff, hasCutoff := rs.legacyCutoffs[ck]
				if !hasCutoff {
					return fmt.Errorf("evidence_dismissed for thread %s has no matching V1 legacy cutoff", ck)
				}
				if dismissFin.After(cutoff) {
					return fmt.Errorf("evidence_dismissed for thread %s has finishedAt after V1 legacy cutoff", ck)
				}
			}
			if hasDismissFin {
				rs.taskFinishedAt[tKey] = dismissFin
			}
			rs.dismissedTasks[tKey] = ev.DismissReason
		}
	case "task_scored":
		if ev.Task != nil {
			tKey := taskKeyFor(evProj, ev.Task.RootThreadID, ev.Task.RunID)
			if _, dismissed := rs.dismissedTasks[tKey]; dismissed {
				return fmt.Errorf("task_scored for %s conflicts with prior terminal dismissal", tKey)
			}
			ck := legacyCutoffKey(evProj, ev.Task.RootThreadID)
			// Phase 1: Validate V1/live watermark WITHOUT mutating rs yet!
			var stageCutoff bool
			var stagedCutoffTm time.Time
			var stageLiveWM bool
			var stagedLiveWM liveTaskWatermark
			if ev.Source == "v1_migration" {
				cutoffTm, _ := parseTimestamp(ev.RecordedAt)
				if ft, ferr := parseTimestamp(ev.Task.FinishedAt); ferr == nil && ft.After(cutoffTm) {
					cutoffTm = ft
				}
				for _, priorLive := range rs.liveByThread[ck] {
					if priorLive.isPending {
						if priorLive.hasFin && !priorLive.finTime.After(cutoffTm) {
							return fmt.Errorf("v1_migration cutoff for %s conflicts with existing live evidence_pending (<= cutoff finishedAt)", ck)
						}
						continue
					}
					if !priorLive.hasFin || !priorLive.finTime.After(cutoffTm) {
						return fmt.Errorf("v1_migration cutoff for %s conflicts with existing live task (missing or <= cutoff finishedAt)", ck)
					}
				}
				if prev, ok := rs.legacyCutoffs[ck]; !ok || cutoffTm.After(prev) {
					stageCutoff = true
					stagedCutoffTm = cutoffTm
				}
			} else {
				// P1-E: Every live task_scored event on a V1-migrated thread MUST carry its own
				// finishedAt strictly after the V1 cutoff (matching write-side enforcement; never inherit empty finishedAt!).
				wm := liveTaskWatermark{}
				if strings.TrimSpace(ev.Task.FinishedAt) != "" {
					if ft, ferr := parseTimestamp(ev.Task.FinishedAt); ferr == nil {
						wm = liveTaskWatermark{hasFin: true, finTime: ft}
					}
				}
				if cutoff, hasCutoff := rs.legacyCutoffs[ck]; hasCutoff {
					if !wm.hasFin || !wm.finTime.After(cutoff) {
						return fmt.Errorf("live task_scored %s missing finishedAt or at/before V1 legacy cutoff", tKey)
					}
				}
				stageLiveWM = true
				stagedLiveWM = wm
			}

			// Phase 2: Validate EVERY changed AND overlapped scorer dimension against supersedesEventId BEFORE any mutation!
			curScores := rs.taskScores[tKey]
			curLatest := rs.latestScorerEvent[tKey]
			var changedSlugs []string
			var overlapSlugs []string
			for _, slug := range sortedKeys(ev.Scores) {
				if prevSc, existed := curScores[slug]; existed {
					overlapSlugs = append(overlapSlugs, slug)
					if prevSc.RubricDigest != ev.Scores[slug].RubricDigest || !scoreValuesEqual(prevSc, ev.Scores[slug]) {
						changedSlugs = append(changedSlugs, slug)
					}
				}
			}
			if len(changedSlugs) > 0 && ev.SupersedesEventID == "" {
				return fmt.Errorf("conflicting task_scored revision for %s requires explicit supersedesEventId", tKey)
			}
			if len(overlapSlugs) > 0 && ev.SupersedesEventID != "" {
				for _, slug := range overlapSlugs {
					if curLatest[slug] != ev.SupersedesEventID {
						return fmt.Errorf("supersedesEventId %s does not match predecessor %s for overlapped scorer %q on %s", ev.SupersedesEventID, curLatest[slug], slug, tKey)
					}
				}
			}
			// R21 P1-04, R23 P1-04 & R24 P1-05: Maintain one authoritative completion timestamp per task on replay;
			// conflicting non-empty task.finishedAt requires a CURRENT (non-stale) supersedesEventId matching the
			// identical latestTimestampEvent rule used by RecordJudgeScores (including same-timestamp supersedes & late pending confirmations)!
			var stagedFinTime time.Time
			hasStagedFin := false
			if strings.TrimSpace(ev.Task.FinishedAt) != "" {
				if ft, ferr := parseTimestamp(ev.Task.FinishedAt); ferr == nil {
					if prevFin, hadFin := rs.taskFinishedAt[tKey]; hadFin && !ft.Equal(prevFin) {
						if ev.SupersedesEventID == "" {
							return fmt.Errorf("conflicting task.finishedAt for %s requires explicit supersedesEventId", tKey)
						}
						if rs.latestTimestampEvent[tKey] != "" &&
							ev.SupersedesEventID != rs.latestTimestampEvent[tKey] &&
							len(overlapSlugs) == 0 {
							return fmt.Errorf("supersedesEventId %s is stale for timestamp revision on %s (expected %s)", ev.SupersedesEventID, tKey, rs.latestTimestampEvent[tKey])
						}
					}
					stagedFinTime = ft
					hasStagedFin = true
				}
			}

			// Phase 3: All validations passed — commit staged mutations atomically!
			if ev.SupersedesEventID != "" {
				if pred, ok := rs.seenIDs[ev.SupersedesEventID]; ok && pred.Event == "evidence_pending" {
					rs.supersededPendingIDs[pred.EventID] = true
				}
			}
			evRecTime, _ := parseTimestamp(ev.RecordedAt)
			if hasStagedFin {
				rs.taskFinishedAt[tKey] = stagedFinTime
				rs.taskEffectiveTime[tKey] = stagedFinTime
				rs.hasScoredFinishedAt[tKey] = true
				// R24 P1-05: Always advance latestTimestampEvent on every task_scored carrying a valid finishedAt
				// (including same-timestamp supersedes), keeping writer and replay 100% identical!
				rs.latestTimestampEvent[tKey] = ev.EventID
			} else if prevFin, hadFin := rs.taskFinishedAt[tKey]; hadFin {
				rs.taskEffectiveTime[tKey] = prevFin
			} else if !rs.hasScoredFinishedAt[tKey] {
				rs.taskEffectiveTime[tKey] = evRecTime
			}
			if stageCutoff {
				rs.legacyCutoffs[ck] = stagedCutoffTm
			}
			if stageLiveWM {
				rs.liveByThread[ck] = append(rs.liveByThread[ck], stagedLiveWM)
			}
			if curScores == nil {
				curScores = map[string]LedgerScore{}
				rs.taskScores[tKey] = curScores
			}
			if curLatest == nil {
				curLatest = map[string]string{}
				rs.latestScorerEvent[tKey] = curLatest
			}
			prevFailed := map[string]bool{}
			for slug, sc := range curScores {
				if !sc.Passed && sc.Applicable {
					cat := sc.Category
					if cat == "" || cat == "pass" {
						cat = slug + ":" + sc.Label
					}
					prevFailed[cat] = true
				}
			}
			for slug, sc := range ev.Scores {
				curScores[slug] = sc
				curLatest[slug] = ev.EventID
			}
			nextFailed := map[string]bool{}
			for slug, sc := range curScores {
				if !sc.Passed && sc.Applicable {
					cat := sc.Category
					if cat == "" || cat == "pass" {
						cat = slug + ":" + sc.Label
					}
					nextFailed[cat] = true
				}
			}
			for oldCat := range prevFailed {
				if !nextFailed[oldCat] {
					if m := rs.failedByCause[replayCauseKey{evProj, oldCat}]; m != nil {
						delete(m, tKey)
					}
				}
			}
			for newCat := range nextFailed {
				ck := replayCauseKey{evProj, newCat}
				if rs.failedByCause[ck] == nil {
					rs.failedByCause[ck] = map[string]bool{}
				}
				rs.failedByCause[ck][tKey] = true
			}
		}
	case "finding_observed", "proposal_created", "pr_opened", "pr_merged", "pr_closed", "verification_completed", "finding_reopened":
		if ev.Finding != nil {
			cats, cerr := normalizeFindingCategories(ev.Finding)
			if cerr != nil {
				return cerr
			}
			mergedAtCheck, _ := parseTimestamp(ev.RecordedAt)
			if ev.Event == "pr_merged" && strings.TrimSpace(ev.Finding.MergedAt) != "" {
				if mt, merr := parseTimestamp(ev.Finding.MergedAt); merr == nil {
					mergedAtCheck = mt
				}
			}
			if len(ev.Finding.TaskKeys) > 0 {
				activeValid := 0
				catHasActiveValid := map[string]bool{}
				for _, tk := range ev.Finding.TaskKeys {
					if _, scored := rs.taskScores[tk]; !scored {
						return fmt.Errorf("finding taskKey %s does not reference a previously scored task", tk)
					}
					_, isDismissed := rs.dismissedTasks[tk]
					// R28 P2-03: Match live writer — pr_merged rejects ANY explicit taskKey completed after mergedAt!
					if ev.Event == "pr_merged" && rs.taskEffectiveTime[tk].After(mergedAtCheck) {
						return fmt.Errorf("pr_merged finding taskKey %s completed after mergedAt", tk)
					}
					matchedAnyCat := false
					for _, cat := range cats {
						if rs.failedByCause[replayCauseKey{evProj, cat}][tk] {
							matchedAnyCat = true
							if !isDismissed {
								catHasActiveValid[cat] = true
							}
						}
					}
					if !matchedAnyCat {
						return fmt.Errorf("finding taskKey %s is not currently failing in any specified category", tk)
					}
					if !isDismissed {
						activeValid++
					}
				}
				// R22 P2-10: Reject finding events whose non-empty taskKeys reference ONLY dismissed tasks
				// (preserving historical mixed-set compatibility when at least one active failing task remains).
				if activeValid == 0 {
					return errors.New("finding taskKeys contain no active (non-dismissed) failed tasks")
				}
				// R26 P2-03 & R28 P2-03: Enforce per-category active coverage atomically on replay for multi-category PR transitions!
				if ev.Event == "pr_opened" || ev.Event == "pr_merged" {
					for _, cat := range cats {
						if !catHasActiveValid[cat] {
							return fmt.Errorf("%s finding taskKeys contain no active eligible failed task for category %q", ev.Event, safeDiagValue(cat))
						}
					}
				}
			}
			// P1-B, R26 P2-03, R27 P2-03/P2-07 & R28 P2-03/P2-07/P2-08: Atomically validate ALL categories BEFORE mutating
			// any cause ref state, matching RecordFindingTransition & ComputeLedgerState identically while preserving V1 multi-PR history!
			canonRef := canonicalRefURL(ev.Finding.RefURL)
			isV1Source := ev.Source == "v1_migration"
			for _, cat := range cats {
				ck := replayCauseKey{evProj, cat}
				cs := rs.causes[ck]
				if canonRef != "" && hasAmbiguousCommitPrefix(rs.knownRefsByCause[ck], canonRef) {
					return fmt.Errorf("ambiguous short commit SHA refUrl for category %q matches multiple distinct commits", cat)
				}
				switch ev.Event {
				case "pr_opened":
					if canonRef == "" {
						return errors.New("pr_opened requires non-empty refUrl")
					}
					_, existingRef, kind := findMatchingReplayRef(cs, canonRef)
					if kind == refAmbiguous {
						return fmt.Errorf("ambiguous short commit SHA refUrl for category %q", safeDiagValue(cat))
					}
					if kind == refUniqueMatch && existingRef.everMerged {
						return fmt.Errorf("pr_opened refUrl was already merged for category %q", safeDiagValue(cat))
					}
					if kind == refUniqueMatch && existingRef.status == "pr_open" {
						return fmt.Errorf("pr_opened refUrl is already open for category %q", safeDiagValue(cat))
					}
					if !isV1Source && hasOpenReplayRef(cs) {
						return fmt.Errorf("category %q already has an active open PR", safeDiagValue(cat))
					}
				case "pr_merged":
					if canonRef != "" {
						_, existingRef, kind := findMatchingReplayRef(cs, canonRef)
						if kind == refAmbiguous {
							return fmt.Errorf("ambiguous short commit SHA refUrl for category %q", safeDiagValue(cat))
						}
						if kind == refUniqueMatch && existingRef.everMerged {
							return fmt.Errorf("pr_merged refUrl was already merged for category %q", safeDiagValue(cat))
						}
						if !isV1Source && hasOpenReplayRef(cs) && (kind != refUniqueMatch || existingRef.status != "pr_open") {
							return fmt.Errorf("category %q has a different active open PR; cannot mark unrelated ref merged", safeDiagValue(cat))
						}
					}
				case "pr_closed":
					_, rr, kind := findMatchingReplayRef(cs, canonRef)
					if kind != refUniqueMatch || rr.status != "pr_open" {
						return fmt.Errorf("pr_closed refUrl is not an active open PR for category %q", safeDiagValue(cat))
					}
				case "verification_completed":
					if hasOpenReplayRef(cs) {
						return fmt.Errorf("verification_completed cannot run while category %q has an active open PR", safeDiagValue(cat))
					}
					latestMerged, hasMerged := selectLatestMergedReplayRef(cs)
					if !hasMerged {
						return fmt.Errorf("verification_completed requires an active merged ref for category %q", safeDiagValue(cat))
					}
					if canonRef != "" {
						if latestMerged.refURL == "" {
							return fmt.Errorf("verification_completed refUrl does not match active legacy no-URL merged ref for category %q", safeDiagValue(cat))
						}
						_, matchedRef, kind := findMatchingReplayRef(cs, canonRef)
						if kind != refUniqueMatch || matchedRef != latestMerged {
							return fmt.Errorf("verification_completed refUrl does not match active latest merged ref for category %q", safeDiagValue(cat))
						}
					}
				case "finding_reopened":
					if !hasActiveOpenOrMergedReplayRef(cs) {
						return fmt.Errorf("finding_reopened requires an active open or merged ref for category %q", safeDiagValue(cat))
					}
					if canonRef != "" {
						_, matchedRef, kind := findMatchingReplayRef(cs, canonRef)
						if kind != refUniqueMatch || (matchedRef.status != "pr_open" && matchedRef.status != "merged") {
							return fmt.Errorf("finding_reopened refUrl does not match any active open or merged ref for category %q", safeDiagValue(cat))
						}
					}
				}
			}

			// All category validations succeeded — commit replay cause ref mutations atomically!
			for _, cat := range cats {
				ck := replayCauseKey{evProj, cat}
				if canonRef != "" && !slices.Contains(rs.knownRefsByCause[ck], canonRef) {
					rs.knownRefsByCause[ck] = append(rs.knownRefsByCause[ck], canonRef)
				}
				switch ev.Event {
				case "pr_opened":
					cs := ensureReplayCause(rs, ck)
					rr, ok := cs.refs[canonRef]
					if !ok {
						if mk, existingRef, kind := findMatchingReplayRef(cs, canonRef); kind == refUniqueMatch {
							rr = existingRef
							if len(canonRef) > len(rr.refURL) {
								rr.refURL = canonRef
							}
							cs.activeRefKey = mk
						} else {
							rr = &replayRefRec{refKey: canonRef, refURL: canonRef}
							cs.refs[canonRef] = rr
							cs.refOrder = append(cs.refOrder, canonRef)
							cs.activeRefKey = canonRef
						}
					} else {
						cs.activeRefKey = canonRef
					}
					rr.status = "pr_open"
				case "pr_merged":
					cs := ensureReplayCause(rs, ck)
					refKey := canonRef
					if refKey == "" {
						refKey = "legacy:" + ev.EventID
					} else if mk, _, kind := findMatchingReplayRef(cs, canonRef); kind == refUniqueMatch {
						refKey = mk
					}
					rr, ok := cs.refs[refKey]
					if !ok {
						rr = &replayRefRec{refKey: refKey, refURL: canonRef}
						cs.refs[refKey] = rr
						cs.refOrder = append(cs.refOrder, refKey)
					} else if len(canonRef) > len(rr.refURL) {
						rr.refURL = canonRef
					}
					rr.status = "merged"
					rr.everMerged = true
					rr.mergedAt = mergedAtCheck
					reconcileReplayActiveRef(cs, false)
				case "pr_closed":
					cs := rs.causes[ck]
					_, rr, _ := findMatchingReplayRef(cs, canonRef)
					rr.status = "closed"
					reconcileReplayActiveRef(cs, false)
				case "verification_completed":
					cs := rs.causes[ck]
					if canonRef != "" {
						if _, matchedRef, kind := findMatchingReplayRef(cs, canonRef); kind == refUniqueMatch && len(canonRef) > len(matchedRef.refURL) {
							matchedRef.refURL = canonRef
						}
					}
				case "finding_reopened":
					cs := rs.causes[ck]
					var rr *replayRefRec
					if canonRef != "" {
						_, rr, _ = findMatchingReplayRef(cs, canonRef)
						if rr != nil && len(canonRef) > len(rr.refURL) {
							rr.refURL = canonRef
						}
					} else if cs.activeRefKey != "" {
						rr = cs.refs[cs.activeRefKey]
					}
					if rr != nil {
						rr.status = "reopened"
					}
					reconcileReplayActiveRef(cs, true)
				}
			}
		}
	}

	rs.seenIDs[ev.EventID] = ev
	return nil
}

func readLedgerEventsFromRoot(root *os.Root, loaded *LoadedFactory) ([]LedgerEvent, int, bool, error) {
	if err := ensureNotSymlinkInRoot(root, eventsV2Name); err != nil {
		return nil, 0, false, err
	}
	f, err := root.Open(eventsV2Name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, true, nil
	}
	if err != nil {
		return nil, 0, false, fmt.Errorf("open %s: %w", eventsV2Name, err)
	}
	defer func() { _ = f.Close() }()

	var events []LedgerEvent
	integrity := newReplayIntegrityState()
	corrupt := 0
	endsWithNewline := true
	reader := bufio.NewReaderSize(f, 64*1024)
	sawAnyBytes := false

	for {
		lineBytes, rerr := readBoundedLine(reader, maxReadLineBytes)
		if len(lineBytes) > 0 {
			sawAnyBytes = true
			hasNL := lineBytes[len(lineBytes)-1] == '\n'
			if errors.Is(rerr, io.EOF) && !hasNL {
				endsWithNewline = false
				// P1-E: An unterminated tail line (even if valid JSON) indicates an incomplete write and marks ledger corrupt!
				corrupt++
				break
			}
			trimmed := bytes.TrimSpace(lineBytes)
			if len(trimmed) > 0 {
				ev, verr := validateRawLedgerEventLine(loaded, trimmed)
				if verr != nil {
					corrupt++
				} else if serr := integrity.applyAndValidate(ev); serr != nil {
					// P1-E: Enforce append-order duplicate eventId, supersedesEventId predecessor, and finding.taskKeys integrity!
					corrupt++
				} else {
					events = append(events, ev)
				}
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			if errors.Is(rerr, errLineTooLong) {
				corrupt++
				continue
			}
			return nil, corrupt, endsWithNewline, fmt.Errorf("read %s: %w", eventsV2Name, rerr)
		}
	}
	if !sawAnyBytes {
		endsWithNewline = true
	}
	return events, corrupt, endsWithNewline, nil
}

var errLineTooLong = errors.New("line exceeds maximum reader size")

func readBoundedLine(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(buf)+len(frag) > limit {
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = r.ReadSlice('\n')
			}
			return nil, errLineTooLong
		}
		buf = append(buf, frag...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return buf, err
	}
}

func readAllFile(f *os.File) ([]byte, error) {
	var buf bytes.Buffer
	_, err := buf.ReadFrom(f)
	return buf.Bytes(), err
}

func eventsSemanticallyEqual(a, b LedgerEvent) bool {
	if a.Source == "v1_migration" || b.Source == "v1_migration" {
		tA, errA := parseTimestamp(a.RecordedAt)
		tB, errB := parseTimestamp(b.RecordedAt)
		if errA != nil || errB != nil || !tA.Equal(tB) {
			return false
		}
	}
	norm := func(e LedgerEvent) string {
		e.RecordedAt = ""
		e.Factory = nil
		raw, _ := marshalJSONNoEscape(e)
		return string(raw)
	}
	return norm(a) == norm(b)
}

type appendPlan struct {
	toWrite    [][]byte
	writtenIDs []string
	effective  []LedgerEvent
	merged     []LedgerEvent
}

func planLedgerAppend(existing []LedgerEvent, corrupt int, endsWithNewline bool, loaded *LoadedFactory, newEvents []LedgerEvent) (*appendPlan, error) {
	if !endsWithNewline {
		return nil, errors.New("events-v2.jsonl has an unterminated last line (possible truncated write); refusing to append to prevent silent event loss—quarantine or repair the trailing line first")
	}
	if corrupt > 0 {
		return nil, fmt.Errorf("events-v2.jsonl contains %d corrupt or schema-invalid line(s); refusing to append until repaired", corrupt)
	}

	integrity := newReplayIntegrityState()
	merged := append([]LedgerEvent{}, existing...)
	for _, ev := range existing {
		if err := integrity.applyAndValidate(ev); err != nil {
			return nil, fmt.Errorf("existing ledger integrity failure: %w", err)
		}
	}

	plan := &appendPlan{}
	for _, ev := range newEvents {
		raw, err := validateLedgerEventStruct(loaded, ev)
		if err != nil {
			return nil, fmt.Errorf("event %s: %w", ev.EventID, err)
		}
		if prev, exists := integrity.seenIDs[ev.EventID]; exists {
			if !eventsSemanticallyEqual(prev, ev) {
				return nil, fmt.Errorf("conflicting event already exists for eventId %s; pass --supersede or resolve conflicting duplicate source records", ev.EventID)
			}
			plan.effective = append(plan.effective, prev)
			continue
		}
		if err := integrity.applyAndValidate(ev); err != nil {
			return nil, fmt.Errorf("event %s: %w", ev.EventID, err)
		}
		plan.toWrite = append(plan.toWrite, raw)
		plan.writtenIDs = append(plan.writtenIDs, ev.EventID)
		plan.effective = append(plan.effective, ev)
		merged = append(merged, ev)
	}
	plan.merged = merged
	return plan, nil
}

func appendLedgerEventsLocked(root *os.Root, loaded *LoadedFactory, newEvents []LedgerEvent) (int, []LedgerEvent, error) {
	existing, corrupt, endsWithNewline, err := readLedgerEventsFromRoot(root, loaded)
	if err != nil {
		return 0, nil, err
	}
	plan, err := planLedgerAppend(existing, corrupt, endsWithNewline, loaded, newEvents)
	if err != nil {
		return 0, nil, err
	}
	if len(plan.toWrite) == 0 {
		return 0, plan.effective, nil
	}

	if err := ensureNotSymlinkInRoot(root, eventsV2Name); err != nil {
		return 0, nil, err
	}
	f, err := root.OpenFile(eventsV2Name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, ledgerFilePerm)
	if err != nil {
		return 0, nil, fmt.Errorf("open %s for append: %w", eventsV2Name, err)
	}
	if _, err := validateOpenedFileSingleLink(f, eventsV2Name); err != nil {
		_ = f.Close()
		return 0, nil, err
	}
	if err := f.Chmod(ledgerFilePerm); err != nil {
		_ = f.Close()
		return 0, nil, err
	}
	for _, line := range plan.toWrite {
		if _, werr := f.Write(append(line, '\n')); werr != nil {
			_ = f.Close()
			return 0, nil, werr
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return 0, nil, err
	}
	if err := f.Close(); err != nil {
		return 0, nil, err
	}

	after, afterCorrupt, afterNL, verr := readLedgerEventsFromRoot(root, loaded)
	if verr != nil {
		return 0, nil, fmt.Errorf("post-append verification failed: %w", verr)
	}
	if afterCorrupt > 0 || !afterNL {
		return 0, nil, fmt.Errorf("post-append verification detected corruption (corrupt=%d, trailingNewline=%v)", afterCorrupt, afterNL)
	}
	afterSet := make(map[string]bool, len(after))
	for _, ev := range after {
		afterSet[ev.EventID] = true
	}
	for _, id := range plan.writtenIDs {
		if !afterSet[id] {
			return 0, nil, fmt.Errorf("post-append verification failed: event %s missing after write", id)
		}
	}
	return len(plan.toWrite), plan.effective, nil
}

func randomHex8() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func preflightAtomicJSONTargetLocked(root *os.Root, name string) error {
	if err := ensureNotSymlinkInRoot(root, name); err != nil {
		return err
	}
	st, err := root.Lstat(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat target %s: %w", name, err)
	}
	if st.IsDir() || !st.Mode().IsRegular() {
		return fmt.Errorf("target %s must be a regular file (not a directory or special file)", name)
	}
	if err := validateExistingFileSingleLinkInRoot(root, name); err != nil {
		return err
	}
	return nil
}

func stageAtomicJSONLocked(root *os.Root, name string, v any) (string, error) {
	if err := preflightAtomicJSONTargetLocked(root, name); err != nil {
		return "", err
	}
	raw, err := marshalJSONIndentNoEscape(v)
	if err != nil {
		return "", err
	}
	tmpName := fmt.Sprintf("%s.tmp.%d.%s", name, os.Getpid(), randomHex8())
	f, err := root.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, ledgerFilePerm)
	if err != nil {
		return "", fmt.Errorf("create temp file %s: %w", tmpName, err)
	}
	if err := f.Chmod(ledgerFilePerm); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return "", err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return "", err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmpName)
		return "", err
	}
	return tmpName, nil
}

func commitAtomicJSONLocked(root *os.Root, dir, tmpName, name string) error {
	if err := preflightAtomicJSONTargetLocked(root, name); err != nil {
		_ = root.Remove(tmpName)
		return err
	}
	if err := os.Rename(filepath.Join(dir, tmpName), filepath.Join(dir, name)); err != nil {
		_ = root.Remove(tmpName)
		return err
	}
	return nil
}

func writeAtomicJSONLocked(root *os.Root, dir, name string, v any) error {
	tmpName, err := stageAtomicJSONLocked(root, name, v)
	if err != nil {
		return err
	}
	return commitAtomicJSONLocked(root, dir, tmpName, name)
}

type MigrationResult struct {
	Status         string        `json:"status"` // migrated | no_v1_ledger
	DryRun         bool          `json:"dryRun"`
	SourceRecords  int           `json:"sourceRecords"`
	MappedEvents   int           `json:"mappedEvents"`
	AppendedEvents int           `json:"appendedEvents"`
	Warnings       []string      `json:"warnings,omitempty"`
	BackupPath     string        `json:"backupPath,omitempty"`
	BackupSHA256   string        `json:"backupSha256,omitempty"`
	State          LedgerStateV2 `json:"state"`
}

func buildFrozenV1Score(slug string, dim v1Dim) (LedgerScore, string, error) {
	spec, ok := frozenV1Scorers[slug]
	if !ok {
		return LedgerScore{}, "", fmt.Errorf("unknown frozen V1 scorer %q", slug)
	}
	expectedScore, ok := spec.labels[dim.Label]
	if !ok {
		return LedgerScore{}, "", fmt.Errorf("invalid frozen V1 label for scorer %q", slug)
	}
	if dim.Score == nil {
		return LedgerScore{}, "", fmt.Errorf("missing required V1 score field for scorer %q", slug)
	}
	score := *dim.Score
	if score < 0 || score > 1 {
		return LedgerScore{}, "", fmt.Errorf("historical score %.3f out of range [0,1]", score)
	}
	warning := ""
	if math.Abs(score-expectedScore) > 1e-6 {
		warning = fmt.Sprintf("%s historical score %.2f differs from frozen V1 label %q score %.2f; preserving historical score", slug, score, dim.Label, expectedScore)
	}
	applicable := !slices.Contains(spec.excludeFromApplicable, dim.Label)
	passed := score >= spec.passingScore
	cat := strings.TrimSpace(dim.Category)
	if cat == "" || (!passed && applicable && cat == "pass") {
		switch {
		case !applicable:
			cat = "exempt_non_code"
		case passed:
			cat = "pass"
		default:
			cat = slug + ":" + dim.Label
		}
	}
	return LedgerScore{
		Version:      spec.version,
		RubricDigest: "v1-legacy-frozen:" + slug,
		Label:        dim.Label,
		Score:        score,
		PassingScore: spec.passingScore,
		Passed:       passed,
		Applicable:   applicable,
		Category:     cat,
	}, warning, nil
}

func prepareV1MigrationEvents(loaded *LoadedFactory, rawV1 []byte, projectID string) ([]LedgerEvent, int, []string, error) {
	var events []LedgerEvent
	var warnings []string
	var parseErrs []string

	type rawV1Ref struct {
		refType     string
		canonURL    string
		ts          string
		tsTime      time.Time
		taskKey     string
		failingCats []string
	}
	var rawRefs []rawV1Ref

	lines := strings.Split(string(normalizeLF(rawV1)), "\n")
	sourceCount := 0
	for idx, rawLine := range lines {
		lineNum := idx + 1
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		// P1-D: Walk raw JSON tokens in wire order BEFORE Unmarshal (catches duplicate keys, container values,
		// deeply nested secrets, and \uXXXX escapes before any backup file is created!).
		if serr := scanJSONTokensNoSecrets([]byte(line), true, 0); serr != nil {
			if rawErr := checkNoSecrets(line); rawErr != nil {
				parseErrs = append(parseErrs, fmt.Sprintf("line %d: %v (redact raw V1 record before migrating)", lineNum, rawErr))
				continue
			}
			parseErrs = append(parseErrs, fmt.Sprintf("line %d: %v (redact or repair raw V1 record before migrating)", lineNum, serr))
			continue
		}

		var rec v1ScoreRecord
		if uerr := json.Unmarshal([]byte(line), &rec); uerr != nil {
			parseErrs = append(parseErrs, fmt.Sprintf("line %d: decode error", lineNum))
			continue
		}
		if strings.TrimSpace(rec.ThreadID) == "" {
			parseErrs = append(parseErrs, fmt.Sprintf("line %d: missing required threadId", lineNum))
			continue
		}
		if idErr := validateThreadIDCanonical("threadId", rec.ThreadID); idErr != nil {
			parseErrs = append(parseErrs, fmt.Sprintf("line %d: %v", lineNum, idErr))
			continue
		}
		sourceCount++

		effScore, w1, err := buildFrozenV1Score("efficiency", rec.Efficiency)
		if err != nil {
			parseErrs = append(parseErrs, fmt.Sprintf("line %d efficiency: %v", lineNum, err))
			continue
		}
		if w1 != "" {
			warnings = append(warnings, fmt.Sprintf("line %d: %s", lineNum, w1))
		}
		tqScore, w2, err := buildFrozenV1Score("test-quality", rec.TestQuality)
		if err != nil {
			parseErrs = append(parseErrs, fmt.Sprintf("line %d test-quality: %v", lineNum, err))
			continue
		}
		if w2 != "" {
			warnings = append(warnings, fmt.Sprintf("line %d: %s", lineNum, w2))
		}

		ts := strings.TrimSpace(rec.Timestamp)
		tsTime, perr := parseTimestamp(ts)
		if perr != nil {
			parseErrs = append(parseErrs, fmt.Sprintf("line %d: invalid RFC3339 timestamp", lineNum))
			continue
		}
		evComplete := true
		runID := "legacy"
		// R25 P1-07: Validate optional inline V1 record projectId against migration target AND embedded thread project prefix!
		if recProj := strings.TrimSpace(rec.ProjectID); recProj != "" {
			if idErr := validateIdentityComponent("projectId", recProj, true); idErr != nil {
				parseErrs = append(parseErrs, fmt.Sprintf("line %d: %v", lineNum, idErr))
				continue
			}
			if recProj != projectID {
				parseErrs = append(parseErrs, fmt.Sprintf("line %d: record projectId does not match migration projectId", lineNum))
				continue
			}
		}
		if embProj := embeddedThreadProject(rec.ThreadID); embProj != "" && embProj != projectID {
			parseErrs = append(parseErrs, fmt.Sprintf("line %d: threadId project prefix does not match projectId", lineNum))
			continue
		}
		canonThread := canonicalThreadID(rec.ThreadID)
		tKey := taskKeyFor(projectID, canonThread, runID)

		ev := LedgerEvent{
			SchemaVersion: 2,
			Event:         "task_scored",
			EventID:       deterministicEventID("v1_migration", "task_scored", projectID, canonThread, runID),
			RecordedAt:    ts,
			ProjectID:     projectID,
			Source:        "v1_migration",
			Task: &LedgerTaskRef{
				RootThreadID: canonThread,
				RunID:        runID,
				FinishedAt:   ts,
				Status:       "legacy",
			},
			Factory: &LedgerFactoryMeta{
				Digest: loaded.Digest,
			},
			Scores: map[string]LedgerScore{
				"efficiency":   effScore,
				"test-quality": tqScore,
			},
			EvidenceComplete: &evComplete,
		}
		if _, verr := validateLedgerEventStruct(loaded, ev); verr != nil {
			parseErrs = append(parseErrs, fmt.Sprintf("line %d: %v", lineNum, verr))
			continue
		}
		events = append(events, ev)

		if rec.Resolved {
			var failingCats []string
			if !effScore.Passed && effScore.Applicable && effScore.Category != "" && effScore.Category != "pass" {
				failingCats = append(failingCats, effScore.Category)
			}
			if !tqScore.Passed && tqScore.Applicable && tqScore.Category != "" && tqScore.Category != "pass" {
				failingCats = append(failingCats, tqScore.Category)
			}
			u := strings.TrimSpace(rec.PRURL)
			if u != "" {
				rt := classifyRefURL(u)
				evType := "pr_merged"
				switch rt {
				case "pr":
					evType = "pr_opened"
				case "issue":
					// R25 P2-07: Map V1 issue URLs to informational finding_observed (not pr_merged) per measure.md contract!
					evType = "finding_observed"
				}
				// P1-D & P1-B: Validate and canonicalize V1 remediation reference URLs!
				if rerr := validateRefURLForFinding("v1_migration", evType, rt, u); rerr != nil {
					parseErrs = append(parseErrs, fmt.Sprintf("line %d prUrl: %v", lineNum, rerr))
					continue
				}
				if len(failingCats) > 0 {
					rawRefs = append(rawRefs, rawV1Ref{
						refType:     rt,
						canonURL:    canonicalRefURL(u),
						ts:          ts,
						tsTime:      tsTime,
						taskKey:     tKey,
						failingCats: failingCats,
					})
				}
			} else if len(failingCats) > 0 {
				rawRefs = append(rawRefs, rawV1Ref{
					refType:     "legacy",
					canonURL:    "",
					ts:          ts,
					tsTime:      tsTime,
					taskKey:     tKey,
					failingCats: failingCats,
				})
			}
		}
	}

	if len(parseErrs) > 0 {
		return nil, sourceCount, warnings, fmt.Errorf("v1 migration validation failed (%d error(s)):\n  - %s", len(parseErrs), strings.Join(parseErrs, "\n  - "))
	}

	// P1-B: Deterministic commit SHA resolution & ambiguity rejection (independent of map iteration or line order!).
	commitSHAsByPrefix := map[string]map[string]bool{}
	for _, r := range rawRefs {
		if r.canonURL == "" {
			continue
		}
		if prefix, sha, ok := splitCommitRefURL(r.canonURL); ok {
			if commitSHAsByPrefix[prefix] == nil {
				commitSHAsByPrefix[prefix] = map[string]bool{}
			}
			commitSHAsByPrefix[prefix][sha] = true
		}
	}
	resolvedCommitURL := map[string]string{}
	for _, prefix := range sortedKeys(commitSHAsByPrefix) {
		shas := sortedKeys(commitSHAsByPrefix[prefix])
		slices.SortFunc(shas, func(a, b string) int {
			if len(a) != len(b) {
				return len(b) - len(a) // longest first
			}
			return strings.Compare(a, b)
		})
		var maximal []string
		for _, s := range shas {
			covered := false
			for _, m := range maximal {
				if strings.HasPrefix(m, s) {
					covered = true
					break
				}
			}
			if !covered {
				maximal = append(maximal, s)
			}
		}
		for _, s := range shas {
			var matches []string
			for _, m := range maximal {
				if strings.HasPrefix(m, s) {
					matches = append(matches, m)
				}
			}
			if len(matches) > 1 {
				return nil, sourceCount, warnings, fmt.Errorf("v1 migration validation failed: ambiguous short commit SHA %q matches %d distinct commits in %s", s, len(matches), prefix)
			}
			if len(matches) == 1 {
				resolvedCommitURL[prefix+s] = prefix + matches[0]
			}
		}
	}

	type refGroup struct {
		refType    string
		refURL     string
		categories map[string]bool
		taskKeys   map[string]bool
		recordedAt string
		recordedTm time.Time
	}
	refGroups := map[string]*refGroup{}
	for _, r := range rawRefs {
		finalURL := r.canonURL
		if mapped, ok := resolvedCommitURL[finalURL]; ok {
			finalURL = mapped
		}
		gKey := "legacy_no_ref"
		if finalURL != "" {
			gKey = "url:" + finalURL
		}
		g, exists := refGroups[gKey]
		if !exists {
			g = &refGroup{
				refType:    r.refType,
				refURL:     finalURL,
				categories: map[string]bool{},
				taskKeys:   map[string]bool{},
				recordedAt: r.ts,
				recordedTm: r.tsTime,
			}
			refGroups[gKey] = g
		}
		if r.tsTime.After(g.recordedTm) {
			g.recordedTm = r.tsTime
			g.recordedAt = r.ts
		}
		for _, c := range r.failingCats {
			g.categories[c] = true
		}
		g.taskKeys[r.taskKey] = true
	}

	for _, gKey := range sortedKeys(refGroups) {
		entry := refGroups[gKey]
		cats := sortedKeys(entry.categories)
		tks := sortedKeys(entry.taskKeys)
		if len(cats) == 0 {
			continue
		}
		evType := "pr_merged"
		note := "migrated historical remediation commit"
		switch entry.refType {
		case "pr":
			evType = "pr_opened"
			note = "migrated V1 PR pending live merge/close reconciliation"
		case "legacy":
			note = "migrated historical resolved task without external ref"
		case "issue":
			evType = "finding_observed"
			note = "migrated historical remediation issue (informational)"
		}
		ev := LedgerEvent{
			SchemaVersion: 2,
			Event:         evType,
			EventID:       deterministicEventID("v1_migration", evType, projectID, gKey, encodeCanonicalCategoriesForID(cats)),
			RecordedAt:    entry.recordedAt,
			ProjectID:     projectID,
			Source:        "v1_migration",
			Finding: &LedgerFinding{
				Categories: cats,
				TaskKeys:   tks,
				RefType:    entry.refType,
				RefURL:     entry.refURL,
				Note:       note,
			},
		}
		if _, verr := validateLedgerEventStruct(loaded, ev); verr != nil {
			return nil, sourceCount, warnings, fmt.Errorf("migrated finding event: %w", verr)
		}
		events = append(events, ev)
	}
	return events, sourceCount, warnings, nil
}

// verifyExistingV1Backup checks single-link inode independence + SHA-256 of any existing backup file
// (used in BOTH dry-run and real write), and when fixPerms is true tightens permissions via FD chmod and confirms 0600 (P1-F & R25 P2-06).
func verifyExistingV1Backup(root *os.Root, backupName string, wantSum [32]byte, srcStat *syscall.Stat_t, fixPerms bool) (bool, error) {
	if err := ensureNotSymlinkInRoot(root, backupName); err != nil {
		return false, err
	}
	ef, err := root.Open(backupName)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open existing v1 backup: %w", err)
	}
	defer func() { _ = ef.Close() }()

	bakStat, lerr := validateOpenedFileSingleLink(ef, backupName)
	if lerr != nil {
		return true, lerr
	}
	if srcStat != nil && bakStat.Dev == srcStat.Dev && bakStat.Ino == srcStat.Ino {
		return true, fmt.Errorf("existing v1 backup %s shares inode with source %s (must be an independent copy)", backupName, v1ScoresName)
	}

	existingRaw, rerr := readAllFile(ef)
	if rerr != nil {
		return true, fmt.Errorf("read existing v1 backup: %w", rerr)
	}
	if sha256.Sum256(existingRaw) != wantSum {
		return true, fmt.Errorf("existing v1 backup %s SHA-256 mismatch (possibly truncated or corrupted)", backupName)
	}
	if fixPerms {
		if cerr := ef.Chmod(ledgerFilePerm); cerr != nil {
			return true, fmt.Errorf("tighten existing v1 backup permissions to 0600: %w", cerr)
		}
		st, serr := ef.Stat()
		if serr != nil {
			return true, fmt.Errorf("stat existing v1 backup after chmod: %w", serr)
		}
		if st.Mode().Perm() != ledgerFilePerm {
			return true, fmt.Errorf("existing v1 backup permissions remain %04o (expected 0600)", st.Mode().Perm())
		}
	}
	return true, nil
}

func MigrateV1Ledger(loaded *LoadedFactory, ledgerDir, projectID string, dryRun bool) (*MigrationResult, error) {
	if err := validateLedgerDirSafe(ledgerDir); err != nil {
		return nil, err
	}
	projectID = strings.TrimSpace(projectID)
	if err := checkNoSecrets(projectID); err != nil {
		return nil, errors.New("projectId rejected: matched secret pattern")
	}
	if err := validateIdentityComponent("projectId", projectID, false); err != nil {
		return nil, err
	}
	var rawV1 []byte
	var v1StateRaw []byte
	var v1SrcStat *syscall.Stat_t
	v1Found := false

	readV1 := func() error {
		root, err := openLedgerRoot(ledgerDir, false)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		defer func() { _ = root.Close() }()
		if err := ensureNotSymlinkInRoot(root, v1ScoresName); err != nil {
			return err
		}
		f, ferr := root.Open(v1ScoresName)
		if errors.Is(ferr, os.ErrNotExist) {
			return nil
		}
		if ferr != nil {
			return ferr
		}
		if st, serr := f.Stat(); serr == nil {
			if sys, ok := st.Sys().(*syscall.Stat_t); ok {
				v1SrcStat = sys
			}
		}
		rawV1, ferr = readAllFile(f)
		_ = f.Close()
		if ferr != nil {
			return ferr
		}
		v1Found = true

		if err := ensureNotSymlinkInRoot(root, v1StateName); err != nil {
			return fmt.Errorf("v1 state.json security check: %w", err)
		}
		sf, serr := root.Open(v1StateName)
		if serr == nil {
			v1StateRaw, serr = readAllFile(sf)
			_ = sf.Close()
			if serr != nil {
				return fmt.Errorf("read v1 state.json: %w", serr)
			}
		} else if !errors.Is(serr, os.ErrNotExist) {
			return fmt.Errorf("open v1 state.json: %w", serr)
		}
		return nil
	}
	if err := readV1(); err != nil {
		return nil, fmt.Errorf("read v1 ledger: %w", err)
	}

	if !v1Found {
		existing, corrupt, rerr := readLedgerEvents(ledgerDir, loaded)
		if rerr != nil {
			return nil, rerr
		}
		if !dryRun {
			if err := ensureLedgerDir(ledgerDir); err != nil {
				return nil, err
			}
		}
		return &MigrationResult{
			Status: "no_v1_ledger",
			DryRun: dryRun,
			State:  ComputeLedgerState(loaded, existing, corrupt, projectID, nil),
		}, nil
	}

	if projectID == "" && len(v1StateRaw) > 0 {
		// P1-E: Reject duplicate JSON members (e.g. two conflicting projectId fields) before inferring projectId!
		if serr := scanJSONTokensNoSecrets(v1StateRaw, true, 0); serr != nil {
			return nil, fmt.Errorf("parse v1 state.json: %w (pass --project-id explicitly)", serr)
		}
		var st struct {
			ProjectID string `json:"projectId"`
		}
		if err := json.Unmarshal(v1StateRaw, &st); err != nil {
			return nil, fmt.Errorf("parse v1 state.json: %w (pass --project-id explicitly)", err)
		}
		projectID = strings.TrimSpace(st.ProjectID)
	}
	if projectID == "" {
		return nil, errors.New("cannot infer projectId (v1 state.json missing or lacks projectId); pass --project-id explicitly")
	}
	if err := checkNoSecrets(projectID); err != nil {
		return nil, errors.New("projectId rejected: matched secret pattern")
	}
	if err := validateIdentityComponent("projectId", projectID, false); err != nil {
		return nil, err
	}

	events, sourceCount, warnings, err := prepareV1MigrationEvents(loaded, rawV1, projectID)
	if err != nil {
		return nil, err
	}

	sum := sha256.Sum256(rawV1)
	backupName := fmt.Sprintf("opengent-scores.v1.backup-%s.jsonl", hex.EncodeToString(sum[:4]))
	backupPath := filepath.Join(ledgerDir, backupName)
	if checkNoSecrets(backupPath) != nil {
		return nil, errors.New("migration blocked: backup path matched secret pattern")
	}

	res := &MigrationResult{
		Status:        "migrated",
		DryRun:        dryRun,
		SourceRecords: sourceCount,
		MappedEvents:  len(events),
		Warnings:      warnings,
	}

	if dryRun {
		root, rerr := openLedgerRoot(ledgerDir, false)
		if rerr != nil {
			return nil, rerr
		}
		defer func() { _ = root.Close() }()
		// P1-F, R21 P2-11 & R25 P2-06: Verify existing backup independence/SHA-256, events-v2 single-link boundary,
		// AND state-v2.json target writability during dry-run!
		if err := preflightAtomicJSONTargetLocked(root, stateV2Name); err != nil {
			return nil, err
		}
		if err := validateExistingFileSingleLinkInRoot(root, eventsV2Name); err != nil {
			return nil, err
		}
		if _, berr := verifyExistingV1Backup(root, backupName, sum, v1SrcStat, false); berr != nil {
			return nil, berr
		}
		existing, corrupt, endsWithNL, rerr := readLedgerEventsFromRoot(root, loaded)
		if rerr != nil {
			return nil, rerr
		}
		plan, perr := planLedgerAppend(existing, corrupt, endsWithNL, loaded, events)
		if perr != nil {
			return nil, perr
		}
		res.State = ComputeLedgerState(loaded, plan.merged, corrupt, projectID, nil)
		return res, nil
	}

	err = withLedgerLock(ledgerDir, func(root *os.Root) error {
		if err := validateExistingFileSingleLinkInRoot(root, eventsV2Name); err != nil {
			return err
		}
		existing, corrupt, endsWithNL, rerr := readLedgerEventsFromRoot(root, loaded)
		if rerr != nil {
			return rerr
		}
		plan, perr := planLedgerAppend(existing, corrupt, endsWithNL, loaded, events)
		if perr != nil {
			return perr
		}
		tmpState, serr := stageAtomicJSONLocked(root, stateV2Name, ComputeLedgerState(loaded, plan.merged, corrupt, "", nil))
		if serr != nil {
			return serr
		}
		defer func() {
			if tmpState != "" {
				_ = root.Remove(tmpState)
			}
		}()

		res.BackupSHA256 = "sha256:" + hex.EncodeToString(sum[:])
		exists, berr := verifyExistingV1Backup(root, backupName, sum, v1SrcStat, true)
		if berr != nil {
			return berr
		}
		if !exists {
			bf, oerr := root.OpenFile(backupName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, ledgerFilePerm)
			if oerr != nil {
				return fmt.Errorf("create v1 backup: %w", oerr)
			}
			if cerr := bf.Chmod(ledgerFilePerm); cerr != nil {
				_ = bf.Close()
				return cerr
			}
			_, werr := bf.Write(rawV1)
			serr := bf.Sync()
			cerr := bf.Close()
			if werr != nil {
				return fmt.Errorf("write v1 backup: %w", werr)
			}
			if serr != nil {
				return fmt.Errorf("sync v1 backup: %w", serr)
			}
			if cerr != nil {
				return fmt.Errorf("close v1 backup: %w", cerr)
			}
		}
		res.BackupPath = filepath.Join(ledgerDir, backupName)
		if checkNoSecrets(res.BackupPath) != nil {
			return errors.New("migration output blocked: backup path matched secret pattern")
		}

		appended, _, aerr := appendLedgerEventsLocked(root, loaded, events)
		if aerr != nil {
			return aerr
		}
		res.AppendedEvents = appended

		allEvents, afterCorrupt, _, rerr2 := readLedgerEventsFromRoot(root, loaded)
		if rerr2 != nil {
			return rerr2
		}
		state := ComputeLedgerState(loaded, allEvents, afterCorrupt, projectID, nil)
		if werr := commitAtomicJSONLocked(root, ledgerDir, tmpState, stateV2Name); werr != nil {
			return werr
		}
		tmpState = ""
		res.State = state
		return nil
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

func scoreValuesEqual(a, b LedgerScore) bool {
	return a.RubricDigest == b.RubricDigest &&
		a.Label == b.Label &&
		math.Abs(a.Score-b.Score) < 1e-9 &&
		a.Passed == b.Passed &&
		a.Applicable == b.Applicable &&
		a.Category == b.Category &&
		a.Summary == b.Summary &&
		slices.Equal(a.EvidenceRefs, b.EvidenceRefs)
}

func RecordJudgeScores(loaded *LoadedFactory, ledgerDir string, in JudgeInput, factoryRevision, judgeDriver, judgeModel string) (*LedgerEvent, *LedgerStateV2, error) {
	if err := validateLedgerDirSafe(ledgerDir); err != nil {
		return nil, nil, err
	}
	// P1-D: Scan ALL incoming fields for credentials FIRST so no error path ever echoes a credential!
	if err := checkJudgeInputNoSecrets(in); err != nil {
		return nil, nil, err
	}
	// P2-02: Normalize canonical ID fields before validation, comparisons, and deterministic eventId derivation.
	in.ProjectID = strings.TrimSpace(in.ProjectID)
	in.RootThreadID = strings.TrimSpace(in.RootThreadID)
	in.RunID = strings.TrimSpace(in.RunID)
	in.Kind = strings.TrimSpace(in.Kind)
	in.Status = strings.TrimSpace(in.Status)
	if err := validateIdentityComponent("projectId", in.ProjectID, true); err != nil {
		return nil, nil, err
	}
	if err := validateThreadIDCanonical("rootThreadId", in.RootThreadID); err != nil {
		return nil, nil, err
	}
	if err := validateIdentityComponent("runId", in.RunID, true); err != nil {
		return nil, nil, err
	}
	// P1-C & P2-08: Reserve runId "legacy" strictly for V1 migration events and reject synthetic "latest"!
	if strings.EqualFold(in.RunID, "legacy") {
		return nil, nil, errors.New(`runId "legacy" is reserved for V1 migration records`)
	}
	if strings.EqualFold(in.RunID, "latest") {
		return nil, nil, errors.New(`runId "latest" is a reserved placeholder; supply the genuine runId`)
	}
	if embeddedProj := embeddedThreadProject(in.RootThreadID); embeddedProj != "" && embeddedProj != in.ProjectID {
		return nil, nil, errors.New("rootThreadId project prefix does not match projectId")
	}
	canonThread := canonicalThreadID(in.RootThreadID)
	if err := validateIdentityComponent("rootThreadId", canonThread, true); err != nil {
		return nil, nil, err
	}
	if in.RemainingBudget != nil && *in.RemainingBudget < 0 {
		return nil, nil, errors.New("remainingBudget must be >= 0")
	}
	if in.CycleBaselineEvents != nil && *in.CycleBaselineEvents < 0 {
		return nil, nil, errors.New("cycleBaselineEvents must be >= 0")
	}
	in.Status = strings.TrimSpace(in.Status)
	if in.Status == "" {
		in.Status = "completed"
	}
	// R25 P2-05: Enforce configured terminal statuses on live writes and reserve "legacy" strictly for V1 migration.
	if strings.EqualFold(in.Status, "legacy") {
		return nil, nil, errors.New(`status "legacy" is reserved for V1 migration records`)
	}
	if !allowedLiveTaskStatuses(loaded)[in.Status] {
		return nil, nil, fmt.Errorf("status %q is not in configured selfImprovement.statuses", safeDiagValue(in.Status))
	}
	recordedAt := strings.TrimSpace(in.RecordedAt)
	if recordedAt == "" {
		recordedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if _, err := parseTimestamp(recordedAt); err != nil {
		return nil, nil, errors.New("invalid recordedAt timestamp (expected RFC3339)")
	}
	var finishedAtTime time.Time
	finishedAtStr := strings.TrimSpace(in.TaskFinishedAt)
	if finishedAtStr != "" {
		t, err := parseTimestamp(finishedAtStr)
		if err != nil {
			return nil, nil, errors.New("invalid taskFinishedAt timestamp (expected RFC3339)")
		}
		finishedAtTime = t
	}

	evComplete := true
	if in.EvidenceComplete != nil {
		evComplete = *in.EvidenceComplete
	}
	dismissReason := strings.TrimSpace(in.DismissReason)
	if dismissReason != "" {
		if in.EvidenceComplete != nil && *in.EvidenceComplete {
			return nil, nil, errors.New("dismissReason cannot be combined with evidenceComplete=true")
		}
		if in.Supersede {
			return nil, nil, errors.New("--supersede is not valid for evidence_dismissed events")
		}
		if len(in.Judgments) > 0 {
			return nil, nil, errors.New("evidence_dismissed must not include judgments")
		}
		switch dismissReason {
		case "covered_by_v1_legacy_cutoff", "excluded_self_improvement", "not_applicable":
		default:
			return nil, nil, errors.New("unsupported dismissReason (expected covered_by_v1_legacy_cutoff|excluded_self_improvement|not_applicable)")
		}
		evComplete = false
	}
	// P1-01/P2: --supersede is strictly invalid for evidence_pending!
	if !evComplete && in.Supersede {
		return nil, nil, errors.New("--supersede is not valid for evidence_pending events")
	}
	judgeDriver = strings.TrimSpace(judgeDriver)
	judgeModel = strings.TrimSpace(judgeModel)
	if evComplete && dismissReason == "" {
		if judgeDriver == "" || judgeModel == "" {
			return nil, nil, errors.New("task_scored requires explicit non-empty --judge-driver and --judge-model (refusing silent default attribution)")
		}
	}

	var storedEvent LedgerEvent
	var state LedgerStateV2

	err := withLedgerLock(ledgerDir, func(root *os.Root) error {
		existing, corrupt, endsWithNL, rerr := readLedgerEventsFromRoot(root, loaded)
		if rerr != nil {
			return rerr
		}
		if !endsWithNL {
			return errors.New("events-v2.jsonl has an unterminated last line; refusing write until repaired")
		}
		if corrupt > 0 {
			return fmt.Errorf("events-v2.jsonl contains %d corrupt line(s); refusing write until repaired", corrupt)
		}
		curState := ComputeLedgerState(loaded, existing, corrupt, in.ProjectID, nil)
		tKey := taskKeyFor(in.ProjectID, canonThread, in.RunID)

		// R21 P1-04 & R22 P1-04/P1-05: Resolve ONE authoritative completion timestamp per task BEFORE dismissal,
		// pending, and scoring paths! Prefer the latest authorized task_scored finishedAt FIRST (so later judgments
		// omitting taskFinishedAt NEVER reverse an explicit --supersede correction by inheriting stale evidence_pending),
		// falling back to prior confirmed evidence_pending finishedAt when no task_scored has recorded a timestamp yet.
		existingScoredFinishedAt := ""
		priorPendingFinishedAt := ""
		for i := range existing {
			ex := existing[i]
			if ex.Task == nil || taskKeyFor(ex.ProjectID, canonicalThreadID(ex.Task.RootThreadID), ex.Task.RunID) != tKey {
				continue
			}
			fin := strings.TrimSpace(ex.Task.FinishedAt)
			if fin == "" {
				continue
			}
			if _, perr := parseTimestamp(fin); perr != nil {
				continue
			}
			switch ex.Event {
			case "task_scored":
				existingScoredFinishedAt = fin
			case "evidence_pending":
				priorPendingFinishedAt = fin
			}
		}
		existingAuthFinishedAt := existingScoredFinishedAt
		if existingAuthFinishedAt == "" {
			existingAuthFinishedAt = priorPendingFinishedAt
		}

		if dismissReason != "" {
			if taskFullyScoredInState(loaded, curState, tKey) {
				return errors.New("task is already fully scored under all active rubrics; refusing evidence_dismissed")
			}
			// R22 P1-05: Reject any dismissal timestamp contradicting an authoritative ledger timestamp!
			if finishedAtStr != "" && existingAuthFinishedAt != "" {
				if prevFinTime, perr := parseTimestamp(existingAuthFinishedAt); perr != nil || !finishedAtTime.Equal(prevFinTime) {
					return fmt.Errorf("conflicting taskFinishedAt for task %s dismissal (existing %s, incoming %s); refusing contradictory evidence_dismissed", tKey, existingAuthFinishedAt, finishedAtStr)
				}
			}
			if dismissReason == "covered_by_v1_legacy_cutoff" {
				cutoffStr, hasCutoff := curState.LegacyCutoffs[legacyCutoffKey(in.ProjectID, canonThread)]
				if !hasCutoff {
					return errors.New("cannot dismiss as covered_by_v1_legacy_cutoff: thread has no V1 legacy cutoff")
				}
				if finishedAtStr == "" {
					return errors.New("covered_by_v1_legacy_cutoff dismissal requires confirmed taskFinishedAt at or before V1 legacy cutoff")
				}
				cutoffTime, cerr := parseTimestamp(cutoffStr)
				if cerr != nil || finishedAtTime.After(cutoffTime) {
					return fmt.Errorf("taskFinishedAt (%s) is after V1 legacy cutoff (%s); refusing historical dismissal", finishedAtStr, cutoffStr)
				}
			}
			evID := deterministicEventID("live", "evidence_dismissed", in.ProjectID, canonThread, in.RunID)
			for _, ex := range existing {
				if ex.Event == "evidence_dismissed" && ex.Task != nil &&
					taskKeyFor(ex.ProjectID, canonicalThreadID(ex.Task.RootThreadID), ex.Task.RunID) == tKey {
					if ex.DismissReason != dismissReason {
						return fmt.Errorf("task attempt was already dismissed with reason %q (cannot contradict with %q)", ex.DismissReason, dismissReason)
					}
					storedEvent = ex
					zero := 0
					state = ComputeLedgerState(loaded, existing, corrupt, in.ProjectID, &zero)
					state.LastTaskKey = tKey
					return nil
				}
			}
			ev := LedgerEvent{
				SchemaVersion: 2,
				Event:         "evidence_dismissed",
				EventID:       evID,
				RecordedAt:    recordedAt,
				ProjectID:     in.ProjectID,
				Source:        "live",
				Task: &LedgerTaskRef{
					RootThreadID: canonThread,
					RunID:        in.RunID,
					Kind:         in.Kind,
					FinishedAt:   finishedAtStr,
					Status:       in.Status,
				},
				Factory: &LedgerFactoryMeta{
					Revision:    factoryRevision,
					Digest:      loaded.Digest,
					JudgeDriver: judgeDriver,
					JudgeModel:  judgeModel,
				},
				EvidenceComplete: &evComplete,
				DismissReason:    dismissReason,
			}
			plan, perr := planLedgerAppend(existing, corrupt, endsWithNL, loaded, []LedgerEvent{ev})
			if perr != nil {
				return perr
			}
			tmpState, serr := stageAtomicJSONLocked(root, stateV2Name, ComputeLedgerState(loaded, plan.merged, corrupt, "", nil))
			if serr != nil {
				return serr
			}
			_, eff, aerr := appendLedgerEventsLocked(root, loaded, []LedgerEvent{ev})
			if aerr != nil {
				_ = root.Remove(tmpState)
				return aerr
			}
			storedEvent = eff[0]
			all, afterCorrupt, _, rerr2 := readLedgerEventsFromRoot(root, loaded)
			if rerr2 != nil {
				_ = root.Remove(tmpState)
				return rerr2
			}
			zero := 0
			state = ComputeLedgerState(loaded, all, afterCorrupt, in.ProjectID, &zero)
			state.EffectiveTasksDelta = state.TotalTasksScored - curState.TotalTasksScored
			state.LastTaskKey = tKey
			return commitAtomicJSONLocked(root, ledgerDir, tmpState, stateV2Name)
		}

		if evComplete {
			if finishedAtStr == "" {
				if existingAuthFinishedAt != "" {
					if pt, perr := parseTimestamp(existingAuthFinishedAt); perr == nil {
						finishedAtStr = existingAuthFinishedAt
						finishedAtTime = pt
					}
				}
			} else if existingAuthFinishedAt != "" && !in.Supersede {
				// R21 P1-04 & R22 P1-04: Enforce completion timestamp conflict across EVERY scoring path AND
				// against confirmed prior evidence_pending timestamps — never silently rewrite confirmed timestamps!
				if prevFinTime, perr := parseTimestamp(existingAuthFinishedAt); perr != nil || !finishedAtTime.Equal(prevFinTime) {
					return fmt.Errorf("conflicting taskFinishedAt for task %s (existing %s, incoming %s); pass --supersede to record an explicit revision", tKey, existingAuthFinishedAt, finishedAtStr)
				}
			}
		} else if finishedAtStr != "" && existingAuthFinishedAt != "" {
			// R22 P1-04: Never allow a second evidence_pending to silently overwrite an earlier confirmed timestamp!
			if prevFinTime, perr := parseTimestamp(existingAuthFinishedAt); perr != nil || !finishedAtTime.Equal(prevFinTime) {
				return fmt.Errorf("conflicting evidence_pending taskFinishedAt for task %s (existing %s, incoming %s)", tKey, existingAuthFinishedAt, finishedAtStr)
			}
		}

		// Unconditionally enforce V1 legacy cutoff watermark:
		// - task_scored ALWAYS requires taskFinishedAt strictly after cutoff;
		// - evidence_pending allows empty taskFinishedAt (when completedAt cannot be confirmed yet),
		//   while still rejecting any explicit taskFinishedAt <= cutoff (use --dismiss-reason covered_by_v1_legacy_cutoff to dismiss).
		if cutoffStr, hasCutoff := curState.LegacyCutoffs[legacyCutoffKey(in.ProjectID, canonThread)]; hasCutoff {
			if finishedAtStr == "" {
				if evComplete {
					return fmt.Errorf("thread %s was migrated from V1 (legacy cutoff %s); provide taskFinishedAt strictly after cutoff to score a newer run", canonThread, cutoffStr)
				}
			} else {
				cutoffTime, cerr := parseTimestamp(cutoffStr)
				if cerr == nil && !finishedAtTime.After(cutoffTime) {
					return fmt.Errorf("thread %s run %s finishedAt (%s) is at or before V1 legacy cutoff (%s); refusing to double-score historical V1 task", canonThread, in.RunID, finishedAtStr, cutoffStr)
				}
			}
		}

		if !evComplete {
			if taskFullyScoredInState(loaded, curState, tKey) {
				return errors.New("task is already fully scored under all active rubrics; refusing stale evidence_pending")
			}
			for _, ex := range existing {
				if ex.Event == "evidence_dismissed" && ex.Task != nil &&
					taskKeyFor(ex.ProjectID, canonicalThreadID(ex.Task.RootThreadID), ex.Task.RunID) == tKey {
					return errors.New("task attempt was already dismissed; refusing stale evidence_pending")
				}
			}
			var priorPending []LedgerEvent
			for _, ex := range existing {
				if ex.Event == "evidence_pending" && ex.Task != nil &&
					taskKeyFor(ex.ProjectID, canonicalThreadID(ex.Task.RootThreadID), ex.Task.RunID) == tKey {
					priorPending = append(priorPending, ex)
				}
			}
			isCurrentlyPending := slices.Contains(curState.EvidencePending, tKey)
			if isCurrentlyPending {
				for _, prev := range priorPending {
					if prev.Task != nil && prev.Task.FinishedAt == finishedAtStr && prev.Task.Status == in.Status && prev.Task.Kind == in.Kind {
						storedEvent = prev
						zero := 0
						state = ComputeLedgerState(loaded, existing, corrupt, in.ProjectID, &zero)
						state.LastTaskKey = tKey
						return nil
					}
				}
			}
			evID := deterministicEventID("live", "evidence_pending", in.ProjectID, canonThread, in.RunID)
			if len(priorPending) > 0 {
				// Supplementary or renewed retry (e.g. refined metadata or renewing pending after partial score).
				evID = deterministicEventID("live", "evidence_pending", in.ProjectID, canonThread, in.RunID, finishedAtStr, in.Status, in.Kind, fmt.Sprintf("retry-%d", len(priorPending)+1))
			}
			ev := LedgerEvent{
				SchemaVersion: 2,
				Event:         "evidence_pending",
				EventID:       evID,
				RecordedAt:    recordedAt,
				ProjectID:     in.ProjectID,
				Source:        "live",
				Task: &LedgerTaskRef{
					RootThreadID: canonThread,
					RunID:        in.RunID,
					Kind:         in.Kind,
					FinishedAt:   finishedAtStr,
					Status:       in.Status,
				},
				Factory: &LedgerFactoryMeta{
					Revision:    factoryRevision,
					Digest:      loaded.Digest,
					JudgeDriver: judgeDriver,
					JudgeModel:  judgeModel,
				},
				EvidenceComplete: &evComplete,
			}
			plan, perr := planLedgerAppend(existing, corrupt, endsWithNL, loaded, []LedgerEvent{ev})
			if perr != nil {
				return perr
			}
			tmpState, serr := stageAtomicJSONLocked(root, stateV2Name, ComputeLedgerState(loaded, plan.merged, corrupt, "", nil))
			if serr != nil {
				return serr
			}
			_, eff, aerr := appendLedgerEventsLocked(root, loaded, []LedgerEvent{ev})
			if aerr != nil {
				_ = root.Remove(tmpState)
				return aerr
			}
			storedEvent = eff[0]
			all, afterCorrupt, _, rerr2 := readLedgerEventsFromRoot(root, loaded)
			if rerr2 != nil {
				_ = root.Remove(tmpState)
				return rerr2
			}
			zero := 0
			state = ComputeLedgerState(loaded, all, afterCorrupt, in.ProjectID, &zero)
			state.LastTaskKey = tKey
			return commitAtomicJSONLocked(root, ledgerDir, tmpState, stateV2Name)
		}

		if prevDismiss, wasDismissed := curState.DismissedTasks[tKey]; wasDismissed {
			return fmt.Errorf("task attempt was already dismissed (%s); refusing to score without explicit reversal", prevDismiss)
		}

		if len(in.Judgments) == 0 {
			return errors.New("judgments must contain at least one scorer entry")
		}

		scores := make(map[string]LedgerScore, len(in.Judgments))
		for _, slug := range sortedKeys(in.Judgments) {
			sc, ok := loaded.Scorers[slug]
			if !ok {
				return errors.New("unknown scorer slug (not registered in .factory/scorers/)")
			}
			if !ScorerAutoEnabled(sc) {
				return fmt.Errorf("scorer %q is disabled for automatic scoring (samplingRate: 0)", slug)
			}
			scored, serr := buildValidatedScore(sc, in.Judgments[slug])
			if serr != nil {
				return fmt.Errorf("scorer %s: %w", slug, serr)
			}
			scores[slug] = scored
		}

		latestByScorer := map[string]LedgerScore{}
		latestEventByScorer := map[string]LedgerEvent{}
		latestEventIdxByScorer := map[string]int{}
		var latestTaskEvent *LedgerEvent
		var latestTimestampEvent *LedgerEvent
		hasScoredFin := false
		priorEventCount := 0
		existingIDs := map[string]bool{}
		for i := range existing {
			ex := existing[i]
			existingIDs[ex.EventID] = true
			if ex.Task == nil || taskKeyFor(ex.ProjectID, canonicalThreadID(ex.Task.RootThreadID), ex.Task.RunID) != tKey {
				continue
			}
			hasValidFin := strings.TrimSpace(ex.Task.FinishedAt) != ""
			if hasValidFin {
				if _, perr := parseTimestamp(ex.Task.FinishedAt); perr != nil {
					hasValidFin = false
				}
			}
			switch ex.Event {
			case "evidence_pending":
				if hasValidFin && !hasScoredFin {
					finCopy := ex
					latestTimestampEvent = &finCopy
				}
			case "task_scored":
				priorEventCount++
				evCopy := ex
				latestTaskEvent = &evCopy
				if hasValidFin {
					hasScoredFin = true
					finCopy := ex
					latestTimestampEvent = &finCopy
				}
				for slug, sc := range ex.Scores {
					latestByScorer[slug] = sc
					latestEventByScorer[slug] = evCopy
					latestEventIdxByScorer[slug] = i
				}
			}
		}

		if in.Supersede && latestTaskEvent == nil && latestTimestampEvent == nil {
			return fmt.Errorf("--supersede requires an existing task_scored or timestamped evidence_pending event for task %s", tKey)
		}

		allIdentical := len(scores) > 0
		changedByPred := map[string][]string{}
		identicalByPred := map[string][]string{}
		var brandNewSlugs []string
		var matchedReplayEvent *LedgerEvent
		for _, slug := range sortedKeys(scores) {
			incoming := scores[slug]
			prev, hasPrev := latestByScorer[slug]
			if !hasPrev {
				allIdentical = false
				brandNewSlugs = append(brandNewSlugs, slug)
				continue
			}
			prevEv := latestEventByScorer[slug]
			if prev.RubricDigest == incoming.RubricDigest {
				if !scoreValuesEqual(prev, incoming) {
					allIdentical = false
					if !in.Supersede {
						return fmt.Errorf("conflicting score for task %s scorer %q under same rubricDigest %s; pass --supersede to record an explicit revision", tKey, slug, incoming.RubricDigest)
					}
					changedByPred[prevEv.EventID] = append(changedByPred[prevEv.EventID], slug)
				} else {
					identicalByPred[prevEv.EventID] = append(identicalByPred[prevEv.EventID], slug)
					evCopy := prevEv
					matchedReplayEvent = &evCopy
				}
			} else {
				// Same scorer under a DIFFERENT rubric digest (including rollback B -> A)!
				allIdentical = false
				changedByPred[prevEv.EventID] = append(changedByPred[prevEv.EventID], slug)
			}
		}

		// P2-07: Backfilling a previously missing completion timestamp on identical score replays
		// must write a superseding event so observation-window eligibility and effectiveTime are updated!
		if allIdentical && !in.Supersede && finishedAtStr != "" && existingScoredFinishedAt == "" && latestTaskEvent != nil {
			allIdentical = false
		}

		// P1-A & P2-Replay: Idempotent replay writes 0 new events, returns the exact stored event when one event
		// holds all replayed scorers, or synthesizes the current effective scores anchored on the most recently
		// appended contributing event (by append index, immune to same-second/fractional-second timestamp formats).
		if allIdentical && !in.Supersede {
			distinctEvents := map[string]LedgerEvent{}
			var latestContrib LedgerEvent
			latestIdx := -1
			hasLatest := false
			for _, slug := range sortedKeys(scores) {
				pe := latestEventByScorer[slug]
				peIdx := latestEventIdxByScorer[slug]
				distinctEvents[pe.EventID] = pe
				if !hasLatest || peIdx > latestIdx {
					latestContrib = pe
					latestIdx = peIdx
					hasLatest = true
				}
			}
			if len(distinctEvents) == 1 && hasLatest {
				storedEvent = latestContrib
			} else if hasLatest {
				effectiveScores := make(map[string]LedgerScore, len(scores))
				for _, slug := range sortedKeys(scores) {
					effectiveScores[slug] = latestByScorer[slug]
				}
				combined := latestContrib
				combined.Scores = effectiveScores
				storedEvent = combined
			} else if matchedReplayEvent != nil {
				storedEvent = *matchedReplayEvent
			} else if latestTaskEvent != nil {
				storedEvent = *latestTaskEvent
			}
			zero := 0
			state = ComputeLedgerState(loaded, existing, corrupt, in.ProjectID, &zero)
			persisted := ComputeLedgerState(loaded, existing, corrupt, "", nil)
			return writeAtomicJSONLocked(root, ledgerDir, stateV2Name, persisted)
		}

		// P1-E: Group outgoing scores strictly by predecessor eventId so EVERY changed/overlapped
		// dimension links to its exact predecessor (never conflating split predecessors into one event!).
		type emitGroup struct {
			predID  string
			predIdx int
			slugs   []string
		}
		var groups []emitGroup
		predIndexByID := map[string]int{}
		for slug, idx := range latestEventIdxByScorer {
			predIndexByID[latestEventByScorer[slug].EventID] = idx
		}

		switch {
		case len(changedByPred) > 0:
			for predID, slugs := range changedByPred {
				slices.Sort(slugs)
				groups = append(groups, emitGroup{predID: predID, predIdx: predIndexByID[predID], slugs: slugs})
			}
			slices.SortFunc(groups, func(a, b emitGroup) int {
				if a.predIdx != b.predIdx {
					return a.predIdx - b.predIdx
				}
				return strings.Compare(a.predID, b.predID)
			})
			if len(brandNewSlugs) > 0 {
				if len(groups) == 1 {
					groups[0].slugs = append(groups[0].slugs, brandNewSlugs...)
					slices.Sort(groups[0].slugs)
				} else {
					slices.Sort(brandNewSlugs)
					groups = append(groups, emitGroup{predID: "", predIdx: len(existing), slugs: brandNewSlugs})
				}
			}
		case len(brandNewSlugs) > 0:
			// Incremental scoring of brand-new scorer(s): only emit the new scorer(s) (unchanged scorers stay on their prior events).
			slices.Sort(brandNewSlugs)
			predID := ""
			if in.Supersede {
				if latestTimestampEvent != nil {
					predID = latestTimestampEvent.EventID
				} else if latestTaskEvent != nil {
					predID = latestTaskEvent.EventID
				}
			}
			groups = append(groups, emitGroup{predID: predID, predIdx: len(existing), slugs: brandNewSlugs})
		default:
			// Explicit --supersede on all-identical score(s): group by each scorer's exact predecessor event.
			for predID, slugs := range identicalByPred {
				slices.Sort(slugs)
				groups = append(groups, emitGroup{predID: predID, predIdx: predIndexByID[predID], slugs: slugs})
			}
			slices.SortFunc(groups, func(a, b emitGroup) int {
				if a.predIdx != b.predIdx {
					return a.predIdx - b.predIdx
				}
				return strings.Compare(a.predID, b.predID)
			})
		}

		toAppend := make([]LedgerEvent, 0, len(groups))
		for gi, grp := range groups {
			grpScores := make(map[string]LedgerScore, len(grp.slugs))
			var grpDigestParts []string
			for _, slug := range grp.slugs {
				grpScores[slug] = scores[slug]
				grpDigestParts = append(grpDigestParts, slug+"="+scores[slug].RubricDigest)
			}
			baseEventID := deterministicEventID("live", "task_scored", in.ProjectID, canonThread, in.RunID, strings.Join(grpDigestParts, ","))
			eventID := baseEventID
			if in.Supersede || grp.predID != "" || existingIDs[baseEventID] {
				if in.Supersede || existingIDs[baseEventID] {
					eventID = deterministicEventID("live", "task_scored_rev", in.ProjectID, canonThread, in.RunID, strings.Join(grpDigestParts, ","), fmt.Sprintf("rev-%d", priorEventCount+1+gi))
				}
			}
			existingIDs[eventID] = true
			toAppend = append(toAppend, LedgerEvent{
				SchemaVersion:     2,
				Event:             "task_scored",
				EventID:           eventID,
				RecordedAt:        recordedAt,
				ProjectID:         in.ProjectID,
				Source:            "live",
				SupersedesEventID: grp.predID,
				Task: &LedgerTaskRef{
					RootThreadID: canonThread,
					RunID:        in.RunID,
					Kind:         in.Kind,
					FinishedAt:   finishedAtStr,
					Status:       in.Status,
				},
				Factory: &LedgerFactoryMeta{
					Revision:    factoryRevision,
					Digest:      loaded.Digest,
					JudgeDriver: judgeDriver,
					JudgeModel:  judgeModel,
				},
				Scores:           grpScores,
				Signals:          in.Signals,
				EvidenceComplete: &evComplete,
			})
		}

		plan, perr := planLedgerAppend(existing, corrupt, endsWithNL, loaded, toAppend)
		if perr != nil {
			return perr
		}
		if in.RemainingBudget != nil && len(plan.toWrite) > *in.RemainingBudget {
			return fmt.Errorf("score-record requires %d appended event(s), exceeding remaining cycle write budget (%d)", len(plan.toWrite), *in.RemainingBudget)
		}
		if in.CycleBaselineEvents != nil {
			// R26 P2-07: Count project-scoped task_scored events so concurrent projects sharing one ledger
			// never consume each other's per-cycle batchSize write budgets!
			existingScoredEvents := 0
			for _, ex := range existing {
				if ex.Event == "task_scored" && strings.TrimSpace(ex.ProjectID) == in.ProjectID {
					existingScoredEvents++
				}
			}
			if existingScoredEvents < *in.CycleBaselineEvents {
				return fmt.Errorf("cycleBaselineEvents (%d) exceeds current ledger task_scored count (%d)", *in.CycleBaselineEvents, existingScoredEvents)
			}
			batchSize := 20
			if loaded != nil && loaded.Manifest.XOpengent != nil && loaded.Manifest.XOpengent.SelfImprovement.BatchSize > 0 {
				batchSize = loaded.Manifest.XOpengent.SelfImprovement.BatchSize
			}
			usedInCycle := existingScoredEvents - *in.CycleBaselineEvents
			if usedInCycle+len(plan.toWrite) > batchSize {
				return fmt.Errorf("score-record requires %d appended event(s) with %d already committed in cycle, exceeding batchSize (%d)", len(plan.toWrite), usedInCycle, batchSize)
			}
		}
		// P2-03 & R22 P2-11: Preflight and stage unfiltered state-v2.json BEFORE appending to events-v2.jsonl
		// so state-file failures never leave a partial append behind AND multi-project findings stay intact on disk!
		tmpState, serr := stageAtomicJSONLocked(root, stateV2Name, ComputeLedgerState(loaded, plan.merged, corrupt, "", nil))
		if serr != nil {
			return serr
		}

		appended, eff, aerr := appendLedgerEventsLocked(root, loaded, toAppend)
		if aerr != nil {
			_ = root.Remove(tmpState)
			return aerr
		}
		storedEvent = eff[len(eff)-1]
		all, afterCorrupt, _, rerr2 := readLedgerEventsFromRoot(root, loaded)
		if rerr2 != nil {
			_ = root.Remove(tmpState)
			return rerr2
		}
		newTasks := 0
		// R23 P2-01: A task's VERY FIRST task_scored write (priorEventCount == 0) is a brand-new scored task
		// even when --supersede was required to correct a prior evidence_pending timestamp!
		if appended > 0 && priorEventCount == 0 {
			newTasks = 1
		}
		state = ComputeLedgerState(loaded, all, afterCorrupt, in.ProjectID, &newTasks)
		state.NewTasksDelta = newTasks
		state.EffectiveTasksDelta = state.TotalTasksScored - curState.TotalTasksScored
		state.ScoredOpsDelta = appended
		state.LastTaskKey = tKey
		return commitAtomicJSONLocked(root, ledgerDir, tmpState, stateV2Name)
	})
	if err != nil {
		return nil, nil, err
	}
	state.LastTaskKey = taskKeyFor(in.ProjectID, canonThread, in.RunID)
	return &storedEvent, &state, nil
}

func validateRefURLForFinding(source, event, refType, refURL string) error {
	if err := checkNoSecrets(refURL); err != nil {
		return fmt.Errorf("finding refUrl: %w", err)
	}
	u := strings.TrimSpace(refURL)
	if refType == "legacy" {
		if source != "v1_migration" || event != "pr_merged" || u != "" {
			return errors.New(`refType "legacy" is only valid on v1_migration pr_merged events with empty refUrl`)
		}
		return nil
	}
	validateHTTPS := func(pattern *regexp.Regexp, kind string) error {
		parsed, err := url.Parse(u)
		if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Host == "" || parsed.Hostname() == "" || parsed.Opaque != "" || parsed.User != nil {
			return fmt.Errorf("%s requires valid credential-free https %s URL", event, kind)
		}
		if port := parsed.Port(); port != "" {
			p, perr := strconv.Atoi(port)
			if perr != nil || p < 1 || p > 65535 {
				return fmt.Errorf("%s requires valid port in %s URL", event, kind)
			}
		}
		if pattern != nil {
			if !pattern.MatchString(parsed.Path) {
				return fmt.Errorf("%s requires valid %s URL path", event, kind)
			}
			for _, seg := range strings.Split(strings.Trim(parsed.Path, "/"), "/") {
				if seg == "" || seg == "." || seg == ".." {
					return fmt.Errorf("%s requires canonical %s URL path", event, kind)
				}
			}
		}
		return nil
	}

	switch event {
	case "pr_opened", "pr_closed":
		if refType != "pr" {
			return fmt.Errorf("%s requires refType=\"pr\"", event)
		}
		return validateHTTPS(pullPathRe, "PR")
	case "pr_merged":
		switch refType {
		case "pr":
			return validateHTTPS(pullPathRe, "PR")
		case "commit":
			return validateHTTPS(commitPathRe, "commit")
		case "legacy":
			if u != "" {
				return errors.New(`v1_migration legacy pr_merged must not carry a refUrl`)
			}
			return nil
		default:
			return errors.New("pr_merged requires refType in pr|commit")
		}
	case "finding_reopened", "verification_completed":
		if u != "" {
			if refType == "commit" {
				return validateHTTPS(commitPathRe, "commit")
			}
			return validateHTTPS(pullPathRe, "PR")
		}
	case "finding_observed", "proposal_created":
		if u != "" {
			switch refType {
			case "pr":
				return validateHTTPS(pullPathRe, "PR")
			case "commit":
				return validateHTTPS(commitPathRe, "commit")
			case "issue":
				return validateHTTPS(issuePathRe, "issue")
			default:
				return validateHTTPS(nil, "remediation")
			}
		}
	}
	return nil
}

func RecordFindingTransition(loaded *LoadedFactory, ledgerDir string, in FindingInput) (*LedgerEvent, *LedgerStateV2, error) {
	if err := validateLedgerDirSafe(ledgerDir); err != nil {
		return nil, nil, err
	}
	// P1-D: Scan ALL fields FIRST so credentials are NEVER echoed in any error message!
	if err := checkFindingInputNoSecrets(in); err != nil {
		return nil, nil, err
	}
	in.ProjectID = strings.TrimSpace(in.ProjectID)
	in.Event = strings.TrimSpace(in.Event)
	allowed := map[string]bool{
		"finding_observed": true, "proposal_created": true,
		"pr_opened": true, "pr_merged": true, "pr_closed": true,
		"verification_completed": true, "finding_reopened": true,
	}
	if !allowed[in.Event] {
		return nil, nil, errors.New("unsupported finding event type")
	}
	if err := validateIdentityComponent("projectId", in.ProjectID, true); err != nil {
		return nil, nil, err
	}
	mergedAtStr := strings.TrimSpace(in.Finding.MergedAt)
	topMergedAt := strings.TrimSpace(in.MergedAt)
	if mergedAtStr != "" && topMergedAt != "" {
		t1, e1 := parseTimestamp(mergedAtStr)
		t2, e2 := parseTimestamp(topMergedAt)
		if e1 != nil || e2 != nil {
			return nil, nil, errors.New("invalid mergedAt timestamp (expected RFC3339)")
		}
		if !t1.Equal(t2) {
			return nil, nil, errors.New("conflicting mergedAt and finding.mergedAt timestamps")
		}
	} else if mergedAtStr == "" {
		mergedAtStr = topMergedAt
	}
	if mergedAtStr != "" {
		if in.Event != "pr_merged" {
			return nil, nil, errors.New("mergedAt is only valid for pr_merged events")
		}
		if _, err := parseTimestamp(mergedAtStr); err != nil {
			return nil, nil, errors.New("invalid mergedAt timestamp (expected RFC3339)")
		}
	}
	explicitRecordedAt := strings.TrimSpace(in.RecordedAt)
	if in.Event == "pr_merged" && mergedAtStr == "" && explicitRecordedAt == "" {
		return nil, nil, errors.New("pr_merged requires an explicit authentic merge timestamp via finding.mergedAt or recordedAt (refusing to default to inspection time)")
	}
	ts := explicitRecordedAt
	if ts == "" {
		ts = time.Now().UTC().Format(time.RFC3339)
	}
	if _, err := parseTimestamp(ts); err != nil {
		return nil, nil, errors.New("invalid recordedAt timestamp (expected RFC3339)")
	}
	cats, cerr := normalizeFindingCategories(&in.Finding)
	if cerr != nil {
		return nil, nil, cerr
	}
	findingCopy := in.Finding
	findingCopy.Category = strings.TrimSpace(in.Finding.Category)
	findingCopy.Categories = cats
	findingCopy.MergedAt = mergedAtStr
	if findingCopy.RefType == "" && findingCopy.RefURL != "" {
		findingCopy.RefType = classifyRefURL(findingCopy.RefURL)
	}
	if err := validateRefURLForFinding("live", in.Event, findingCopy.RefType, findingCopy.RefURL); err != nil {
		return nil, nil, err
	}
	findingCopy.RefURL = canonicalRefURL(findingCopy.RefURL)

	var storedEvent LedgerEvent
	var state LedgerStateV2
	err := withLedgerLock(ledgerDir, func(root *os.Root) error {
		existing, corrupt, endsWithNL, rerr := readLedgerEventsFromRoot(root, loaded)
		if rerr != nil {
			return rerr
		}
		if !endsWithNL {
			return errors.New("events-v2.jsonl has an unterminated last line; refusing write until repaired")
		}
		if corrupt > 0 {
			return fmt.Errorf("events-v2.jsonl contains %d corrupt line(s); refusing write until repaired", corrupt)
		}
		curState := ComputeLedgerState(loaded, existing, corrupt, in.ProjectID, nil)

		validTaskKeysByCat := map[string]map[string]bool{}
		for cat, fs := range curState.Findings {
			s := map[string]bool{}
			for _, tk := range fs.UniqueTaskKeys {
				s[tk] = true
			}
			validTaskKeysByCat[cat] = s
		}
		coveredCatsByTaskKeys := map[string]bool{}
		for _, tk := range findingCopy.TaskKeys {
			parts := strings.Split(tk, "|")
			if len(parts) != 3 {
				return errors.New("taskKey must have exact 3-part format <projectId>|<rootThreadId>|<runId>")
			}
			if parts[0] != in.ProjectID {
				return errors.New("taskKey does not belong to specified projectId")
			}
			matchedAnyCat := false
			for _, cat := range cats {
				if validTaskKeysByCat[cat][tk] {
					matchedAnyCat = true
					coveredCatsByTaskKeys[cat] = true
				}
			}
			if !matchedAnyCat {
				return errors.New("taskKey is not an existing failed task for the specified project and categories")
			}
		}
		// R25 P2-02: When explicit taskKeys are supplied on multi-category PR transitions, verify EVERY
		// category in cats has at least one covered active failed task so the transition applies atomically
		// across all declared categories (never half-applied on replay!).
		if len(findingCopy.TaskKeys) > 0 && (in.Event == "pr_opened" || in.Event == "pr_merged") {
			for _, cat := range cats {
				if !coveredCatsByTaskKeys[cat] {
					return fmt.Errorf("%s explicit finding.taskKeys does not cover any active failed task for category %q", in.Event, safeDiagValue(cat))
				}
			}
		}
		if in.Event == "pr_merged" && len(findingCopy.TaskKeys) > 0 {
			effectiveMergeStr := findingCopy.MergedAt
			if effectiveMergeStr == "" {
				effectiveMergeStr = ts
			}
			mergeInstant, _ := parseTimestamp(effectiveMergeStr)
			effTimes := computeTaskEffectiveTimes(existing, in.ProjectID)
			for _, tk := range findingCopy.TaskKeys {
				if ft, ok := effTimes[tk]; ok && ft.After(mergeInstant) {
					return errors.New("pr_merged finding.taskKeys cannot include tasks completed after mergedAt")
				}
			}
		}

		// R25 P2-04 & R26 P2-05: Scan existing events FIRST so exact idempotent retries of the ACTUAL latest
		// finding event shared by every affected category (including chained EventIDs, `pr_opened`, `pr_closed`)
		// short-circuit cleanly BEFORE transition validation ONLY when:
		//  1. RecordedAt matches identically,
		//  2. ZERO state-mutating events (task_scored / evidence_dismissed / evidence_pending) for this project
		//     intervened after that finding event, AND
		//  3. The normalized payload is semantically equal!
		// Otherwise, full transition validation runs and a fresh chained EventID is derived if needed.
		latestFindingEvForCat := map[string]LedgerEvent{}
		latestFindingIdxForCat := map[string]int{}
		seenEventIDs := map[string]bool{}
		lastProjectStateChangeIdx := -1
		for idx, ex := range existing {
			seenEventIDs[ex.EventID] = true
			if strings.TrimSpace(ex.ProjectID) != in.ProjectID {
				continue
			}
			if ex.Event == "task_scored" || ex.Event == "evidence_dismissed" || ex.Event == "evidence_pending" {
				lastProjectStateChangeIdx = idx
				continue
			}
			if ex.Finding == nil {
				continue
			}
			exCats, cerr := normalizeFindingCategories(ex.Finding)
			if cerr != nil {
				continue
			}
			for _, ec := range exCats {
				latestFindingEvForCat[ec] = ex
				latestFindingIdxForCat[ec] = idx
			}
		}
		if firstLatest, ok := latestFindingEvForCat[cats[0]]; ok && firstLatest.EventID != "" && firstLatest.Source == "live" &&
			firstLatest.RecordedAt == ts && latestFindingIdxForCat[cats[0]] > lastProjectStateChangeIdx {
			allShareLatest := true
			for _, c := range cats[1:] {
				if latestFindingEvForCat[c].EventID != firstLatest.EventID {
					allShareLatest = false
					break
				}
			}
			if allShareLatest {
				probe := LedgerEvent{
					SchemaVersion: 2,
					Event:         in.Event,
					EventID:       firstLatest.EventID,
					RecordedAt:    ts,
					ProjectID:     in.ProjectID,
					Source:        "live",
					Finding:       &findingCopy,
				}
				if eventsSemanticallyEqual(firstLatest, probe) {
					storedEvent = firstLatest
					state = curState
					return nil
				}
			}
		}

		for _, cat := range cats {
			fs, exists := curState.Findings[cat]
			curStatus := ""
			if exists {
				curStatus = fs.Status
			}
			// P1-B: Build full known ref universe (open + merged + ever-merged) and reject any ambiguous short SHA uniformly!
			knownSet := map[string]bool{}
			var allKnownRefs []string
			for _, grp := range [][]string{fs.OpenRefs, fs.MergedRefs, fs.EverMergedRefs} {
				for _, r := range grp {
					if r != "" && !knownSet[r] {
						knownSet[r] = true
						allKnownRefs = append(allKnownRefs, r)
					}
				}
			}
			if findingCopy.RefURL != "" {
				if _, kind := resolveRefInSet(allKnownRefs, findingCopy.RefURL); kind == refAmbiguous {
					return errors.New("ambiguous short commit SHA refUrl matches multiple known refs for this category")
				}
			}
			switch in.Event {
			case "finding_observed":
				if curStatus == "pr_open" || curStatus == "monitoring" || curStatus == "verified" {
					return fmt.Errorf("category cannot transition to finding_observed from status %q", curStatus)
				}
			case "proposal_created":
				if curStatus != "" && curStatus != "observed" && curStatus != "reopened" {
					return fmt.Errorf("category cannot transition to proposal_created from status %q", curStatus)
				}
			case "pr_opened":
				if containsCanonicalRef(fs.EverMergedRefs, findingCopy.RefURL) {
					return errors.New("cannot open PR ref that was already merged for this category")
				}
				if len(fs.OpenRefs) > 0 {
					return errors.New("category already has an active open PR; close or merge it before opening another")
				}
			case "pr_merged":
				// P1-B: Reject duplicate pr_merged on any ever-merged ref (including :0443 and Git short/long SHA equivalents)!
				if findingCopy.RefURL != "" && containsCanonicalRef(fs.EverMergedRefs, findingCopy.RefURL) {
					return errors.New("ref was already merged for this category; refusing duplicate pr_merged")
				}
				if len(fs.OpenRefs) > 0 && findingCopy.RefURL != "" && !containsCanonicalRef(fs.OpenRefs, findingCopy.RefURL) {
					return errors.New("category has a different active open PR; cannot mark unrelated ref merged")
				}
			case "pr_closed":
				// P1-C: Allow closing ANY currently open ref for this cause (supports multiple V1 PRs on one cause!).
				if !containsCanonicalRef(fs.OpenRefs, findingCopy.RefURL) {
					return errors.New("refUrl is not an active open PR for this category")
				}
			case "verification_completed":
				if curStatus != "monitoring" {
					return fmt.Errorf("category cannot record verification_completed from status %q (must be monitoring after pr_merged)", curStatus)
				}
				if findingCopy.RefURL != "" && (fs.ActiveRefURL == "" || !sameCanonicalRef(findingCopy.RefURL, fs.ActiveRefURL)) {
					return errors.New("active monitoring ref does not match verification refUrl")
				}
				windowSize := curState.Windows.WindowSize
				if windowSize <= 0 {
					windowSize = 20
				}
				verTime, _ := parseTimestamp(ts)
				mergeTime, merr := parseTimestamp(fs.LatestMergedAt)
				if merr != nil || fs.LatestMergedAt == "" {
					return errors.New("category cannot record verification_completed without an active merged timestamp")
				}
				observedByVer := countConfirmedTasksInWindow(existing, in.ProjectID, mergeTime, verTime)
				if observedByVer < windowSize {
					return fmt.Errorf("category cannot record verification_completed before completing full post-merge observation window by %s (%d/%d confirmed tasks)", ts, observedByVer, windowSize)
				}
			case "finding_reopened":
				if curStatus != "monitoring" && curStatus != "verified" && curStatus != "pr_open" {
					return fmt.Errorf("category cannot record finding_reopened from status %q", curStatus)
				}
				if findingCopy.RefURL != "" {
					activeRefs := append([]string{}, fs.OpenRefs...)
					activeRefs = append(activeRefs, fs.MergedRefs...)
					_, kind := resolveRefInSet(activeRefs, findingCopy.RefURL)
					if kind == refNoMatch {
						return errors.New("refUrl does not match any active or merged ref for this category")
					}
					if kind == refAmbiguous {
						return errors.New("ambiguous short commit SHA refUrl matches multiple refs for this category")
					}
				}
			}
		}

		// R25 P2-04 & R26 P2-05: Compute deterministic EventID; if baseID already exists from an earlier
		// lifecycle cycle or before an intervening task state change at the exact same second, chain EventID
		// to the per-category predecessor event IDs + state position so the new transition appends cleanly!
		baseID := deterministicEventID("finding", in.Event, in.ProjectID, encodeCanonicalCategoriesForID(cats), findingCopy.RefURL, ts)
		eventID := baseID
		if seenEventIDs[baseID] {
			allLatestAreBase := true
			for _, c := range cats {
				if latestFindingEvForCat[c].EventID != baseID || latestFindingIdxForCat[c] < lastProjectStateChangeIdx {
					allLatestAreBase = false
					break
				}
			}
			if !allLatestAreBase {
				predPairs := make([]string, 0, len(cats)*2+2)
				for _, c := range cats {
					predPairs = append(predPairs, c, latestFindingEvForCat[c].EventID)
				}
				predPairs = append(predPairs, "_stateIdx", strconv.Itoa(lastProjectStateChangeIdx))
				eventID = deterministicEventID("finding", in.Event, in.ProjectID, encodeCanonicalCategoriesForID(cats), findingCopy.RefURL, ts, "after:"+encodeCanonicalCategoriesForID(predPairs))
				for suffix := 2; seenEventIDs[eventID]; suffix++ {
					eventID = deterministicEventID("finding", in.Event, in.ProjectID, encodeCanonicalCategoriesForID(cats), findingCopy.RefURL, ts, fmt.Sprintf("after-%d:%s", suffix, encodeCanonicalCategoriesForID(predPairs)))
				}
			}
		}
		ev := LedgerEvent{
			SchemaVersion: 2,
			Event:         in.Event,
			EventID:       eventID,
			RecordedAt:    ts,
			ProjectID:     in.ProjectID,
			Source:        "live",
			Finding:       &findingCopy,
		}
		plan, perr := planLedgerAppend(existing, corrupt, endsWithNL, loaded, []LedgerEvent{ev})
		if perr != nil {
			return perr
		}
		tmpState, serr := stageAtomicJSONLocked(root, stateV2Name, ComputeLedgerState(loaded, plan.merged, corrupt, "", nil))
		if serr != nil {
			return serr
		}
		_, eff, aerr := appendLedgerEventsLocked(root, loaded, []LedgerEvent{ev})
		if aerr != nil {
			_ = root.Remove(tmpState)
			return aerr
		}
		storedEvent = eff[0]
		all, afterCorrupt, _, rerr2 := readLedgerEventsFromRoot(root, loaded)
		if rerr2 != nil {
			_ = root.Remove(tmpState)
			return rerr2
		}
		state = ComputeLedgerState(loaded, all, afterCorrupt, in.ProjectID, nil)
		return commitAtomicJSONLocked(root, ledgerDir, tmpState, stateV2Name)
	})
	if err != nil {
		return nil, nil, err
	}
	return &storedEvent, &state, nil
}

func ComputeLedgerState(loaded *LoadedFactory, events []LedgerEvent, corruptLines int, projectIDFilter string, newTasksInCycle *int) LedgerStateV2 {
	cfg := SelfImprovementCfg{
		WindowSize:         20,
		SameCauseMin:       3,
		UnresolvedTasksMin: 10,
		CommonCauseMin:     2,
		Mode:               "propose-pr",
	}
	if loaded != nil && loaded.Manifest.XOpengent != nil {
		cfg = loaded.Manifest.XOpengent.SelfImprovement
	}
	if cfg.Mode == "" {
		cfg.Mode = "propose-pr"
	}
	wSize := cfg.WindowSize
	if wSize <= 0 {
		wSize = 20
	}

	projectIDFilter = strings.TrimSpace(projectIDFilter)
	filtered := make([]LedgerEvent, 0, len(events))
	projectSet := map[string]bool{}
	scoredEventsByProject := map[string]int{}
	ledgerScoredEvents := 0
	for _, ev := range events {
		evProj := strings.TrimSpace(ev.ProjectID)
		if ev.Event == "task_scored" && evProj != "" {
			scoredEventsByProject[evProj]++
		}
		if projectIDFilter != "" && evProj != projectIDFilter {
			continue
		}
		if ev.Event == "task_scored" {
			ledgerScoredEvents++
		}
		ev.ProjectID = evProj
		filtered = append(filtered, ev)
		if evProj != "" {
			projectSet[evProj] = true
		}
	}
	multiProject := len(projectSet) > 1
	projectID := projectIDFilter
	if projectID == "" && len(projectSet) == 1 {
		for p := range projectSet {
			projectID = p
		}
	}

	type taskEntry struct {
		key                 string
		projectID           string
		rootThreadID        string
		runID               string
		appendOrder         int
		recordedAt          string
		finishedAt          string
		hasFinishedAt       bool
		isLive              bool
		confirmedCompletion bool
		effectiveTime       time.Time
		scores              map[string]LedgerScore
	}
	type failEntry struct {
		time        time.Time
		confirmed   bool
		autoEnabled bool
	}

	type causeKey struct {
		projectID string
		category  string
	}
	type refRecord struct {
		refKey     string
		refType    string
		refURL     string
		status     string // pr_open | merged | closed | reopened
		everMerged bool
		mergedAt   time.Time
		covered    map[string]bool
	}
	type causeTracker struct {
		projectID        string
		category         string
		status           string
		activeRefKey     string
		activeRefType    string
		activeRefURL     string
		activeFailed     map[string]failEntry // LIVE failed tasks at current point in replay!
		refs             map[string]*refRecord
		refOrder         []string
		verifiedAt       time.Time
		verifiedMergedAt time.Time
		verifiedTaskKeys map[string]bool
		hasVerifiedAt    bool
		lastTransitionAt string
	}

	tasksByKey := map[string]*taskEntry{}
	taskOrder := []string{}
	scoredThreads := map[string]string{}
	legacyCutoffs := map[string]string{}
	legacyCutoffTimes := map[string]time.Time{}
	evidencePending := map[string]bool{}
	pendingFinTime := map[string]time.Time{}
	pendingFinStr := map[string]string{}
	evidenceDismissed := map[string]string{}
	causes := map[causeKey]*causeTracker{}

	type requiredScorerSnap struct {
		slug   string
		digest string
	}
	requiredSnapsForReplay := []requiredScorerSnap{}
	if loaded != nil {
		for _, slug := range loaded.RequiredActiveScorerSlugs() {
			requiredSnapsForReplay = append(requiredSnapsForReplay, requiredScorerSnap{
				slug:   slug,
				digest: loaded.Scorers[slug].RubricDigest,
			})
		}
	}
	taskEntryFullyScored := func(te *taskEntry) bool {
		if te == nil || len(requiredSnapsForReplay) == 0 {
			return false
		}
		for _, req := range requiredSnapsForReplay {
			sc, ok := te.scores[req.slug]
			if !ok || sc.RubricDigest != req.digest {
				return false
			}
		}
		return true
	}

	ensureCause := func(proj, cat string) *causeTracker {
		ck := causeKey{projectID: proj, category: cat}
		c, ok := causes[ck]
		if !ok {
			c = &causeTracker{
				projectID:    proj,
				category:     cat,
				status:       "observed",
				activeFailed: map[string]failEntry{},
				refs:         map[string]*refRecord{},
			}
			causes[ck] = c
		}
		return c
	}

	ensureRef := func(ct *causeTracker, refKey, refType, refURL string) *refRecord {
		rr, ok := ct.refs[refKey]
		if !ok {
			rr = &refRecord{
				refKey:  refKey,
				refType: refType,
				refURL:  refURL,
				covered: map[string]bool{},
			}
			ct.refs[refKey] = rr
			ct.refOrder = append(ct.refOrder, refKey)
		}
		return rr
	}

	syncTaskFailureSet := func(te *taskEntry, prevFailedCats map[string]bool) {
		newFailedCats := map[string]bool{}
		newFailedAuto := map[string]bool{}
		for _, slug := range sortedKeys(te.scores) {
			sc := te.scores[slug]
			if !sc.Passed && sc.Applicable {
				cat := sc.Category
				if cat == "" || cat == "pass" {
					cat = slug + ":" + sc.Label
				}
				newFailedCats[cat] = true
				if loaded == nil {
					newFailedAuto[cat] = true
				} else if def, exists := loaded.Scorers[slug]; exists && ScorerAutoEnabled(def) {
					newFailedAuto[cat] = true
				}
			}
		}
		// Remove categories where this task no longer fails.
		for oldCat := range prevFailedCats {
			if !newFailedCats[oldCat] {
				if ct, ok := causes[causeKey{projectID: te.projectID, category: oldCat}]; ok {
					delete(ct.activeFailed, te.key)
				}
			}
		}
		// Unified effective-time policy: failure timestamp ALWAYS tracks te.effectiveTime
		// (matching write guard, windows, postMergeTasks, and coverage uniformly!).
		// Fail-safe: any live auto-enabled failure after merge can reopen monitoring/verified (while positive
		// verification eligibility strictly requires te.confirmedCompletion = isLive && hasFinishedAt).
		for newCat := range newFailedCats {
			ct := ensureCause(te.projectID, newCat)
			ct.activeFailed[te.key] = failEntry{time: te.effectiveTime, confirmed: te.isLive, autoEnabled: newFailedAuto[newCat]}
		}
	}

	// P2-1 & R24 P2-02: Permanently invalidate any verified cause whenever a task_scored, supersede,
	// OR late evidence_pending timestamp confirmation establishes a post-merge recurrence or reduces
	// the originally verified snapshot below wSize!
	invalidateVerifiedCauses := func(projID string) {
		for _, ct := range causes {
			if ct.projectID != projID || ct.status != "verified" || !ct.hasVerifiedAt {
				continue
			}
			curCovered := map[string]bool{}
			for _, rk := range ct.refOrder {
				refRec := ct.refs[rk]
				if refRec.status == "pr_open" || refRec.status == "merged" {
					for tk := range refRec.covered {
						if refRec.status == "merged" {
							if fe, ok := ct.activeFailed[tk]; ok && fe.time.After(refRec.mergedAt) {
								continue
							}
						}
						curCovered[tk] = true
					}
				}
			}
			recurred := false
			for tk, fe := range ct.activeFailed {
				if !curCovered[tk] && fe.confirmed && fe.autoEnabled && fe.time.After(ct.verifiedMergedAt) {
					recurred = true
					break
				}
			}
			if recurred {
				ct.status = "monitoring"
				ct.hasVerifiedAt = false
				ct.verifiedTaskKeys = nil
				continue
			}
			stillValid := 0
			for tk := range ct.verifiedTaskKeys {
				if vte, ok := tasksByKey[tk]; ok && vte.confirmedCompletion && vte.effectiveTime.After(ct.verifiedMergedAt) && !vte.effectiveTime.After(ct.verifiedAt) {
					stillValid++
				}
			}
			if stillValid < wSize {
				ct.status = "monitoring"
				ct.hasVerifiedAt = false
				ct.verifiedTaskKeys = nil
			}
		}
	}

	// R25 P2-03: Single canonical active merged-ref selector ordered strictly by authentic `mergedAt`
	// (with deterministic canonical refURL/refKey tie-breaker independent of append/backfill order!).
	selectLatestMergedRef := func(c *causeTracker) (*refRecord, bool) {
		var best *refRecord
		for _, rk := range c.refOrder {
			rr := c.refs[rk]
			if rr.status != "merged" {
				continue
			}
			if best == nil || rr.mergedAt.After(best.mergedAt) {
				best = rr
				continue
			}
			if rr.mergedAt.Equal(best.mergedAt) {
				aID := rr.refURL
				if aID == "" {
					aID = rr.refKey
				}
				bID := best.refURL
				if bID == "" {
					bID = best.refKey
				}
				if aID > bID {
					best = rr
				}
			}
		}
		return best, best != nil
	}

	// Single chronological replay: maintains live per-task scores AND freezes ref coverage strictly at event time!
	lastImprovementRef := ""
	for idx, ev := range filtered {
		evTime, _ := parseTimestamp(ev.RecordedAt)
		switch ev.Event {
		case "evidence_pending":
			if ev.Task == nil {
				continue
			}
			tKey := taskKeyFor(ev.ProjectID, ev.Task.RootThreadID, ev.Task.RunID)
			if _, dismissed := evidenceDismissed[tKey]; dismissed {
				// Dismissal is terminal for a task attempt; ignore stale out-of-order pending supplements.
				continue
			}
			if ev.Task.FinishedAt != "" {
				if ft, perr := parseTimestamp(ev.Task.FinishedAt); perr == nil {
					pendingFinTime[tKey] = ft
					pendingFinStr[tKey] = ev.Task.FinishedAt
					// R23 P2-02 & R24 P2-01/P2-02: Synchronize late-confirmed evidence_pending timestamps onto
					// any existing task_scored lacking finishedAt INDEPENDENTLY of active-rubric completeness
					// (so rubric rollbacks stay consistent) AND permanently invalidate any verified cause if a
					// post-merge recurrence is established!
					if te, scored := tasksByKey[tKey]; scored && !te.hasFinishedAt {
						te.finishedAt = ev.Task.FinishedAt
						te.hasFinishedAt = true
						te.effectiveTime = ft
						if te.isLive {
							te.confirmedCompletion = true
						}
						syncTaskFailureSet(te, nil)
						invalidateVerifiedCauses(ev.ProjectID)
					}
				}
			}
			if te, scored := tasksByKey[tKey]; scored && taskEntryFullyScored(te) {
				// Apply active-rubric completeness strictly when deriving pending membership.
				continue
			}
			evidencePending[tKey] = true

		case "evidence_dismissed":
			if ev.Task == nil {
				continue
			}
			tKey := taskKeyFor(ev.ProjectID, ev.Task.RootThreadID, ev.Task.RunID)
			delete(evidencePending, tKey)
			if _, exists := evidenceDismissed[tKey]; !exists {
				evidenceDismissed[tKey] = ev.DismissReason
			}
			// P2-02b: Terminally dismissed attempts MUST be excluded from effective tasks, failures, metrics,
			// windows, and verification windows (even if partially scored prior to dismissal).
			if _, existed := tasksByKey[tKey]; existed {
				delete(tasksByKey, tKey)
				for _, ct := range causes {
					if ct.projectID != ev.ProjectID {
						continue
					}
					delete(ct.activeFailed, tKey)
					for _, rr := range ct.refs {
						delete(rr.covered, tKey)
					}
					if ct.status == "verified" && ct.hasVerifiedAt && ct.verifiedTaskKeys[tKey] {
						delete(ct.verifiedTaskKeys, tKey)
						stillValid := 0
						for vk := range ct.verifiedTaskKeys {
							if vte, ok := tasksByKey[vk]; ok && vte.confirmedCompletion && vte.effectiveTime.After(ct.verifiedMergedAt) && !vte.effectiveTime.After(ct.verifiedAt) {
								stillValid++
							}
						}
						if stillValid < wSize {
							ct.status = "monitoring"
							ct.hasVerifiedAt = false
							ct.verifiedTaskKeys = nil
						}
					}
				}
			}

		case "task_scored":
			if ev.Task == nil {
				continue
			}
			canonThread := canonicalThreadID(ev.Task.RootThreadID)
			tKey := taskKeyFor(ev.ProjectID, canonThread, ev.Task.RunID)
			if _, dismissed := evidenceDismissed[tKey]; dismissed {
				// P2-02: Dismissal is terminal for a task attempt absent an explicit reversal.
				continue
			}

			te, exists := tasksByKey[tKey]
			prevFailedCats := map[string]bool{}
			isLive := ev.Source != "v1_migration"
			if !exists {
				effTime := evTime
				finStr := ev.Task.FinishedAt
				hasFin := false
				if finStr != "" {
					if ft, err := parseTimestamp(finStr); err == nil {
						effTime = ft
						hasFin = true
					}
				} else if pft, hasPendingFin := pendingFinTime[tKey]; hasPendingFin {
					// P2-07: Inherit confirmed completion timestamp from prior evidence_pending when task_scored omits it.
					effTime = pft
					finStr = pendingFinStr[tKey]
					hasFin = true
				}
				te = &taskEntry{
					key:                 tKey,
					projectID:           ev.ProjectID,
					rootThreadID:        canonThread,
					runID:               ev.Task.RunID,
					appendOrder:         idx,
					recordedAt:          ev.RecordedAt,
					finishedAt:          finStr,
					hasFinishedAt:       hasFin,
					isLive:              isLive,
					confirmedCompletion: isLive && hasFin,
					effectiveTime:       effTime,
					scores:              map[string]LedgerScore{},
				}
				tasksByKey[tKey] = te
				taskOrder = append(taskOrder, tKey)
			} else {
				for _, slug := range sortedKeys(te.scores) {
					sc := te.scores[slug]
					if !sc.Passed && sc.Applicable {
						cat := sc.Category
						if cat == "" || cat == "pass" {
							cat = slug + ":" + sc.Label
						}
						prevFailedCats[cat] = true
					}
				}
				te.recordedAt = ev.RecordedAt
				// P2-RevisedTaskWindow & P2-07: Only update effectiveTime if finishedAt is explicitly provided,
				// inherited from prior confirmed evidence_pending, OR task never had a finishedAt before!
				if ev.Task.FinishedAt != "" {
					if ft, err := parseTimestamp(ev.Task.FinishedAt); err == nil {
						te.finishedAt = ev.Task.FinishedAt
						te.hasFinishedAt = true
						te.effectiveTime = ft
					}
				} else if !te.hasFinishedAt {
					if pft, hasPendingFin := pendingFinTime[tKey]; hasPendingFin {
						te.finishedAt = pendingFinStr[tKey]
						te.hasFinishedAt = true
						te.effectiveTime = pft
					} else {
						te.effectiveTime = evTime
					}
				}
				if isLive {
					te.isLive = true
					if te.hasFinishedAt {
						te.confirmedCompletion = true
					}
				}
			}

			if ev.Source == "v1_migration" {
				ck := legacyCutoffKey(ev.ProjectID, canonThread)
				cutoffTime := evTime
				cutoffStr := ev.RecordedAt
				if te.hasFinishedAt && te.effectiveTime.After(cutoffTime) {
					cutoffTime = te.effectiveTime
					cutoffStr = te.finishedAt
				}
				if prevT, ok := legacyCutoffTimes[ck]; !ok || cutoffTime.After(prevT) {
					legacyCutoffTimes[ck] = cutoffTime
					legacyCutoffs[ck] = cutoffStr
				}
			}
			for _, slug := range sortedKeys(ev.Scores) {
				te.scores[slug] = ev.Scores[slug]
			}
			// P2-05: Preserve evidence_pending until ALL active scorer dimensions are complete
			// (partial scores must never strip dismissal eligibility from pending attempts).
			if loaded == nil || len(requiredSnapsForReplay) == 0 || taskEntryFullyScored(te) {
				delete(evidencePending, tKey)
			}
			syncTaskFailureSet(te, prevFailedCats)
			invalidateVerifiedCauses(ev.ProjectID)

		case "finding_observed", "proposal_created", "pr_opened", "pr_merged", "pr_closed", "verification_completed", "finding_reopened":
			if ev.Finding == nil {
				continue
			}
			cats, cerr := normalizeFindingCategories(ev.Finding)
			if cerr != nil {
				continue
			}
			canonRefURL := canonicalRefURL(ev.Finding.RefURL)
			findMatchingRefKeyForCause := func(ct *causeTracker, targetURL string) (string, *refRecord, refMatchKind) {
				if ct == nil || targetURL == "" {
					return "", nil, refNoMatch
				}
				if rr, ok := ct.refs[targetURL]; ok {
					return targetURL, rr, refUniqueMatch
				}
				var matchedKey string
				var matchedRec *refRecord
				matchCount := 0
				for _, rk := range ct.refOrder {
					rr := ct.refs[rk]
					if rr.refURL != "" && sameCanonicalRef(rr.refURL, targetURL) {
						matchedKey = rk
						matchedRec = rr
						matchCount++
					}
				}
				switch matchCount {
				case 0:
					return "", nil, refNoMatch
				case 1:
					return matchedKey, matchedRec, refUniqueMatch
				default:
					return "", nil, refAmbiguous
				}
			}

			// R26 P2-03, R27 P2-03/P2-07 & R28 P2-03/P2-07: Atomically preflight ALL categories in `cats` for ref applicability,
			// coverage, merge-time eligibility, open-PR conflicts, reopen eligibility, and verification preconditions
			// BEFORE creating/mutating any cause OR updating lastImprovementRef!
			type verPreflightEntry struct {
				matchedKey   string
				matchedRef   *refRecord
				mergedAt     time.Time
				observedKeys map[string]bool
			}
			var verPreflight map[string]verPreflightEntry
			isV1Source := ev.Source == "v1_migration"
			causeHasOpenRef := func(c *causeTracker) bool {
				if c == nil {
					return false
				}
				for _, rk := range c.refOrder {
					if c.refs[rk].status == "pr_open" {
						return true
					}
				}
				return false
			}
			causeHasOpenOrMergedRef := func(c *causeTracker) bool {
				if c == nil {
					return false
				}
				for _, rk := range c.refOrder {
					st := c.refs[rk].status
					if st == "pr_open" || st == "merged" {
						return true
					}
				}
				return false
			}
			preflightOK := true
			switch ev.Event {
			case "pr_opened":
				if canonRefURL == "" {
					preflightOK = false
				}
				for _, cat := range cats {
					if !preflightOK {
						break
					}
					ctCheck := causes[causeKey{projectID: ev.ProjectID, category: cat}]
					if ctCheck != nil {
						_, existingRef, kind := findMatchingRefKeyForCause(ctCheck, canonRefURL)
						if kind == refAmbiguous || (kind == refUniqueMatch && (existingRef.everMerged || existingRef.status == "pr_open")) {
							preflightOK = false
							break
						}
						if !isV1Source && causeHasOpenRef(ctCheck) {
							preflightOK = false
							break
						}
					}
					if len(ev.Finding.TaskKeys) > 0 {
						matched := 0
						if ctCheck != nil {
							for _, tk := range ev.Finding.TaskKeys {
								if _, ok := ctCheck.activeFailed[tk]; ok {
									matched++
								}
							}
						}
						if matched == 0 {
							preflightOK = false
						}
					}
				}
			case "pr_merged":
				mergedAtCheck := evTime
				if strings.TrimSpace(ev.Finding.MergedAt) != "" {
					if mt, merr := parseTimestamp(ev.Finding.MergedAt); merr == nil {
						mergedAtCheck = mt
					}
				}
				if len(ev.Finding.TaskKeys) > 0 {
					for _, tk := range ev.Finding.TaskKeys {
						if te, ok := tasksByKey[tk]; ok && te.effectiveTime.After(mergedAtCheck) {
							preflightOK = false
							break
						}
					}
				}
				for _, cat := range cats {
					if !preflightOK {
						break
					}
					ctCheck := causes[causeKey{projectID: ev.ProjectID, category: cat}]
					if canonRefURL != "" && ctCheck != nil {
						_, existingRef, kind := findMatchingRefKeyForCause(ctCheck, canonRefURL)
						if kind == refAmbiguous || (kind == refUniqueMatch && existingRef.everMerged) {
							preflightOK = false
							break
						}
						if !isV1Source && causeHasOpenRef(ctCheck) && (kind != refUniqueMatch || existingRef.status != "pr_open") {
							preflightOK = false
							break
						}
					}
					if len(ev.Finding.TaskKeys) > 0 {
						matched := 0
						if ctCheck != nil {
							for _, tk := range ev.Finding.TaskKeys {
								if fe, ok := ctCheck.activeFailed[tk]; ok && !fe.time.After(mergedAtCheck) {
									matched++
								}
							}
						}
						if matched == 0 {
							preflightOK = false
							break
						}
					}
				}
			case "pr_closed":
				for _, cat := range cats {
					ctCheck := causes[causeKey{projectID: ev.ProjectID, category: cat}]
					_, rr, kind := findMatchingRefKeyForCause(ctCheck, canonRefURL)
					if kind != refUniqueMatch || rr.status != "pr_open" {
						preflightOK = false
						break
					}
				}
			case "finding_reopened":
				for _, cat := range cats {
					ctCheck := causes[causeKey{projectID: ev.ProjectID, category: cat}]
					if !causeHasOpenOrMergedRef(ctCheck) {
						preflightOK = false
						break
					}
					if canonRefURL != "" {
						_, rr, kind := findMatchingRefKeyForCause(ctCheck, canonRefURL)
						if kind != refUniqueMatch || (rr.status != "pr_open" && rr.status != "merged") {
							preflightOK = false
							break
						}
					}
				}
			case "verification_completed":
				verPreflight = make(map[string]verPreflightEntry, len(cats))
				for _, cat := range cats {
					ctCheck := causes[causeKey{projectID: ev.ProjectID, category: cat}]
					if ctCheck == nil || ctCheck.status != "monitoring" {
						preflightOK = false
						break
					}
					latestMergedRef, hasCurMerged := selectLatestMergedRef(ctCheck)
					if !hasCurMerged {
						preflightOK = false
						break
					}
					var matchedKey string
					var matchedRef *refRecord
					if canonRefURL != "" {
						if latestMergedRef.refURL == "" {
							preflightOK = false
							break
						}
						var kind refMatchKind
						matchedKey, matchedRef, kind = findMatchingRefKeyForCause(ctCheck, canonRefURL)
						if kind != refUniqueMatch || matchedRef != latestMergedRef {
							preflightOK = false
							break
						}
					}
					curCovered := map[string]bool{}
					for _, rk := range ctCheck.refOrder {
						refRec := ctCheck.refs[rk]
						if refRec.status == "pr_open" || refRec.status == "merged" {
							for tk := range refRec.covered {
								if refRec.status == "merged" {
									if fe, ok := ctCheck.activeFailed[tk]; ok && fe.time.After(refRec.mergedAt) {
										continue
									}
								}
								curCovered[tk] = true
							}
						}
					}
					curLatestMerged := latestMergedRef.mergedAt
					hasCurRecurrence := false
					for tk, fe := range ctCheck.activeFailed {
						if !curCovered[tk] && fe.confirmed && fe.autoEnabled && fe.time.After(curLatestMerged) {
							hasCurRecurrence = true
							break
						}
					}
					if hasCurRecurrence {
						preflightOK = false
						break
					}
					observedKeys := map[string]bool{}
					for _, te := range tasksByKey {
						if te.confirmedCompletion && te.projectID == ctCheck.projectID && te.effectiveTime.After(curLatestMerged) && !te.effectiveTime.After(evTime) {
							observedKeys[te.key] = true
						}
					}
					if len(observedKeys) < wSize {
						preflightOK = false
						break
					}
					verPreflight[cat] = verPreflightEntry{
						matchedKey:   matchedKey,
						matchedRef:   matchedRef,
						mergedAt:     curLatestMerged,
						observedKeys: observedKeys,
					}
				}
			}
			if !preflightOK {
				continue
			}
			if canonRefURL != "" && (ev.Event == "pr_opened" || ev.Event == "pr_merged") {
				lastImprovementRef = canonRefURL
			}
			for _, cat := range cats {
				ct := ensureCause(ev.ProjectID, cat)
				reconcileOpenRef := func(fallbackStatus string) {
					nextOpen := ""
					for _, rk := range ct.refOrder {
						if ct.refs[rk].status == "pr_open" {
							nextOpen = rk
						}
					}
					if nextOpen != "" {
						ct.status = "pr_open"
						ct.activeRefKey = nextOpen
						ct.activeRefType = ct.refs[nextOpen].refType
						ct.activeRefURL = ct.refs[nextOpen].refURL
					} else {
						switch fallbackStatus {
						case "monitoring":
							ct.status = "monitoring"
							if lm, ok := selectLatestMergedRef(ct); ok {
								ct.activeRefKey = lm.refKey
								ct.activeRefType = lm.refType
								ct.activeRefURL = lm.refURL
							}
						case "after_close":
							// R26 P2-04: Closing an unmerged PR when another remediation is already merged
							// returns cleanly to monitoring that merged ref (order-independent with merge-after-close!).
							if lm, ok := selectLatestMergedRef(ct); ok {
								ct.status = "monitoring"
								ct.activeRefKey = lm.refKey
								ct.activeRefType = lm.refType
								ct.activeRefURL = lm.refURL
							} else {
								ct.status = "reopened"
								ct.activeRefKey = ""
								ct.activeRefType = ""
								ct.activeRefURL = ""
							}
						case "reopened":
							ct.status = "reopened"
							ct.activeRefKey = ""
							ct.activeRefType = ""
							ct.activeRefURL = ""
						default:
							ct.status = fallbackStatus
						}
					}
				}
				findMatchingRefKey := func(targetURL string) (string, *refRecord, refMatchKind) {
					return findMatchingRefKeyForCause(ct, targetURL)
				}
				switch ev.Event {
				case "finding_observed":
					if ct.status == "" {
						ct.status = "observed"
					}
					// R25 P2-07: Preserve informational issue refs (e.g. migrated V1 issues) without creating coverage or merged state.
					if ct.status == "observed" && ev.Finding.RefType == "issue" && canonRefURL != "" && ct.activeRefURL == "" {
						ct.activeRefType = "issue"
						ct.activeRefURL = canonRefURL
					}
					ct.lastTransitionAt = ev.RecordedAt

				case "proposal_created":
					hasRecurrence := false
					if ct.status == "monitoring" || ct.status == "verified" {
						curCovered := map[string]bool{}
						var latestMerged time.Time
						hasMerged := false
						for _, rk := range ct.refOrder {
							refRec := ct.refs[rk]
							if refRec.status == "pr_open" || refRec.status == "merged" {
								for tk := range refRec.covered {
									if refRec.status == "merged" {
										if fe, ok := ct.activeFailed[tk]; ok && fe.time.After(refRec.mergedAt) {
											continue
										}
									}
									curCovered[tk] = true
								}
							}
							if refRec.status == "merged" && (!hasMerged || refRec.mergedAt.After(latestMerged)) {
								latestMerged = refRec.mergedAt
								hasMerged = true
							}
						}
						if hasMerged {
							for tk, fe := range ct.activeFailed {
								if !curCovered[tk] && fe.confirmed && fe.autoEnabled && fe.time.After(latestMerged) {
									hasRecurrence = true
									break
								}
							}
						}
					}
					if ct.status == "observed" || ct.status == "reopened" || hasRecurrence {
						ct.status = "proposed"
						ct.hasVerifiedAt = false
						ct.verifiedTaskKeys = nil
						ct.lastTransitionAt = ev.RecordedAt
					}

				case "pr_opened":
					var matchedTaskKeys []string
					if len(ev.Finding.TaskKeys) > 0 {
						for _, tk := range ev.Finding.TaskKeys {
							if _, failedNow := ct.activeFailed[tk]; failedNow {
								matchedTaskKeys = append(matchedTaskKeys, tk)
							}
						}
					}
					rr := ensureRef(ct, canonRefURL, ev.Finding.RefType, canonRefURL)
					rr.status = "pr_open"
					if len(matchedTaskKeys) > 0 {
						for _, tk := range matchedTaskKeys {
							rr.covered[tk] = true
						}
					} else {
						// Freeze STRICTLY to tasks currently failing at THIS exact point in replay!
						for tk := range ct.activeFailed {
							rr.covered[tk] = true
						}
					}
					ct.status = "pr_open"
					ct.hasVerifiedAt = false
					ct.verifiedTaskKeys = nil
					ct.activeRefKey = rr.refKey
					ct.activeRefType = rr.refType
					ct.activeRefURL = rr.refURL
					ct.lastTransitionAt = ev.RecordedAt

				case "pr_merged":
					refKey := canonRefURL
					if refKey == "" {
						refKey = "legacy:" + ev.EventID
					} else if matchedKey, _, kind := findMatchingRefKey(canonRefURL); kind == refUniqueMatch {
						refKey = matchedKey
					}
					prevVerified := ct.status == "verified" && ct.hasVerifiedAt
					prevLatestRef, _ := selectLatestMergedRef(ct)
					rr := ensureRef(ct, refKey, ev.Finding.RefType, canonRefURL)
					wasOpen := rr.status == "pr_open"
					rr.status = "merged"
					rr.everMerged = true
					mergedAt := evTime
					if strings.TrimSpace(ev.Finding.MergedAt) != "" {
						if mt, merr := parseTimestamp(ev.Finding.MergedAt); merr == nil {
							mergedAt = mt
						}
					}
					rr.mergedAt = mergedAt
					if len(ev.Finding.TaskKeys) > 0 {
						rr.covered = map[string]bool{}
						for _, tk := range ev.Finding.TaskKeys {
							if fe, failedNow := ct.activeFailed[tk]; failedNow && !fe.time.After(mergedAt) {
								rr.covered[tk] = true
							}
						}
					} else if !wasOpen {
						for tk, fe := range ct.activeFailed {
							if !fe.time.After(mergedAt) {
								rr.covered[tk] = true
							}
						}
					}
					ct.lastTransitionAt = ev.RecordedAt
					// R26 P2-04: Preserve an existing verified snapshot when backfilling an OLDER historical merge
					// that leaves the active latest-merged ref, verifiedMergedAt, and observation window unchanged!
					newLatestRef, _ := selectLatestMergedRef(ct)
					hasOpenPR := false
					for _, rk := range ct.refOrder {
						if ct.refs[rk].status == "pr_open" {
							hasOpenPR = true
							break
						}
					}
					if prevVerified && !hasOpenPR && newLatestRef == prevLatestRef && newLatestRef != nil && newLatestRef.mergedAt.Equal(ct.verifiedMergedAt) {
						ct.activeRefKey = newLatestRef.refKey
						ct.activeRefType = newLatestRef.refType
						ct.activeRefURL = newLatestRef.refURL
						invalidateVerifiedCauses(ev.ProjectID)
					} else {
						ct.activeRefKey = rr.refKey
						ct.activeRefType = rr.refType
						ct.activeRefURL = rr.refURL
						ct.hasVerifiedAt = false
						ct.verifiedTaskKeys = nil
						// P1-C: If another PR for the same cause is still open, keep status=pr_open & activeRef pointing to it!
						reconcileOpenRef("monitoring")
					}

				case "pr_closed":
					_, rr, _ := findMatchingRefKey(canonRefURL)
					rr.status = "closed"
					rr.covered = map[string]bool{}
					ct.lastTransitionAt = ev.RecordedAt
					reconcileOpenRef("after_close")

				case "verification_completed":
					vp := verPreflight[cat]
					if vp.matchedRef != nil && len(canonRefURL) > len(vp.matchedRef.refURL) {
						// P1-03: Refine short commit SHA to verified full commit SHA so conflicting sibling full SHAs cannot reopen!
						vp.matchedRef.refURL = canonRefURL
						if ct.activeRefKey == vp.matchedKey {
							ct.activeRefURL = canonRefURL
						}
					}
					ct.status = "verified"
					ct.verifiedAt = evTime
					ct.verifiedMergedAt = vp.mergedAt
					ct.verifiedTaskKeys = vp.observedKeys
					ct.hasVerifiedAt = true
					ct.lastTransitionAt = ev.RecordedAt

				case "finding_reopened":
					var rr *refRecord
					if canonRefURL != "" {
						var matchedKey string
						var kind refMatchKind
						matchedKey, rr, kind = findMatchingRefKey(canonRefURL)
						if kind != refUniqueMatch {
							continue
						}
						if len(canonRefURL) > len(rr.refURL) {
							rr.refURL = canonRefURL
							if ct.activeRefKey == matchedKey {
								ct.activeRefURL = canonRefURL
							}
						}
					} else if ct.activeRefKey != "" {
						var ok bool
						rr, ok = ct.refs[ct.activeRefKey]
						if !ok {
							continue
						}
					}
					if rr != nil {
						rr.status = "reopened"
						rr.covered = map[string]bool{}
					}
					ct.hasVerifiedAt = false
					ct.verifiedTaskKeys = nil
					ct.lastTransitionAt = ev.RecordedAt
					// P1-C: If another PR for the same cause is still open, keep status=pr_open & activeRef pointing to it!
					reconcileOpenRef("reopened")
				}
			}
		}
	}

	// Build ScoredSnapshots strictly from CURRENT EFFECTIVE (non-dismissed) scores.
	scoredSnapshots := make(map[string][]string, len(tasksByKey))
	for _, tKey := range taskOrder {
		te, ok := tasksByKey[tKey]
		if !ok {
			continue
		}
		snaps := make([]string, 0, len(te.scores))
		for _, slug := range sortedKeys(te.scores) {
			snaps = append(snaps, slug+":"+te.scores[slug].RubricDigest)
		}
		slices.Sort(snaps)
		scoredSnapshots[tKey] = snaps
	}

	// Chronological ordering by effectiveTime (finishedAt preserved across partial revisions) with append tie-breaker.
	ordered := make([]*taskEntry, 0, len(tasksByKey))
	for _, k := range taskOrder {
		te, ok := tasksByKey[k]
		if !ok {
			continue
		}
		ordered = append(ordered, te)
	}
	slices.SortStableFunc(ordered, func(a, b *taskEntry) int {
		if a.effectiveTime.Before(b.effectiveTime) {
			return -1
		}
		if a.effectiveTime.After(b.effectiveTime) {
			return 1
		}
		return a.appendOrder - b.appendOrder
	})
	// P2-02b-1 & R25 P3-01: Derive scoredThreads strictly from surviving effective (non-dismissed) tasks;
	// scope keys by projectId when aggregating across multiple projects to avoid cross-project threadId collisions!
	for _, te := range ordered {
		stKey := te.rootThreadID
		if multiProject {
			stKey = te.projectID + "|" + te.rootThreadID
		}
		scoredThreads[stKey] = te.runID
	}

	aggregateMetrics := func(slice []*taskEntry) map[string]ScorerMetrics {
		type acc struct {
			total, rawPass, appTotal, appPass int
			rawSum, appSum                    float64
		}
		m := map[string]*acc{}
		for _, te := range slice {
			for slug, sc := range te.scores {
				a, ok := m[slug]
				if !ok {
					a = &acc{}
					m[slug] = a
				}
				a.total++
				a.rawSum += sc.Score
				if sc.Passed {
					a.rawPass++
				}
				if sc.Applicable {
					a.appTotal++
					a.appSum += sc.Score
					if sc.Passed {
						a.appPass++
					}
				}
			}
		}
		out := make(map[string]ScorerMetrics, len(m))
		for slug, a := range m {
			sm := ScorerMetrics{
				Total:            a.total,
				RawPassed:        a.rawPass,
				ApplicableTotal:  a.appTotal,
				ApplicablePassed: a.appPass,
				HasApplicable:    a.appTotal > 0,
			}
			if a.total > 0 {
				sm.RawPassRate = round4(float64(a.rawPass) / float64(a.total))
				sm.MeanScore = round4(a.rawSum / float64(a.total))
			}
			if a.appTotal > 0 {
				sm.ApplicablePassRate = round4(float64(a.appPass) / float64(a.appTotal))
				sm.ApplicableMean = round4(a.appSum / float64(a.appTotal))
			}
			out[slug] = sm
		}
		return out
	}

	var latestSlice, prevSlice []*taskEntry
	if len(ordered) >= wSize {
		latestSlice = ordered[len(ordered)-wSize:]
		rem := ordered[:len(ordered)-wSize]
		if len(rem) >= wSize {
			prevSlice = rem[len(rem)-wSize:]
		} else {
			prevSlice = rem
		}
	} else {
		latestSlice = ordered
	}

	type sortedCause struct {
		displayKey string
		ct         *causeTracker
	}
	var causeList []sortedCause
	for _, ct := range causes {
		if len(ct.activeFailed) == 0 && len(ct.refs) == 0 && ct.lastTransitionAt == "" {
			continue
		}
		dk := ct.category
		if multiProject {
			// R23 P2-05: Use '|' (forbidden in projectId) instead of ':' so project A + category "B:defect"
			// NEVER collides with project "A:B" + category "defect"!
			dk = ct.projectID + "|" + ct.category
		}
		causeList = append(causeList, sortedCause{displayKey: dk, ct: ct})
	}
	slices.SortFunc(causeList, func(a, b sortedCause) int {
		if c := strings.Compare(a.displayKey, b.displayKey); c != 0 {
			return c
		}
		if c := strings.Compare(a.ct.projectID, b.ct.projectID); c != 0 {
			return c
		}
		return strings.Compare(a.ct.category, b.ct.category)
	})

	findings := make(map[string]FindingState, len(causeList))
	unresolvedUniqueByProject := map[string]map[string]bool{}
	var eligibleSameCause []string
	eligibleCommonCauseByProject := map[string][]string{}
	var coveredActive []string
	var pendingObs []struct {
		key   string
		count int
	}

	for _, item := range causeList {
		ct := item.ct
		coveredUnion := map[string]bool{}
		var openRefs []string
		var mergedRefs []string
		var everMergedRefs []string
		latestMergedRef, hasMergedRef := selectLatestMergedRef(ct)
		var latestMergedAt time.Time
		if hasMergedRef {
			latestMergedAt = latestMergedRef.mergedAt
		}

		for _, rk := range ct.refOrder {
			rr := ct.refs[rk]
			if rr.status == "pr_open" || rr.status == "merged" {
				for tk := range rr.covered {
					if rr.status == "merged" {
						if fe, ok := ct.activeFailed[tk]; ok && fe.time.After(rr.mergedAt) {
							// A merged ref can NEVER cover a task whose final effective completion time is after mergedAt!
							continue
						}
					}
					coveredUnion[tk] = true
				}
			}
			if rr.status == "pr_open" && rr.refURL != "" {
				openRefs = append(openRefs, rr.refURL)
			}
			if rr.everMerged && rr.refURL != "" {
				everMergedRefs = append(everMergedRefs, rr.refURL)
			}
			if rr.status == "merged" && rr.refURL != "" {
				mergedRefs = append(mergedRefs, rr.refURL)
			}
		}
		slices.Sort(openRefs)
		slices.Sort(mergedRefs)
		slices.Sort(everMergedRefs)

		var unresolvedForCause []string
		hasPostMergeRecurrence := false
		for tk, fe := range ct.activeFailed {
			if !coveredUnion[tk] && fe.autoEnabled {
				unresolvedForCause = append(unresolvedForCause, tk)
				if hasMergedRef && fe.confirmed && fe.time.After(latestMergedAt) {
					hasPostMergeRecurrence = true
				}
			}
		}
		slices.Sort(unresolvedForCause)

		postMergeTasks := 0
		if hasMergedRef {
			for _, te := range ordered {
				if te.confirmedCompletion && te.projectID == ct.projectID && te.effectiveTime.After(latestMergedAt) {
					postMergeTasks++
				}
			}
		}
		verifiedSnapshotValid := 0
		if ct.hasVerifiedAt {
			for tk := range ct.verifiedTaskKeys {
				if vte, ok := tasksByKey[tk]; ok && vte.confirmedCompletion && vte.effectiveTime.After(ct.verifiedMergedAt) && !vte.effectiveTime.After(ct.verifiedAt) {
					verifiedSnapshotValid++
				}
			}
		}

		// Derive final status from all refs: any remaining open PR keeps status=pr_open & suppresses duplicate proposals;
		// otherwise activeRefURL for monitoring/verified always aligns with selectLatestMergedRef(ct) (R25 P2-03)!
		if len(openRefs) > 0 {
			ct.status = "pr_open"
			if ct.activeRefURL == "" || !slices.Contains(openRefs, ct.activeRefURL) {
				ct.activeRefURL = openRefs[len(openRefs)-1]
				ct.activeRefType = "pr"
			}
		} else if (ct.status == "monitoring" || ct.status == "verified") && hasPostMergeRecurrence {
			ct.status = "reopened"
		} else if ct.status == "verified" && (!hasMergedRef || !ct.hasVerifiedAt || verifiedSnapshotValid < wSize) {
			// Final guard: only originally verified snapshot tasks count toward keeping an old verification valid.
			ct.status = "monitoring"
		}
		if len(openRefs) == 0 && hasMergedRef && (ct.status == "monitoring" || ct.status == "verified") {
			ct.activeRefKey = latestMergedRef.refKey
			ct.activeRefType = latestMergedRef.refType
			ct.activeRefURL = latestMergedRef.refURL
		}

		latestMergedStr := ""
		if hasMergedRef {
			latestMergedStr = latestMergedAt.UTC().Format(time.RFC3339Nano)
		}
		fs := FindingState{
			ProjectID:        ct.projectID,
			Category:         ct.category,
			Status:           ct.status,
			UniqueTaskKeys:   sortedKeys(ct.activeFailed),
			UnresolvedCount:  len(unresolvedForCause),
			PostMergeTasks:   postMergeTasks,
			LatestMergedAt:   latestMergedStr,
			ActiveRefType:    ct.activeRefType,
			ActiveRefURL:     ct.activeRefURL,
			OpenRefs:         openRefs,
			MergedRefs:       mergedRefs,
			EverMergedRefs:   everMergedRefs,
			LastTransitionAt: ct.lastTransitionAt,
		}
		findings[item.displayKey] = fs

		if ct.status == "pr_open" && len(unresolvedForCause) == 0 {
			coveredActive = append(coveredActive, item.displayKey)
			continue
		}
		if ct.status == "pr_open" {
			coveredActive = append(coveredActive, item.displayKey)
		}
		if len(unresolvedForCause) == 0 {
			continue
		}
		if unresolvedUniqueByProject[ct.projectID] == nil {
			unresolvedUniqueByProject[ct.projectID] = map[string]bool{}
		}
		for _, tk := range unresolvedForCause {
			unresolvedUniqueByProject[ct.projectID][tk] = true
		}
		if ct.status == "pr_open" {
			continue
		}
		if len(unresolvedForCause) >= cfg.SameCauseMin {
			eligibleSameCause = append(eligibleSameCause, item.displayKey)
		} else {
			if len(unresolvedForCause) >= cfg.CommonCauseMin {
				eligibleCommonCauseByProject[ct.projectID] = append(eligibleCommonCauseByProject[ct.projectID], item.displayKey)
			}
			pendingObs = append(pendingObs, struct {
				key   string
				count int
			}{key: item.displayKey, count: len(unresolvedForCause)})
		}
	}

	totalUnresolvedUnique := 0
	var volumeEligible []string
	for _, proj := range sortedKeys(unresolvedUniqueByProject) {
		cnt := len(unresolvedUniqueByProject[proj])
		totalUnresolvedUnique += cnt
		if cnt >= cfg.UnresolvedTasksMin && len(eligibleCommonCauseByProject[proj]) > 0 {
			volumeEligible = append(volumeEligible, eligibleCommonCauseByProject[proj]...)
		}
	}
	slices.Sort(volumeEligible)

	gate := SelfImprovementGateDecision{
		Mode:                  cfg.Mode,
		SameCauseMin:          cfg.SameCauseMin,
		UnresolvedTasksMin:    cfg.UnresolvedTasksMin,
		CommonCauseMin:        cfg.CommonCauseMin,
		UnresolvedUniqueTasks: totalUnresolvedUnique,
		CoveredByActivePR:     coveredActive,
	}

	switch {
	case len(eligibleSameCause) > 0:
		gate.ThresholdMet = true
		gate.TriggerReason = fmt.Sprintf("same_cause_threshold_met (>= %d unique unresolved tasks)", cfg.SameCauseMin)
		gate.EligibleCategories = eligibleSameCause
	case len(volumeEligible) > 0:
		gate.ThresholdMet = true
		gate.TriggerReason = fmt.Sprintf("unresolved_volume_with_common_cause (>= %d unique tasks in project and >= %d shared cause)", cfg.UnresolvedTasksMin, cfg.CommonCauseMin)
		gate.EligibleCategories = volumeEligible
	default:
		gate.ThresholdMet = false
		gate.TriggerReason = "below_threshold"
	}

	eligibleSet := map[string]bool{}
	for _, c := range gate.EligibleCategories {
		eligibleSet[c] = true
	}
	for _, po := range pendingObs {
		if !eligibleSet[po.key] {
			gate.ObservationPool = append(gate.ObservationPool, fmt.Sprintf("%s (%d)", po.key, po.count))
		}
	}

	switch {
	case corruptLines > 0:
		gate.ProposalAllowed = false
		gate.BlockedReason = fmt.Sprintf("ledger has %d corrupt line(s); repair before authorizing proposals", corruptLines)
	case !gate.ThresholdMet:
		gate.ProposalAllowed = false
	case projectID == "":
		gate.ProposalAllowed = false
		gate.BlockedReason = "project scope is ambiguous (pass --project-id to authorize proposals)"
	case cfg.Mode != "propose-pr":
		gate.ProposalAllowed = false
		gate.BlockedReason = fmt.Sprintf("self-improvement mode is %q (reporting only)", cfg.Mode)
	case newTasksInCycle == nil:
		gate.ProposalAllowed = false
		gate.BlockedReason = "new tasks count for current cycle not provided (pass --new-tasks <N> with N > 0 to evaluate proposal authorization)"
	case *newTasksInCycle <= 0:
		gate.ProposalAllowed = false
		gate.BlockedReason = "no new tasks scored in this cycle"
	default:
		gate.ProposalAllowed = true
	}
	gate.Triggered = gate.ProposalAllowed

	var dismissedOut map[string]string
	if len(evidenceDismissed) > 0 {
		dismissedOut = evidenceDismissed
	}
	taskFinishedAt := map[string]string{}
	for tk, fin := range pendingFinStr {
		if _, dismissed := evidenceDismissed[tk]; !dismissed && fin != "" {
			taskFinishedAt[tk] = fin
		}
	}
	for tk, te := range tasksByKey {
		if te.hasFinishedAt && te.finishedAt != "" {
			taskFinishedAt[tk] = te.finishedAt
		}
	}
	var taskFinOut map[string]string
	if len(taskFinishedAt) > 0 {
		taskFinOut = taskFinishedAt
	}

	return LedgerStateV2{
		SchemaVersion:         2,
		RebuiltAt:             time.Now().UTC().Format(time.RFC3339),
		ProjectID:             projectID,
		TotalEvents:           len(filtered),
		LedgerEventsTotal:     len(events),
		LedgerScoredEvents:    ledgerScoredEvents,
		ScoredEventsByProject: scoredEventsByProject,
		CorruptLines:          corruptLines,
		TotalTasksScored:      len(ordered),
		EvidencePending:       sortedKeys(evidencePending),
		DismissedTasks:        dismissedOut,
		TaskFinishedAt:        taskFinOut,
		LegacyCutoffs:         legacyCutoffs,
		ScoredSnapshots:       scoredSnapshots,
		ScoredThreads:         scoredThreads,
		Metrics:               aggregateMetrics(ordered),
		Windows: WindowComparison{
			WindowSize:          wSize,
			TotalTasks:          len(ordered),
			InsufficientSamples: len(ordered) < 2*wSize,
			Latest:              aggregateMetrics(latestSlice),
			Previous:            aggregateMetrics(prevSlice),
		},
		Findings:           findings,
		Gate:               gate,
		LastImprovementRef: lastImprovementRef,
	}
}

// CountEffectiveNewTasksSince reconstructs the exact effective set of brand-new non-dismissed tasks
// committed in events[baselineEvents:] (for durable proposal gate accounting immune to lost stdout on
// either score-record or evidence_dismissed!).
func CountEffectiveNewTasksSince(events []LedgerEvent, projectIDFilter string, baselineEvents int) (int, []string, error) {
	if baselineEvents < 0 {
		return 0, nil, fmt.Errorf("baseline event count must be >= 0 (got %d)", baselineEvents)
	}
	if baselineEvents > len(events) {
		return 0, nil, fmt.Errorf("baseline event count (%d) exceeds total ledger events (%d)", baselineEvents, len(events))
	}
	projectIDFilter = strings.TrimSpace(projectIDFilter)
	preCycleScored := map[string]bool{}
	dismissed := map[string]bool{}
	for _, ev := range events[:baselineEvents] {
		if ev.Task == nil {
			continue
		}
		evProj := strings.TrimSpace(ev.ProjectID)
		if projectIDFilter != "" && evProj != projectIDFilter {
			continue
		}
		tKey := taskKeyFor(evProj, canonicalThreadID(ev.Task.RootThreadID), ev.Task.RunID)
		switch ev.Event {
		case "task_scored":
			preCycleScored[tKey] = true
		case "evidence_dismissed":
			dismissed[tKey] = true
		}
	}
	cycleNew := map[string]bool{}
	for _, ev := range events[baselineEvents:] {
		if ev.Task == nil {
			continue
		}
		evProj := strings.TrimSpace(ev.ProjectID)
		if projectIDFilter != "" && evProj != projectIDFilter {
			continue
		}
		tKey := taskKeyFor(evProj, canonicalThreadID(ev.Task.RootThreadID), ev.Task.RunID)
		switch ev.Event {
		case "evidence_dismissed":
			dismissed[tKey] = true
			delete(cycleNew, tKey)
		case "task_scored":
			if ev.Source == "v1_migration" || strings.EqualFold(strings.TrimSpace(ev.Task.RunID), "legacy") {
				// R22 P2-06: Historical V1 migration records are never brand-new live tasks for the current cycle!
				continue
			}
			if dismissed[tKey] {
				continue
			}
			// R23 P2-01: Any non-migration, non-dismissed task scored for the first time in this cycle
			// (not present in preCycleScored) counts consistently regardless of combined vs split --supersede!
			if !preCycleScored[tKey] {
				cycleNew[tKey] = true
			}
		}
	}
	keys := sortedKeys(cycleNew)
	return len(keys), keys, nil
}

type T3ThreadSummary struct {
	ThreadID           string `json:"threadId"`
	ID                 string `json:"id"`
	ProjectID          string `json:"projectId"`
	Title              string `json:"title"`
	Status             string `json:"status"`
	LatestRunID        string `json:"latestRunId"`
	LastRunID          string `json:"lastRunId"`
	LastRunCompletedAt string `json:"lastRunCompletedAt"`
	CompletedAt        string `json:"completedAt"`
	LastCompletedAt    string `json:"lastCompletedAt"`
	UpdatedAt          string `json:"updatedAt"`
	CreatedAt          string `json:"createdAt"`
	Link               string `json:"link"`
	ScheduledTaskID    string `json:"scheduledTaskId"`
	FirstMessageID     string `json:"firstMessageId,omitempty"`
}

func computeTaskEffectiveTimes(events []LedgerEvent, projectID string) map[string]time.Time {
	projectID = strings.TrimSpace(projectID)
	type track struct {
		hasFin bool
		eff    time.Time
	}
	tracks := map[string]*track{}
	pendingFin := map[string]time.Time{}
	for _, ev := range events {
		if ev.Task == nil {
			continue
		}
		evProj := strings.TrimSpace(ev.ProjectID)
		if projectID != "" && evProj != projectID {
			continue
		}
		canonThread := canonicalThreadID(ev.Task.RootThreadID)
		tKey := taskKeyFor(evProj, canonThread, ev.Task.RunID)
		if ev.Event == "evidence_pending" {
			if ev.Task.FinishedAt != "" {
				if ft, err := parseTimestamp(ev.Task.FinishedAt); err == nil {
					pendingFin[tKey] = ft
					if tr, exists := tracks[tKey]; exists && !tr.hasFin {
						tr.hasFin = true
						tr.eff = ft
					}
				}
			}
			continue
		}
		if ev.Event != "task_scored" {
			continue
		}
		evTime, _ := parseTimestamp(ev.RecordedAt)
		tr, exists := tracks[tKey]
		if !exists {
			eff := evTime
			hasFin := false
			if ev.Task.FinishedAt != "" {
				if ft, err := parseTimestamp(ev.Task.FinishedAt); err == nil {
					eff = ft
					hasFin = true
				}
			} else if pft, ok := pendingFin[tKey]; ok {
				eff = pft
				hasFin = true
			}
			tracks[tKey] = &track{hasFin: hasFin, eff: eff}
		} else {
			if ev.Task.FinishedAt != "" {
				if ft, err := parseTimestamp(ev.Task.FinishedAt); err == nil {
					tr.hasFin = true
					tr.eff = ft
				}
			} else if !tr.hasFin {
				if pft, ok := pendingFin[tKey]; ok {
					tr.hasFin = true
					tr.eff = pft
				} else {
					tr.eff = evTime
				}
			}
		}
	}
	out := make(map[string]time.Time, len(tracks))
	for k, tr := range tracks {
		out[k] = tr.eff
	}
	return out
}

func taskFullyScoredInState(loaded *LoadedFactory, state LedgerStateV2, tKey string) bool {
	if loaded == nil {
		return false
	}
	activeSlugs := loaded.RequiredActiveScorerSlugs()
	if len(activeSlugs) == 0 {
		return false
	}
	snaps := state.ScoredSnapshots[tKey]
	if len(snaps) == 0 {
		return false
	}
	for _, slug := range activeSlugs {
		req := slug + ":" + loaded.Scorers[slug].RubricDigest
		if !slices.Contains(snaps, req) {
			return false
		}
	}
	return true
}

func countConfirmedTasksInWindow(events []LedgerEvent, projectID string, afterTime, byTime time.Time) int {
	projectID = strings.TrimSpace(projectID)
	type track struct {
		hasFin    bool
		isLive    bool
		confirmed bool
		eff       time.Time
	}
	tracks := map[string]*track{}
	pendingFin := map[string]time.Time{}
	dismissed := map[string]bool{}
	for _, ev := range events {
		if ev.Task == nil {
			continue
		}
		evProj := strings.TrimSpace(ev.ProjectID)
		if projectID != "" && evProj != projectID {
			continue
		}
		canonThread := canonicalThreadID(ev.Task.RootThreadID)
		tKey := taskKeyFor(evProj, canonThread, ev.Task.RunID)
		if ev.Event == "evidence_dismissed" {
			dismissed[tKey] = true
			delete(tracks, tKey)
			continue
		}
		if ev.Event == "evidence_pending" {
			if !dismissed[tKey] && ev.Task.FinishedAt != "" {
				if ft, err := parseTimestamp(ev.Task.FinishedAt); err == nil {
					pendingFin[tKey] = ft
					if tr, exists := tracks[tKey]; exists && !tr.hasFin {
						tr.hasFin = true
						tr.eff = ft
						if tr.isLive {
							tr.confirmed = true
						}
					}
				}
			}
			continue
		}
		if ev.Event != "task_scored" || dismissed[tKey] {
			continue
		}
		evTime, _ := parseTimestamp(ev.RecordedAt)
		isLive := ev.Source != "v1_migration"
		tr, exists := tracks[tKey]
		if !exists {
			eff := evTime
			hasFin := false
			if ev.Task.FinishedAt != "" {
				if ft, err := parseTimestamp(ev.Task.FinishedAt); err == nil {
					eff = ft
					hasFin = true
				}
			} else if pft, ok := pendingFin[tKey]; ok {
				eff = pft
				hasFin = true
			}
			tracks[tKey] = &track{hasFin: hasFin, isLive: isLive, confirmed: isLive && hasFin, eff: eff}
		} else {
			if isLive {
				tr.isLive = true
			}
			if ev.Task.FinishedAt != "" {
				if ft, err := parseTimestamp(ev.Task.FinishedAt); err == nil {
					tr.hasFin = true
					tr.eff = ft
				}
			} else if !tr.hasFin {
				if pft, ok := pendingFin[tKey]; ok {
					tr.hasFin = true
					tr.eff = pft
				} else {
					tr.eff = evTime
				}
			}
			if tr.isLive && tr.hasFin {
				tr.confirmed = true
			}
		}
	}
	count := 0
	for _, tr := range tracks {
		if tr.confirmed && tr.eff.After(afterTime) && !tr.eff.After(byTime) {
			count++
		}
	}
	return count
}

func matchesScheduledTaskMessageID(msgID, taskID string) bool {
	if taskID == "" {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(msgID), "scheduled-task-message:"+taskID+":")
}

type AttemptedRunRef struct {
	ProjectID    string `json:"projectId,omitempty"`
	RootThreadID string `json:"rootThreadId"`
	RunID        string `json:"runId"`
}

const maxAttemptedRunsPerCycle = 200

type T3ThreadListInput struct {
	ProjectID            string             `json:"projectId,omitempty"`
	CurrentThreadID      string             `json:"currentThreadId,omitempty"`
	AlreadyScoredInCycle int                `json:"alreadyScoredInCycle,omitempty"`
	PendingOffset        int                `json:"pendingOffset,omitempty"`
	ExcludeThreadIDs     []string           `json:"excludeThreadIds,omitempty"`
	AttemptedRuns        []AttemptedRunRef  `json:"attemptedRuns,omitempty"`
	CheckedRuns          []AttemptedRunRef  `json:"checkedRuns,omitempty"`
	ScheduledTasks       []T3ScheduledTask  `json:"scheduledTasks,omitempty"`
	Threads              *[]T3ThreadSummary `json:"threads"`
}

type CandidateDecision struct {
	ProjectID                string `json:"projectId,omitempty"`
	RootThreadID             string `json:"rootThreadId"`
	RawThreadID              string `json:"rawThreadId"`
	RunID                    string `json:"runId"`
	Status                   string `json:"status"`
	FinishedAt               string `json:"finishedAt,omitempty"`
	NeedsRunIDCheck          bool   `json:"needsRunIdCheck,omitempty"`
	NeedsRunTimestampCheck   bool   `json:"needsRunTimestampCheck,omitempty"`
	NeedsScheduleOriginCheck bool   `json:"needsScheduleOriginCheck,omitempty"`
	Title                    string `json:"title,omitempty"`
	Link                     string `json:"link,omitempty"`
	Reason                   string `json:"reason,omitempty"`
}

type PendingDismissalHint struct {
	ProjectID     string `json:"projectId,omitempty"`
	RootThreadID  string `json:"rootThreadId"`
	RunID         string `json:"runId"`
	FinishedAt    string `json:"finishedAt,omitempty"`
	DismissReason string `json:"dismissReason"`
}

type CandidateSelectionResult struct {
	ProjectID            string                 `json:"projectId,omitempty"`
	BatchSize            int                    `json:"batchSize"`
	LedgerEventsTotal    int                    `json:"ledgerEventsTotal"`
	LedgerScoredEvents   int                    `json:"ledgerScoredEvents"`
	TotalInput           int                    `json:"totalInput"`
	SelectedCount        int                    `json:"selectedCount"`
	DeferredCount        int                    `json:"deferredCount"`
	SkippedCount         int                    `json:"skippedCount"`
	PendingTotal         int                    `json:"pendingTotal,omitempty"`
	NextPendingOffset    int                    `json:"nextPendingOffset"`
	PendingCycleComplete bool                   `json:"pendingCycleComplete,omitempty"`
	AttemptedRunsDropped int                    `json:"attemptedRunsDropped,omitempty"`
	Selected             []CandidateDecision    `json:"selected"`
	Skipped              []CandidateDecision    `json:"skipped,omitempty"`
	PendingDismissals    []PendingDismissalHint `json:"pendingDismissals,omitempty"`
	ConfirmedV1Cutoffs   []PendingDismissalHint `json:"confirmedV1Cutoffs,omitempty"`
	RequiredScorers      []string               `json:"requiredScorers"`
}

func SelectCandidates(loaded *LoadedFactory, state LedgerStateV2, list T3ThreadListInput, projectIDFilter, excludeThreadID string) (CandidateSelectionResult, error) {
	if list.Threads == nil {
		return CandidateSelectionResult{}, errors.New("invalid threads JSON: missing required 'threads' array")
	}
	if list.AlreadyScoredInCycle < 0 {
		return CandidateSelectionResult{}, errors.New("invalid alreadyScoredInCycle: must be >= 0")
	}
	if list.PendingOffset < 0 {
		return CandidateSelectionResult{}, errors.New("invalid pendingOffset: must be >= 0")
	}
	filterProj := strings.TrimSpace(projectIDFilter)
	envelopeProj := strings.TrimSpace(list.ProjectID)
	for _, p := range []string{filterProj, envelopeProj} {
		if err := checkNoSecrets(p); err != nil {
			return CandidateSelectionResult{}, errors.New("candidate metadata rejected: matched secret pattern")
		}
		if err := validateIdentityComponent("projectId", p, false); err != nil {
			return CandidateSelectionResult{}, err
		}
	}
	// P2-07: Reject conflicting non-empty CLI filter and envelope projectId BEFORE processing rows or exclusions.
	if filterProj != "" && envelopeProj != "" && filterProj != envelopeProj {
		return CandidateSelectionResult{}, fmt.Errorf("conflicting projectId filter (%s) and threads envelope projectId (%s)", safeDiagValue(filterProj), safeDiagValue(envelopeProj))
	}
	effectiveFilter := filterProj
	if effectiveFilter == "" {
		effectiveFilter = envelopeProj
	}
	// R21 P2-09: ALWAYS preserve envelope currentThreadId AND union it with any CLI excludeThreadId!
	currentThreadRaw := strings.TrimSpace(list.CurrentThreadID)
	excludeThreadRaw := strings.TrimSpace(excludeThreadID)
	for field, rawVal := range map[string]string{"currentThreadId": currentThreadRaw, "excludeThreadId": excludeThreadRaw} {
		if err := checkNoSecrets(rawVal); err != nil {
			return CandidateSelectionResult{}, errors.New("candidate metadata rejected: matched secret pattern")
		}
		if rawVal != "" {
			if err := validateThreadIDCanonical(field, rawVal); err != nil {
				return CandidateSelectionResult{}, err
			}
		}
	}
	threads := *list.Threads

	batchSize := 20
	if loaded != nil && loaded.Manifest.XOpengent != nil && loaded.Manifest.XOpengent.SelfImprovement.BatchSize > 0 {
		batchSize = loaded.Manifest.XOpengent.SelfImprovement.BatchSize
	}
	allowedStatuses := allowedLiveTaskStatuses(loaded)

	var selfMarkers []string
	var selfTaskID string
	if loaded != nil {
		if auto, ok := loaded.Automations["self-improvement"]; ok && auto.XOpengent != nil {
			selfMarkers = auto.XOpengent.SelfExcludeMarkers
			selfTaskID = strings.TrimSpace(auto.XOpengent.ScheduledTaskID)
		}
	}

	requiredSnaps := []string{}
	requiredScorers := []string{}
	if loaded != nil {
		for _, slug := range loaded.RequiredActiveScorerSlugs() {
			requiredScorers = append(requiredScorers, slug)
			requiredSnaps = append(requiredSnaps, slug+":"+loaded.Scorers[slug].RubricDigest)
		}
	}

	type scopedThreadExclusion struct {
		canonID string
		project string
		reason  string
	}
	var currentExclusions []scopedThreadExclusion
	for _, rawCur := range []string{currentThreadRaw, excludeThreadRaw} {
		if rawCur == "" {
			continue
		}
		currentExclusions = append(currentExclusions, scopedThreadExclusion{
			canonID: canonicalThreadID(rawCur),
			project: embeddedThreadProject(rawCur),
			reason:  "current_thread",
		})
	}
	var genericExclusions []scopedThreadExclusion
	for _, rawEx := range list.ExcludeThreadIDs {
		trimmed := strings.TrimSpace(rawEx)
		if trimmed == "" {
			continue
		}
		if err := checkNoSecrets(trimmed); err != nil {
			return CandidateSelectionResult{}, errors.New("candidate metadata rejected: matched secret pattern")
		}
		if err := validateThreadIDCanonical("excludeThreadIds", trimmed); err != nil {
			return CandidateSelectionResult{}, err
		}
		genericExclusions = append(genericExclusions, scopedThreadExclusion{
			canonID: canonicalThreadID(trimmed),
			project: embeddedThreadProject(trimmed),
			reason:  "excluded_thread",
		})
	}
	type scopedAttemptExclusion struct {
		project string
		canonID string
		runID   string
	}
	type parsedAttemptEntry struct {
		key string
		val scopedAttemptExclusion
	}
	parseRunRefList := func(fieldName string, refs []AttemptedRunRef) ([]scopedAttemptExclusion, map[string]bool, map[string]bool, error) {
		parsed := make([]parsedAttemptEntry, 0, len(refs))
		lastIdx := map[string]int{}
		for _, att := range refs {
			attProj := strings.TrimSpace(att.ProjectID)
			attRawThread := strings.TrimSpace(att.RootThreadID)
			attRun := strings.TrimSpace(att.RunID)
			for _, field := range []string{attProj, attRawThread, attRun} {
				if err := checkNoSecrets(field); err != nil {
					return nil, nil, nil, errors.New("candidate metadata rejected: matched secret pattern")
				}
			}
			if attRawThread == "" || attRun == "" {
				return nil, nil, nil, fmt.Errorf("%s entry requires non-empty rootThreadId and runId", fieldName)
			}
			if err := validateIdentityComponent(fieldName+".projectId", attProj, false); err != nil {
				return nil, nil, nil, err
			}
			if err := validateThreadIDCanonical(fieldName+".rootThreadId", attRawThread); err != nil {
				return nil, nil, nil, err
			}
			if err := validateIdentityComponent(fieldName+".runId", attRun, true); err != nil {
				return nil, nil, nil, err
			}
			attEmbProj := embeddedThreadProject(attRawThread)
			if attProj != "" && attEmbProj != "" && attProj != attEmbProj {
				return nil, nil, nil, fmt.Errorf("%s entry has conflicting projectId and qualified rootThreadId prefix", fieldName)
			}
			if attProj == "" {
				attProj = attEmbProj
			}
			if attProj == "" {
				attProj = effectiveFilter
			}
			canonAtt := canonicalThreadID(attRawThread)
			dedupKey := attProj + "|" + canonAtt + "|" + attRun
			lastIdx[dedupKey] = len(parsed)
			parsed = append(parsed, parsedAttemptEntry{
				key: dedupKey,
				val: scopedAttemptExclusion{
					project: attProj,
					canonID: canonAtt,
					runID:   attRun,
				},
			})
		}
		deduped := make([]scopedAttemptExclusion, 0, len(lastIdx))
		scopedSet := make(map[string]bool, len(lastIdx))
		unscopedSet := map[string]bool{}
		for i, item := range parsed {
			if lastIdx[item.key] == i {
				deduped = append(deduped, item.val)
				if item.val.project != "" {
					scopedSet[item.val.project+"|"+item.val.canonID+"|"+item.val.runID] = true
				} else {
					unscopedSet[item.val.canonID+"|"+item.val.runID] = true
				}
			}
		}
		return deduped, scopedSet, unscopedSet, nil
	}
	allDedupedAttempts, attemptedScopedSet, attemptedUnscopedSet, attErr := parseRunRefList("attemptedRuns", list.AttemptedRuns)
	if attErr != nil {
		return CandidateSelectionResult{}, attErr
	}
	allDedupedChecked, checkedScopedSet, checkedUnscopedSet, chkErr := parseRunRefList("checkedRuns", list.CheckedRuns)
	if chkErr != nil {
		return CandidateSelectionResult{}, chkErr
	}
	matchRunSet := func(deduped []scopedAttemptExclusion, scopedSet, unscopedSet map[string]bool, proj, canonID, runID string) bool {
		if unscopedSet[canonID+"|"+runID] {
			return true
		}
		if proj != "" {
			return scopedSet[proj+"|"+canonID+"|"+runID]
		}
		for _, att := range deduped {
			if att.canonID == canonID && att.runID == runID {
				return true
			}
		}
		return false
	}
	isAttemptedInCycle := func(proj, canonID, runID string) bool {
		return matchRunSet(allDedupedAttempts, attemptedScopedSet, attemptedUnscopedSet, proj, canonID, runID)
	}
	isCheckedInCycle := func(proj, canonID, runID string) bool {
		return matchRunSet(allDedupedChecked, checkedScopedSet, checkedUnscopedSet, proj, canonID, runID)
	}
	isCountedInCycleBudget := func(proj, canonID, runID string) bool {
		return isAttemptedInCycle(proj, canonID, runID) || isCheckedInCycle(proj, canonID, runID)
	}
	// R24 P2-03 & R27 P2-01: Track deduplicated (attemptedRuns ∪ checkedRuns) scoped to the active project
	// INDEPENDENTLY of changing pool membership so every completed enrichment check (including post-cutoff
	// enriched candidates in checkedRuns!) strictly counts against maxAttemptedRunsPerCycle=200 without
	// suppressing selection of confirmed candidates!
	cycleBudgetKeys := map[string]bool{}
	for _, listGroup := range [][]scopedAttemptExclusion{allDedupedAttempts, allDedupedChecked} {
		for _, att := range listGroup {
			if effectiveFilter == "" || att.project == "" || att.project == effectiveFilter {
				cycleBudgetKeys[att.project+"|"+att.canonID+"|"+att.runID] = true
			}
		}
	}
	scopedCycleChecks := len(cycleBudgetKeys)
	// R21 P2-12 & R23 P2-03: Retain ALL unique attempted runs in O(1) lookup sets so large (>200) deferred
	// fresh split-predecessor pools NEVER loop or starve later writable runs, while enforcing the strict
	// per-cycle pending traversal cap (maxAttemptedRunsPerCycle=200) on pendingPool!
	attemptedDropped := 0

	var boundSelfExclusions []scopedThreadExclusion
	boundSelfTaskProjects := map[string]bool{}
	boundSelfProjectsByCanon := map[string]map[string]bool{}
	selfTaskScheduleProjects := map[string]bool{}
	seenScheduleIDs := map[string]bool{}
	for _, st := range list.ScheduledTasks {
		for _, field := range []string{st.ScheduledTaskID, st.ProjectID, st.BoundThreadID} {
			if err := checkNoSecrets(field); err != nil {
				return CandidateSelectionResult{}, errors.New("candidate metadata rejected: matched secret pattern")
			}
		}
		if err := validateIdentityComponent("scheduledTasks.projectId", st.ProjectID, false); err != nil {
			return CandidateSelectionResult{}, err
		}
		bound := strings.TrimSpace(st.BoundThreadID)
		if bound != "" {
			if err := validateThreadIDCanonical("scheduledTasks.boundThreadId", bound); err != nil {
				return CandidateSelectionResult{}, err
			}
		}
		// R24 P1-07: Validate duplicate scheduledTaskId and contradictory boundThreadId ownership BEFORE
		// deriving selfTaskScheduleProjects or boundSelfExclusions (100% aligned with schedule-plan)!
		schedID := strings.TrimSpace(st.ScheduledTaskID)
		if schedID != "" {
			if seenScheduleIDs[schedID] {
				return CandidateSelectionResult{}, fmt.Errorf("scheduledTasks contains duplicate scheduledTaskId %q", safeDiagValue(schedID))
			}
			seenScheduleIDs[schedID] = true
		}
		schedProj := strings.TrimSpace(st.ProjectID)
		boundEmbProj := embeddedThreadProject(bound)
		if schedProj != "" && boundEmbProj != "" && schedProj != boundEmbProj {
			return CandidateSelectionResult{}, errors.New("scheduledTasks entry has conflicting projectId and qualified boundThreadId prefix")
		}
		if selfTaskID == "" || schedID != selfTaskID {
			continue
		}
		if schedProj != "" {
			selfTaskScheduleProjects[schedProj] = true
		}
		if bound == "" {
			continue
		}
		boundProj := schedProj
		if boundProj == "" {
			boundProj = boundEmbProj
		}
		boundCanon := canonicalThreadID(bound)
		if boundProj != "" {
			boundSelfTaskProjects[boundProj] = true
			selfTaskScheduleProjects[boundProj] = true
			if boundSelfProjectsByCanon[boundCanon] == nil {
				boundSelfProjectsByCanon[boundCanon] = map[string]bool{}
			}
			boundSelfProjectsByCanon[boundCanon][boundProj] = true
		}
		boundSelfExclusions = append(boundSelfExclusions, scopedThreadExclusion{
			canonID: boundCanon,
			project: boundProj,
			reason:  "self_improvement_bound_thread",
		})
	}
	remainingLimit := batchSize
	if list.AlreadyScoredInCycle > 0 {
		remainingLimit = max(batchSize-list.AlreadyScoredInCycle, 0)
	}
	// R26 P2-07: Report project-scoped ledgerScoredEvents when project filter is active so concurrent projects
	// sharing one ledger never consume each other's per-cycle batchSize budgets!
	scopedScoredEvents := state.LedgerScoredEvents
	if effectiveFilter != "" && state.ScoredEventsByProject != nil {
		scopedScoredEvents = state.ScoredEventsByProject[effectiveFilter]
	}
	res := CandidateSelectionResult{
		ProjectID:            effectiveFilter,
		BatchSize:            batchSize,
		LedgerEventsTotal:    state.LedgerEventsTotal,
		LedgerScoredEvents:   scopedScoredEvents,
		TotalInput:           len(threads),
		AttemptedRunsDropped: attemptedDropped,
		RequiredScorers:      requiredScorers,
	}
	type pendingTaskEntry struct {
		tKey    string
		project string
		canonID string
		runID   string
	}
	pendingSet := map[string]bool{}
	reconcilableSet := map[string]bool{}
	pendingRunsByThread := map[string][]pendingTaskEntry{}
	pendingProjectsByCanon := map[string]map[string]bool{}
	stateProjectsByCanon := map[string]map[string]bool{}
	addStateProj := func(canonID, proj string) {
		if canonID == "" || proj == "" {
			return
		}
		if stateProjectsByCanon[canonID] == nil {
			stateProjectsByCanon[canonID] = map[string]bool{}
		}
		stateProjectsByCanon[canonID][proj] = true
	}
	addReconcilable := func(pk string) {
		if reconcilableSet[pk] {
			return
		}
		parts := strings.Split(pk, "|")
		if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
			return
		}
		pProj, pCanon, pRun := parts[0], parts[1], parts[2]
		// R21 P2-05: Frozen V1 migration records ("legacy") retain project ownership tracking
		// but can NEVER be dismissed via evidence_dismissed!
		addStateProj(pCanon, pProj)
		if strings.EqualFold(pRun, "legacy") {
			return
		}
		reconcilableSet[pk] = true
		tkThread := pProj + "|" + pCanon
		pendingRunsByThread[tkThread] = append(pendingRunsByThread[tkThread], pendingTaskEntry{
			tKey:    pk,
			project: pProj,
			canonID: pCanon,
			runID:   pRun,
		})
		if pendingProjectsByCanon[pCanon] == nil {
			pendingProjectsByCanon[pCanon] = map[string]bool{}
		}
		pendingProjectsByCanon[pCanon][pProj] = true
	}
	for _, pk := range state.EvidencePending {
		pendingSet[pk] = true
		addReconcilable(pk)
	}
	// P2-05 & R21 P2-05: Also make surviving incomplete live (non-legacy, non-dismissed) attempts eligible
	// for confirmed self-exclusion / V1 cutoff reconciliation, while retaining ownership info for all tasks!
	for _, pk := range sortedKeys(state.ScoredSnapshots) {
		parts := strings.Split(pk, "|")
		if len(parts) == 3 && parts[0] != "" && parts[1] != "" && parts[2] != "" {
			addStateProj(parts[1], parts[0])
		}
		if _, dismissed := state.DismissedTasks[pk]; dismissed {
			continue
		}
		if len(parts) == 3 && strings.EqualFold(parts[2], "legacy") {
			continue
		}
		snaps := state.ScoredSnapshots[pk]
		fullyScored := len(requiredSnaps) > 0
		for _, req := range requiredSnaps {
			if !slices.Contains(snaps, req) {
				fullyScored = false
				break
			}
		}
		if !fullyScored {
			addReconcilable(pk)
		}
	}
	for pk := range state.DismissedTasks {
		parts := strings.Split(pk, "|")
		if len(parts) == 3 && parts[0] != "" && parts[1] != "" {
			addStateProj(parts[1], parts[0])
		}
	}
	for ck := range state.LegacyCutoffs {
		parts := strings.Split(ck, "|")
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
			addStateProj(parts[1], parts[0])
		}
	}
	recordedPendingDismiss := map[string]bool{}
	recordPendingDismissal := func(tKey, proj, canonID, runID, fin, reason string) {
		if !reconcilableSet[tKey] || recordedPendingDismiss[tKey] {
			return
		}
		if effectiveFilter != "" && proj != effectiveFilter {
			return
		}
		recordedPendingDismiss[tKey] = true
		res.PendingDismissals = append(res.PendingDismissals, PendingDismissalHint{
			ProjectID:     proj,
			RootThreadID:  canonID,
			RunID:         runID,
			FinishedAt:    fin,
			DismissReason: reason,
		})
	}

	// Pre-validate EVERY input row ONCE (R24 P1-06 & R25 P1-05): secret-scan ALL raw fields AND validate
	// each alias (`threadId`, `id`, `latestRunId`, `lastRunId`, completion timestamps) INDEPENDENTLY so
	// even when one alias is invalid, every valid alias's canonical ID and project ownership are preserved
	// for Pass 0 cross-project ambiguity detection!
	type validThreadAlias struct {
		canonID      string
		embeddedProj string
	}
	type validatedThreadRow struct {
		src                 T3ThreadSummary
		rawID               string
		canonID             string
		altCanonID          string
		rowProj             string
		embeddedProj        string
		altEmbeddedProj     string
		validAliases        []validThreadAlias
		runID               string
		rowSchedID          string
		rowFirstMsg         string
		explicitFin         string
		invalidExplicitTS   bool
		conflictingRowTS    bool
		invalidIdentityCode string
		safeTitle           string
		safeLink            string
	}
	validatedRows := make([]validatedThreadRow, 0, len(threads))
	for _, th := range threads {
		for _, idField := range []string{
			th.ProjectID, th.ThreadID, th.ID, th.LatestRunID, th.LastRunID,
			th.Status, th.LastRunCompletedAt, th.CompletedAt, th.LastCompletedAt,
			th.UpdatedAt, th.CreatedAt, th.ScheduledTaskID, th.FirstMessageID,
		} {
			if err := checkNoSecrets(idField); err != nil {
				return CandidateSelectionResult{}, errors.New("candidate metadata rejected: matched secret pattern")
			}
		}
		safeTitle := th.Title
		if checkNoSecrets(safeTitle) != nil {
			safeTitle = "[REDACTED: contained potential credential]"
		}
		safeLink := th.Link
		if checkNoSecrets(safeLink) != nil {
			safeLink = "[REDACTED: contained potential credential]"
		}
		vr := validatedThreadRow{
			src:         th,
			rowProj:     strings.TrimSpace(th.ProjectID),
			rowSchedID:  strings.TrimSpace(th.ScheduledTaskID),
			rowFirstMsg: strings.TrimSpace(th.FirstMessageID),
			safeTitle:   safeTitle,
			safeLink:    safeLink,
		}
		tid := strings.TrimSpace(th.ThreadID)
		altID := strings.TrimSpace(th.ID)
		tidValid := tid != "" && validateThreadIDCanonical("threadId", tid) == nil
		altValid := altID != "" && validateThreadIDCanonical("id", altID) == nil
		var c1, e1, c2, e2 string
		if tidValid {
			c1 = canonicalThreadID(tid)
			e1 = embeddedThreadProject(tid)
			if c1 != "" {
				vr.validAliases = append(vr.validAliases, validThreadAlias{canonID: c1, embeddedProj: e1})
			}
		}
		if altValid {
			c2 = canonicalThreadID(altID)
			e2 = embeddedThreadProject(altID)
			if c2 != "" {
				vr.validAliases = append(vr.validAliases, validThreadAlias{canonID: c2, embeddedProj: e2})
			}
		}
		switch {
		case tid == "" && altID == "":
			vr.invalidIdentityCode = "missing_thread_id"
		case (tid != "" && !tidValid) || (altID != "" && !altValid):
			vr.rawID = tid
			if vr.rawID == "" {
				vr.rawID = altID
			}
			vr.canonID = canonicalThreadID(vr.rawID)
			vr.invalidIdentityCode = "invalid_identity"
		default:
			vr.rawID = tid
			if vr.rawID == "" {
				vr.rawID = altID
			}
			vr.canonID = c1
			if vr.canonID == "" {
				vr.canonID = c2
			}
			if tid != "" && altID != "" && c1 != c2 {
				vr.altCanonID = c2
				vr.embeddedProj = e1
				vr.altEmbeddedProj = e2
				vr.invalidIdentityCode = "conflicting_thread_id_aliases"
			} else if e1 != "" && e2 != "" && e1 != e2 {
				vr.embeddedProj = e1
				vr.altEmbeddedProj = e2
				vr.invalidIdentityCode = "conflicting_thread_project"
			} else {
				vr.embeddedProj = e1
				if vr.embeddedProj == "" {
					vr.embeddedProj = e2
					if e2 != "" {
						// Preserve the qualified alias carrying embedded project ownership.
						vr.rawID = altID
					}
				}
			}
		}
		if vr.invalidIdentityCode == "" && validateIdentityComponent("projectId", vr.rowProj, false) != nil {
			vr.invalidIdentityCode = "invalid_identity"
		}
		r1 := strings.TrimSpace(th.LatestRunID)
		r2 := strings.TrimSpace(th.LastRunID)
		if vr.invalidIdentityCode == "" {
			if (r1 != "" && validateIdentityComponent("latestRunId", r1, true) != nil) ||
				(r2 != "" && validateIdentityComponent("lastRunId", r2, true) != nil) {
				vr.invalidIdentityCode = "invalid_identity"
			} else if r1 != "" && r2 != "" && r1 != r2 {
				vr.runID = r1
				vr.invalidIdentityCode = "conflicting_run_id_aliases"
			} else if r1 != "" {
				vr.runID = r1
			} else {
				vr.runID = r2
			}
		}
		var firstFinTm time.Time
		hasFirstFinTm := false
		for _, alias := range []string{th.LastRunCompletedAt, th.CompletedAt, th.LastCompletedAt} {
			tr := strings.TrimSpace(alias)
			if tr == "" {
				continue
			}
			if vr.explicitFin == "" {
				vr.explicitFin = tr
			}
			pt, perr := parseTimestamp(tr)
			if perr != nil {
				vr.invalidExplicitTS = true
				continue
			}
			if !hasFirstFinTm {
				firstFinTm = pt
				hasFirstFinTm = true
			} else if !pt.Equal(firstFinTm) {
				vr.conflictingRowTS = true
			}
		}
		validatedRows = append(validatedRows, vr)
	}

	// Pass 0 (R21 P1-03, R22 P1-03/P2-15, R23 P1-03, R24 P1-06 & R25 P1-05): Discover ALL explicit AND
	// schedule-derived project owners across ALL valid aliases BEFORE applying any project or envelope fallback!
	inputProjectsByCanon := map[string]map[string]bool{}
	addInputOwner := func(canonID, proj string) {
		if canonID == "" || proj == "" {
			return
		}
		if inputProjectsByCanon[canonID] == nil {
			inputProjectsByCanon[canonID] = map[string]bool{}
		}
		inputProjectsByCanon[canonID][proj] = true
	}
	hasConflictingScheduleOwner := func(explicitProj, rowSchedID, rowFirstMsg string) bool {
		if explicitProj == "" || selfTaskID == "" || len(selfTaskScheduleProjects) == 0 {
			return false
		}
		hasSelfSched := rowSchedID == selfTaskID || matchesScheduledTaskMessageID(rowFirstMsg, selfTaskID)
		return hasSelfSched && !selfTaskScheduleProjects[explicitProj]
	}
	for _, vr := range validatedRows {
		hasSelfSched := selfTaskID != "" && (vr.rowSchedID == selfTaskID || matchesScheduledTaskMessageID(vr.rowFirstMsg, selfTaskID))
		if vr.invalidIdentityCode != "" {
			// R25 P1-05: Even when one alias is malformed (e.g. id="bad|alias") or conflicts, propagate ownership
			// from EVERY independently valid alias on the row so cross-project bare siblings are ALWAYS quarantined!
			validRowProj := ""
			if validateIdentityComponent("projectId", vr.rowProj, false) == nil {
				validRowProj = vr.rowProj
			}
			for _, va := range vr.validAliases {
				addInputOwner(va.canonID, validRowProj)
				addInputOwner(va.canonID, va.embeddedProj)
				addInputOwner(va.canonID, vr.embeddedProj)
				addInputOwner(va.canonID, vr.altEmbeddedProj)
				if hasSelfSched {
					for sp := range selfTaskScheduleProjects {
						addInputOwner(va.canonID, sp)
					}
				}
			}
			continue
		}
		if vr.rowProj != "" && vr.embeddedProj != "" && vr.rowProj != vr.embeddedProj {
			addInputOwner(vr.canonID, vr.rowProj)
			addInputOwner(vr.canonID, vr.embeddedProj)
			continue
		}
		explicitProj := vr.rowProj
		if explicitProj == "" {
			explicitProj = vr.embeddedProj
		}
		if explicitProj != "" {
			addInputOwner(vr.canonID, explicitProj)
			if hasConflictingScheduleOwner(explicitProj, vr.rowSchedID, vr.rowFirstMsg) {
				for sp := range selfTaskScheduleProjects {
					addInputOwner(vr.canonID, sp)
				}
			}
			continue
		}
		if hasSelfSched && len(selfTaskScheduleProjects) > 0 {
			for sp := range selfTaskScheduleProjects {
				addInputOwner(vr.canonID, sp)
			}
		}
	}

	// Shared deterministic project resolver used identically by Pass 1 and Pass 2 (R21 P1-03 & R22 P1-03):
	// resolves schedule, duplicate-row, ledger, and bound-thread ownership BEFORE envelope/CLI fallback so
	// top-level `"projectId": "A"` NEVER overrides contradictory B-owned schedules or B-owned duplicates!
	resolveRowProject := func(canonID, rowProj, embeddedProj, rowSchedID, rowFirstMsg string) (string, bool) {
		explicitProj := rowProj
		if explicitProj == "" {
			explicitProj = embeddedProj
		}
		if explicitProj != "" {
			return explicitProj, false
		}
		hasSelfSched := selfTaskID != "" && (rowSchedID == selfTaskID || matchesScheduledTaskMessageID(rowFirstMsg, selfTaskID))
		owners := map[string]bool{}
		if hasSelfSched {
			for sp := range selfTaskScheduleProjects {
				owners[sp] = true
			}
		}
		for p := range inputProjectsByCanon[canonID] {
			owners[p] = true
		}
		for p := range stateProjectsByCanon[canonID] {
			owners[p] = true
		}
		for p := range boundSelfProjectsByCanon[canonID] {
			owners[p] = true
		}
		if len(owners) > 1 {
			return "", true
		}
		if len(owners) == 1 {
			for only := range owners {
				return only, false
			}
		}
		if effectiveFilter != "" {
			return effectiveFilter, false
		}
		return "", false
	}

	// Pass 1: Propagate confirmed self-exclusion signals, enriched metadata, AND conflicting duplicate timestamps
	// using the EXACT same pre-validated row identity and project resolver as Pass 2!
	confirmedSelfByThread := map[string]string{}
	confirmedOriginByThread := map[string]bool{}
	explicitFinishByTask := map[string]string{}
	explicitFinishTimeByTask := map[string]time.Time{}
	conflictingTimestampByTask := map[string]bool{}
	for _, vr := range validatedRows {
		if vr.invalidIdentityCode != "" || vr.canonID == "" {
			continue
		}
		if vr.rowProj != "" && vr.embeddedProj != "" && vr.rowProj != vr.embeddedProj {
			continue
		}
		explicitRowProj := vr.rowProj
		if explicitRowProj == "" {
			explicitRowProj = vr.embeddedProj
		}
		if hasConflictingScheduleOwner(explicitRowProj, vr.rowSchedID, vr.rowFirstMsg) {
			continue
		}
		proj, ambiguous := resolveRowProject(vr.canonID, vr.rowProj, vr.embeddedProj, vr.rowSchedID, vr.rowFirstMsg)
		if ambiguous {
			continue
		}
		if effectiveFilter != "" && proj != "" && proj != effectiveFilter {
			continue
		}
		threadKey := proj + "|" + vr.canonID
		if selfTaskID != "" && vr.rowSchedID == selfTaskID {
			confirmedSelfByThread[threadKey] = "self_improvement_scheduled_task"
		} else if matchesScheduledTaskMessageID(vr.rowFirstMsg, selfTaskID) {
			confirmedSelfByThread[threadKey] = "self_improvement_scheduled_message"
		} else {
			for _, m := range selfMarkers {
				if m != "" && strings.Contains(vr.src.Title, m) {
					if _, exists := confirmedSelfByThread[threadKey]; !exists {
						confirmedSelfByThread[threadKey] = "self_exclude_marker"
					}
					break
				}
			}
		}
		if vr.rowSchedID != "" || vr.rowFirstMsg != "" {
			confirmedOriginByThread[threadKey] = true
		}
		if vr.runID == "" {
			continue
		}
		tKey := taskKeyFor(proj, vr.canonID, vr.runID)
		if vr.conflictingRowTS || vr.invalidExplicitTS {
			conflictingTimestampByTask[tKey] = true
			continue
		}
		if vr.explicitFin != "" {
			parsedTm, perr := parseTimestamp(vr.explicitFin)
			if prevStr, exists := explicitFinishByTask[tKey]; !exists {
				explicitFinishByTask[tKey] = vr.explicitFin
				if perr == nil {
					explicitFinishTimeByTask[tKey] = parsedTm
				}
			} else {
				prevTm, hasPrevTm := explicitFinishTimeByTask[tKey]
				if perr != nil || !hasPrevTm {
					if prevStr != vr.explicitFin {
						conflictingTimestampByTask[tKey] = true
					}
				} else if !parsedTm.Equal(prevTm) {
					conflictingTimestampByTask[tKey] = true
				}
			}
		}
	}

	// P2-04 & R21 P1-03: Resolve all known projects associated with a canonical thread ID across state, inputs, and schedules.
	knownProjectsForCanon := func(canonID string, includeSelfSchedules bool) map[string]bool {
		seen := map[string]bool{}
		for p := range pendingProjectsByCanon[canonID] {
			seen[p] = true
		}
		for p := range stateProjectsByCanon[canonID] {
			seen[p] = true
		}
		for p := range inputProjectsByCanon[canonID] {
			seen[p] = true
		}
		if includeSelfSchedules {
			for p := range selfTaskScheduleProjects {
				seen[p] = true
			}
		}
		return seen
	}

	// P2-04 & R21 P1-03: Strictly respect project boundaries! Unscoped evidence (proj == "") NEVER dismisses
	// a project's pending/partial run whenever ownership is ambiguous across state, input rows, or schedules—even with --project-id!
	recordThreadSelfDismissals := func(proj, canonID string, fromSelfSchedule bool) {
		if proj == "" && fromSelfSchedule && len(selfTaskScheduleProjects) == 1 {
			for sp := range selfTaskScheduleProjects {
				proj = sp
			}
		}
		if proj != "" {
			for _, entry := range pendingRunsByThread[proj+"|"+canonID] {
				recordPendingDismissal(entry.tKey, entry.project, entry.canonID, entry.runID, "", "excluded_self_improvement")
			}
			return
		}
		allForCanon := knownProjectsForCanon(canonID, fromSelfSchedule)
		if len(allForCanon) == 1 {
			for onlyProj := range allForCanon {
				for _, entry := range pendingRunsByThread[onlyProj+"|"+canonID] {
					recordPendingDismissal(entry.tKey, entry.project, entry.canonID, entry.runID, "", "excluded_self_improvement")
				}
			}
		}
	}

	// P2-04 & R21 P1-03: An unscoped binding (ex.project == "") on a bare threadId is ambiguous whenever
	// multiple projects share that bare threadId across state, inputs, or schedules (even if --project-id is passed)!
	isUnscopedBindingAmbiguous := func(canonID string) bool {
		return len(knownProjectsForCanon(canonID, true)) > 1
	}

	// P2-04: Only treat an unscoped binding as globally confirmed when it is unambiguous across ALL known projects!
	allKnownProjects := map[string]bool{}
	for _, ps := range stateProjectsByCanon {
		for p := range ps {
			allKnownProjects[p] = true
		}
	}
	for _, ps := range inputProjectsByCanon {
		for p := range ps {
			allKnownProjects[p] = true
		}
	}
	for p := range selfTaskScheduleProjects {
		allKnownProjects[p] = true
	}
	hasConfirmedGlobalBound := false
	for _, ex := range boundSelfExclusions {
		if ex.project == "" && !isUnscopedBindingAmbiguous(ex.canonID) && len(allKnownProjects) <= 1 {
			hasConfirmedGlobalBound = true
			break
		}
	}

	// Reconcile any bound self-improvement thread strictly within its own bound project (P2-04 & R21 P1-03).
	for _, ex := range boundSelfExclusions {
		if effectiveFilter != "" && ex.project != "" && ex.project != effectiveFilter {
			continue
		}
		if ex.project == "" && isUnscopedBindingAmbiguous(ex.canonID) {
			continue
		}
		targetProj := ex.project
		if targetProj == "" && len(allKnownProjects) <= 1 {
			targetProj = effectiveFilter
		}
		recordThreadSelfDismissals(targetProj, ex.canonID, true)
	}

	type pendingSlot struct {
		cand              CandidateDecision
		attempted         bool
		attemptedEver     bool
		uncertainV1Reason string
	}
	var freshConfirmed []CandidateDecision
	var pendingConfirmedPaid []CandidateDecision
	var readyPendingPool []pendingSlot
	var freshUnconfirmedPool []pendingSlot
	var uncertainPending []pendingSlot
	var freshUncertainV1 []pendingSlot
	recordedConfirmedV1 := map[string]bool{}
	confirmedV1PostCutoff := map[string]bool{}
	seenInInput := map[string]bool{}
	for _, vr := range validatedRows {
		th := vr.src
		rawID := vr.rawID
		canonID := vr.canonID
		embeddedProj := vr.embeddedProj
		runID := vr.runID
		rowProj := vr.rowProj
		rowSchedID := vr.rowSchedID
		rowFirstMsg := vr.rowFirstMsg
		proj, projAmbiguous := resolveRowProject(canonID, rowProj, embeddedProj, rowSchedID, rowFirstMsg)
		threadKey := proj + "|" + canonID
		tKey := ""
		if runID != "" {
			tKey = taskKeyFor(proj, canonID, runID)
		}

		finishedAt := vr.explicitFin
		usedUpdatedAtFallback := false
		if finishedAt == "" && tKey != "" {
			if propagated, ok := explicitFinishByTask[tKey]; ok && !conflictingTimestampByTask[tKey] {
				finishedAt = propagated
			}
		}
		if finishedAt == "" {
			finishedAt = strings.TrimSpace(th.UpdatedAt)
			usedUpdatedAtFallback = true
		}
		safeTitle := vr.safeTitle
		safeLink := vr.safeLink

		hasBoundForRow := hasConfirmedGlobalBound || (proj != "" && boundSelfTaskProjects[proj])
		needsOriginCheck := selfTaskID != "" && !hasBoundForRow &&
			rowSchedID == "" && rowFirstMsg == "" && !confirmedOriginByThread[threadKey]
		base := CandidateDecision{
			ProjectID:                proj,
			RootThreadID:             canonID,
			RawThreadID:              rawID,
			RunID:                    runID,
			Status:                   th.Status,
			FinishedAt:               finishedAt,
			NeedsRunIDCheck:          runID == "",
			NeedsRunTimestampCheck:   usedUpdatedAtFallback,
			NeedsScheduleOriginCheck: needsOriginCheck,
			Title:                    safeTitle,
			Link:                     safeLink,
		}

		skip := func(reason string) {
			// R22 P2-09: Restrict skipped-row enrichment flags strictly to eligible uncertain V1 cutoff
			// and missing/placeholder runId cases so foreign, current, excluded, and terminally dismissed
			// rows never direct callers to read unrelated transcripts!
			isUncertainV1Cutoff := reason == "needs_v1_cutoff_timestamp_check" ||
				strings.HasPrefix(reason, "covered_by_v1_legacy_cutoff_unconfirmed:")
			if !isUncertainV1Cutoff {
				base.NeedsRunTimestampCheck = false
			}
			base.NeedsScheduleOriginCheck = false
			if reason != "missing_run_id" && reason != "invalid_placeholder_run_id" {
				base.NeedsRunIDCheck = false
			}
			base.Reason = reason
			res.Skipped = append(res.Skipped, base)
		}

		// P2-08, P2-06, R22 P2-15 & R24 P1-06: Quarantine missing, delimiter-violating, alias-conflicting,
		// or nested non-canonical thread/run identities BEFORE batch selection, deduplication, or dismissal propagation!
		if vr.invalidIdentityCode != "" {
			skip(vr.invalidIdentityCode)
			continue
		}
		if rawID == "" || canonID == "" {
			skip("missing_thread_id")
			continue
		}
		if validateIdentityComponent("projectId", proj, false) != nil ||
			validateThreadIDCanonical("threadId", rawID) != nil ||
			validateIdentityComponent("threadId", canonID, true) != nil ||
			(runID != "" && validateIdentityComponent("runId", runID, true) != nil) {
			skip("invalid_identity")
			continue
		}

		if rowProj != "" && embeddedProj != "" && rowProj != embeddedProj {
			skip("conflicting_thread_project")
			continue
		}
		explicitRowProj := rowProj
		if explicitRowProj == "" {
			explicitRowProj = embeddedProj
		}
		if hasConflictingScheduleOwner(explicitRowProj, rowSchedID, rowFirstMsg) {
			skip("conflicting_schedule_project")
			continue
		}
		if projAmbiguous {
			skip("ambiguous_project_ownership")
			continue
		}
		if effectiveFilter != "" && proj != "" && proj != effectiveFilter {
			skip("different_project")
			continue
		}

		// P2-04: Collect proven thread-wide self-improvement exclusion and run-specific confirmed V1 cutoff
		// dismissal hints BEFORE generic skips (excludeThreadIds, current_thread, status, attempted_in_cycle).
		// Project-scoped boundSelfExclusions (ex.project != "") NEVER cross-match an unscoped (proj == "") row,
		// AND unscoped bindings/evidence NEVER dismiss when project ownership is ambiguous!
		provenSelfReason := ""
		provenSelfProj := proj
		provenFromSchedule := false
		for _, ex := range boundSelfExclusions {
			if canonID != ex.canonID {
				continue
			}
			if ex.project == "" {
				if isUnscopedBindingAmbiguous(canonID) {
					continue
				}
				provenSelfReason = ex.reason
				provenFromSchedule = true
				break
			}
			if proj != "" && ex.project == proj {
				provenSelfReason = ex.reason
				provenSelfProj = ex.project
				provenFromSchedule = true
				break
			}
		}
		if provenSelfReason == "" && selfTaskID != "" && rowSchedID == selfTaskID {
			provenSelfReason = "self_improvement_scheduled_task"
			provenFromSchedule = true
		}
		if provenSelfReason == "" && matchesScheduledTaskMessageID(rowFirstMsg, selfTaskID) {
			provenSelfReason = "self_improvement_scheduled_message"
			provenFromSchedule = true
		}
		if provenSelfReason == "" {
			if propagatedReason, ok := confirmedSelfByThread[threadKey]; ok {
				provenSelfReason = propagatedReason
				provenFromSchedule = propagatedReason == "self_improvement_scheduled_task" || propagatedReason == "self_improvement_scheduled_message"
			}
		}
		if provenSelfReason == "" {
			for _, m := range selfMarkers {
				if m != "" && strings.Contains(th.Title, m) {
					provenSelfReason = "self_exclude_marker"
					break
				}
			}
		}
		if provenSelfReason != "" {
			recordThreadSelfDismissals(provenSelfProj, canonID, provenFromSchedule)
		}
		// P2-05 & R22 P1-05: Only emit confirmed V1 cutoff dismissal hint when runID is known, duplicate rows do NOT
		// conflict, AND incoming timestamp does NOT contradict an authoritative ledger timestamp in state.TaskFinishedAt!
		if tKey != "" && !conflictingTimestampByTask[tKey] {
			if cutoffStr, hasCutoff := state.LegacyCutoffs[legacyCutoffKey(proj, canonID)]; hasCutoff && !usedUpdatedAtFallback && finishedAt != "" {
				ft, err1 := parseTimestamp(finishedAt)
				ct, err2 := parseTimestamp(cutoffStr)
				contradictsLedger := false
				if authFinStr, hasAuth := state.TaskFinishedAt[tKey]; hasAuth && err1 == nil {
					if authTm, aerr := parseTimestamp(authFinStr); aerr != nil || !ft.Equal(authTm) {
						contradictsLedger = true
					}
				}
				if err1 == nil && err2 == nil && !ft.After(ct) && !contradictsLedger {
					recordPendingDismissal(tKey, proj, canonID, runID, finishedAt, "covered_by_v1_legacy_cutoff")
				}
			}
		}

		if !allowedStatuses[th.Status] {
			skip("status_not_terminal:" + th.Status)
			continue
		}
		matchedCurrent := false
		for _, curEx := range currentExclusions {
			if canonID == curEx.canonID && (curEx.project == "" || proj == "" || curEx.project == proj) {
				matchedCurrent = true
				break
			}
		}
		if matchedCurrent {
			skip("current_thread")
			continue
		}
		if provenSelfReason != "" {
			skip(provenSelfReason)
			continue
		}
		excludedGeneric := ""
		for _, ex := range genericExclusions {
			if canonID == ex.canonID && (ex.project == "" || proj == "" || ex.project == proj) {
				excludedGeneric = ex.reason
				break
			}
		}
		if excludedGeneric != "" {
			skip(excludedGeneric)
			continue
		}

		// P2-08 & R21 P2-07: Quarantine unwritable candidates (missing/reserved runId, missing projectId,
		// oversized IDs, or invalid explicit timestamps) BEFORE deduplication or batch slot allocation!
		if runID == "" {
			skip("missing_run_id")
			continue
		}
		if strings.EqualFold(runID, "latest") {
			base.NeedsRunIDCheck = true
			skip("invalid_placeholder_run_id")
			continue
		}
		if strings.EqualFold(runID, "legacy") {
			skip("reserved_legacy_run_id")
			continue
		}
		if proj == "" {
			skip("missing_project_id")
			continue
		}
		if len(proj) > maxIDLen || len(canonID) > maxIDLen || len(runID) > maxIDLen || len(th.Status) > maxKindLen {
			skip("oversized_identity")
			continue
		}
		if vr.invalidExplicitTS || (!usedUpdatedAtFallback && finishedAt != "" && func() bool { _, perr := parseTimestamp(finishedAt); return perr != nil }()) {
			skip("invalid_finished_at")
			continue
		}
		if vr.conflictingRowTS {
			skip("conflicting_duplicate_timestamps")
			continue
		}

		if seenInInput[tKey] {
			skip("duplicate_in_input")
			continue
		}
		seenInInput[tKey] = true

		// P2-05: Conflicting explicit completion timestamps across duplicate rows must be resolved deterministically
		// before selection or historical dismissal (100% order-independent).
		if conflictingTimestampByTask[tKey] {
			skip("conflicting_duplicate_timestamps")
			continue
		}

		// P2-02 & R22 P2-09: Evaluate terminal exclusions (dismissed, already fully scored) BEFORE
		// uncertain V1 cutoff checks so terminally excluded tasks never trigger transcript enrichment!
		if dismissReason, wasDismissed := state.DismissedTasks[tKey]; wasDismissed {
			skip("dismissed:" + dismissReason)
			continue
		}

		existingSnaps := state.ScoredSnapshots[tKey]
		allScored := len(requiredSnaps) > 0
		for _, req := range requiredSnaps {
			if !slices.Contains(existingSnaps, req) {
				allScored = false
				break
			}
		}
		if allScored {
			skip("already_scored_current_rubrics")
			continue
		}

		// R22 P1-05: Quarantine any explicit incoming timestamp that contradicts an authoritative ledger timestamp!
		if authFinStr, hasAuth := state.TaskFinishedAt[tKey]; hasAuth && !usedUpdatedAtFallback && finishedAt != "" {
			ft, err1 := parseTimestamp(finishedAt)
			authTm, err2 := parseTimestamp(authFinStr)
			if err1 != nil || err2 != nil || !ft.Equal(authTm) {
				skip("conflicting_ledger_timestamp")
				continue
			}
		}

		// R23 P2-04, R24 P2-03, R26 P2-01/P2-02 & R27 P2-01/P2-02: Evaluate confirmed pre-cutoff V1 skips cleanly
		// (emitting durable ConfirmedV1Cutoffs hints), record confirmed post-cutoff V1 enrichments for exact 200-check
		// accounting, and route ALL uncertain V1 candidates (INCLUDING `updatedAt > cutoff` late fallbacks!) into ONE
		// unified resumable traversalPool (`readyPending -> uncertainV1Pending -> freshUncertainV1`) strictly after
		// confirmed fresh work so ready pending runs are NEVER starved and >200 fallback pools rotate cleanly!
		attemptedThisCycle := isAttemptedInCycle(proj, canonID, runID)
		checkedThisCycle := isCheckedInCycle(proj, canonID, runID)
		isUncertainV1Selected := false
		isConfirmedPostCutoffV1 := false
		if cutoffStr, hasCutoff := state.LegacyCutoffs[legacyCutoffKey(proj, canonID)]; hasCutoff {
			if !usedUpdatedAtFallback && finishedAt != "" {
				ft, err1 := parseTimestamp(finishedAt)
				ct, err2 := parseTimestamp(cutoffStr)
				if err1 != nil || err2 != nil || !ft.After(ct) {
					if !pendingSet[tKey] && !reconcilableSet[tKey] && !recordedConfirmedV1[tKey] {
						recordedConfirmedV1[tKey] = true
						res.ConfirmedV1Cutoffs = append(res.ConfirmedV1Cutoffs, PendingDismissalHint{
							ProjectID:     proj,
							RootThreadID:  canonID,
							RunID:         runID,
							FinishedAt:    finishedAt,
							DismissReason: "covered_by_v1_legacy_cutoff",
						})
					}
					skip("covered_by_v1_legacy_cutoff:" + cutoffStr)
					continue
				}
				confirmedV1PostCutoff[tKey] = true
				isConfirmedPostCutoffV1 = true
			} else if attemptedThisCycle || checkedThisCycle {
				slot := pendingSlot{cand: base, attempted: true, attemptedEver: true}
				if pendingSet[tKey] {
					uncertainPending = append(uncertainPending, slot)
				} else {
					freshUncertainV1 = append(freshUncertainV1, slot)
				}
				continue
			} else if finishedAt == "" {
				slot := pendingSlot{cand: base, uncertainV1Reason: "needs_v1_cutoff_timestamp_check"}
				if pendingSet[tKey] {
					uncertainPending = append(uncertainPending, slot)
				} else {
					freshUncertainV1 = append(freshUncertainV1, slot)
				}
				continue
			} else {
				ft, err1 := parseTimestamp(finishedAt)
				ct, err2 := parseTimestamp(cutoffStr)
				if err1 != nil || err2 != nil || !ft.After(ct) {
					slot := pendingSlot{cand: base, uncertainV1Reason: "covered_by_v1_legacy_cutoff_unconfirmed:" + cutoffStr}
					if pendingSet[tKey] {
						uncertainPending = append(uncertainPending, slot)
					} else {
						freshUncertainV1 = append(freshUncertainV1, slot)
					}
					continue
				}
				base.NeedsRunTimestampCheck = true
				isUncertainV1Selected = true
			}
		}

		// Priority tiers (R28 P2-01 & P2-02):
		// 1. Confirmed fresh (`!pending`, `!uncertainV1`, `!needsEnrich`): 0 checks needed, never capped by 200.
		// 2. Already-paid confirmed pending (`pending`, `!uncertainV1`, `!needsEnrich`, `checkedThisCycle || isConfirmedPostCutoffV1`): 0 extra checks needed!
		// 3. Unchecked confirmed ready pending (`readyPendingPool`): prioritized strictly BEFORE all speculative/unconfirmed enrichment regardless of PendingOffset!
		// 4. Ordinary unconfirmed fresh (`freshUnconfirmedPool`): requires `t3_thread_read` enrichment, governed by the unified 200-check budget!
		// 5. Speculative uncertain V1 & uncertain pending (`uncertainPending -> freshUncertainV1`): governed by the unified 200-check budget and rotated cleanly via PendingOffset!
		needsEnrich := base.NeedsRunTimestampCheck || base.NeedsScheduleOriginCheck
		if pendingSet[tKey] {
			if isUncertainV1Selected {
				uncertainPending = append(uncertainPending, pendingSlot{cand: base, attempted: attemptedThisCycle || checkedThisCycle, attemptedEver: attemptedThisCycle || checkedThisCycle})
			} else if needsEnrich {
				uncertainPending = append(uncertainPending, pendingSlot{cand: base, attempted: attemptedThisCycle || checkedThisCycle, attemptedEver: attemptedThisCycle || checkedThisCycle})
			} else if !attemptedThisCycle && (checkedThisCycle || isConfirmedPostCutoffV1) {
				pendingConfirmedPaid = append(pendingConfirmedPaid, base)
			} else {
				readyPendingPool = append(readyPendingPool, pendingSlot{cand: base, attempted: attemptedThisCycle, attemptedEver: attemptedThisCycle})
			}
		} else if isUncertainV1Selected {
			freshUncertainV1 = append(freshUncertainV1, pendingSlot{cand: base, attempted: attemptedThisCycle || checkedThisCycle, attemptedEver: attemptedThisCycle || checkedThisCycle})
		} else if attemptedThisCycle {
			skip("attempted_in_cycle")
		} else if needsEnrich {
			freshUnconfirmedPool = append(freshUnconfirmedPool, pendingSlot{cand: base, attempted: checkedThisCycle, attemptedEver: checkedThisCycle})
		} else {
			freshConfirmed = append(freshConfirmed, base)
		}
	}

	clearSkippedEnrichment := func(c CandidateDecision, reason string) CandidateDecision {
		c.NeedsRunTimestampCheck = false
		c.NeedsScheduleOriginCheck = false
		c.NeedsRunIDCheck = false
		c.Reason = reason
		return c
	}

	uncertainPool := make([]pendingSlot, 0, len(uncertainPending)+len(freshUncertainV1))
	uncertainPool = append(uncertainPool, uncertainPending...)
	uncertainPool = append(uncertainPool, freshUncertainV1...)

	// R21 P1-03 invariant guard: no task attempt recommended in PendingDismissals may ever appear in Selected or any pool.
	if len(recordedPendingDismiss) > 0 {
		filterCands := func(in []CandidateDecision) []CandidateDecision {
			out := in[:0]
			for _, cand := range in {
				if recordedPendingDismiss[taskKeyFor(cand.ProjectID, cand.RootThreadID, cand.RunID)] {
					res.Skipped = append(res.Skipped, clearSkippedEnrichment(cand, "pending_dismissal_reconciled"))
					continue
				}
				out = append(out, cand)
			}
			return out
		}
		filterSlots := func(in []pendingSlot) []pendingSlot {
			out := in[:0]
			for _, slot := range in {
				if recordedPendingDismiss[taskKeyFor(slot.cand.ProjectID, slot.cand.RootThreadID, slot.cand.RunID)] {
					res.Skipped = append(res.Skipped, clearSkippedEnrichment(slot.cand, "pending_dismissal_reconciled"))
					continue
				}
				out = append(out, slot)
			}
			return out
		}
		freshConfirmed = filterCands(freshConfirmed)
		pendingConfirmedPaid = filterCands(pendingConfirmedPaid)
		readyPendingPool = filterSlots(readyPendingPool)
		freshUnconfirmedPool = filterSlots(freshUnconfirmedPool)
		uncertainPool = filterSlots(uncertainPool)
	}

	// R25 P2-01, R26 P2-01, R27 P2-01 & R28 P2-01: Count newly confirmed pending/V1 checks (BOTH pre-cutoff AND
	// post-cutoff enrichments not already accounted for in attemptedRuns ∪ checkedRuns!) so a 201st check can NEVER slip through!
	newlyConfirmedChecks := 0
	countedNewlyConfirmed := map[string]bool{}
	countNewlyConfirmed := func(tk string) {
		if countedNewlyConfirmed[tk] {
			return
		}
		parts := strings.Split(tk, "|")
		if len(parts) == 3 && !isCountedInCycleBudget(parts[0], parts[1], parts[2]) {
			countedNewlyConfirmed[tk] = true
			newlyConfirmedChecks++
		}
	}
	for tk := range recordedPendingDismiss {
		if pendingSet[tk] {
			countNewlyConfirmed(tk)
		}
	}
	for tk := range recordedConfirmedV1 {
		countNewlyConfirmed(tk)
	}
	for tk := range confirmedV1PostCutoff {
		countNewlyConfirmed(tk)
	}

	// Tier 1 & Tier 2: Confirmed fresh candidates and already-paid confirmed pending candidates (0 new checks needed!).
	for _, cand := range freshConfirmed {
		if len(res.Selected) < remainingLimit {
			res.Selected = append(res.Selected, cand)
		} else {
			res.DeferredCount++
			res.Skipped = append(res.Skipped, clearSkippedEnrichment(cand, "deferred_batch_limit"))
		}
	}
	for _, cand := range pendingConfirmedPaid {
		if len(res.Selected) < remainingLimit {
			res.Selected = append(res.Selected, cand)
		} else {
			res.DeferredCount++
			res.Skipped = append(res.Skipped, clearSkippedEnrichment(cand, "deferred_batch_limit"))
		}
	}

	// Tier 3, Tier 4, & Tier 5 (strict priority order, unified 200-check budget, offset-safe readyPending precedence):
	//   3. readyPendingPool (rotated by PendingOffset % len(readyPendingPool), ALWAYS ahead of speculative enrichment!)
	//   4. freshUnconfirmedPool (ordinary fresh candidates needing timestamp/origin enrichment)
	//   5. uncertainPool (uncertainPending -> freshUncertainV1, rotated by PendingOffset % len(uncertainPool))
	totalBudgetedPool := len(readyPendingPool) + len(freshUnconfirmedPool) + len(uncertainPool)
	totalEnrichEmitted := 0
	if totalBudgetedPool > 0 {
		res.PendingTotal = totalBudgetedPool
		attemptedPoolCount := 0
		for _, grp := range [][]pendingSlot{readyPendingPool, freshUnconfirmedPool, uncertainPool} {
			for _, slot := range grp {
				if slot.attemptedEver {
					attemptedPoolCount++
				}
			}
		}
		effectiveAttemptedCount := max(attemptedPoolCount, scopedCycleChecks) + newlyConfirmedChecks
		activeCursorPoolLen := len(uncertainPool)
		if activeCursorPoolLen == 0 {
			activeCursorPoolLen = len(readyPendingPool)
		}
		if activeCursorPoolLen == 0 {
			activeCursorPoolLen = len(freshUnconfirmedPool)
		}
		defaultOffset := list.PendingOffset % activeCursorPoolLen

		if attemptedPoolCount >= totalBudgetedPool || effectiveAttemptedCount >= maxAttemptedRunsPerCycle {
			res.PendingCycleComplete = true
			res.NextPendingOffset = defaultOffset
			for _, grp := range [][]pendingSlot{readyPendingPool, freshUnconfirmedPool, uncertainPool} {
				if len(grp) == 0 {
					continue
				}
				start := list.PendingOffset % len(grp)
				for step := range len(grp) {
					slot := grp[(start+step)%len(grp)]
					if slot.attemptedEver {
						res.Skipped = append(res.Skipped, clearSkippedEnrichment(slot.cand, "attempted_in_cycle"))
					} else {
						res.DeferredCount++
						res.Skipped = append(res.Skipped, clearSkippedEnrichment(slot.cand, "pending_cycle_limit_reached"))
					}
				}
			}
		} else {
			remainingCheckBudget := maxAttemptedRunsPerCycle - effectiveAttemptedCount
			usedCheckBudget := 0
			runTierPool := func(pool []pendingSlot, useOffset bool) (int, int, int) {
				pLen := len(pool)
				if pLen == 0 {
					return 0, 0, -1
				}
				start := 0
				if useOffset {
					start = list.PendingOffset % pLen
				}
				emitted := 0
				lastStep := -1
				for step := range pLen {
					slot := pool[(start+step)%pLen]
					if slot.attempted || slot.attemptedEver {
						res.Skipped = append(res.Skipped, clearSkippedEnrichment(slot.cand, "attempted_in_cycle"))
						continue
					}
					withinBatch := len(res.Selected)+totalEnrichEmitted < remainingLimit
					withinBudget := usedCheckBudget < remainingCheckBudget
					if withinBatch && withinBudget {
						if slot.uncertainV1Reason != "" {
							c := clearSkippedEnrichment(slot.cand, slot.uncertainV1Reason)
							c.NeedsRunTimestampCheck = true
							res.Skipped = append(res.Skipped, c)
							totalEnrichEmitted++
						} else {
							res.Selected = append(res.Selected, slot.cand)
						}
						usedCheckBudget++
						emitted++
						lastStep = step
					} else {
						res.DeferredCount++
						reason := "deferred_batch_limit"
						if !withinBudget {
							reason = "pending_cycle_limit_reached"
						}
						res.Skipped = append(res.Skipped, clearSkippedEnrichment(slot.cand, reason))
					}
				}
				return emitted, start, lastStep
			}

			readyEmitted, readyStart, readyLast := runTierPool(readyPendingPool, true)
			freshUnconfEmitted, freshUnconfStart, freshUnconfLast := runTierPool(freshUnconfirmedPool, len(freshUnconfirmedPool) > remainingLimit)
			uncertainEmitted, uncertainStart, uncertainLast := runTierPool(uncertainPool, true)

			switch {
			case uncertainEmitted > 0:
				res.NextPendingOffset = (uncertainStart + uncertainLast + 1) % len(uncertainPool)
			case readyEmitted > 0 && len(readyPendingPool) > 1:
				res.NextPendingOffset = (readyStart + readyLast + 1) % len(readyPendingPool)
			case freshUnconfEmitted > 0 && len(freshUnconfirmedPool) > 1 && len(uncertainPool) == 0:
				res.NextPendingOffset = (freshUnconfStart + freshUnconfLast + 1) % len(freshUnconfirmedPool)
			default:
				res.NextPendingOffset = defaultOffset
			}
		}
	}

	sortHints := func(hints []PendingDismissalHint) {
		slices.SortFunc(hints, func(a, b PendingDismissalHint) int {
			if a.ProjectID != b.ProjectID {
				return strings.Compare(a.ProjectID, b.ProjectID)
			}
			if a.RootThreadID != b.RootThreadID {
				return strings.Compare(a.RootThreadID, b.RootThreadID)
			}
			if a.RunID != b.RunID {
				return strings.Compare(a.RunID, b.RunID)
			}
			return strings.Compare(a.DismissReason, b.DismissReason)
		})
	}
	sortHints(res.PendingDismissals)
	sortHints(res.ConfirmedV1Cutoffs)

	res.SelectedCount = len(res.Selected)
	res.SkippedCount = len(res.Skipped)
	return res, nil
}

func buildValidatedScore(sc *ScorerDef, item JudgeScoreItem) (LedgerScore, error) {
	if err := checkNoSecrets(item.Label); err != nil {
		return LedgerScore{}, fmt.Errorf("label: %w", err)
	}
	if err := checkNoSecrets(item.Category); err != nil {
		return LedgerScore{}, fmt.Errorf("category: %w", err)
	}
	var matched *ScorerLabel
	for i := range sc.Labels {
		if sc.Labels[i].Value == item.Label {
			matched = &sc.Labels[i]
			break
		}
	}
	if matched == nil {
		return LedgerScore{}, fmt.Errorf("invalid label for scorer %q", sc.Slug)
	}
	if len(item.Summary) > maxSummaryLen {
		return LedgerScore{}, fmt.Errorf("summary exceeds max length %d", maxSummaryLen)
	}
	if err := checkNoSecrets(item.Summary); err != nil {
		return LedgerScore{}, fmt.Errorf("summary: %w", err)
	}
	for _, ref := range item.EvidenceRefs {
		if len(ref) > maxEvidenceRefLen {
			return LedgerScore{}, fmt.Errorf("evidenceRef exceeds max length %d", maxEvidenceRefLen)
		}
		if err := checkNoSecrets(ref); err != nil {
			return LedgerScore{}, fmt.Errorf("evidenceRef: %w", err)
		}
	}

	version := 1
	applicable := true
	if sc.XOpengent != nil {
		if sc.XOpengent.Version > 0 {
			version = sc.XOpengent.Version
		}
		if slices.Contains(sc.XOpengent.ExcludeFromApplicable, matched.Value) {
			applicable = false
		}
	}
	passed := matched.Score >= sc.PassingScore
	cat := strings.TrimSpace(item.Category)
	if cat == "" || (!passed && applicable && cat == "pass") {
		switch {
		case !applicable:
			cat = "exempt_non_code"
		case passed:
			cat = "pass"
		default:
			cat = sc.Slug + ":" + matched.Value
		}
	}
	return LedgerScore{
		Version:      version,
		RubricDigest: sc.RubricDigest,
		Label:        matched.Value,
		Score:        matched.Score,
		PassingScore: sc.PassingScore,
		Passed:       passed,
		Applicable:   applicable,
		Category:     cat,
		EvidenceRefs: item.EvidenceRefs,
		Summary:      item.Summary,
	}, nil
}

func classifyRefURL(u string) string {
	if parsed, err := url.Parse(strings.TrimSpace(u)); err == nil && parsed.Path != "" {
		if pullPathRe.MatchString(parsed.Path) || strings.Contains(parsed.Path, "/pull/") {
			return "pr"
		}
		if commitPathRe.MatchString(parsed.Path) || strings.Contains(parsed.Path, "/commit/") {
			return "commit"
		}
		return "issue"
	}
	if strings.Contains(u, "/pull/") {
		return "pr"
	}
	if strings.Contains(u, "/commit/") {
		return "commit"
	}
	return "issue"
}

func sortedKeys[V any](m map[string]V) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func round4(v float64) float64 {
	return float64(int(v*10000+0.5)) / 10000
}
