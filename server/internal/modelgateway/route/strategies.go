// 来源：yetone/magpie internal/routes/{strategies,fastest,round}.go 与 internal/gateway/routing.go
// （MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）。
// OpenGent 改动（D-124）：全部动态路由状态（轮询、衰减用量、测速、耗尽游标、慢启动计数）按租户隔离在 route.State 中
// 并设容量上限，纯内存不落盘；时间来自注入时钟；去掉本地个人订阅窗口（pace / expiring）。

package route

import (
	"cmp"
	"math"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway"
)

const (
	// usageHalfLife 是 least_used 策略的 Token 衰减半衰期（与 Magpie usageHalfLife 对齐）。
	usageHalfLife = time.Hour
	// speedHalfLife 是 fastest 策略的延迟/吞吐 EMA 半衰期。
	speedHalfLife = time.Hour
	// speedRefTokens 是 fastest 估算一次短回复耗时的参考输出 Token 数（与 Magpie RefTokens 对齐）。
	speedRefTokens = 200.0
	// speedProbeEvery 是 fastest 每 N 次请求探测 1 次近期未测速候选的周期（与 Magpie ProbeEvery 对齐）。
	speedProbeEvery = 5
	// speedAlikeBand 是 fastest 视为同档速度（保持原顺序）的 10% 容差（与 Magpie alike 对齐）。
	speedAlikeBand = 1.1
)

type turnCursors struct {
	mu sync.Mutex
	m  map[string]int
}

func evictOne[K comparable, V any](m map[K]V) {
	for k := range m {
		delete(m, k)
		return
	}
}

func (tc *turnCursors) next(group string) int {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if tc.m == nil {
		tc.m = map[string]int{}
	}
	if _, ok := tc.m[group]; !ok && len(tc.m) >= maxPoolEntries {
		evictOne(tc.m)
	}
	n := tc.m[group]
	tc.m[group] = n + 1
	return n
}

type tokenUse struct {
	n  float64
	at time.Time
}

func (u tokenUse) decayed(now time.Time) float64 {
	if u.n <= 0 || u.at.IsZero() {
		return 0
	}
	age := now.Sub(u.at).Seconds()
	if age <= 0 {
		return u.n
	}
	return u.n * math.Exp2(-age/usageHalfLife.Seconds())
}

type usageTrack struct {
	mu sync.Mutex
	m  map[string]tokenUse // candidate Who() → decayed tokens
}

// RecordUsage 记录候选本次回答消耗的 Token 数，供 least_used 策略使用（D-124）。
func (s *State) RecordUsage(c Candidate, tokens int64) {
	if tokens <= 0 {
		tokens = 1
	}
	now := s.now()
	who := c.Who()
	s.usage.mu.Lock()
	defer s.usage.mu.Unlock()
	if s.usage.m == nil {
		s.usage.m = map[string]tokenUse{}
	}
	if _, ok := s.usage.m[who]; !ok && len(s.usage.m) >= maxStatEntries {
		// 淘汰最久未更新的一半条目，保持有界内存。
		evictOldestUsage(s.usage.m, now)
	}
	cur := s.usage.m[who].decayed(now)
	s.usage.m[who] = tokenUse{n: cur + float64(tokens), at: now}
}

func evictOldestUsage(m map[string]tokenUse, now time.Time) {
	for k, v := range m {
		if now.Sub(v.at) > 4*usageHalfLife {
			delete(m, k)
		}
	}
	if len(m) >= maxStatEntries {
		evictOne(m)
	}
}

func (s *State) usageOf(c Candidate, now time.Time) float64 {
	s.usage.mu.Lock()
	defer s.usage.mu.Unlock()
	if s.usage.m == nil {
		return 0
	}
	return s.usage.m[c.Who()].decayed(now)
}

type speedSample struct {
	ttftMS float64 // decayed EMA first-content latency in ms
	tps    float64 // decayed EMA output tokens per second
	at     time.Time
}

type speedProbe struct {
	n     int
	turns int
}

type speedTrack struct {
	mu     sync.Mutex
	m      map[string]speedSample // modelKey(Who, BackendModel) → speed
	probes map[string]speedProbe  // group → probe rotation
}

