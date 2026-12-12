package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
)

var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(?:sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|xox[baprs]-[A-Za-z0-9-]{16,}|AKIA[0-9A-Z]{16})\b`),
	regexp.MustCompile(`(?i)-----BEGIN [A-Z0-9 ]+ PRIVATE KEY-----`),
	regexp.MustCompile(`(?i)https?://[^/\s:@]+:[^/\s@]+@`),
	regexp.MustCompile(`(?i)(?:password|passwd|secret|api[_-]?key|access[_-]?token|bearer)\s*[:=]\s*[^\s,"'\]\}]{6,}`),
}

type LedgerEvent struct {
	SchemaVersion    int                    `json:"schemaVersion"`
	Event            string                 `json:"event"`
	EventID          string                 `json:"eventId"`
	RecordedAt       string                 `json:"recordedAt"`
	ProjectID        string                 `json:"projectId"`
	Source           string                 `json:"source,omitempty"`
	Task             *LedgerTaskRef         `json:"task,omitempty"`
	Factory          *LedgerFactoryMeta     `json:"factory,omitempty"`
	Scores           map[string]LedgerScore `json:"scores,omitempty"`
	Signals          *LedgerSignals         `json:"signals,omitempty"`
	EvidenceComplete *bool                  `json:"evidenceComplete,omitempty"`
	Finding          *LedgerFinding         `json:"finding,omitempty"`
}

type LedgerTaskRef struct {
	RootThreadID string `json:"rootThreadId"`
	RunID        string `json:"runId"`
	Kind         string `json:"kind,omitempty"`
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
	Kind             string                    `json:"kind,omitempty"`
	Status           string                    `json:"status"`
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
	Category         string   `json:"category"`
	Status           string   `json:"status"` // observed | pr_open | merged | monitoring | verified | reopened | historical
	UniqueTaskKeys   []string `json:"uniqueTaskKeys"`
	UnresolvedCount  int      `json:"unresolvedCount"`
	ActiveRefType    string   `json:"activeRefType,omitempty"`
	ActiveRefURL     string   `json:"activeRefUrl,omitempty"`
	LastTransitionAt string   `json:"lastTransitionAt,omitempty"`
}

type SelfImprovementGateDecision struct {
	Triggered             bool     `json:"triggered"`
	TriggerReason         string   `json:"triggerReason"`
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
	if err := os.MkdirAll(dir, ledgerDirPerm); err != nil {
		return fmt.Errorf("create ledger dir %s: %w", dir, err)
	}
	if err := os.Chmod(dir, ledgerDirPerm); err != nil {
		return fmt.Errorf("chmod ledger dir %s to 0700: %w", dir, err)
	}
	return nil
}

func withLedgerLock(dir string, fn func() error) error {
	if err := ensureLedgerDir(dir); err != nil {
		return err
	}
	lockPath := filepath.Join(dir, lockFileName)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, ledgerFilePerm) //nolint:gosec // controlled path inside ledgerDir
	if err != nil {
		return fmt.Errorf("open lock file: %w", err)
	}
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("acquire flock on %s: %w", lockPath, err)
	}
	return fn()
}

func checkNoSecrets(s string) error {
	for _, re := range secretPatterns {
		if re.MatchString(s) {
			return errors.New("payload rejected: matched plaintext secret or credential URL pattern")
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

func readLedgerEvents(dir string) ([]LedgerEvent, int, error) {
	eventsPath := filepath.Join(dir, eventsV2Name)
	f, err := os.Open(eventsPath) //nolint:gosec // validated ledger path
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("open %s: %w", eventsPath, err)
	}
	defer func() { _ = f.Close() }()

	var events []LedgerEvent
	corrupt := 0
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev LedgerEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			corrupt++
			continue
		}
		events = append(events, ev)
	}
	if err := scanner.Err(); err != nil {
		return nil, corrupt, fmt.Errorf("scan %s: %w", eventsPath, err)
	}
	return events, corrupt, nil
}

