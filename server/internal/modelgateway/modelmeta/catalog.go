//go:generate go run ../../tools/modelmetagen bundled/api.json.gz bundled/catalog.bin.gz

package modelmeta

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"slices"
	"strings"
	"sync"
)

//go:embed bundled/catalog.bin.gz
var bundledGzip []byte

const (
	catalogFormatVersion        uint32 = 1
	catalogHeaderSize                  = 52
	maxCatalogUncompressedBytes        = 32 << 20
	maxTokenLimit               uint32 = 100_000_000

	flagReasoning uint8 = 1 << 0
	flagToolCall  uint8 = 1 << 1
	flagVision    uint8 = 1 << 2
	flagHasPrice  uint8 = 1 << 3
	flagMask      uint8 = flagReasoning | flagToolCall | flagVision | flagHasPrice
)

var catalogMagic = [4]byte{'O', 'G', 'M', 'M'}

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

type metaRecord struct {
	id                uint32
	provider          uint32
	canonicalID       uint32
	name              uint32
	family            uint32
	inputPerMTok      uint32
	outputPerMTok     uint32
	cacheReadPerMTok  uint32
	cacheWritePerMTok uint32
	contextTokens     int32
	outputTokens      int32
	flags             uint8
}

type providerRecord struct {
	key        uint32
	exactStart uint32
	exactEnd   uint32
	sameStart  uint32
	sameEnd    uint32
}

type kvRecord struct {
	key     uint32
	metaIdx uint32
}

type catalogIndex struct {
	providerCount int
	modelCount    int

	arena       string
	strOffsets  []uint32
	metas       []metaRecord
	providers   []providerRecord
	provExact   []kvRecord
	provSame    []kvRecord
	globalExact []kvRecord
	globalSame  []kvRecord
}

var (
	indexOnce sync.Once
	indexInst *catalogIndex
)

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
	idx, err := decodeCatalog(gz)
	if err != nil {
		return &catalogIndex{}
	}
	return idx
}

func gunzipBounded(gz []byte) ([]byte, error) {
	if len(gz) < 18 {
		return nil, errors.New("modelmeta: truncated gzip stream")
	}
	r, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, fmt.Errorf("modelmeta: open gzip: %w", err)
	}
	defer func() { _ = r.Close() }()

	isize := int64(binary.LittleEndian.Uint32(gz[len(gz)-4:]))
	maxHint := min(int64(len(gz))*16, int64(maxCatalogUncompressedBytes))
	hint := min(isize, maxHint)
	if hint < 512 {
		hint = 512
	}

	buf := make([]byte, 0, hint+1)
	lr := io.LimitReader(r, int64(maxCatalogUncompressedBytes)+1)
	for {
		if len(buf) == cap(buf) {
			nextCap := cap(buf) * 2
			if nextCap > maxCatalogUncompressedBytes+1 {
				nextCap = maxCatalogUncompressedBytes + 1
			}
			grown := make([]byte, len(buf), nextCap)
			copy(grown, buf)
			buf = grown
		}
		n, rerr := lr.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if len(buf) > maxCatalogUncompressedBytes {
			return nil, errors.New("modelmeta: uncompressed catalog exceeds size limit")
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, fmt.Errorf("modelmeta: read gzip: %w", rerr)
		}
	}
	if err := r.Close(); err != nil {
		return nil, fmt.Errorf("modelmeta: close gzip: %w", err)
	}
	return buf, nil
}

type binReader struct {
	data []byte
	pos  int
}

func (r *binReader) uvarint() (uint64, error) {
	if r.pos >= len(r.data) {
		return 0, errors.New("modelmeta: unexpected eof reading uvarint")
	}
	b0 := r.data[r.pos]
	if b0 < 0x80 {
		r.pos++
		return uint64(b0), nil
	}
	if r.pos+1 < len(r.data) {
		b1 := r.data[r.pos+1]
		if b1 < 0x80 {
			r.pos += 2
			return uint64(b0&0x7f) | uint64(b1)<<7, nil
		}
	}
	v, n := binary.Uvarint(r.data[r.pos:])
	if n <= 0 {
		return 0, errors.New("modelmeta: invalid uvarint")
	}
	r.pos += n
	return v, nil
}

