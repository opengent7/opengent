package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/notify"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

const (
	alertDedupWindow     = 5 * time.Minute
	alertDedupMaxKeys    = 4096
	alertEmitConcurrency = 16
	alertDeliveryRetain  = 30 * 24 * time.Hour
	alertTestRatePerMin  = 10
	alertTestRateWindow  = time.Minute
)

type AlertQueue interface {
	EnqueueAlertDelivery(ctx context.Context, tenantID, channelID, deliveryID, eventType, severity, title, summary, metadataJSON string, occurredAt time.Time) error
}

type AlertEmitter interface {
	EmitAlert(ctx context.Context, tenantID string, payload notify.AlertPayload)
}

type AlertService struct {
	store      Store
	audit      *audit.Recorder
	box        *secret.Box
	mailer     notify.Mailer
	queue      AlertQueue
	httpClient *http.Client
	logger     *slog.Logger

	emitSem chan struct{}

	dedupMu sync.Mutex
	dedup   map[string]time.Time

	testMu   sync.Mutex
	testHits map[string][]time.Time
}

func NewAlertService(s Store, rec *audit.Recorder, box *secret.Box, mailer notify.Mailer, queue AlertQueue, logger *slog.Logger) *AlertService {
	return &AlertService{
		store:    s,
		audit:    rec,
		box:      box,
		mailer:   mailer,
		queue:    queue,
		logger:   logger,
		emitSem:  make(chan struct{}, alertEmitConcurrency),
		dedup:    make(map[string]time.Time),
		testHits: make(map[string][]time.Time),
	}
}

func alertChannelPurpose(tenantID, channelID string) string {
	return fmt.Sprintf("alert_channel:%s:%s", tenantID, channelID)
}

func (s *AlertService) allowTest(tenantID string) error {
	now := time.Now()
	cutoff := now.Add(-alertTestRateWindow)
	s.testMu.Lock()
	defer s.testMu.Unlock()
	if s.testHits == nil {
		s.testHits = make(map[string][]time.Time)
	}
	prev := s.testHits[tenantID]
	kept := prev[:0]
	for _, t := range prev {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= alertTestRatePerMin {
		s.testHits[tenantID] = kept
		return errs.New(errs.CodeRateLimited, "too many alert channel tests; please wait a minute before retrying")
	}
	s.testHits[tenantID] = append(kept, now)
	return nil
}

type AlertChannelView struct {
	ID          string
	Name        string
	ChannelType string
	Enabled     bool
	Events      []string
	URLHost     string
	HasSecret   bool
	HeaderNames []string
	Recipients  []string
	CreatedBy   string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

type AlertChannelInput struct {
	Name        *string
	ChannelType string
	Enabled     *bool
	Events      *[]string
	Config      *domain.AlertChannelConfig
}

type AlertChannelTestResult struct {
	OK         bool
	StatusCode int
	ErrorClass string
	LatencyMS  int64
}

type AlertDeliveryView struct {
	ID           string
	ChannelID    string
	EventType    string
	Status       string
	StatusCode   int32
	ErrorClass   string
	AttemptCount int32
	CreatedAt    time.Time
	DeliveredAt  *time.Time
}

func alertChannelView(r sqlc.AlertChannel) AlertChannelView {
	var meta domain.AlertChannelMeta
	_ = json.Unmarshal(r.ConfigMeta, &meta)
	events := r.Events
	if events == nil {
		events = []string{}
	}
	headerNames := meta.HeaderNames
	if headerNames == nil {
		headerNames = []string{}
	}
	recipients := meta.Recipients
	if recipients == nil {
		recipients = []string{}
	}
	return AlertChannelView{
		ID:          r.ID,
		Name:        r.Name,
		ChannelType: r.ChannelType,
		Enabled:     r.Enabled,
		Events:      events,
		URLHost:     meta.URLHost,
		HasSecret:   meta.HasSecret,
		HeaderNames: headerNames,
		Recipients:  recipients,
		CreatedBy:   r.CreatedBy,
		CreatedAt:   r.CreatedAt.Time.UTC(),
		UpdatedAt:   r.UpdatedAt.Time.UTC(),
	}
}

func (s *AlertService) requireAdmin(ctx context.Context) (store.Scope, authz.Principal, error) {
	sc, p, err := scopeAndPrincipal(ctx)
	if err != nil {
		return store.Scope{}, authz.Principal{}, err
	}
	if err := authz.CanTenant(p, authz.TenantUpdate); err != nil {
		return store.Scope{}, authz.Principal{}, err
	}
	return store.Scope{TenantID: sc.TenantID, UserID: p.UserID}, p, nil
}

func (s *AlertService) ListChannels(ctx context.Context) ([]AlertChannelView, error) {
	sc, _, err := s.requireAdmin(ctx)
	if err != nil {
		return nil, err
	}
	var out []AlertChannelView
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		rows, err := q.ListAlertChannels(ctx, sc.TenantID)
		if err != nil {
			return err
		}
		out = make([]AlertChannelView, 0, len(rows))
		for _, r := range rows {
			out = append(out, alertChannelView(r))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list alert channels: %w", err)
	}
	return out, nil
}

func (s *AlertService) GetChannel(ctx context.Context, id string) (AlertChannelView, error) {
	sc, _, err := s.requireAdmin(ctx)
	if err != nil {
		return AlertChannelView{}, err
	}
	var out AlertChannelView
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		r, err := q.GetAlertChannel(ctx, sqlc.GetAlertChannelParams{TenantID: sc.TenantID, ID: id})
		if err != nil {
			return notFoundOr(err, "alert channel")
		}
		out = alertChannelView(r)
		return nil
	})
	if err != nil {
		return AlertChannelView{}, fmt.Errorf("get alert channel: %w", err)
	}
	return out, nil
}

