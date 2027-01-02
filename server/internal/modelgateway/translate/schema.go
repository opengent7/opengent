// 来源：yetone/magpie internal/provider/grok.go 的 ObjectRoot / objectRootIn / nestedUnion / appendDistinct / grokRef /
// FlatName 与 internal/gateway/anthropic.go 的 objectSchema、newID@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie）。

package translate

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func newID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func flatName(namespace, name string) string {
	flat := namespace + "__" + name
	if len(flat) <= 64 {
		return flat
	}
	sum := sha256.Sum256([]byte(namespace + "\x00" + name))
	return flat[:55] + "_" + hex.EncodeToString(sum[:4])
}

const (
	maxSchemaDepth        = 8
	maxSchemaFlattenSteps = 256
	maxSchemaBranches     = 64
	maxSchemaWorkBudget   = 256 << 10
)

type schemaFoldKey struct {
	ref   string
	depth int
}

type schemaFlattenState struct {
	steps    int
	left     int
	exceeded bool
	visiting map[string]bool
	folded   map[schemaFoldKey]map[string]any
}

func (st *schemaFlattenState) spend(cost int) bool {
	if st.exceeded {
		return false
	}
	st.left -= cost
	if st.left < 0 {
		st.exceeded = true
		return false
	}
	return true
}

func objectSchemaIsAlreadyObjectRoot(schema []byte) bool {
	hasTypeObject := false
	hasUnion := false
	ok := wire.VisitObjectFields(schema, func(f wire.TopLevelField) bool {
		switch {
		case f.KeyEquals(schema, "anyOf"), f.KeyEquals(schema, "oneOf"), f.KeyEquals(schema, "allOf"):
			hasUnion = true
			return false
		case f.KeyEquals(schema, "type"):
			hasTypeObject = wire.JSONStringEquals(f.ValRaw(schema), "object")
		}
		return true
	})
	if !ok || hasUnion {
		return false
	}
	return hasTypeObject || !bytes.Contains(schema, []byte(`Of"`))
}

// external: Anthropic rejects tool input_schema roots containing top-level anyOf/oneOf/allOf unions.
func objectSchema(schema json.RawMessage) json.RawMessage {
	if objectSchemaIsAlreadyObjectRoot(schema) {
		return schema
	}
	var m map[string]any
	if json.Unmarshal(schema, &m) != nil || !objectRoot(m) {
		return schema
	}
	b, err := json.Marshal(m)
	if err != nil {
		return schema
	}
	return b
}

func objectRoot(ps map[string]any) bool {
	st := &schemaFlattenState{left: maxSchemaWorkBudget}
	ok := objectRootIn(ps, ps, 0, st)
	return ok && !st.exceeded
}

