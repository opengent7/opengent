package modelmeta

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
)

//go:embed bundled/api.json.gz
var bundledGzip []byte

// Meta describes offline models.dev reference metadata for a model.
type Meta struct {
	ID                string `json:"id"`
	Provider          string `json:"provider"`
	CanonicalID       string `json:"canonical_id,omitempty"`
	Name              string `json:"name"`
	Family            string `json:"family,omitempty"`
	ContextTokens     int32  `json:"context_tokens,omitempty"`
	OutputTokens      int32  `json:"output_tokens,omitempty"`
	InputPerMTok      string `json:"input_per_mtok,omitempty"`
	OutputPerMTok     string `json:"output_per_mtok,omitempty"`
	CacheReadPerMTok  string `json:"cache_read_per_mtok,omitempty"`
	CacheWritePerMTok string `json:"cache_write_per_mtok,omitempty"`
	Reasoning         bool   `json:"reasoning"`
	ToolCall          bool   `json:"tool_call"`
	Vision            bool   `json:"vision"`
	HasPrice          bool   `json:"has_price"`
}

type rawProvider struct {
	ID     string              `json:"id"`
	Models map[string]rawModel `json:"models"`
}

type rawModel struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Family      string `json:"family"`
	CanonicalID string `json:"canonical_model_id"`
	Reasoning   bool   `json:"reasoning"`
	ToolCall    bool   `json:"tool_call"`
	Modalities  struct {
		Input []string `json:"input"`
	} `json:"modalities"`
	Limit struct {
		Context int64 `json:"context"`
		Input   int64 `json:"input"`
		Output  int64 `json:"output"`
	} `json:"limit"`
	Cost *struct {
		Input      *float64 `json:"input"`
		Output     *float64 `json:"output"`
		CacheRead  *float64 `json:"cache_read"`
		CacheWrite *float64 `json:"cache_write"`
	} `json:"cost"`
}

type catalogIndex struct {
	byProviderExact map[string]map[string]Meta
	byProviderSame  map[string]map[string]Meta
	globalExact     map[string]Meta
	globalSame      map[string]Meta
	providerCount   int
	modelCount      int
}

var (
	indexOnce sync.Once
	indexInst *catalogIndex
)

// Canonical lab provider rank so global lookups prefer official lab pricing over third-party relays.
var providerPriority = map[string]int{
	"anthropic":  100,
	"openai":     99,
	"google":     98,
	"deepseek":   97,
	"xai":        96,
	"moonshotai": 95,
	"zhipuai":    94,
	"zai":        93,
	"minimax":    92,
	"alibaba":    91,
	"mistral":    90,
	"volcengine": 89,
	"xiaomi":     88,
	"stepfun":    87,
	"openrouter": 50,
}

var providerHintAliases = map[string][]string{
	"anthropic":         {"anthropic"},
	"openai":            {"openai"},
	"gemini":            {"google"},
	"google":            {"google"},
	"deepseek":          {"deepseek"},
	"xai":               {"xai"},
	"moonshot":          {"moonshotai"},
	"moonshot-cn":       {"moonshotai"},
	"zhipu":             {"zhipuai", "zai"},
	"zai":               {"zai", "zhipuai"},
	"minimax":           {"minimax"},
	"minimax-cn":        {"minimax"},
	"qwen":              {"alibaba"},
	"qwen-cn":           {"alibaba"},
	"dashscope":         {"alibaba"},
	"volcengine":        {"volcengine"},
	"stepfun":           {"stepfun-ai", "stepfun"},
	"xiaomi":            {"xiaomi"},
	"mistral":           {"mistral"},
	"openrouter":        {"openrouter"},
	"groq":              {"groq"},
	"together":          {"togetherai"},
	"fireworks":         {"fireworks-ai"},
	"openai_compatible": nil,
}

func loadIndex() *catalogIndex {
	indexOnce.Do(func() {
		indexInst = buildIndex(bundledGzip)
	})
	return indexInst
}

