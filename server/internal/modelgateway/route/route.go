// Package route 是模型网关的路由与调度（M6 L 阶段 1，plan-model-gateway-plugins.md §4.4、§6.3.2 的 route 行）：把一个
// 已发布路由组版本的成员展开为"成员 × 账户"候选，按策略排序（order 按 priority；weighted 平滑加权轮转），被限流的账户
// 沉到同一成员的末尾（sink），失败后的账户冷却并排到最后，按账户限制同时请求数与每分钟请求数，首字节之前有界失败切换，
// 会话粘连到上次回答的账户。
//
// 与 Magpie 上游的区别：上游的 routed / wrr / sunk / sticks / restingUntil 都是包级全局变量，按供应商 / Key 全局共享（粘连
// 还会落盘）。这里全部放在按租户隔离的 State 中，由 Host 经 Registry 注入：一个租户的冷却、轮转、排队与粘连不会影响另一个
// 租户，也不在请求之外持有任何凭据或正文。会话粘连只保存会话键的哈希（D-078），带过期时间，不落盘、不进日志。失败分类只看
// 插件给出的错误类别、HTTP 状态码与 Retry-After，不读错误正文。
//
// 来源：yetone/magpie@588ad98b8aa48abc55f40be551b080d777732a10（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）的 internal/gateway/routing.go、
// weighted.go、sink.go、rpm.go、concurrency.go、fallback.go（首字节之前的切换）、affinity.go 与 internal/provider/
// concurrency.go、group.go；逐文件的改动见各文件头。
package route

