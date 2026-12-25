package codec

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
)

func referenceLookup(mc *mapCatalog, providerHint, backendModel string) (Meta, bool) {
	rawModelID := strings.TrimSpace(backendModel)
	if rawModelID == "" {
		return Meta{}, false
	}
	lowID := strings.ToLower(rawModelID)
	same := SameModel(rawModelID)

	var candidateProviders []string
	addHint := func(h string) {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			return
		}
		if mapped, ok := providerHintAliases[h]; ok {
			for _, p := range mapped {
				if !slices.Contains(candidateProviders, p) {
					candidateProviders = append(candidateProviders, p)
				}
			}
			return
		}
		if !slices.Contains(candidateProviders, h) {
			candidateProviders = append(candidateProviders, h)
		}
	}
	addHint(providerHint)
	if prefix, _, ok := strings.Cut(lowID, "/"); ok {
		addHint(prefix)
	}

	for _, p := range candidateProviders {
		if m, ok := mc.byProviderExact[p][lowID]; ok {
			return m, true
		}
		if _, after, hasSlash := strings.Cut(lowID, "/"); hasSlash {
			if m, ok := mc.byProviderExact[p][after]; ok {
				return m, true
			}
		}
	}
	if same != "" {
		for _, p := range candidateProviders {
			if m, ok := mc.byProviderSame[p][same]; ok {
				return m, true
			}
		}
	}
	if m, ok := mc.globalExact[lowID]; ok {
		return m, true
	}
	if _, after, hasSlash := strings.Cut(lowID, "/"); hasSlash {
		if m, ok := mc.globalExact[after]; ok {
			return m, true
		}
	}
	if same != "" {
		if m, ok := mc.globalSame[same]; ok {
			return m, true
		}
	}
	return Meta{}, false
}

func gzipBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(raw); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func TestSameModel(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"anthropic/claude-sonnet-4.5", "claude-sonnet-4-5"},
		{"claude-opus-5-5-20260801", "claude-opus-5-5"},
		{"vertex/claude-opus-5-5@20260801", "claude-opus-5-5"},
		{"accounts/fireworks/models/deepseek-v4p1", "deepseek-v4-1"},
		{"deepseek-v4-1-flash-260910", "deepseek-v4-1-flash"},
		{"GPT-6 Sol", "gpt-6-sol"},
		{"gpt-4o-2024-08-06", "gpt-4o-2024-08-06"},
		{"deepseek/deepseek-chat:free", "deepseek-chat:free"},
	}
	for _, tc := range cases {
		if got := SameModel(tc.in); got != tc.want {
			t.Errorf("SameModel(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDifferentialParityAllEntries(t *testing.T) {
	src, err := os.ReadFile("../bundled/api.json.gz")
	if err != nil {
		t.Fatalf("read ../bundled/api.json.gz: %v", err)
	}
	mc, err := buildMapCatalogFromJSONGzip(src)
	if err != nil {
		t.Fatalf("buildMapCatalogFromJSONGzip: %v", err)
	}
	compiled, err := CompileJSONGzip(src)
	if err != nil {
		t.Fatalf("CompileJSONGzip: %v", err)
	}
	binIdx, err := Decode(compiled)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}

	gotProv, gotMod := binIdx.Stats()
	if gotProv != mc.providerCount || gotMod != mc.modelCount {
		t.Fatalf("stats mismatch: bin=(%d,%d) json=(%d,%d)", gotProv, gotMod, mc.providerCount, mc.modelCount)
	}

	assertMatch := func(hint, model string) {
		t.Helper()
		wantM, wantOK := referenceLookup(mc, hint, model)
		gotM, gotOK := binIdx.Lookup(hint, model)
		if gotOK != wantOK || gotM != wantM {
			t.Fatalf("Lookup(%q, %q) mismatch:\n got=(%v, %+v)\nwant=(%v, %+v)", hint, model, gotOK, gotM, wantOK, wantM)
		}
	}

	gr, err := gzip.NewReader(bytes.NewReader(src))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	var raw map[string]rawProvider
	if err := json.NewDecoder(gr).Decode(&raw); err != nil {
		_ = gr.Close()
		t.Fatalf("json decode: %v", err)
	}
	_ = gr.Close()

	checkedModels := 0
	sampleModels := make([]string, 0, 64)
	for pid, rp := range raw {
		pKey := strings.ToLower(strings.TrimSpace(pid))
		for mid, rm := range rp.Models {
			id := strings.TrimSpace(rm.ID)
			if id == "" {
				id = strings.TrimSpace(mid)
			}
			if id == "" {
				continue
			}
			checkedModels++
			if len(sampleModels) < 64 && checkedModels%150 == 1 {
				sampleModels = append(sampleModels, id)
			}

			assertMatch(pKey, id)
			assertMatch(pKey, strings.ToUpper(id))
			assertMatch(pKey, pKey+"/"+id)
			assertMatch("", id)
			assertMatch("openai_compatible", pKey+"/"+id)
			assertMatch(pKey, id+"-20260724")

			if same := SameModel(id); same != "" {
				assertMatch(pKey, same)
				assertMatch("", same)
			}
		}
	}
	if checkedModels != mc.modelCount {
		t.Fatalf("checked %d models, want %d", checkedModels, mc.modelCount)
	}

	extraModels := append([]string{
		"",
		"   ",
		"claude-opus-5",
		"anthropic/claude-opus-5-20260724",
		"gpt-4o",
		"gpt-4o-2024-08-06",
		"gemini-2.5-pro",
		"deepseek-chat",
		"qwen-max",
		"glm-4.5",
		"kimi-k2",
		"minimax-m1",
		"step-2-16k",
		"unknown-prefix/claude-opus-5",
		"anthropic/nonexistent-model-xyz",
		"totally-nonexistent-model-xyz-9999",
	}, sampleModels...)

	for alias := range providerHintAliases {
		for _, m := range extraModels {
			assertMatch(alias, m)
			assertMatch(strings.ToUpper(alias), m)
		}
	}
	for _, m := range extraModels {
		assertMatch("", m)
		assertMatch("nonexistent-provider-xyz", m)
	}
}

func TestSyntheticEdgeCasesParity(t *testing.T) {
	cases := []struct {
		name    string
		jsonSrc string
		queries [][2]string
	}{
		{
			name:    "empty_catalog",
			jsonSrc: `{}`,
			queries: [][2]string{{"anthropic", "claude-opus-5"}, {"", "gpt-4o"}},
		},
		{
			name:    "empty_provider_models",
			jsonSrc: `{"emptyprov":{"id":"emptyprov","models":{}}}`,
			queries: [][2]string{{"emptyprov", "anything"}, {"", ""}},
		},
		{
			name: "cost_limit_capability_and_case_collision",
			jsonSrc: `{
				"anthropic": {
					"id": "anthropic",
					"models": {
						"a_upper": {
							"id": "Test-Model",
							"name": "Test Upper",
							"family": "fam-a",
							"canonical_model_id": "canon-a",
							"reasoning": true,
							"tool_call": true,
							"modalities": {"input": ["text", "image"]},
							"limit": {"context": 200000, "input": 128000, "output": 8192},
							"cost": {"input": 3.5, "output": 15.0, "cache_read": 0.3, "cache_write": 3.75}
						},
						"z_lower": {
							"id": "test-model",
							"name": "Test Lower No Price",
							"limit": {"context": 999999999, "output": -5},
							"cost": {"input": -1, "output": 2}
						},
						"fallback_key_id": {
							"name": "Uses Map Key",
							"limit": {"context": 64000, "output": 4096},
							"cost": {"input": 0, "output": 0}
						}
					}
				},
				"otherprov": {
					"id": "otherprov",
					"models": {
						"m1": {
							"id": "test-model-20260801",
							"name": "Dated Snapshot",
							"limit": {"context": 32000, "output": 2048},
							"cost": {"input": 1.25, "output": 2.5}
						}
					}
				}
			}`,
			queries: [][2]string{
				{"anthropic", "test-model"},
				{"anthropic", "Test-Model"},
				{"anthropic", "test-model-20260801"},
				{"anthropic", "fallback_key_id"},
				{"", "test-model"},
				{"", "test-model-20260801"},
				{"otherprov", "test-model"},
				{"otherprov", "test-model-20260801"},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gz := gzipBytes(t, []byte(tc.jsonSrc))
			mc, err := buildMapCatalogFromJSONGzip(gz)
			if err != nil {
				t.Fatalf("buildMapCatalogFromJSONGzip: %v", err)
			}
			binGz, err := CompileJSONGzip(gz)
			if err != nil {
				t.Fatalf("CompileJSONGzip: %v", err)
			}
			idx, err := Decode(binGz)
			if err != nil {
				t.Fatalf("Decode: %v", err)
			}
			gotProv, gotMod := idx.Stats()
			if gotProv != mc.providerCount || gotMod != mc.modelCount {
				t.Fatalf("stats mismatch: got (%d,%d) want (%d,%d)", gotProv, gotMod, mc.providerCount, mc.modelCount)
			}
			for _, q := range tc.queries {
				wantM, wantOK := referenceLookup(mc, q[0], q[1])
				gotM, gotOK := idx.Lookup(q[0], q[1])
				if gotOK != wantOK || gotM != wantM {
					t.Fatalf("Lookup(%q,%q): got (%v,%+v) want (%v,%+v)", q[0], q[1], gotOK, gotM, wantOK, wantM)
				}
			}
		})
	}
}

func makeRawCatalog(payload []byte, headerFields [10]uint32) []byte {
	raw := make([]byte, catalogHeaderSize+len(payload))
	copy(raw[0:4], catalogMagic[:])
	binary.LittleEndian.PutUint32(raw[4:8], catalogFormatVersion)
	binary.LittleEndian.PutUint32(raw[8:12], crc32.ChecksumIEEE(payload))
	for i, v := range headerFields {
		binary.LittleEndian.PutUint32(raw[12+i*4:16+i*4], v)
	}
	copy(raw[catalogHeaderSize:], payload)
	return raw
}

func TestDecodeCatalogErrors(t *testing.T) {
	validGz, err := CompileJSONGzip(gzipBytes(t, []byte(`{"anthropic":{"id":"anthropic","models":{"m1":{"id":"claude-opus-5","name":"Claude Opus 5"}}}}`)))
	if err != nil {
		t.Fatalf("CompileJSONGzip: %v", err)
	}
	validRaw, err := gunzipBounded(validGz)
	if err != nil {
		t.Fatalf("gunzip validGz: %v", err)
	}

	corruptCRC := append([]byte(nil), validRaw...)
	corruptCRC[len(corruptCRC)-1] ^= 0xff

	badMagic := append([]byte(nil), validRaw...)
	copy(badMagic[0:4], "NOPE")

	badVersion := append([]byte(nil), validRaw...)
	binary.LittleEndian.PutUint32(badVersion[4:8], 99)

	trailingBytes := append(append([]byte(nil), validRaw...), 0x00)
	binary.LittleEndian.PutUint32(trailingBytes[8:12], crc32.ChecksumIEEE(trailingBytes[catalogHeaderSize:]))

	fakeHugeISIZE := append([]byte(nil), gzipBytes(t, []byte("short"))...)
	binary.LittleEndian.PutUint32(fakeHugeISIZE[len(fakeHugeISIZE)-4:], 0xffffffff)

	var bombBuf bytes.Buffer
	bombGW := gzip.NewWriter(&bombBuf)
	zeros := make([]byte, 1<<20)
	for range 33 {
		if _, err := bombGW.Write(zeros); err != nil {
			t.Fatalf("write bomb: %v", err)
		}
	}
	if err := bombGW.Close(); err != nil {
		t.Fatalf("close bomb: %v", err)
	}

	var u64MaxVarint [10]byte
	u64MaxLen := binary.PutUvarint(u64MaxVarint[:], math.MaxUint64)

	unsortedArenaPayload := append([]byte("ba"), 0, 1, 1)
	nonEmptyStr0Payload := append([]byte("a"), 1)
	overflowProviderDeltaPayload := append([]byte{'a', 0, 1}, u64MaxVarint[:u64MaxLen]...)
	overflowProviderDeltaPayload = append(overflowProviderDeltaPayload, 0, 0)

	cases := []struct {
		name string
		gz   []byte
	}{
		{"nil", nil},
		{"empty", []byte{}},
		{"short_garbage", []byte("not-gzip")},
		{"non_gzip_long", bytes.Repeat([]byte("A"), 64)},
		{"empty_raw", gzipBytes(t, nil)},
		{"truncated_header", gzipBytes(t, validRaw[:20])},
		{"bad_magic", gzipBytes(t, badMagic)},
		{"bad_version", gzipBytes(t, badVersion)},
		{"corrupt_crc", gzipBytes(t, corruptCRC)},
		{"trailing_bytes", gzipBytes(t, trailingBytes)},
		{"zero_str_count", gzipBytes(t, makeRawCatalog(nil, [10]uint32{}))},
		{"oom_meta_count", gzipBytes(t, makeRawCatalog([]byte{0}, [10]uint32{1, 1, 1, 0, 0xffffffff}))},
		{"non_empty_str0", gzipBytes(t, makeRawCatalog(nonEmptyStr0Payload, [10]uint32{0, 0, 1, 1}))},
		{"unsorted_strings", gzipBytes(t, makeRawCatalog(unsortedArenaPayload, [10]uint32{0, 0, 3, 2}))},
		{"invalid_meta_flags", gzipBytes(t, makeRawCatalog([]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x80}, [10]uint32{1, 1, 1, 0, 1}))},
		{"meta_context_out_of_range", gzipBytes(t, makeRawCatalog(append(append([]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, binary.AppendUvarint(nil, uint64(maxTokenLimit)+1)...), 0, 0), [10]uint32{1, 1, 1, 0, 1}))},
		{"provider_delta_u64_wrap", gzipBytes(t, makeRawCatalog(overflowProviderDeltaPayload, [10]uint32{1, 0, 2, 1, 0, 1}))},
		{"fake_huge_isize", fakeHugeISIZE},
		{"gzip_bomb_over_limit", bombBuf.Bytes()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Decode(tc.gz); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestNilIndexSafety(t *testing.T) {
	var idx *Index
	if p, m := idx.Stats(); p != 0 || m != 0 {
		t.Fatalf("nil Stats() = (%d,%d), want (0,0)", p, m)
	}
	if _, ok := idx.Lookup("anthropic", "claude-opus-5"); ok {
		t.Fatal("nil Lookup() returned true")
	}
}
