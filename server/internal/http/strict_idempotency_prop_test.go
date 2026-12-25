package http

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/envid"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/pkg/proptest"
	"github.com/opengent7/opengent/server/internal/service"
)

func flipKeyCase(g *proptest.Gen, key string) string {
	if g.Bool() {
		if strings.ContainsRune(key, 's') {
			return strings.Replace(key, "s", "\u017f", 1)
		}
		if strings.ContainsRune(key, 'k') {
			return strings.Replace(key, "k", "\u212a", 1)
		}
	}
	b := []byte(key)
	for i := range b {
		if b[i] >= 'a' && b[i] <= 'z' {
			b[i] -= 'a' - 'A'
			return string(b)
		}
	}
	return strings.ToUpper(key)
}

func TestPropValidateStrictJSONObjectMutations(t *testing.T) {
	reqType := reflect.TypeFor[gen.ResetModelRouteGroupCooldownRequest]()

	type fieldEntry struct {
		key string
		val string
	}

	proptest.Check(t, 300, func(t *testing.T, g *proptest.Gen) {
		pool := []fieldEntry{
			{"expected_revision_id", fmt.Sprintf("%q", "mrr_"+g.AlphaNum(4, 10))},
			{"member_id", fmt.Sprintf("%q", "mrm_"+g.AlphaNum(4, 10))},
			{"provider_id", fmt.Sprintf("%q", "mgw_"+g.AlphaNum(4, 10))},
			{"account_id", fmt.Sprintf("%q", "mga_"+g.AlphaNum(4, 10))},
			{"backend_model", fmt.Sprintf("%q", "gpt-"+g.AlphaNum(2, 8))},
			{"protocol", fmt.Sprintf("%q", proptest.OneOf(g, "chat", "responses", "messages"))},
			{"reset_drain", proptest.OneOf(g, "true", "false")},
			{"drain_only", proptest.OneOf(g, "true", "false")},
		}
		shuffled := proptest.Shuffle(g, pool)
		n := g.Int(1, len(shuffled))
		chosen := shuffled[:n]

		buildObj := func(entries []fieldEntry) []byte {
			var sb strings.Builder
			sb.WriteByte('{')
			for i, e := range entries {
				if i > 0 {
					sb.WriteByte(',')
				}
				fmt.Fprintf(&sb, "%q:%s", e.key, e.val)
			}
			sb.WriteByte('}')
			return []byte(sb.String())
		}

		valid := buildObj(chosen)
		if err := validateStrictNestedJSON[gen.ResetModelRouteGroupCooldownRequest](valid, reqType, nil); err != nil {
			t.Fatalf("valid JSON rejected: %s -> %v", valid, err)
		}

		unknownKey := "unk_" + strings.ToLower(g.AlphaNum(3, 8))
		withUnknown := buildObj(append(append([]fieldEntry(nil), chosen...), fieldEntry{unknownKey, `"x"`}))
		if err := validateStrictNestedJSON[gen.ResetModelRouteGroupCooldownRequest](withUnknown, reqType, nil); err == nil || err.Code != errs.CodeInvalidArgument {
			t.Fatalf("unknown field accepted: %s -> %v", withUnknown, err)
		}

		dupTarget := chosen[g.Int(0, len(chosen)-1)]
		withDup := buildObj(append(append([]fieldEntry(nil), chosen...), dupTarget))
		if err := validateStrictNestedJSON[gen.ResetModelRouteGroupCooldownRequest](withDup, reqType, nil); err == nil || err.Code != errs.CodeInvalidArgument {
			t.Fatalf("duplicate key accepted: %s -> %v", withDup, err)
		}

		folded := append([]fieldEntry(nil), chosen...)
		idx := g.Int(0, len(folded)-1)
		folded[idx].key = flipKeyCase(g, folded[idx].key)
		withFolded := buildObj(folded)
		if err := validateStrictNestedJSON[gen.ResetModelRouteGroupCooldownRequest](withFolded, reqType, nil); err == nil || err.Code != errs.CodeInvalidArgument {
			t.Fatalf("folded-case key accepted: %s -> %v", withFolded, err)
		}

		nulled := append([]fieldEntry(nil), chosen...)
		nulled[g.Int(0, len(nulled)-1)].val = "null"
		withNull := buildObj(nulled)
		if err := validateStrictNestedJSON[gen.ResetModelRouteGroupCooldownRequest](withNull, reqType, nil); err == nil || err.Code != errs.CodeInvalidArgument {
			t.Fatalf("explicit null accepted: %s -> %v", withNull, err)
		}

		trailer := proptest.OneOf(g, "{}", " []", " true", " 123", ` "extra"`, " null")
		withTrailing := append(append([]byte(nil), valid...), []byte(trailer)...)
		if err := validateStrictNestedJSON[gen.ResetModelRouteGroupCooldownRequest](withTrailing, reqType, nil); err == nil || err.Code != errs.CodeInvalidArgument {
			t.Fatalf("trailing tokens accepted: %s -> %v", withTrailing, err)
		}
	})
}