import (
	"strconv"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

// 路由策略、粘连与限流模式（与 domain.RouteStrategy* / RouteAffinity* / RouteSink* 一致，D-124）。
const (
	// StrategyOrder 按成员优先级与账户顺序调度。
	StrategyOrder = "order"
	// StrategyWeighted 按成员权重平滑轮转候选账户。
	StrategyWeighted = "weighted"
	// StrategyRotate 每轮请求轮换下一个候选。
	StrategyRotate = "rotate"
	// StrategyLeastUsed 按近期衰减 Token 用量最少优先。
	StrategyLeastUsed = "least_used"
	// StrategyFastest 按近期首内容耗时与输出速度最快优先。
	StrategyFastest = "fastest"
	// StrategyCheapest 按目录价格最便宜优先。
	StrategyCheapest = "cheapest"
	// StrategyFreeFirst 免费目录条目优先。
	StrategyFreeFirst = "free_first"
	// StrategyFreeCheapest 先免费，再按价格最便宜优先。
	StrategyFreeCheapest = "free_cheapest"
	// StrategySmallContextFirst 优先选能容纳请求的最小上下文窗口成员。
	StrategySmallContextFirst = "small_context_first"
	// StrategyDrain 停留在当前候选直到额度耗尽再切换下一个。
	StrategyDrain = "drain"
	// StrategyManual 手动指定单个成员（发布时编译为单成员 order 快照）。
	StrategyManual = "manual"

	// AffinityAuto 缓存新鲜时跨轮保持、回合内始终保持。
	AffinityAuto = "auto"
	// AffinitySession 整会话保持（OpenGent 默认）。
	AffinitySession = "session"
	// AffinityTurn 仅单轮工具调用内保持。
	AffinityTurn = "turn"
	// AffinityOff 每次请求重新路由。
	AffinityOff = "off"
	// AffinityStrict 严格固定到已粘连候选，不故障切换。
	AffinityStrict = "strict"

	// SinkSink 限流后沉到末尾（OpenGent 默认）。
	SinkSink = "sink"
	// SinkKeep 限流冷却结束后保持原位。
	SinkKeep = "keep"
)

// Policy 描述一次请求所使用的路由组策略配置（D-124）。
type Policy struct {
	Strategy          string
	AffinityMode      string
	SinkMode          string
	FirstTokenTimeout time.Duration
	Patience          time.Duration
	// RequestTokens 是按 len(body)/4 纯内存估算的请求 Token 数，供 small_context_first 与 roomy 窗口过滤使用。
	RequestTokens int64
	// IsNewUserTurn 标明本请求是否为新用户回合（非工具结果续轮），供 turn / auto 粘连与 rotate 轮询使用。
	IsNewUserTurn bool
}

// maxPoolEntries 限制每个租户在内存中保存的池级/候选级动态路由状态条目数，防止版本更迭或模型增多导致无界增长（D-124）。
const (
	maxPoolEntries = 512
	maxStatEntries = 2048
)

// Limits 是一个账户的调度限制；0 表示不限。
type Limits struct {
	// MaxConcurrency 是同时在上游的请求数上限（上游 MaxConcurrency）。
	MaxConcurrency int
	// MaxRPM 是任意 60 秒内发往上游的请求数上限（上游 MaxRPM）。
	MaxRPM int
}

// Candidate 是一个候选：路由组的一个成员与该成员连接下的一个账户。不含地址与凭据（由 Host 在尝试时解析）。
type Candidate struct {
	// Member 是成员在路由组当前展开切片中的位置（用于定位 Prices / MemberIndexes）；
	// SnapshotIndex 是成员在发布版本 members_snapshot 中的稳定序号（HasSnapshotIndex 为 true 时作为 drain / 加权 / 粘连的稳定身份）。
	Member           int
	SnapshotIndex    int
	HasSnapshotIndex bool
	ProviderID       string
	AccountID        string
	PluginKey        string
	// Conversion is the connection's configured conversion location.
	Conversion string
	// Protocol 是成员登记的上游协议；与客户端协议不同时由插件做协议转换。Conversion 为 backend 时 Host 可改用客户端协议
	// 直通外部后端（gateway.candidateProtocol），此时 Protocol 只作回退。
	Protocol     wire.Protocol
	BackendModel string
	// EffortRoundDown is the member's effort rounding (Member.EffortRoundDown).
	EffortRoundDown bool
	// SingleUpstreamAccount is the member's attestation (Member.SingleUpstreamAccount).
	SingleUpstreamAccount bool
	Priority              int32
	Weight                int32
	// Rank 是账户在其连接账户列表中的位置（order 策略同一成员内按它依次尝试）。
	Rank   int
	Limits Limits
	// ProtocolScope 是外部 connector 本次收到的协议（Host 设置：conversion=backend 直通时即客户端协议，否则为成员协议）；
	// 自有供应商为空。不为空时上游的 403 只冷却"该账户 × 这个协议"（Rest.Protocol），同一成员上收到其他协议的请求照常可用：
	// 外部后端按协议允许或拒绝（Sub2API 的 openai 平台分组未打开 allow_messages_dispatch 时 Messages 为 403），而 Gateway
	// 不读错误正文，无法区分"凭据失效"与"该协议不允许"。401 与其他失败仍按整个账户冷却。
	ProtocolScope wire.Protocol
	// ContextTokens 是目录条目的上下文窗口（0 表示未知），供 small_context_first 与 roomy 过滤使用（D-124）。
	ContextTokens int64
	// PricePerMillion 是输入+输出每百万 Token 的估算参考单价（USD）；CacheReadPricePerMillion 是缓存读取单价；
	// HasPrice 为 false 表示未定价（D-124）。
	PricePerMillion          float64
	CacheReadPricePerMillion float64
	HasPrice                 bool
	// ReasoningEffort 是成员级可选默认推理强度覆盖（D-124）。
	ReasoningEffort string
}

// Who 是候选的账户：冷却、沉底、并发与每分钟请求数都按账户计（同一账户被多个成员引用时共用）。
func (c Candidate) Who() string { return c.ProviderID + "/" + c.AccountID }

// stableMemberIndex 返回候选在发布快照中的稳定成员序号；未显式设置时回退到展开切片下标 Member。
func (c Candidate) stableMemberIndex() int {
	if c.HasSnapshotIndex {
		return c.SnapshotIndex
	}
	return c.Member
}

// key 是候选在路由组内的身份（发布成员序号 + 账户），加权轮转、会话粘连与 drain 游标按它计数。
func (c Candidate) key() string { return strconv.Itoa(c.stableMemberIndex()) + "|" + c.Who() }

// Options 配置 Registry 创建的每个租户 State。
type Options struct {
	// Clock 是冷却、每分钟请求数与粘连过期的时间来源；nil 时用系统时钟。
	Clock clock.Clock
	// StickyTTL 是会话粘连的有效期（自上次回答起）；0 时为 1 小时。
	StickyTTL time.Duration
	// MaxSticky 是每个租户最多保存的会话粘连数；0 时为 10000。超出时先丢弃过期的，再丢弃最早的。
	MaxSticky int
	// MaxRests 是每个租户最多保存的冷却条目数（含按模型 / 按协议的细粒度冷却，D-122）；0 时为 4096。
	// 超出时先清理已过期条目，再淘汰截止时间最早的条目。
	MaxRests int
	// QueueLimit 是每个账户最多排队的请求数（同时请求数已满时）；0 时为 64。
	QueueLimit int
	// QueueWait 是排队的最长等待；0 时为 30 秒。
	QueueWait time.Duration
	// RPMWait 是等待每分钟请求数空位的最长时间；0 时为 30 秒。等待更久的请求立即换下一个候选。
	RPMWait time.Duration
}

func (o Options) withDefaults() Options {
	if o.Clock == nil {
		o.Clock = clock.Real{}
	}
	if o.StickyTTL <= 0 {
		o.StickyTTL = time.Hour
	}
	if o.MaxSticky <= 0 {
		o.MaxSticky = 10000
	}
	if o.MaxRests <= 0 {
		o.MaxRests = 4096
	}
	if o.QueueLimit <= 0 {
		o.QueueLimit = 64
	}
	if o.QueueWait <= 0 {
		o.QueueWait = 30 * time.Second
	}
	if o.RPMWait <= 0 {
		o.RPMWait = 30 * time.Second
	}
	return o
}

// Registry 持有每个租户的路由状态。Host（Gateway 的模型网关）创建一个并注入；没有包级状态。
type Registry struct {
	opt     Options
	mu      sync.Mutex
	tenants map[string]*State
}

// NewRegistry 创建 Registry。
func NewRegistry(opt Options) *Registry {
	return &Registry{opt: opt.withDefaults(), tenants: map[string]*State{}}
}

// Tenant 返回租户的路由状态（首次使用时创建）。不同租户的 State 互不共享任何数据。
func (r *Registry) Tenant(tenantID string) *State {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.tenants[tenantID]
	if s == nil {
		s = newState(r.opt)
		r.tenants[tenantID] = s
	}
	return s
}

// State 是一个租户的路由状态：冷却、加权轮转、沉底顺序、并发与每分钟请求数、会话粘连、轮询、用量衰减、测速、耗尽游标与慢启动计数。并发安全。
type State struct {
	opt                Options
	rests              rests
	rounds             rounds
	sunk               sinks
	lanes              lanes
	rpms               rpms
	sticky             stickies
	turns              turnCursors
	usage              usageTrack
	speeds             speedTrack
	drains             drainCursors
	slowRuns           slowRunTrack
	onSlowStartPromote func() // 仅单测注入：在慢启动计数清零后、写入冷却前触发（仍持 rests.mu），用于验证原子性。
}

func newState(opt Options) *State {
	return &State{opt: opt}
}

func (s *State) now() time.Time { return s.opt.Clock.Now() }
