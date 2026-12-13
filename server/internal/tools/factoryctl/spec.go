package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

func isCredentialHeader(hdr string) bool {
	lower := strings.ToLower(strings.TrimSpace(hdr))
	if lower == "" {
		return false
	}
	for _, kw := range []string{"authorization", "auth", "cookie", "token", "secret", "password", "key", "signature", "hmac"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

type LoadedFactory struct {
	RepoRoot     string
	FactoryDir   string
	Digest       string
	Manifest     FactoryManifest
	Workers      map[string]*WorkerDef
	Scorers      map[string]*ScorerDef
	Automations  map[string]*AutomationDef
	Runners      map[string]map[string]any
	Webhooks     map[string]map[string]any
	Schemas      *compiledSchemas
	BlueprintAll map[string]BlueprintStageInfo
}

type FactoryManifest struct {
	SchemaVersion  string            `yaml:"schemaVersion"`
	Name           string            `yaml:"name"`
	Description    string            `yaml:"description"`
	CodeForges     []string          `yaml:"codeForges"`
	Repositories   []RepositoryDef   `yaml:"repositories"`
	WorkerDefaults WorkerDefaultsDef `yaml:"workerDefaults"`
	ScorerDefaults *ScorerDefaults   `yaml:"scorerDefaults"`
	Blueprint      *BlueprintDef     `yaml:"blueprint"`
	XOpengent      *FactoryExt       `yaml:"x-opengent"`
}

type RepositoryDef struct {
	Owner     string         `yaml:"owner"`
	Name      string         `yaml:"name"`
	CodeForge string         `yaml:"codeForge"`
	Deferred  bool           `yaml:"deferred"`
	XOpengent *RepositoryExt `yaml:"x-opengent"`
}

type RepositoryExt struct {
	Path    string `yaml:"path"`
	Gitlink string `yaml:"gitlink"`
}

type WorkerDefaultsDef struct {
	Model   *string     `yaml:"model"`
	Harness *HarnessDef `yaml:"harness"`
	Runner  *string     `yaml:"runner"`
}

type HarnessDef struct {
	Type           *string        `yaml:"type"`
	Model          *string        `yaml:"model"`
	ReasoningLevel *string        `yaml:"reasoningLevel"`
	Auth           map[string]any `yaml:"auth"`
}

type ScorerDefaults struct {
	Model  string  `yaml:"model"`
	Runner *string `yaml:"runner"`
}

type FactoryExt struct {
	Version            int                `yaml:"version"`
	TimeZone           string             `yaml:"timeZone"`
	SkillRoot          string             `yaml:"skillRoot"`
	Runbooks           map[string]string  `yaml:"runbooks"`
	Modules            []string           `yaml:"modules"`
	Automations        []string           `yaml:"automations"`
	Scorers            []string           `yaml:"scorers"`
	MaxRevisionsPerLeg int                `yaml:"maxRevisionsPerLeg"`
	JudgeDriver        string             `yaml:"judgeDriver"`
	SelfImprovement    SelfImprovementCfg `yaml:"selfImprovement"`
}

type SelfImprovementCfg struct {
	LedgerDir          string   `yaml:"ledgerDir"`
	Statuses           []string `yaml:"statuses"`
	BatchSize          int      `yaml:"batchSize"`
	WindowSize         int      `yaml:"windowSize"`
	SameCauseMin       int      `yaml:"sameCauseMin"`
	UnresolvedTasksMin int      `yaml:"unresolvedTasksMin"`
	CommonCauseMin     int      `yaml:"commonCauseMin"`
	AllowedAreas       []string `yaml:"allowedAreas"`
	ForbiddenAreas     []string `yaml:"forbiddenAreas"`
	Mode               string   `yaml:"mode"`
	AutoMerge          bool     `yaml:"autoMerge"`
	Owners             string   `yaml:"owners"`
}

type BlueprintDef struct {
	Worker string                   `yaml:"worker"`
	Start  BlueprintStart           `yaml:"start"`
	Stages map[string]BlueprintNode `yaml:"stages"`
}

type BlueprintStart struct {
	To yaml.Node `yaml:"to"`
}

type BlueprintNode struct {
	DisplayName string                   `yaml:"displayName"`
	Description string                   `yaml:"description"`
	Worker      string                   `yaml:"worker"`
	Inputs      string                   `yaml:"inputs"`
	Outputs     string                   `yaml:"outputs"`
	Prompt      yaml.Node                `yaml:"prompt"`
	Gates       map[string]BlueprintGate `yaml:"gates"`
	To          yaml.Node                `yaml:"to"`
	Start       *BlueprintStart          `yaml:"start"`
	Stages      map[string]BlueprintNode `yaml:"stages"`
}

type BlueprintGate struct {
	When    string `yaml:"when"`
	Prompt  string `yaml:"prompt"`
	Outputs string `yaml:"outputs"`
}

type BlueprintEdge struct {
	Stage string `yaml:"stage" json:"stage"`
	When  string `yaml:"when,omitempty" json:"when,omitempty"`
}

type BlueprintStageInfo struct {
	Name        string
	DisplayName string
	Worker      string
	ScopeWorker string
	PromptFile  string
	IsNested    bool
	Edges       []BlueprintEdge
}

type WorkerDef struct {
	Slug        string
	Description string          `yaml:"description"`
	WorkerRole  string          `yaml:"workerRole"`
	SpawnableBy *[]string       `yaml:"spawnableBy"`
	Model       *string         `yaml:"model"`
	Harness     *HarnessDef     `yaml:"harness"`
	Runner      *string         `yaml:"runner"`
	Required    []RepositoryDef `yaml:"requiredRepos"`
	XOpengent   *WorkerExt      `yaml:"x-opengent"`
	Body        string          `yaml:"-"`
}

type WorkerExt struct {
	Role string `yaml:"role"`
}

type ScorerDef struct {
	Slug         string
	Name         string        `yaml:"name"`
	Description  string        `yaml:"description"`
	Workers      []string      `yaml:"workers"`
	Stages       []string      `yaml:"stages"`
	ScopeMode    string        `yaml:"scopeMode"`
	Output       string        `yaml:"output"`
	Labels       []ScorerLabel `yaml:"labels"`
	PassingScore float64       `yaml:"passingScore"`
	SamplingRate *float64      `yaml:"samplingRate"`
	Model        string        `yaml:"model"`
	Runner       *string       `yaml:"runner"`
	XOpengent    *ScorerExt    `yaml:"x-opengent"`
	Body         string        `yaml:"-"`
	RubricDigest string        `yaml:"-"`
}

// ScorerAutoEnabled reports whether a scorer participates in automatic scoring per upstream scorer.schema.json
// (`samplingRate` defaults to 100 when omitted; `0` disables automatic scoring) (R26 P2-06).
func ScorerAutoEnabled(sc *ScorerDef) bool {
	if sc == nil {
		return false
	}
	if sc.SamplingRate == nil {
		return true
	}
	return *sc.SamplingRate > 0
}

// RequiredActiveScorerSlugs returns sorted slugs of all scorers enabled for automatic scoring (`samplingRate > 0`).
func (f *LoadedFactory) RequiredActiveScorerSlugs() []string {
	if f == nil {
		return nil
	}
	var out []string
	for _, slug := range sortedKeys(f.Scorers) {
		if ScorerAutoEnabled(f.Scorers[slug]) {
			out = append(out, slug)
		}
	}
	return out
}

type ScorerLabel struct {
	Value       string  `yaml:"value"`
	Score       float64 `yaml:"score"`
	Description string  `yaml:"description"`
}

type ScorerExt struct {
	Version               int      `yaml:"version"`
	ExcludeFromApplicable []string `yaml:"excludeFromApplicable"`
}

type AutomationDef struct {
	Slug        string              `yaml:"-"`
	DisplayName string              `yaml:"displayName"`
	Enabled     *bool               `yaml:"enabled"`
	Worker      string              `yaml:"worker"`
	Stage       string              `yaml:"stage"`
	Runner      *string             `yaml:"runner"`
	Required    []RepositoryDef     `yaml:"requiredRepos"`
	Triggers    []AutomationTrigger `yaml:"triggers"`
	XOpengent   *AutomationExt      `yaml:"x-opengent"`
	Body        string              `yaml:"-"`
}

type AutomationTrigger struct {
	Provider string              `yaml:"provider"`
	Event    string              `yaml:"event"`
	Filter   map[string]any      `yaml:"filter"`
	Schedule *AutomationSchedule `yaml:"schedule"`
}

type AutomationSchedule struct {
	Name string `yaml:"name"`
	Cron string `yaml:"cron"`
}

type AutomationExt struct {
	ScheduledTaskID    string   `yaml:"scheduledTaskId"`
	SelfExcludeMarkers []string `yaml:"selfExcludeMarkers"`
}

func (a *AutomationDef) IsEnabled() bool {
	return a.Enabled == nil || *a.Enabled
}

type repoKey struct {
	owner string
	name  string
	forge string
}

func LoadAndValidateFactory(repoRoot string) (*LoadedFactory, error) {
	absRepo, err := filepath.Abs(filepath.Clean(repoRoot))
	if err != nil {
		return nil, fmt.Errorf("resolve repo root: %w", err)
	}
	realRepo, err := filepath.EvalSymlinks(absRepo)
	if err != nil {
		return nil, fmt.Errorf("eval repo root symlinks: %w", err)
	}
	factoryDir := filepath.Join(absRepo, ".factory")
	info, err := os.Lstat(factoryDir)
	if err != nil {
		return nil, fmt.Errorf("stat .factory directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errors.New(".factory must be a real directory (not a symlink)")
	}

	// Reject any symlinks anywhere inside .factory/ (SPEC.md §2).
	if err := ensureNoSymlinks(factoryDir); err != nil {
		return nil, err
	}

	readRequiredRegular := func(rel string) ([]byte, error) {
		p, perr := safeJoinContained(factoryDir, rel)
		if perr != nil {
			return nil, perr
		}
		st, serr := os.Lstat(p)
		if serr != nil {
			return nil, fmt.Errorf("missing required file .factory/%s: %w", filepath.ToSlash(rel), serr)
		}
		if st.IsDir() || st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
			return nil, fmt.Errorf(".factory/%s must be a regular non-symlink file", filepath.ToSlash(rel))
		}
		raw, rerr := os.ReadFile(p) //nolint:gosec // validated regular file inside .factory
		if rerr != nil {
			return nil, rerr
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			return nil, fmt.Errorf(".factory/%s must not be empty", filepath.ToSlash(rel))
		}
		return raw, nil
	}

	extSchemaRaw, err := readRequiredRegular(filepath.Join("contracts", "opengent.schema.json"))
	if err != nil {
		return nil, err
	}
	stageResultRaw, err := readRequiredRegular(filepath.Join("contracts", "stage-result.schema.json"))
	if err != nil {
		return nil, err
	}
	ledgerEventRaw, err := readRequiredRegular(filepath.Join("contracts", "ledger-event.schema.json"))
	if err != nil {
		return nil, err
	}

	schemas, err := compileAllSchemas(extSchemaRaw, stageResultRaw, ledgerEventRaw)
	if err != nil {
		return nil, err
	}

	var errs []string
	addErr := func(format string, args ...any) {
		safeArgs := make([]any, len(args))
		for i, a := range args {
			switch v := a.(type) {
			case string:
				safeArgs[i] = safeDiagValue(v)
			case error:
				safeArgs[i] = sanitizeSpecDiagnostic(v.Error())
			default:
				safeArgs[i] = a
			}
		}
		errs = append(errs, sanitizeSpecDiagnostic(fmt.Sprintf(format, safeArgs...)))
	}

	// 1. Parse & validate factory.yaml (strict single YAML document, no duplicate keys).
	factoryRaw, err := readRequiredRegular("factory.yaml")
	if err != nil {
		return nil, err
	}
	factoryMap, err := parseStrictYAMLMap(factoryRaw, "factory.yaml")
	if err != nil {
		return nil, errors.New(sanitizeSpecDiagnostic(err.Error()))
	}
	if err := validateAgainstSchema(schemas.factory, factoryMap, "factory.yaml"); err != nil {
		addErr("%v", err)
	}
	if extVal, ok := factoryMap["x-opengent"]; ok {
		if err := validateAgainstSchema(schemas.extFactory, extVal, "factory.yaml#x-opengent"); err != nil {
			addErr("%v", err)
		}
	} else {
		addErr("factory.yaml: missing required x-opengent extension")
	}

	var manifest FactoryManifest
	if err := decodeStrictSingleYAML(factoryRaw, &manifest, "factory.yaml"); err != nil {
		return nil, errors.New(sanitizeSpecDiagnostic(err.Error()))
	}
	if err := checkNoSecrets(manifest.Name); err != nil {
		addErr("factory.yaml: name rejected (matched secret pattern)")
	}
	if err := checkNoSecrets(manifest.Description); err != nil {
		addErr("factory.yaml: description rejected (matched secret pattern)")
	}

	// Repository invariants & x-opengent.
	forgeSet := map[string]bool{}
	for _, f := range manifest.CodeForges {
		forgeSet[f] = true
	}
	defaultForge := ""
	if len(manifest.CodeForges) == 1 {
		defaultForge = manifest.CodeForges[0]
	}

	repoByOwnerName := map[string]int{}
	repoTuples := map[repoKey]bool{}
	for idx, r := range manifest.Repositories {
		forge := strings.TrimSpace(r.CodeForge)
		if forge == "" {
			if len(manifest.CodeForges) > 1 {
				addErr("factory.yaml: repositories[%d] (%s/%s) must declare codeForge when multiple codeForges are enabled", idx, r.Owner, r.Name)
			} else {
				forge = defaultForge
			}
		} else if len(forgeSet) > 0 && !forgeSet[forge] {
			addErr("factory.yaml: repositories[%d] (%s/%s) uses codeForge %q not enabled in factory.yaml codeForges", idx, r.Owner, r.Name, forge)
		}
		key := r.Owner + "/" + r.Name
		repoByOwnerName[key]++
		repoTuples[repoKey{owner: r.Owner, name: r.Name, forge: forge}] = true

		if rawRepos, ok := factoryMap["repositories"].([]any); ok && idx < len(rawRepos) {
			if rm, ok := rawRepos[idx].(map[string]any); ok {
				if ext, ok := rm["x-opengent"]; ok {
					if err := validateAgainstSchema(schemas.extRepository, ext, fmt.Sprintf("factory.yaml#repositories[%d].x-opengent", idx)); err != nil {
						addErr("%v", err)
					}
				}
			}
		}
		if r.XOpengent != nil {
			if r.XOpengent.Path != "" {
				if _, perr := safeJoinContainedReal(absRepo, realRepo, r.XOpengent.Path, false); perr != nil {
					addErr("factory.yaml: repository %s x-opengent.path %q: %v", key, r.XOpengent.Path, perr)
				}
			}
			if r.XOpengent.Gitlink != "" {
				if _, gerr := safeJoinContainedReal(absRepo, realRepo, r.XOpengent.Gitlink, false); gerr != nil {
					addErr("factory.yaml: repository %s x-opengent.gitlink %q: %v", key, r.XOpengent.Gitlink, gerr)
				}
			}
		}
	}

	loaded := &LoadedFactory{
		RepoRoot:     absRepo,
		FactoryDir:   factoryDir,
		Manifest:     manifest,
		Workers:      map[string]*WorkerDef{},
		Scorers:      map[string]*ScorerDef{},
		Automations:  map[string]*AutomationDef{},
		Runners:      map[string]map[string]any{},
		Webhooks:     map[string]map[string]any{},
		Schemas:      schemas,
		BlueprintAll: map[string]BlueprintStageInfo{},
	}

	// 2. Load optional runners and webhooks.
	loadYAMLDir := func(sub string, schema *jsonschema.Schema, dst map[string]map[string]any) {
		dir := filepath.Join(factoryDir, sub)
		entries, rerr := os.ReadDir(dir)
		if errors.Is(rerr, os.ErrNotExist) {
			return
		}
		if rerr != nil {
			addErr("read %s: %v", sub, rerr)
			return
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
				continue
			}
			name := strings.TrimSuffix(e.Name(), ".yaml")
			raw, ferr := os.ReadFile(filepath.Join(dir, e.Name())) //nolint:gosec // validated dir under .factory
			if ferr != nil {
				addErr("read %s/%s: %v", sub, e.Name(), ferr)
				continue
			}
			m, perr := parseStrictYAMLMap(raw, sub+"/"+e.Name())
			if perr != nil {
				addErr("%v", perr)
				continue
			}
			if err := validateAgainstSchema(schema, m, sub+"/"+e.Name()); err != nil {
				addErr("%v", err)
			}
			dst[name] = m
		}
	}
	loadYAMLDir("runners", schemas.runner, loaded.Runners)
	loadYAMLDir("webhooks", schemas.webhook, loaded.Webhooks)

	// Validate webhook security invariants (deliveryIdHeader must not be a credential header).
	for whName, wh := range loaded.Webhooks {
		if hdr, ok := wh["deliveryIdHeader"].(string); ok {
			if isCredentialHeader(hdr) {
				addErr("webhooks/%s.yaml: deliveryIdHeader %q must not reference a credential/auth header", whName, hdr)
			}
		}
	}

	// 3. Load workers/<name>/worker.md (at least 1, exactly 1 foreman).
	workersDir := filepath.Join(factoryDir, "workers")
	workerEntries, err := os.ReadDir(workersDir)
	if err != nil {
		addErr("read workers/: %v", err)
	} else {
		for _, e := range workerEntries {
			if !e.IsDir() {
				continue
			}
			slug := e.Name()
			wPath := filepath.Join(workersDir, slug, "worker.md")
			raw, rerr := os.ReadFile(wPath) //nolint:gosec // validated path under .factory/workers
			if rerr != nil {
				addErr("workers/%s: missing worker.md: %v", slug, rerr)
				continue
			}
			fmRaw, body, ferr := splitFrontmatter(raw, "workers/"+slug+"/worker.md")
			if ferr != nil {
				addErr("%v", ferr)
				continue
			}
			fmMap, perr := parseStrictYAMLMap(fmRaw, "workers/"+slug+"/worker.md")
			if perr != nil {
				addErr("%v", perr)
				continue
			}
			if err := validateAgainstSchema(schemas.worker, fmMap, "workers/"+slug+"/worker.md"); err != nil {
				addErr("%v", err)
			}
			if ext, ok := fmMap["x-opengent"]; ok {
				if err := validateAgainstSchema(schemas.extWorker, ext, "workers/"+slug+"/worker.md#x-opengent"); err != nil {
					addErr("%v", err)
				}
			}
			var w WorkerDef
			if len(strings.TrimSpace(string(fmRaw))) > 0 {
				if uerr := decodeStrictSingleYAML(fmRaw, &w, "workers/"+slug+"/worker.md"); uerr != nil {
					addErr("%v", uerr)
					continue
				}
			}
			w.Slug = slug
			w.Body = body
			if strings.TrimSpace(w.WorkerRole) == "" {
				w.WorkerRole = "custom"
			}
			loaded.Workers[slug] = &w
		}
	}

	if len(loaded.Workers) == 0 {
		addErr("factory must declare at least one worker under workers/<name>/worker.md")
	}
	var foremen []string
	for slug, w := range loaded.Workers {
		if w.WorkerRole == "foreman" {
			foremen = append(foremen, slug)
		}
		if manifest.Blueprint != nil && w.SpawnableBy != nil {
			addErr("workers/%s/worker.md: spawnableBy is forbidden when factory.yaml declares a blueprint", slug)
		}
		if w.Runner != nil && *w.Runner != "" {
			if _, ok := loaded.Runners[*w.Runner]; !ok {
				addErr("workers/%s/worker.md: runner %q not found under runners/", slug, *w.Runner)
			}
		}
		for _, rr := range w.Required {
			checkRequiredRepo(repoByOwnerName, repoTuples, forgeSet, defaultForge, manifest.CodeForges, "workers/"+slug+"/worker.md", rr, addErr)
		}
	}
	slices.Sort(foremen)
	if len(foremen) != 1 {
		addErr("factory must declare exactly one worker with workerRole: foreman (found %d: %v)", len(foremen), foremen)
	}
	foremanSlug := ""
	if len(foremen) == 1 {
		foremanSlug = foremen[0]
	}

	// Validate workerDefaults / scorerDefaults runner refs.
	if manifest.WorkerDefaults.Runner != nil && *manifest.WorkerDefaults.Runner != "" {
		if _, ok := loaded.Runners[*manifest.WorkerDefaults.Runner]; !ok {
			addErr("factory.yaml: workerDefaults.runner %q not found under runners/", *manifest.WorkerDefaults.Runner)
		}
	}
	if manifest.ScorerDefaults != nil && manifest.ScorerDefaults.Runner != nil && *manifest.ScorerDefaults.Runner != "" {
		if _, ok := loaded.Runners[*manifest.ScorerDefaults.Runner]; !ok {
			addErr("factory.yaml: scorerDefaults.runner %q not found under runners/", *manifest.ScorerDefaults.Runner)
		}
	}

	// Validate spawnableBy targets when no blueprint is defined.
	if manifest.Blueprint == nil {
		for slug, w := range loaded.Workers {
			if w.SpawnableBy != nil {
				for _, caller := range *w.SpawnableBy {
					if _, ok := loaded.Workers[caller]; !ok {
						addErr("workers/%s/worker.md: spawnableBy references unknown worker %q", slug, caller)
					}
				}
			}
		}
	}

	// 4. Validate blueprint graph & prompt.file references.
	if manifest.Blueprint != nil {
		if foremanSlug != "" && manifest.Blueprint.Worker != foremanSlug {
			addErr("factory.yaml: blueprint.worker %q must match foreman worker %q", manifest.Blueprint.Worker, foremanSlug)
		}
		if _, ok := loaded.Workers[manifest.Blueprint.Worker]; !ok {
			addErr("factory.yaml: blueprint.worker %q does not exist under workers/", manifest.Blueprint.Worker)
		}
		seenStages := map[string]bool{}
		validateBlueprintScope(loaded, factoryDir, foremanSlug, manifest.Blueprint.Worker, manifest.Blueprint.Start, manifest.Blueprint.Stages, []string{manifest.Blueprint.Worker}, seenStages, true, addErr)

		// OpenGent invariant: every declared stage must have at least one path to 'end' (prevents dead-end/trapped self-loops).
		for _, stageName := range sortedKeys(loaded.BlueprintAll) {
			if !canReachEndFrom(loaded.BlueprintAll, stageName) {
				addErr("factory.yaml: stage %q cannot reach 'end' (dead-end or non-terminating loop)", stageName)
			}
		}
	}

	// 5. Load & validate scorers/<slug>/scorer.md.
	scorersDir := filepath.Join(factoryDir, "scorers")
	if scorerEntries, serr := os.ReadDir(scorersDir); serr == nil {
		seenNames := map[string]string{}
		for _, e := range scorerEntries {
			if !e.IsDir() {
				continue
			}
			slug := e.Name()
			sPath := filepath.Join(scorersDir, slug, "scorer.md")
			raw, rerr := os.ReadFile(sPath) //nolint:gosec // validated path under .factory/scorers
			if rerr != nil {
				addErr("scorers/%s: missing scorer.md: %v", slug, rerr)
				continue
			}
			fmRaw, body, ferr := splitFrontmatter(raw, "scorers/"+slug+"/scorer.md")
			if ferr != nil {
				addErr("%v", ferr)
				continue
			}
			if strings.TrimSpace(body) == "" {
				addErr("scorers/%s/scorer.md: markdown rubric body must be non-empty", slug)
			}
			fmMap, perr := parseStrictYAMLMap(fmRaw, "scorers/"+slug+"/scorer.md")
			if perr != nil {
				addErr("%v", perr)
				continue
			}
			if err := validateAgainstSchema(schemas.scorer, fmMap, "scorers/"+slug+"/scorer.md"); err != nil {
				addErr("%v", err)
			}
			if ext, ok := fmMap["x-opengent"]; ok {
				if err := validateAgainstSchema(schemas.extScorer, ext, "scorers/"+slug+"/scorer.md#x-opengent"); err != nil {
					addErr("%v", err)
				}
			}
			var sc ScorerDef
			if uerr := decodeStrictSingleYAML(fmRaw, &sc, "scorers/"+slug+"/scorer.md"); uerr != nil {
				addErr("%v", uerr)
				continue
			}
			sc.Slug = slug
			sc.Body = body
			sum := sha256.Sum256(normalizeLF(raw))
			sc.RubricDigest = "sha256:" + hex.EncodeToString(sum[:])

			if prev, dup := seenNames[sc.Name]; dup {
				addErr("scorers/%s/scorer.md: duplicate scorer name %q (already used by %s)", slug, sc.Name, prev)
			}
			seenNames[sc.Name] = slug

			labelSet := map[string]bool{}
			hasPass, hasFail := false, false
			for _, lbl := range sc.Labels {
				if labelSet[lbl.Value] {
					addErr("scorers/%s/scorer.md: duplicate label value %q", slug, lbl.Value)
				}
				labelSet[lbl.Value] = true
				if lbl.Score >= sc.PassingScore {
					hasPass = true
				} else {
					hasFail = true
				}
			}
			if !hasPass || !hasFail {
				addErr("scorers/%s/scorer.md: labels must contain at least one score >= passingScore (%.2f) and one < passingScore", slug, sc.PassingScore)
			}
			if sc.XOpengent != nil {
				for _, ex := range sc.XOpengent.ExcludeFromApplicable {
					if !labelSet[ex] {
						addErr("scorers/%s/scorer.md: x-opengent.excludeFromApplicable references unknown label %q", slug, ex)
					}
				}
			}
			for _, w := range sc.Workers {
				if _, ok := loaded.Workers[w]; !ok {
					addErr("scorers/%s/scorer.md: targets unknown worker %q", slug, w)
				}
			}
			for _, st := range sc.Stages {
				if manifest.Blueprint == nil {
					addErr("scorers/%s/scorer.md: stages target requires blueprint in factory.yaml", slug)
					break
				}
				if _, ok := loaded.BlueprintAll[st]; !ok {
					addErr("scorers/%s/scorer.md: targets unknown blueprint stage %q", slug, st)
				}
			}
			if sc.Runner != nil && *sc.Runner != "" {
				if _, ok := loaded.Runners[*sc.Runner]; !ok {
					addErr("scorers/%s/scorer.md: runner %q not found under runners/", slug, *sc.Runner)
				}
			}
			if sc.SamplingRate != nil && *sc.SamplingRate != 0 && *sc.SamplingRate != 100 {
				addErr("scorers/%s/scorer.md: samplingRate %.4g is unsupported by deterministic factoryctl (use 0 to disable automatic scoring or 100 for all eligible runs)", slug, *sc.SamplingRate)
			}
			loaded.Scorers[slug] = &sc
		}
	} else if !errors.Is(serr, os.ErrNotExist) {
		addErr("read scorers/: %v", serr)
	}
	if (len(loaded.Scorers) > 0 || manifest.XOpengent != nil) && len(loaded.RequiredActiveScorerSlugs()) == 0 {
		addErr("scorers/: at least one scorer under scorers/ must have samplingRate > 0 for automatic scoring")
	}

	// 6. Load & validate automations/<name>/automation.md.
	autoDir := filepath.Join(factoryDir, "automations")
	seenScheduledTaskIDs := map[string]string{}
	if autoEntries, aerr := os.ReadDir(autoDir); aerr == nil {
		for _, e := range autoEntries {
			if !e.IsDir() {
				continue
			}
			slug := e.Name()
			aPath := filepath.Join(autoDir, slug, "automation.md")
			raw, rerr := os.ReadFile(aPath) //nolint:gosec // validated path under .factory/automations
			if rerr != nil {
				addErr("automations/%s: missing automation.md: %v", slug, rerr)
				continue
			}
			fmRaw, body, ferr := splitFrontmatter(raw, "automations/"+slug+"/automation.md")
			if ferr != nil {
				addErr("%v", ferr)
				continue
			}
			fmMap, perr := parseStrictYAMLMap(fmRaw, "automations/"+slug+"/automation.md")
			if perr != nil {
				addErr("%v", perr)
				continue
			}
			if err := validateAgainstSchema(schemas.automation, fmMap, "automations/"+slug+"/automation.md"); err != nil {
				addErr("%v", err)
			}
			if ext, ok := fmMap["x-opengent"]; ok {
				if err := validateAgainstSchema(schemas.extAutomation, ext, "automations/"+slug+"/automation.md#x-opengent"); err != nil {
					addErr("%v", err)
				}
			}
			var a AutomationDef
			if uerr := decodeStrictSingleYAML(fmRaw, &a, "automations/"+slug+"/automation.md"); uerr != nil {
				addErr("%v", uerr)
				continue
			}
			a.Slug = slug
			a.Body = body

			if err := checkNoSecrets(a.DisplayName); err != nil {
				addErr("automations/%s/automation.md: displayName rejected (matched secret pattern)", slug)
			}
			if a.XOpengent != nil {
				if err := checkNoSecrets(a.XOpengent.ScheduledTaskID); err != nil {
					addErr("automations/%s/automation.md: x-opengent.scheduledTaskId rejected (matched secret pattern)", slug)
				}
				if a.XOpengent.ScheduledTaskID != "" && a.XOpengent.ScheduledTaskID != strings.TrimSpace(a.XOpengent.ScheduledTaskID) {
					addErr("automations/%s/automation.md: x-opengent.scheduledTaskId must not have leading or trailing whitespace", slug)
					a.XOpengent.ScheduledTaskID = strings.TrimSpace(a.XOpengent.ScheduledTaskID)
				}
			}
			if a.Stage != "" {
				if manifest.Blueprint == nil {
					addErr("automations/%s/automation.md: stage %q requires blueprint in factory.yaml", slug, safeDiagValue(a.Stage))
				} else if _, ok := loaded.BlueprintAll[a.Stage]; !ok {
					addErr("automations/%s/automation.md: targets unknown blueprint stage %q", slug, safeDiagValue(a.Stage))
				} else if !canReachEndFrom(loaded.BlueprintAll, a.Stage) {
					addErr("automations/%s/automation.md: stage %q cannot reach 'end'", slug, safeDiagValue(a.Stage))
				}
			} else if a.Worker != "" {
				if _, ok := loaded.Workers[a.Worker]; !ok {
					addErr("automations/%s/automation.md: targets unknown worker %q", slug, safeDiagValue(a.Worker))
				}
			}
			if a.Runner != nil && *a.Runner != "" {
				if _, ok := loaded.Runners[*a.Runner]; !ok {
					addErr("automations/%s/automation.md: runner %q not found under runners/", slug, safeDiagValue(*a.Runner))
				}
			}
			for _, rr := range a.Required {
				checkRequiredRepo(repoByOwnerName, repoTuples, forgeSet, defaultForge, manifest.CodeForges, "automations/"+slug+"/automation.md", rr, addErr)
			}
			unnamedSchedules := 0
			scheduleTriggerCount := 0
			for ti, tr := range a.Triggers {
				if tr.Provider == "schedule" && tr.Event == "cron_fired" {
					scheduleTriggerCount++
					if tr.Schedule == nil {
						addErr("automations/%s/automation.md: trigger[%d] missing schedule", slug, ti)
						continue
					}
					if strings.TrimSpace(tr.Schedule.Name) == "" {
						unnamedSchedules++
					}
					if cerr := validateStandardCron(tr.Schedule.Cron); cerr != nil {
						addErr("automations/%s/automation.md: trigger[%d] invalid cron %q: %v", slug, ti, safeDiagValue(tr.Schedule.Cron), sanitizeSpecDiagnostic(cerr.Error()))
					}
				}
			}
			if unnamedSchedules > 1 {
				addErr("automations/%s/automation.md: at most one inline schedule may omit schedule.name", slug)
			}
			if a.XOpengent != nil && a.XOpengent.ScheduledTaskID != "" {
				if scheduleTriggerCount > 1 {
					addErr("automations/%s/automation.md: has %d schedule triggers but only one x-opengent.scheduledTaskId (%s)", slug, scheduleTriggerCount, safeDiagValue(a.XOpengent.ScheduledTaskID))
				}
				if prev, dup := seenScheduledTaskIDs[a.XOpengent.ScheduledTaskID]; dup {
					addErr("automations/%s/automation.md: duplicate x-opengent.scheduledTaskId %q (already used by %s)", slug, safeDiagValue(a.XOpengent.ScheduledTaskID), prev)
				}
				seenScheduledTaskIDs[a.XOpengent.ScheduledTaskID] = slug
			}
			loaded.Automations[slug] = &a
		}
	} else if !errors.Is(aerr, os.ErrNotExist) {
		addErr("read automations/: %v", aerr)
	}

	// 7. Validate optional benchmarks/<suite>/suite.yaml and tasks/<task>.yaml.
	validateBenchmarks(loaded, factoryDir, addErr)

	// 8. Validate x-opengent cross-references (timezone, skillRoot, runbooks, owners, enabled lists).
	if manifest.XOpengent != nil {
		ext := manifest.XOpengent
		if loc, tzErr := time.LoadLocation(ext.TimeZone); tzErr != nil {
			addErr("factory.yaml: invalid x-opengent.timeZone %q: %v", safeDiagValue(ext.TimeZone), sanitizeSpecDiagnostic(tzErr.Error()))
		} else if len(loaded.Automations) > 0 && !locationHasConstantOffset(loc) {
			hasCronAuto := false
			for _, a := range loaded.Automations {
				for _, tr := range a.Triggers {
					if tr.Provider == "schedule" && tr.Event == "cron_fired" && tr.Schedule != nil {
						hasCronAuto = true
						break
					}
				}
				if hasCronAuto {
					break
				}
			}
			if hasCronAuto {
				addErr("factory.yaml: x-opengent.timeZone %q observes daylight saving time and cannot map fixed UTC crons to a single year-round T3 fixed_time (use UTC or a fixed-offset timezone)", safeDiagValue(ext.TimeZone))
			}
		}
		if strings.TrimSpace(ext.SelfImprovement.LedgerDir) != "" {
			if lerr := validateLedgerDirSafe(ext.SelfImprovement.LedgerDir); lerr != nil {
				addErr("factory.yaml: x-opengent.selfImprovement.ledgerDir rejected (matched secret pattern)")
			}
		}
		if skillPath, serr := safeJoinContainedReal(absRepo, realRepo, ext.SkillRoot, true); serr != nil {
			addErr("factory.yaml: invalid x-opengent.skillRoot %q: %v", ext.SkillRoot, serr)
		} else if st, stErr := os.Lstat(skillPath); stErr != nil || !st.IsDir() {
			addErr("factory.yaml: x-opengent.skillRoot %q does not exist or is not a directory", ext.SkillRoot)
		}
		for _, k := range sortedKeys(ext.Runbooks) {
			rel := ext.Runbooks[k]
			p, perr := safeJoinContainedReal(absRepo, realRepo, rel, true)
			if perr != nil {
				addErr("factory.yaml: x-opengent.runbooks.%s (%q): %v", k, rel, perr)
				continue
			}
			if st, stErr := os.Lstat(p); stErr != nil || !st.Mode().IsRegular() {
				addErr("factory.yaml: x-opengent.runbooks.%s (%q) does not exist as a regular file", k, rel)
			}
		}
		if ownersPath, oerr := safeJoinContainedReal(absRepo, realRepo, ext.SelfImprovement.Owners, true); oerr != nil {
			addErr("factory.yaml: x-opengent.selfImprovement.owners %q: %v", ext.SelfImprovement.Owners, oerr)
		} else if st, stErr := os.Lstat(ownersPath); stErr != nil || !st.Mode().IsRegular() {
			addErr("factory.yaml: x-opengent.selfImprovement.owners %q does not exist as a regular file", ext.SelfImprovement.Owners)
		}
		for _, slug := range ext.Automations {
			if _, ok := loaded.Automations[slug]; !ok {
				addErr("factory.yaml: x-opengent.automations lists %q which is missing under automations/", slug)
			}
		}
		activeDeclaredScorers := 0
		for _, slug := range ext.Scorers {
			sc, ok := loaded.Scorers[slug]
			if !ok {
				addErr("factory.yaml: x-opengent.scorers lists %q which is missing under scorers/", slug)
				continue
			}
			if ScorerAutoEnabled(sc) {
				activeDeclaredScorers++
			}
		}
		if len(ext.Scorers) > 0 && activeDeclaredScorers == 0 && len(loaded.RequiredActiveScorerSlugs()) > 0 {
			addErr("factory.yaml: x-opengent.scorers must include at least one scorer with samplingRate > 0")
		}
	}

	if len(errs) > 0 {
		return nil, fmt.Errorf("factory validation failed (%d error(s)):\n  - %s", len(errs), strings.Join(errs, "\n  - "))
	}

	digest, err := computeFactoryDigest(factoryDir)
	if err != nil {
		return nil, err
	}
	loaded.Digest = digest
	return loaded, nil
}

func validateBenchmarks(loaded *LoadedFactory, factoryDir string, addErr func(string, ...any)) {
	benchDir := filepath.Join(factoryDir, "benchmarks")
	suiteEntries, err := os.ReadDir(benchDir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		addErr("read benchmarks/: %v", err)
		return
	}
	seenSuiteNames := map[string]string{}
	for _, se := range suiteEntries {
		if !se.IsDir() {
			continue
		}
		slug := se.Name()
		suitePath := filepath.Join(benchDir, slug, "suite.yaml")
		raw, rerr := os.ReadFile(suitePath) //nolint:gosec // validated path under .factory/benchmarks
		if rerr != nil {
			addErr("benchmarks/%s: missing suite.yaml: %v", slug, rerr)
			continue
		}
		sm, perr := parseStrictYAMLMap(raw, "benchmarks/"+slug+"/suite.yaml")
		if perr != nil {
			addErr("%v", perr)
			continue
		}
		if err := validateAgainstSchema(loaded.Schemas.benchmarkSuite, sm, "benchmarks/"+slug+"/suite.yaml"); err != nil {
			addErr("%v", err)
		}
		if name, ok := sm["name"].(string); ok && name != "" {
			if prev, dup := seenSuiteNames[name]; dup {
				addErr("benchmarks/%s/suite.yaml: duplicate suite name %q (already used by %s)", slug, name, prev)
			}
			seenSuiteNames[name] = slug
		}
		if w, ok := sm["worker"].(string); ok && w != "" {
			if _, exists := loaded.Workers[w]; !exists {
				addErr("benchmarks/%s/suite.yaml: targets unknown worker %q", slug, w)
			}
		}
		if st, ok := sm["stage"].(string); ok && st != "" {
			if loaded.Manifest.Blueprint == nil {
				addErr("benchmarks/%s/suite.yaml: stage %q requires blueprint in factory.yaml", slug, st)
			} else if _, exists := loaded.BlueprintAll[st]; !exists {
				addErr("benchmarks/%s/suite.yaml: targets unknown blueprint stage %q", slug, st)
			}
		}
		if cfgs, ok := sm["configurations"].([]any); ok {
			for ci, cRaw := range cfgs {
				cm, ok := cRaw.(map[string]any)
				if !ok {
					continue
				}
				if workersRaw, ok := cm["workers"].([]any); ok {
					for wi, wRaw := range workersRaw {
						wm, ok := wRaw.(map[string]any)
						if !ok {
							continue
						}
						if wSlug, ok := wm["worker"].(string); ok && wSlug != "" {
							if _, exists := loaded.Workers[wSlug]; !exists {
								addErr("benchmarks/%s/suite.yaml: configurations[%d].workers[%d] references unknown worker %q", slug, ci, wi, wSlug)
							}
						}
					}
				}
			}
		}
		if tasksRaw, ok := sm["tasks"].([]any); ok {
			for _, tItem := range tasksRaw {
				tSlug, ok := tItem.(string)
				if !ok || strings.TrimSpace(tSlug) == "" {
					continue
				}
				tPath, terr := safeJoinContained(filepath.Join(benchDir, slug, "tasks"), tSlug+".yaml")
				if terr != nil {
					addErr("benchmarks/%s/suite.yaml: task %q: %v", slug, tSlug, terr)
					continue
				}
				traw, rerr := os.ReadFile(tPath) //nolint:gosec // validated path inside .factory/benchmarks
				if rerr != nil {
					addErr("benchmarks/%s/tasks/%s.yaml: %v", slug, tSlug, rerr)
					continue
				}
				tm, perr := parseStrictYAMLMap(traw, "benchmarks/"+slug+"/tasks/"+tSlug+".yaml")
				if perr != nil {
					addErr("%v", perr)
					continue
				}
				if err := validateAgainstSchema(loaded.Schemas.benchmarkTask, tm, "benchmarks/"+slug+"/tasks/"+tSlug+".yaml"); err != nil {
					addErr("%v", err)
				}
			}
		}
	}
}

func validateBlueprintScope(
	loaded *LoadedFactory,
	factoryDir string,
	foremanSlug string,
	scopeWorker string,
	start BlueprintStart,
	stages map[string]BlueprintNode,
	workerStack []string,
	seenStages map[string]bool,
	isRoot bool,
	addErr func(string, ...any),
) {
	if !isRoot && scopeWorker == foremanSlug {
		addErr("factory.yaml: root foreman worker %q must not staff nested blueprint scope", foremanSlug)
	}
	startEdges, err := parseBlueprintEdges(start.To)
	if err != nil {
		addErr("factory.yaml: blueprint start.to: %v", err)
	}
	for _, e := range startEdges {
		if err := checkNoSecrets(e.When); err != nil {
			addErr("factory.yaml: blueprint start.to edge condition rejected (matched secret pattern)")
		}
		if e.Stage == "end" {
			addErr("factory.yaml: blueprint start.to must not target 'end'")
		} else if _, ok := stages[e.Stage]; !ok {
			addErr("factory.yaml: blueprint start.to targets unknown sibling stage %q", safeDiagValue(e.Stage))
		}
	}

	adj := map[string][]string{}
	for name, st := range stages {
		if err := checkNoSecrets(name); err != nil {
			addErr("factory.yaml: blueprint stage name rejected (matched secret pattern)")
		}
		if err := checkNoSecrets(st.DisplayName); err != nil {
			addErr("factory.yaml: stage %q displayName rejected (matched secret pattern)", safeDiagValue(name))
		}
		if err := checkNoSecrets(st.Description); err != nil {
			addErr("factory.yaml: stage %q description rejected (matched secret pattern)", safeDiagValue(name))
		}
		if err := checkNoSecrets(st.Inputs); err != nil {
			addErr("factory.yaml: stage %q inputs rejected (matched secret pattern)", safeDiagValue(name))
		}
		if err := checkNoSecrets(st.Outputs); err != nil {
			addErr("factory.yaml: stage %q outputs rejected (matched secret pattern)", safeDiagValue(name))
		}
		for gName, g := range st.Gates {
			if checkNoSecrets(gName) != nil || checkNoSecrets(g.When) != nil || checkNoSecrets(g.Prompt) != nil || checkNoSecrets(g.Outputs) != nil {
				addErr("factory.yaml: stage %q gate rejected (matched secret pattern)", safeDiagValue(name))
			}
		}
		if seenStages[name] {
			addErr("factory.yaml: duplicate blueprint stage name %q", safeDiagValue(name))
		}
		seenStages[name] = true
		if _, ok := loaded.Workers[st.Worker]; !ok {
			addErr("factory.yaml: stage %q references unknown worker %q", safeDiagValue(name), safeDiagValue(st.Worker))
		}
		if !isRoot && foremanSlug != "" && st.Worker == foremanSlug {
			addErr("factory.yaml: nested stage %q must not use root foreman worker %q", safeDiagValue(name), safeDiagValue(foremanSlug))
		}
		edges, eerr := parseBlueprintEdges(st.To)
		if eerr != nil {
			addErr("factory.yaml: stage %q to: %v", safeDiagValue(name), eerr)
		}
		for _, e := range edges {
			if err := checkNoSecrets(e.When); err != nil {
				addErr("factory.yaml: stage %q edge condition rejected (matched secret pattern)", safeDiagValue(name))
			}
			if e.Stage != "end" {
				if _, ok := stages[e.Stage]; !ok {
					addErr("factory.yaml: stage %q transitions to unknown sibling stage %q", safeDiagValue(name), safeDiagValue(e.Stage))
				}
			}
			adj[name] = append(adj[name], e.Stage)
		}

		info := BlueprintStageInfo{
			Name:        name,
			DisplayName: st.DisplayName,
			Worker:      st.Worker,
			ScopeWorker: scopeWorker,
			IsNested:    st.Start != nil,
			Edges:       edges,
		}
		if st.Start != nil {
			if slices.Contains(workerStack, st.Worker) {
				addErr("factory.yaml: nested stage %q creates cyclic worker containment for %q", safeDiagValue(name), safeDiagValue(st.Worker))
			} else {
				nextStack := append(append([]string{}, workerStack...), st.Worker)
				validateBlueprintScope(loaded, factoryDir, foremanSlug, st.Worker, *st.Start, st.Stages, nextStack, seenStages, false, addErr)
			}
		} else {
			promptNode := derefYAMLNode(&st.Prompt)
			switch {
			case promptNode != nil && promptNode.Kind == yaml.MappingNode:
				var pFile struct {
					File string `yaml:"file"`
				}
				if uerr := promptNode.Decode(&pFile); uerr != nil {
					addErr("factory.yaml: stage %q prompt.file decode: %v", safeDiagValue(name), uerr)
				} else {
					if checkNoSecrets(pFile.File) != nil {
						addErr("factory.yaml: stage %q prompt.file rejected (matched secret pattern)", safeDiagValue(name))
					}
					info.PromptFile = pFile.File
					resolved, perr := safeJoinContained(factoryDir, pFile.File)
					if perr != nil {
						addErr("factory.yaml: stage %q prompt.file %q: %v", safeDiagValue(name), safeDiagValue(pFile.File), perr)
					} else if stInfo, serr := os.Lstat(resolved); serr != nil || stInfo.IsDir() || stInfo.Mode()&os.ModeSymlink != 0 || !stInfo.Mode().IsRegular() {
						addErr("factory.yaml: stage %q prompt.file %q does not exist as a regular file inside .factory/", safeDiagValue(name), safeDiagValue(pFile.File))
					} else if bodyRaw, rerr := os.ReadFile(resolved); rerr != nil { //nolint:gosec // validated regular file inside .factory
						addErr("factory.yaml: stage %q prompt.file %q read failed: %v", safeDiagValue(name), safeDiagValue(pFile.File), rerr)
					} else if strings.TrimSpace(string(bodyRaw)) == "" {
						addErr("factory.yaml: stage %q prompt.file %q must not be empty", safeDiagValue(name), safeDiagValue(pFile.File))
					}
				}
			case promptNode != nil && promptNode.Kind == yaml.ScalarNode:
				var inline string
				if uerr := promptNode.Decode(&inline); uerr == nil {
					if strings.TrimSpace(inline) == "" {
						addErr("factory.yaml: stage %q inline prompt must not be empty", safeDiagValue(name))
					} else if checkNoSecrets(inline) != nil {
						addErr("factory.yaml: stage %q inline prompt rejected (matched secret pattern)", safeDiagValue(name))
					}
				}
			}
		}
		loaded.BlueprintAll[name] = info
	}

	// Verify 'end' is reachable from start.
	queue := make([]string, 0, len(startEdges))
	visited := map[string]bool{}
	for _, e := range startEdges {
		if _, ok := stages[e.Stage]; ok && !visited[e.Stage] {
			visited[e.Stage] = true
			queue = append(queue, e.Stage)
		}
	}
	reachedEnd := false
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, nxt := range adj[cur] {
			if nxt == "end" {
				reachedEnd = true
				break
			}
			if !visited[nxt] {
				visited[nxt] = true
				queue = append(queue, nxt)
			}
		}
		if reachedEnd {
			break
		}
	}
	if !reachedEnd {
		addErr("factory.yaml: blueprint scope staffed by %q cannot reach 'end' from start", scopeWorker)
	}
}

