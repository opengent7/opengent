package modelmeta

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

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

type mapCatalog struct {
	byProviderExact map[string]map[string]Meta
	byProviderSame  map[string]map[string]Meta
	globalExact     map[string]Meta
	globalSame      map[string]Meta
	providerCount   int
	modelCount      int
}

func CompileJSONGzip(gz []byte) ([]byte, error) {
	mc, err := buildMapCatalogFromJSONGzip(gz)
	if err != nil {
		return nil, err
	}
	out, err := encodeMapCatalog(mc)
	if err != nil {
		return nil, err
	}
	if _, err := decodeCatalog(out); err != nil {
		return nil, fmt.Errorf("modelmeta: self-verify failed: %w", err)
	}
	return out, nil
}

func buildMapCatalogFromJSONGzip(gz []byte) (*mapCatalog, error) {
	r, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, fmt.Errorf("modelmeta: open source gzip: %w", err)
	}
	defer func() { _ = r.Close() }()

	var raw map[string]rawProvider
	if err := json.NewDecoder(r).Decode(&raw); err != nil {
		return nil, fmt.Errorf("modelmeta: decode source json: %w", err)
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

	mc := &mapCatalog{
		byProviderExact: make(map[string]map[string]Meta, len(providers)),
		byProviderSame:  make(map[string]map[string]Meta, len(providers)),
		globalExact:     map[string]Meta{},
		globalSame:      map[string]Meta{},
		providerCount:   len(providers),
	}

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
			mc.modelCount++

			lowID := strings.ToLower(id)
			exactMap[lowID] = m
			same := SameModel(id)
			if same != "" {
				if prev, ok := sameMap[same]; !ok || betterMeta(m, prev) {
					sameMap[same] = m
				}
			}
			if prev, ok := mc.globalExact[lowID]; !ok || betterGlobalMeta(m, prev) {
				mc.globalExact[lowID] = m
			}
			if same != "" {
				if prev, ok := mc.globalSame[same]; !ok || betterGlobalMeta(m, prev) {
					mc.globalSame[same] = m
				}
			}
		}
		mc.byProviderExact[pKey] = exactMap
		mc.byProviderSame[pKey] = sameMap
	}
	return mc, nil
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

func encodeZigZag(d int64) uint64 {
	return uint64((d << 1) ^ (d >> 63)) //nolint:gosec // standard protobuf zigzag encode
}