func (s *AlertService) CreateChannel(ctx context.Context, in AlertChannelInput) (AlertChannelView, error) {
	sc, p, err := s.requireAdmin(ctx)
	if err != nil {
		return AlertChannelView{}, err
	}
	name, err := domain.ValidateAlertChannelName(deref(in.Name))
	if err != nil {
		return AlertChannelView{}, invalidArgument("name", err)
	}
	if in.Config == nil {
		return AlertChannelView{}, invalidArgument("config", errors.New("is required"))
	}
	cleanCfg, meta, err := domain.ValidateAlertChannelConfig(in.ChannelType, *in.Config)
	if err != nil {
		return AlertChannelView{}, invalidArgument("config", err)
	}
	var eventsIn []string
	if in.Events != nil {
		eventsIn = *in.Events
	}
	events, err := domain.NormalizeAlertEvents(eventsIn)
	if err != nil {
		return AlertChannelView{}, invalidArgument("events", err)
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	id := ids.New(ids.AlertChannel)
	cfgJSON, err := json.Marshal(cleanCfg) //nolint:gosec // immediately envelope-encrypted via s.box.Seal and zeroed with clear()
	if err != nil {
		return AlertChannelView{}, err
	}
	cfgEnc, err := s.box.Seal(cfgJSON, alertChannelPurpose(sc.TenantID, id))
	clear(cfgJSON)
	if err != nil {
		return AlertChannelView{}, fmt.Errorf("seal alert channel config: %w", err)
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return AlertChannelView{}, err
	}
	var out AlertChannelView
	err = s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, _ pgx.Tx) error {
		r, err := q.CreateAlertChannel(ctx, sqlc.CreateAlertChannelParams{
			ID:          id,
			TenantID:    sc.TenantID,
			Name:        name,
			ChannelType: in.ChannelType,
			Enabled:     enabled,
			Events:      events,
			ConfigEnc:   cfgEnc,
			ConfigMeta:  metaJSON,
			CreatedBy:   p.UserID,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "an alert channel with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		out = alertChannelView(r)
		if s.audit == nil {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "createAlertChannel",
			ResourceType: "alert_channel",
			ResourceID:   r.ID,
			Params: map[string]any{
				"name": r.Name, "channel_type": r.ChannelType, "enabled": r.Enabled,
				"events": events, "url_host": meta.URLHost, "has_secret": meta.HasSecret, "header_names": meta.HeaderNames,
			},
		})
	})
	if err != nil {
		return AlertChannelView{}, fmt.Errorf("create alert channel: %w", err)
	}
	return out, nil
}

