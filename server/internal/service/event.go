package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pubsub"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// EventChannel 是实例事件的广播频道，与迁移 00021 中触发器的 pg_notify 频道一致。
const EventChannel = "og_events"

// EventRetention 是事件的保留期（续传窗口）。
const EventRetention = 24 * time.Hour

// maxBacklog 是一次续传最多补发的事件数；超过时发送 resync，由客户端重新拉取列表。
const maxBacklog = 1000

// eventAuthorizationTimeout 限制长连接每次重新校验权限占用数据库连接的时间。
const eventAuthorizationTimeout = 5 * time.Second

const (
	// EventResync 提醒客户端重新拉取列表，因为续传窗口已失效或可见范围发生变化。
	EventResync = "resync"
	// EventAccessChanged 是权限变化通知（迁移 00022 的触发器发送），不推送给客户端。
	EventAccessChanged = "access.changed"
	// EventEnvironmentResync 是环境 ID 发布闸门切换通知（SetEnvironmentIDRollout 发送），收到后向客户端发送 resync。
	EventEnvironmentResync = "environment.resync"
	// EventDirectoryResync 是实例转移后向原所有者发送的定向目录失效通知（og_emit_instance_event 发送），不直接暴露给客户端，转为 resync。
	EventDirectoryResync = "directory.resync"
)

// Event 是推送给客户端的一个事件。Seq 为 0 的事件（resync）没有续传位置。
type Event struct {
	Seq  int64
	Type string
	Data json.RawMessage
}

// wireEvent 是 pg_notify 的负载格式（见迁移 00021 的 og_emit_event）。
type wireEvent struct {
	Seq        int64  `json:"seq"`
	TenantID   string `json:"tenant_id"`
	ProjectID  string `json:"project_id"`
	InstanceID string `json:"instance_id"`
	OwnerID    string `json:"owner_id"`
	// UserID 用于定向失效通知：access.changed 权限变化涉及的用户（空表示租户内全部用户），或 directory.resync 实例转移前的原所有者。
	UserID string          `json:"user_id"`
	Type   string          `json:"type"`
	Data   json.RawMessage `json:"data"`
}

// EventService 提供实例事件流（需求文档 §6.4、§7.4）。
type EventService struct {
	store  Store
	bus    pubsub.Bus
	logger *slog.Logger
}

// NewEventService 创建 EventService。
func NewEventService(s Store, bus pubsub.Bus, logger *slog.Logger) *EventService {
	return &EventService{store: s, bus: bus, logger: logger}
}

// eventFilter 判断事件对调用者是否可见，与实例访问规则一致：自己的实例要求仍是该项目成员（超级管理员除外）；
// scope=tenant 时另加全部实例（租户管理员）或所管理项目中的实例（项目管理员）。
type eventFilter struct {
	tenantID   string
	userID     string
	active     bool
	all        bool
	superAdmin bool
	projects   map[string]bool
	member     map[string]bool
}

func (f eventFilter) visible(tenantID, projectID, ownerID string) bool {
	own := ownerID == f.userID && (f.superAdmin || f.member[projectID])
	return f.active && tenantID == f.tenantID && (f.all || own || f.projects[projectID])
}

func (f eventFilter) equal(other eventFilter) bool {
	if f.tenantID != other.tenantID || f.userID != other.userID || f.active != other.active || f.all != other.all ||
		f.superAdmin != other.superAdmin {
		return false
	}
	return sameSet(f.projects, other.projects) && sameSet(f.member, other.member)
}

func sameSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func mapKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// EventStream 是一个打开的事件流：先补发续传位置之后的事件，再推送实时事件。
// 同一个事件流的 Next 调用必须串行执行，以保持续传位置与权限快照一致。
type EventStream struct {
	backlog          []wireEvent
	pendingLive      []wireEvent
	live             <-chan []byte
	filter           eventFilter
	rollout          string
	resyncSeq        int64
	emittedResyncSeq int64
	last             int64
	logger           *slog.Logger
	store            Store
	scope            string
}

