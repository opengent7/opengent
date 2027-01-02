// 来源：yetone/magpie@36f6f507ae873249e3bde3d482147e6a5dc80e01（MIT，见 ../LICENSE.magpie 与 ../UPSTREAM.md）的 internal/gateway/routing.go、
// weighted.go、sink.go、rpm.go、concurrency.go、fallback.go（首字节之前的切换）、affinity.go 与 internal/provider/
// concurrency.go、group.go；逐文件的改动见各文件头。
package route

import (
	"bytes"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
)

const (
	StrategyOrder             = "order"
	StrategySmart             = "smart"
	StrategyWeighted          = "weighted"
	StrategyRotate            = "rotate"
	StrategyLeastUsed         = "least_used"
	StrategyPace              = "pace"
	StrategyPaceDrain         = "pace_drain"
	StrategyFastest           = "fastest"
	StrategyCheapest          = "cheapest"
	StrategyFreeFirst         = "free_first"
	StrategyFreeExpiring      = "free_expiring"
	StrategyFreeCheapest      = "free_cheapest"
	StrategySmallContextFirst = "small_context_first"
	StrategyDrain             = "drain"
	StrategyManual            = "manual"

	AffinityAuto    = "auto"
	AffinitySession = "session"
	AffinityTurn    = "turn"
	AffinityOff     = "off"
	AffinityStrict  = "strict"

	SinkSink = "sink"
	SinkKeep = "keep"
)

type Policy struct {
	Strategy          string
	AffinityMode      string
	SinkMode          string
	FirstTokenTimeout time.Duration
	Patience          time.Duration
	RequestTokens     int64
	IsNewUserTurn     bool
}

const (
	maxPoolEntries = 512
	maxStatEntries = 2048
)

type Limits struct {
	MaxConcurrency int
	MaxRPM         int
}

type AccountQuota struct {
	Known          bool
	UsedPercent    float64
	ResetsAt       time.Time
	WindowSpan     time.Duration
	HasCredits     bool
	IsSubscription bool
	FreeQuota      bool
}

type Candidate struct {
	Member                   int
	SnapshotIndex            int
	HasSnapshotIndex         bool
	ProviderID               string
	AccountID                string
	PluginKey                string
	Conversion               string
	Protocol                 wire.Protocol
	BackendModel             string
	EffortRoundDown          bool
	SingleUpstreamAccount    bool
	Priority                 int32
	Weight                   int32
	Rank                     int
	Limits                   Limits
	ProtocolScope            wire.Protocol
	ContextTokens            int64
	PricePerMillion          float64
	CacheReadPricePerMillion float64
	HasPrice                 bool
	ReasoningEffort          string
	UseFirst                 bool
	NoStandIn                bool
	Quota                    AccountQuota
}

func (c Candidate) Who() string { return c.ProviderID + "/" + c.AccountID }

func appendWho(dst []byte, c Candidate) []byte {
	dst = append(dst, c.ProviderID...)
	dst = append(dst, '/')
	return append(dst, c.AccountID...)
}

func sameWho(a, b Candidate) bool {
	if a.ProviderID == b.ProviderID {
		return a.AccountID == b.AccountID
	}
	if len(a.ProviderID)+len(a.AccountID) != len(b.ProviderID)+len(b.AccountID) {
		return false
	}
	var bufA, bufB [128]byte
	return bytes.Equal(appendWho(bufA[:0], a), appendWho(bufB[:0], b))
}

func (c Candidate) stableMemberIndex() int {
	if c.HasSnapshotIndex {
		return c.SnapshotIndex
	}
	return c.Member
}

func (c Candidate) key() string { return strconv.Itoa(c.stableMemberIndex()) + "|" + c.Who() }

type Options struct {
	Clock      clock.Clock
	StickyTTL  time.Duration
	MaxSticky  int
	MaxRests   int
	QueueLimit int
	QueueWait  time.Duration
	RPMWait    time.Duration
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

type Registry struct {
	opt     Options
	snap    atomic.Pointer[map[string]*State]
	mu      sync.Mutex
	tenants map[string]*State
}

func NewRegistry(opt Options) *Registry {
	m := map[string]*State{}
	r := &Registry{opt: opt.withDefaults(), tenants: m}
	r.snap.Store(&m)
	return r
}

func (r *Registry) Tenant(tenantID string) *State {
	if m := r.snap.Load(); m != nil {
		if s := (*m)[tenantID]; s != nil {
			return s
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tenants == nil {
		r.tenants = map[string]*State{}
	}
	if s := r.tenants[tenantID]; s != nil {
		return s
	}
	s := newState(r.opt)
	next := make(map[string]*State, len(r.tenants)+1)
	for k, v := range r.tenants {
		next[k] = v
	}
	next[tenantID] = s
	r.tenants = next
	r.snap.Store(&next)
	return s
}

type State struct {
	opt                 Options
	rests               rests
	rounds              rounds
	sunk                sinks
	lanes               lanes
	rpms                rpms
	sticky              stickies
	turns               turnCursors
	usage               usageTrack
	speeds              speedTrack
	drains              drainCursors
	slowRuns            slowRunTrack
	onSlowStartPromote  func()
	onAfterLaneSnapshot func()
}

func newState(opt Options) *State {
	return &State{opt: opt}
}

func (s *State) now() time.Time { return s.opt.Clock.Now() }