func derefYAMLNode(n *yaml.Node) *yaml.Node {
	seen := map[*yaml.Node]bool{}
	cur := n
	for cur != nil && cur.Kind == yaml.AliasNode {
		if seen[cur] {
			return cur
		}
		seen[cur] = true
		cur = cur.Alias
	}
	return cur
}

func canReachEndFrom(all map[string]BlueprintStageInfo, startStage string) bool {
	visited := map[string]bool{startStage: true}
	queue := []string{startStage}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		info, ok := all[cur]
		if !ok {
			continue
		}
		for _, e := range info.Edges {
			if e.Stage == "end" {
				return true
			}
			if !visited[e.Stage] {
				visited[e.Stage] = true
				queue = append(queue, e.Stage)
			}
		}
	}
	return false
}

func parseBlueprintEdges(node yaml.Node) ([]BlueprintEdge, error) {
	resolved := derefYAMLNode(&node)
	if resolved == nil || resolved.Kind == 0 {
		return nil, errors.New("missing 'to' transition")
	}
	if resolved.Kind == yaml.ScalarNode {
		var target string
		if err := resolved.Decode(&target); err != nil {
			return nil, err
		}
		return []BlueprintEdge{{Stage: target}}, nil
	}
	if resolved.Kind == yaml.SequenceNode {
		var edges []BlueprintEdge
		if err := resolved.Decode(&edges); err != nil {
			return nil, err
		}
		return edges, nil
	}
	return nil, fmt.Errorf("unexpected YAML node kind %d for 'to'", resolved.Kind)
}