func encodeMapCatalog(mc *mapCatalog) ([]byte, error) {
	strSet := map[string]struct{}{"": {}}
	addStr := func(s string) {
		strSet[s] = struct{}{}
	}
	addMetaStrings := func(m Meta) {
		addStr(m.ID)
		addStr(m.Provider)
		addStr(m.CanonicalID)
		addStr(m.Name)
		addStr(m.Family)
		addStr(m.InputPerMTok)
		addStr(m.OutputPerMTok)
		addStr(m.CacheReadPerMTok)
		addStr(m.CacheWritePerMTok)
	}

	provKeySet := map[string]struct{}{}
	for p, em := range mc.byProviderExact {
		if len(em) > 0 || len(mc.byProviderSame[p]) > 0 {
			provKeySet[p] = struct{}{}
		}
	}
	for p, sm := range mc.byProviderSame {
		if len(sm) > 0 {
			provKeySet[p] = struct{}{}
		}
	}
	provKeys := make([]string, 0, len(provKeySet))
	for p := range provKeySet {
		provKeys = append(provKeys, p)
		addStr(p)
	}
	slices.Sort(provKeys)

	metaIDByVal := map[Meta]uint32{}
	var metas []Meta
	internMeta := func(m Meta) uint32 {
		if id, ok := metaIDByVal[m]; ok {
			return id
		}
		id := uint32(len(metas)) //nolint:gosec // bounded by catalog entry count
		metaIDByVal[m] = id
		metas = append(metas, m)
		addMetaStrings(m)
		return id
	}

	type rawKV struct {
		key     string
		metaIdx uint32
	}
	type rawProv struct {
		key        string
		exactStart uint32
		exactEnd   uint32
		sameStart  uint32
		sameEnd    uint32
	}

	var (
		providers   = make([]rawProv, 0, len(provKeys))
		provExact   []rawKV
		provSame    []rawKV
		globalExact []rawKV
		globalSame  []rawKV
	)

	appendSortedMap := func(dst []rawKV, m map[string]Meta) []rawKV {
		if len(m) == 0 {
			return dst
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			addStr(k)
			dst = append(dst, rawKV{key: k, metaIdx: internMeta(m[k])})
		}
		return dst
	}

	for _, p := range provKeys {
		exactStart := uint32(len(provExact)) //nolint:gosec // bounded by catalog entry count
		provExact = appendSortedMap(provExact, mc.byProviderExact[p])
		exactEnd := uint32(len(provExact)) //nolint:gosec // bounded by catalog entry count

		sameStart := uint32(len(provSame)) //nolint:gosec // bounded by catalog entry count
		provSame = appendSortedMap(provSame, mc.byProviderSame[p])
		sameEnd := uint32(len(provSame)) //nolint:gosec // bounded by catalog entry count

		providers = append(providers, rawProv{
			key:        p,
			exactStart: exactStart,
			exactEnd:   exactEnd,
			sameStart:  sameStart,
			sameEnd:    sameEnd,
		})
	}
	globalExact = appendSortedMap(globalExact, mc.globalExact)
	globalSame = appendSortedMap(globalSame, mc.globalSame)

	sortedStrings := make([]string, 0, len(strSet))
	for s := range strSet {
		sortedStrings = append(sortedStrings, s)
	}
	slices.Sort(sortedStrings)
	if len(sortedStrings) == 0 || sortedStrings[0] != "" {
		return nil, errors.New("modelmeta: missing empty sentinel string")
	}

	strID := make(map[string]uint32, len(sortedStrings))
	arenaLen := 0
	for i, s := range sortedStrings {
		strID[s] = uint32(i) //nolint:gosec // bounded by string count
		arenaLen += len(s)
	}

	buf := make([]byte, catalogHeaderSize, catalogHeaderSize+arenaLen+len(metas)*24)
	appendUvarint := func(v uint64) {
		buf = binary.AppendUvarint(buf, v)
	}

	for _, s := range sortedStrings {
		buf = append(buf, s...)
	}
	for _, s := range sortedStrings {
		appendUvarint(uint64(len(s)))
	}

	writeMetaStrCol := func(get func(Meta) string) {
		for _, m := range metas {
			appendUvarint(uint64(strID[get(m)]))
		}
	}
	writeMetaStrDeltaCol := func(get func(Meta) string) {
		var prev int64
		for _, m := range metas {
			cur := int64(strID[get(m)])
			appendUvarint(encodeZigZag(cur - prev))
			prev = cur
		}
	}
	writeMetaStrDeltaCol(func(m Meta) string { return m.ID })
	writeMetaStrDeltaCol(func(m Meta) string { return m.Provider })
	writeMetaStrCol(func(m Meta) string { return m.CanonicalID })
	writeMetaStrCol(func(m Meta) string { return m.Name })
	writeMetaStrCol(func(m Meta) string { return m.Family })
	writeMetaStrCol(func(m Meta) string { return m.InputPerMTok })
	writeMetaStrCol(func(m Meta) string { return m.OutputPerMTok })
	writeMetaStrCol(func(m Meta) string { return m.CacheReadPerMTok })
	writeMetaStrCol(func(m Meta) string { return m.CacheWritePerMTok })
	for _, m := range metas {
		appendUvarint(uint64(m.ContextTokens)) //nolint:gosec // bounded to [0, 100_000_000]
	}
	for _, m := range metas {
		appendUvarint(uint64(m.OutputTokens)) //nolint:gosec // bounded to [0, 100_000_000]
	}
	for _, m := range metas {
		var f uint8
		if m.Reasoning {
			f |= flagReasoning
		}
		if m.ToolCall {
			f |= flagToolCall
		}
		if m.Vision {
			f |= flagVision
		}
		if m.HasPrice {
			f |= flagHasPrice
		}
		buf = append(buf, f)
	}

	var prevProv uint32
	for _, p := range providers {
		id := strID[p.key]
		appendUvarint(uint64(id - prevProv))
		prevProv = id
	}
	for _, p := range providers {
		appendUvarint(uint64(p.exactEnd - p.exactStart))
	}
	for _, p := range providers {
		appendUvarint(uint64(p.sameEnd - p.sameStart))
	}

	writeSegmentedKV := func(entries []rawKV, segs []rawProv, useSame bool) {
		for _, p := range segs {
			start, end := p.exactStart, p.exactEnd
			if useSame {
				start, end = p.sameStart, p.sameEnd
			}
			var prev uint32
			for i := start; i < end; i++ {
				id := strID[entries[i].key]
				appendUvarint(uint64(id - prev))
				prev = id
			}
		}
		var prevMeta int64
		for _, e := range entries {
			cur := int64(e.metaIdx)
			appendUvarint(encodeZigZag(cur - prevMeta))
			prevMeta = cur
		}
	}
	writeGlobalKV := func(entries []rawKV) {
		var prev uint32
		for _, e := range entries {
			id := strID[e.key]
			appendUvarint(uint64(id - prev))
			prev = id
		}
		for _, e := range entries {
			appendUvarint(uint64(e.metaIdx))
		}
	}

	writeSegmentedKV(provExact, providers, false)
	writeSegmentedKV(provSame, providers, true)
	writeGlobalKV(globalExact)
	writeGlobalKV(globalSame)

	if len(buf) > maxCatalogUncompressedBytes {
		return nil, fmt.Errorf("modelmeta: compiled catalog size %d exceeds limit %d", len(buf), maxCatalogUncompressedBytes)
	}

	copy(buf[0:4], catalogMagic[:])
	binary.LittleEndian.PutUint32(buf[4:8], catalogFormatVersion)
	binary.LittleEndian.PutUint32(buf[8:12], crc32.ChecksumIEEE(buf[catalogHeaderSize:]))
	binary.LittleEndian.PutUint32(buf[12:16], uint32(mc.providerCount))   //nolint:gosec // bounded catalog count
	binary.LittleEndian.PutUint32(buf[16:20], uint32(mc.modelCount))      //nolint:gosec // bounded catalog count
	binary.LittleEndian.PutUint32(buf[20:24], uint32(len(sortedStrings))) //nolint:gosec // bounded <= maxCatalogUncompressedBytes
	binary.LittleEndian.PutUint32(buf[24:28], uint32(arenaLen))           //nolint:gosec // bounded <= maxCatalogUncompressedBytes
	binary.LittleEndian.PutUint32(buf[28:32], uint32(len(metas)))         //nolint:gosec // bounded <= maxCatalogUncompressedBytes
	binary.LittleEndian.PutUint32(buf[32:36], uint32(len(providers)))     //nolint:gosec // bounded <= maxCatalogUncompressedBytes
	binary.LittleEndian.PutUint32(buf[36:40], uint32(len(provExact)))     //nolint:gosec // bounded <= maxCatalogUncompressedBytes
	binary.LittleEndian.PutUint32(buf[40:44], uint32(len(provSame)))      //nolint:gosec // bounded <= maxCatalogUncompressedBytes
	binary.LittleEndian.PutUint32(buf[44:48], uint32(len(globalExact)))   //nolint:gosec // bounded <= maxCatalogUncompressedBytes
	binary.LittleEndian.PutUint32(buf[48:52], uint32(len(globalSame)))    //nolint:gosec // bounded <= maxCatalogUncompressedBytes

	var compressed bytes.Buffer
	gw, err := gzip.NewWriterLevel(&compressed, gzip.BestCompression)
	if err != nil {
		return nil, fmt.Errorf("modelmeta: init gzip writer: %w", err)
	}
	gw.Header = gzip.Header{
		ModTime: time.Time{},
		OS:      255,
	}
	if _, err := gw.Write(buf); err != nil {
		return nil, fmt.Errorf("modelmeta: compress catalog: %w", err)
	}
	if err := gw.Close(); err != nil {
		return nil, fmt.Errorf("modelmeta: finish gzip: %w", err)
	}
	return compressed.Bytes(), nil
}
