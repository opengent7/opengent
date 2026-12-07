package translate

import (
	"encoding/json"
	"testing"
	"time"
)

func TestObjectSchemaCyclicAndDAGDefsDoNotBlowUp(t *testing.T) {
	// Self-referential $defs with high branching factor (formerly O(B^8) CPU hang).
	cyclic := []byte(`{
		"$defs": {
			"d": {
				"anyOf": [
					{"$ref": "#/$defs/d"}, {"$ref": "#/$defs/d"}, {"$ref": "#/$defs/d"}, {"$ref": "#/$defs/d"},
					{"$ref": "#/$defs/d"}, {"$ref": "#/$defs/d"}, {"$ref": "#/$defs/d"}, {"$ref": "#/$defs/d"},
					{"$ref": "#/$defs/d"}, {"$ref": "#/$defs/d"}, {"$ref": "#/$defs/d"}, {"$ref": "#/$defs/d"}
				]
			}
		},
		"anyOf": [{"$ref": "#/$defs/d"}]
	}`)
	start := time.Now()
	_ = objectSchema(cyclic)
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("cyclic $defs took %v, expected bounded fast completion", elapsed)
	}

	// Non-cyclic exponential DAG with shared properties map (formerly mutated $defs in place and exploded memory).
	dag := []byte(`{
		"$defs": {
			"d7": {"type": "object", "properties": {"x": {"type": "string"}}},
			"d6": {"anyOf": [{"$ref": "#/$defs/d7"}, {"$ref": "#/$defs/d7"}, {"$ref": "#/$defs/d7"}, {"$ref": "#/$defs/d7"}]},
			"d5": {"anyOf": [{"$ref": "#/$defs/d6"}, {"$ref": "#/$defs/d6"}, {"$ref": "#/$defs/d6"}, {"$ref": "#/$defs/d6"}]},
			"d4": {"anyOf": [{"$ref": "#/$defs/d5"}, {"$ref": "#/$defs/d5"}, {"$ref": "#/$defs/d5"}, {"$ref": "#/$defs/d5"}]},
			"d3": {"anyOf": [{"$ref": "#/$defs/d4"}, {"$ref": "#/$defs/d4"}, {"$ref": "#/$defs/d4"}, {"$ref": "#/$defs/d4"}]},
			"d2": {"anyOf": [{"$ref": "#/$defs/d3"}, {"$ref": "#/$defs/d3"}, {"$ref": "#/$defs/d3"}, {"$ref": "#/$defs/d3"}]},
			"d1": {"anyOf": [{"$ref": "#/$defs/d2"}, {"$ref": "#/$defs/d2"}, {"$ref": "#/$defs/d2"}, {"$ref": "#/$defs/d2"}]}
		},
		"anyOf": [{"$ref": "#/$defs/d1"}, {"$ref": "#/$defs/d1"}]
	}`)
	start = time.Now()
	out := objectSchema(dag)
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("DAG $defs took %v, expected bounded fast completion", elapsed)
	}
	if len(out) > 64<<10 {
		t.Fatalf("DAG schema expanded to %d bytes", len(out))
	}

	// Verify normal nested union still flattens without mutating $defs in place.
	normal := []byte(`{
		"$defs": {
			"a": {"type": "object", "properties": {"x": {"type": "string"}}, "required": ["x"]},
			"b": {"type": "object", "properties": {"y": {"type": "integer"}}}
		},
		"anyOf": [{"$ref": "#/$defs/a"}, {"$ref": "#/$defs/b"}]
	}`)
	got := objectSchema(normal)
	var parsed map[string]any
	if err := json.Unmarshal(got, &parsed); err != nil {
		t.Fatalf("unmarshal flattened schema: %v", err)
	}
	if parsed["type"] != "object" {
		t.Fatalf("type = %v, want object", parsed["type"])
	}
	props, _ := parsed["properties"].(map[string]any)
	if _, ok := props["x"]; !ok {
		t.Fatalf("missing property x in %v", props)
	}
	if _, ok := props["y"]; !ok {
		t.Fatalf("missing property y in %v", props)
	}
}