// Open 打开当前租户的事件流。scope 为 mine 时只有自己的实例；为 tenant 时与 GET /instances?scope=tenant 一致。
// lastEventID 为续传位置（空表示只接收实时事件）。
// 调用方应在停止读取或打开失败后取消 ctx，以释放广播订阅。
func (s *EventService) Open(ctx context.Context, scope, lastEventID string) (*EventStream, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.CanTenant(p, authz.TenantRead); err != nil {
		return nil, err
	}
	var last int64
	if lastEventID != "" {
		if last, err = strconv.ParseInt(lastEventID, 10, 64); err != nil || last < 0 {
			return nil, invalidArgument("last_event_id", errors.New("last_event_id must be a non-negative integer"))
		}
	}
	switch scope {
	case "", "mine":
	case "tenant":
	default:
		return nil, invalidArgument("scope", errors.New("scope must be mine or tenant"))
	}
	// 先订阅再读取积压，保证两者之间产生的事件不会丢失（重复的按 seq 去掉）。
	live, err := s.bus.Subscribe(ctx, EventChannel)
	if err != nil {
		return nil, fmt.Errorf("subscribe events: %w", err)
	}
	st := &EventStream{
		live: live, filter: eventFilter{tenantID: sc.TenantID, userID: p.UserID}, last: last,
		logger: s.logger, store: s.store, scope: scope,
	}
	// 在单个 REPEATABLE READ 只读快照中读取权限、发布闸门水位、回放事件与租户最大 seq，
	// 保证回放结果与去重游标 st.last 基于完全一致的数据库快照，避免两次查询之间新提交的事件被误计入 st.last 而丢弃。
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true}, func(q *sqlc.Queries) error {
		st.filter, err = loadEventFilter(ctx, q, sc.TenantID, p.UserID, scope)
		if err != nil {
			return err
		}
		if !st.filter.active {
			return errs.NotFound("tenant")
		}
		rolloutState, err := q.GetEnvironmentIDRolloutState(ctx)
		if err != nil {
			return err
		}
		st.rollout = rolloutState.EnvironmentIDRollout
		st.resyncSeq = rolloutState.EnvironmentIDResyncSeq
		if last == 0 {
			return nil
		}
		needResync := false
		replayAfter := last
		if last <= rolloutState.EnvironmentIDResyncSeq {
			needResync = true
			// 丢弃切换前（seq <= 水位）的全部积压，由客户端收到 resync 后重载实例列表与告警历史，再补发切换后的有界可见事件。
			replayAfter = rolloutState.EnvironmentIDResyncSeq
		} else {
			exists, err := q.InstanceEventExists(ctx, sqlc.InstanceEventExistsParams{TenantID: sc.TenantID, Seq: last})
			if err != nil {
				return err
			}
			if !exists {
				maxSeq, err := q.MaxTenantEventSeq(ctx, sc.TenantID)
				if err != nil {
					return err
				}
				// 游标已过期或超前于当前库序列（例如恢复了更早的数据库备份）：重置为库中已提交最大位置，避免后续新事件被误判为重复而丢弃。
				st.last = maxSeq
				st.emittedResyncSeq = st.resyncSeq
				st.backlog = append(st.backlog, wireEvent{Type: EventResync, Data: json.RawMessage(`{}`)})
				return nil
			}
		}
		adminProjects := mapKeys(st.filter.projects)
		memberProjects := mapKeys(st.filter.member)
		queryVisible := func(after int64) ([]sqlc.InstanceEvent, error) {
			return q.ListVisibleInstanceEventsAfter(ctx, sqlc.ListVisibleInstanceEventsAfterParams{
				TenantID:       sc.TenantID,
				AfterSeq:       after,
				AllVisible:     st.filter.all,
				AdminProjects:  adminProjects,
				UserID:         p.UserID,
				SuperAdmin:     st.filter.superAdmin,
				MemberProjects: memberProjects,
				MaxRows:        maxBacklog + 1,
			})
		}
		rows, err := queryVisible(replayAfter)
		if err != nil {
			return err
		}
		rolloutAfter, err := q.GetEnvironmentIDRolloutState(ctx)
		if err != nil {
			return err
		}
		st.rollout = rolloutAfter.EnvironmentIDRollout
		st.resyncSeq = rolloutAfter.EnvironmentIDResyncSeq
		if rolloutAfter != rolloutState || last <= rolloutAfter.EnvironmentIDResyncSeq {
			needResync = true
		}
		if len(rows) > maxBacklog {
			if replayAfter < rolloutAfter.EnvironmentIDResyncSeq {
				replayAfter = rolloutAfter.EnvironmentIDResyncSeq
				rows, err = queryVisible(replayAfter)
				if err != nil {
					return err
				}
			}
			if len(rows) > maxBacklog {
				maxSeq, err := q.MaxTenantEventSeq(ctx, sc.TenantID)
				if err != nil {
					return err
				}
				st.last = maxSeq
				st.emittedResyncSeq = st.resyncSeq
				st.backlog = append(st.backlog, wireEvent{Type: EventResync, Data: json.RawMessage(`{}`)})
				return nil
			}
		}
		for _, r := range rows {
			if r.PreviousOwnerID.Valid && r.PreviousOwnerID.String == p.UserID && !st.filter.visible(r.TenantID, r.ProjectID, r.OwnerID) {
				needResync = true
				st.pruneForVisibility(r.InstanceID, "")
			} else if st.filter.visible(r.TenantID, r.ProjectID, r.OwnerID) {
				if needResync && r.Seq <= st.resyncSeq {
					st.last = r.Seq
					continue
				}
				st.backlog = append(st.backlog, wireEvent{
					Seq: r.Seq, TenantID: r.TenantID, ProjectID: r.ProjectID, InstanceID: r.InstanceID, OwnerID: r.OwnerID,
					Type: r.Type, Data: sanitizeInstanceEventData(r.Type, r.Data, r.Seq, st.rollout, st.resyncSeq),
				})
			}
			st.last = r.Seq
		}
		if needResync {
			// st.last 在同一 REPEATABLE READ 快照内直接重置为本租户实际已提交的最大 seq（与 !exists 和超限分支一致）：
			// 绝不保留高于 maxSeq 的旧/外租户/跨库恢复游标，也不推进到跨租户的 environment_id_resync_seq，
			// 避免晚于切换提交的本租户事件（创建、操作阶段、警告）被误判为重复而丢弃。
			maxSeq, err := q.MaxTenantEventSeq(ctx, sc.TenantID)
			if err != nil {
				return err
			}
			st.last = maxSeq
			st.emittedResyncSeq = st.resyncSeq
			st.backlog = append([]wireEvent{{Type: EventResync, Data: json.RawMessage(`{}`)}}, st.backlog...)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("open event stream in %s: %w", sc.TenantID, err)
	}
	return st, nil
}