// RecordSpeed 记录一次成功回答的首内容耗时与输出速率，供 fastest 策略排序（D-124）。
func (s *State) RecordSpeed(c Candidate, ttft time.Duration, outputTokens int64, streamDur time.Duration) {
	if ttft <= 0 {
		return
	}
	now := s.now()
	key := modelKey(c.Who(), c.BackendModel)
	ttftMS := float64(ttft.Milliseconds())
	if ttftMS < 1 {
		ttftMS = 1
	}
	var tps float64
	if outputTokens > 0 && streamDur > 0 {
		if secs := streamDur.Seconds(); secs > 0.05 {
			tps = float64(outputTokens) / secs
		}
	}
	s.speeds.mu.Lock()
	defer s.speeds.mu.Unlock()
	if s.speeds.m == nil {
		s.speeds.m = map[string]speedSample{}
	}
	if _, ok := s.speeds.m[key]; !ok && len(s.speeds.m) >= maxStatEntries {
		for k, v := range s.speeds.m {
			if now.Sub(v.at) > 2*speedHalfLife {
				delete(s.speeds.m, k)
			}
		}
		if len(s.speeds.m) >= maxStatEntries {
			evictOne(s.speeds.m)
		}
	}
	prev, ok := s.speeds.m[key]
	if !ok || now.Sub(prev.at) > 2*speedHalfLife {
		s.speeds.m[key] = speedSample{ttftMS: ttftMS, tps: tps, at: now}
		return
	}
	// EMA alpha = 0.4 favors recent speed while smoothing single-request jitter.
	const alpha = 0.4
	nextTTFT := alpha*ttftMS + (1-alpha)*prev.ttftMS
	nextTPS := prev.tps
	if tps > 0 {
		if nextTPS <= 0 {
			nextTPS = tps
		} else {
			nextTPS = alpha*tps + (1-alpha)*nextTPS
		}
	}
	s.speeds.m[key] = speedSample{ttftMS: nextTTFT, tps: nextTPS, at: now}
}

func (s *State) speedOf(c Candidate, now time.Time) (ttftMS, tps float64, ok bool) {
	s.speeds.mu.Lock()
	defer s.speeds.mu.Unlock()
	if s.speeds.m == nil {
		return 0, 0, false
	}
	sm, exists := s.speeds.m[modelKey(c.Who(), c.BackendModel)]
	if !exists || now.Sub(sm.at) > speedHalfLife || sm.ttftMS <= 0 {
		return 0, 0, false
	}
	return sm.ttftMS, sm.tps, true
}

type drainCursors struct {
	mu sync.Mutex
	m  map[string]string // group → current active candidate key
}

// MarkQuotaExhausted 在 drain 策略下于候选明确额度耗尽时推进游标到下一个候选（D-124）；
// 临时 429 或 5xx 不推进游标（仅冷却），与 Magpie Drain 语义一致。
func (s *State) MarkQuotaExhausted(group string, c Candidate, ordered []Candidate) {
	if group == "" || len(ordered) < 2 {
		return
	}
	curKey := c.key()
	nextKey := ""
	for i, cand := range ordered {
		if cand.key() == curKey {
			nextKey = ordered[(i+1)%len(ordered)].key()
			break
		}
	}
	if nextKey == "" {
		return
	}
	s.drains.mu.Lock()
	defer s.drains.mu.Unlock()
	if s.drains.m == nil {
		s.drains.m = map[string]string{}
	}
	if _, ok := s.drains.m[group]; !ok && len(s.drains.m) >= maxPoolEntries {
		evictOne(s.drains.m)
	}
	s.drains.m[group] = nextKey
}

func (s *State) drainKey(group string) string {
	s.drains.mu.Lock()
	defer s.drains.mu.Unlock()
	if s.drains.m == nil {
		return ""
	}
	return s.drains.m[group]
}

type slowRunTrack struct {
	mu sync.Mutex
	m  map[string]int // modelKey(Who, BackendModel) → consecutive slow starts
}