func (s *AlertService) UpdateChannel(ctx context.Context, id string, in AlertChannelInput) (AlertChannelView, error) {
	sc, _, err := s.requireAdmin(ctx)
	if err != nil {
		return AlertChannelView{}, err
	}
	var out AlertChannelView
	err = s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := q.GetAlertChannel(ctx, sqlc.GetAlertChannelParams{TenantID: sc.TenantID, ID: id})
		if err != nil {
			return notFoundOr(err, "alert channel")
		}
		name := cur.Name
		if in.Name != nil {
			name, err = domain.ValidateAlertChannelName(*in.Name)
			if err != nil {
				return invalidArgument("name", err)
			}
		}
		enabled := cur.Enabled
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		events := cur.Events
		if in.Events != nil {
			events, err = domain.NormalizeAlertEvents(*in.Events)
			if err != nil {
				return invalidArgument("events", err)
			}
		}
		cfgEnc := cur.ConfigEnc
		metaJSON := cur.ConfigMeta
		auditParams := map[string]any{"name": name, "enabled": enabled, "events": events}
		if in.Config != nil {
			// Always open previous config so custom headers/URL/secret are preserved unless explicitly replaced or cleared.
			merged := *in.Config
			secretRotated := merged.Secret != "" || merged.ClearSecret
			plain, derr := s.box.Open(cur.ConfigEnc, alertChannelPurpose(sc.TenantID, cur.ID))
			if derr != nil {
				return fmt.Errorf("open alert channel config %s: %w", cur.ID, derr)
			}
			var prev domain.AlertChannelConfig
			if uerr := json.Unmarshal(plain, &prev); uerr != nil {
				clear(plain)
				return fmt.Errorf("decode alert channel config %s: %w", cur.ID, uerr)
			}
			clear(plain)
			originChanged := cur.ChannelType != domain.AlertChannelEmail && prev.URL != "" && merged.URL != "" && !sameRemoteOrigin(prev.URL, merged.URL)
			if originChanged {
				if in.Config.Headers == nil && len(prev.Headers) > 0 {
					return errs.New(errs.CodeConflict, "changing the alert channel URL origin requires replacing or clearing custom headers").
						WithDetails(map[string]any{"field": "config.headers"})
				}
				if !merged.ClearSecret && merged.Secret == "" && prev.Secret != "" {
					return errs.New(errs.CodeConflict, "changing the alert channel URL origin requires rotating or clearing the signing secret").
						WithDetails(map[string]any{"field": "config.secret"})
				}
			}
			if merged.ClearSecret {
				merged.Secret = ""
			} else if merged.Secret == "" {
				merged.Secret = prev.Secret
			}
			if cur.ChannelType != domain.AlertChannelEmail && merged.URL == "" {
				merged.URL = prev.URL
			}
			if merged.Headers == nil && len(prev.Headers) > 0 {
				merged.Headers = prev.Headers
			}
			cleanCfg, meta, verr := domain.ValidateAlertChannelConfig(cur.ChannelType, merged)
			if verr != nil {
				return invalidArgument("config", verr)
			}
			raw, merr := json.Marshal(cleanCfg) //nolint:gosec // immediately envelope-encrypted via s.box.Seal and zeroed with clear()
			if merr != nil {
				return merr
			}
			cfgEnc, err = s.box.Seal(raw, alertChannelPurpose(sc.TenantID, cur.ID))
			clear(raw)
			if err != nil {
				return fmt.Errorf("seal alert channel config: %w", err)
			}
			metaJSON, err = json.Marshal(meta)
			if err != nil {
				return err
			}
			auditParams["config_updated"] = true
			auditParams["url_host"] = meta.URLHost
			auditParams["has_secret"] = meta.HasSecret
			auditParams["secret_rotated"] = secretRotated
			auditParams["header_names"] = meta.HeaderNames
		}
		r, err := q.UpdateAlertChannel(ctx, sqlc.UpdateAlertChannelParams{
			TenantID:   sc.TenantID,
			ID:         cur.ID,
			Name:       name,
			Enabled:    enabled,
			Events:     events,
			ConfigEnc:  cfgEnc,
			ConfigMeta: metaJSON,
		})
		if isUniqueViolation(err) {
			return errs.New(errs.CodeConflict, "an alert channel with this name already exists").WithDetails(map[string]any{"field": "name"})
		}
		if err != nil {
			return err
		}
		out = alertChannelView(r)
		if s.audit == nil {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "updateAlertChannel",
			ResourceType: "alert_channel",
			ResourceID:   r.ID,
			Params:       auditParams,
		})
	})
	if err != nil {
		return AlertChannelView{}, fmt.Errorf("update alert channel: %w", err)
	}
	return out, nil
}