func (r *binReader) u32Bounded(limit uint32) (uint32, error) {
	v, err := r.uvarint()
	if err != nil {
		return 0, err
	}
	if v >= uint64(limit) {
		return 0, errors.New("modelmeta: index out of range")
	}
	return uint32(v), nil //nolint:gosec // bounded < limit (uint32)
}

func decodeZigZag(u uint64) int64 {
	return int64(u>>1) ^ -int64(u&1) //nolint:gosec // standard protobuf zigzag decode
}

func applyZigZagDelta(prev uint32, zz uint64, limit uint32) (uint32, error) {
	delta := decodeZigZag(zz)
	if delta < -int64(limit) || delta > int64(limit) {
		return 0, errors.New("modelmeta: delta index out of range")
	}
	next := int64(prev) + delta
	if next < 0 || next >= int64(limit) {
		return 0, errors.New("modelmeta: delta index out of range")
	}
	return uint32(next), nil //nolint:gosec // bounded to [0, limit)
}

func decodeCatalog(gz []byte) (*catalogIndex, error) {
	data, err := gunzipBounded(gz)
	if err != nil {
		return nil, err
	}
	return decodeCatalogRaw(data)
}

func decodeCatalogRaw(data []byte) (*catalogIndex, error) {
	if len(data) < catalogHeaderSize {
		return nil, errors.New("modelmeta: truncated catalog header")
	}
	if [4]byte(data[0:4]) != catalogMagic {
		return nil, errors.New("modelmeta: invalid catalog magic")
	}
	version := binary.LittleEndian.Uint32(data[4:8])
	if version != catalogFormatVersion {
		return nil, fmt.Errorf("modelmeta: unsupported catalog version %d", version)
	}
	wantCRC := binary.LittleEndian.Uint32(data[8:12])
	if gotCRC := crc32.ChecksumIEEE(data[catalogHeaderSize:]); gotCRC != wantCRC {
		return nil, fmt.Errorf("modelmeta: catalog checksum mismatch: got %#08x want %#08x", gotCRC, wantCRC)
	}

	providerCount := binary.LittleEndian.Uint32(data[12:16])
	modelCount := binary.LittleEndian.Uint32(data[16:20])
	strCount := binary.LittleEndian.Uint32(data[20:24])
	arenaLen := binary.LittleEndian.Uint32(data[24:28])
	metaCount := binary.LittleEndian.Uint32(data[28:32])
	provTableCount := binary.LittleEndian.Uint32(data[32:36])
	provExactCount := binary.LittleEndian.Uint32(data[36:40])
	provSameCount := binary.LittleEndian.Uint32(data[40:44])
	globalExactCount := binary.LittleEndian.Uint32(data[44:48])
	globalSameCount := binary.LittleEndian.Uint32(data[48:52])

	if strCount == 0 {
		return nil, errors.New("modelmeta: empty string table")
	}
	if providerCount > maxCatalogUncompressedBytes || modelCount > maxCatalogUncompressedBytes {
		return nil, errors.New("modelmeta: invalid header counts")
	}

	minPayload := uint64(arenaLen) +
		uint64(strCount) +
		uint64(metaCount)*12 +
		uint64(provTableCount)*3 +
		uint64(provExactCount)*2 +
		uint64(provSameCount)*2 +
		uint64(globalExactCount)*2 +
		uint64(globalSameCount)*2
	if uint64(catalogHeaderSize)+minPayload > uint64(len(data)) {
		return nil, errors.New("modelmeta: truncated catalog payload")
	}

	r := binReader{data: data, pos: catalogHeaderSize}
	arena := string(data[r.pos : r.pos+int(arenaLen)])
	r.pos += int(arenaLen)

	strOffsets := make([]uint32, int(strCount)+1)
	var off uint32
	for i := range int(strCount) {
		slen, err := r.uvarint()
		if err != nil {
			return nil, err
		}
		if i == 0 && slen != 0 {
			return nil, errors.New("modelmeta: string 0 must be empty")
		}
		if slen > uint64(arenaLen-off) {
			return nil, errors.New("modelmeta: string offset out of bounds")
		}
		off += uint32(slen) //nolint:gosec // bounded <= arenaLen-off (uint32)
		strOffsets[i+1] = off
	}
	if off != arenaLen {
		return nil, errors.New("modelmeta: string arena length mismatch")
	}
	for i := 1; i < int(strCount); i++ {
		if arena[strOffsets[i-1]:strOffsets[i]] >= arena[strOffsets[i]:strOffsets[i+1]] {
			return nil, errors.New("modelmeta: string table is not strictly sorted")
		}
	}

	metas := make([]metaRecord, int(metaCount))
	readMetaStrCol := func(set func(*metaRecord, uint32)) error {
		for i := range metas {
			v, err := r.u32Bounded(strCount)
			if err != nil {
				return err
			}
			set(&metas[i], v)
		}
		return nil
	}
	readMetaStrDeltaCol := func(set func(*metaRecord, uint32)) error {
		var prev uint32
		for i := range metas {
			zz, err := r.uvarint()
			if err != nil {
				return err
			}
			v, err := applyZigZagDelta(prev, zz, strCount)
			if err != nil {
				return err
			}
			prev = v
			set(&metas[i], v)
		}
		return nil
	}
	if err := readMetaStrDeltaCol(func(m *metaRecord, v uint32) { m.id = v }); err != nil {
		return nil, err
	}
	if err := readMetaStrDeltaCol(func(m *metaRecord, v uint32) { m.provider = v }); err != nil {
		return nil, err
	}
	if err := readMetaStrCol(func(m *metaRecord, v uint32) { m.canonicalID = v }); err != nil {
		return nil, err
	}
	if err := readMetaStrCol(func(m *metaRecord, v uint32) { m.name = v }); err != nil {
		return nil, err
	}
	if err := readMetaStrCol(func(m *metaRecord, v uint32) { m.family = v }); err != nil {
		return nil, err
	}
	if err := readMetaStrCol(func(m *metaRecord, v uint32) { m.inputPerMTok = v }); err != nil {
		return nil, err
	}
	if err := readMetaStrCol(func(m *metaRecord, v uint32) { m.outputPerMTok = v }); err != nil {
		return nil, err
	}
	if err := readMetaStrCol(func(m *metaRecord, v uint32) { m.cacheReadPerMTok = v }); err != nil {
		return nil, err
	}
	if err := readMetaStrCol(func(m *metaRecord, v uint32) { m.cacheWritePerMTok = v }); err != nil {
		return nil, err
	}
	for i := range metas {
		v, err := r.uvarint()
		if err != nil {
			return nil, err
		}
		if v > uint64(maxTokenLimit) {
			return nil, errors.New("modelmeta: context tokens out of range")
		}
		metas[i].contextTokens = int32(v) //nolint:gosec // bounded <= maxTokenLimit
	}
	for i := range metas {
		v, err := r.uvarint()
		if err != nil {
			return nil, err
		}
		if v > uint64(maxTokenLimit) {
			return nil, errors.New("modelmeta: output tokens out of range")
		}
		metas[i].outputTokens = int32(v) //nolint:gosec // bounded <= maxTokenLimit
	}
	if r.pos+int(metaCount) > len(data) {
		return nil, errors.New("modelmeta: truncated meta flags")
	}
	for i := range metas {
		f := data[r.pos]
		r.pos++
		if f&^flagMask != 0 {
			return nil, errors.New("modelmeta: invalid meta flags")
		}
		metas[i].flags = f
	}

	providers := make([]providerRecord, int(provTableCount))
	var prevProvKey uint32
	for i := range providers {
		d, err := r.uvarint()
		if err != nil {
			return nil, err
		}
		if i > 0 && d == 0 {
			return nil, errors.New("modelmeta: providers are not strictly sorted")
		}
		if d >= uint64(strCount-prevProvKey) {
			return nil, errors.New("modelmeta: provider key out of range")
		}
		prevProvKey += uint32(d) //nolint:gosec // bounded < strCount-prevProvKey
		providers[i].key = prevProvKey
	}
	var curExact uint32
	for i := range providers {
		cnt, err := r.uvarint()
		if err != nil {
			return nil, err
		}
		if cnt > uint64(provExactCount-curExact) {
			return nil, errors.New("modelmeta: provider exact range out of bounds")
		}
		providers[i].exactStart = curExact
		curExact += uint32(cnt) //nolint:gosec // bounded <= provExactCount-curExact
		providers[i].exactEnd = curExact
	}
	if curExact != provExactCount {
		return nil, errors.New("modelmeta: provider exact count mismatch")
	}
	var curSame uint32
	for i := range providers {
		cnt, err := r.uvarint()
		if err != nil {
			return nil, err
		}
		if cnt > uint64(provSameCount-curSame) {
			return nil, errors.New("modelmeta: provider same range out of bounds")
		}
		providers[i].sameStart = curSame
		curSame += uint32(cnt) //nolint:gosec // bounded <= provSameCount-curSame
		providers[i].sameEnd = curSame
	}
	if curSame != provSameCount {
		return nil, errors.New("modelmeta: provider same count mismatch")
	}

	readSegmentedKV := func(total uint32, segs []providerRecord, useSame bool) ([]kvRecord, error) {
		out := make([]kvRecord, int(total))
		for _, p := range segs {
			start, end := p.exactStart, p.exactEnd
			if useSame {
				start, end = p.sameStart, p.sameEnd
			}
			var prev uint32
			for i := start; i < end; i++ {
				d, err := r.uvarint()
				if err != nil {
					return nil, err
				}
				if i > start && d == 0 {
					return nil, errors.New("modelmeta: provider table is not strictly sorted")
				}
				if d >= uint64(strCount-prev) {
					return nil, errors.New("modelmeta: kv key out of range")
				}
				prev += uint32(d) //nolint:gosec // bounded < strCount-prev
				out[i].key = prev
			}
		}
		var prevMeta uint32
		for i := range out {
			zz, err := r.uvarint()
			if err != nil {
				return nil, err
			}
			mi, err := applyZigZagDelta(prevMeta, zz, metaCount)
			if err != nil {
				return nil, err
			}
			prevMeta = mi
			out[i].metaIdx = mi
		}
		return out, nil
	}

	readGlobalKV := func(total uint32) ([]kvRecord, error) {
		out := make([]kvRecord, int(total))
		var prev uint32
		for i := range out {
			d, err := r.uvarint()
			if err != nil {
				return nil, err
			}
			if i > 0 && d == 0 {
				return nil, errors.New("modelmeta: global table is not strictly sorted")
			}
			if d >= uint64(strCount-prev) {
				return nil, errors.New("modelmeta: kv key out of range")
			}
			prev += uint32(d) //nolint:gosec // bounded < strCount-prev
			out[i].key = prev
		}
		for i := range out {
			mi, err := r.u32Bounded(metaCount)
			if err != nil {
				return nil, err
			}
			out[i].metaIdx = mi
		}
		return out, nil
	}

	provExact, err := readSegmentedKV(provExactCount, providers, false)
	if err != nil {
		return nil, err
	}
	provSame, err := readSegmentedKV(provSameCount, providers, true)
	if err != nil {
		return nil, err
	}
	globalExact, err := readGlobalKV(globalExactCount)
	if err != nil {
		return nil, err
	}
	globalSame, err := readGlobalKV(globalSameCount)
	if err != nil {
		return nil, err
	}
	if r.pos != len(data) {
		return nil, fmt.Errorf("modelmeta: trailing bytes in catalog: %d", len(data)-r.pos)
	}

	return &catalogIndex{
		providerCount: int(providerCount),
		modelCount:    int(modelCount),
		arena:         arena,
		strOffsets:    strOffsets,
		metas:         metas,
		providers:     providers,
		provExact:     provExact,
		provSame:      provSame,
		globalExact:   globalExact,
		globalSame:    globalSame,
	}, nil
}