func appendLedgerEventsLocked(dir string, loaded *LoadedFactory, newEvents []LedgerEvent) (int, error) {
	existing, _, err := readLedgerEvents(dir)
	if err != nil {
		return 0, err
	}
	seenIDs := make(map[string]bool, len(existing))
	for _, ev := range existing {
		seenIDs[ev.EventID] = true
	}

	var toWrite [][]byte
	for _, ev := range newEvents {
		if seenIDs[ev.EventID] {
			continue
		}
		raw, merr := json.Marshal(ev)
		if merr != nil {
			return 0, fmt.Errorf("marshal event %s: %w", ev.EventID, merr)
		}
		if err := checkNoSecrets(string(raw)); err != nil {
			return 0, fmt.Errorf("event %s: %w", ev.EventID, err)
		}
		if loaded != nil && loaded.Schemas != nil && loaded.Schemas.ledgerEvent != nil {
			var obj any
			if err := json.Unmarshal(raw, &obj); err != nil {
				return 0, err
			}
			if err := validateAgainstSchema(loaded.Schemas.ledgerEvent, obj, "ledger-event"); err != nil {
				return 0, err
			}
		}
		seenIDs[ev.EventID] = true
		toWrite = append(toWrite, raw)
	}
	if len(toWrite) == 0 {
		return 0, nil
	}

	eventsPath := filepath.Join(dir, eventsV2Name)
	f, err := os.OpenFile(eventsPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, ledgerFilePerm) //nolint:gosec // controlled ledger file
	if err != nil {
		return 0, fmt.Errorf("open %s for append: %w", eventsPath, err)
	}
	for _, line := range toWrite {
		if _, werr := f.Write(append(line, '\n')); werr != nil {
			_ = f.Close()
			return 0, werr
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return 0, err
	}
	if err := f.Close(); err != nil {
		return 0, err
	}
	if err := os.Chmod(eventsPath, ledgerFilePerm); err != nil {
		return 0, err
	}
	return len(toWrite), nil
}

func writeAtomicJSONLocked(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := fmt.Sprintf("%s.tmp.%d", path, os.Getpid())
	if err := os.WriteFile(tmp, raw, ledgerFilePerm); err != nil {
		return err
	}
	if err := os.Chmod(tmp, ledgerFilePerm); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

type MigrationResult struct {
	DryRun         bool          `json:"dryRun"`
	SourceRecords  int           `json:"sourceRecords"`
	MappedEvents   int           `json:"mappedEvents"`
	AppendedEvents int           `json:"appendedEvents"`
	BackupPath     string        `json:"backupPath,omitempty"`
	BackupSHA256   string        `json:"backupSha256,omitempty"`
	State          LedgerStateV2 `json:"state"`
}

func MigrateV1Ledger(loaded *LoadedFactory, ledgerDir, projectID string, dryRun bool) (*MigrationResult, error) {
	v1Path := filepath.Join(ledgerDir, v1ScoresName)
	rawV1, err := os.ReadFile(v1Path) //nolint:gosec // validated ledger directory
	if err != nil {
		return nil, fmt.Errorf("read v1 ledger %s: %w", v1Path, err)
	}
	if projectID == "" {
		// Try reading projectId from v1 state.json if present.
		if stRaw, serr := os.ReadFile(filepath.Join(ledgerDir, v1StateName)); serr == nil { //nolint:gosec // validated ledger directory
			var st struct {
				ProjectID string `json:"projectId"`
			}
			if json.Unmarshal(stRaw, &st) == nil && st.ProjectID != "" {
				projectID = st.ProjectID
			}
		}
	}
	if projectID == "" {
		projectID = "opengent"
	}

	effScorer := loaded.Scorers["efficiency"]
	tqScorer := loaded.Scorers["test-quality"]
	if effScorer == nil || tqScorer == nil {
		return nil, errors.New("factory must define both 'efficiency' and 'test-quality' scorers for v1 migration")
	}

	var events []LedgerEvent
	prRefs := map[string]struct {
		refType    string
		categories map[string]bool
		taskKeys   map[string]bool
		recordedAt string
	}{}

	lines := strings.Split(string(normalizeLF(rawV1)), "\n")
	sourceCount := 0
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec v1ScoreRecord
		if uerr := json.Unmarshal([]byte(line), &rec); uerr != nil {
			return nil, fmt.Errorf("parse v1 record %d: %w", sourceCount+1, uerr)
		}
		sourceCount++

		effScore, err := buildValidatedScore(effScorer, JudgeScoreItem{
			Label:    rec.Efficiency.Label,
			Category: fallbackCategory(rec.Efficiency.Category, rec.Efficiency.Label),
		})
		if err != nil {
			return nil, fmt.Errorf("v1 record %s efficiency: %w", rec.ThreadID, err)
		}
		tqScore, err := buildValidatedScore(tqScorer, JudgeScoreItem{
			Label:    rec.TestQuality.Label,
			Category: fallbackCategory(rec.TestQuality.Category, rec.TestQuality.Label),
		})
		if err != nil {
			return nil, fmt.Errorf("v1 record %s test-quality: %w", rec.ThreadID, err)
		}

		ts := rec.Timestamp
		if _, perr := time.Parse(time.RFC3339, ts); perr != nil {
			ts = time.Now().UTC().Format(time.RFC3339)
		}
		evComplete := true
		runID := "legacy"
		taskKey := fmt.Sprintf("%s|%s|%s", projectID, rec.ThreadID, runID)
		ev := LedgerEvent{
			SchemaVersion: 2,
			Event:         "task_scored",
			EventID:       deterministicEventID("v1_migration", "task_scored", taskKey, effScore.RubricDigest, tqScore.RubricDigest),
			RecordedAt:    ts,
			ProjectID:     projectID,
			Source:        "v1_migration",
			Task: &LedgerTaskRef{
				RootThreadID: rec.ThreadID,
				RunID:        runID,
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
		events = append(events, ev)

		if rec.Resolved && strings.TrimSpace(rec.PRURL) != "" {
			refType := classifyRefURL(rec.PRURL)
			entry, exists := prRefs[rec.PRURL]
			if !exists {
				entry.refType = refType
				entry.categories = map[string]bool{}
				entry.taskKeys = map[string]bool{}
				entry.recordedAt = ts
			}
			if !effScore.Passed && effScore.Category != "" && effScore.Category != "pass" {
				entry.categories[effScore.Category] = true
			}
			if !tqScore.Passed && tqScore.Category != "" && tqScore.Category != "pass" {
				entry.categories[tqScore.Category] = true
			}
			entry.taskKeys[taskKey] = true
			prRefs[rec.PRURL] = entry
		}
	}

	// Emit historical remediation events deterministically sorted by refURL.
	var urls []string
	for u := range prRefs {
		urls = append(urls, u)
	}
	slices.Sort(urls)
	for _, u := range urls {
		entry := prRefs[u]
		cats := sortedKeys(entry.categories)
		tks := sortedKeys(entry.taskKeys)
		if len(cats) == 0 {
			continue
		}
		evType := "pr_merged"
		note := "migrated historical remediation PR"
		if entry.refType == "commit" {
			note = "migrated historical remediation commit"
		}
		events = append(events, LedgerEvent{
			SchemaVersion: 2,
			Event:         evType,
			EventID:       deterministicEventID("v1_migration", evType, u, strings.Join(cats, ",")),
			RecordedAt:    entry.recordedAt,
			ProjectID:     projectID,
			Source:        "v1_migration",
			Finding: &LedgerFinding{
				Categories: cats,
				TaskKeys:   tks,
				RefType:    entry.refType,
				RefURL:     u,
				Note:       note,
			},
		})
	}

	res := &MigrationResult{
		DryRun:        dryRun,
		SourceRecords: sourceCount,
		MappedEvents:  len(events),
	}

	if dryRun {
		existing, corrupt, rerr := readLedgerEvents(ledgerDir)
		if rerr != nil {
			return nil, rerr
		}
		merged := mergeEventsByID(existing, events)
		res.State = ComputeLedgerState(loaded, merged, corrupt)
		return res, nil
	}

	err = withLedgerLock(ledgerDir, func() error {
		// Create immutable backup of V1 scores once inside ledgerDir root.
		sum := sha256.Sum256(rawV1)
		res.BackupSHA256 = "sha256:" + hex.EncodeToString(sum[:])
		backupName := fmt.Sprintf("opengent-scores.v1.backup-%s.jsonl", hex.EncodeToString(sum[:4]))
		root, rerr := os.OpenRoot(ledgerDir)
		if rerr != nil {
			return fmt.Errorf("open ledger root: %w", rerr)
		}
		defer func() { _ = root.Close() }()
		bf, berr := root.OpenFile(backupName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, ledgerFilePerm)
		if berr == nil {
			_, werr := bf.Write(rawV1)
			cerr := bf.Close()
			if werr != nil {
				return fmt.Errorf("write v1 backup: %w", werr)
			}
			if cerr != nil {
				return fmt.Errorf("close v1 backup: %w", cerr)
			}
		} else if !errors.Is(berr, os.ErrExist) {
			return fmt.Errorf("create v1 backup: %w", berr)
		}
		res.BackupPath = filepath.Join(ledgerDir, backupName)

		appended, aerr := appendLedgerEventsLocked(ledgerDir, loaded, events)
		if aerr != nil {
			return aerr
		}
		res.AppendedEvents = appended

		allEvents, corrupt, rerr := readLedgerEvents(ledgerDir)
		if rerr != nil {
			return rerr
		}
		state := ComputeLedgerState(loaded, allEvents, corrupt)
		if werr := writeAtomicJSONLocked(filepath.Join(ledgerDir, stateV2Name), state); werr != nil {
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
	if strings.TrimSpace(in.Status) == "" {
		in.Status = "completed"
	}
	recordedAt := in.RecordedAt
	if recordedAt == "" {
		recordedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if _, err := time.Parse(time.RFC3339, recordedAt); err != nil {
		return nil, nil, fmt.Errorf("invalid recordedAt %q: %w", recordedAt, err)
	}

	evComplete := true
	if in.EvidenceComplete != nil {
		evComplete = *in.EvidenceComplete
	}
	if !evComplete {
		ev := LedgerEvent{
			SchemaVersion: 2,
			Event:         "evidence_pending",
			EventID:       deterministicEventID("live", "evidence_pending", in.ProjectID, in.RootThreadID, in.RunID),
			RecordedAt:    recordedAt,
			ProjectID:     in.ProjectID,
			Source:        "live",
			Task: &LedgerTaskRef{
				RootThreadID: in.RootThreadID,
				RunID:        in.RunID,
				Kind:         in.Kind,
				Status:       in.Status,
			},
			EvidenceComplete: &evComplete,
		}
		var state LedgerStateV2
		err := withLedgerLock(ledgerDir, func() error {
			if _, aerr := appendLedgerEventsLocked(ledgerDir, loaded, []LedgerEvent{ev}); aerr != nil {
				return aerr
			}
			all, corrupt, rerr := readLedgerEvents(ledgerDir)
			if rerr != nil {
				return rerr
			}
			state = ComputeLedgerState(loaded, all, corrupt)
			return writeAtomicJSONLocked(filepath.Join(ledgerDir, stateV2Name), state)
		})
		return &ev, &state, err
	}

	if len(in.Judgments) == 0 {
		return nil, nil, errors.New("judgments must contain at least one scorer entry")
	}

	scores := make(map[string]LedgerScore, len(in.Judgments))
	var digestParts []string
	slugs := sortedKeys(in.Judgments)
	for _, slug := range slugs {
		sc, ok := loaded.Scorers[slug]
		if !ok {
			return nil, nil, fmt.Errorf("unknown scorer slug %q (not registered in .factory/scorers/)", slug)
		}
		item := in.Judgments[slug]
		if err := checkNoSecrets(item.Summary); err != nil {
			return nil, nil, fmt.Errorf("scorer %s summary: %w", slug, err)
		}
		for _, ref := range item.EvidenceRefs {
			if err := checkNoSecrets(ref); err != nil {
				return nil, nil, fmt.Errorf("scorer %s evidenceRef: %w", slug, err)
			}
		}
		scored, err := buildValidatedScore(sc, item)
		if err != nil {
			return nil, nil, fmt.Errorf("scorer %s: %w", slug, err)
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

	ev := LedgerEvent{
		SchemaVersion: 2,
		Event:         "task_scored",
		EventID:       deterministicEventID("live", "task_scored", in.ProjectID, in.RootThreadID, in.RunID, strings.Join(digestParts, ",")),
		RecordedAt:    recordedAt,
		ProjectID:     in.ProjectID,
		Source:        "live",
		Task: &LedgerTaskRef{
			RootThreadID: in.RootThreadID,
			RunID:        in.RunID,
			Kind:         in.Kind,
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

	var state LedgerStateV2
	err := withLedgerLock(ledgerDir, func() error {
		if _, aerr := appendLedgerEventsLocked(ledgerDir, loaded, []LedgerEvent{ev}); aerr != nil {
			return aerr
		}
		all, corrupt, rerr := readLedgerEvents(ledgerDir)
		if rerr != nil {
			return rerr
		}
		state = ComputeLedgerState(loaded, all, corrupt)
		return writeAtomicJSONLocked(filepath.Join(ledgerDir, stateV2Name), state)
	})
	if err != nil {
		return nil, nil, err
	}
	return &ev, &state, nil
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
	if err := checkNoSecrets(in.Finding.Note + " " + in.Finding.RefURL); err != nil {
		return nil, nil, err
	}
	ts := in.RecordedAt
	if ts == "" {
		ts = time.Now().UTC().Format(time.RFC3339)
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

	ev := LedgerEvent{
		SchemaVersion: 2,
		Event:         in.Event,
		EventID:       deterministicEventID("finding", in.Event, in.ProjectID, strings.Join(cats, ","), findingCopy.RefURL, ts),
		RecordedAt:    ts,
		ProjectID:     in.ProjectID,
		Source:        "live",
		Finding:       &findingCopy,
	}

	var state LedgerStateV2
	err := withLedgerLock(ledgerDir, func() error {
		if _, aerr := appendLedgerEventsLocked(ledgerDir, loaded, []LedgerEvent{ev}); aerr != nil {
			return aerr
		}
		all, corrupt, rerr := readLedgerEvents(ledgerDir)
		if rerr != nil {
			return rerr
		}
		state = ComputeLedgerState(loaded, all, corrupt)
		return writeAtomicJSONLocked(filepath.Join(ledgerDir, stateV2Name), state)
	})
	if err != nil {
		return nil, nil, err
	}
	return &ev, &state, nil
}

func ComputeLedgerState(loaded *LoadedFactory, events []LedgerEvent, corruptLines int) LedgerStateV2 {
	cfg := SelfImprovementCfg{
		WindowSize:         20,
		SameCauseMin:       3,
		UnresolvedTasksMin: 10,
		CommonCauseMin:     2,
	}
	if loaded != nil && loaded.Manifest.XOpengent != nil {
		cfg = loaded.Manifest.XOpengent.SelfImprovement
	}

	type taskEntry struct {
		key          string
		rootThreadID string
		runID        string
		recordedAt   string
		scores       map[string]LedgerScore
	}

	tasksByKey := map[string]*taskEntry{}
	taskOrder := []string{}
	scoredSnapshots := map[string][]string{}
	scoredThreads := map[string]string{}
	evidencePending := map[string]bool{}
	projectID := ""

	type causeTracker struct {
		status           string
		activeRefType    string
		activeRefURL     string
		coveredTasks     map[string]bool
		allFailedTasks   map[string]bool
		lastTransitionAt string
	}
	causes := map[string]*causeTracker{}
	ensureCause := func(cat string) *causeTracker {
		c, ok := causes[cat]
		if !ok {
			c = &causeTracker{
				status:         "observed",
				coveredTasks:   map[string]bool{},
				allFailedTasks: map[string]bool{},
			}
			causes[cat] = c
		}
		return c
	}

	lastImprovementRef := ""
	for _, ev := range events {
		if projectID == "" && ev.ProjectID != "" {
			projectID = ev.ProjectID
		}
		switch ev.Event {
		case "evidence_pending":
			if ev.Task != nil {
				evidencePending[ev.Task.RootThreadID] = true
			}
		case "task_scored":
			if ev.Task == nil {
				continue
			}
			delete(evidencePending, ev.Task.RootThreadID)
			tKey := fmt.Sprintf("%s|%s|%s", ev.ProjectID, ev.Task.RootThreadID, ev.Task.RunID)
			te, exists := tasksByKey[tKey]
			if !exists {
				te = &taskEntry{
					key:          tKey,
					rootThreadID: ev.Task.RootThreadID,
					runID:        ev.Task.RunID,
					recordedAt:   ev.RecordedAt,
					scores:       map[string]LedgerScore{},
				}
				tasksByKey[tKey] = te
				taskOrder = append(taskOrder, tKey)
			}
			scoredThreads[ev.Task.RootThreadID] = ev.Task.RunID
			for slug, sc := range ev.Scores {
				te.scores[slug] = sc
				snapTag := slug + ":" + sc.RubricDigest
				if !slices.Contains(scoredSnapshots[tKey], snapTag) {
					scoredSnapshots[tKey] = append(scoredSnapshots[tKey], snapTag)
				}
				if !sc.Passed && sc.Applicable {
					cat := sc.Category
					if cat == "" || cat == "pass" {
						cat = slug + ":" + sc.Label
					}
					ct := ensureCause(cat)
					ct.allFailedTasks[tKey] = true
					if ct.status == "verified" || ct.status == "monitoring" {
						ct.status = "reopened"
						ct.lastTransitionAt = ev.RecordedAt
					}
				}
			}
		case "pr_opened", "proposal_created", "pr_merged", "pr_closed", "verification_completed", "finding_reopened":
			if ev.Finding == nil {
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
				ct := ensureCause(cat)
				ct.lastTransitionAt = ev.RecordedAt
				switch ev.Event {
				case "proposal_created":
					if ct.status == "observed" || ct.status == "reopened" {
						ct.status = "proposed"
					}
				case "pr_opened":
					ct.status = "pr_open"
					ct.activeRefType = ev.Finding.RefType
					ct.activeRefURL = ev.Finding.RefURL
					for _, tk := range ev.Finding.TaskKeys {
						ct.coveredTasks[tk] = true
					}
				case "pr_merged":
					if ev.Source == "v1_migration" {
						ct.status = "monitoring"
					} else {
						ct.status = "monitoring"
					}
					ct.activeRefType = ev.Finding.RefType
					ct.activeRefURL = ev.Finding.RefURL
					for _, tk := range ev.Finding.TaskKeys {
						ct.coveredTasks[tk] = true
					}
					// If no explicit taskKeys were listed, cover all failed tasks observed so far.
					if len(ev.Finding.TaskKeys) == 0 {
						for tk := range ct.allFailedTasks {
							ct.coveredTasks[tk] = true
						}
					}
				case "pr_closed":
					// Closed without merge: reopen covered tasks.
					ct.status = "reopened"
					ct.activeRefType = ""
					ct.activeRefURL = ""
					for _, tk := range ev.Finding.TaskKeys {
						delete(ct.coveredTasks, tk)
					}
					if len(ev.Finding.TaskKeys) == 0 {
						ct.coveredTasks = map[string]bool{}
					}
				case "verification_completed":
					ct.status = "verified"
					for tk := range ct.allFailedTasks {
						ct.coveredTasks[tk] = true
					}
				case "finding_reopened":
					ct.status = "reopened"
					ct.activeRefType = ""
					ct.activeRefURL = ""
				}
			}
		}
	}

	// Build ordered task list for overall and non-overlapping window metrics.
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

	// Deduplicated logical-task unresolved failure accounting & gate check.
	findings := make(map[string]FindingState, len(causes))
	unresolvedUniqueTasks := map[string]bool{}
	var eligibleSameCause []string
	var eligibleCommonCause []string
	var coveredActive []string
	var observationPool []string

	for _, cat := range sortedKeys(causes) {
		ct := causes[cat]
		var unresolvedForCause []string
		for tk := range ct.allFailedTasks {
			if !ct.coveredTasks[tk] {
				unresolvedForCause = append(unresolvedForCause, tk)
			}
		}
		slices.Sort(unresolvedForCause)

		fs := FindingState{
			Category:         cat,
			Status:           ct.status,
			UniqueTaskKeys:   sortedKeys(ct.allFailedTasks),
			UnresolvedCount:  len(unresolvedForCause),
			ActiveRefType:    ct.activeRefType,
			ActiveRefURL:     ct.activeRefURL,
			LastTransitionAt: ct.lastTransitionAt,
		}
		findings[cat] = fs

		if ct.status == "pr_open" {
			coveredActive = append(coveredActive, cat)
			continue
		}
		if len(unresolvedForCause) == 0 {
			continue
		}
		for _, tk := range unresolvedForCause {
			unresolvedUniqueTasks[tk] = true
		}
		if len(unresolvedForCause) >= cfg.SameCauseMin {
			eligibleSameCause = append(eligibleSameCause, cat)
		} else {
			if len(unresolvedForCause) >= cfg.CommonCauseMin {
				eligibleCommonCause = append(eligibleCommonCause, cat)
			}
			observationPool = append(observationPool, fmt.Sprintf("%s (%d)", cat, len(unresolvedForCause)))
		}
	}

	gate := SelfImprovementGateDecision{
		SameCauseMin:          cfg.SameCauseMin,
		UnresolvedTasksMin:    cfg.UnresolvedTasksMin,
		CommonCauseMin:        cfg.CommonCauseMin,
		UnresolvedUniqueTasks: len(unresolvedUniqueTasks),
		CoveredByActivePR:     coveredActive,
		ObservationPool:       observationPool,
	}
	switch {
	case len(eligibleSameCause) > 0:
		gate.Triggered = true
		gate.TriggerReason = fmt.Sprintf("same_cause_threshold_met (>= %d unique unresolved tasks)", cfg.SameCauseMin)
		gate.EligibleCategories = eligibleSameCause
	case len(unresolvedUniqueTasks) >= cfg.UnresolvedTasksMin && len(eligibleCommonCause) > 0:
		gate.Triggered = true
		gate.TriggerReason = fmt.Sprintf("unresolved_volume_with_common_cause (>= %d unique tasks and >= %d shared cause)", cfg.UnresolvedTasksMin, cfg.CommonCauseMin)
		gate.EligibleCategories = eligibleCommonCause
	default:
		gate.Triggered = false
		gate.TriggerReason = "below_threshold"
	}

	return LedgerStateV2{
		SchemaVersion:    2,
		RebuiltAt:        time.Now().UTC().Format(time.RFC3339),
		ProjectID:        projectID,
		TotalEvents:      len(events),
		CorruptLines:     corruptLines,
		TotalTasksScored: len(ordered),
		EvidencePending:  sortedKeys(evidencePending),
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