// Next 返回下一个可见事件。ok 为 false 表示事件流已结束（ctx 结束、广播中断或访问权被撤销），客户端应重新连接续传；
// 可见范围或环境 ID 发布闸门变化时先推送 resync。
// 直通实时投递分支（等待 st.live 新通知）仅在收到涉及调用者的 access.changed / directory.resync / environment.resync 通知或心跳时
// 开启只读事务复核权限与发布闸门，不为普通实时事件查询数据库；但重连回放积压（backlog，Seq > 0）以及排空已缓冲实时队列（pendingLive）期间，
// 每弹出一条事件前都会通过 drainLive(..., checkStore=true) 开启只读事务复核访问权限与发布闸门水位，避免在滞后队列里继续输出已失权或跨闸门切换的旧事件。
// 心跳由调用方在等待期间发送。
func (st *EventStream) Next(ctx context.Context, heartbeat <-chan time.Time, beat func() error) (Event, bool) {
	if ctx.Err() != nil {
		return Event{}, false
	}
	if len(st.backlog) > 0 {
		if st.backlog[0].Seq > 0 {
			if e, ok, interrupted := st.drainLive(ctx, nil, false, true); interrupted {
				return e, ok
			}
		}
		if len(st.backlog) > 0 {
			w := st.backlog[0]
			st.backlog = st.backlog[1:]
			data := w.Data
			if w.Seq > 0 {
				data = sanitizeInstanceEventData(w.Type, w.Data, w.Seq, st.rollout, st.resyncSeq)
			}
			return Event{Seq: w.Seq, Type: w.Type, Data: data}, true
		}
	}
	if len(st.pendingLive) > 0 {
		if e, ok, interrupted := st.drainLive(ctx, nil, false, true); interrupted {
			return e, ok
		}
		if len(st.pendingLive) > 0 {
			return st.popPendingLive(), true
		}
	}
	for {
		select {
		case <-ctx.Done():
			return Event{}, false
		case <-heartbeat:
			if e, ok, done := st.recheck(ctx); done {
				return e, ok
			}
			if beat() != nil {
				return Event{}, false
			}
		case raw, ok := <-st.live:
			if !ok {
				return Event{}, false
			}
			if e, ok, interrupted := st.drainLive(ctx, raw, true, false); interrupted {
				return e, ok
			}
			if len(st.pendingLive) > 0 {
				return st.popPendingLive(), true
			}
		}
	}
}

