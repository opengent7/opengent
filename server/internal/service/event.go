package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/opengent7/opengent/server/internal/authz"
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

// 事件类型。
const (
	EventResync = "resync"
)

// Event 是推送给客户端的一个事件。Seq 为 0 的事件（resync）没有续传位置。
type Event struct {
	Seq  int64
	Type string
	Data json.RawMessage
}

// wireEvent 是 pg_notify 的负载格式（见迁移 00021 的 og_emit_event）。
type wireEvent struct {
	Seq        int64           `json:"seq"`
	TenantID   string          `json:"tenant_id"`
	ProjectID  string          `json:"project_id"`
	InstanceID string          `json:"instance_id"`
	OwnerID    string          `json:"owner_id"`
	Type       string          `json:"type"`
	Data       json.RawMessage `json:"data"`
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

// eventFilter 判断事件对调用者是否可见，与实例列表的可见范围一致。
type eventFilter struct {
	tenantID string
	userID   string
	all      bool
	projects map[string]bool
}

func (f eventFilter) visible(tenantID, projectID, ownerID string) bool {
	return tenantID == f.tenantID && (f.all || ownerID == f.userID || f.projects[projectID])
}

// EventStream 是一个打开的事件流：先补发续传位置之后的事件，再推送实时事件。
type EventStream struct {
	backlog []Event
	live    <-chan []byte
	filter  eventFilter
	last    int64
	logger  *slog.Logger
}

// Open 打开当前租户的事件流。scope 为 mine 时只有自己的实例；为 tenant 时与 GET /instances?scope=tenant 一致。
// lastEventID 为续传位置（空表示只接收实时事件）。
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
	f := eventFilter{tenantID: sc.TenantID, userID: p.UserID}
	switch scope {
	case "", "mine":
	case "tenant":
		f.all = authz.CanTenant(p, authz.InstanceListAll) == nil
	default:
		return nil, invalidArgument("scope", errors.New("scope must be mine or tenant"))
	}
	// 先订阅再读取积压，保证两者之间产生的事件不会丢失（重复的按 seq 去掉）。
	live, err := s.bus.Subscribe(ctx, EventChannel)
	if err != nil {
		return nil, fmt.Errorf("subscribe events: %w", err)
	}
	st := &EventStream{live: live, filter: f, last: last, logger: s.logger}
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, func(q *sqlc.Queries) error {
		if scope == "tenant" && !f.all {
			ids, err := q.ListProjectsAdministeredBy(ctx, sqlc.ListProjectsAdministeredByParams{TenantID: sc.TenantID, UserID: p.UserID})
			if err != nil {
				return err
			}
			st.filter.projects = make(map[string]bool, len(ids))
			for _, id := range ids {
				st.filter.projects[id] = true
			}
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

// Next 返回下一个可见事件。ok 为 false 表示事件流已结束（ctx 结束或广播中断），客户端应重新连接续传。
// 心跳由调用方在等待期间发送。
func (st *EventStream) Next(ctx context.Context, heartbeat <-chan time.Time, beat func() error) (Event, bool) {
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
			if w.Seq <= st.last || !st.filter.visible(w.TenantID, w.ProjectID, w.OwnerID) {
				continue
			}
			st.last = w.Seq
			return Event{Seq: w.Seq, Type: w.Type, Data: w.Data}, true
		}
	}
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
