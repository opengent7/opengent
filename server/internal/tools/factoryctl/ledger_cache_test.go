package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestDecodeAndValidateLedgerLinePayloadCacheBoundaryMatrix(t *testing.T) {
	t.Parallel()
	repo := copyFactoryFixture(t)
	loaded, err := LoadAndValidateFactory(repo)
	if err != nil {
		t.Fatalf("LoadAndValidateFactory: %v", err)
	}

	raw := []byte(`{"schemaVersion":2,"event":"task_scored","eventId":"evt_cache_1","recordedAt":"2026-12-10T10:00:00Z","projectId":"proj_cache","source":"live","task":{"rootThreadId":"thread:project:proj_cache:t1","runId":"run_1","kind":"implementation","finishedAt":"2026-12-10T09:59:00Z","status":"completed"},"factory":{"revision":"rev1","digest":"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","judgeDriver":"codex","judgeModel":"gpt-6.3"},"scores":{"efficiency":{"version":1,"rubricDigest":"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","label":"highly_efficient","score":1,"passingScore":0.5,"passed":true,"applicable":true,"category":"pass","evidenceRefs":["ref-a","ref-b"],"summary":"clean"},"test-quality":{"version":1,"rubricDigest":"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","label":"well_tested","score":1,"passingScore":0.5,"passed":true,"applicable":true,"category":"pass","evidenceRefs":[],"summary":"tested"}},"signals":{"toolFailures":1,"avoidableRetries":0,"fullSuiteReruns":0,"userCorrections":0},"evidenceComplete":true,"finding":{"category":"perf","categories":["perf"],"taskKeys":[],"refType":"pr","refUrl":"https://github.com/opengent7/opengent/pull/1","note":"ok"}}`)

	first, err := decodeAndValidateLedgerLinePayload(loaded, raw)
	if err != nil {
		t.Fatalf("first decode failed: %v", err)
	}
	if first.Scores["test-quality"].EvidenceRefs == nil || len(first.Scores["test-quality"].EvidenceRefs) != 0 {
		t.Fatalf("expected non-nil empty EvidenceRefs on first decode, got %#v", first.Scores["test-quality"].EvidenceRefs)
	}
	if first.Finding == nil || first.Finding.TaskKeys == nil || len(first.Finding.TaskKeys) != 0 {
		t.Fatalf("expected non-nil empty TaskKeys on first decode, got %#v", first.Finding)
	}

	snapshot := cloneLedgerEvent(first)

	first.Task.RunID = "mutated-run"
	first.Factory.Revision = "mutated-rev"
	sc := first.Scores["efficiency"]
	sc.EvidenceRefs[0] = "mutated-ref"
	first.Scores["efficiency"] = sc
	first.Scores["injected"] = LedgerScore{Label: "bad"}
	first.Signals.ToolFailures = 999
	*first.EvidenceComplete = false
	first.Finding.Categories[0] = "mutated-cat"

	second, err := decodeAndValidateLedgerLinePayload(loaded, raw)
	if err != nil {
		t.Fatalf("second decode failed: %v", err)
	}
	if !reflect.DeepEqual(second, snapshot) {
		t.Fatalf("cached entry was poisoned by caller mutation:\ngot =%#v\nwant=%#v", second, snapshot)
	}
	if second.Scores["test-quality"].EvidenceRefs == nil {
		t.Fatalf("cached clone lost non-nil empty EvidenceRefs slice")
	}
	if second.Finding.TaskKeys == nil {
		t.Fatalf("cached clone lost non-nil empty TaskKeys slice")
	}

	strictSchemaJSON := `{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object","required":["mustNotExist"]}`
	c := jsonschema.NewCompiler()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader([]byte(strictSchemaJSON)))
	if err != nil {
		t.Fatalf("unmarshal strict schema: %v", err)
	}
	if err := c.AddResource("https://example.local/strict.json", doc); err != nil {
		t.Fatalf("add strict schema: %v", err)
	}
	strictSchema, err := c.Compile("https://example.local/strict.json")
	if err != nil {
		t.Fatalf("compile strict schema: %v", err)
	}

	strictLoadedKeyed := &LoadedFactory{
		Schemas: &compiledSchemas{
			cacheKey:    schemaCacheKey([]byte("a"), []byte("b"), []byte(strictSchemaJSON)),
			ledgerEvent: strictSchema,
		},
	}
	if _, err := decodeAndValidateLedgerLinePayload(strictLoadedKeyed, raw); err == nil {
		t.Fatalf("expected keyed strict schema to reject cached line")
	}

	strictLoadedUnkeyed := &LoadedFactory{
		Schemas: &compiledSchemas{
			ledgerEvent: strictSchema,
		},
	}
	if _, err := decodeAndValidateLedgerLinePayload(strictLoadedUnkeyed, raw); err == nil {
		t.Fatalf("expected unkeyed custom schema to bypass cache and reject line")
	}

	permissiveSchemaJSON := `{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object"}`
	pc := jsonschema.NewCompiler()
	pdoc, err := jsonschema.UnmarshalJSON(bytes.NewReader([]byte(permissiveSchemaJSON)))
	if err != nil {
		t.Fatalf("unmarshal permissive schema: %v", err)
	}
	if err := pc.AddResource("https://example.local/permissive.json", pdoc); err != nil {
		t.Fatalf("add permissive schema: %v", err)
	}
	permissiveSchema, err := pc.Compile("https://example.local/permissive.json")
	if err != nil {
		t.Fatalf("compile permissive schema: %v", err)
	}
	permissiveUnkeyed := &LoadedFactory{Schemas: &compiledSchemas{ledgerEvent: permissiveSchema}}
	if _, err := decodeAndValidateLedgerLinePayload(permissiveUnkeyed, raw); err != nil {
		t.Fatalf("permissive unkeyed schema failed: %v", err)
	}
	if _, err := decodeAndValidateLedgerLinePayload(strictLoadedUnkeyed, raw); err == nil {
		t.Fatalf("distinct unkeyed schemas must not share cache entries")
	}

	secretLine := bytes.ReplaceAll(raw, []byte(`"clean"`), []byte(`"sk-ant-secretvalue1234567890"`))
	for range 2 {
		if _, err := decodeAndValidateLedgerLinePayload(loaded, secretLine); err == nil {
			t.Fatalf("expected secret line to be rejected and never cached")
		}
	}

	if _, err := decodeAndValidateLedgerLinePayload(loaded, []byte("{not-json")); err == nil {
		t.Fatalf("expected malformed JSON to fail")
	}

	oversized := []byte(`{"summary":"` + strings.Repeat("a", maxLedgerLineBytes) + `"}`)
	if _, err := decodeAndValidateLedgerLinePayload(loaded, oversized); err == nil {
		t.Fatalf("expected oversized line to fail")
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for g := range 16 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for iter := range 25 {
				got, gerr := decodeAndValidateLedgerLinePayload(loaded, raw)
				if gerr != nil {
					errCh <- gerr
					return
				}
				if got.EventID != "evt_cache_1" {
					errCh <- json.Unmarshal([]byte("bad"), &got)
					return
				}
				got.EventID = "worker-mutated"
				if got.Task != nil {
					got.Task.RunID = "mut"
				}
				_ = worker
				_ = iter
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for gerr := range errCh {
		t.Fatalf("concurrent cache access failed: %v", gerr)
	}
}