func buildIndex(gz []byte) *catalogIndex {
	idx := &catalogIndex{
		byProviderExact: map[string]map[string]Meta{},
		byProviderSame:  map[string]map[string]Meta{},
		globalExact:     map[string]Meta{},
		globalSame:      map[string]Meta{},
	}
	r, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return idx
	}
	defer func() { _ = r.Close() }()

	var raw map[string]rawProvider
	if err := json.NewDecoder(r).Decode(&raw); err != nil {
		return idx
	}

	providers := make([]string, 0, len(raw))
	for pid := range raw {
		providers = append(providers, pid)
	}
	slices.SortFunc(providers, func(a, b string) int {
		pa, pb := providerPriority[a], providerPriority[b]
		if pa != pb {
			if pa > pb {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})

	idx.providerCount = len(providers)
	for _, pid := range providers {
		rp := raw[pid]
		pKey := strings.ToLower(strings.TrimSpace(pid))
		exactMap := map[string]Meta{}
		sameMap := map[string]Meta{}
		modelIDs := make([]string, 0, len(rp.Models))
		for mid := range rp.Models {
			modelIDs = append(modelIDs, mid)
		}
		slices.Sort(modelIDs)
		for _, mid := range modelIDs {
			rm := rp.Models[mid]
			id := strings.TrimSpace(rm.ID)
			if id == "" {
				id = strings.TrimSpace(mid)
			}
			if id == "" {
				continue
			}
			m := convertModel(pKey, id, rm)
			idx.modelCount++

			lowID := strings.ToLower(id)
			exactMap[lowID] = m
			same := SameModel(id)
			if same != "" {
				if prev, ok := sameMap[same]; !ok || betterMeta(m, prev) {
					sameMap[same] = m
				}
			}
			if prev, ok := idx.globalExact[lowID]; !ok || betterGlobalMeta(m, prev) {
				idx.globalExact[lowID] = m
			}
			if same != "" {
				if prev, ok := idx.globalSame[same]; !ok || betterGlobalMeta(m, prev) {
					idx.globalSame[same] = m
				}
			}
		}
		idx.byProviderExact[pKey] = exactMap
		idx.byProviderSame[pKey] = sameMap
	}
	return idx
}

func convertModel(provider, id string, rm rawModel) Meta {
	ctx := rm.Limit.Context
	if rm.Limit.Input > 0 && (ctx == 0 || rm.Limit.Input < ctx) {
		ctx = rm.Limit.Input
	}
	if ctx < 0 || ctx > 100_000_000 {
		ctx = 0
	}
	out := rm.Limit.Output
	if out < 0 || out > 100_000_000 {
		out = 0
	}
	m := Meta{
		ID:            id,
		Provider:      provider,
		CanonicalID:   strings.TrimSpace(rm.CanonicalID),
		Name:          strings.TrimSpace(rm.Name),
		Family:        strings.TrimSpace(rm.Family),
		ContextTokens: int32(ctx), //nolint:gosec // bounded to [0, 100_000_000]
		OutputTokens:  int32(out), //nolint:gosec // bounded to [0, 100_000_000]
		Reasoning:     rm.Reasoning,
		ToolCall:      rm.ToolCall,
		Vision:        slices.Contains(rm.Modalities.Input, "image"),
	}
	if rm.Cost != nil && rm.Cost.Input != nil && rm.Cost.Output != nil {
		inStr, inOK := formatCost(*rm.Cost.Input)
		outStr, outOK := formatCost(*rm.Cost.Output)
		if inOK && outOK {
			m.InputPerMTok = inStr
			m.OutputPerMTok = outStr
			m.HasPrice = true
			if rm.Cost.CacheRead != nil {
				if s, ok := formatCost(*rm.Cost.CacheRead); ok {
					m.CacheReadPerMTok = s
				}
			}
			if rm.Cost.CacheWrite != nil {
				if s, ok := formatCost(*rm.Cost.CacheWrite); ok {
					m.CacheWritePerMTok = s
				}
			}
		}
	}
	return m
}

func formatCost(v float64) (string, bool) {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1_000_000 {
		return "", false
	}
	s := strconv.FormatFloat(v, 'f', 10, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "" || s == "-0" {
		s = "0"
	}
	return s, true
}

func betterMeta(cand, prev Meta) bool {
	if cand.HasPrice != prev.HasPrice {
		return cand.HasPrice
	}
	if (cand.ContextTokens > 0) != (prev.ContextTokens > 0) {
		return cand.ContextTokens > 0
	}
	return false
}

func betterGlobalMeta(cand, prev Meta) bool {
	// Prefer a priced/richer entry when the higher-priority provider lacks price,
	// otherwise keep the higher-priority provider (already inserted first).
	cp, pp := providerPriority[cand.Provider], providerPriority[prev.Provider]
	if !prev.HasPrice && cand.HasPrice && cp >= pp {
		return true
	}
	if !prev.HasPrice && cand.HasPrice && pp == 0 {
		return true
	}
	if prev.ContextTokens == 0 && cand.ContextTokens > 0 && cp >= pp {
		return true
	}
	return false
}

// Stats returns the number of bundled providers and models loaded from the offline snapshot.
func Stats() (providers, models int) {
	idx := loadIndex()
	return idx.providerCount, idx.modelCount
}

// Lookup resolves offline reference metadata for a backend model.
// providerHint may be an OpenGent upstream_provider ("anthropic", "openai", "gemini", "openai_compatible"),
// a preset ID ("deepseek", "zhipu", "openrouter"), or empty.
func Lookup(providerHint, backendModel string) (Meta, bool) {
	rawModelID := strings.TrimSpace(backendModel)
	if rawModelID == "" {
		return Meta{}, false
	}
	idx := loadIndex()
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

	// 1. Exact ID under hinted provider(s).
	for _, p := range candidateProviders {
		if m, ok := idx.byProviderExact[p][lowID]; ok {
			return m, true
		}
		if _, after, hasSlash := strings.Cut(lowID, "/"); hasSlash {
			if m, ok := idx.byProviderExact[p][after]; ok {
				return m, true
			}
		}
	}
	// 2. Normalized SameModel under hinted provider(s).
	if same != "" {
		for _, p := range candidateProviders {
			if m, ok := idx.byProviderSame[p][same]; ok {
				return m, true
			}
		}
	}
	// 3. Global exact ID (preferring canonical lab providers).
	if m, ok := idx.globalExact[lowID]; ok {
		return m, true
	}
	if _, after, hasSlash := strings.Cut(lowID, "/"); hasSlash {
		if m, ok := idx.globalExact[after]; ok {
			return m, true
		}
	}
	// 4. Global SameModel fallback.
	if same != "" {
		if m, ok := idx.globalSame[same]; ok {
			return m, true
		}
	}
	return Meta{}, false
}