func (idx *catalogIndex) str(id uint32) string {
	return idx.arena[idx.strOffsets[id]:idx.strOffsets[id+1]]
}

func (idx *catalogIndex) meta(i uint32) Meta {
	r := idx.metas[i]
	return Meta{
		ID:                idx.str(r.id),
		Provider:          idx.str(r.provider),
		CanonicalID:       idx.str(r.canonicalID),
		Name:              idx.str(r.name),
		Family:            idx.str(r.family),
		ContextTokens:     r.contextTokens,
		OutputTokens:      r.outputTokens,
		InputPerMTok:      idx.str(r.inputPerMTok),
		OutputPerMTok:     idx.str(r.outputPerMTok),
		CacheReadPerMTok:  idx.str(r.cacheReadPerMTok),
		CacheWritePerMTok: idx.str(r.cacheWritePerMTok),
		Reasoning:         r.flags&flagReasoning != 0,
		ToolCall:          r.flags&flagToolCall != 0,
		Vision:            r.flags&flagVision != 0,
		HasPrice:          r.flags&flagHasPrice != 0,
	}
}

func (idx *catalogIndex) findProvider(key string) (providerRecord, bool) {
	lo, hi := 0, len(idx.providers)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if idx.str(idx.providers[mid].key) < key {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo < len(idx.providers) && idx.str(idx.providers[lo].key) == key {
		return idx.providers[lo], true
	}
	return providerRecord{}, false
}

func (idx *catalogIndex) findKV(entries []kvRecord, key string) (Meta, bool) {
	lo, hi := 0, len(entries)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if idx.str(entries[mid].key) < key {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo < len(entries) && idx.str(entries[lo].key) == key {
		return idx.meta(entries[lo].metaIdx), true
	}
	return Meta{}, false
}

func Stats() (providers, models int) {
	idx := loadIndex()
	return idx.providerCount, idx.modelCount
}

func Lookup(providerHint, backendModel string) (Meta, bool) {
	return loadIndex().lookup(providerHint, backendModel)
}

func (idx *catalogIndex) lookup(providerHint, backendModel string) (Meta, bool) {
	rawModelID := strings.TrimSpace(backendModel)
	if rawModelID == "" {
		return Meta{}, false
	}
	lowID := strings.ToLower(rawModelID)
	same := SameModel(rawModelID)
	prefix, after, hasSlash := strings.Cut(lowID, "/")

	var candBuf [4]string
	candidateProviders := candBuf[:0]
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
	if hasSlash {
		addHint(prefix)
	}

	var matchedBuf [4]providerRecord
	matchedProviders := matchedBuf[:0]
	for _, p := range candidateProviders {
		pr, ok := idx.findProvider(p)
		if !ok {
			continue
		}
		matchedProviders = append(matchedProviders, pr)
		exactSlice := idx.provExact[pr.exactStart:pr.exactEnd]
		if m, ok := idx.findKV(exactSlice, lowID); ok {
			return m, true
		}
		if hasSlash {
			if m, ok := idx.findKV(exactSlice, after); ok {
				return m, true
			}
		}
	}
	if same != "" {
		for _, pr := range matchedProviders {
			if m, ok := idx.findKV(idx.provSame[pr.sameStart:pr.sameEnd], same); ok {
				return m, true
			}
		}
	}
	if m, ok := idx.findKV(idx.globalExact, lowID); ok {
		return m, true
	}
	if hasSlash {
		if m, ok := idx.findKV(idx.globalExact, after); ok {
			return m, true
		}
	}
	if same != "" {
		if m, ok := idx.findKV(idx.globalSame, same); ok {
			return m, true
		}
	}
	return Meta{}, false
}