func (s *AlertService) DeleteChannel(ctx context.Context, id string) error {
	sc, _, err := s.requireAdmin(ctx)
	if err != nil {
		return err
	}
	return s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, _ pgx.Tx) error {
		cur, err := q.GetAlertChannel(ctx, sqlc.GetAlertChannelParams{TenantID: sc.TenantID, ID: id})
		if err != nil {
			return notFoundOr(err, "alert channel")
		}
		if _, err := q.DeleteAlertChannel(ctx, sqlc.DeleteAlertChannelParams{TenantID: sc.TenantID, ID: cur.ID}); err != nil {
			return err
		}
		if s.audit == nil {
			return nil
		}
		return s.audit.Record(ctx, q, audit.Entry{
			Action:       "deleteAlertChannel",
			ResourceType: "alert_channel",
			ResourceID:   cur.ID,
			Params:       map[string]any{"name": cur.Name, "channel_type": cur.ChannelType},
		})
	})
}

func (s *AlertService) TestChannel(ctx context.Context, id string) (AlertChannelTestResult, error) {
	sc, _, err := s.requireAdmin(ctx)
	if err != nil {
		return AlertChannelTestResult{}, err
	}
	if err := s.allowTest(sc.TenantID); err != nil {
		return AlertChannelTestResult{}, err
	}
	var (
		ch  sqlc.AlertChannel
		cfg domain.AlertChannelConfig
	)
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		var err error
		ch, err = q.GetAlertChannel(ctx, sqlc.GetAlertChannelParams{TenantID: sc.TenantID, ID: id})
		if err != nil {
			return notFoundOr(err, "alert channel")
		}
		plain, err := s.box.Open(ch.ConfigEnc, alertChannelPurpose(sc.TenantID, ch.ID))
		if err != nil {
			return fmt.Errorf("decrypt alert channel %s: %w", ch.ID, err)
		}
		defer clear(plain)
		return json.Unmarshal(plain, &cfg)
	})
	if err != nil {
		return AlertChannelTestResult{}, fmt.Errorf("test alert channel: %w", err)
	}

	start := time.Now()
	deliveryID := ids.New(ids.AlertDelivery)
	code, errClass, sendErr := notify.SendAlertChannel(ctx, s.httpClient, s.mailer, ch.ChannelType, cfg, notify.AlertPayload{
		ID:         deliveryID,
		TenantID:   sc.TenantID,
		EventType:  domain.AlertEventTest,
		Severity:   "info",
		Title:      "OpenGent Alert Channel Test",
		Summary:    fmt.Sprintf("Connectivity check for channel %q succeeded.", ch.Name),
		OccurredAt: start.UTC(),
	})
	latencyMS := time.Since(start).Milliseconds()

	status := "delivered"
	var deliveredAt pgtype.Timestamptz
	if sendErr != nil {
		status = "failed"
	} else {
		deliveredAt = ts(time.Now().UTC())
	}
	if err := s.store.WithScopeTx(ctx, sc, func(q *sqlc.Queries, _ pgx.Tx) error {
		if _, err := q.InsertAlertDelivery(ctx, sqlc.InsertAlertDeliveryParams{
			ID:           deliveryID,
			TenantID:     sc.TenantID,
			ChannelID:    ch.ID,
			EventType:    domain.AlertEventTest,
			Status:       status,
			StatusCode:   int32(code), //nolint:gosec // HTTP status code
			ErrorClass:   errClass,
			AttemptCount: 1,
			DeliveredAt:  deliveredAt,
		}); err != nil {
			return fmt.Errorf("insert alert test delivery: %w", err)
		}
		if s.audit != nil {
			return s.audit.Record(ctx, q, audit.Entry{
				Action:       "testAlertChannel",
				ResourceType: "alert_channel",
				ResourceID:   ch.ID,
				Params:       map[string]any{"ok": sendErr == nil, "status_code": code, "error_class": errClass, "latency_ms": latencyMS},
			})
		}
		return nil
	}); err != nil {
		return AlertChannelTestResult{}, fmt.Errorf("record alert channel test %s: %w", id, err)
	}

	return AlertChannelTestResult{
		OK:         sendErr == nil,
		StatusCode: code,
		ErrorClass: errClass,
		LatencyMS:  latencyMS,
	}, nil
}