func (st *EventStream) popPendingLive() Event {
	w := st.pendingLive[0]
	st.pendingLive = st.pendingLive[1:]
	if w.Seq > st.last {
		st.last = w.Seq
	}
	return Event{
		Seq:  w.Seq,
		Type: w.Type,
		Data: sanitizeInstanceEventData(w.Type, w.Data, w.Seq, st.rollout, st.resyncSeq),
	}
}

// drainLive 非阻塞排空当前已到达 st.live 的全部通知：
//   - 即使普通实时分支上失效通知（environment.resync / access.changed / directory.resync）排在旧事件之后，也会在发出旧事件前先被消费：
//     environment.resync 刷新发布闸门水位后按 pruneBeforeResyncWatermark 丢弃 seq <= resyncSeq 的旧事件（避免将旧告警与其重启状态转换拆散），保留切换后已入队或随后到达的新事件；
//     directory.resync / access.changed 按最新可见范围剪裁失权或被转出实例的事件，保留仍可见实例的完整事件序列（含告警与状态转换）；
//   - 无关租户或调用者不可见的普通通知当场丢弃，可见待发队列上限固定为 maxBacklog，溢出时清空队列并收口为单次 resync，防止慢连接无限增长内存；
//   - checkStore 为 true 时（仅用于重连积压回放与已缓冲队列排空路径），即使 st.live 没有新通知也会开只读事务复核权限与发布闸门状态。
func (st *EventStream) drainLive(ctx context.Context, first []byte, hasFirst, checkStore bool) (Event, bool, bool) {
	resyncNeeded := false
	ingest := func(raw []byte) (Event, bool, bool) {
		var w wireEvent
		if err := json.Unmarshal(raw, &w); err != nil {
			st.logger.WarnContext(ctx, "malformed event notification", "error", err)
			return Event{}, false, false
		}
		switch w.Type {
		case EventEnvironmentResync:
			prevResyncSeq := st.resyncSeq
			e, ok, done := st.recheck(ctx)
			if done && !ok {
				return e, false, true
			}
			if st.store != nil {
				// 仅丢弃 seq <= resyncSeq 的切换前旧事件，保留切换后已入队的新事件（例如 Open 在订阅与查库之间发生的切换后提交的 warning）。
				st.pruneBeforeResyncWatermark()
				if !done && w.Seq > 0 && st.resyncSeq == prevResyncSeq && st.emittedResyncSeq >= w.Seq {
					// Open 或先前 recheck 已针对同一轮（或更新）切换水位发出过 resync，且本次 recheck 未发现新的权限/可见范围变化，跳过重复推送。
					return Event{}, false, false
				}
				st.emittedResyncSeq = st.resyncSeq
			} else {
				// 无 store 的纯内存测试无法从库刷新水位，按通知到达顺序清空此前排队的旧事件。
				st.backlog, st.pendingLive = nil, nil
			}
			resyncNeeded = true
			return Event{}, false, false
		case EventAccessChanged:
			if (w.TenantID == "" || w.TenantID == st.filter.tenantID) &&
				(w.UserID == "" || w.UserID == st.filter.userID) {
				if e, ok, done := st.recheck(ctx); done {
					if !ok {
						return e, false, true
					}
					resyncNeeded = true
				}
			}
			return Event{}, false, false
		case EventDirectoryResync:
			if w.TenantID == st.filter.tenantID && w.UserID == st.filter.userID {
				if e, ok, done := st.recheck(ctx); done {
					if !ok {
						return e, false, true
					}
					if !st.filter.visible(w.TenantID, w.ProjectID, w.OwnerID) {
						st.pruneForVisibility(w.InstanceID, w.ProjectID)
					}
					resyncNeeded = true
				} else if !st.filter.visible(w.TenantID, w.ProjectID, w.OwnerID) {
					st.pruneForVisibility(w.InstanceID, w.ProjectID)
					resyncNeeded = true
				}
			}
			return Event{}, false, false
		}
		lastSeq := st.last
		if n := len(st.backlog); n > 0 && st.backlog[n-1].Seq > lastSeq {
			lastSeq = st.backlog[n-1].Seq
		}
		if n := len(st.pendingLive); n > 0 && st.pendingLive[n-1].Seq > lastSeq {
			lastSeq = st.pendingLive[n-1].Seq
		}
		if w.Seq <= lastSeq || !st.filter.visible(w.TenantID, w.ProjectID, w.OwnerID) {
			return Event{}, false, false
		}
		if len(st.backlog)+len(st.pendingLive) >= maxBacklog {
			st.backlog, st.pendingLive = nil, nil
			st.last = w.Seq
			resyncNeeded = true
			return Event{}, false, false
		}
		st.pendingLive = append(st.pendingLive, w)
		return Event{}, false, false
	}

	if hasFirst {
		if e, ok, stop := ingest(first); stop {
			return e, ok, true
		}
	}
	for st.live != nil {
		select {
		case raw, ok := <-st.live:
			if !ok {
				st.backlog, st.pendingLive = nil, nil
				return Event{}, false, true
			}
			if e, ok, stop := ingest(raw); stop {
				return e, ok, true
			}
		default:
			goto drained
		}
	}
drained:
	if resyncNeeded {
		return Event{Type: EventResync, Data: json.RawMessage(`{}`)}, true, true
	}
	if checkStore && st.store != nil {
		if e, ok, done := st.recheck(ctx); done {
			return e, ok, true
		}
	}
	return Event{}, false, false
}