func checkRequiredRepo(
	repoByOwnerName map[string]int,
	repoTuples map[repoKey]bool,
	forgeSet map[string]bool,
	defaultForge string,
	forges []string,
	source string,
	rr RepositoryDef,
	addErr func(string, ...any),
) {
	key := rr.Owner + "/" + rr.Name
	count := repoByOwnerName[key]
	if count == 0 {
		addErr("%s: requiredRepos references undeclared repository %q", source, key)
		return
	}
	forge := strings.TrimSpace(rr.CodeForge)
	if forge == "" {
		if count > 1 && len(forges) > 1 {
			addErr("%s: requiredRepos %q must specify codeForge to disambiguate", source, key)
			return
		}
		forge = defaultForge
	} else if len(forgeSet) > 0 && !forgeSet[forge] {
		addErr("%s: requiredRepos %q references disabled codeForge %q", source, key, forge)
		return
	}
	if forge != "" && !repoTuples[repoKey{owner: rr.Owner, name: rr.Name, forge: forge}] {
		addErr("%s: requiredRepos %q on codeForge %q is not declared in factory.yaml repositories", source, key, forge)
	}
}

func ensureNoSymlinks(root string) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			rel, _ := filepath.Rel(root, p)
			return fmt.Errorf("symlinks are forbidden inside .factory/ (found %s)", filepath.ToSlash(rel))
		}
		return nil
	})
}

