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
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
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
	maxKindLen         = 64
	maxURLLen          = 512
	maxSummaryLen      = 600
	maxEvidenceRefLen  = 300
	maxFindingNoteLen  = 400
	maxLedgerLineBytes = 64 * 1024
	maxReadLineBytes   = 16 * 1024 * 1024
)

var (
	hardSecretPatterns = []*regexp.Regexp{
		regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{16,}|sk-ant-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[baprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|ASIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{20,})\b`),
		regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`),
		regexp.MustCompile(`(?i)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
		regexp.MustCompile(`(?i)https?://[^/\s:@]+:[^/\s@]+@`),
	}
	authSchemeSecretPattern = regexp.MustCompile(`(?i)\b(?:Bearer|Basic)\s+([^\s"',;}{]+)`)
	kvSecretPattern         = regexp.MustCompile(`(?i)(?:["']?(?:api[_-]?key|access[_-]?token|refresh[_-]?token|secret[_-]?key|client[_-]?secret|password|passwd|private[_-]?key|secret|token)["']?)\s*[:=]\s*(?:"([^"]*)"|'([^']*)'|([^\s"',;}{]+))`)
	queryParamSecretRegexp  = regexp.MustCompile(`(?i)[?&](?:access_token|api_key|apikey|token|secret|password|passwd|sig|signature|auth)=([^&\s"'<>]+)`)
	safeRedactionValue      = regexp.MustCompile(`(?i)^(?:\*{3,}|x{4,}|redacted|\[redacted\]|<redacted>|\\u003credacted\\u003e|<secret>|\\u003csecret\\u003e|<token>|\\u003ctoken\\u003e|\$\{[A-Z0-9_]+\})$`)
	threadProjectPrefixRe   = regexp.MustCompile(`^thread:project:[^:]+:(.+)$`)
	pullPathRe              = regexp.MustCompile(`^/[^/\s]+/[^/\s]+/pull/[0-9]+/?$`)
	commitPathRe            = regexp.MustCompile(`^/[^/\s]+/[^/\s]+/commit/[0-9a-fA-F]{7,40}/?$`)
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
	Note       string   `json:"note,omitempty"`
}

type JudgeInput struct {
	ProjectID        string                    `json:"projectId"`
	RecordedAt       string                    `json:"recordedAt,omitempty"`
	RootThreadID     string                    `json:"rootThreadId"`
	RunID            string                    `json:"runId"`
	TaskFinishedAt   string                    `json:"taskFinishedAt,omitempty"`
	Kind             string                    `json:"kind,omitempty"`
	Status           string                    `json:"status"`
	Supersede        bool                      `json:"supersede,omitempty"`
	EvidenceComplete *bool                     `json:"evidenceComplete,omitempty"`
	Signals          *LedgerSignals            `json:"signals,omitempty"`
	Judgments        map[string]JudgeScoreItem `json:"judgments"`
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
	Event      string        `json:"event"`
	Finding    LedgerFinding `json:"finding"`
}

type LedgerStateV2 struct {
	SchemaVersion      int                         `json:"schemaVersion"`
	RebuiltAt          string                      `json:"rebuiltAt"`
	ProjectID          string                      `json:"projectId,omitempty"`
	TotalEvents        int                         `json:"totalEvents"`
	CorruptLines       int                         `json:"corruptLines"`
	TotalTasksScored   int                         `json:"totalTasksScored"`
	EvidencePending    []string                    `json:"evidencePending,omitempty"`
	LegacyCutoffs      map[string]string           `json:"legacyCutoffs,omitempty"`
	ScoredSnapshots    map[string][]string         `json:"scoredSnapshots"`
	ScoredThreads      map[string]string           `json:"scoredThreads"`
	Metrics            map[string]ScorerMetrics    `json:"metrics"`
	Windows            WindowComparison            `json:"windows"`
	Findings           map[string]FindingState     `json:"findings"`
	Gate               SelfImprovementGateDecision `json:"gate"`
	LastImprovementRef string                      `json:"lastImprovementRef,omitempty"`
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
	ActiveRefType    string   `json:"activeRefType,omitempty"`
	ActiveRefURL     string   `json:"activeRefUrl,omitempty"`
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
	return time.Parse(time.RFC3339Nano, strings.TrimSpace(s))
}

