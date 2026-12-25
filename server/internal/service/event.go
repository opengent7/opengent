package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pubsub"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const EventChannel = "og_events"

const EventRetention = 24 * time.Hour

const maxBacklog = 1000

const (
	eventAuthorizationTimeout  = 5 * time.Second
	eventAuthorizationInterval = 15 * time.Second
)

const (
	EventResync            = "resync"
	EventAccessChanged     = "access.changed"
	EventEnvironmentResync = "environment.resync"
	EventDirectoryResync   = "directory.resync"
)

type Event struct {
	Seq  int64
	Type string
	Data json.RawMessage
}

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
	hub    *eventHub
	logger *slog.Logger
}

func NewEventService(s Store, bus pubsub.Bus, logger *slog.Logger) *EventService {
	return &EventService{store: s, bus: bus, hub: newEventHub(bus, logger), logger: logger}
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

type EventStream struct {
	backlog                []wireEvent
	pendingLive            []wireEvent
	pendingResync          bool
	pendingResyncSeq       int64
	pendingResyncSeqUpdate bool
	routed                 <-chan routedEvent
	flushRouted            func(context.Context)
	live                   <-chan []byte
	unsubscribe            func()
	filter                 eventFilter
	rollout                string
	resyncSeq              int64
	emittedResyncSeq       int64
	last                   int64
	logger                 *slog.Logger
	store                  Store
	scope                  string
	identity               auth.Identity
	hasIdentity            bool
	lastAuthCheck          time.Time
}

func (s *EventService) Open(ctx context.Context, scope, lastEventID string) (*EventStream, error) {
	sc, p, err := tenantAuth(ctx, authz.TenantRead)
	if err != nil {
		return nil, err
	}
	identity, ok := auth.FromContext(ctx)
	if !ok || identity.UserID != p.UserID {
		return nil, errs.New(errs.CodeUnauthenticated, "event stream identity is unavailable")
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
	sub, err := s.hub.subscribe(ctx, sc.TenantID)
	if err != nil {
		return nil, fmt.Errorf("subscribe events: %w", err)
	}
	st := &EventStream{
		routed: sub.ch, flushRouted: sub.flush, unsubscribe: sub.close,
		filter: eventFilter{tenantID: sc.TenantID, userID: p.UserID}, last: last,
		logger: s.logger, store: s.store, scope: scope,
	}
	st.identity, st.hasIdentity = identity, true
	st.lastAuthCheck = time.Now()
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
		sub.close()
		return nil, fmt.Errorf("open event stream in %s: %w", sc.TenantID, err)
	}
	return st, nil
}

func (st *EventStream) closeSubscription() {
	if st.unsubscribe != nil {
		st.unsubscribe()
		st.unsubscribe = nil
	}
	st.flushRouted = nil
}

func (st *EventStream) Next(ctx context.Context, heartbeat <-chan time.Time, beat func() error) (Event, bool) {
	if ctx.Err() != nil {
		return Event{}, false
	}
	if e, ok, done := st.recheckIfDue(ctx); done {
		if !ok && ctx.Err() == nil {
			st.closeSubscription()
		}
		return e, ok
	}
	if st.pendingResync {
		if e, ok, interrupted := st.drainLive(ctx, nil, nil, false, true); interrupted {
			if !ok && ctx.Err() == nil {
				st.closeSubscription()
			}
			return e, ok
		}
	}
	if len(st.backlog) > 0 {
		if st.backlog[0].Seq > 0 {
			if e, ok, interrupted := st.drainLive(ctx, nil, nil, false, true); interrupted {
				if !ok && ctx.Err() == nil {
					st.closeSubscription()
				}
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
		if e, ok, interrupted := st.drainLive(ctx, nil, nil, false, true); interrupted {
			if !ok && ctx.Err() == nil {
				st.closeSubscription()
			}
			return e, ok
		}
		if len(st.pendingLive) > 0 {
			return st.popPendingLive(), true
		}
	}
	for {
		if e, ok, done := st.recheckIfDue(ctx); done {
			if !ok && ctx.Err() == nil {
				st.closeSubscription()
			}
			return e, ok
		}
		select {
		case <-ctx.Done():
			return Event{}, false
		case <-heartbeat:
			if e, ok, done := st.recheck(ctx); done {
				if !ok && ctx.Err() == nil {
					st.closeSubscription()
				}
				return e, ok
			}
			if beat() != nil {
				st.closeSubscription()
				return Event{}, false
			}
		case ev, ok := <-st.routed:
			if !ok {
				st.closeSubscription()
				return Event{}, false
			}
			if e, ok, interrupted := st.drainLive(ctx, &ev, nil, true, false); interrupted {
				if !ok && ctx.Err() == nil {
					st.closeSubscription()
				}
				return e, ok
			}
			if len(st.pendingLive) > 0 {
				return st.popPendingLive(), true
			}
		case raw, ok := <-st.live:
			if !ok {
				return Event{}, false
			}
			if e, ok, interrupted := st.drainLive(ctx, nil, raw, true, false); interrupted {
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

func (st *EventStream) markPendingResync(updateEmittedSeq bool) {
	st.pendingResync = true
	if updateEmittedSeq && st.store != nil {
		st.pendingResyncSeqUpdate = true
		st.pendingResyncSeq = st.resyncSeq
	}
}

func (st *EventStream) clearPendingResync() {
	st.pendingResync = false
	st.pendingResyncSeq = 0
	st.pendingResyncSeqUpdate = false
}

func (st *EventStream) emitResync() Event {
	if st.pendingResyncSeqUpdate {
		st.emittedResyncSeq = st.pendingResyncSeq
	}
	st.clearPendingResync()
	return Event{Type: EventResync, Data: json.RawMessage(`{}`)}
}

func (st *EventStream) drainLive(ctx context.Context, firstRouted *routedEvent, firstRaw []byte, hasFirst, checkStore bool) (Event, bool, bool) {
	ingestWire := func(w wireEvent) (Event, bool, bool) {
		switch w.Type {
		case EventEnvironmentResync:
			prevResyncSeq := st.resyncSeq
			e, ok, done := st.recheckInternal(ctx, false)
			if done && !ok {
				if ctx.Err() != nil {
					st.markPendingResync(false)
				}
				return e, false, true
			}
			if st.store != nil {
				st.pruneBeforeResyncWatermark()
				if !done && w.Seq > 0 && st.resyncSeq == prevResyncSeq && st.emittedResyncSeq >= w.Seq {
					return Event{}, false, false
				}
			} else {
				st.backlog, st.pendingLive = nil, nil
			}
			st.markPendingResync(true)
			return Event{}, false, false
		case EventAccessChanged:
			if (w.TenantID == "" || w.TenantID == st.filter.tenantID) &&
				(w.UserID == "" || w.UserID == st.filter.userID) {
				if e, ok, done := st.recheckInternal(ctx, false); done {
					if !ok {
						if ctx.Err() != nil {
							st.markPendingResync(false)
						}
						return e, false, true
					}
					st.markPendingResync(false)
				}
			}
			return Event{}, false, false
		case EventDirectoryResync:
			if w.TenantID == st.filter.tenantID && w.UserID == st.filter.userID {
				if e, ok, done := st.recheckInternal(ctx, false); done {
					if !ok {
						if ctx.Err() != nil {
							st.markPendingResync(false)
						}
						return e, false, true
					}
					if !st.filter.visible(w.TenantID, w.ProjectID, w.OwnerID) {
						st.pruneForVisibility(w.InstanceID, w.ProjectID)
					}
					st.markPendingResync(false)
				} else if !st.filter.visible(w.TenantID, w.ProjectID, w.OwnerID) {
					st.pruneForVisibility(w.InstanceID, w.ProjectID)
					st.markPendingResync(false)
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
			st.markPendingResync(false)
			return Event{}, false, false
		}
		st.pendingLive = append(st.pendingLive, w)
		return Event{}, false, false
	}
	handleMalformed := func(err error) (Event, bool, bool) {
		if st.logger != nil {
			st.logger.WarnContext(ctx, "malformed event notification", "error", err)
		}
		if e, ok, done := st.recheckInternal(ctx, false); done && !ok {
			if ctx.Err() != nil {
				st.markPendingResync(false)
			}
			return e, false, true
		}
		st.backlog, st.pendingLive = nil, nil
		st.markPendingResync(true)
		return Event{}, false, false
	}
	ingestRouted := func(ev routedEvent) (Event, bool, bool) {
		if ev.parseErr != nil {
			return handleMalformed(ev.parseErr)
		}
		return ingestWire(ev.wire)
	}
	ingestRaw := func(raw []byte) (Event, bool, bool) {
		var w wireEvent
		if err := json.Unmarshal(raw, &w); err != nil {
			return handleMalformed(err)
		}
		return ingestWire(w)
	}
	drainRouted := func() (Event, bool, bool) {
		for st.routed != nil {
			select {
			case ev, ok := <-st.routed:
				if !ok {
					st.backlog, st.pendingLive = nil, nil
					st.clearPendingResync()
					return Event{}, false, true
				}
				if e, ok, stop := ingestRouted(ev); stop {
					return e, ok, true
				}
			default:
				return Event{}, false, false
			}
		}
		return Event{}, false, false
	}

	if hasFirst {
		if firstRouted != nil {
			if e, ok, stop := ingestRouted(*firstRouted); stop {
				return e, ok, true
			}
		} else if e, ok, stop := ingestRaw(firstRaw); stop {
			return e, ok, true
		}
	}
	if st.routed != nil {
		if e, ok, stop := drainRouted(); stop {
			return e, ok, true
		}
		if st.flushRouted != nil && (len(st.backlog) > 0 || len(st.pendingLive) > 0 || st.pendingResync) {
			st.flushRouted(ctx)
			if ctx.Err() != nil {
				return Event{}, false, true
			}
			if e, ok, stop := drainRouted(); stop {
				return e, ok, true
			}
		}
	}
	for st.live != nil {
		select {
		case raw, ok := <-st.live:
			if !ok {
				st.backlog, st.pendingLive = nil, nil
				st.clearPendingResync()
				return Event{}, false, true
			}
			if e, ok, stop := ingestRaw(raw); stop {
				return e, ok, true
			}
		default:
			goto drained
		}
	}
drained:
	if checkStore && st.store != nil {
		if e, ok, done := st.recheck(ctx); done {
			return e, ok, true
		}
	}
	if st.pendingResync {
		return st.emitResync(), true, true
	}
	return Event{}, false, false
}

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

func (st *EventStream) recheck(ctx context.Context) (e Event, ok, done bool) {
	return st.recheckInternal(ctx, true)
}

func (st *EventStream) recheckInternal(ctx context.Context, emitNow bool) (e Event, ok, done bool) {
	if st.store == nil {
		return Event{}, false, false
	}
	filterChanged, rolloutChanged, err := st.refreshAuthorization(ctx)
	switch {
	case err != nil:
		st.backlog, st.pendingLive = nil, nil
		if ctx.Err() == nil {
			st.clearPendingResync()
		}
		if st.logger != nil {
			st.logger.WarnContext(ctx, "event stream authorization refresh failed", "error", err)
		}
		return Event{}, false, true
	case !st.filter.active:
		st.backlog, st.pendingLive = nil, nil
		st.clearPendingResync()
		return Event{}, false, true
	case rolloutChanged:
		st.pruneBeforeResyncWatermark()
		st.markPendingResync(true)
		if emitNow {
			return st.emitResync(), true, true
		}
		return Event{}, true, true
	case filterChanged:
		st.pruneForVisibility("", "")
		st.markPendingResync(false)
		if emitNow {
			return st.emitResync(), true, true
		}
		return Event{}, true, true
	}
	return Event{}, false, false
}

func (st *EventStream) recheckIfDue(ctx context.Context) (Event, bool, bool) {
	if st.store == nil || time.Since(st.lastAuthCheck) < eventAuthorizationInterval {
		return Event{}, false, false
	}
	return st.recheck(ctx)
}

func (st *EventStream) refreshAuthorization(ctx context.Context) (filterChanged, rolloutChanged bool, err error) {
	if !st.hasIdentity || st.identity.UserID != st.filter.userID {
		return false, false, errors.New("event stream authorization cannot be revalidated")
	}
	checkCtx, cancel := context.WithTimeout(ctx, eventAuthorizationTimeout)
	defer cancel()
	var next eventFilter
	var rolloutState sqlc.GetEnvironmentIDRolloutStateRow
	err = st.store.WithScope(checkCtx, store.Scope{TenantID: st.filter.tenantID, UserID: st.filter.userID, ReadOnly: true}, func(q *sqlc.Queries) error {
		if qErr := validateStreamIdentity(checkCtx, q, st.identity); qErr != nil {
			return qErr
		}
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
	st.lastAuthCheck = time.Now()
	filterChanged = !st.filter.equal(next)
	rolloutChanged = st.rollout != rolloutState.EnvironmentIDRollout || st.resyncSeq != rolloutState.EnvironmentIDResyncSeq
	st.filter, st.rollout, st.resyncSeq = next, rolloutState.EnvironmentIDRollout, rolloutState.EnvironmentIDResyncSeq
	return filterChanged, rolloutChanged, nil
}

func validateStreamIdentity(ctx context.Context, q *sqlc.Queries, identity auth.Identity) error {
	now := ts(time.Now())
	if identity.TokenID == "" {
		if identity.SessionID == "" {
			return errors.New("stream session identity is missing")
		}
		user, err := q.GetActiveSessionUser(ctx, sqlc.GetActiveSessionUserParams{
			FamilyID: identity.SessionID, UserID: identity.UserID, Now: now,
		})
		if err != nil {
			return err
		}
		if user.Status != "active" {
			return errors.New("stream user is inactive")
		}
		return nil
	}
	user, err := q.GetUser(ctx, identity.UserID)
	if err != nil {
		return err
	}
	if user.Status != "active" {
		return errors.New("stream user is inactive")
	}
	tokens, err := q.ListUserApiTokens(ctx, sqlc.ListUserApiTokensParams{UserID: identity.UserID, Now: now})
	if err != nil {
		return err
	}
	for _, token := range tokens {
		if token.ID == identity.TokenID {
			if !slices.Equal(token.Scopes, identity.Scopes) {
				return errors.New("stream API token scopes changed")
			}
			return nil
		}
	}
	return errors.New("stream API token is no longer active")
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
	n, err := pruneBatched(ctx, s, store.Scope{Platform: true}, func(q *sqlc.Queries) (int64, error) {
		return q.PruneInstanceEvents(ctx, ts(now.Add(-EventRetention)))
	})
	if err != nil {
		return n, fmt.Errorf("prune instance events: %w", err)
	}
	return n, nil
}