func TestPropValidateStrictNestedJSONMutations(t *testing.T) {
	reqType := reflect.TypeFor[gen.CreateModelGatewayPolicyRequest]()
	required := map[string][]string{
		"":                           {"name", "actions"},
		"conditions.time_window_utc": {"start_hour", "end_hour"},
	}

	proptest.Check(t, 250, func(t *testing.T, g *proptest.Gen) {
		name := g.AlphaNum(2, 16)
		startH := g.Int(0, 23)
		endH := g.Int(0, 23)
		capTok := g.Int(64, 8192)
		slug := "claude-" + g.AlphaNum(1, 6)

		valid := fmt.Sprintf(
			`{"name":%q,"enabled":true,"priority":%d,"mode":"enforce","conditions":{"model_slugs":[%q],"time_window_utc":{"start_hour":%d,"end_hour":%d}},"actions":{"cap_max_tokens":%d}}`,
			name, g.Int(0, 100), slug, startH, endH, capTok,
		)
		if err := validateStrictNestedJSON[gen.CreateModelGatewayPolicyRequest]([]byte(valid), reqType, required); err != nil {
			t.Fatalf("valid nested JSON rejected: %s -> %v", valid, err)
		}

		mutKind := g.Int(0, 6)
		var mutated string
		switch mutKind {
		case 0:
			mutated = strings.Replace(valid, `"model_slugs":`, fmt.Sprintf(`"extra_%s":1,"model_slugs":`, g.AlphaNum(2, 5)), 1)
		case 1:
			mutated = strings.Replace(valid, fmt.Sprintf(`"cap_max_tokens":%d`, capTok), fmt.Sprintf(`"cap_max_tokens":%d,"cap_max_tokens":%d`, capTok, capTok+1), 1)
		case 2:
			folded := flipKeyCase(g, "model_slugs")
			mutated = strings.Replace(valid, `"model_slugs"`, fmt.Sprintf("%q", folded), 1)
		case 3:
			folded := flipKeyCase(g, "start_hour")
			mutated = strings.Replace(valid, `"start_hour"`, fmt.Sprintf("%q", folded), 1)
		case 4:
			mutated = strings.Replace(valid, fmt.Sprintf(`[%q]`, slug), fmt.Sprintf(`[%q,null]`, slug), 1)
		case 5:
			mutated = strings.Replace(valid, fmt.Sprintf(`,"end_hour":%d`, endH), "", 1)
		case 6:
			mutated = valid + proptest.OneOf(g, "{}", " null", " 0")
		}
		if err := validateStrictNestedJSON[gen.CreateModelGatewayPolicyRequest]([]byte(mutated), reqType, required); err == nil || err.Code != errs.CodeInvalidArgument {
			t.Fatalf("mutated nested JSON (kind=%d) accepted: %s -> %v", mutKind, mutated, err)
		}
	})
}

