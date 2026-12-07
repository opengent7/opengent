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
)

type schemaFlattenState struct {
	steps    int
	exceeded bool
	visiting map[string]bool
}

// 拍平顶层 anyOf/oneOf/allOf：Anthropic 拒绝工具 input_schema 根节点包含联合类型。
func objectSchema(schema json.RawMessage) json.RawMessage {
	if !bytes.Contains(schema, []byte(`Of"`)) {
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
	st := &schemaFlattenState{}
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
	// 始终拷贝 properties，避免通过浅拷贝回写污染 $defs / definitions 原型。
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
	for _, b := range list {
		bm, _ := b.(map[string]any)
		bm, _ = schemaRef(root, bm)
		if bm == nil {
			continue
		}
		bp, _ := bm["properties"].(map[string]any)
		for k, v := range bp {
			if _, ok := props[k]; !ok {
				props[k] = v
			}
		}
		br, _ := bm["required"].([]any)
		required = append(required, br...)
	}
	delete(ps, "allOf")
	var branches []map[string]any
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
			if refKey != "" && st.visiting[refKey] {
				continue
			}
			if nestedUnion(bm) && depth < maxSchemaDepth {
				// folded on a copy: the branch may be a $def others name
				bm = maps.Clone(bm)
				if refKey != "" {
					if st.visiting == nil {
						st.visiting = map[string]bool{}
					}
					st.visiting[refKey] = true
					objectRootIn(root, bm, depth+1, st)
					delete(st.visiting, refKey)
				} else {
					objectRootIn(root, bm, depth+1, st)
				}
				if st.exceeded {
					return false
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
	fromSeen := map[string]map[string]struct{}{}
	var order []string
	for i, b := range branches {
		bp, _ := b["properties"].(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(bp)) {
			if _, own := props[k]; own {
				continue
			}
			if _, seen := from[k]; !seen {
				order = append(order, k)
				fromSeen[k] = map[string]struct{}{}
			}
			from[k] = appendDistinctSeen(from[k], fromSeen[k], bp[k])
		}
		br, _ := b["required"].([]any)
		if i == 0 {
			common = append(common, br...)
			continue
		}
		// 仅取字符串项：客户端畸形 schema 中非字符串 required 项不可直接作 map key 以防 panic。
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

func appendDistinctSeen(vs []any, seen map[string]struct{}, v any) []any {
	vb, err := json.Marshal(v)
	if err != nil {
		return vs
	}
	key := string(vb)
	if _, dup := seen[key]; dup {
		return vs
	}
	seen[key] = struct{}{}
	return append(vs, v)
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