func objectRootIn(root, ps map[string]any, depth int, st *schemaFlattenState) bool {
	if st.exceeded {
		return false
	}
	st.steps++
	if st.steps > maxSchemaFlattenSteps {
		st.exceeded = true
		return false
	}
	_, any1 := ps["anyOf"]
	_, one := ps["oneOf"]
	_, all := ps["allOf"]
	if ps["type"] == "object" && !any1 && !one && !all {
		return false
	}
	var props map[string]any
	if existing, _ := ps["properties"].(map[string]any); existing != nil {
		props = maps.Clone(existing)
	} else {
		props = map[string]any{}
	}
	var required []any
	if r, ok := ps["required"].([]any); ok {
		required = slices.Clone(r)
	}
	list, _ := ps["allOf"].([]any)
	allOfRefs := map[string]bool{}
	for _, b := range list {
		bm, _ := b.(map[string]any)
		bm, refKey := schemaRef(root, bm)
		if bm == nil {
			continue
		}
		if refKey != "" {
			if allOfRefs[refKey] || st.visiting[refKey] {
				continue
			}
			allOfRefs[refKey] = true
		}
		bp, _ := bm["properties"].(map[string]any)
		br, _ := bm["required"].([]any)
		if !st.spend(64 + 16*(len(bm)+len(bp)+len(br))) {
			return false
		}
		for k, v := range bp {
			if _, ok := props[k]; !ok {
				props[k] = v
			}
		}
		required = append(required, br...)
	}
	delete(ps, "allOf")
	var branches []map[string]any
	seenBranchRefs := map[string]bool{}
	for _, k := range []string{"anyOf", "oneOf"} {
		list, _ := ps[k].([]any)
		for _, b := range list {
			if len(branches) >= maxSchemaBranches {
				st.exceeded = true
				return false
			}
			bm, _ := b.(map[string]any)
			bm, refKey := schemaRef(root, bm)
			if bm == nil {
				continue
			}
			if refKey != "" {
				if seenBranchRefs[refKey] || st.visiting[refKey] {
					continue
				}
				seenBranchRefs[refKey] = true
			}
			bp, _ := bm["properties"].(map[string]any)
			br, _ := bm["required"].([]any)
			if !st.spend(64 + 16*(len(bm)+len(bp)+len(br))) {
				return false
			}
			if nestedUnion(bm) && depth < maxSchemaDepth {
				if refKey != "" {
					fk := schemaFoldKey{ref: refKey, depth: depth}
					if cached, ok := st.folded[fk]; ok {
						bm = cached
					} else {
						bm = maps.Clone(bm)
						if st.visiting == nil {
							st.visiting = map[string]bool{}
						}
						st.visiting[refKey] = true
						objectRootIn(root, bm, depth+1, st)
						delete(st.visiting, refKey)
						if st.exceeded {
							return false
						}
						if st.folded == nil {
							st.folded = map[schemaFoldKey]map[string]any{}
						}
						st.folded[fk] = bm
					}
				} else {
					bm = maps.Clone(bm)
					objectRootIn(root, bm, depth+1, st)
					if st.exceeded {
						return false
					}
				}
			}
			if _, has := bm["properties"]; bm["type"] != "object" && !has {
				continue
			}
			branches = append(branches, bm)
		}
		delete(ps, k)
	}
	var common []any
	from := map[string][]any{}
	fromSeen := map[string]map[[sha256.Size]byte]struct{}{}
	var order []string
	for i, b := range branches {
		bp, _ := b["properties"].(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(bp)) {
			if _, own := props[k]; own {
				continue
			}
			if _, seen := from[k]; !seen {
				order = append(order, k)
				fromSeen[k] = map[[sha256.Size]byte]struct{}{}
			}
			var ok bool
			from[k], ok = appendDistinctSeen(from[k], fromSeen[k], bp[k], st)
			if !ok {
				return false
			}
		}
		br, _ := b["required"].([]any)
		if i == 0 {
			common = append(common, br...)
			continue
		}
		in := map[string]bool{}
		for _, r := range br {
			if name, ok := r.(string); ok {
				in[name] = true
			}
		}
		kept := common[:0]
		for _, r := range common {
			if name, ok := r.(string); ok && in[name] {
				kept = append(kept, r)
			}
		}
		common = kept
	}
	for _, k := range order {
		if vs := from[k]; len(vs) == 1 {
			props[k] = vs[0]
		} else {
			props[k] = map[string]any{"anyOf": vs}
		}
	}
	seen := map[string]bool{}
	var merged []any
	for _, r := range append(required, common...) {
		if name, ok := r.(string); ok {
			if seen[name] {
				continue
			}
			seen[name] = true
		}
		merged = append(merged, r)
	}
	required = merged
	ps["type"] = "object"
	ps["properties"] = props
	if len(required) > 0 {
		ps["required"] = required
	} else {
		delete(ps, "required")
	}
	return true
}

func nestedUnion(b map[string]any) bool {
	for _, k := range []string{"anyOf", "oneOf", "allOf"} {
		if _, ok := b[k]; ok {
			return true
		}
	}
	return false
}

func appendDistinctSeen(vs []any, seen map[[sha256.Size]byte]struct{}, v any, st *schemaFlattenState) ([]any, bool) {
	vb, err := json.Marshal(v)
	if err != nil {
		return vs, true
	}
	if !st.spend(len(vb)) {
		return vs, false
	}
	key := sha256.Sum256(vb)
	if _, dup := seen[key]; dup {
		return vs, true
	}
	seen[key] = struct{}{}
	return append(vs, v), true
}

func schemaRef(root, b map[string]any) (map[string]any, string) {
	ref, _ := b["$ref"].(string)
	if ref == "" {
		return b, ""
	}
	for _, k := range []string{"$defs", "definitions"} {
		if name, ok := strings.CutPrefix(ref, "#/"+k+"/"); ok {
			defs, _ := root[k].(map[string]any)
			d, _ := defs[name].(map[string]any)
			return d, ref
		}
	}
	return nil, ""
}