// pruneForVisibility 按当前可见范围移除已失权或被转出的实例事件（若通知携带 instance_id 则精确按实例过滤；
// 仅在旧版通知省略 instance_id 时回退到按 dropProjectID 保守过滤），同时保留其余仍可见实例的完整事件序列（含 instance.updated 与告警），
// 避免剥离重启状态转换导致旧告警误复活。
func (st *EventStream) pruneForVisibility(dropInstanceID, dropProjectID string) {
	keep := func(w wireEvent) bool {
		if w.Type == EventResync {
			return false
		}
		if dropInstanceID != "" {
			if w.InstanceID == dropInstanceID {
				return false
			}
		} else if dropProjectID != "" && w.ProjectID == dropProjectID {
			return false
		}
		return w.TenantID == "" || st.filter.visible(w.TenantID, w.ProjectID, w.OwnerID)
	}
	st.backlog = filterWireEvents(st.backlog, keep)
	st.pendingLive = filterWireEvents(st.pendingLive, keep)
}

// pruneBeforeResyncWatermark 在发布闸门或切换水位变化时移除所有 seq <= resyncSeq 的旧事件（含告警与状态更新，
// 避免孤立回放切换前的旧告警），仅按实际移除的本租户事件推进续传位置（绝不推进到跨租户的 resyncSeq，以免吞掉晚于切换提交的小 seq 事务），
// 并按当前可见范围过滤剩余事件。
func (st *EventStream) pruneBeforeResyncWatermark() {
	keep := func(w wireEvent) bool {
		if w.Type == EventResync {
			return false
		}
		if w.Seq <= st.resyncSeq {
			if w.Seq > st.last {
				st.last = w.Seq
			}
			return false
		}
		return w.TenantID == "" || st.filter.visible(w.TenantID, w.ProjectID, w.OwnerID)
	}
	st.backlog = filterWireEvents(st.backlog, keep)
	st.pendingLive = filterWireEvents(st.pendingLive, keep)
}

