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
	// UserID 只用于 access.changed：权限变化涉及的用户（空表示租户内全部用户）。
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

// EventStream 是一个打开的事件流：先补发续传位置之后的事件，再推送实时事件。
// 同一个事件流的 Next 调用必须串行执行，以保持续传位置与权限快照一致。
type EventStream struct {
	backlog []Event
	live    <-chan []byte
	filter  eventFilter
	last    int64
	logger  *slog.Logger
	store   Store
	scope   string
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
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		st.filter, err = loadEventFilter(ctx, q, sc.TenantID, p.UserID, scope)
		if err != nil {
			return err
		}
		if !st.filter.active {
			return errs.NotFound("tenant")
		}
		if last == 0 {
			return nil
		}
		ok, err := q.InstanceEventExists(ctx, sqlc.InstanceEventExistsParams{TenantID: sc.TenantID, Seq: last})
		if err != nil {
			return err
		}
		if !ok {
			st.backlog = append(st.backlog, Event{Type: EventResync, Data: json.RawMessage(`{}`)})
			return nil
		}
		rows, err := q.ListInstanceEventsAfter(ctx, sqlc.ListInstanceEventsAfterParams{TenantID: sc.TenantID, Seq: last, Limit: maxBacklog + 1})
		if err != nil {
			return err
		}
		if len(rows) > maxBacklog {
			st.backlog = append(st.backlog, Event{Type: EventResync, Data: json.RawMessage(`{}`)})
			return nil
		}
		for _, r := range rows {
			if st.filter.visible(r.TenantID, r.ProjectID, r.OwnerID) {
				st.backlog = append(st.backlog, Event{Seq: r.Seq, Type: r.Type, Data: r.Data})
			}
			st.last = r.Seq
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("open event stream in %s: %w", sc.TenantID, err)
	}
	return st, nil
}

// Next 返回下一个可见事件。ok 为 false 表示事件流已结束（ctx 结束、广播中断或访问权被撤销），客户端应重新连接续传；
// 可见范围变化时先推送 resync。收到涉及调用者的 access.changed 通知（与实例事件同一频道，顺序一致）或心跳时
// 重新校验访问权限，平时不为每个事件查询数据库。心跳由调用方在等待期间发送。
func (st *EventStream) Next(ctx context.Context, heartbeat <-chan time.Time, beat func() error) (Event, bool) {
	if ctx.Err() != nil {
		return Event{}, false
	}
	if len(st.backlog) > 0 {
		e := st.backlog[0]
		st.backlog = st.backlog[1:]
		return e, true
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
			var w wireEvent
			if err := json.Unmarshal(raw, &w); err != nil {
				st.logger.WarnContext(ctx, "malformed event notification", "error", err)
				continue
			}
			if w.Type == EventAccessChanged {
				if (w.TenantID == "" || w.TenantID == st.filter.tenantID) && (w.UserID == "" || w.UserID == st.filter.userID) {
					if e, ok, done := st.recheck(ctx); done {
						return e, ok
					}
				}
				continue
			}
			if w.Seq <= st.last || !st.filter.visible(w.TenantID, w.ProjectID, w.OwnerID) {
				continue
			}
			st.last = w.Seq
			return Event{Seq: w.Seq, Type: w.Type, Data: w.Data}, true
		}
	}
}

// recheck 重新校验访问权限。done 为 true 时调用方返回 (e, ok)：访问权被撤销或校验失败时结束（ok 为 false），
// 可见范围变化时推送 resync。
func (st *EventStream) recheck(ctx context.Context) (e Event, ok, done bool) {
	changed, err := st.refreshAuthorization(ctx)
	switch {
	case err != nil:
		st.logger.WarnContext(ctx, "event stream authorization refresh failed", "error", err)
		return Event{}, false, true
	case !st.filter.active:
		return Event{}, false, true
	case changed:
		return Event{Type: EventResync, Data: json.RawMessage(`{}`)}, true, true
	}
	return Event{}, false, false
}

// refreshAuthorization 重新读取租户成员关系与项目管理员角色。
// 事件流可能比打开它的请求存活更久，不能继续信任打开时的授权快照。
func (st *EventStream) refreshAuthorization(ctx context.Context) (bool, error) {
	checkCtx, cancel := context.WithTimeout(ctx, eventAuthorizationTimeout)
	defer cancel()
	var next eventFilter
	err := st.store.WithScope(checkCtx, store.Scope{TenantID: st.filter.tenantID, UserID: st.filter.userID}, func(q *sqlc.Queries) error {
		var err error
		next, err = loadEventFilter(checkCtx, q, st.filter.tenantID, st.filter.userID, st.scope)
		return err
	})
	if err != nil {
		return false, err
	}
	changed := !st.filter.equal(next)
	st.filter = next
	return changed, nil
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
