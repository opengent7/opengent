package main

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

var compiledSchemasCache sync.Map

func schemaCacheKey(opengentSchemaRaw, stageResultRaw, ledgerEventRaw []byte) [sha256.Size]byte {
	h := sha256.New()
	var lenBuf [8]byte
	for _, b := range [][]byte{opengentSchemaRaw, stageResultRaw, ledgerEventRaw} {
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(b)))
		h.Write(lenBuf[:])
		h.Write(b)
	}
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
}

//go:embed upstream/schemas/*.schema.json upstream/LICENSE
var upstreamFS embed.FS

const upstreamBaseURL = "https://open-factory-spec.local/schemas/"

type compiledSchemas struct {
	cacheKey       [sha256.Size]byte
	factory        *jsonschema.Schema
	worker         *jsonschema.Schema
	automation     *jsonschema.Schema
	scorer         *jsonschema.Schema
	runner         *jsonschema.Schema
	webhook        *jsonschema.Schema
	benchmarkSuite *jsonschema.Schema
	benchmarkTask  *jsonschema.Schema
	extFactory     *jsonschema.Schema
	extRepository  *jsonschema.Schema
	extWorker      *jsonschema.Schema
	extScorer      *jsonschema.Schema
	extAutomation  *jsonschema.Schema
	stageResult    *jsonschema.Schema
	ledgerEvent    *jsonschema.Schema
}

func compileAllSchemas(opengentSchemaRaw, stageResultRaw, ledgerEventRaw []byte) (*compiledSchemas, error) {
	if len(bytes.TrimSpace(opengentSchemaRaw)) == 0 {
		return nil, errors.New("missing or empty required contract schema: .factory/contracts/opengent.schema.json")
	}
	if len(bytes.TrimSpace(stageResultRaw)) == 0 {
		return nil, errors.New("missing or empty required contract schema: .factory/contracts/stage-result.schema.json")
	}
	if len(bytes.TrimSpace(ledgerEventRaw)) == 0 {
		return nil, errors.New("missing or empty required contract schema: .factory/contracts/ledger-event.schema.json")
	}

	cacheKey := schemaCacheKey(opengentSchemaRaw, stageResultRaw, ledgerEventRaw)
	if cached, ok := compiledSchemasCache.Load(cacheKey); ok {
		return cached.(*compiledSchemas), nil
	}

	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)

	entries, err := upstreamFS.ReadDir("upstream/schemas")
	if err != nil {
		return nil, fmt.Errorf("read embedded upstream schemas: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".schema.json") {
			continue
		}
		raw, rerr := upstreamFS.ReadFile(path.Join("upstream/schemas", entry.Name()))
		if rerr != nil {
			return nil, fmt.Errorf("read embedded schema %s: %w", entry.Name(), rerr)
		}
		doc, derr := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if derr != nil {
			return nil, fmt.Errorf("parse embedded schema %s: %w", entry.Name(), derr)
		}
		if aerr := c.AddResource(upstreamBaseURL+entry.Name(), doc); aerr != nil {
			return nil, fmt.Errorf("register embedded schema %s: %w", entry.Name(), aerr)
		}
	}

	addContract := func(url string, raw []byte) error {
		doc, derr := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if derr != nil {
			return fmt.Errorf("parse contract schema %s: %w", url, derr)
		}
		if _, isObj := doc.(map[string]any); !isObj {
			return fmt.Errorf("contract schema %s must be a JSON Schema object (got %T)", url, doc)
		}
		if aerr := c.AddResource(url, doc); aerr != nil {
			return fmt.Errorf("register contract schema %s: %w", url, aerr)
		}
		return nil
	}

	const contractBase = "https://opengent.local/factory/contracts/"
	if err := addContract(contractBase+"opengent.schema.json", opengentSchemaRaw); err != nil {
		return nil, err
	}
	if err := addContract(contractBase+"stage-result.schema.json", stageResultRaw); err != nil {
		return nil, err
	}
	if err := addContract(contractBase+"ledger-event.schema.json", ledgerEventRaw); err != nil {
		return nil, err
	}

	compile := func(ref string) (*jsonschema.Schema, error) {
		s, cerr := c.Compile(ref)
		if cerr != nil {
			return nil, fmt.Errorf("compile schema %s: %w", ref, cerr)
		}
		return s, nil
	}

	out := &compiledSchemas{cacheKey: cacheKey}
	var cerr error
	if out.factory, cerr = compile(upstreamBaseURL + "factory.schema.json"); cerr != nil {
		return nil, cerr
	}
	if out.worker, cerr = compile(upstreamBaseURL + "worker.schema.json"); cerr != nil {
		return nil, cerr
	}
	if out.automation, cerr = compile(upstreamBaseURL + "automation.schema.json"); cerr != nil {
		return nil, cerr
	}
	if out.scorer, cerr = compile(upstreamBaseURL + "scorer.schema.json"); cerr != nil {
		return nil, cerr
	}
	if out.runner, cerr = compile(upstreamBaseURL + "runner.schema.json"); cerr != nil {
		return nil, cerr
	}
	if out.webhook, cerr = compile(upstreamBaseURL + "webhook.schema.json"); cerr != nil {
		return nil, cerr
	}
	if out.benchmarkSuite, cerr = compile(upstreamBaseURL + "benchmark-suite.schema.json"); cerr != nil {
		return nil, cerr
	}
	if out.benchmarkTask, cerr = compile(upstreamBaseURL + "benchmark-task.schema.json"); cerr != nil {
		return nil, cerr
	}

	if out.extFactory, cerr = compile(contractBase + "opengent.schema.json#/$defs/factoryExtension"); cerr != nil {
		return nil, cerr
	}
	if out.extRepository, cerr = compile(contractBase + "opengent.schema.json#/$defs/repositoryExtension"); cerr != nil {
		return nil, cerr
	}
	if out.extWorker, cerr = compile(contractBase + "opengent.schema.json#/$defs/workerExtension"); cerr != nil {
		return nil, cerr
	}
	if out.extScorer, cerr = compile(contractBase + "opengent.schema.json#/$defs/scorerExtension"); cerr != nil {
		return nil, cerr
	}
	if out.extAutomation, cerr = compile(contractBase + "opengent.schema.json#/$defs/automationExtension"); cerr != nil {
		return nil, cerr
	}
	if out.stageResult, cerr = compile(contractBase + "stage-result.schema.json"); cerr != nil {
		return nil, cerr
	}
	if out.ledgerEvent, cerr = compile(contractBase + "ledger-event.schema.json"); cerr != nil {
		return nil, cerr
	}
	if err := verifyContractSchemaStrength(out); err != nil {
		return nil, err
	}
	compiledSchemasCache.Store(cacheKey, out)
	return out, nil
}