func filterWireEvents(in []wireEvent, keep func(wireEvent) bool) []wireEvent {
	if len(in) == 0 {
		return nil
	}
	out := in[:0]
	for _, w := range in {
		if keep(w) {
			out = append(out, w)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// recheck 重新校验访问权限与发布闸门水位。done 为 true 时直接向调用方返回 (e, ok)：
// 访问权被撤销或校验失败时清空全部待发队列并结束流（ok 为 false）；
// 闸门水位变化时丢弃 seq <= resyncSeq 的全部旧事件并按最新可见范围过滤，仅可见范围变化时保留仍可见实例的完整事件序列（含告警与状态转换），
// 随后返回 resync，调用方不得再清空队列。
func (st *EventStream) recheck(ctx context.Context) (e Event, ok, done bool) {
	if st.store == nil {
		return Event{}, false, false
	}
	filterChanged, rolloutChanged, err := st.refreshAuthorization(ctx)
	switch {
	case err != nil:
		st.backlog, st.pendingLive = nil, nil
		st.logger.WarnContext(ctx, "event stream authorization refresh failed", "error", err)
		return Event{}, false, true
	case !st.filter.active:
		st.backlog, st.pendingLive = nil, nil
		return Event{}, false, true
	case rolloutChanged:
		st.pruneBeforeResyncWatermark()
		st.emittedResyncSeq = st.resyncSeq
		return Event{Type: EventResync, Data: json.RawMessage(`{}`)}, true, true
	case filterChanged:
		st.pruneForVisibility("", "")
		return Event{Type: EventResync, Data: json.RawMessage(`{}`)}, true, true
	}
	return Event{}, false, false
}

// refreshAuthorization 重新读取租户成员关系与项目管理员角色。
// 事件流可能比打开它的请求存活更久，不能继续信任打开时的授权快照。
func (st *EventStream) refreshAuthorization(ctx context.Context) (filterChanged, rolloutChanged bool, err error) {
	checkCtx, cancel := context.WithTimeout(ctx, eventAuthorizationTimeout)
	defer cancel()
	var next eventFilter
	var rolloutState sqlc.GetEnvironmentIDRolloutStateRow
	err = st.store.WithScope(checkCtx, store.Scope{TenantID: st.filter.tenantID, UserID: st.filter.userID, ReadOnly: true}, func(q *sqlc.Queries) error {
		var qErr error
		if next, qErr = loadEventFilter(checkCtx, q, st.filter.tenantID, st.filter.userID, st.scope); qErr != nil {
			return qErr
		}
		rolloutState, qErr = q.GetEnvironmentIDRolloutState(checkCtx)
		return qErr
	})
	if err != nil {
		return false, false, err
	}
	filterChanged = !st.filter.equal(next)
	rolloutChanged = st.rollout != rolloutState.EnvironmentIDRollout || st.resyncSeq != rolloutState.EnvironmentIDResyncSeq
	st.filter, st.rollout, st.resyncSeq = next, rolloutState.EnvironmentIDRollout, rolloutState.EnvironmentIDResyncSeq
	return filterChanged, rolloutChanged, nil
}

// sanitizeInstanceEventData 在发布闸门非 complete 或事件早于最近一次闸门切换水位时，将 instance.updated 中的环境 ID 采用状态收口为 confirming / pending=true。
func sanitizeInstanceEventData(eventType string, raw json.RawMessage, seq int64, rollout string, resyncSeq int64) json.RawMessage {
	if eventType != "instance.updated" || (rollout == domain.EnvironmentIDRolloutComplete && seq > resyncSeq) {
		return raw
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return raw
	}
	_, hasStatus := doc["environment_id_status"]
	_, hasPending := doc["environment_id_pending"]
	if !hasStatus && !hasPending {
		return raw
	}
	doc["environment_id_status"] = json.RawMessage(`"confirming"`)
	doc["environment_id_pending"] = json.RawMessage(`true`)
	out, err := json.Marshal(doc)
	if err != nil {
		return raw
	}
	return out
}

func loadEventFilter(ctx context.Context, q *sqlc.Queries, tenantID, userID, scope string) (eventFilter, error) {
	f := eventFilter{tenantID: tenantID, userID: userID}
	user, err := q.GetUser(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	if user.Status != "active" {
		return f, nil
	}
	t, err := q.GetTenant(ctx, tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	if user.IsSuperAdmin {
		f.active, f.superAdmin = true, true
		f.all = scope == "tenant"
		return f, nil
	}
	if t.Status != domain.TenantActive {
		return f, nil
	}
	m, err := q.GetMembership(ctx, sqlc.GetMembershipParams{TenantID: tenantID, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	if m.Status != "active" {
		return f, nil
	}
	f.active = true
	f.all = scope == "tenant" && m.Role == authz.TenantAdmin
	rows, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: tenantID, UserID: userID})
	if err != nil {
		return f, err
	}
	f.member, f.projects = make(map[string]bool, len(rows)), map[string]bool{}
	for _, r := range rows {
		f.member[r.ProjectID] = true
		if scope == "tenant" && r.Role == authz.ProjectAdmin {
			f.projects[r.ProjectID] = true
		}
	}
	return f, nil
}

// PruneEvents 删除超过保留期的事件（系统维护）。
func PruneEvents(ctx context.Context, s Store, now time.Time) (int64, error) {
	var n int64
	err := s.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		var err error
		n, err = q.PruneInstanceEvents(ctx, ts(now.Add(-EventRetention)))
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("prune instance events: %w", err)
	}
	return n, nil
}