// recordSlowStart 记录一次首内容超时慢启动（D-124）：首次不冷却，连续第二次按模型冷却并清零计数。
// 遵循 rests.mu → slowRuns.mu 固定锁序，保证第二次慢启动的清零计数与写入冷却对并发 ResetCooldowns 原子不可分割（D-125）。
func (s *State) recordSlowStart(c Candidate) {
	key := modelKey(c.Who(), c.BackendModel)
	s.rests.mu.Lock()
	defer s.rests.mu.Unlock()
	s.slowRuns.mu.Lock()
	if s.slowRuns.m == nil {
		s.slowRuns.m = map[string]int{}
	}
	if _, ok := s.slowRuns.m[key]; !ok && len(s.slowRuns.m) >= maxStatEntries {
		evictOne(s.slowRuns.m)
	}
	s.slowRuns.m[key]++
	n := s.slowRuns.m[key]
	if n >= 2 {
		delete(s.slowRuns.m, key)
	}
	s.slowRuns.mu.Unlock()
	if n >= 2 {
		if s.onSlowStartPromote != nil {
			s.onSlowStartPromote()
		}
		s.failedWithScopeLocked(c, modelgateway.ErrorUpstreamUnreachable, 0, 0, true)
	}
}

func (s *State) clearSlowStart(c Candidate) {
	s.slowRuns.mu.Lock()
	defer s.slowRuns.mu.Unlock()
	if s.slowRuns.m != nil {
		delete(s.slowRuns.m, modelKey(c.Who(), c.BackendModel))
	}
}

// OrderWithPolicy 按完整策略（D-124）排列候选顺序（不修改 cs）：
//  1. 确定性基础序：priority → member → account rank；
//  2. 执行主路由策略（order / weighted / rotate / least_used / fastest / cheapest / free_first / free_cheapest /
//     small_context_first / drain / manual）；
//  3. 限流沉底（sink_mode != keep 且策略允许沉底时）；
//  4. 通用上下文窗口过滤（roomy）：当已知请求估算 Token 超过某候选窗口且存在其他可容纳候选时，将过小候选移到末尾兜底；
//  5. 冷却中的候选排到可用候选之后；
//  6. 会话粘连（auto / session / turn / off / strict）；strict 模式下已粘连会话只返回粘连候选，不做跨候选切换。
func (s *State) OrderWithPolicy(group string, cs []Candidate, sticky string, policy Policy) []Candidate {
	if len(cs) == 0 {
		return nil
	}
	strategy := policy.Strategy
	if strategy == "" {
		strategy = StrategyOrder
	}
	out := slices.Clone(cs)
	slices.SortStableFunc(out, func(a, b Candidate) int {
		return cmp.Or(cmp.Compare(a.Priority, b.Priority), cmp.Compare(a.Member, b.Member), cmp.Compare(a.Rank, b.Rank))
	})

	// 先将明确容纳不下本次请求的小窗口候选拆分到末尾兜底（若存在可容纳或窗口未知的候选），确保主策略排序与会话粘连
	// 不会把过小候选拉到首位；同时保留 tooSmall 作为最终兜底（与 Magpie roomy 对齐，避免全员限流时丢失上下文超长提示）。
	var tooSmall []Candidate
	if policy.RequestTokens > 0 {
		out, tooSmall = RoomySplit(out, policy.RequestTokens)
	}

	switch strategy {
	case StrategyWeighted:
		out = s.weightedFirst(group, out)
	case StrategyRotate:
		out = s.rotateOrder(group, out, sticky, policy)
	case StrategyLeastUsed:
		out = s.leastUsedOrder(out)
	case StrategyFastest:
		out = s.fastestOrder(group, out)
	case StrategyCheapest:
		out = cheapestOrder(out)
	case StrategyFreeFirst:
		out = freeFirstOrder(out, false)
	case StrategyFreeCheapest:
		out = freeFirstOrder(out, true)
	case StrategySmallContextFirst:
		out = smallContextOrder(out, policy.RequestTokens)
	case StrategyDrain:
		out = s.drainOrder(group, out)
	case StrategyOrder, StrategyManual:
		// 保持 priority → rank 顺序
	}

	if policy.SinkMode != SinkKeep && strategy != StrategyWeighted && strategy != StrategyRotate && strategy != StrategyManual {
		out = s.sinkLast(out)
	}
	out = s.restLast(out)
	strictPinned := false
	if sticky != "" {
		out, strictPinned = s.affineWithPolicy(strategy, group, sticky, out, policy)
	}
	if len(tooSmall) > 0 && !strictPinned {
		out = append(out, tooSmall...)
	}
	return out
}

