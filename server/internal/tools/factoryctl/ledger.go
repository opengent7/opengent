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
	"math"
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

	maxSummaryLen     = 600
	maxEvidenceRefLen = 300
	maxFindingNoteLen = 400
)

var (
	hardSecretPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{12,}`),
		regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{16,}|sk-ant-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[baprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|ASIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{20,})\b`),
		regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`),
		regexp.MustCompile(`(?i)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
		regexp.MustCompile(`(?i)https?://[^/\s:@]+:[^/\s@]+@`),
	}
	kvSecretPattern        = regexp.MustCompile(`(?i)(?:["']?(?:api[_-]?key|access[_-]?token|refresh[_-]?token|secret[_-]?key|client[_-]?secret|password|passwd|private[_-]?key|secret|token)["']?)\s*[:=]\s*["']?([^\s"',;}{]{6,})["']?`)
	queryParamSecretRegexp = regexp.MustCompile(`(?i)[?&](?:access_token|api_key|apikey|token|secret|password|sig|signature|auth)=([^&\s"'<>]{6,})`)
	safeRedactionValue     = regexp.MustCompile(`(?i)^(?:\*{3,}|x{4,}|redacted|\[redacted\]|<redacted>|<secret>|<token>|\$\{[A-Z0-9_]+\})$`)
	threadProjectPrefixRe  = regexp.MustCompile(`^thread:project:[^:]+:(.+)$`)
)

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
	Label    string  `json:"label"`
	Score    float64 `json:"score"`
	Category string  `json:"category"`
	Reason   string  `json:"reason"`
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
	for _, m := range queryParamSecretRegexp.FindAllStringSubmatch(s, -1) {
		if len(m) >= 2 && !safeRedactionValue.MatchString(strings.TrimSpace(m[1])) {
			return errors.New("payload rejected: matched credential query parameter")
		}
	}
	for _, m := range kvSecretPattern.FindAllStringSubmatch(s, -1) {
		if len(m) >= 2 && !safeRedactionValue.MatchString(strings.TrimSpace(m[1])) {
			return errors.New("payload rejected: matched plaintext secret assignment")
		}
	}
	return nil
}