func TestPropRegateEnvironmentPrecisionAndIdempotence(t *testing.T) {
	proptest.Check(t, 300, func(t *testing.T, g *proptest.Gen) {
		instID := ids.New(ids.Instance)
		status := proptest.OneOf(g, http.StatusOK, http.StatusCreated, http.StatusAccepted, http.StatusBadRequest, http.StatusConflict)
		hdr := http.Header{
			"Content-Type":   {"application/json"},
			"Content-Length": {"123"},
			"X-Custom":       {g.AlphaNum(3, 10)},
		}

		kind := g.Int(0, 4)
		var payload map[string]any
		switch kind {
		case 0:
			payload = map[string]any{
				"id":            instID,
				"desired_state": proptest.OneOf(g, "running", "stopped"),
				"name":          g.AlphaNum(3, 12),
				"labels": map[string]any{
					"id":            ids.New(ids.Instance),
					"desired_state": "running",
					"env":           "prod",
				},
			}
			if g.Bool() {
				payload["environment_id_status"] = "ready"
				payload["environment_id_pending"] = false
			}
		case 1:
			inst := map[string]any{
				"id":            instID,
				"desired_state": "running",
				"labels":        map[string]any{"k": g.AlphaNum(2, 8)},
			}
			if g.Bool() {
				inst["environment_id"] = "env_existing_" + g.AlphaNum(4, 8)
			}
			payload = map[string]any{
				"instance": inst,
				"metadata": map[string]any{
					"id":            ids.New(ids.Instance),
					"desired_state": "running",
					"note":          "must not be mutated",
				},
			}
		case 2:
			payload = map[string]any{
				"id":   "prj_" + g.AlphaNum(8, 12),
				"name": g.AlphaNum(3, 10),
				"labels": map[string]any{
					"id":            instID,
					"desired_state": "running",
					"ref":           instID,
				},
				"nested": map[string]any{
					"instance": map[string]any{
						"id":            instID,
						"desired_state": "running",
					},
				},
			}
		case 3:
			payload = map[string]any{
				"id":     instID,
				"status": "ok",
				"labels": map[string]any{"desired_state": "running"},
			}
		case 4:
			payload = map[string]any{
				"instance": map[string]any{
					"id":            "usr_" + g.AlphaNum(8, 12),
					"desired_state": "running",
					"note":          instID,
				},
			}
		}

		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		in := service.CachedHTTPResponse{Status: status, Header: hdr.Clone(), Body: raw}
		out1 := regateEnvironment(in)
		out2 := regateEnvironment(out1)

		if out1.Status != out2.Status || !bytes.Equal(out1.Body, out2.Body) || !reflect.DeepEqual(out1.Header, out2.Header) {
			t.Fatalf("regateEnvironment not idempotent:\nout1=%s\nout2=%s", out1.Body, out2.Body)
		}

		isMutatable := status < http.StatusBadRequest && (kind == 0 || kind == 1)
		if !isMutatable {
			if !bytes.Equal(out1.Body, in.Body) {
				t.Fatalf("non-instance/error response mutated (kind=%d status=%d):\nin =%s\nout=%s", kind, status, in.Body, out1.Body)
			}
			return
		}

		if out1.Header.Get("Content-Length") != "" {
			t.Fatalf("Content-Length was not stripped after mutation")
		}
		var doc map[string]any
		if err := json.Unmarshal(out1.Body, &doc); err != nil {
			t.Fatalf("unmarshal regated body: %v", err)
		}
		switch kind {
		case 0:
			if doc["environment_id_status"] != "confirming" || doc["environment_id_pending"] != true {
				t.Fatalf("top-level instance not regated: %v", doc)
			}
			if doc["environment_id"] != envid.ForInstance(instID) {
				t.Fatalf("top-level environment_id = %v, want %q", doc["environment_id"], envid.ForInstance(instID))
			}
			labels := doc["labels"].(map[string]any)
			if _, touched := labels["environment_id_status"]; touched {
				t.Fatalf("nested labels map was unexpectedly mutated: %v", labels)
			}
		case 1:
			inst := doc["instance"].(map[string]any)
			if inst["environment_id_status"] != "confirming" || inst["environment_id_pending"] != true {
				t.Fatalf("wrapped instance not regated: %v", inst)
			}
			if _, ok := inst["environment_id"].(string); !ok {
				t.Fatalf("wrapped instance missing environment_id: %v", inst)
			}
			meta := doc["metadata"].(map[string]any)
			if _, touched := meta["environment_id_status"]; touched {
				t.Fatalf("sibling metadata map was unexpectedly mutated: %v", meta)
			}
		}
	})
}