func (s *AlertService) ListDeliveries(ctx context.Context, channelID string, limit int) ([]AlertDeliveryView, error) {
	sc, _, err := s.requireAdmin(ctx)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var out []AlertDeliveryView
	err = s.store.WithScope(ctx, sc, func(q *sqlc.Queries) error {
		rows, err := q.ListAlertDeliveries(ctx, sqlc.ListAlertDeliveriesParams{
			TenantID:  sc.TenantID,
			ChannelID: optText(channelID),
			Limit:     int32(limit), //nolint:gosec // bounded 1..200
		})
		if err != nil {
			return err
		}
		out = make([]AlertDeliveryView, 0, len(rows))
		for _, r := range rows {
			out = append(out, AlertDeliveryView{
				ID:           r.ID,
				ChannelID:    r.ChannelID,
				EventType:    r.EventType,
				Status:       r.Status,
				StatusCode:   r.StatusCode,
				ErrorClass:   r.ErrorClass,
				AttemptCount: r.AttemptCount,
				CreatedAt:    r.CreatedAt.Time.UTC(),
				DeliveredAt:  utcTimePtr(r.DeliveredAt),
			})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list alert deliveries: %w", err)
	}
	return out, nil
}

// PruneAlertDeliveries deletes alert delivery history older than the retention horizon.
func PruneAlertDeliveries(ctx context.Context, s Store, now time.Time) (int64, error) {
	return pruneBatched(ctx, s, store.Scope{Platform: true}, func(q *sqlc.Queries) (int64, error) {
		return q.PruneAlertDeliveries(ctx, ts(now.Add(-alertDeliveryRetain)))
	})
}

func alertDedupKey(tenantID string, payload notify.AlertPayload) string {
	var scope string
	if payload.Metadata != nil {
		for _, k := range []string{"provider_id", "route_group_id", "virtual_key_id", "project_id", "model"} {
			if v, ok := payload.Metadata[k]; ok {
				if s := fmt.Sprint(v); s != "" {
					scope = k + "=" + s
					break
				}
			}
		}
	}
	return tenantID + "|" + payload.EventType + "|" + scope
}

func (s *AlertService) allowEmitDedup(key string, now time.Time) bool {
	s.dedupMu.Lock()
	defer s.dedupMu.Unlock()
	if s.dedup == nil {
		s.dedup = make(map[string]time.Time)
	}
	if exp, ok := s.dedup[key]; ok && now.Before(exp) {
		return false
	}
	if len(s.dedup) >= alertDedupMaxKeys {
		for k, exp := range s.dedup {
			if !now.Before(exp) {
				delete(s.dedup, k)
			}
		}
		if len(s.dedup) >= alertDedupMaxKeys {
			clear(s.dedup)
		}
	}
	s.dedup[key] = now.Add(alertDedupWindow)
	return true
}

// EmitAlert deduplicates alerts per (tenant, event, scope) window and dispatches DB/River work asynchronously
// off the inference/usage hot path. Never blocks or returns errors to callers.
func (s *AlertService) EmitAlert(ctx context.Context, tenantID string, payload notify.AlertPayload) {
	if s == nil || tenantID == "" || payload.EventType == "" {
		return
	}
	now := time.Now().UTC()
	if payload.OccurredAt.IsZero() {
		payload.OccurredAt = now
	}
	dedupKey := alertDedupKey(tenantID, payload)
	if !s.allowEmitDedup(dedupKey, now) {
		return
	}
	if s.emitSem == nil {
		s.emitAlertSync(ctx, tenantID, payload)
		return
	}
	select {
	case s.emitSem <- struct{}{}:
		go func() {
			defer func() { <-s.emitSem }()
			ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			s.emitAlertSync(ectx, tenantID, payload)
		}()
	default:
		// Roll back dedup reservation so a dropped alert under saturation does not suppress subsequent alerts for 5 minutes.
		s.dedupMu.Lock()
		delete(s.dedup, dedupKey)
		s.dedupMu.Unlock()
		if s.logger != nil {
			s.logger.WarnContext(ctx, "alert emit worker pool saturated; dropping alert", "tenant_id", tenantID, "event", payload.EventType)
		}
	}
}

func (s *AlertService) emitAlertSync(ctx context.Context, tenantID string, payload notify.AlertPayload) {
	metaJSON := ""
	if len(payload.Metadata) > 0 {
		if raw, err := json.Marshal(payload.Metadata); err == nil {
			metaJSON = string(raw)
		}
	}
	var channels []sqlc.AlertChannel
	if err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var err error
		channels, err = q.ListEnabledAlertChannelsForEvent(ctx, sqlc.ListEnabledAlertChannelsForEventParams{
			TenantID: tenantID,
			Column2:  payload.EventType,
		})
		return err
	}); err != nil {
		if s.logger != nil {
			s.logger.WarnContext(ctx, "query alert channels failed", "tenant_id", tenantID, "event", payload.EventType, "error", err)
		}
		return
	}
	for _, ch := range channels {
		deliveryID := ids.New(ids.AlertDelivery)
		if err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			_, err := q.InsertAlertDelivery(ctx, sqlc.InsertAlertDeliveryParams{
				ID:           deliveryID,
				TenantID:     tenantID,
				ChannelID:    ch.ID,
				EventType:    payload.EventType,
				Status:       "pending",
				StatusCode:   0,
				ErrorClass:   "",
				AttemptCount: 0,
			})
			return err
		}); err != nil {
			continue
		}
		if s.queue != nil {
			if err := s.queue.EnqueueAlertDelivery(ctx, tenantID, ch.ID, deliveryID, payload.EventType, payload.Severity, payload.Title, payload.Summary, metaJSON, payload.OccurredAt); err != nil {
				if s.logger != nil {
					s.logger.WarnContext(ctx, "enqueue alert delivery failed", "tenant_id", tenantID, "channel_id", ch.ID, "error", err)
				}
				// Mark delivery failed so rows never stay stuck in "pending" forever.
				_ = s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
					return q.UpdateAlertDeliveryResult(ctx, sqlc.UpdateAlertDeliveryResultParams{
						TenantID:     tenantID,
						ID:           deliveryID,
						Status:       "failed",
						StatusCode:   0,
						ErrorClass:   "enqueue_failed",
						AttemptCount: 0,
					})
				})
			}
		} else {
			go func(cid, did string) {
				dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
				defer cancel()
				_ = s.DeliverAlertJob(dctx, tenantID, cid, did, payload.EventType, payload.Severity, payload.Title, payload.Summary, metaJSON, payload.OccurredAt, 1)
			}(ch.ID, deliveryID)
		}
	}
}