func checkEventNoSecretsAndBounds(ev LedgerEvent) error {
	fields := []string{ev.ProjectID, ev.EventID, ev.SupersedesEventID}
	if ev.Task != nil {
		fields = append(fields, ev.Task.RootThreadID, ev.Task.RunID, ev.Task.Kind, ev.Task.Status)
	}
	if ev.Factory != nil {
		fields = append(fields, ev.Factory.Revision, ev.Factory.Digest, ev.Factory.JudgeDriver, ev.Factory.JudgeModel)
	}
	for slug, sc := range ev.Scores {
		if len(sc.Summary) > maxSummaryLen {
			return fmt.Errorf("scorer %s summary exceeds max length %d", slug, maxSummaryLen)
		}
		fields = append(fields, sc.Label, sc.Category, sc.Summary)
		for _, ref := range sc.EvidenceRefs {
			if len(ref) > maxEvidenceRefLen {
				return fmt.Errorf("scorer %s evidenceRef exceeds max length %d", slug, maxEvidenceRefLen)
			}
			fields = append(fields, ref)
		}
	}
	if ev.Finding != nil {
		if len(ev.Finding.Note) > maxFindingNoteLen {
			return fmt.Errorf("finding note exceeds max length %d", maxFindingNoteLen)
		}
		fields = append(fields, ev.Finding.Category, ev.Finding.RefType, ev.Finding.RefURL, ev.Finding.Note)
		fields = append(fields, ev.Finding.Categories...)
		fields = append(fields, ev.Finding.TaskKeys...)
	}
	for _, f := range fields {
		if err := checkNoSecrets(f); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	return checkNoSecrets(string(raw))
}

func validateLedgerEventContract(loaded *LoadedFactory, ev LedgerEvent) error {
	if ev.SchemaVersion != 2 {
		return fmt.Errorf("unsupported schemaVersion %d", ev.SchemaVersion)
	}
	if strings.TrimSpace(ev.EventID) == "" || len(ev.EventID) < 8 {
		return errors.New("missing or too-short eventId")
	}
	if strings.TrimSpace(ev.ProjectID) == "" {
		return errors.New("missing projectId")
	}
	if _, err := time.Parse(time.RFC3339, ev.RecordedAt); err != nil {
		return fmt.Errorf("invalid recordedAt %q: %w", ev.RecordedAt, err)
	}
	switch ev.Event {
	case "task_scored":
		if ev.Task == nil || strings.TrimSpace(ev.Task.RootThreadID) == "" || strings.TrimSpace(ev.Task.RunID) == "" {
			return errors.New("task_scored requires task.rootThreadId and task.runId")
		}
		if len(ev.Scores) == 0 {
			return errors.New("task_scored requires non-empty scores")
		}
	case "evidence_pending":
		if ev.Task == nil || strings.TrimSpace(ev.Task.RootThreadID) == "" || strings.TrimSpace(ev.Task.RunID) == "" {
			return errors.New("evidence_pending requires task.rootThreadId and task.runId")
		}
	case "finding_observed", "proposal_created", "pr_opened", "pr_merged", "pr_closed", "verification_completed", "finding_reopened":
		if ev.Finding == nil {
			return fmt.Errorf("%s requires finding payload", ev.Event)
		}
	default:
		return fmt.Errorf("unknown ledger event type %q", ev.Event)
	}
	if err := checkEventNoSecretsAndBounds(ev); err != nil {
		return err
	}
	if loaded != nil && loaded.Schemas != nil && loaded.Schemas.ledgerEvent != nil {
		raw, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		var obj any
		if err := json.Unmarshal(raw, &obj); err != nil {
			return err
		}
		if err := validateAgainstSchema(loaded.Schemas.ledgerEvent, obj, "ledger-event"); err != nil {
			return err
		}
	}
	return nil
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

	raw, err := readAllFile(f)
	if err != nil {
		return nil, 0, false, fmt.Errorf("read %s: %w", eventsV2Name, err)
	}
	endsWithNewline := len(raw) == 0 || raw[len(raw)-1] == '\n'

	var events []LedgerEvent
	corrupt := 0
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev LedgerEvent
		if uerr := json.Unmarshal([]byte(line), &ev); uerr != nil {
			corrupt++
			continue
		}
		if verr := validateLedgerEventContract(loaded, ev); verr != nil {
			corrupt++
			continue
		}
		events = append(events, ev)
	}
	if err := scanner.Err(); err != nil {
		return nil, corrupt, endsWithNewline, fmt.Errorf("scan %s: %w", eventsV2Name, err)
	}
	return events, corrupt, endsWithNewline, nil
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
		raw, _ := json.Marshal(e)
		return string(raw)
	}
	return norm(a) == norm(b)
}

