package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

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

func LoadAndValidateFactory(repoRoot string) (*LoadedFactory, error) {
	absRepo, err := filepath.Abs(filepath.Clean(repoRoot))
	if err != nil {
		return nil, fmt.Errorf("resolve repo root: %w", err)
	}
	factoryDir := filepath.Join(absRepo, ".factory")
	info, err := os.Lstat(factoryDir)
	if err != nil {
		return nil, fmt.Errorf("stat .factory directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, fmt.Errorf(".factory must be a real directory (not a symlink)")
	}

	// Reject any symlinks anywhere inside .factory/ (SPEC.md §2).
	if err := ensureNoSymlinks(factoryDir); err != nil {
		return nil, err
	}

	readOptional := func(rel string) ([]byte, error) {
		p := filepath.Join(factoryDir, rel)
		raw, rerr := os.ReadFile(p) //nolint:gosec // validated path inside .factory directory
		if errors.Is(rerr, os.ErrNotExist) {
			return nil, nil
		}
		return raw, rerr
	}
	extSchemaRaw, err := readOptional(filepath.Join("contracts", "opengent.schema.json"))
	if err != nil {
		return nil, fmt.Errorf("read opengent contract schema: %w", err)
	}
	stageResultRaw, err := readOptional(filepath.Join("contracts", "stage-result.schema.json"))
	if err != nil {
		return nil, fmt.Errorf("read stage-result contract schema: %w", err)
	}
	ledgerEventRaw, err := readOptional(filepath.Join("contracts", "ledger-event.schema.json"))
	if err != nil {
		return nil, fmt.Errorf("read ledger-event contract schema: %w", err)
	}

	schemas, err := compileAllSchemas(extSchemaRaw, stageResultRaw, ledgerEventRaw)
	if err != nil {
		return nil, err
	}

	var errs []string
	addErr := func(format string, args ...any) {
		errs = append(errs, fmt.Sprintf(format, args...))
	}

	// 1. Parse & validate factory.yaml.
	factoryPath := filepath.Join(factoryDir, "factory.yaml")
	factoryRaw, err := os.ReadFile(factoryPath) //nolint:gosec // validated path inside .factory directory
	if err != nil {
		return nil, fmt.Errorf("read .factory/factory.yaml: %w", err)
	}
	factoryMap, err := parseStrictYAMLMap(factoryRaw, "factory.yaml")
	if err != nil {
		return nil, err
	}
	if err := validateAgainstSchema(schemas.factory, factoryMap, "factory.yaml"); err != nil {
		addErr("%v", err)
	}
	if schemas.extFactory != nil {
		if extVal, ok := factoryMap["x-opengent"]; ok {
			if err := validateAgainstSchema(schemas.extFactory, extVal, "factory.yaml#x-opengent"); err != nil {
				addErr("%v", err)
			}
		} else {
			addErr("factory.yaml: missing required x-opengent extension")
		}
	}
	var manifest FactoryManifest
	if err := yaml.Unmarshal(factoryRaw, &manifest); err != nil {
		return nil, fmt.Errorf("decode factory.yaml: %w", err)
	}

	// Repository invariants & x-opengent.
	repoSet := map[string]int{}
	for idx, r := range manifest.Repositories {
		if len(manifest.CodeForges) > 1 && strings.TrimSpace(r.CodeForge) == "" {
			addErr("factory.yaml: repositories[%d] (%s/%s) must declare codeForge when multiple codeForges are enabled", idx, r.Owner, r.Name)
		}
		key := r.Owner + "/" + r.Name
		repoSet[key]++
		if schemas.extRepository != nil {
			if rawRepos, ok := factoryMap["repositories"].([]any); ok && idx < len(rawRepos) {
				if rm, ok := rawRepos[idx].(map[string]any); ok {
					if ext, ok := rm["x-opengent"]; ok {
						if err := validateAgainstSchema(schemas.extRepository, ext, fmt.Sprintf("factory.yaml#repositories[%d].x-opengent", idx)); err != nil {
							addErr("%v", err)
						}
					}
				}
			}
		}
		if r.XOpengent != nil {
			if r.XOpengent.Path != "" {
				if _, perr := safeJoinContained(absRepo, r.XOpengent.Path); perr != nil {
					addErr("factory.yaml: repository %s x-opengent.path %q: %v", key, r.XOpengent.Path, perr)
				}
			}
			if r.XOpengent.Gitlink != "" {
				if _, gerr := safeJoinContained(absRepo, r.XOpengent.Gitlink); gerr != nil {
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
			if schemas.extWorker != nil {
				if ext, ok := fmMap["x-opengent"]; ok {
					if err := validateAgainstSchema(schemas.extWorker, ext, "workers/"+slug+"/worker.md#x-opengent"); err != nil {
						addErr("%v", err)
					}
				}
			}
			var w WorkerDef
			if len(strings.TrimSpace(string(fmRaw))) > 0 {
				if uerr := yaml.Unmarshal(fmRaw, &w); uerr != nil {
					addErr("decode workers/%s/worker.md: %v", slug, uerr)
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
			checkRequiredRepo(repoSet, manifest.CodeForges, "workers/"+slug+"/worker.md", rr, addErr)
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
			if schemas.extScorer != nil {
				if ext, ok := fmMap["x-opengent"]; ok {
					if err := validateAgainstSchema(schemas.extScorer, ext, "scorers/"+slug+"/scorer.md#x-opengent"); err != nil {
						addErr("%v", err)
					}
				}
			}
			var sc ScorerDef
			if uerr := yaml.Unmarshal(fmRaw, &sc); uerr != nil {
				addErr("decode scorers/%s/scorer.md: %v", slug, uerr)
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
			loaded.Scorers[slug] = &sc
		}
	} else if !errors.Is(serr, os.ErrNotExist) {
		addErr("read scorers/: %v", serr)
	}

	// 6. Load & validate automations/<name>/automation.md.
	autoDir := filepath.Join(factoryDir, "automations")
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
			if schemas.extAutomation != nil {
				if ext, ok := fmMap["x-opengent"]; ok {
					if err := validateAgainstSchema(schemas.extAutomation, ext, "automations/"+slug+"/automation.md#x-opengent"); err != nil {
						addErr("%v", err)
					}
				}
			}
			var a AutomationDef
			if uerr := yaml.Unmarshal(fmRaw, &a); uerr != nil {
				addErr("decode automations/%s/automation.md: %v", slug, uerr)
				continue
			}
			a.Slug = slug
			a.Body = body

			if a.Stage != "" {
				if manifest.Blueprint == nil {
					addErr("automations/%s/automation.md: stage %q requires blueprint in factory.yaml", slug, a.Stage)
				} else if _, ok := loaded.BlueprintAll[a.Stage]; !ok {
					addErr("automations/%s/automation.md: targets unknown blueprint stage %q", slug, a.Stage)
				} else if !canReachEndFrom(loaded.BlueprintAll, a.Stage) {
					addErr("automations/%s/automation.md: stage %q cannot reach 'end'", slug, a.Stage)
				}
			} else if a.Worker != "" {
				if _, ok := loaded.Workers[a.Worker]; !ok {
					addErr("automations/%s/automation.md: targets unknown worker %q", slug, a.Worker)
				}
			}
			if a.Runner != nil && *a.Runner != "" {
				if _, ok := loaded.Runners[*a.Runner]; !ok {
					addErr("automations/%s/automation.md: runner %q not found under runners/", slug, *a.Runner)
				}
			}
			for _, rr := range a.Required {
				checkRequiredRepo(repoSet, manifest.CodeForges, "automations/"+slug+"/automation.md", rr, addErr)
			}
			unnamedSchedules := 0
			for ti, tr := range a.Triggers {
				if tr.Provider == "schedule" && tr.Event == "cron_fired" {
					if tr.Schedule == nil {
						addErr("automations/%s/automation.md: trigger[%d] missing schedule", slug, ti)
						continue
					}
					if strings.TrimSpace(tr.Schedule.Name) == "" {
						unnamedSchedules++
					}
					if _, _, cerr := parseFiveFieldCron(tr.Schedule.Cron); cerr != nil {
						addErr("automations/%s/automation.md: trigger[%d] invalid cron %q: %v", slug, ti, tr.Schedule.Cron, cerr)
					}
				}
			}
			if unnamedSchedules > 1 {
				addErr("automations/%s/automation.md: at most one inline schedule may omit schedule.name", slug)
			}
			loaded.Automations[slug] = &a
		}
	} else if !errors.Is(aerr, os.ErrNotExist) {
		addErr("read automations/: %v", aerr)
	}

	// 7. Validate x-opengent cross-references (timezone, skillRoot, runbooks, owners, enabled lists).
	if manifest.XOpengent != nil {
		ext := manifest.XOpengent
		if _, tzErr := time.LoadLocation(ext.TimeZone); tzErr != nil {
			addErr("factory.yaml: invalid x-opengent.timeZone %q: %v", ext.TimeZone, tzErr)
		}
		if skillPath, serr := safeJoinContained(absRepo, ext.SkillRoot); serr != nil {
			addErr("factory.yaml: invalid x-opengent.skillRoot %q: %v", ext.SkillRoot, serr)
		} else if st, stErr := os.Stat(skillPath); stErr != nil || !st.IsDir() {
			addErr("factory.yaml: x-opengent.skillRoot %q does not exist or is not a directory", ext.SkillRoot)
		}
		for k, rel := range ext.Runbooks {
			p, perr := safeJoinContained(absRepo, rel)
			if perr != nil {
				addErr("factory.yaml: x-opengent.runbooks.%s (%q): %v", k, rel, perr)
				continue
			}
			if _, stErr := os.Stat(p); stErr != nil {
				addErr("factory.yaml: x-opengent.runbooks.%s (%q) does not exist", k, rel)
			}
		}
		if ownersPath, oerr := safeJoinContained(absRepo, ext.SelfImprovement.Owners); oerr != nil {
			addErr("factory.yaml: x-opengent.selfImprovement.owners %q: %v", ext.SelfImprovement.Owners, oerr)
		} else if _, stErr := os.Stat(ownersPath); stErr != nil {
			addErr("factory.yaml: x-opengent.selfImprovement.owners %q does not exist", ext.SelfImprovement.Owners)
		}
		for _, slug := range ext.Automations {
			if _, ok := loaded.Automations[slug]; !ok {
				addErr("factory.yaml: x-opengent.automations lists %q which is missing under automations/", slug)
			}
		}
		for _, slug := range ext.Scorers {
			if _, ok := loaded.Scorers[slug]; !ok {
				addErr("factory.yaml: x-opengent.scorers lists %q which is missing under scorers/", slug)
			}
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
		if e.Stage == "end" {
			addErr("factory.yaml: blueprint start.to must not target 'end'")
		} else if _, ok := stages[e.Stage]; !ok {
			addErr("factory.yaml: blueprint start.to targets unknown sibling stage %q", e.Stage)
		}
	}

	adj := map[string][]string{}
	for name, st := range stages {
		if seenStages[name] {
			addErr("factory.yaml: duplicate blueprint stage name %q", name)
		}
		seenStages[name] = true
		if _, ok := loaded.Workers[st.Worker]; !ok {
			addErr("factory.yaml: stage %q references unknown worker %q", name, st.Worker)
		}
		edges, eerr := parseBlueprintEdges(st.To)
		if eerr != nil {
			addErr("factory.yaml: stage %q to: %v", name, eerr)
		}
		for _, e := range edges {
			if e.Stage != "end" {
				if _, ok := stages[e.Stage]; !ok {
					addErr("factory.yaml: stage %q transitions to unknown sibling stage %q", name, e.Stage)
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
				addErr("factory.yaml: nested stage %q creates cyclic worker containment for %q", name, st.Worker)
			} else {
				nextStack := append(append([]string{}, workerStack...), st.Worker)
				validateBlueprintScope(loaded, factoryDir, foremanSlug, st.Worker, *st.Start, st.Stages, nextStack, seenStages, false, addErr)
			}
		} else if st.Prompt.Kind == yaml.MappingNode {
			var pFile struct {
				File string `yaml:"file"`
			}
			if uerr := st.Prompt.Decode(&pFile); uerr != nil {
				addErr("factory.yaml: stage %q prompt.file decode: %v", name, uerr)
			} else {
				info.PromptFile = pFile.File
				resolved, perr := safeJoinContained(factoryDir, pFile.File)
				if perr != nil {
					addErr("factory.yaml: stage %q prompt.file %q: %v", name, pFile.File, perr)
				} else if stInfo, serr := os.Lstat(resolved); serr != nil || stInfo.IsDir() || stInfo.Mode()&os.ModeSymlink != 0 {
					addErr("factory.yaml: stage %q prompt.file %q does not exist as a regular file inside .factory/", name, pFile.File)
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
	if node.Kind == 0 {
		return nil, errors.New("missing 'to' transition")
	}
	if node.Kind == yaml.ScalarNode {
		var target string
		if err := node.Decode(&target); err != nil {
			return nil, err
		}
		return []BlueprintEdge{{Stage: target}}, nil
	}
	if node.Kind == yaml.SequenceNode {
		var edges []BlueprintEdge
		if err := node.Decode(&edges); err != nil {
			return nil, err
		}
		return edges, nil
	}
	return nil, fmt.Errorf("unexpected YAML node kind %d for 'to'", node.Kind)
}

func checkRequiredRepo(repoSet map[string]int, forges []string, source string, rr RepositoryDef, addErr func(string, ...any)) {
	key := rr.Owner + "/" + rr.Name
	count := repoSet[key]
	if count == 0 {
		addErr("%s: requiredRepos references undeclared repository %q", source, key)
	} else if count > 1 && strings.TrimSpace(rr.CodeForge) == "" && len(forges) > 1 {
		addErr("%s: requiredRepos %q must specify codeForge to disambiguate", source, key)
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

func normalizeLF(raw []byte) []byte {
	s := strings.ReplaceAll(string(raw), "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return []byte(s)
}

func splitFrontmatter(raw []byte, label string) ([]byte, string, error) {
	text := string(normalizeLF(raw))
	if !strings.HasPrefix(text, "---\n") && text != "---" {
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

func parseStrictYAMLMap(raw []byte, label string) (map[string]any, error) {
	norm := normalizeLF(raw)
	if strings.TrimSpace(string(norm)) == "" {
		return map[string]any{}, nil
	}
	var root yaml.Node
	if err := yaml.Unmarshal(norm, &root); err != nil {
		return nil, fmt.Errorf("%s: invalid YAML: %w", label, err)
	}
	if err := checkDuplicateYAMLKeys(&root, label); err != nil {
		return nil, err
	}
	var out any
	if err := yaml.Unmarshal(norm, &out); err != nil {
		return nil, fmt.Errorf("%s: decode YAML: %w", label, err)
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
				return fmt.Errorf("%s: duplicate YAML key %q at line %d (first defined at line %d)", label, k, node.Content[i].Line, prevLine)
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