func safeJoinContained(baseDir, rel string) (string, error) {
	if strings.TrimSpace(rel) == "" {
		return "", errors.New("path must not be empty")
	}
	if filepath.IsAbs(rel) {
		return "", errors.New("path must be relative")
	}
	cleaned := filepath.Clean(filepath.Join(baseDir, rel))
	relCheck, err := filepath.Rel(baseDir, cleaned)
	if err != nil {
		return "", err
	}
	if relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("path escapes base directory %s", baseDir)
	}
	return cleaned, nil
}

// safeJoinContainedReal enforces lexical containment AND realpath symlink containment within realBaseDir.
// When mustExist is true, it also rejects symlinks at the target itself and ensures EvalSymlinks stays inside realBaseDir.
func safeJoinContainedReal(baseDir, realBaseDir, rel string, mustExist bool) (string, error) {
	cleaned, err := safeJoinContained(baseDir, rel)
	if err != nil {
		return "", err
	}
	info, lerr := os.Lstat(cleaned)
	if lerr != nil {
		if !mustExist && errors.Is(lerr, os.ErrNotExist) {
			// Verify nearest existing ancestor does not symlink outside realBaseDir.
			cur := filepath.Dir(cleaned)
			for {
				if _, aerr := os.Lstat(cur); aerr == nil {
					resolvedAnc, rerr := filepath.EvalSymlinks(cur)
					if rerr != nil {
						return "", rerr
					}
					relAnc, err := filepath.Rel(realBaseDir, resolvedAnc)
					if err != nil {
						return "", err
					}
					if relAnc == ".." || strings.HasPrefix(relAnc, ".."+string(os.PathSeparator)) {
						return "", fmt.Errorf("ancestor directory of %q escapes repository root %s via symlink", rel, realBaseDir)
					}
					break
				}
				parent := filepath.Dir(cur)
				if parent == cur {
					break
				}
				cur = parent
			}
			return cleaned, nil
		}
		return "", lerr
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("symlinks are forbidden for referenced path %q", rel)
	}
	resolved, rerr := filepath.EvalSymlinks(cleaned)
	if rerr != nil {
		return "", rerr
	}
	relReal, err := filepath.Rel(realBaseDir, resolved)
	if err != nil {
		return "", err
	}
	if relReal == ".." || strings.HasPrefix(relReal, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("resolved realpath escapes repository root %s", realBaseDir)
	}
	return cleaned, nil
}