func canonicalThreadID(threadID string) string {
	trimmed := strings.TrimSpace(threadID)
	if m := threadProjectPrefixRe.FindStringSubmatch(trimmed); len(m) == 2 {
		return m[1]
	}
	return trimmed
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

func ensureLedgerDir(dir string) error {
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
	if err := f.Chmod(ledgerFilePerm); err != nil {
		return fmt.Errorf("chmod lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("acquire flock on %s: %w", lockFileName, err)
	}
	return fn(root)
}

func checkNoSecrets(s string) error {
	if s == "" {
		return nil
	}
	for _, re := range hardSecretPatterns {
		if re.MatchString(s) {
			return errors.New("payload rejected: matched plaintext secret or credential pattern")
		}
	}
	for _, m := range authSchemeSecretPattern.FindAllStringSubmatch(s, -1) {
		if len(m) >= 2 {
			val := strings.TrimSpace(m[1])
			if val != "" && !safeRedactionValue.MatchString(val) {
				return errors.New("payload rejected: matched plaintext authorization scheme token")
			}
		}
	}
	for _, m := range queryParamSecretRegexp.FindAllStringSubmatch(s, -1) {
		if len(m) >= 2 {
			val := strings.TrimSpace(m[1])
			if val != "" && !safeRedactionValue.MatchString(val) {
				return errors.New("payload rejected: matched credential query parameter")
			}
		}
	}
	for _, m := range kvSecretPattern.FindAllStringSubmatch(s, -1) {
		val := ""
		for _, g := range m[1:] {
			if g != "" {
				val = strings.TrimSpace(g)
				break
			}
		}
		if val != "" && !safeRedactionValue.MatchString(val) {
			return errors.New("payload rejected: matched plaintext secret assignment")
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
		if err := checkLen("finding.note", ev.Finding.Note, maxFindingNoteLen); err != nil {
			return err
		}
		for _, c := range ev.Finding.Categories {
			if err := checkLen("finding.categories[]", c, maxIDLen); err != nil {
				return err
			}
		}
		for _, tk := range ev.Finding.TaskKeys {
			if err := checkLen("finding.taskKeys[]", tk, maxURLLen); err != nil {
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
	return checkNoSecrets(string(raw))
}

// validateRawLedgerEventLine validates RAW JSON bytes against ledger-event.schema.json FIRST
// (preventing Go struct decoding from stripping unknown fields or zero-filling omitted required fields),
// then decodes into LedgerEvent and checks semantic & secret invariants.
func validateRawLedgerEventLine(loaded *LoadedFactory, rawLine []byte) (LedgerEvent, error) {
	if len(rawLine) > maxLedgerLineBytes {
		return LedgerEvent{}, fmt.Errorf("ledger line size %d exceeds max %d bytes", len(rawLine), maxLedgerLineBytes)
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
	if strings.TrimSpace(ev.ProjectID) == "" {
		return LedgerEvent{}, errors.New("missing projectId")
	}
	if _, err := parseTimestamp(ev.RecordedAt); err != nil {
		return LedgerEvent{}, errors.New("invalid recordedAt timestamp")
	}
	switch ev.Event {
	case "task_scored":
		if ev.Task == nil || strings.TrimSpace(ev.Task.RootThreadID) == "" || strings.TrimSpace(ev.Task.RunID) == "" {
			return LedgerEvent{}, errors.New("task_scored requires task.rootThreadId and task.runId")
		}
		if len(ev.Scores) == 0 {
			return LedgerEvent{}, errors.New("task_scored requires non-empty scores")
		}
	case "evidence_pending":
		if ev.Task == nil || strings.TrimSpace(ev.Task.RootThreadID) == "" || strings.TrimSpace(ev.Task.RunID) == "" {
			return LedgerEvent{}, errors.New("evidence_pending requires task.rootThreadId and task.runId")
		}
	case "finding_observed", "proposal_created", "pr_opened", "pr_merged", "pr_closed", "verification_completed", "finding_reopened":
		if ev.Finding == nil {
			return LedgerEvent{}, fmt.Errorf("%s requires finding payload", ev.Event)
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

	// Stream lines with bufio.Reader so even oversized corrupt lines are counted instead of crashing Scanner.
	var events []LedgerEvent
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
			}
			trimmed := bytes.TrimSpace(lineBytes)
			if len(trimmed) > 0 {
				ev, verr := validateRawLedgerEventLine(loaded, trimmed)
				if verr != nil {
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
			// Drain remainder of oversized line until '\n' or EOF.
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

// planLedgerAppend is shared by BOTH dry-run and real writes so validation, tail-line integrity,
// corrupt-ledger refusal, and intra-batch/cross-batch conflict detection are 100% identical (P1-04, P1-05).
func planLedgerAppend(existing []LedgerEvent, corrupt int, endsWithNewline bool, loaded *LoadedFactory, newEvents []LedgerEvent) (*appendPlan, error) {
	if !endsWithNewline {
		return nil, errors.New("events-v2.jsonl has an unterminated last line (possible truncated write); refusing to append to prevent silent event loss—quarantine or repair the trailing line first")
	}
	if corrupt > 0 {
		return nil, fmt.Errorf("events-v2.jsonl contains %d corrupt or schema-invalid line(s); refusing to append until repaired", corrupt)
	}

	existingByID := make(map[string]LedgerEvent, len(existing))
	merged := append([]LedgerEvent{}, existing...)
	for _, ev := range existing {
		existingByID[ev.EventID] = ev
	}

	plan := &appendPlan{}
	for _, ev := range newEvents {
		raw, err := validateLedgerEventStruct(loaded, ev)
		if err != nil {
			return nil, fmt.Errorf("event %s: %w", ev.EventID, err)
		}
		if prev, exists := existingByID[ev.EventID]; exists {
			if !eventsSemanticallyEqual(prev, ev) {
				return nil, fmt.Errorf("conflicting event already exists for eventId %s; pass --supersede or resolve conflicting duplicate source records", ev.EventID)
			}
			plan.effective = append(plan.effective, prev)
			continue
		}
		existingByID[ev.EventID] = ev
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

	// Post-append verification: guarantee newly written events are readable and uncorrupted.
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

func writeAtomicJSONLocked(root *os.Root, dir, name string, v any) error {
	if err := ensureNotSymlinkInRoot(root, name); err != nil {
		return err
	}
	raw, err := marshalJSONIndentNoEscape(v)
	if err != nil {
		return err
	}
	tmpName := fmt.Sprintf("%s.tmp.%d.%s", name, os.Getpid(), randomHex8())
	f, err := root.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, ledgerFilePerm)
	if err != nil {
		return fmt.Errorf("create temp file %s: %w", tmpName, err)
	}
	if err := f.Chmod(ledgerFilePerm); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmpName)
		return err
	}
	if err := ensureNotSymlinkInRoot(root, name); err != nil {
		_ = root.Remove(tmpName)
		return err
	}
	if err := os.Rename(filepath.Join(dir, tmpName), filepath.Join(dir, name)); err != nil {
		_ = root.Remove(tmpName)
		return err
	}
	return nil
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
		return LedgerScore{}, "", fmt.Errorf("label %q is not a valid frozen V1 label for scorer %q", dim.Label, slug)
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

	type refGroup struct {
		refType    string
		refURL     string
		categories map[string]bool
		taskKeys   map[string]bool
		recordedAt string
		recordedTm time.Time
	}
	refGroups := map[string]*refGroup{}
	addRef := func(groupKey, refType, refURL, ts string, tsTime time.Time, taskKey string, effScore, tqScore LedgerScore) {
		g, exists := refGroups[groupKey]
		if !exists {
			g = &refGroup{
				refType:    refType,
				refURL:     refURL,
				categories: map[string]bool{},
				taskKeys:   map[string]bool{},
				recordedAt: ts,
				recordedTm: tsTime,
			}
			refGroups[groupKey] = g
		}
		if tsTime.After(g.recordedTm) {
			g.recordedTm = tsTime
			g.recordedAt = ts
		}
		if !effScore.Passed && effScore.Applicable && effScore.Category != "" && effScore.Category != "pass" {
			g.categories[effScore.Category] = true
		}
		if !tqScore.Passed && tqScore.Applicable && tqScore.Category != "" && tqScore.Category != "pass" {
			g.categories[tqScore.Category] = true
		}
		g.taskKeys[taskKey] = true
	}

	lines := strings.Split(string(normalizeLF(rawV1)), "\n")
	sourceCount := 0
	for idx, rawLine := range lines {
		lineNum := idx + 1
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		// Reject plaintext secrets anywhere in raw V1 line BEFORE backup or event emission (P1-06).
		if serr := checkNoSecrets(line); serr != nil {
			parseErrs = append(parseErrs, fmt.Sprintf("line %d: %v (redact raw V1 record before migrating)", lineNum, serr))
			continue
		}
		var rec v1ScoreRecord
		if uerr := json.Unmarshal([]byte(line), &rec); uerr != nil {
			parseErrs = append(parseErrs, fmt.Sprintf("line %d: %v", lineNum, uerr))
			continue
		}
		if strings.TrimSpace(rec.ThreadID) == "" {
			parseErrs = append(parseErrs, fmt.Sprintf("line %d: missing required threadId", lineNum))
			continue
		}
		sourceCount++

		effScore, w1, err := buildFrozenV1Score("efficiency", rec.Efficiency)
		if err != nil {
			parseErrs = append(parseErrs, fmt.Sprintf("line %d (%s) efficiency: %v", lineNum, rec.ThreadID, err))
			continue
		}
		if w1 != "" {
			warnings = append(warnings, fmt.Sprintf("line %d (%s): %s", lineNum, rec.ThreadID, w1))
		}
		tqScore, w2, err := buildFrozenV1Score("test-quality", rec.TestQuality)
		if err != nil {
			parseErrs = append(parseErrs, fmt.Sprintf("line %d (%s) test-quality: %v", lineNum, rec.ThreadID, err))
			continue
		}
		if w2 != "" {
			warnings = append(warnings, fmt.Sprintf("line %d (%s): %s", lineNum, rec.ThreadID, w2))
		}

		ts := strings.TrimSpace(rec.Timestamp)
		tsTime, perr := parseTimestamp(ts)
		if perr != nil {
			parseErrs = append(parseErrs, fmt.Sprintf("line %d (%s): invalid RFC3339 timestamp", lineNum, rec.ThreadID))
			continue
		}
		evComplete := true
		runID := "legacy"
		canonThread := canonicalThreadID(rec.ThreadID)
		tKey := taskKeyFor(projectID, canonThread, runID)

		// Frozen historical eventId: strictly independent of current scorer.md version or rubric!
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
			parseErrs = append(parseErrs, fmt.Sprintf("line %d (%s): %v", lineNum, rec.ThreadID, verr))
			continue
		}
		events = append(events, ev)

		if rec.Resolved {
			u := strings.TrimSpace(rec.PRURL)
			if u != "" {
				rt := classifyRefURL(u)
				addRef("url:"+u, rt, u, ts, tsTime, tKey, effScore, tqScore)
			} else {
				addRef("legacy_no_ref", "legacy", "", ts, tsTime, tKey, effScore, tqScore)
			}
		}
	}

	if len(parseErrs) > 0 {
		return nil, sourceCount, warnings, fmt.Errorf("v1 migration validation failed (%d error(s)):\n  - %s", len(parseErrs), strings.Join(parseErrs, "\n  - "))
	}

	for _, gKey := range sortedKeys(refGroups) {
		entry := refGroups[gKey]
		cats := sortedKeys(entry.categories)
		tks := sortedKeys(entry.taskKeys)
		if len(cats) == 0 {
			continue
		}
		// Historical V1 PR URLs were marked resolved at PR creation time, so migrate PR refs as `pr_opened`
		// (pending live reconciliation via pull_request_read -> pr_merged / pr_closed), while landed commits
		// and legacy records migrate directly as `pr_merged` (monitoring).
		evType := "pr_merged"
		note := "migrated historical remediation commit"
		switch entry.refType {
		case "pr":
			evType = "pr_opened"
			note = "migrated V1 PR pending live merge/close reconciliation"
		case "legacy":
			note = "migrated historical resolved task without external ref"
		case "issue":
			note = "migrated historical remediation issue"
		}
		ev := LedgerEvent{
			SchemaVersion: 2,
			Event:         evType,
			EventID:       deterministicEventID("v1_migration", evType, projectID, gKey, strings.Join(cats, ",")),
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
			return nil, sourceCount, warnings, fmt.Errorf("migrated finding event %s: %w", gKey, verr)
		}
		events = append(events, ev)
	}
	return events, sourceCount, warnings, nil
}

func MigrateV1Ledger(loaded *LoadedFactory, ledgerDir, projectID string, dryRun bool) (*MigrationResult, error) {
	var rawV1 []byte
	var v1StateRaw []byte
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
		rawV1, ferr = readAllFile(f)
		_ = f.Close()
		if ferr != nil {
			return ferr
		}
		v1Found = true

		// P1-06: If state.json exists, it MUST be a regular non-symlink file (never silently ignore symlink errors!).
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

	events, sourceCount, warnings, err := prepareV1MigrationEvents(loaded, rawV1, projectID)
	if err != nil {
		return nil, err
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
		// Validate append plan BEFORE writing backup so a conflicting/corrupt ledger fails atomically.
		existing, corrupt, endsWithNL, rerr := readLedgerEventsFromRoot(root, loaded)
		if rerr != nil {
			return rerr
		}
		if _, perr := planLedgerAppend(existing, corrupt, endsWithNL, loaded, events); perr != nil {
			return perr
		}

		sum := sha256.Sum256(rawV1)
		res.BackupSHA256 = "sha256:" + hex.EncodeToString(sum[:])
		backupName := fmt.Sprintf("opengent-scores.v1.backup-%s.jsonl", hex.EncodeToString(sum[:4]))
		if err := ensureNotSymlinkInRoot(root, backupName); err != nil {
			return err
		}
		bf, berr := root.OpenFile(backupName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, ledgerFilePerm)
		if berr == nil {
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
		} else if errors.Is(berr, os.ErrExist) {
			// P1-04: Verify full SHA-256 and permissions of pre-existing backup before reusing it!
			ef, eerr := root.Open(backupName)
			if eerr != nil {
				return fmt.Errorf("open existing v1 backup: %w", eerr)
			}
			existingRaw, rerr2 := readAllFile(ef)
			_ = ef.Close()
			if rerr2 != nil {
				return fmt.Errorf("read existing v1 backup: %w", rerr2)
			}
			existingSum := sha256.Sum256(existingRaw)
			if existingSum != sum {
				return fmt.Errorf("existing v1 backup %s SHA-256 mismatch (possibly truncated or corrupted)", backupName)
			}
			if chmodF, cerr := root.OpenFile(backupName, os.O_RDWR, ledgerFilePerm); cerr == nil {
				_ = chmodF.Chmod(ledgerFilePerm)
				_ = chmodF.Close()
			}
		} else {
			return fmt.Errorf("create v1 backup: %w", berr)
		}
		res.BackupPath = filepath.Join(ledgerDir, backupName)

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
		if werr := writeAtomicJSONLocked(root, ledgerDir, stateV2Name, state); werr != nil {
			return werr
		}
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
	if strings.TrimSpace(in.ProjectID) == "" {
		return nil, nil, errors.New("projectId is required")
	}
	if strings.TrimSpace(in.RootThreadID) == "" || strings.TrimSpace(in.RunID) == "" {
		return nil, nil, errors.New("rootThreadId and runId are required")
	}
	canonThread := canonicalThreadID(in.RootThreadID)
	if strings.TrimSpace(in.Status) == "" {
		in.Status = "completed"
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

		// P1-01: Unconditionally enforce V1 legacy cutoff watermark (even when --supersede is set!).
		if cutoffStr, hasCutoff := curState.LegacyCutoffs[legacyCutoffKey(in.ProjectID, canonThread)]; hasCutoff {
			if finishedAtStr == "" {
				return fmt.Errorf("thread %s was migrated from V1 (legacy cutoff %s); provide taskFinishedAt strictly after cutoff to score a newer run", canonThread, cutoffStr)
			}
			cutoffTime, cerr := parseTimestamp(cutoffStr)
			if cerr == nil && !finishedAtTime.After(cutoffTime) {
				return fmt.Errorf("thread %s run %s finishedAt (%s) is at or before V1 legacy cutoff (%s); refusing to double-score historical V1 task", canonThread, in.RunID, finishedAtStr, cutoffStr)
			}
		}

		tKey := taskKeyFor(in.ProjectID, canonThread, in.RunID)

		if !evComplete {
			ev := LedgerEvent{
				SchemaVersion: 2,
				Event:         "evidence_pending",
				EventID:       deterministicEventID("live", "evidence_pending", in.ProjectID, canonThread, in.RunID),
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
				EvidenceComplete: &evComplete,
			}
			_, eff, aerr := appendLedgerEventsLocked(root, loaded, []LedgerEvent{ev})
			if aerr != nil {
				return aerr
			}
			storedEvent = eff[0]
			all, afterCorrupt, _, rerr2 := readLedgerEventsFromRoot(root, loaded)
			if rerr2 != nil {
				return rerr2
			}
			zero := 0
			state = ComputeLedgerState(loaded, all, afterCorrupt, in.ProjectID, &zero)
			return writeAtomicJSONLocked(root, ledgerDir, stateV2Name, state)
		}

		if len(in.Judgments) == 0 {
			return errors.New("judgments must contain at least one scorer entry")
		}

		scores := make(map[string]LedgerScore, len(in.Judgments))
		var digestParts []string
		for _, slug := range sortedKeys(in.Judgments) {
			sc, ok := loaded.Scorers[slug]
			if !ok {
				return fmt.Errorf("unknown scorer slug %q (not registered in .factory/scorers/)", slug)
			}
			scored, serr := buildValidatedScore(sc, in.Judgments[slug])
			if serr != nil {
				return fmt.Errorf("scorer %s: %w", slug, serr)
			}
			scores[slug] = scored
			digestParts = append(digestParts, slug+"="+scored.RubricDigest)
		}

		// Inspect existing task_scored events for this exact task key for per-scorer conflict detection,
		// strict --supersede prerequisite check, and rubric rollback handling (P1-01, P1-02).
		latestByScorer := map[string]LedgerScore{}
		var latestTaskEvent *LedgerEvent
		priorEventCount := 0
		existingIDs := map[string]bool{}
		for i := range existing {
			ex := existing[i]
			existingIDs[ex.EventID] = true
			if ex.Event == "task_scored" && ex.Task != nil && taskKeyFor(ex.ProjectID, ex.Task.RootThreadID, ex.Task.RunID) == tKey {
				priorEventCount++
				evCopy := ex
				latestTaskEvent = &evCopy
				for slug, sc := range ex.Scores {
					latestByScorer[slug] = sc
				}
			}
		}

		if in.Supersede && latestTaskEvent == nil {
			return fmt.Errorf("--supersede requires an existing task_scored event for task %s", tKey)
		}

		allIdentical := len(scores) > 0
		for slug, incoming := range scores {
			prev, hasPrev := latestByScorer[slug]
			if !hasPrev {
				allIdentical = false
				continue
			}
			if prev.RubricDigest == incoming.RubricDigest {
				if !scoreValuesEqual(prev, incoming) {
					allIdentical = false
					if !in.Supersede {
						return fmt.Errorf("conflicting score for task %s scorer %q under same rubricDigest %s; pass --supersede to record an explicit revision", tKey, slug, incoming.RubricDigest)
					}
				}
			} else {
				allIdentical = false
			}
		}
		if allIdentical && !in.Supersede && latestTaskEvent != nil {
			storedEvent = *latestTaskEvent
			one := 1
			state = ComputeLedgerState(loaded, existing, corrupt, in.ProjectID, &one)
			return writeAtomicJSONLocked(root, ledgerDir, stateV2Name, state)
		}

		if judgeDriver == "" && loaded.Manifest.XOpengent != nil {
			judgeDriver = loaded.Manifest.XOpengent.JudgeDriver
		}
		if judgeModel == "" && loaded.Manifest.ScorerDefaults != nil {
			judgeModel = loaded.Manifest.ScorerDefaults.Model
		}

		baseEventID := deterministicEventID("live", "task_scored", in.ProjectID, canonThread, in.RunID, strings.Join(digestParts, ","))
		eventID := baseEventID
		supersedesID := ""
		if in.Supersede || existingIDs[baseEventID] {
			// Either explicit --supersede OR rubric rollback A -> B -> A where baseEventID for A already existed earlier.
			if latestTaskEvent != nil {
				supersedesID = latestTaskEvent.EventID
			}
			eventID = deterministicEventID("live", "task_scored_rev", in.ProjectID, canonThread, in.RunID, strings.Join(digestParts, ","), fmt.Sprintf("rev-%d", priorEventCount+1))
		}

		ev := LedgerEvent{
			SchemaVersion:     2,
			Event:             "task_scored",
			EventID:           eventID,
			RecordedAt:        recordedAt,
			ProjectID:         in.ProjectID,
			Source:            "live",
			SupersedesEventID: supersedesID,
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
			Scores:           scores,
			Signals:          in.Signals,
			EvidenceComplete: &evComplete,
		}

		_, eff, aerr := appendLedgerEventsLocked(root, loaded, []LedgerEvent{ev})
		if aerr != nil {
			return aerr
		}
		storedEvent = eff[0]
		all, afterCorrupt, _, rerr2 := readLedgerEventsFromRoot(root, loaded)
		if rerr2 != nil {
			return rerr2
		}
		one := 1
		state = ComputeLedgerState(loaded, all, afterCorrupt, in.ProjectID, &one)
		return writeAtomicJSONLocked(root, ledgerDir, stateV2Name, state)
	})
	if err != nil {
		return nil, nil, err
	}
	return &storedEvent, &state, nil
}

func validateRefURLForFinding(event, refType, refURL string) error {
	// Always run secret scan BEFORE parsing/formatting so raw credentials are never echoed (P1-06).
	if err := checkNoSecrets(refURL); err != nil {
		return fmt.Errorf("finding refUrl: %w", err)
	}
	u := strings.TrimSpace(refURL)
	validateHTTPS := func(pattern *regexp.Regexp, kind string) error {
		parsed, err := url.Parse(u)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
			return fmt.Errorf("%s requires valid credential-free https %s URL", event, kind)
		}
		if !pattern.MatchString(parsed.Path) {
			return fmt.Errorf("%s requires valid %s URL path", event, kind)
		}
		return nil
	}

	switch event {
	case "pr_opened", "pr_closed":
		if refType != "pr" {
			return fmt.Errorf("%s requires refType=\"pr\" (got %q)", event, refType)
		}
		return validateHTTPS(pullPathRe, "PR")
	case "pr_merged":
		switch refType {
		case "pr":
			return validateHTTPS(pullPathRe, "PR")
		case "commit":
			return validateHTTPS(commitPathRe, "commit")
		case "legacy":
			return nil
		default:
			return fmt.Errorf("pr_merged requires refType in pr|commit|legacy (got %q)", refType)
		}
	case "finding_reopened", "verification_completed":
		if u != "" {
			if refType == "commit" {
				return validateHTTPS(commitPathRe, "commit")
			}
			return validateHTTPS(pullPathRe, "PR")
		}
	}
	return nil
}

func RecordFindingTransition(loaded *LoadedFactory, ledgerDir string, in FindingInput) (*LedgerEvent, *LedgerStateV2, error) {
	allowed := map[string]bool{
		"finding_observed": true, "proposal_created": true,
		"pr_opened": true, "pr_merged": true, "pr_closed": true,
		"verification_completed": true, "finding_reopened": true,
	}
	if !allowed[in.Event] {
		return nil, nil, fmt.Errorf("unsupported finding event %q", in.Event)
	}
	if strings.TrimSpace(in.ProjectID) == "" {
		return nil, nil, errors.New("projectId is required")
	}
	if err := checkNoSecrets(in.Finding.Note); err != nil {
		return nil, nil, fmt.Errorf("finding note: %w", err)
	}
	if err := checkNoSecrets(in.Finding.RefURL); err != nil {
		return nil, nil, fmt.Errorf("finding refUrl: %w", err)
	}
	ts := strings.TrimSpace(in.RecordedAt)
	if ts == "" {
		ts = time.Now().UTC().Format(time.RFC3339)
	}
	if _, err := parseTimestamp(ts); err != nil {
		return nil, nil, errors.New("invalid recordedAt timestamp (expected RFC3339)")
	}
	cats := append([]string{}, in.Finding.Categories...)
	if in.Finding.Category != "" && !slices.Contains(cats, in.Finding.Category) {
		cats = append(cats, in.Finding.Category)
	}
	slices.Sort(cats)
	if len(cats) == 0 {
		return nil, nil, errors.New("finding must specify category or categories")
	}
	findingCopy := in.Finding
	findingCopy.Categories = cats
	if findingCopy.RefType == "" && findingCopy.RefURL != "" {
		findingCopy.RefType = classifyRefURL(findingCopy.RefURL)
	}
	if err := validateRefURLForFinding(in.Event, findingCopy.RefType, findingCopy.RefURL); err != nil {
		return nil, nil, err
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

		// Build set of valid failed taskKeys per category for strict existence & ownership validation (P1-03).
		validTaskKeysByCat := map[string]map[string]bool{}
		for cat, fs := range curState.Findings {
			s := map[string]bool{}
			for _, tk := range fs.UniqueTaskKeys {
				s[tk] = true
			}
			validTaskKeysByCat[cat] = s
		}
		for _, tk := range findingCopy.TaskKeys {
			if !strings.HasPrefix(tk, in.ProjectID+"|") {
				return fmt.Errorf("taskKey %q does not belong to projectId %q", tk, in.ProjectID)
			}
			matchedAnyCat := false
			for _, cat := range cats {
				if validTaskKeysByCat[cat][tk] {
					matchedAnyCat = true
					break
				}
			}
			if !matchedAnyCat {
				return fmt.Errorf("taskKey %q is not an existing failed task for project %q and categories %v", tk, in.ProjectID, cats)
			}
		}

		// Validate state transition legality for every target category BEFORE writing (P1-03).
		for _, cat := range cats {
			fs, exists := curState.Findings[cat]
			curStatus := ""
			if exists {
				curStatus = fs.Status
			}
			switch in.Event {
			case "finding_observed":
				if curStatus == "pr_open" || curStatus == "monitoring" || curStatus == "verified" {
					return fmt.Errorf("category %q cannot transition to finding_observed from status %q", cat, curStatus)
				}
			case "proposal_created":
				if curStatus != "" && curStatus != "observed" && curStatus != "reopened" {
					return fmt.Errorf("category %q cannot transition to proposal_created from status %q", cat, curStatus)
				}
			case "pr_opened":
				if curStatus == "pr_open" && fs.ActiveRefURL != "" && fs.ActiveRefURL != findingCopy.RefURL {
					return fmt.Errorf("category %q already has an active open PR; close or merge it before opening another", cat)
				}
			case "pr_merged":
				if curStatus == "pr_open" && fs.ActiveRefURL != "" && fs.ActiveRefURL != findingCopy.RefURL {
					return fmt.Errorf("category %q has a different active open PR; cannot mark unrelated ref merged", cat)
				}
			case "pr_closed":
				if curStatus != "pr_open" {
					return fmt.Errorf("category %q cannot record pr_closed from status %q (must be pr_open)", cat, curStatus)
				}
				if fs.ActiveRefURL != findingCopy.RefURL {
					return fmt.Errorf("category %q active open PR does not match refUrl for pr_closed", cat)
				}
			case "verification_completed":
				if curStatus != "monitoring" {
					return fmt.Errorf("category %q cannot record verification_completed from status %q (must be monitoring after pr_merged)", cat, curStatus)
				}
				if findingCopy.RefURL != "" && fs.ActiveRefURL != "" && findingCopy.RefURL != fs.ActiveRefURL {
					return fmt.Errorf("category %q active monitoring ref does not match verification refUrl", cat)
				}
			case "finding_reopened":
				if curStatus != "monitoring" && curStatus != "verified" && curStatus != "pr_open" {
					return fmt.Errorf("category %q cannot record finding_reopened from status %q", cat, curStatus)
				}
				if findingCopy.RefURL != "" && fs.ActiveRefURL != "" && findingCopy.RefURL != fs.ActiveRefURL {
					return fmt.Errorf("category %q active ref does not match refUrl for finding_reopened", cat)
				}
			}
		}

		ev := LedgerEvent{
			SchemaVersion: 2,
			Event:         in.Event,
			EventID:       deterministicEventID("finding", in.Event, in.ProjectID, strings.Join(cats, ","), findingCopy.RefURL, ts),
			RecordedAt:    ts,
			ProjectID:     in.ProjectID,
			Source:        "live",
			Finding:       &findingCopy,
		}
		_, eff, aerr := appendLedgerEventsLocked(root, loaded, []LedgerEvent{ev})
		if aerr != nil {
			return aerr
		}
		storedEvent = eff[0]
		all, afterCorrupt, _, rerr2 := readLedgerEventsFromRoot(root, loaded)
		if rerr2 != nil {
			return rerr2
		}
		state = ComputeLedgerState(loaded, all, afterCorrupt, in.ProjectID, nil)
		return writeAtomicJSONLocked(root, ledgerDir, stateV2Name, state)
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

	filtered := make([]LedgerEvent, 0, len(events))
	projectSet := map[string]bool{}
	for _, ev := range events {
		if projectIDFilter != "" && ev.ProjectID != projectIDFilter {
			continue
		}
		filtered = append(filtered, ev)
		if ev.ProjectID != "" {
			projectSet[ev.ProjectID] = true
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
		key           string
		projectID     string
		rootThreadID  string
		runID         string
		appendOrder   int
		recordedAt    string
		finishedAt    string
		effectiveTime time.Time
		scores        map[string]LedgerScore
	}

	// Pass 1: Establish final effective scores per logical task, legacyCutoffs (time.Time), and evidencePending.
	tasksByKey := map[string]*taskEntry{}
	taskOrder := []string{}
	scoredThreads := map[string]string{}
	legacyCutoffs := map[string]string{}
	legacyCutoffTimes := map[string]time.Time{}
	evidencePending := map[string]bool{}

	for idx, ev := range filtered {
		switch ev.Event {
		case "evidence_pending":
			if ev.Task == nil {
				continue
			}
			tKey := taskKeyFor(ev.ProjectID, ev.Task.RootThreadID, ev.Task.RunID)
			evidencePending[tKey] = true
		case "task_scored":
			if ev.Task == nil {
				continue
			}
			canonThread := canonicalThreadID(ev.Task.RootThreadID)
			tKey := taskKeyFor(ev.ProjectID, canonThread, ev.Task.RunID)
			delete(evidencePending, tKey)

			recTime, _ := parseTimestamp(ev.RecordedAt)
			effTime := recTime
			if ev.Task.FinishedAt != "" {
				if ft, err := parseTimestamp(ev.Task.FinishedAt); err == nil {
					effTime = ft
				}
			}

			te, exists := tasksByKey[tKey]
			if !exists {
				te = &taskEntry{
					key:           tKey,
					projectID:     ev.ProjectID,
					rootThreadID:  canonThread,
					runID:         ev.Task.RunID,
					appendOrder:   idx,
					recordedAt:    ev.RecordedAt,
					finishedAt:    ev.Task.FinishedAt,
					effectiveTime: effTime,
					scores:        map[string]LedgerScore{},
				}
				tasksByKey[tKey] = te
				taskOrder = append(taskOrder, tKey)
			} else {
				te.recordedAt = ev.RecordedAt
				if ev.Task.FinishedAt != "" {
					te.finishedAt = ev.Task.FinishedAt
				}
				te.effectiveTime = effTime
			}
			scoredThreads[canonThread] = ev.Task.RunID
			if ev.Source == "v1_migration" {
				ck := legacyCutoffKey(ev.ProjectID, canonThread)
				if prevT, ok := legacyCutoffTimes[ck]; !ok || recTime.After(prevT) {
					legacyCutoffTimes[ck] = recTime
					legacyCutoffs[ck] = ev.RecordedAt
				}
			}
			for _, slug := range sortedKeys(ev.Scores) {
				te.scores[slug] = ev.Scores[slug]
			}
		}
	}

	// Build ScoredSnapshots strictly from CURRENT EFFECTIVE scores so rubric rollbacks A->B->A re-select properly (P1-02).
	scoredSnapshots := make(map[string][]string, len(tasksByKey))
	for _, tKey := range taskOrder {
		te := tasksByKey[tKey]
		snaps := make([]string, 0, len(te.scores))
		for _, slug := range sortedKeys(te.scores) {
			snaps = append(snaps, slug+":"+te.scores[slug].RubricDigest)
		}
		slices.Sort(snaps)
		scoredSnapshots[tKey] = snaps
	}

	// Pass 2: Build effective failed tasks per (projectId, category) AND replay finding events in strict
	// append order so implicit pr_opened / pr_merged NEVER swallow future tasks (P1-03).
	type causeKey struct {
		projectID string
		category  string
	}
	effectiveFailed := map[causeKey]map[string]time.Time{}
	taskCauses := map[string][]causeKey{}
	for _, tKey := range taskOrder {
		te := tasksByKey[tKey]
		for _, slug := range sortedKeys(te.scores) {
			sc := te.scores[slug]
			if !sc.Passed && sc.Applicable {
				cat := sc.Category
				if cat == "" || cat == "pass" {
					cat = slug + ":" + sc.Label
				}
				ck := causeKey{projectID: te.projectID, category: cat}
				if effectiveFailed[ck] == nil {
					effectiveFailed[ck] = map[string]time.Time{}
				}
				if _, already := effectiveFailed[ck][tKey]; !already {
					effectiveFailed[ck][tKey] = te.effectiveTime
					taskCauses[tKey] = append(taskCauses[tKey], ck)
				}
			}
		}
	}

	type causeTracker struct {
		projectID        string
		category         string
		status           string
		activeRefType    string
		activeRefURL     string
		monitoringSince  time.Time
		hasMonitoring    bool
		failedTasks      map[string]time.Time       // final effective failed tasks for this cause
		seenFailedSoFar  map[string]bool            // tasks observed up to current event index
		coveredByRef     map[string]map[string]bool // refKey -> set of taskKeys covered at event time
		lastTransitionAt string
	}
	causes := map[causeKey]*causeTracker{}
	ensureCause := func(proj, cat string) *causeTracker {
		ck := causeKey{projectID: proj, category: cat}
		c, ok := causes[ck]
		if !ok {
			ft := map[string]time.Time{}
			for tk, tm := range effectiveFailed[ck] {
				ft[tk] = tm
			}
			c = &causeTracker{
				projectID:       proj,
				category:        cat,
				status:          "observed",
				failedTasks:     ft,
				seenFailedSoFar: map[string]bool{},
				coveredByRef:    map[string]map[string]bool{},
			}
			causes[ck] = c
		}
		return c
	}
	// Ensure every effective failed cause exists even before any finding events.
	for ck := range effectiveFailed {
		ensureCause(ck.projectID, ck.category)
	}

	lastImprovementRef := ""
	for _, ev := range filtered {
		evTime, _ := parseTimestamp(ev.RecordedAt)
		if ev.Event == "task_scored" && ev.Task != nil {
			tKey := taskKeyFor(ev.ProjectID, ev.Task.RootThreadID, ev.Task.RunID)
			for _, ck := range taskCauses[tKey] {
				ct := ensureCause(ck.projectID, ck.category)
				ct.seenFailedSoFar[tKey] = true
			}
			continue
		}
		if ev.Finding == nil {
			continue
		}
		switch ev.Event {
		case "finding_observed", "proposal_created", "pr_opened", "pr_merged", "pr_closed", "verification_completed", "finding_reopened":
		default:
			continue
		}
		cats := append([]string{}, ev.Finding.Categories...)
		if ev.Finding.Category != "" && !slices.Contains(cats, ev.Finding.Category) {
			cats = append(cats, ev.Finding.Category)
		}
		if ev.Finding.RefURL != "" && (ev.Event == "pr_opened" || ev.Event == "pr_merged") {
			lastImprovementRef = ev.Finding.RefURL
		}
		for _, cat := range cats {
			ct := ensureCause(ev.ProjectID, cat)
			switch ev.Event {
			case "finding_observed":
				if ct.status == "" {
					ct.status = "observed"
				}
				ct.lastTransitionAt = ev.RecordedAt
			case "proposal_created":
				if ct.status == "observed" || ct.status == "reopened" {
					ct.status = "proposed"
					ct.lastTransitionAt = ev.RecordedAt
				}
			case "pr_opened":
				if ev.Finding.RefURL == "" {
					continue
				}
				if ct.status == "pr_open" && ct.activeRefURL != "" && ct.activeRefURL != ev.Finding.RefURL {
					continue
				}
				ct.status = "pr_open"
				ct.activeRefType = ev.Finding.RefType
				ct.activeRefURL = ev.Finding.RefURL
				ct.lastTransitionAt = ev.RecordedAt
				cov := ct.coveredByRef[ev.Finding.RefURL]
				if cov == nil {
					cov = map[string]bool{}
					ct.coveredByRef[ev.Finding.RefURL] = cov
				}
				if len(ev.Finding.TaskKeys) > 0 {
					for _, tk := range ev.Finding.TaskKeys {
						if _, ok := ct.failedTasks[tk]; ok {
							cov[tk] = true
						}
					}
				} else {
					// Freeze coverage STRICTLY to failed tasks already observed at or before this event!
					for tk := range ct.seenFailedSoFar {
						cov[tk] = true
					}
				}
			case "pr_merged":
				refKey := ev.Finding.RefURL
				if refKey == "" {
					refKey = "legacy:" + ev.EventID
				}
				if ct.status == "pr_open" && ct.activeRefURL != "" && ev.Finding.RefURL != "" && ct.activeRefURL != ev.Finding.RefURL {
					continue
				}
				ct.status = "monitoring"
				ct.activeRefType = ev.Finding.RefType
				ct.activeRefURL = ev.Finding.RefURL
				ct.monitoringSince = evTime
				ct.hasMonitoring = true
				ct.lastTransitionAt = ev.RecordedAt
				cov := ct.coveredByRef[refKey]
				if cov == nil {
					cov = map[string]bool{}
					ct.coveredByRef[refKey] = cov
				}
				if len(ev.Finding.TaskKeys) > 0 {
					for _, tk := range ev.Finding.TaskKeys {
						if _, ok := ct.failedTasks[tk]; ok {
							cov[tk] = true
						}
					}
				} else {
					for tk := range ct.seenFailedSoFar {
						cov[tk] = true
					}
				}
			case "pr_closed":
				if ct.status != "pr_open" || ct.activeRefURL != ev.Finding.RefURL {
					continue
				}
				delete(ct.coveredByRef, ev.Finding.RefURL)
				ct.activeRefType = ""
				ct.activeRefURL = ""
				ct.lastTransitionAt = ev.RecordedAt
				ct.status = "reopened"
			case "verification_completed":
				if ct.status != "monitoring" {
					continue
				}
				if ev.Finding.RefURL != "" && ct.activeRefURL != "" && ev.Finding.RefURL != ct.activeRefURL {
					continue
				}
				ct.status = "verified"
				ct.lastTransitionAt = ev.RecordedAt
			case "finding_reopened":
				if ct.status != "monitoring" && ct.status != "verified" && ct.status != "pr_open" {
					continue
				}
				if ev.Finding.RefURL != "" && ct.activeRefURL != "" && ev.Finding.RefURL != ct.activeRefURL {
					continue
				}
				// Release coverage of the reopened ref if explicitly referenced or currently active!
				targetRef := ev.Finding.RefURL
				if targetRef == "" {
					targetRef = ct.activeRefURL
				}
				if targetRef != "" {
					delete(ct.coveredByRef, targetRef)
				}
				ct.status = "reopened"
				ct.activeRefType = ""
				ct.activeRefURL = ""
				ct.hasMonitoring = false
				ct.lastTransitionAt = ev.RecordedAt
			}
		}
	}

	// P2-03: Sort tasks chronologically by effectiveTime (finishedAt fallback recordedAt, tie-break appendOrder)
	// so newest-first ingestion NEVER inverts Previous vs Latest trend windows!
	ordered := make([]*taskEntry, 0, len(taskOrder))
	for _, k := range taskOrder {
		ordered = append(ordered, tasksByKey[k])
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

	wSize := cfg.WindowSize
	if wSize <= 0 {
		wSize = 20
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
		dk := ct.category
		if multiProject {
			dk = ct.projectID + ":" + ct.category
		}
		causeList = append(causeList, sortedCause{displayKey: dk, ct: ct})
	}
	slices.SortFunc(causeList, func(a, b sortedCause) int {
		return strings.Compare(a.displayKey, b.displayKey)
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
		for _, taskSet := range ct.coveredByRef {
			for tk := range taskSet {
				coveredUnion[tk] = true
			}
		}

		var unresolvedForCause []string
		hasPostMergeRecurrence := false
		for tk, taskTm := range ct.failedTasks {
			if !coveredUnion[tk] {
				unresolvedForCause = append(unresolvedForCause, tk)
				if ct.hasMonitoring && taskTm.After(ct.monitoringSince) {
					hasPostMergeRecurrence = true
				}
			}
		}
		slices.Sort(unresolvedForCause)

		// Any uncovered failure strictly AFTER pr_merged (parsed time.Time!) reopens monitoring/verified!
		if (ct.status == "monitoring" || ct.status == "verified") && hasPostMergeRecurrence {
			ct.status = "reopened"
		}

		fs := FindingState{
			ProjectID:        ct.projectID,
			Category:         ct.category,
			Status:           ct.status,
			UniqueTaskKeys:   sortedKeys(ct.failedTasks),
			UnresolvedCount:  len(unresolvedForCause),
			ActiveRefType:    ct.activeRefType,
			ActiveRefURL:     ct.activeRefURL,
			LastTransitionAt: ct.lastTransitionAt,
		}
		findings[item.displayKey] = fs

		if ct.status == "pr_open" {
			coveredActive = append(coveredActive, item.displayKey)
			continue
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

	// Default-closed proposal authorization (P1-05, P1-08): requires healthy ledger, concrete project,
	// propose-pr mode, threshold met, AND explicit positive newTasksInCycle > 0!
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

	return LedgerStateV2{
		SchemaVersion:    2,
		RebuiltAt:        time.Now().UTC().Format(time.RFC3339),
		ProjectID:        projectID,
		TotalEvents:      len(filtered),
		CorruptLines:     corruptLines,
		TotalTasksScored: len(ordered),
		EvidencePending:  sortedKeys(evidencePending),
		LegacyCutoffs:    legacyCutoffs,
		ScoredSnapshots:  scoredSnapshots,
		ScoredThreads:    scoredThreads,
		Metrics:          aggregateMetrics(ordered),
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

// Candidate selection from merged T3 thread_list output (P1-01, P1-09).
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
}

type T3ThreadListInput struct {
	ProjectID       string             `json:"projectId,omitempty"`
	CurrentThreadID string             `json:"currentThreadId,omitempty"`
	Threads         *[]T3ThreadSummary `json:"threads"`
}

type CandidateDecision struct {
	RootThreadID           string `json:"rootThreadId"`
	RawThreadID            string `json:"rawThreadId"`
	RunID                  string `json:"runId"`
	Status                 string `json:"status"`
	FinishedAt             string `json:"finishedAt,omitempty"`
	NeedsRunTimestampCheck bool   `json:"needsRunTimestampCheck,omitempty"`
	Title                  string `json:"title,omitempty"`
	Link                   string `json:"link,omitempty"`
	Reason                 string `json:"reason,omitempty"`
}

type CandidateSelectionResult struct {
	ProjectID       string              `json:"projectId,omitempty"`
	BatchSize       int                 `json:"batchSize"`
	TotalInput      int                 `json:"totalInput"`
	SelectedCount   int                 `json:"selectedCount"`
	DeferredCount   int                 `json:"deferredCount"`
	SkippedCount    int                 `json:"skippedCount"`
	Selected        []CandidateDecision `json:"selected"`
	Skipped         []CandidateDecision `json:"skipped,omitempty"`
	RequiredScorers []string            `json:"requiredScorers"`
}

func SelectCandidates(loaded *LoadedFactory, state LedgerStateV2, list T3ThreadListInput, projectIDFilter, excludeThreadID string) (CandidateSelectionResult, error) {
	if list.Threads == nil {
		return CandidateSelectionResult{}, errors.New("invalid threads JSON: missing required 'threads' array")
	}
	if projectIDFilter == "" {
		projectIDFilter = strings.TrimSpace(list.ProjectID)
	}
	if excludeThreadID == "" {
		excludeThreadID = strings.TrimSpace(list.CurrentThreadID)
	}
	threads := *list.Threads

	batchSize := 20
	allowedStatuses := map[string]bool{"completed": true, "failed": true, "interrupted": true}
	if loaded != nil && loaded.Manifest.XOpengent != nil {
		if loaded.Manifest.XOpengent.SelfImprovement.BatchSize > 0 {
			batchSize = loaded.Manifest.XOpengent.SelfImprovement.BatchSize
		}
		if len(loaded.Manifest.XOpengent.SelfImprovement.Statuses) > 0 {
			allowedStatuses = map[string]bool{}
			for _, s := range loaded.Manifest.XOpengent.SelfImprovement.Statuses {
				allowedStatuses[s] = true
			}
		}
	}

	var selfMarkers []string
	var selfTaskID string
	if loaded != nil {
		if auto, ok := loaded.Automations["self-improvement"]; ok && auto.XOpengent != nil {
			selfMarkers = auto.XOpengent.SelfExcludeMarkers
			selfTaskID = auto.XOpengent.ScheduledTaskID
		}
	}

	requiredSnaps := []string{}
	requiredScorers := []string{}
	if loaded != nil {
		for _, slug := range sortedKeys(loaded.Scorers) {
			requiredScorers = append(requiredScorers, slug)
			requiredSnaps = append(requiredSnaps, slug+":"+loaded.Scorers[slug].RubricDigest)
		}
	}

	excludeCanon := canonicalThreadID(excludeThreadID)
	res := CandidateSelectionResult{
		ProjectID:       projectIDFilter,
		BatchSize:       batchSize,
		TotalInput:      len(threads),
		RequiredScorers: requiredScorers,
	}

	seenInInput := map[string]bool{}
	for _, th := range threads {
		rawID := strings.TrimSpace(th.ThreadID)
		if rawID == "" {
			rawID = strings.TrimSpace(th.ID)
		}
		canonID := canonicalThreadID(rawID)
		runID := strings.TrimSpace(th.LatestRunID)
		if runID == "" {
			runID = strings.TrimSpace(th.LastRunID)
		}
		if runID == "" {
			runID = "latest"
		}
		// Prefer explicit run completion timestamps over updatedAt (P1-01).
		finishedAt := strings.TrimSpace(th.LastRunCompletedAt)
		usedUpdatedAtFallback := false
		if finishedAt == "" {
			finishedAt = strings.TrimSpace(th.CompletedAt)
		}
		if finishedAt == "" {
			finishedAt = strings.TrimSpace(th.LastCompletedAt)
		}
		if finishedAt == "" {
			finishedAt = strings.TrimSpace(th.UpdatedAt)
			usedUpdatedAtFallback = true
		}
		proj := strings.TrimSpace(th.ProjectID)
		if proj == "" {
			proj = projectIDFilter
		}

		base := CandidateDecision{
			RootThreadID: canonID,
			RawThreadID:  rawID,
			RunID:        runID,
			Status:       th.Status,
			FinishedAt:   finishedAt,
			Title:        th.Title,
			Link:         th.Link,
		}

		skip := func(reason string) {
			base.Reason = reason
			res.Skipped = append(res.Skipped, base)
		}

		if projectIDFilter != "" && th.ProjectID != "" && th.ProjectID != projectIDFilter {
			skip("different_project")
			continue
		}
		if !allowedStatuses[th.Status] {
			skip("status_not_terminal:" + th.Status)
			continue
		}
		if excludeCanon != "" && canonID == excludeCanon {
			skip("current_thread")
			continue
		}
		if selfTaskID != "" && th.ScheduledTaskID == selfTaskID {
			skip("self_improvement_scheduled_task")
			continue
		}
		matchedMarker := false
		for _, m := range selfMarkers {
			if m != "" && strings.Contains(th.Title, m) {
				matchedMarker = true
				break
			}
		}
		if matchedMarker {
			skip("self_exclude_marker")
			continue
		}

		tKey := taskKeyFor(proj, canonID, runID)
		if seenInInput[tKey] {
			skip("duplicate_in_input")
			continue
		}
		seenInInput[tKey] = true

		// Check V1 legacy watermark cutoff (parsed time.Time!).
		if cutoffStr, hasCutoff := state.LegacyCutoffs[legacyCutoffKey(proj, canonID)]; hasCutoff {
			if finishedAt == "" {
				skip("covered_by_v1_legacy_no_timestamp")
				continue
			}
			ft, err1 := parseTimestamp(finishedAt)
			ct, err2 := parseTimestamp(cutoffStr)
			if err1 != nil || err2 != nil || !ft.After(ct) {
				skip("covered_by_v1_legacy_cutoff:" + cutoffStr)
				continue
			}
			// Flag threads whose cutoff comparison fell back to updatedAt so judge verifies recentRuns[].completedAt!
			if usedUpdatedAtFallback {
				base.NeedsRunTimestampCheck = true
			}
		}

		// Check if current effective scores already cover all active scorer rubric digests.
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

		if len(res.Selected) >= batchSize {
			res.DeferredCount++
			skip("deferred_batch_limit")
			continue
		}
		res.Selected = append(res.Selected, base)
	}

	res.SelectedCount = len(res.Selected)
	res.SkippedCount = len(res.Skipped)
	return res, nil
}

func buildValidatedScore(sc *ScorerDef, item JudgeScoreItem) (LedgerScore, error) {
	var matched *ScorerLabel
	for i := range sc.Labels {
		if sc.Labels[i].Value == item.Label {
			matched = &sc.Labels[i]
			break
		}
	}
	if matched == nil {
		return LedgerScore{}, fmt.Errorf("label %q is not defined in scorer %q", item.Label, sc.Slug)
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