func (s *State) rotateOrder(group string, cs []Candidate, sticky string, policy Policy) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	// 当前会话会由粘连保留（且目标候选仍在列表中且未冷却）时，不推进轮询游标，避免浪费轮次。
	if s.willKeepSticky(sticky, policy, cs) {
		return cs
	}
	// 只在未冷却候选中轮转，冷却中的保持在末尾。
	awake := make([]Candidate, 0, len(cs))
	var resting []Candidate
	for _, c := range cs {
		if _, rest := s.RestOf(c); rest {
			resting = append(resting, c)
		} else {
			awake = append(awake, c)
		}
	}
	if len(awake) < 2 {
		return cs
	}
	start := s.turns.next(group) % len(awake)
	rotated := make([]Candidate, 0, len(cs))
	rotated = append(rotated, awake[start:]...)
	rotated = append(rotated, awake[:start]...)
	return append(rotated, resting...)
}

func (s *State) leastUsedOrder(cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	now := s.now()
	uses := make([]float64, len(cs))
	for i, c := range cs {
		uses[i] = s.usageOf(c, now)
	}
	idx := make([]int, len(cs))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool {
		return uses[idx[a]] < uses[idx[b]]
	})
	out := make([]Candidate, len(cs))
	for i, j := range idx {
		out[i] = cs[j]
	}
	return out
}

func (s *State) fastestOrder(group string, cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	now := s.now()
	var measured, unmeasured, resting []int
	ttfts := make([]float64, len(cs))
	tpss := make([]float64, len(cs))
	var paces []float64
	for i, c := range cs {
		if _, rest := s.RestOf(c); rest {
			resting = append(resting, i)
			continue
		}
		if ttft, tps, ok := s.speedOf(c, now); ok {
			ttfts[i], tpss[i] = ttft, tps
			measured = append(measured, i)
			if tps > 0 {
				paces = append(paces, tps)
			}
		} else {
			unmeasured = append(unmeasured, i)
		}
	}
	if len(measured) == 0 {
		return cs
	}
	midTPS := 0.0
	if len(paces) > 0 {
		sort.Float64s(paces)
		midTPS = paces[len(paces)/2]
	}
	est := make(map[int]float64, len(measured))
	for _, i := range measured {
		tps := tpss[i]
		if tps <= 0 {
			tps = midTPS
		}
		if tps > 0 {
			est[i] = ttfts[i] + speedRefTokens*1000.0/tps
		} else {
			est[i] = ttfts[i]
		}
	}
	sort.SliceStable(measured, func(a, b int) bool { return est[measured[a]] < est[measured[b]] })
	band := make(map[int]int, len(measured))
	top := 0.0
	for k, i := range measured {
		if k == 0 {
			top = est[i]
		} else if band[i] = band[measured[k-1]]; est[i] > speedAlikeBand*top {
			band[i]++
			top = est[i]
		}
	}
	sort.SliceStable(measured, func(a, b int) bool {
		if band[measured[a]] != band[measured[b]] {
			return band[measured[a]] < band[measured[b]]
		}
		return measured[a] < measured[b]
	})
	awake := append(measured, unmeasured...)
	if len(measured) > 0 && len(unmeasured) > 0 {
		s.speeds.mu.Lock()
		if s.speeds.probes == nil {
			s.speeds.probes = map[string]speedProbe{}
		}
		if _, ok := s.speeds.probes[group]; !ok && len(s.speeds.probes) >= maxPoolEntries {
			evictOne(s.speeds.probes)
		}
		p := s.speeds.probes[group]
		p.n++
		if p.n >= speedProbeEvery {
			pick := unmeasured[p.turns%len(unmeasured)]
			p.n, p.turns = 0, p.turns+1
			next := make([]int, 0, len(awake))
			next = append(next, pick)
			for _, x := range awake {
				if x != pick {
					next = append(next, x)
				}
			}
			awake = next
		}
		s.speeds.probes[group] = p
		s.speeds.mu.Unlock()
	}
	order := append(awake, resting...)
	out := make([]Candidate, len(cs))
	for i, j := range order {
		out[i] = cs[j]
	}
	return out
}