func verifyContractSchemaStrength(s *compiledSchemas) error {
	mustReject := func(name string, schema *jsonschema.Schema, sample any) error {
		if err := schema.Validate(sample); err == nil {
			return fmt.Errorf("contract schema %s is too permissive (accepted invalid sentinel payload)", name)
		}
		return nil
	}
	mustAccept := func(name string, schema *jsonschema.Schema, sample any) error {
		if err := schema.Validate(sample); err != nil {
			return fmt.Errorf("contract schema %s is overly restrictive (rejected valid sentinel payload): %w", name, err)
		}
		return nil
	}

	if err := mustReject("opengent.schema.json#factoryExtension", s.extFactory, map[string]any{}); err != nil {
		return err
	}
	if err := mustReject("stage-result.schema.json", s.stageResult, map[string]any{}); err != nil {
		return err
	}
	if err := mustReject("stage-result.schema.json (empty implement.checks)", s.stageResult, map[string]any{
		"stage":           "implement",
		"baseRevision":    "1234567",
		"diffFingerprint": "1234567",
		"checks":          []any{},
	}); err != nil {
		return err
	}
	if err := mustReject("stage-result.schema.json (approved with blocker)", s.stageResult, map[string]any{
		"stage":            "review",
		"reviewedRevision": "1234567",
		"verdict":          "approved",
		"findings": []any{
			map[string]any{"severity": "blocker", "category": "c", "evidence": "e", "requiredAction": "a"},
		},
	}); err != nil {
		return err
	}
	if err := mustAccept("stage-result.schema.json (valid review)", s.stageResult, map[string]any{
		"stage":            "review",
		"reviewedRevision": "1234567",
		"verdict":          "approved",
		"findings":         []any{},
	}); err != nil {
		return err
	}
	if err := mustReject("stage-result.schema.json (empty reviewers array)", s.stageResult, map[string]any{
		"stage":            "review",
		"reviewedRevision": "1234567",
		"verdict":          "approved",
		"reviewers":        []any{},
		"findings":         []any{},
	}); err != nil {
		return err
	}
	if err := mustReject("stage-result.schema.json (single review missing reviewers)", s.stageResult, map[string]any{
		"stage":            "review",
		"reviewMode":       "single",
		"reviewedRevision": "1234567",
		"verdict":          "approved",
		"findings":         []any{},
	}); err != nil {
		return err
	}
	if err := mustReject("stage-result.schema.json (single review with 2 reviewers)", s.stageResult, map[string]any{
		"stage":            "review",
		"reviewMode":       "single",
		"reviewedRevision": "1234567",
		"verdict":          "approved",
		"reviewers": []any{
			map[string]any{"model": "auto/gpt-6.3-astra", "reviewedRevision": "1234567", "verdict": "approved", "threadLink": "[r1](t3-thread://v2/env/t1)"},
			map[string]any{"model": "gemini-4-neon", "reviewedRevision": "1234567", "verdict": "approved", "threadLink": "[r2](t3-thread://v2/env/t2)"},
		},
		"findings": []any{},
	}); err != nil {
		return err
	}
	if err := mustReject("stage-result.schema.json (single approved with non-approved reviewer)", s.stageResult, map[string]any{
		"stage":            "review",
		"reviewMode":       "single",
		"reviewedRevision": "1234567",
		"verdict":          "approved",
		"reviewers": []any{
			map[string]any{"model": "auto/gpt-6.3-astra", "reviewedRevision": "1234567", "verdict": "changes_requested", "threadLink": "[r1](t3-thread://v2/env/t1)"},
		},
		"findings": []any{},
	}); err != nil {
		return err
	}
	if err := mustReject("stage-result.schema.json (single approved with should_fix)", s.stageResult, map[string]any{
		"stage":            "review",
		"reviewMode":       "single",
		"reviewedRevision": "1234567",
		"verdict":          "approved",
		"reviewers": []any{
			map[string]any{"model": "auto/gpt-6.3-astra", "reviewedRevision": "1234567", "verdict": "approved", "threadLink": "[r1](t3-thread://v2/env/t1)"},
		},
		"findings": []any{
			map[string]any{"severity": "should_fix", "category": "c", "evidence": "e", "requiredAction": "a"},
		},
	}); err != nil {
		return err
	}
	if err := mustAccept("stage-result.schema.json (valid single GPT review)", s.stageResult, map[string]any{
		"stage":            "review",
		"reviewMode":       "single",
		"reviewedRevision": "1234567",
		"verdict":          "approved",
		"reviewers": []any{
			map[string]any{"model": "auto/gpt-6.3-astra", "reviewedRevision": "1234567", "verdict": "approved", "threadLink": "[r1](t3-thread://v2/env/t1)"},
		},
		"findings": []any{},
	}); err != nil {
		return err
	}
	if err := mustReject("stage-result.schema.json (dual review with 1 reviewer)", s.stageResult, map[string]any{
		"stage":            "review",
		"reviewMode":       "dual",
		"reviewedRevision": "1234567",
		"verdict":          "approved",
		"reviewers": []any{
			map[string]any{"model": "auto/gpt-6.3-astra", "reviewedRevision": "1234567", "verdict": "approved", "threadLink": "[r1](t3-thread://v2/env/t1)"},
		},
		"findings": []any{},
	}); err != nil {
		return err
	}
	if err := mustReject("stage-result.schema.json (dual review missing threadLink)", s.stageResult, map[string]any{
		"stage":            "review",
		"reviewMode":       "dual",
		"reviewedRevision": "1234567",
		"verdict":          "approved",
		"reviewers": []any{
			map[string]any{"model": "gemini-4-neon", "reviewedRevision": "1234567", "verdict": "approved"},
			map[string]any{"model": "auto/gpt-6.3-astra", "reviewedRevision": "1234567", "verdict": "approved"},
		},
		"findings": []any{},
	}); err != nil {
		return err
	}
	if err := mustReject("stage-result.schema.json (dual approved with non-approved reviewer)", s.stageResult, map[string]any{
		"stage":            "review",
		"reviewMode":       "dual",
		"reviewedRevision": "1234567",
		"verdict":          "approved",
		"reviewers": []any{
			map[string]any{"model": "gemini-4-neon", "reviewedRevision": "1234567", "verdict": "approved", "threadLink": "[r1](t3-thread://v2/env/t1)"},
			map[string]any{"model": "auto/gpt-6.3-astra", "reviewedRevision": "1234567", "verdict": "changes_requested", "threadLink": "[r2](t3-thread://v2/env/t2)"},
		},
		"findings": []any{},
	}); err != nil {
		return err
	}
	if err := mustReject("stage-result.schema.json (dual approved with should_fix)", s.stageResult, map[string]any{
		"stage":            "review",
		"reviewMode":       "dual",
		"reviewedRevision": "1234567",
		"verdict":          "approved",
		"reviewers": []any{
			map[string]any{"model": "gemini-4-neon", "reviewedRevision": "1234567", "verdict": "approved", "threadLink": "[r1](t3-thread://v2/env/t1)"},
			map[string]any{"model": "auto/gpt-6.3-astra", "reviewedRevision": "1234567", "verdict": "approved", "threadLink": "[r2](t3-thread://v2/env/t2)"},
		},
		"findings": []any{
			map[string]any{"severity": "should_fix", "category": "c", "evidence": "e", "requiredAction": "a"},
		},
	}); err != nil {
		return err
	}
	if err := mustAccept("stage-result.schema.json (valid dual review)", s.stageResult, map[string]any{
		"stage":            "review",
		"reviewMode":       "dual",
		"reviewedRevision": "1234567",
		"verdict":          "approved",
		"reviewers": []any{
			map[string]any{"model": "gemini-4-neon", "reviewedRevision": "1234567", "verdict": "approved", "threadLink": "[r1](t3-thread://v2/env/t1)"},
			map[string]any{"model": "auto/gpt-6.3-astra", "reviewedRevision": "1234567", "verdict": "approved", "threadLink": "[r2](t3-thread://v2/env/t2)"},
		},
		"findings": []any{},
	}); err != nil {
		return err
	}
	if err := mustReject("ledger-event.schema.json (empty object)", s.ledgerEvent, map[string]any{}); err != nil {
		return err
	}
	if err := mustReject("ledger-event.schema.json (unknown field)", s.ledgerEvent, map[string]any{
		"schemaVersion": json.Number("2"),
		"event":         "task_scored",
		"eventId":       "evt_12345678",
		"recordedAt":    "2026-12-12T00:00:00Z",
		"projectId":     "proj-1",
		"unknownField":  true,
	}); err != nil {
		return err
	}
	if err := mustAccept("ledger-event.schema.json (valid task_scored)", s.ledgerEvent, map[string]any{
		"schemaVersion": json.Number("2"),
		"event":         "task_scored",
		"eventId":       "evt_12345678",
		"recordedAt":    "2026-12-12T00:00:00Z",
		"projectId":     "proj-1",
		"source":        "live",
		"task": map[string]any{
			"rootThreadId": "th-1",
			"runId":        "run-1",
			"status":       "completed",
		},
		"scores": map[string]any{
			"efficiency": map[string]any{
				"version":      json.Number("1"),
				"rubricDigest": "sha256:12345678",
				"label":        "highly_efficient",
				"score":        json.Number("1"),
				"passingScore": json.Number("0.5"),
				"passed":       true,
				"applicable":   true,
				"category":     "pass",
			},
		},
		"evidenceComplete": true,
	}); err != nil {
		return err
	}
	return nil
}

