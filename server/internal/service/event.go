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

var (
	errStreamUserInactive     = errors.New("stream user is inactive")
	errStreamAPITokenInactive = errors.New("stream API token is no longer active")
	errStreamAPITokenScopes   = errors.New("stream API token scopes changed")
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
	now    func() time.Time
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
	identityExpiresAt      time.Time
	backlogVerified        bool
	lastAuthCheck          time.Time
	now                    func() time.Time
}

func (st *EventStream) currentTime() time.Time {
	if st.now != nil {
		return st.now()
	}
	return time.Now()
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
	if identity.TokenID == "" && identity.SessionID == "" {
		return nil, errs.New(errs.CodeUnauthenticated, "stream session identity is missing")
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
		logger: s.logger, store: s.store, scope: scope, now: s.now,
	}
	st.identity, st.hasIdentity = identity, true
	openNow := st.currentTime()
	st.lastAuthCheck = openNow
	err = s.store.WithScope(ctx, store.Scope{TenantID: sc.TenantID, UserID: p.UserID, ReadOnly: true, RepeatableRead: true}, func(q *sqlc.Queries) error {
		var user sqlc.User
		var expiresAt time.Time
		for _, step := range streamIdentityBatchStepsWithExpiry(ctx, identity, openNow, st.currentTime, &user, &expiresAt, true) {
			if stepErr := step(q); stepErr != nil {
				if isStreamIdentityRejected(stepErr) {
					return errs.New(errs.CodeUnauthenticated, "event stream session is no longer active")
				}
				return stepErr
			}
		}
		st.identityExpiresAt = expiresAt
		st.filter, err = loadEventFilterForUser(ctx, q, sc.TenantID, p.UserID, user, scope)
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
	doneNow := st.currentTime()
	if !st.identityExpiresAt.IsZero() && !st.identityExpiresAt.After(doneNow) {
		sub.close()
		return nil, fmt.Errorf("open event stream in %s: %w", sc.TenantID, errs.New(errs.CodeUnauthenticated, "event stream session is no longer active"))
	}
	st.lastAuthCheck = doneNow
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
		if e, ok, interrupted := st.drainLive(ctx, nil, nil, false, st.routed == nil); interrupted {
			if !ok && ctx.Err() == nil {
				st.closeSubscription()
			}
			return e, ok
		}
	}
	if len(st.backlog) > 0 {
		if st.backlog[0].Seq > 0 {
			checkStore := st.routed == nil || !st.backlogVerified
			if e, ok, interrupted := st.drainLive(ctx, nil, nil, false, checkStore); interrupted {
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
		if e, ok, interrupted := st.drainLive(ctx, nil, nil, false, st.routed == nil); interrupted {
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
	recheckedInDrain := false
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
			recheckedInDrain = true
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
					recheckedInDrain = true
					st.markPendingResync(false)
				} else {
					recheckedInDrain = true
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
					recheckedInDrain = true
					if !st.filter.visible(w.TenantID, w.ProjectID, w.OwnerID) {
						st.pruneForVisibility(w.InstanceID, w.ProjectID)
					}
					st.markPendingResync(false)
				} else {
					recheckedInDrain = true
					if !st.filter.visible(w.TenantID, w.ProjectID, w.OwnerID) {
						st.pruneForVisibility(w.InstanceID, w.ProjectID)
						st.markPendingResync(false)
					}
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
		recheckedInDrain = true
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
	if st.store != nil && ((checkStore && !recheckedInDrain) || st.identityExpired() || st.currentTime().Sub(st.lastAuthCheck) >= eventAuthorizationInterval) {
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

func (st *EventStream) identityExpired() bool {
	return !st.identityExpiresAt.IsZero() && !st.identityExpiresAt.After(st.currentTime())
}

func (st *EventStream) recheckIfDue(ctx context.Context) (Event, bool, bool) {
	if st.store == nil {
		return Event{}, false, false
	}
	if !st.identityExpired() && st.currentTime().Sub(st.lastAuthCheck) < eventAuthorizationInterval {
		return Event{}, false, false
	}
	return st.recheck(ctx)
}

func (st *EventStream) refreshAuthorization(ctx context.Context) (filterChanged, rolloutChanged bool, err error) {
	if !st.hasIdentity || st.identity.UserID != st.filter.userID {
		return false, false, errors.New("event stream authorization cannot be revalidated")
	}
	if st.identity.TokenID == "" && st.identity.SessionID == "" {
		return false, false, errors.New("stream session identity is missing")
	}
	checkCtx, cancel := context.WithTimeout(ctx, eventAuthorizationTimeout)
	defer cancel()
	queryNow := st.currentTime()
	var (
		user         sqlc.User
		expiresAt    time.Time
		tenantRow    sqlc.Tenant
		tenantFound  bool
		memberRow    sqlc.Membership
		memberFound  bool
		projectRoles []sqlc.ListProjectRolesOfUserRow
		rolloutState sqlc.GetEnvironmentIDRolloutStateRow
	)
	steps := make([]func(q *sqlc.Queries) error, 0, 6)
	steps = append(steps, streamIdentityBatchStepsWithExpiry(checkCtx, st.identity, queryNow, st.currentTime, &user, &expiresAt, true)...)
	steps = append(steps,
		func(q *sqlc.Queries) error {
			t, qErr := q.GetTenant(checkCtx, st.filter.tenantID)
			if errors.Is(qErr, pgx.ErrNoRows) {
				return nil
			}
			if qErr != nil {
				return qErr
			}
			tenantRow, tenantFound = t, true
			return nil
		},
		func(q *sqlc.Queries) error {
			m, qErr := q.GetMembership(checkCtx, sqlc.GetMembershipParams{TenantID: st.filter.tenantID, UserID: st.filter.userID})
			if errors.Is(qErr, pgx.ErrNoRows) {
				return nil
			}
			if qErr != nil {
				return qErr
			}
			memberRow, memberFound = m, true
			return nil
		},
		func(q *sqlc.Queries) error {
			rows, qErr := q.ListProjectRolesOfUser(checkCtx, sqlc.ListProjectRolesOfUserParams{TenantID: st.filter.tenantID, UserID: st.filter.userID})
			if qErr != nil {
				return qErr
			}
			projectRoles = rows
			return nil
		},
		func(q *sqlc.Queries) error {
			rs, qErr := q.GetEnvironmentIDRolloutState(checkCtx)
			if qErr != nil {
				return qErr
			}
			rolloutState = rs
			return nil
		},
	)
	err = withScopeReadBatch(checkCtx, st.store, store.Scope{TenantID: st.filter.tenantID, UserID: st.filter.userID, ReadOnly: true}, steps...)
	if err != nil {
		return false, false, err
	}
	doneNow := st.currentTime()
	if !expiresAt.IsZero() && !expiresAt.After(doneNow) {
		if st.identity.TokenID != "" {
			return false, false, errStreamAPITokenInactive
		}
		return false, false, pgx.ErrNoRows
	}
	next := buildEventFilter(st.filter.tenantID, st.filter.userID, st.scope, user, tenantRow, tenantFound, memberRow, memberFound, projectRoles)
	st.identityExpiresAt = expiresAt
	st.backlogVerified = true
	st.lastAuthCheck = doneNow
	filterChanged = !st.filter.equal(next)
	rolloutChanged = st.rollout != rolloutState.EnvironmentIDRollout || st.resyncSeq != rolloutState.EnvironmentIDResyncSeq
	st.filter, st.rollout, st.resyncSeq = next, rolloutState.EnvironmentIDRollout, rolloutState.EnvironmentIDResyncSeq
	return filterChanged, rolloutChanged, nil
}

func userFromActiveSessionExpiryRow(row sqlc.GetActiveSessionUserWithExpiryRow) sqlc.User {
	return sqlc.User{
		ID:                   row.ID,
		Email:                row.Email,
		Name:                 row.Name,
		PasswordHash:         row.PasswordHash,
		Status:               row.Status,
		IsSuperAdmin:         row.IsSuperAdmin,
		MustChangePassword:   row.MustChangePassword,
		Locale:               row.Locale,
		Timezone:             row.Timezone,
		Preferences:          row.Preferences,
		LastTenantID:         row.LastTenantID,
		LastLoginAt:          row.LastLoginAt,
		CreatedAt:            row.CreatedAt,
		UpdatedAt:            row.UpdatedAt,
		FailedLoginCount:     row.FailedLoginCount,
		LockedUntil:          row.LockedUntil,
		PasswordChangedAt:    row.PasswordChangedAt,
		PreferencesUpdatedAt: row.PreferencesUpdatedAt,
		Kind:                 row.Kind,
	}
}

func isStreamIdentityRejected(err error) bool {
	return errors.Is(err, pgx.ErrNoRows) ||
		errors.Is(err, errStreamUserInactive) ||
		errors.Is(err, errStreamAPITokenInactive) ||
		errors.Is(err, errStreamAPITokenScopes)
}

func streamIdentityBatchSteps(
	ctx context.Context,
	identity auth.Identity,
	queryNow time.Time,
	nowFn func() time.Time,
	outUser *sqlc.User,
	withSessionExpiry bool,
) []func(q *sqlc.Queries) error {
	return streamIdentityBatchStepsWithExpiry(ctx, identity, queryNow, nowFn, outUser, nil, withSessionExpiry)
}

func streamIdentityBatchStepsWithExpiry(
	ctx context.Context,
	identity auth.Identity,
	queryNow time.Time,
	nowFn func() time.Time,
	outUser *sqlc.User,
	outExpiresAt *time.Time,
	withSessionExpiry bool,
) []func(q *sqlc.Queries) error {
	nowTS := ts(queryNow)
	if identity.TokenID == "" {
		if withSessionExpiry {
			return []func(q *sqlc.Queries) error{
				func(q *sqlc.Queries) error {
					row, err := q.GetActiveSessionUserWithExpiry(ctx, sqlc.GetActiveSessionUserWithExpiryParams{
						FamilyID: identity.SessionID, UserID: identity.UserID, Now: nowTS,
					})
					if err != nil {
						return err
					}
					if !row.SessionExpiresAt.Valid || !row.SessionExpiresAt.Time.After(nowFn()) {
						return pgx.ErrNoRows
					}
					if row.Status != "active" {
						return errStreamUserInactive
					}
					*outUser = userFromActiveSessionExpiryRow(row)
					if outExpiresAt != nil {
						*outExpiresAt = row.SessionExpiresAt.Time
					}
					return nil
				},
			}
		}
		return []func(q *sqlc.Queries) error{
			func(q *sqlc.Queries) error {
				user, err := q.GetActiveSessionUser(ctx, sqlc.GetActiveSessionUserParams{
					FamilyID: identity.SessionID, UserID: identity.UserID, Now: nowTS,
				})
				if err != nil {
					return err
				}
				if user.Status != "active" {
					return errStreamUserInactive
				}
				*outUser = user
				return nil
			},
		}
	}
	return []func(q *sqlc.Queries) error{
		func(q *sqlc.Queries) error {
			user, err := q.GetUser(ctx, identity.UserID)
			if err != nil {
				return err
			}
			if user.Status != "active" {
				return errStreamUserInactive
			}
			*outUser = user
			return nil
		},
		func(q *sqlc.Queries) error {
			token, err := q.GetActiveApiTokenByID(ctx, sqlc.GetActiveApiTokenByIDParams{
				ID: identity.TokenID, UserID: identity.UserID, Now: nowTS,
			})
			if errors.Is(err, pgx.ErrNoRows) {
				return errStreamAPITokenInactive
			}
			if err != nil {
				return err
			}
			if token.ID != identity.TokenID || (token.ExpiresAt.Valid && !token.ExpiresAt.Time.After(nowFn())) {
				return errStreamAPITokenInactive
			}
			if !slices.Equal(token.Scopes, identity.Scopes) {
				return errStreamAPITokenScopes
			}
			if outExpiresAt != nil {
				if token.ExpiresAt.Valid {
					*outExpiresAt = token.ExpiresAt.Time
				} else {
					*outExpiresAt = time.Time{}
				}
			}
			return nil
		},
	}
}

func validateStreamIdentity(ctx context.Context, q *sqlc.Queries, identity auth.Identity) (sqlc.User, error) {
	if identity.TokenID == "" && identity.SessionID == "" {
		return sqlc.User{}, errors.New("stream session identity is missing")
	}
	var user sqlc.User
	for _, step := range streamIdentityBatchSteps(ctx, identity, time.Now(), time.Now, &user, false) {
		if err := step(q); err != nil {
			return sqlc.User{}, err
		}
	}
	return user, nil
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

func loadEventFilterForUser(ctx context.Context, q *sqlc.Queries, tenantID, userID string, user sqlc.User, scope string) (eventFilter, error) {
	f := eventFilter{tenantID: tenantID, userID: userID}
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
		return buildEventFilter(tenantID, userID, scope, user, t, true, sqlc.Membership{}, false, nil), nil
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
	rows, err := q.ListProjectRolesOfUser(ctx, sqlc.ListProjectRolesOfUserParams{TenantID: tenantID, UserID: userID})
	if err != nil {
		return f, err
	}
	return buildEventFilter(tenantID, userID, scope, user, t, true, m, true, rows), nil
}

func buildEventFilter(
	tenantID, userID, scope string,
	user sqlc.User,
	tenantRow sqlc.Tenant, tenantFound bool,
	memberRow sqlc.Membership, memberFound bool,
	projectRoles []sqlc.ListProjectRolesOfUserRow,
) eventFilter {
	f := eventFilter{tenantID: tenantID, userID: userID}
	if user.Status != "active" || !tenantFound {
		return f
	}
	if user.IsSuperAdmin {
		f.active, f.superAdmin = true, true
		f.all = scope == "tenant"
		return f
	}
	if tenantRow.Status != domain.TenantActive || !memberFound || memberRow.Status != "active" {
		return f
	}
	f.active = true
	f.all = scope == "tenant" && memberRow.Role == authz.TenantAdmin
	f.member, f.projects = make(map[string]bool, len(projectRoles)), map[string]bool{}
	for _, r := range projectRoles {
		f.member[r.ProjectID] = true
		if scope == "tenant" && r.Role == authz.ProjectAdmin {
			f.projects[r.ProjectID] = true
		}
	}
	return f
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