func normalizeLF(raw []byte) []byte {
	s := strings.ReplaceAll(string(raw), "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return []byte(s)
}

func splitFrontmatter(raw []byte, label string) ([]byte, string, error) {
	text := string(normalizeLF(raw))
	if text == "---" {
		return nil, "", fmt.Errorf("%s: missing closing '---' YAML frontmatter fence", label)
	}
	if !strings.HasPrefix(text, "---\n") {
		return nil, "", fmt.Errorf("%s: missing opening '---' YAML frontmatter fence", label)
	}
	rest := text[len("---\n"):]
	// Handle empty frontmatter block "---\n---".
	if strings.HasPrefix(rest, "---\n") {
		return []byte{}, rest[len("---\n"):], nil
	}
	if rest == "---" {
		return []byte{}, "", nil
	}
	idx := strings.Index(rest, "\n---\n")
	if idx >= 0 {
		return []byte(rest[:idx]), rest[idx+len("\n---\n"):], nil
	}
	if strings.HasSuffix(rest, "\n---") {
		return []byte(rest[:len(rest)-len("\n---")]), "", nil
	}
	return nil, "", fmt.Errorf("%s: missing closing '---' YAML frontmatter fence", label)
}

func decodeStrictSingleYAML(raw []byte, dst any, label string) error {
	norm := normalizeLF(raw)
	if strings.TrimSpace(string(norm)) == "" {
		return nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(norm))
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%s: decode YAML: %w", label, err)
	}
	var extra any
	if err := dec.Decode(&extra); err == nil {
		return fmt.Errorf("%s: multi-document YAML is forbidden", label)
	} else if !errors.Is(err, io.EOF) {
		return fmt.Errorf("%s: unexpected trailing YAML document: %w", label, err)
	}
	return nil
}