// sameCost 复刻 Magpie 的价格近似相等判定（差值在 1e-6 绝对或相对容差内视为同价，避免汇率/浮点舍入抖动）。
func sameCost(a, b float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d <= 1e-6 || d <= 1e-6*max(a, b)
}

func cheapestOrder(cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	out := slices.Clone(cs)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.HasPrice != b.HasPrice {
			return a.HasPrice
		}
		if !a.HasPrice {
			return false
		}
		if !sameCost(a.PricePerMillion, b.PricePerMillion) {
			return a.PricePerMillion < b.PricePerMillion
		}
		if !sameCost(a.CacheReadPricePerMillion, b.CacheReadPricePerMillion) {
			return a.CacheReadPricePerMillion < b.CacheReadPricePerMillion
		}
		return false
	})
	return out
}

func freeFirstOrder(cs []Candidate, thenCheapest bool) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	var free, paid []Candidate
	for _, c := range cs {
		if c.HasPrice && c.PricePerMillion <= 0 {
			free = append(free, c)
		} else {
			paid = append(paid, c)
		}
	}
	if thenCheapest {
		paid = cheapestOrder(paid)
	}
	return append(free, paid...)
}

func smallContextOrder(cs []Candidate, reqTokens int64) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	if reqTokens <= 0 {
		// 未知或极短请求：按已知窗口从小到大，未知窗口排后。
		out := slices.Clone(cs)
		sort.SliceStable(out, func(i, j int) bool {
			a, b := out[i].ContextTokens, out[j].ContextTokens
			if (a > 0) != (b > 0) {
				return a > 0
			}
			if a <= 0 {
				return false
			}
			return a < b
		})
		return out
	}
	var fits, unknown, tooSmall []Candidate
	for _, c := range cs {
		switch {
		case c.ContextTokens <= 0:
			unknown = append(unknown, c)
		case c.ContextTokens >= reqTokens:
			fits = append(fits, c)
		default:
			tooSmall = append(tooSmall, c)
		}
	}
	sort.SliceStable(fits, func(i, j int) bool { return fits[i].ContextTokens < fits[j].ContextTokens })
	// 若全员窗口都小于估算值，兜底按最大窗口优先（而非拒绝），让最大模型尽量承接或触发客户端压缩。
	sort.SliceStable(tooSmall, func(i, j int) bool { return tooSmall[i].ContextTokens > tooSmall[j].ContextTokens })
	out := make([]Candidate, 0, len(cs))
	out = append(out, fits...)
	out = append(out, unknown...)
	return append(out, tooSmall...)
}

// RoomySplit 将候选拆分为“可容纳或上下文窗口未知”与“明确小于估算请求 Token 数”两部分；
// 若全部过小或全部可容纳则返回 (cs, nil)，由调用方保留原列表作为兜底。
func RoomySplit(cs []Candidate, reqTokens int64) ([]Candidate, []Candidate) {
	if len(cs) < 2 || reqTokens <= 0 {
		return cs, nil
	}
	var fits, tooSmall []Candidate
	for _, c := range cs {
		if c.ContextTokens > 0 && c.ContextTokens < reqTokens {
			tooSmall = append(tooSmall, c)
		} else {
			fits = append(fits, c)
		}
	}
	if len(fits) == 0 || len(tooSmall) == 0 {
		return cs, nil
	}
	return fits, tooSmall
}

func (s *State) drainOrder(group string, cs []Candidate) []Candidate {
	if len(cs) < 2 {
		return cs
	}
	key := s.drainKey(group)
	if key == "" {
		return cs
	}
	at := -1
	for i, c := range cs {
		if c.key() == key {
			at = i
			break
		}
	}
	if at <= 0 {
		return cs
	}
	out := make([]Candidate, 0, len(cs))
	out = append(out, cs[at:]...)
	return append(out, cs[:at]...)
}