// external: santhosh-tekuri/jsonschema/v6 only accepts JSON-native Go types (map[string]any, []any, float64/json.Number, bool, string, nil).
func normalizeForJSON(v any) (any, error) {
	return normalizeValueForJSON(v, 0)
}

func normalizeValueForJSON(v any, depth int) (any, error) {
	if depth > 64 {
		return normalizeForJSONSlow(v)
	}
	switch val := v.(type) {
	case nil, bool:
		return val, nil
	case string:
		if !utf8.ValidString(val) {
			return normalizeForJSONSlow(v)
		}
		return val, nil
	case int:
		return json.Number(strconv.FormatInt(int64(val), 10)), nil
	case int64:
		return json.Number(strconv.FormatInt(val, 10)), nil
	case int32:
		return json.Number(strconv.FormatInt(int64(val), 10)), nil
	case int16:
		return json.Number(strconv.FormatInt(int64(val), 10)), nil
	case int8:
		return json.Number(strconv.FormatInt(int64(val), 10)), nil
	case uint:
		return json.Number(strconv.FormatUint(uint64(val), 10)), nil
	case uint64:
		return json.Number(strconv.FormatUint(val, 10)), nil
	case uint32:
		return json.Number(strconv.FormatUint(uint64(val), 10)), nil
	case uint16:
		return json.Number(strconv.FormatUint(uint64(val), 10)), nil
	case uint8:
		return json.Number(strconv.FormatUint(uint64(val), 10)), nil
	case map[string]any:
		if val == nil {
			return nil, nil
		}
		for k := range val {
			if !utf8.ValidString(k) {
				return normalizeForJSONSlow(v)
			}
		}
		out := make(map[string]any, len(val))
		for k, elem := range val {
			normElem, err := normalizeValueForJSON(elem, depth+1)
			if err != nil {
				return nil, err
			}
			out[k] = normElem
		}
		return out, nil
	case []any:
		if val == nil {
			return nil, nil
		}
		out := make([]any, len(val))
		for i, elem := range val {
			normElem, err := normalizeValueForJSON(elem, depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = normElem
		}
		return out, nil
	default:
		return normalizeForJSONSlow(v)
	}
}

func normalizeForJSONSlow(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal for schema validation: %w", err)
	}
	var out any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("decode normalized json: %w", err)
	}
	return out, nil
}