func parseStrictYAMLMap(raw []byte, label string) (map[string]any, error) {
	norm := normalizeLF(raw)
	if strings.TrimSpace(string(norm)) == "" {
		return map[string]any{}, nil
	}
	var root yaml.Node
	if err := decodeStrictSingleYAML(norm, &root, label); err != nil {
		return nil, err
	}
	if err := checkDuplicateYAMLKeys(&root, label); err != nil {
		return nil, err
	}
	var out any
	if err := decodeStrictSingleYAML(norm, &out, label); err != nil {
		return nil, err
	}
	if out == nil {
		return map[string]any{}, nil
	}
	m, ok := out.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: top-level YAML value must be a mapping object", label)
	}
	return m, nil
}

func checkDuplicateYAMLKeys(node *yaml.Node, label string) error {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.MappingNode {
		seen := map[string]int{}
		for i := 0; i+1 < len(node.Content); i += 2 {
			k := node.Content[i].Value
			if prevLine, dup := seen[k]; dup {
				return fmt.Errorf("%s: duplicate YAML key %q at line %d (first defined at line %d)", label, safeDiagValue(k), node.Content[i].Line, prevLine)
			}
			seen[k] = node.Content[i].Line
		}
	}
	for _, child := range node.Content {
		if err := checkDuplicateYAMLKeys(child, label); err != nil {
			return err
		}
	}
	return nil
}

