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

// 须与数据库触发器 pg_notify 频道名一致。
const EventChannel = "og_events"

const EventRetention = 24 * time.Hour

const maxBacklog = 1000

const eventAuthorizationTimeout = 5 * time.Second

const (
	EventResync = "resync"
	// 仅内部权限失效通知（DB 触发器发送），严禁推给客户端。
	EventAccessChanged     = "access.changed"
	EventEnvironmentResync = "environment.resync"
	// 实例转移后定向通知原所有者，仅内部消费并转为 resync，不直接暴露给客户端。
	EventDirectoryResync = "directory.resync"
)

type Event struct {
	Seq  int64
	Type string
	Data json.RawMessage
}

// 须与 DB 触发器 og_emit_event 的 pg_notify JSON 结构一致。
type wireEvent struct {
	Seq        int64           `json:"seq"`
	TenantID   string          `json:"tenant_id"`
	ProjectID  string          `json:"project_id"`
	InstanceID string          `json:"instance_id"`
	OwnerID    string          `json:"owner_id"`
	UserID     string          `json:"user_id"`
	Type       string          `json:"type"`
	Data       json.RawMessage `json:"data"`
}

type EventService struct {
	store  Store
	bus    pubsub.Bus
	logger *slog.Logger
}

func NewEventService(s Store, bus pubsub.Bus, logger *slog.Logger) *EventService {
	return &EventService{store: s, bus: bus, logger: logger}
}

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

// 同一流的 Next 调用必须串行，以保持游标与权限快照一致。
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
	// REPEATABLE READ 单快照读取权限、水位、回放与 maxSeq，防止两次查询间新事件被误计入 st.last 丢弃。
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
				// 游标过期或超前于库序列（如恢复旧备份）时重置为 maxSeq，防后续新事件被误判重复丢弃。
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
			// 重置为本租户 maxSeq 而非跨租户 resyncSeq，避免晚于切换提交的本租户小 seq 事件被误丢弃。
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

// 直通实时事件仅在失效通知或心跳时复核权限与闸门；
// 消费 backlog/pendingLive 时逐条 checkStore=true 复核，防滞后队列吐出失权或跨闸门旧事件。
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

// 非阻塞排空已到达通知，确保排在旧事件后的失效/闸门通知先被消费并剪裁队列；队列超 maxBacklog 收口为 resync。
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
				st.pruneBeforeResyncWatermark()
				if !done && w.Seq > 0 && st.resyncSeq == prevResyncSeq && st.emittedResyncSeq >= w.Seq {
					return Event{}, false, false
				}
				st.emittedResyncSeq = st.resyncSeq
			} else {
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

// 优先按 instance_id 精确剪裁失权/转出实例（旧通知回退 project_id），保留其余实例完整序列以防旧告警复活。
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

// 仅按实际移除的本租户事件推进 st.last，绝不推进到跨租户 resyncSeq（防吞掉晚提交的小 seq 事务）。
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

// 失权/失败清空队列结束流；仅返回 resync 时调用方不得再清空队列（已按水位/可见范围精确剪裁）。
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