// DeliverAlertJob is invoked by the River alertDeliverWorker.
func (s *AlertService) DeliverAlertJob(
	ctx context.Context,
	tenantID, channelID, deliveryID, eventType, severity, title, summary, metadataJSON string,
	occurredAt time.Time,
	attempt int,
) error {
	var (
		ch         sqlc.AlertChannel
		cfg        domain.AlertChannelConfig
		decryptErr bool
	)
	err := s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		var err error
		ch, err = q.GetAlertChannel(ctx, sqlc.GetAlertChannelParams{TenantID: tenantID, ID: channelID})
		if err != nil {
			return err
		}
		plain, err := s.box.Open(ch.ConfigEnc, alertChannelPurpose(tenantID, ch.ID))
		if err != nil {
			decryptErr = true
			return err
		}
		defer clear(plain)
		if uerr := json.Unmarshal(plain, &cfg); uerr != nil {
			decryptErr = true
			return uerr
		}
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // channel deleted; drop job cleanly
	}
	if err != nil {
		if decryptErr {
			_ = s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
				return q.UpdateAlertDeliveryResult(ctx, sqlc.UpdateAlertDeliveryResultParams{
					TenantID:     tenantID,
					ID:           deliveryID,
					Status:       "failed",
					StatusCode:   0,
					ErrorClass:   "decrypt_failed",
					AttemptCount: int32(max(1, attempt)), //nolint:gosec // River attempt count
				})
			})
			return fmt.Errorf("%w: decrypt_failed", notify.ErrAlertPermanent)
		}
		return err
	}
	// Stop retrying if the channel was disabled or unsubscribed from this event after the job was enqueued.
	if !ch.Enabled || (eventType != domain.AlertEventTest && len(ch.Events) > 0 && !slices.Contains(ch.Events, eventType)) {
		errClass := "channel_disabled"
		if ch.Enabled {
			errClass = "event_unsubscribed"
		}
		_ = s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
			return q.UpdateAlertDeliveryResult(ctx, sqlc.UpdateAlertDeliveryResultParams{
				TenantID:     tenantID,
				ID:           deliveryID,
				Status:       "failed",
				StatusCode:   0,
				ErrorClass:   errClass,
				AttemptCount: int32(max(1, attempt)), //nolint:gosec // River attempt count
			})
		})
		return nil
	}
	var meta map[string]any
	if metadataJSON != "" {
		_ = json.Unmarshal([]byte(metadataJSON), &meta)
	}
	now := time.Now().UTC()
	if occurredAt.IsZero() {
		occurredAt = now
	}
	code, errClass, sendErr := notify.SendAlertChannel(ctx, s.httpClient, s.mailer, ch.ChannelType, cfg, notify.AlertPayload{
		ID:         deliveryID,
		TenantID:   tenantID,
		EventType:  eventType,
		Severity:   severity,
		Title:      title,
		Summary:    summary,
		Metadata:   meta,
		OccurredAt: occurredAt.UTC(),
		SignedAt:   now,
	})

	status := "delivered"
	var deliveredAt pgtype.Timestamptz
	if sendErr != nil {
		status = "failed"
	} else {
		deliveredAt = ts(time.Now().UTC())
	}
	_ = s.store.WithScope(ctx, store.Scope{TenantID: tenantID}, func(q *sqlc.Queries) error {
		return q.UpdateAlertDeliveryResult(ctx, sqlc.UpdateAlertDeliveryResultParams{
			TenantID:     tenantID,
			ID:           deliveryID,
			Status:       status,
			StatusCode:   int32(code), //nolint:gosec // HTTP status code
			ErrorClass:   errClass,
			AttemptCount: int32(max(1, attempt)), //nolint:gosec // River attempt count
			DeliveredAt:  deliveredAt,
		})
	})
	return sendErr
}