func validateAgainstSchema(schema *jsonschema.Schema, value any, label string) error {
	norm, err := normalizeForJSON(value)
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if err := schema.Validate(norm); err != nil {
		return fmt.Errorf("%s: schema validation failed: %w", label, err)
	}
	return nil
}

func computeFactoryDigest(factoryDir string) (string, error) {
	var rels []string
	err := filepath.WalkDir(factoryDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(factoryDir, p)
		if rerr != nil {
			return rerr
		}
		rels = append(rels, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return "", err
	}
	slices.Sort(rels)
	h := sha256.New()
	for _, rel := range rels {
		raw, rerr := os.ReadFile(filepath.Join(factoryDir, filepath.FromSlash(rel))) //nolint:gosec // walking .factory files
		if rerr != nil {
			return "", rerr
		}
		_, _ = h.Write([]byte(rel))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(normalizeLF(raw))
		_, _ = h.Write([]byte{0})
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func safeDiagValue(val string) string {
	if checkNoSecrets(val) != nil {
		return "[REDACTED]"
	}
	return val
}

func sanitizeSpecDiagnostic(msg string) string {
	if checkNoSecrets(msg) == nil {
		return msg
	}
	if idx := strings.IndexByte(msg, ':'); idx > 0 {
		prefix := strings.TrimSpace(msg[:idx])
		if prefix != "" && checkNoSecrets(prefix) == nil {
			return prefix + ": invalid configuration value (redacted: matched secret pattern)"
		}
	}
	return "invalid configuration value (redacted: matched secret pattern)"
}