func appendLedgerEventsLocked(root *os.Root, loaded *LoadedFactory, newEvents []LedgerEvent) (int, []LedgerEvent, error) {
	existing, corrupt, endsWithNewline, err := readLedgerEventsFromRoot(root, loaded)
	if err != nil {
		return 0, nil, err
	}
	if !endsWithNewline {
		return 0, nil, errors.New("events-v2.jsonl has an unterminated last line (possible truncated write); refusing to append to prevent silent event loss—quarantine or repair the trailing line first")
	}
	if corrupt > 0 {
		return 0, nil, fmt.Errorf("events-v2.jsonl contains %d corrupt or schema-invalid line(s); refusing to append until repaired", corrupt)
	}

	existingByID := make(map[string]LedgerEvent, len(existing))
	for _, ev := range existing {
		existingByID[ev.EventID] = ev
	}

	var toWrite [][]byte
	var effective []LedgerEvent
	var writtenIDs []string
	for _, ev := range newEvents {
		if err := validateLedgerEventContract(loaded, ev); err != nil {
			return 0, nil, fmt.Errorf("event %s: %w", ev.EventID, err)
		}
		if prev, exists := existingByID[ev.EventID]; exists {
			if !eventsSemanticallyEqual(prev, ev) {
				return 0, nil, fmt.Errorf("conflicting event already exists for eventId %s (same task and rubric); set supersede=true or bump rubric version to record a revision", ev.EventID)
			}
			effective = append(effective, prev)
			continue
		}
		raw, merr := json.Marshal(ev)
		if merr != nil {
			return 0, nil, fmt.Errorf("marshal event %s: %w", ev.EventID, merr)
		}
		existingByID[ev.EventID] = ev
		toWrite = append(toWrite, raw)
		writtenIDs = append(writtenIDs, ev.EventID)
		effective = append(effective, ev)
	}
	if len(toWrite) == 0 {
		return 0, effective, nil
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
	for _, line := range toWrite {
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
	for _, id := range writtenIDs {
		if !afterSet[id] {
			return 0, nil, fmt.Errorf("post-append verification failed: event %s missing after write", id)
		}
	}
	return len(toWrite), effective, nil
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
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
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

func prepareV1MigrationEvents(loaded *LoadedFactory, rawV1 []byte, projectID string) ([]LedgerEvent, int, []string, error) {
	effScorer := loaded.Scorers["efficiency"]
	tqScorer := loaded.Scorers["test-quality"]
	if effScorer == nil || tqScorer == nil {
		return nil, 0, nil, errors.New("factory must define both 'efficiency' and 'test-quality' scorers for v1 migration")
	}

	var events []LedgerEvent
	var warnings []string
	var parseErrs []string

	type refGroup struct {
		refType    string
		refURL     string
		categories map[string]bool
		taskKeys   map[string]bool
		recordedAt string
	}
	refGroups := map[string]*refGroup{}
	addRef := func(groupKey, refType, refURL, ts, taskKey string, effScore, tqScore LedgerScore) {
		g, exists := refGroups[groupKey]
		if !exists {
			g = &refGroup{
				refType:    refType,
				refURL:     refURL,
				categories: map[string]bool{},
				taskKeys:   map[string]bool{},
				recordedAt: ts,
			}
			refGroups[groupKey] = g
		}
		if ts > g.recordedAt {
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

		effScore, w1, err := buildFrozenV1Score(effScorer, rec.Efficiency)
		if err != nil {
			parseErrs = append(parseErrs, fmt.Sprintf("line %d (%s) efficiency: %v", lineNum, rec.ThreadID, err))
			continue
		}
		if w1 != "" {
			warnings = append(warnings, fmt.Sprintf("line %d (%s): %s", lineNum, rec.ThreadID, w1))
		}
		tqScore, w2, err := buildFrozenV1Score(tqScorer, rec.TestQuality)
		if err != nil {
			parseErrs = append(parseErrs, fmt.Sprintf("line %d (%s) test-quality: %v", lineNum, rec.ThreadID, err))
			continue
		}
		if w2 != "" {
			warnings = append(warnings, fmt.Sprintf("line %d (%s): %s", lineNum, rec.ThreadID, w2))
		}

		ts := strings.TrimSpace(rec.Timestamp)
		if _, perr := time.Parse(time.RFC3339, ts); perr != nil {
			parseErrs = append(parseErrs, fmt.Sprintf("line %d (%s): invalid RFC3339 timestamp %q", lineNum, rec.ThreadID, rec.Timestamp))
			continue
		}
		evComplete := true
		runID := "legacy"
		canonThread := canonicalThreadID(rec.ThreadID)
		tKey := taskKeyFor(projectID, canonThread, runID)

		// Frozen historical eventId: independent of future scorer.md rubric changes.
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
		if verr := validateLedgerEventContract(loaded, ev); verr != nil {
			parseErrs = append(parseErrs, fmt.Sprintf("line %d (%s): %v", lineNum, rec.ThreadID, verr))
			continue
		}
		events = append(events, ev)

		if rec.Resolved {
			u := strings.TrimSpace(rec.PRURL)
			if u != "" {
				if serr := checkNoSecrets(u); serr != nil {
					parseErrs = append(parseErrs, fmt.Sprintf("line %d (%s) prUrl: %v", lineNum, rec.ThreadID, serr))
					continue
				}
				addRef("url:"+u, classifyRefURL(u), u, ts, tKey, effScore, tqScore)
			} else {
				addRef("legacy_no_ref", "legacy", "", ts, tKey, effScore, tqScore)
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
		note := "migrated historical remediation PR"
		switch entry.refType {
		case "commit":
			note = "migrated historical remediation commit"
		case "legacy":
			note = "migrated historical resolved task without external ref"
		case "issue":
			note = "migrated historical remediation issue"
		}
		ev := LedgerEvent{
			SchemaVersion: 2,
			Event:         "pr_merged",
			EventID:       deterministicEventID("v1_migration", "pr_merged", projectID, gKey, strings.Join(cats, ",")),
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
		if verr := validateLedgerEventContract(loaded, ev); verr != nil {
			return nil, sourceCount, warnings, fmt.Errorf("migrated finding event %s: %w", gKey, verr)
		}
		events = append(events, ev)
	}
	return events, sourceCount, warnings, nil
}

func buildFrozenV1Score(sc *ScorerDef, dim v1Dim) (LedgerScore, string, error) {
	var matched *ScorerLabel
	for i := range sc.Labels {
		if sc.Labels[i].Value == dim.Label {
			matched = &sc.Labels[i]
			break
		}
	}
	if matched == nil {
		return LedgerScore{}, "", fmt.Errorf("label %q is not defined in scorer %q", dim.Label, sc.Slug)
	}
	score := dim.Score
	if score < 0 || score > 1 {
		return LedgerScore{}, "", fmt.Errorf("historical score %.3f out of range [0,1]", score)
	}
	warning := ""
	if math.Abs(score-matched.Score) > 1e-6 {
		warning = fmt.Sprintf("%s historical score %.2f differs from current label %q score %.2f; preserving historical score", sc.Slug, score, matched.Value, matched.Score)
	}
	applicable := true
	version := 1
	if sc.XOpengent != nil {
		if sc.XOpengent.Version > 0 {
			version = sc.XOpengent.Version
		}
		if slices.Contains(sc.XOpengent.ExcludeFromApplicable, matched.Value) {
			applicable = false
		}
	}
	passed := score >= sc.PassingScore
	cat := fallbackCategory(dim.Category, matched.Value)
	return LedgerScore{
		Version:      version,
		RubricDigest: "v1-legacy-frozen:" + sc.Slug,
		Label:        matched.Value,
		Score:        score,
		PassingScore: sc.PassingScore,
		Passed:       passed,
		Applicable:   applicable,
		Category:     cat,
	}, warning, nil
}

func MigrateV1Ledger(loaded *LoadedFactory, ledgerDir, projectID string, dryRun bool) (*MigrationResult, error) {
	// Fresh machine / no V1 ledger: succeed cleanly as no-op!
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
		if err := ensureNotSymlinkInRoot(root, v1StateName); err == nil {
			if sf, serr := root.Open(v1StateName); serr == nil {
				v1StateRaw, _ = readAllFile(sf)
				_ = sf.Close()
			}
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
		if json.Unmarshal(v1StateRaw, &st) == nil && st.ProjectID != "" {
			projectID = st.ProjectID
		}
	}
	if projectID == "" {
		projectID = "opengent"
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
		existing, corrupt, rerr := readLedgerEvents(ledgerDir, loaded)
		if rerr != nil {
			return nil, rerr
		}
		merged := mergeEventsByID(existing, events)
		res.State = ComputeLedgerState(loaded, merged, corrupt, projectID, nil)
		return res, nil
	}

	err = withLedgerLock(ledgerDir, func(root *os.Root) error {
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
		} else if !errors.Is(berr, os.ErrExist) {
			return fmt.Errorf("create v1 backup: %w", berr)
		}
		res.BackupPath = filepath.Join(ledgerDir, backupName)

		appended, _, aerr := appendLedgerEventsLocked(root, loaded, events)
		if aerr != nil {
			return aerr
		}
		res.AppendedEvents = appended

		allEvents, corrupt, _, rerr := readLedgerEventsFromRoot(root, loaded)
		if rerr != nil {
			return rerr
		}
		state := ComputeLedgerState(loaded, allEvents, corrupt, projectID, nil)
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
	if _, err := time.Parse(time.RFC3339, recordedAt); err != nil {
		return nil, nil, fmt.Errorf("invalid recordedAt %q: %w", recordedAt, err)
	}
	var finishedAtTime time.Time
	finishedAtStr := strings.TrimSpace(in.TaskFinishedAt)
	if finishedAtStr != "" {
		t, err := time.Parse(time.RFC3339, finishedAtStr)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid taskFinishedAt %q: %w", finishedAtStr, err)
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
		existing, corrupt, _, rerr := readLedgerEventsFromRoot(root, loaded)
		if rerr != nil {
			return rerr
		}
		curState := ComputeLedgerState(loaded, existing, corrupt, in.ProjectID, nil)

		// Enforce V1 legacy cutoff watermark to prevent re-scoring already-migrated historical runs (P1-01).
		if cutoffStr, hasCutoff := curState.LegacyCutoffs[legacyCutoffKey(in.ProjectID, canonThread)]; hasCutoff && !in.Supersede {
			if finishedAtStr == "" {
				return fmt.Errorf("thread %s was migrated from V1 (legacy cutoff %s); provide taskFinishedAt strictly after cutoff to score a newer run", canonThread, cutoffStr)
			}
			cutoffTime, cerr := time.Parse(time.RFC3339, cutoffStr)
			if cerr == nil && !finishedAtTime.After(cutoffTime) {
				return fmt.Errorf("thread %s run %s finishedAt (%s) is at or before V1 legacy cutoff (%s); refusing to double-score historical V1 task", canonThread, in.RunID, finishedAtStr, cutoffStr)
			}
		}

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
			state = ComputeLedgerState(loaded, all, afterCorrupt, in.ProjectID, nil)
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

		if judgeDriver == "" && loaded.Manifest.XOpengent != nil {
			judgeDriver = loaded.Manifest.XOpengent.JudgeDriver
		}
		if judgeModel == "" && loaded.Manifest.ScorerDefaults != nil {
			judgeModel = loaded.Manifest.ScorerDefaults.Model
		}

		baseEventID := deterministicEventID("live", "task_scored", in.ProjectID, canonThread, in.RunID, strings.Join(digestParts, ","))
		eventID := baseEventID
		supersedesID := ""
		if in.Supersede {
			// Find latest existing task_scored event for this task key to chain supersedesEventId.
			tKey := taskKeyFor(in.ProjectID, canonThread, in.RunID)
			revNum := 1
			for _, ex := range existing {
				if ex.Event == "task_scored" && ex.Task != nil && taskKeyFor(ex.ProjectID, ex.Task.RootThreadID, ex.Task.RunID) == tKey {
					supersedesID = ex.EventID
					revNum++
				}
			}
			eventID = deterministicEventID("live", "task_scored_supersede", in.ProjectID, canonThread, in.RunID, strings.Join(digestParts, ","), fmt.Sprintf("rev-%d", revNum))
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
		state = ComputeLedgerState(loaded, all, afterCorrupt, in.ProjectID, nil)
		return writeAtomicJSONLocked(root, ledgerDir, stateV2Name, state)
	})
	if err != nil {
		return nil, nil, err
	}
	return &storedEvent, &state, nil
}

func validateRefURLForFinding(event, refType, refURL string) error {
	u := strings.TrimSpace(refURL)
	switch event {
	case "pr_opened", "pr_closed":
		if refType != "pr" {
			return fmt.Errorf("%s requires refType=\"pr\" (got %q)", event, refType)
		}
		if !strings.HasPrefix(u, "https://") || !strings.Contains(u, "/pull/") {
			return fmt.Errorf("%s requires valid https PR URL containing '/pull/' (got %q)", event, refURL)
		}
	case "pr_merged":
		switch refType {
		case "pr":
			if !strings.HasPrefix(u, "https://") || !strings.Contains(u, "/pull/") {
				return fmt.Errorf("pr_merged with refType=pr requires valid https PR URL (got %q)", refURL)
			}
		case "commit":
			if !strings.HasPrefix(u, "https://") || !strings.Contains(u, "/commit/") {
				return fmt.Errorf("pr_merged with refType=commit requires valid https commit URL (got %q)", refURL)
			}
		case "legacy":
			// Allowed without external URL.
		default:
			return fmt.Errorf("pr_merged requires refType in pr|commit|legacy (got %q)", refType)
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
	ts := strings.TrimSpace(in.RecordedAt)
	if ts == "" {
		ts = time.Now().UTC().Format(time.RFC3339)
	}
	if _, err := time.Parse(time.RFC3339, ts); err != nil {
		return nil, nil, fmt.Errorf("invalid recordedAt %q: %w", ts, err)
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
		existing, corrupt, _, rerr := readLedgerEventsFromRoot(root, loaded)
		if rerr != nil {
			return rerr
		}
		curState := ComputeLedgerState(loaded, existing, corrupt, in.ProjectID, nil)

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
					return fmt.Errorf("category %q already has an active open PR %s; close or merge it before opening %s", cat, fs.ActiveRefURL, findingCopy.RefURL)
				}
			case "pr_merged":
				if curStatus == "pr_open" && fs.ActiveRefURL != "" && fs.ActiveRefURL != findingCopy.RefURL {
					return fmt.Errorf("category %q has active open PR %s, cannot mark unrelated %s merged", cat, fs.ActiveRefURL, findingCopy.RefURL)
				}
			case "pr_closed":
				if curStatus != "pr_open" {
					return fmt.Errorf("category %q cannot record pr_closed from status %q (must be pr_open)", cat, curStatus)
				}
				if fs.ActiveRefURL != findingCopy.RefURL {
					return fmt.Errorf("category %q active open PR is %q, refusing pr_closed for unrelated ref %q", cat, fs.ActiveRefURL, findingCopy.RefURL)
				}
			case "verification_completed":
				if curStatus != "monitoring" {
					return fmt.Errorf("category %q cannot record verification_completed from status %q (must be monitoring after pr_merged)", cat, curStatus)
				}
				if findingCopy.RefURL != "" && fs.ActiveRefURL != "" && findingCopy.RefURL != fs.ActiveRefURL {
					return fmt.Errorf("category %q active monitoring ref is %q, cannot verify unrelated %q", cat, fs.ActiveRefURL, findingCopy.RefURL)
				}
			case "finding_reopened":
				if curStatus != "monitoring" && curStatus != "verified" && curStatus != "pr_open" {
					return fmt.Errorf("category %q cannot record finding_reopened from status %q", cat, curStatus)
				}
			}
			// Verify any explicitly named taskKeys belong to this project.
			for _, tk := range findingCopy.TaskKeys {
				if !strings.HasPrefix(tk, in.ProjectID+"|") {
					return fmt.Errorf("taskKey %q does not belong to projectId %q", tk, in.ProjectID)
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
		key          string
		projectID    string
		rootThreadID string
		runID        string
		recordedAt   string
		finishedAt   string
		scores       map[string]LedgerScore
	}

	// Pass 1: Replay task_scored & evidence_pending to establish final effective scores per logical task.
	tasksByKey := map[string]*taskEntry{}
	taskOrder := []string{}
	scoredSnapshots := map[string][]string{}
	scoredThreads := map[string]string{}
	legacyCutoffs := map[string]string{}
	evidencePending := map[string]bool{}

	for _, ev := range filtered {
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

			te, exists := tasksByKey[tKey]
			if !exists {
				te = &taskEntry{
					key:          tKey,
					projectID:    ev.ProjectID,
					rootThreadID: canonThread,
					runID:        ev.Task.RunID,
					recordedAt:   ev.RecordedAt,
					finishedAt:   ev.Task.FinishedAt,
					scores:       map[string]LedgerScore{},
				}
				tasksByKey[tKey] = te
				taskOrder = append(taskOrder, tKey)
			} else {
				te.recordedAt = ev.RecordedAt
				if ev.Task.FinishedAt != "" {
					te.finishedAt = ev.Task.FinishedAt
				}
			}
			scoredThreads[canonThread] = ev.Task.RunID
			if ev.Source == "v1_migration" {
				ck := legacyCutoffKey(ev.ProjectID, canonThread)
				if prev, ok := legacyCutoffs[ck]; !ok || ev.RecordedAt > prev {
					legacyCutoffs[ck] = ev.RecordedAt
				}
			}
			for _, slug := range sortedKeys(ev.Scores) {
				sc := ev.Scores[slug]
				te.scores[slug] = sc
				snapTag := slug + ":" + sc.RubricDigest
				if !slices.Contains(scoredSnapshots[tKey], snapTag) {
					scoredSnapshots[tKey] = append(scoredSnapshots[tKey], snapTag)
				}
			}
		}
	}
	for k := range scoredSnapshots {
		slices.Sort(scoredSnapshots[k])
	}

	// Pass 2: Build causes strictly from final effective scores, scoped by (projectId, category),
	// then replay finding lifecycle transitions with per-ref coverage tracking.
	type causeKey struct {
		projectID string
		category  string
	}
	type causeTracker struct {
		projectID        string
		category         string
		status           string
		activeRefType    string
		activeRefURL     string
		monitoringSince  string
		failedTasks      map[string]string          // taskKey -> effective recordedAt
		coveredByRef     map[string]map[string]bool // refKey -> set of taskKeys
		lastTransitionAt string
	}
	causes := map[causeKey]*causeTracker{}
	ensureCause := func(proj, cat string) *causeTracker {
		ck := causeKey{projectID: proj, category: cat}
		c, ok := causes[ck]
		if !ok {
			c = &causeTracker{
				projectID:    proj,
				category:     cat,
				status:       "observed",
				failedTasks:  map[string]string{},
				coveredByRef: map[string]map[string]bool{},
			}
			causes[ck] = c
		}
		return c
	}

	// Populate failed tasks from final effective scores only (re-scored passing tasks are NOT included).
	for _, tKey := range taskOrder {
		te := tasksByKey[tKey]
		for _, slug := range sortedKeys(te.scores) {
			sc := te.scores[slug]
			if !sc.Passed && sc.Applicable {
				cat := sc.Category
				if cat == "" || cat == "pass" {
					cat = slug + ":" + sc.Label
				}
				ct := ensureCause(te.projectID, cat)
				ct.failedTasks[tKey] = te.recordedAt
			}
		}
	}

	lastImprovementRef := ""
	for _, ev := range filtered {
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
					for tk := range ct.failedTasks {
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
				ct.monitoringSince = ev.RecordedAt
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
					for tk, recAt := range ct.failedTasks {
						if recAt <= ev.RecordedAt {
							cov[tk] = true
						}
					}
				}
			case "pr_closed":
				// Only close if matching the currently active open PR; remove ONLY that PR's coverage.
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
				if ct.status == "monitoring" || ct.status == "verified" || ct.status == "pr_open" {
					if ct.status == "pr_open" && ct.activeRefURL != "" {
						delete(ct.coveredByRef, ct.activeRefURL)
					}
					ct.status = "reopened"
					ct.activeRefType = ""
					ct.activeRefURL = ""
					ct.lastTransitionAt = ev.RecordedAt
				}
			}
		}
	}

	// Build ordered task list for overall & non-overlapping window metrics.
	ordered := make([]*taskEntry, 0, len(taskOrder))
	for _, k := range taskOrder {
		ordered = append(ordered, tasksByKey[k])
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

	// Deterministic cause ordering & per-project isolated gate evaluation (P2-03).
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
		for tk, recAt := range ct.failedTasks {
			if !coveredUnion[tk] {
				unresolvedForCause = append(unresolvedForCause, tk)
				if ct.monitoringSince != "" && recAt > ct.monitoringSince {
					hasPostMergeRecurrence = true
				}
			}
		}
		slices.Sort(unresolvedForCause)

		// Any uncovered failure recorded strictly AFTER pr_merged reopens monitoring/verified!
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

	// Count total unique unresolved tasks across projects AND check volume gate per-project (no cross-project merging!).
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

	// Ensure observationPool is strictly disjoint from EligibleCategories (P2-03).
	eligibleSet := map[string]bool{}
	for _, c := range gate.EligibleCategories {
		eligibleSet[c] = true
	}
	for _, po := range pendingObs {
		if !eligibleSet[po.key] {
			gate.ObservationPool = append(gate.ObservationPool, fmt.Sprintf("%s (%d)", po.key, po.count))
		}
	}

	// Separate authorization decision from pure mathematical threshold (P1-08).
	if gate.ThresholdMet {
		switch {
		case cfg.Mode != "propose-pr":
			gate.ProposalAllowed = false
			gate.BlockedReason = fmt.Sprintf("self-improvement mode is %q (reporting only)", cfg.Mode)
		case newTasksInCycle != nil && *newTasksInCycle <= 0:
			gate.ProposalAllowed = false
			gate.BlockedReason = "no new tasks scored in this cycle"
		default:
			gate.ProposalAllowed = true
		}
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

// Candidate selection from raw T3 thread_list output (P1-01 & P1-09).
type T3ThreadSummary struct {
	ThreadID        string `json:"threadId"`
	ID              string `json:"id"`
	ProjectID       string `json:"projectId"`
	Title           string `json:"title"`
	Status          string `json:"status"`
	LatestRunID     string `json:"latestRunId"`
	LastRunID       string `json:"lastRunId"`
	UpdatedAt       string `json:"updatedAt"`
	LastCompletedAt string `json:"lastCompletedAt"`
	CreatedAt       string `json:"createdAt"`
	Link            string `json:"link"`
	ScheduledTaskID string `json:"scheduledTaskId"`
}

type T3ThreadListInput struct {
	ProjectID       string             `json:"projectId,omitempty"`
	CurrentThreadID string             `json:"currentThreadId,omitempty"`
	Threads         *[]T3ThreadSummary `json:"threads"`
}

type CandidateDecision struct {
	RootThreadID string `json:"rootThreadId"`
	RawThreadID  string `json:"rawThreadId"`
	RunID        string `json:"runId"`
	Status       string `json:"status"`
	FinishedAt   string `json:"finishedAt,omitempty"`
	Title        string `json:"title,omitempty"`
	Link         string `json:"link,omitempty"`
	Reason       string `json:"reason,omitempty"`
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
		finishedAt := strings.TrimSpace(th.LastCompletedAt)
		if finishedAt == "" {
			finishedAt = strings.TrimSpace(th.UpdatedAt)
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

		// Check V1 legacy watermark cutoff (prevents re-scoring historical V1 tasks!).
		if cutoffStr, hasCutoff := state.LegacyCutoffs[legacyCutoffKey(proj, canonID)]; hasCutoff {
			if finishedAt == "" {
				skip("covered_by_v1_legacy_no_timestamp")
				continue
			}
			ft, err1 := time.Parse(time.RFC3339, finishedAt)
			ct, err2 := time.Parse(time.RFC3339, cutoffStr)
			if err1 != nil || err2 != nil || !ft.After(ct) {
				skip("covered_by_v1_legacy_cutoff:" + cutoffStr)
				continue
			}
		}

		// Check if current (projectId, canonicalRootThreadId, runId) already has all active scorer rubric digests.
		tKey := taskKeyFor(proj, canonID, runID)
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
	if cat == "" {
		if !applicable {
			cat = "exempt_non_code"
		} else if passed {
			cat = "pass"
		} else {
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

func fallbackCategory(cat, label string) string {
	if strings.TrimSpace(cat) != "" {
		return cat
	}
	if label == "insufficient_evidence" {
		return "exempt_non_code"
	}
	return "pass"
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

func mergeEventsByID(base, added []LedgerEvent) []LedgerEvent {
	seen := make(map[string]bool, len(base))
	out := make([]LedgerEvent, 0, len(base)+len(added))
	for _, e := range base {
		seen[e.EventID] = true
		out = append(out, e)
	}
	for _, e := range added {
		if !seen[e.EventID] {
			seen[e.EventID] = true
			out = append(out, e)
		}
	}
	return out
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
