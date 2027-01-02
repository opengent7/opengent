package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/catalog"
	"github.com/opengent7/opengent/server/internal/modelgateway/magpieplugin"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
	"github.com/opengent7/opengent/server/internal/tenant"
)

type mgReadScalarRow[T any] struct {
	val T
}

func (r mgReadScalarRow[T]) Scan(dest ...any) error {
	if len(dest) != 1 {
		return fmt.Errorf("scalar row dest len %d != 1", len(dest))
	}
	dv := reflect.ValueOf(dest[0])
	if dv.Kind() != reflect.Pointer {
		return fmt.Errorf("scalar row dest[0] is not pointer")
	}
	dv.Elem().Set(reflect.ValueOf(r.val))
	return nil
}

type mgReadStructRow[T any] struct {
	val T
}

func (r mgReadStructRow[T]) Scan(dest ...any) error {
	return mgReadScanFlattenedStruct(r.val, dest...)
}

func mgReadScanFlattenedStruct(v any, dest ...any) error {
	vals := mgReadFlattenStructValues(reflect.ValueOf(v))
	if len(dest) != len(vals) {
		return fmt.Errorf("scan dest len %d != flattened struct %T field count %d", len(dest), v, len(vals))
	}
	for i := range dest {
		dv := reflect.ValueOf(dest[i])
		if dv.Kind() != reflect.Pointer {
			return fmt.Errorf("dest[%d] is not pointer", i)
		}
		dv.Elem().Set(vals[i])
	}
	return nil
}

func mgReadFlattenStructValues(rv reflect.Value) []reflect.Value {
	var out []reflect.Value
	rt := rv.Type()
	for i := range rv.NumField() {
		f := rv.Field(i)
		sf := rt.Field(i)
		if sf.Type == reflect.TypeFor[sqlc.ModelGatewayAccount]() {
			out = append(out, mgReadFlattenStructValues(f)...)
			continue
		}
		out = append(out, f)
	}
	return out
}

type mgReadStructRows[T any] struct {
	items []T
	idx   int
}

func (r *mgReadStructRows[T]) Close()                        {}
func (r *mgReadStructRows[T]) Err() error                    { return nil }
func (r *mgReadStructRows[T]) CommandTag() pgconn.CommandTag { return pgconn.CommandTag{} }
func (r *mgReadStructRows[T]) FieldDescriptions() []pgconn.FieldDescription {
	return nil
}

func (r *mgReadStructRows[T]) Next() bool {
	if r.idx >= len(r.items) {
		return false
	}
	r.idx++
	return true
}

func (r *mgReadStructRows[T]) Scan(dest ...any) error {
	return mgReadScanFlattenedStruct(r.items[r.idx-1], dest...)
}

func (r *mgReadStructRows[T]) Values() ([]any, error) { return nil, nil }
func (r *mgReadStructRows[T]) RawValues() [][]byte    { return nil }
func (r *mgReadStructRows[T]) Conn() *pgx.Conn        { return nil }
func (r *mgReadStructRows[T]) TypeMap() *pgtype.Map   { return nil }

type mgReadFakeDB struct {
	mu sync.Mutex

	gatewaySettingsRaw []byte
	securityPolicyRaw  map[string][]byte

	providerPlugins     []sqlc.ModelGatewayProviderPlugin
	pluginEvalApprovals []sqlc.PluginEvalApproval

	routeGroups        []sqlc.ModelRouteGroup
	routeMembers       []sqlc.ModelRouteMember
	routeRevisions     []sqlc.ModelRouteRevision
	continuationCounts map[string]int64

	gatewayProviders     []sqlc.ModelGatewayProvider
	gatewayProviderRows  []sqlc.ListModelGatewayProvidersRow
	secretLast4          map[string]string
	gatewayAccounts      []sqlc.ListModelGatewayAccountsRow
	catalogEntries       []sqlc.ModelCatalogEntry
	gatewayOperations    []sqlc.ModelGatewayOperation
	virtualKeys          []sqlc.ListModelVirtualKeysRow
	virtualKeyUsage      []sqlc.ListVirtualKeysLLMUsageBudgetWindowsRow
	gatewayPolicies      []sqlc.ModelGatewayPolicy
	tenantPlugins        []sqlc.ListTenantModelGatewayPluginsRow
	tenantPluginStates   []sqlc.ListTenantModelGatewayPluginStatesRow
	platformPlugins      []sqlc.ListPlatformModelGatewayPluginsRow
	legacyModelProviders []sqlc.ListModelProvidersWithLast4Row

	errsByQuery   map[string]error
	secretErrByID map[string]error
	skipHistory   bool

	queryOrder               []string
	lastSecretIDsBatch       []string
	lastSecretLookups        []string
	lastPluginStatesTenantID string
	lastVKListUserFilter     pgtype.Text
	lastVKUsageKeyIDs        []string
	lastVKUsageDayStart      pgtype.Timestamptz
	lastVKUsageMonth         pgtype.Timestamptz
	lastOpCursorAt           pgtype.Timestamptz
	lastOpCursorID           string

	queries atomic.Int64
}

func (d *mgReadFakeDB) queryErr(name string) error {
	if d.errsByQuery == nil {
		return nil
	}
	return d.errsByQuery[name]
}

func (d *mgReadFakeDB) recordQuery(name string) {
	d.queries.Add(1)
	if d.skipHistory {
		return
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	d.queryOrder = append(d.queryOrder, name)
}

func (d *mgReadFakeDB) snapshotQueryOrder() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.queryOrder)
}

func (d *mgReadFakeDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec: %s", sql)
}

func (d *mgReadFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	switch {
	case strings.Contains(sql, "name: GetModelGatewaySettings :one"):
		d.recordQuery("GetModelGatewaySettings")
		d.mu.Lock()
		qErr := d.queryErr("GetModelGatewaySettings")
		raw := slices.Clone(d.gatewaySettingsRaw)
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		return mgReadScalarRow[[]byte]{val: raw}

	case strings.Contains(sql, "name: GetTenantSecurityPolicy :one"):
		d.recordQuery("GetTenantSecurityPolicy")
		tenantID, _ := args[0].(string)
		d.mu.Lock()
		qErr := d.queryErr("GetTenantSecurityPolicy")
		raw := slices.Clone(d.securityPolicyRaw[tenantID])
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		if raw == nil {
			return errRow{err: pgx.ErrNoRows}
		}
		return mgReadScalarRow[[]byte]{val: raw}

	case strings.Contains(sql, "name: GetTenantProviderPlugin :one"):
		d.recordQuery("GetTenantProviderPlugin")
		tenantID, _ := args[0].(string)
		id, _ := args[1].(string)
		d.mu.Lock()
		qErr := d.queryErr("GetTenantProviderPlugin")
		items := slices.Clone(d.providerPlugins)
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		for _, item := range items {
			if item.TenantID == tenantID && item.ID == id {
				return mgReadStructRow[sqlc.ModelGatewayProviderPlugin]{val: item}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetActivePluginEvalApproval :one"):
		d.recordQuery("GetActivePluginEvalApproval")
		tenantID, _ := args[0].(string)
		pluginID, _ := args[1].(string)
		digest, _ := args[2].(string)
		d.mu.Lock()
		qErr := d.queryErr("GetActivePluginEvalApproval")
		items := slices.Clone(d.pluginEvalApprovals)
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		for _, item := range items {
			if item.TenantID == tenantID && item.PluginID == pluginID && item.IntegrityDigest == digest {
				return mgReadStructRow[sqlc.PluginEvalApproval]{val: item}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetModelRouteGroup :one"):
		d.recordQuery("GetModelRouteGroup")
		tenantID, _ := args[0].(string)
		id, _ := args[1].(string)
		d.mu.Lock()
		qErr := d.queryErr("GetModelRouteGroup")
		items := slices.Clone(d.routeGroups)
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		for _, item := range items {
			if item.TenantID == tenantID && item.ID == id {
				return mgReadStructRow[sqlc.ModelRouteGroup]{val: item}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetModelRouteRevision :one"):
		d.recordQuery("GetModelRouteRevision")
		tenantID, _ := args[0].(string)
		groupID, _ := args[1].(string)
		id, _ := args[2].(string)
		d.mu.Lock()
		qErr := d.queryErr("GetModelRouteRevision")
		items := slices.Clone(d.routeRevisions)
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		for _, item := range items {
			if item.TenantID == tenantID && item.RouteGroupID == groupID && item.ID == id {
				return mgReadStructRow[sqlc.ModelRouteRevision]{val: item}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetModelGatewayProvider :one"):
		d.recordQuery("GetModelGatewayProvider")
		tenantID, _ := args[0].(string)
		id, _ := args[1].(string)
		d.mu.Lock()
		qErr := d.queryErr("GetModelGatewayProvider")
		items := slices.Clone(d.gatewayProviders)
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		for _, item := range items {
			if item.TenantID == tenantID && item.ID == id {
				return mgReadStructRow[sqlc.ModelGatewayProvider]{val: item}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetModelGatewaySecretLast4 :one"):
		d.recordQuery("GetModelGatewaySecretLast4")
		_, _ = args[0].(string)
		secretID, _ := args[1].(string)
		d.mu.Lock()

		d.lastSecretLookups = append(d.lastSecretLookups, secretID)

		qErr := d.queryErr("GetModelGatewaySecretLast4")
		if qErr == nil && d.secretErrByID != nil {
			qErr = d.secretErrByID[secretID]
		}
		l4, ok := d.secretLast4[secretID]
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return mgReadScalarRow[string]{val: l4}

	case strings.Contains(sql, "name: GetModelGatewayAccount :one"):
		d.recordQuery("GetModelGatewayAccount")
		tenantID, _ := args[0].(string)
		providerID, _ := args[1].(string)
		id, _ := args[2].(string)
		d.mu.Lock()
		qErr := d.queryErr("GetModelGatewayAccount")
		items := slices.Clone(d.gatewayAccounts)
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		for _, item := range items {
			a := item.ModelGatewayAccount
			if a.TenantID == tenantID && a.ProviderID == providerID && a.ID == id {
				return mgReadStructRow[sqlc.GetModelGatewayAccountRow]{val: sqlc.GetModelGatewayAccountRow(item)}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetModelCatalogEntry :one"):
		d.recordQuery("GetModelCatalogEntry")
		tenantID, _ := args[0].(string)
		providerID, _ := args[1].(string)
		id, _ := args[2].(string)
		d.mu.Lock()
		qErr := d.queryErr("GetModelCatalogEntry")
		items := slices.Clone(d.catalogEntries)
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		for _, item := range items {
			if item.TenantID == tenantID && item.ProviderID == providerID && item.ID == id {
				return mgReadStructRow[sqlc.ModelCatalogEntry]{val: item}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetModelGatewayOperation :one"):
		d.recordQuery("GetModelGatewayOperation")
		tenantID, _ := args[0].(string)
		id, _ := args[1].(string)
		d.mu.Lock()
		qErr := d.queryErr("GetModelGatewayOperation")
		items := slices.Clone(d.gatewayOperations)
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		for _, item := range items {
			if item.TenantID == tenantID && item.ID == id {
				return mgReadStructRow[sqlc.ModelGatewayOperation]{val: item}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetModelGatewayPolicy :one"):
		d.recordQuery("GetModelGatewayPolicy")
		tenantID, _ := args[0].(string)
		id, _ := args[1].(string)
		d.mu.Lock()
		qErr := d.queryErr("GetModelGatewayPolicy")
		items := slices.Clone(d.gatewayPolicies)
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		for _, item := range items {
			if item.TenantID == tenantID && item.ID == id {
				return mgReadStructRow[sqlc.ModelGatewayPolicy]{val: item}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	case strings.Contains(sql, "name: GetModelProviderWithLast4 :one"):
		d.recordQuery("GetModelProviderWithLast4")
		tenantID, _ := args[0].(string)
		id, _ := args[1].(string)
		d.mu.Lock()
		qErr := d.queryErr("GetModelProviderWithLast4")
		items := slices.Clone(d.legacyModelProviders)
		d.mu.Unlock()
		if qErr != nil {
			return errRow{err: qErr}
		}
		for _, item := range items {
			if item.TenantID == tenantID && item.ID == id {
				return mgReadStructRow[sqlc.GetModelProviderWithLast4Row]{val: sqlc.GetModelProviderWithLast4Row(item)}
			}
		}
		return errRow{err: pgx.ErrNoRows}

	default:
		d.recordQuery("UNKNOWN_QUERYROW")
		return errRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

func (d *mgReadFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	switch {
	case strings.Contains(sql, "name: ListTenantProviderPlugins :many"):
		d.recordQuery("ListTenantProviderPlugins")
		tenantID, _ := args[0].(string)
		d.mu.Lock()
		qErr := d.queryErr("ListTenantProviderPlugins")
		items := slices.Clone(d.providerPlugins)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ModelGatewayProviderPlugin
		for _, it := range items {
			if it.TenantID == tenantID {
				out = append(out, it)
			}
		}
		return &mgReadStructRows[sqlc.ModelGatewayProviderPlugin]{items: out}, nil

	case strings.Contains(sql, "name: ListActivePluginEvalApprovalsForTenant :many"):
		d.recordQuery("ListActivePluginEvalApprovalsForTenant")
		tenantID, _ := args[0].(string)
		d.mu.Lock()
		qErr := d.queryErr("ListActivePluginEvalApprovalsForTenant")
		items := slices.Clone(d.pluginEvalApprovals)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.PluginEvalApproval
		for _, it := range items {
			if it.TenantID == tenantID {
				out = append(out, it)
			}
		}
		return &mgReadStructRows[sqlc.PluginEvalApproval]{items: out}, nil

	case strings.Contains(sql, "name: ListModelRouteGroups :many"):
		d.recordQuery("ListModelRouteGroups")
		tenantID, _ := args[0].(string)
		limit, _ := args[3].(int32)
		d.mu.Lock()
		qErr := d.queryErr("ListModelRouteGroups")
		items := slices.Clone(d.routeGroups)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ModelRouteGroup
		for _, it := range items {
			if it.TenantID == tenantID {
				out = append(out, it)
			}
		}
		if int(limit) > 0 && len(out) > int(limit) {
			out = out[:limit]
		}
		return &mgReadStructRows[sqlc.ModelRouteGroup]{items: out}, nil

	case strings.Contains(sql, "name: ListModelRouteMembersByGroups :many"):
		d.recordQuery("ListModelRouteMembersByGroups")
		tenantID, _ := args[0].(string)
		groupIDs, _ := args[1].([]string)
		d.mu.Lock()
		qErr := d.queryErr("ListModelRouteMembersByGroups")
		items := slices.Clone(d.routeMembers)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ModelRouteMember
		for _, it := range items {
			if it.TenantID == tenantID && slices.Contains(groupIDs, it.RouteGroupID) {
				out = append(out, it)
			}
		}
		return &mgReadStructRows[sqlc.ModelRouteMember]{items: out}, nil

	case strings.Contains(sql, "name: ListModelRouteMembers :many"):
		d.recordQuery("ListModelRouteMembers")
		tenantID, _ := args[0].(string)
		groupID, _ := args[1].(string)
		d.mu.Lock()
		qErr := d.queryErr("ListModelRouteMembers")
		items := slices.Clone(d.routeMembers)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ModelRouteMember
		for _, it := range items {
			if it.TenantID == tenantID && it.RouteGroupID == groupID {
				out = append(out, it)
			}
		}
		return &mgReadStructRows[sqlc.ModelRouteMember]{items: out}, nil

	case strings.Contains(sql, "name: ListModelRouteRevisions :many"):
		d.recordQuery("ListModelRouteRevisions")
		tenantID, _ := args[0].(string)
		groupID, _ := args[1].(string)
		before, _ := args[2].(pgtype.Int4)
		limit, _ := args[3].(int32)
		d.mu.Lock()
		qErr := d.queryErr("ListModelRouteRevisions")
		items := slices.Clone(d.routeRevisions)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ModelRouteRevision
		for _, it := range items {
			if it.TenantID != tenantID || it.RouteGroupID != groupID {
				continue
			}
			if before.Valid && it.RevisionNo >= before.Int32 {
				continue
			}
			out = append(out, it)
		}
		if int(limit) > 0 && len(out) > int(limit) {
			out = out[:limit]
		}
		return &mgReadStructRows[sqlc.ModelRouteRevision]{items: out}, nil

	case strings.Contains(sql, "name: CountActiveModelContinuationsByRevision :many"):
		d.recordQuery("CountActiveModelContinuationsByRevision")
		revIDs, _ := args[2].([]string)
		d.mu.Lock()
		qErr := d.queryErr("CountActiveModelContinuationsByRevision")
		counts := make(map[string]int64, len(d.continuationCounts))
		for k, v := range d.continuationCounts {
			counts[k] = v
		}
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.CountActiveModelContinuationsByRevisionRow
		for _, id := range revIDs {
			if n, ok := counts[id]; ok {
				out = append(out, sqlc.CountActiveModelContinuationsByRevisionRow{RevisionID: id, Active: n})
			}
		}
		return &mgReadStructRows[sqlc.CountActiveModelContinuationsByRevisionRow]{items: out}, nil

	case strings.Contains(sql, "name: ListModelGatewayAccounts :many"):
		d.recordQuery("ListModelGatewayAccounts")
		tenantID, _ := args[0].(string)
		providerID, _ := args[1].(string)
		limit, _ := args[4].(int32)
		d.mu.Lock()
		qErr := d.queryErr("ListModelGatewayAccounts")
		items := slices.Clone(d.gatewayAccounts)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ListModelGatewayAccountsRow
		for _, it := range items {
			if it.ModelGatewayAccount.TenantID == tenantID && it.ModelGatewayAccount.ProviderID == providerID {
				out = append(out, it)
			}
		}
		if int(limit) > 0 && len(out) > int(limit) {
			out = out[:limit]
		}
		return &mgReadStructRows[sqlc.ListModelGatewayAccountsRow]{items: out}, nil

	case strings.Contains(sql, "name: ListModelCatalogEntries :many"):
		d.recordQuery("ListModelCatalogEntries")
		tenantID, _ := args[0].(string)
		providerID, _ := args[1].(string)
		limit, _ := args[4].(int32)
		d.mu.Lock()
		qErr := d.queryErr("ListModelCatalogEntries")
		items := slices.Clone(d.catalogEntries)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ModelCatalogEntry
		for _, it := range items {
			if it.TenantID == tenantID && it.ProviderID == providerID {
				out = append(out, it)
			}
		}
		if int(limit) > 0 && len(out) > int(limit) {
			out = out[:limit]
		}
		return &mgReadStructRows[sqlc.ModelCatalogEntry]{items: out}, nil

	case strings.Contains(sql, "name: ListModelGatewayProviders :many"):
		d.recordQuery("ListModelGatewayProviders")
		limit, _ := args[3].(int32)
		d.mu.Lock()
		qErr := d.queryErr("ListModelGatewayProviders")
		items := slices.Clone(d.gatewayProviderRows)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		if int(limit) > 0 && len(items) > int(limit) {
			items = items[:limit]
		}
		return &mgReadStructRows[sqlc.ListModelGatewayProvidersRow]{items: items}, nil

	case strings.Contains(sql, "name: ListModelGatewaySecretLast4ByIDs :many"):
		d.recordQuery("ListModelGatewaySecretLast4ByIDs")
		reqIDs, _ := args[1].([]string)
		d.mu.Lock()

		d.lastSecretIDsBatch = slices.Clone(reqIDs)

		qErr := d.queryErr("ListModelGatewaySecretLast4ByIDs")
		l4Map := make(map[string]string, len(d.secretLast4))
		for k, v := range d.secretLast4 {
			l4Map[k] = v
		}
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ListModelGatewaySecretLast4ByIDsRow
		for _, sid := range reqIDs {
			if l4, ok := l4Map[sid]; ok {
				out = append(out, sqlc.ListModelGatewaySecretLast4ByIDsRow{ID: sid, Last4: l4})
			}
		}
		return &mgReadStructRows[sqlc.ListModelGatewaySecretLast4ByIDsRow]{items: out}, nil

	case strings.Contains(sql, "name: ListModelGatewayProviderOperations :many"):
		d.recordQuery("ListModelGatewayProviderOperations")
		tenantID, _ := args[0].(string)
		providerID, _ := args[1].(string)
		cursorAt, _ := args[2].(pgtype.Timestamptz)
		cursorID, _ := args[3].(string)
		limit, _ := args[4].(int32)
		d.mu.Lock()

		d.lastOpCursorAt = cursorAt
		d.lastOpCursorID = cursorID

		qErr := d.queryErr("ListModelGatewayProviderOperations")
		items := slices.Clone(d.gatewayOperations)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ModelGatewayOperation
		for _, it := range items {
			if it.TenantID != tenantID || it.ProviderID != providerID {
				continue
			}
			if cursorAt.Valid && (it.CreatedAt.Time.After(cursorAt.Time) || (it.CreatedAt.Time.Equal(cursorAt.Time) && it.ID >= cursorID)) {
				continue
			}
			out = append(out, it)
		}
		if int(limit) > 0 && len(out) > int(limit) {
			out = out[:limit]
		}
		return &mgReadStructRows[sqlc.ModelGatewayOperation]{items: out}, nil

	case strings.Contains(sql, "name: ListModelVirtualKeys :many"):
		d.recordQuery("ListModelVirtualKeys")
		tenantID, _ := args[0].(string)
		userFilter, _ := args[1].(pgtype.Text)
		projectFilter, _ := args[2].(pgtype.Text)
		limit, _ := args[5].(int32)
		d.mu.Lock()

		d.lastVKListUserFilter = userFilter

		qErr := d.queryErr("ListModelVirtualKeys")
		items := slices.Clone(d.virtualKeys)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ListModelVirtualKeysRow
		for _, it := range items {
			if it.TenantID != tenantID {
				continue
			}
			if userFilter.Valid && it.UserID != userFilter.String {
				continue
			}
			if projectFilter.Valid && it.ProjectID != projectFilter.String {
				continue
			}
			out = append(out, it)
		}
		if int(limit) > 0 && len(out) > int(limit) {
			out = out[:limit]
		}
		return &mgReadStructRows[sqlc.ListModelVirtualKeysRow]{items: out}, nil

	case strings.Contains(sql, "name: ListVirtualKeysLLMUsageBudgetWindows :many"):
		d.recordQuery("ListVirtualKeysLLMUsageBudgetWindows")
		dayStart, _ := args[0].(pgtype.Timestamptz)
		monthStart, _ := args[1].(pgtype.Timestamptz)
		keyIDs, _ := args[3].([]string)
		d.mu.Lock()

		d.lastVKUsageDayStart = dayStart
		d.lastVKUsageMonth = monthStart
		d.lastVKUsageKeyIDs = slices.Clone(keyIDs)

		qErr := d.queryErr("ListVirtualKeysLLMUsageBudgetWindows")
		items := slices.Clone(d.virtualKeyUsage)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ListVirtualKeysLLMUsageBudgetWindowsRow
		for _, it := range items {
			if slices.Contains(keyIDs, it.VirtualKeyID) {
				out = append(out, it)
			}
		}
		return &mgReadStructRows[sqlc.ListVirtualKeysLLMUsageBudgetWindowsRow]{items: out}, nil

	case strings.Contains(sql, "name: ListModelGatewayPolicies :many"):
		d.recordQuery("ListModelGatewayPolicies")
		tenantID, _ := args[0].(string)
		afterPriority, _ := args[1].(pgtype.Int4)
		afterID, _ := args[2].(pgtype.Text)
		limit, _ := args[3].(int32)
		d.mu.Lock()
		qErr := d.queryErr("ListModelGatewayPolicies")
		items := slices.Clone(d.gatewayPolicies)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ModelGatewayPolicy
		for _, it := range items {
			if it.TenantID != tenantID {
				continue
			}
			if afterPriority.Valid && (it.Priority < afterPriority.Int32 || (it.Priority == afterPriority.Int32 && it.ID <= afterID.String)) {
				continue
			}
			out = append(out, it)
		}
		if int(limit) > 0 && len(out) > int(limit) {
			out = out[:limit]
		}
		return &mgReadStructRows[sqlc.ModelGatewayPolicy]{items: out}, nil

	case strings.Contains(sql, "name: ListEnabledModelGatewayPolicies :many"):
		d.recordQuery("ListEnabledModelGatewayPolicies")
		tenantID, _ := args[0].(string)
		d.mu.Lock()
		qErr := d.queryErr("ListEnabledModelGatewayPolicies")
		items := slices.Clone(d.gatewayPolicies)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ModelGatewayPolicy
		for _, it := range items {
			if it.TenantID != tenantID || !it.Enabled {
				continue
			}
			out = append(out, it)
		}
		slices.SortFunc(out, func(a, b sqlc.ModelGatewayPolicy) int {
			if a.Priority != b.Priority {
				if a.Priority < b.Priority {
					return -1
				}
				return 1
			}
			return strings.Compare(a.ID, b.ID)
		})
		if len(out) > 100 {
			out = out[:100]
		}
		return &mgReadStructRows[sqlc.ModelGatewayPolicy]{items: out}, nil

	case strings.Contains(sql, "name: ListTenantModelGatewayPlugins :many"):
		d.recordQuery("ListTenantModelGatewayPlugins")
		d.mu.Lock()
		qErr := d.queryErr("ListTenantModelGatewayPlugins")
		items := slices.Clone(d.tenantPlugins)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		return &mgReadStructRows[sqlc.ListTenantModelGatewayPluginsRow]{items: items}, nil

	case strings.Contains(sql, "name: ListPlatformModelGatewayPlugins :many"):
		d.recordQuery("ListPlatformModelGatewayPlugins")
		d.mu.Lock()
		qErr := d.queryErr("ListPlatformModelGatewayPlugins")
		items := slices.Clone(d.platformPlugins)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		return &mgReadStructRows[sqlc.ListPlatformModelGatewayPluginsRow]{items: items}, nil

	case strings.Contains(sql, "name: ListModelProvidersWithLast4 :many"):
		d.recordQuery("ListModelProvidersWithLast4")
		tenantID, _ := args[0].(string)
		d.mu.Lock()
		qErr := d.queryErr("ListModelProvidersWithLast4")
		items := slices.Clone(d.legacyModelProviders)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ListModelProvidersWithLast4Row
		for _, it := range items {
			if it.TenantID == tenantID {
				out = append(out, it)
			}
		}
		return &mgReadStructRows[sqlc.ListModelProvidersWithLast4Row]{items: out}, nil

	case strings.Contains(sql, "name: ListModelCatalogEntriesForSyncRead :many"):
		d.recordQuery("ListModelCatalogEntriesForSyncRead")
		tenantID, _ := args[0].(string)
		providerID, _ := args[1].(string)
		d.mu.Lock()
		qErr := d.queryErr("ListModelCatalogEntriesForSyncRead")
		items := slices.Clone(d.catalogEntries)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		var out []sqlc.ListModelCatalogEntriesForSyncReadRow
		for _, it := range items {
			if it.TenantID == tenantID && it.ProviderID == providerID {
				out = append(out, sqlc.ListModelCatalogEntriesForSyncReadRow{
					ID:             it.ID,
					BackendModel:   it.BackendModel,
					ModelSlug:      it.ModelSlug,
					Enabled:        it.Enabled,
					DisabledReason: it.DisabledReason,
				})
			}
		}
		return &mgReadStructRows[sqlc.ListModelCatalogEntriesForSyncReadRow]{items: out}, nil

	case strings.Contains(sql, "name: ListTenantModelGatewayPluginStates :many"):
		d.recordQuery("ListTenantModelGatewayPluginStates")
		tenantID, _ := args[0].(string)
		d.mu.Lock()
		if !d.skipHistory {
			d.lastPluginStatesTenantID = tenantID
		}
		qErr := d.queryErr("ListTenantModelGatewayPluginStates")
		items := slices.Clone(d.tenantPluginStates)
		d.mu.Unlock()
		if qErr != nil {
			return nil, qErr
		}
		return &mgReadStructRows[sqlc.ListTenantModelGatewayPluginStatesRow]{items: items}, nil

	default:
		d.recordQuery("UNKNOWN_QUERY")
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

type mgReadBaseStore struct {
	db          *mgReadFakeDB
	skipHistory bool
	rttDelay    time.Duration

	mu                 sync.Mutex
	withScopeScopes    []store.Scope
	batchScopes        []store.Scope
	batchStepCounts    []int
	batchDispatchedSQL []string

	withScopeCalls    atomic.Int64
	batchCalls        atomic.Int64
	txs               atomic.Int64
	readOnlyTxs       atomic.Int64
	readWriteTxs      atomic.Int64
	rtts              atomic.Int64
	dispatchedQueries atomic.Int64
}

func (s *mgReadBaseStore) addRTT(n int64) {
	s.rtts.Add(n)
	if s.rttDelay > 0 && n > 0 {
		time.Sleep(time.Duration(n) * s.rttDelay)
	}
}

func (s *mgReadBaseStore) recordTxMode(scope store.Scope) {
	if scope.ReadOnly {
		s.readOnlyTxs.Add(1)
		return
	}
	s.readWriteTxs.Add(1)
}

func (s *mgReadBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *mgReadBaseStore) WithTx(_ context.Context, fn func(q *sqlc.Queries) error) error {
	s.txs.Add(1)
	s.readWriteTxs.Add(1)
	s.addRTT(1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() {
		s.dispatchedQueries.Add(1)
		s.addRTT(1)
	}}))
	s.addRTT(1)
	return err
}

func (s *mgReadBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	s.txs.Add(1)
	s.recordTxMode(scope)

	if !s.skipHistory {
		s.mu.Lock()
		s.withScopeScopes = append(s.withScopeScopes, scope)
		s.mu.Unlock()
	}

	s.addRTT(1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() {
		s.dispatchedQueries.Add(1)
		s.addRTT(1)
	}}))
	s.addRTT(1)
	return err
}

func (s *mgReadBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error {
		return fn(q, nil)
	})
}

func (s *mgReadBaseStore) scopesUsed() []store.Scope {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]store.Scope, 0, len(s.batchScopes)+len(s.withScopeScopes))
	out = append(out, s.batchScopes...)
	out = append(out, s.withScopeScopes...)
	return out
}

func (s *mgReadBaseStore) snapshotBatchDispatchedSQL() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.batchDispatchedSQL)
}

type mgReadFallbackStore struct {
	mgReadBaseStore
}

type mgReadBatchStore struct {
	mgReadBaseStore
}

func (s *mgReadBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	s.batchCalls.Add(1)

	if !s.skipHistory {
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchStepCounts = append(s.batchStepCounts, len(steps))
		s.mu.Unlock()
	}

	return storetest.RunReadBatch(s.db, func(captured []storetest.CapturedQuery) error {
		s.txs.Add(1)
		s.recordTxMode(scope)
		s.dispatchedQueries.Add(int64(len(captured)))
		if !s.skipHistory {
			s.mu.Lock()
			for _, q := range captured {
				s.batchDispatchedSQL = append(s.batchDispatchedSQL, q.SQL)
			}
			s.mu.Unlock()
		}
		s.addRTT(1)
		return nil
	}, steps...)
}

type mgReadMode struct {
	name    string
	isBatch bool
	make    func(db *mgReadFakeDB) (Store, *mgReadBaseStore)
}

func mgReadModes() []mgReadMode {
	return []mgReadMode{
		{
			name:    "WithScopeReadBatch",
			isBatch: true,
			make: func(db *mgReadFakeDB) (Store, *mgReadBaseStore) {
				st := &mgReadBatchStore{mgReadBaseStore: mgReadBaseStore{db: db}}
				return st, &st.mgReadBaseStore
			},
		},
		{
			name:    "FallbackWithScope",
			isBatch: false,
			make: func(db *mgReadFakeDB) (Store, *mgReadBaseStore) {
				st := &mgReadFallbackStore{mgReadBaseStore: mgReadBaseStore{db: db}}
				return st, &st.mgReadBaseStore
			},
		},
	}
}

func mgReadTenantCtx(tenantID, userID, role string, superAdmin bool) context.Context {
	ctx := auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: superAdmin,
	})
	return tenant.With(ctx, tenant.Scope{
		TenantID: tenantID,
		Role:     role,
		Status:   domain.TenantActive,
	})
}

func mgReadPlatformCtx(userID string, superAdmin bool) context.Context {
	return auth.WithIdentity(context.Background(), auth.Identity{
		UserID:       userID,
		IsSuperAdmin: superAdmin,
	})
}

func mgReadTS(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t.UTC(), Valid: true}
}

func mgReadBaseFixture() *mgReadFakeDB {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	strategyJSON, _ := json.Marshal(domain.RouteStrategySnapshot{
		Strategy: domain.RouteStrategyOrder,
	})
	membersJSON, _ := json.Marshal([]domain.RouteMember{
		{ID: "mrm_1", ProviderID: "mgp_1", BackendModel: "gpt-4o", Protocol: domain.GatewayProtocolChat, Priority: 1, Weight: 100},
	})
	policyID1 := "mgpol_01j90000000000000000000001"
	policyID2 := "mgpol_01j90000000000000000000002"

	p1 := sqlc.ModelGatewayProvider{
		ID:                 "mgp_1",
		TenantID:           "tnt_1",
		PluginKey:          "new_api",
		ProviderKind:       domain.GatewayKindExternal,
		Name:               "External One",
		Status:             domain.GatewayStatusActive,
		InferenceBaseUrl:   "https://example.invalid/v1",
		InferenceSecretID:  pgtype.Text{String: "sec_inf_1", Valid: true},
		ManagementBaseUrl:  "https://example.invalid/admin",
		ManagementSecretID: pgtype.Text{String: "sec_mgmt_1", Valid: true},
		CreatedAt:          mgReadTS(now.Add(-2 * time.Hour)),
		UpdatedAt:          mgReadTS(now.Add(-1 * time.Hour)),
	}
	p2 := sqlc.ModelGatewayProvider{
		ID:                "mgp_2",
		TenantID:          "tnt_1",
		PluginKey:         domain.GatewayPluginOpenGent,
		ProviderKind:      domain.GatewayKindNative,
		Name:              "Native Two",
		UpstreamProvider:  domain.UpstreamOpenAI,
		Status:            domain.GatewayStatusActive,
		InferenceSecretID: pgtype.Text{String: "sec_inf_1", Valid: true},
		CreatedAt:         mgReadTS(now.Add(-1 * time.Hour)),
		UpdatedAt:         mgReadTS(now),
	}
	p3 := sqlc.ModelGatewayProvider{
		ID:               "mgp_3",
		TenantID:         "tnt_1",
		PluginKey:        domain.GatewayPluginOpenGent,
		ProviderKind:     domain.GatewayKindNative,
		Name:             "Native No Secrets",
		UpstreamProvider: domain.UpstreamAnthropic,
		Status:           domain.GatewayStatusActive,
		CreatedAt:        mgReadTS(now.Add(-30 * time.Minute)),
		UpdatedAt:        mgReadTS(now),
	}

	toListRow := func(p sqlc.ModelGatewayProvider) sqlc.ListModelGatewayProvidersRow {
		return sqlc.ListModelGatewayProvidersRow{
			ID:                 p.ID,
			PluginKey:          p.PluginKey,
			ProviderKind:       p.ProviderKind,
			Name:               p.Name,
			UpstreamProvider:   p.UpstreamProvider,
			InferenceBaseUrl:   p.InferenceBaseUrl,
			InferenceSecretID:  p.InferenceSecretID,
			ManagementBaseUrl:  p.ManagementBaseUrl,
			ManagementSecretID: p.ManagementSecretID,
			Status:             p.Status,
			CreatedAt:          p.CreatedAt,
			UpdatedAt:          p.UpdatedAt,
		}
	}

	return &mgReadFakeDB{
		gatewaySettingsRaw: []byte(`{"allow_provider_plugins":true}`),
		securityPolicyRaw: map[string][]byte{
			"tnt_1": []byte(`{"model_gateway_provider_plugins":true,"allow_model_virtual_keys":true,"model_virtual_key_max_ttl_days":90,"model_virtual_key_member_limit":10}`),
		},
		providerPlugins: []sqlc.ModelGatewayProviderPlugin{
			{
				ID:              "mpp_1",
				TenantID:        "tnt_1",
				Spec:            "@example/plugin-a@1.0.0",
				PackageName:     "@example/plugin-a",
				ResolvedVersion: "1.0.0",
				PackageDigest:   "sha256:digest-a",
				ProviderID:      "plug-a",
				DisplayName:     "Plugin A",
				Status:          domain.ProviderPluginStatusReady,
				InstalledAt:     mgReadTS(now.Add(-2 * time.Hour)),
				UpdatedAt:       mgReadTS(now),
			},
			{
				ID:              "mpp_2",
				TenantID:        "tnt_1",
				Spec:            "@example/plugin-b@1.0.0",
				PackageName:     "@example/plugin-b",
				ResolvedVersion: "1.0.0",
				PackageDigest:   "",
				ProviderID:      "plug-b",
				DisplayName:     "Plugin B",
				Status:          domain.ProviderPluginStatusReady,
				InstalledAt:     mgReadTS(now.Add(-1 * time.Hour)),
				UpdatedAt:       mgReadTS(now),
			},
		},
		pluginEvalApprovals: []sqlc.PluginEvalApproval{
			{
				ID:              "pea_1",
				TenantID:        "tnt_1",
				PluginID:        "mpp_1",
				Spec:            "@example/plugin-a@1.0.0",
				Version:         "1.0.0",
				IntegrityDigest: "sha256:digest-a",
				ApprovedBy:      "usr_admin",
				ApprovedAt:      mgReadTS(now.Add(-1 * time.Hour)),
			},
		},
		routeGroups: []sqlc.ModelRouteGroup{
			{
				ID:        "mrg_1",
				TenantID:  "tnt_1",
				Name:      "Primary Route",
				ModelSlug: "primary-model",
				Strategy:  domain.RouteStrategyOrder,
				Status:    domain.RouteGroupPublished,
				CreatedAt: mgReadTS(now.Add(-2 * time.Hour)),
				UpdatedAt: mgReadTS(now),
			},
			{
				ID:        "mrg_2",
				TenantID:  "tnt_1",
				Name:      "Secondary Route",
				ModelSlug: "secondary-model",
				Strategy:  domain.RouteStrategyOrder,
				Status:    domain.RouteGroupDraft,
				CreatedAt: mgReadTS(now.Add(-1 * time.Hour)),
				UpdatedAt: mgReadTS(now),
			},
		},
		routeMembers: []sqlc.ModelRouteMember{
			{
				ID:           "mrm_1",
				TenantID:     "tnt_1",
				RouteGroupID: "mrg_1",
				ProviderID:   "mgp_1",
				BackendModel: "gpt-4o",
				Protocol:     domain.GatewayProtocolChat,
				Priority:     1,
				Weight:       100,
				Enabled:      true,
			},
		},
		routeRevisions: []sqlc.ModelRouteRevision{
			{
				ID:               "mrr_2",
				TenantID:         "tnt_1",
				RouteGroupID:     "mrg_1",
				RevisionNo:       2,
				StrategySnapshot: strategyJSON,
				MembersSnapshot:  membersJSON,
				PublishedAt:      mgReadTS(now.Add(-30 * time.Minute)),
			},
			{
				ID:               "mrr_1",
				TenantID:         "tnt_1",
				RouteGroupID:     "mrg_1",
				RevisionNo:       1,
				StrategySnapshot: strategyJSON,
				MembersSnapshot:  membersJSON,
				PublishedAt:      mgReadTS(now.Add(-1 * time.Hour)),
			},
		},
		continuationCounts: map[string]int64{
			"mrr_2": 7,
		},
		gatewayProviders:    []sqlc.ModelGatewayProvider{p1, p2, p3},
		gatewayProviderRows: []sqlc.ListModelGatewayProvidersRow{toListRow(p1), toListRow(p2)},
		secretLast4: map[string]string{
			"sec_inf_1":  "1111",
			"sec_mgmt_1": "2222",
		},
		gatewayAccounts: []sqlc.ListModelGatewayAccountsRow{
			{
				ModelGatewayAccount: sqlc.ModelGatewayAccount{
					ID:           "mga_1",
					TenantID:     "tnt_1",
					ProviderID:   "mgp_1",
					AccountLabel: "acct-1",
					AuthKind:     domain.AccountAuthAPIKey,
					Status:       domain.AccountStatusActive,
					CreatedAt:    mgReadTS(now.Add(-2 * time.Hour)),
					UpdatedAt:    mgReadTS(now),
				},
				CredentialLast4: "4321",
			},
			{
				ModelGatewayAccount: sqlc.ModelGatewayAccount{
					ID:           "mga_2",
					TenantID:     "tnt_1",
					ProviderID:   "mgp_1",
					AccountLabel: "acct-2",
					AuthKind:     domain.AccountAuthAPIKey,
					Status:       domain.AccountStatusActive,
					CreatedAt:    mgReadTS(now.Add(-1 * time.Hour)),
					UpdatedAt:    mgReadTS(now),
				},
				CredentialLast4: "8765",
			},
		},
		catalogEntries: []sqlc.ModelCatalogEntry{
			{
				ID:           "mce_1",
				TenantID:     "tnt_1",
				ProviderID:   "mgp_1",
				BackendModel: "gpt-4o",
				ModelSlug:    "gpt-4o",
				DisplayName:  "GPT-4o",
				Protocols:    []string{domain.GatewayProtocolChat},
				Enabled:      true,
				CreatedAt:    mgReadTS(now.Add(-2 * time.Hour)),
				UpdatedAt:    mgReadTS(now),
			},
			{
				ID:           "mce_2",
				TenantID:     "tnt_1",
				ProviderID:   "mgp_1",
				BackendModel: "gpt-4o-mini",
				ModelSlug:    "gpt-4o-mini",
				DisplayName:  "GPT-4o Mini",
				Protocols:    []string{domain.GatewayProtocolChat},
				Enabled:      true,
				CreatedAt:    mgReadTS(now.Add(-1 * time.Hour)),
				UpdatedAt:    mgReadTS(now),
			},
		},
		gatewayOperations: []sqlc.ModelGatewayOperation{
			{
				ID:         "op_2",
				TenantID:   "tnt_1",
				ProviderID: "mgp_1",
				Type:       domain.GatewayOperationRotateInferenceKey,
				Status:     domain.GatewayOperationSucceeded,
				CreatedAt:  mgReadTS(now.Add(-30 * time.Minute)),
				UpdatedAt:  mgReadTS(now.Add(-29 * time.Minute)),
			},
			{
				ID:         "op_1",
				TenantID:   "tnt_1",
				ProviderID: "mgp_1",
				Type:       domain.GatewayOperationRotateInferenceKey,
				Status:     domain.GatewayOperationSucceeded,
				CreatedAt:  mgReadTS(now.Add(-2 * time.Hour)),
				UpdatedAt:  mgReadTS(now.Add(-1 * time.Hour)),
			},
		},
		virtualKeys: []sqlc.ListModelVirtualKeysRow{
			{
				ID:          "mvk_1",
				TenantID:    "tnt_1",
				UserID:      "usr_member",
				ProjectID:   "prj_1",
				Name:        "Member Key 1",
				Last4:       "9012",
				ExpiresAt:   mgReadTS(now.Add(24 * time.Hour)),
				CreatedAt:   mgReadTS(now.Add(-2 * time.Hour)),
				UserEmail:   "member@example.invalid",
				UserName:    "Member",
				ProjectName: "Project 1",
			},
			{
				ID:          "mvk_2",
				TenantID:    "tnt_1",
				UserID:      "usr_member",
				ProjectID:   "prj_1",
				Name:        "Member Key 2 No Usage",
				Last4:       "3456",
				ExpiresAt:   mgReadTS(now.Add(24 * time.Hour)),
				CreatedAt:   mgReadTS(now.Add(-1 * time.Hour)),
				UserEmail:   "member@example.invalid",
				UserName:    "Member",
				ProjectName: "Project 1",
			},
			{
				ID:          "mvk_3",
				TenantID:    "tnt_1",
				UserID:      "usr_other",
				ProjectID:   "prj_2",
				Name:        "Other User Key",
				Last4:       "7890",
				ExpiresAt:   mgReadTS(now.Add(24 * time.Hour)),
				CreatedAt:   mgReadTS(now.Add(-30 * time.Minute)),
				UserEmail:   "other@example.invalid",
				UserName:    "Other",
				ProjectName: "Project 2",
			},
		},
		virtualKeyUsage: []sqlc.ListVirtualKeysLLMUsageBudgetWindowsRow{
			{
				VirtualKeyID: "mvk_1",
				UsdDaily:     1.25,
				UsdMonthly:   12.5,
				TokensDaily:  4200,
			},
		},
		gatewayPolicies: []sqlc.ModelGatewayPolicy{
			{
				ID:         policyID1,
				TenantID:   "tnt_1",
				Name:       "Policy One",
				Enabled:    true,
				Priority:   10,
				Mode:       domain.PolicyModeEnforce,
				Conditions: []byte(`{}`),
				Actions:    []byte(`{"reject":true}`),
				CreatedAt:  mgReadTS(now.Add(-2 * time.Hour)),
				UpdatedAt:  mgReadTS(now),
			},
			{
				ID:         policyID2,
				TenantID:   "tnt_1",
				Name:       "Policy Two",
				Enabled:    true,
				Priority:   20,
				Mode:       domain.PolicyModeAuditOnly,
				Conditions: []byte(`{}`),
				Actions:    []byte(`{}`),
				CreatedAt:  mgReadTS(now.Add(-1 * time.Hour)),
				UpdatedAt:  mgReadTS(now),
			},
		},
		tenantPlugins: []sqlc.ListTenantModelGatewayPluginsRow{
			{
				ID:                  "plg_1",
				PluginKey:           domain.GatewayPluginOpenGent,
				PlatformStatus:      domain.GatewayPluginAllowed,
				TenantDefaultStatus: domain.GatewayPluginEnabled,
				TenantStatus:        pgtype.Text{String: domain.GatewayPluginEnabled, Valid: true},
				ConnectionCount:     2,
			},
		},
		platformPlugins: []sqlc.ListPlatformModelGatewayPluginsRow{
			{
				ID:                     "plg_1",
				PluginKey:              domain.GatewayPluginOpenGent,
				PlatformStatus:         domain.GatewayPluginAllowed,
				TenantDefaultStatus:    domain.GatewayPluginEnabled,
				TenantsWithConnections: 3,
				TenantsUsingDefault:    5,
				UpdatedAt:              mgReadTS(now),
			},
		},
		legacyModelProviders: []sqlc.ListModelProvidersWithLast4Row{
			{
				ID:             "mp_1",
				TenantID:       "tnt_1",
				Type:           "openai",
				Name:           "Legacy OpenAI",
				BaseUrl:        "https://api.openai.com/v1",
				SecretID:       pgtype.Text{String: "sec_legacy_1", Valid: true},
				Models:         []byte(`[{"id":"gpt-4o","name":"GPT-4o"}]`),
				ApiKeyLast4:    "0000",
				CredentialMode: domain.CredentialSubstitute,
				SecretLast4:    pgtype.Text{String: "6789", Valid: true},
				CreatedAt:      mgReadTS(now.Add(-1 * time.Hour)),
				UpdatedAt:      mgReadTS(now),
			},
		},
	}
}

func mgReadCatalogEntries() []catalog.Entry {
	return []catalog.Entry{
		{
			Manifest: modelgateway.Manifest{
				PluginKey: domain.GatewayPluginOpenGent,
				Kind:      domain.GatewayKindNative,
			},
			Integrity: catalog.IntegrityVerified,
		},
	}
}

func assertAllScopesReadOnly(t *testing.T, base *mgReadBaseStore) {
	t.Helper()
	for i, sc := range base.scopesUsed() {
		if !sc.ReadOnly {
			t.Fatalf("scope[%d] expected ReadOnly=true, got %+v", i, sc)
		}
	}
}

func TestModelGatewayProviderPluginReadsBatchParity(t *testing.T) {
	ctx := mgReadTenantCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	t.Run("ListInstalled_HappyPathAndDigestMatching", func(t *testing.T) {
		type res struct {
			items    []domain.MagpieProviderPlugin
			platOn   bool
			tenantOn bool
		}
		results := map[string]res{}
		for _, mode := range mgReadModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelGatewayProviderPluginService(st, nil, nil, nil, nil, "")

				items, platOn, tenantOn, err := svc.ListInstalled(ctx)
				if err != nil {
					t.Fatalf("ListInstalled: %v", err)
				}
				if !platOn || !tenantOn {
					t.Fatalf("expected platOn=true tenantOn=true, got %v %v", platOn, tenantOn)
				}
				if len(items) != 2 {
					t.Fatalf("expected 2 plugins, got %d", len(items))
				}
				if items[0].ActiveEvalApproval == nil || items[0].ActiveEvalApproval.ID != "pea_1" {
					t.Fatalf("expected active approval pea_1 on mpp_1, got %+v", items[0].ActiveEvalApproval)
				}
				if items[1].ActiveEvalApproval != nil {
					t.Fatalf("expected nil approval on empty-digest mpp_2, got %+v", items[1].ActiveEvalApproval)
				}
				wantOrder := []string{
					"GetModelGatewaySettings",
					"GetTenantSecurityPolicy",
					"ListTenantProviderPlugins",
					"ListActivePluginEvalApprovalsForTenant",
				}
				if gotOrder := db.snapshotQueryOrder(); !slices.Equal(gotOrder, wantOrder) {
					t.Fatalf("query order=%v want %v", gotOrder, wantOrder)
				}
				assertAllScopesReadOnly(t, base)
				if mode.isBatch {
					if base.batchCalls.Load() != 1 || base.rtts.Load() != 1 {
						t.Fatalf("expected 1 batch / 1 RTT, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
					}
				} else if base.withScopeCalls.Load() != 1 || base.rtts.Load() != 6 {
					t.Fatalf("expected 1 WithScope / 6 RTTs, got calls=%d rtts=%d", base.withScopeCalls.Load(), base.rtts.Load())
				}
				results[mode.name] = res{items: items, platOn: platOn, tenantOn: tenantOn}
			})
		}
		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
				t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		}
	})

	t.Run("ListInstalled_SettingsParseToleranceAndPolicyParseError", func(t *testing.T) {
		for _, mode := range mgReadModes() {
			t.Run(mode.name+"/MalformedSettingsTolerated", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.gatewaySettingsRaw = []byte("{not-json")
				st, base := mode.make(db)
				svc := NewModelGatewayProviderPluginService(st, nil, nil, nil, nil, "")

				items, platOn, tenantOn, err := svc.ListInstalled(ctx)
				if err != nil {
					t.Fatalf("expected malformed settings to be tolerated, got %v", err)
				}
				if platOn || !tenantOn || len(items) != 2 {
					t.Fatalf("unexpected result: platOn=%v tenantOn=%v len=%d", platOn, tenantOn, len(items))
				}
				assertAllScopesReadOnly(t, base)
			})

			t.Run(mode.name+"/PolicyParseErrorBeatsStep3Error", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.securityPolicyRaw["tnt_1"] = []byte("{broken-policy")
				db.errsByQuery = map[string]error{"ListTenantProviderPlugins": errors.New("step3 boom")}
				st, _ := mode.make(db)
				svc := NewModelGatewayProviderPluginService(st, nil, nil, nil, nil, "")

				_, _, _, err := svc.ListInstalled(ctx)
				if err == nil || !strings.Contains(err.Error(), "decode security policy") {
					t.Fatalf("expected decode security policy error first, got %v", err)
				}
			})
		}
	})

	t.Run("GetInstalled_TwoStageAndShortCircuits", func(t *testing.T) {
		results := map[string]domain.MagpieProviderPlugin{}
		for _, mode := range mgReadModes() {
			t.Run(mode.name+"/WithDigestAndApproval", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelGatewayProviderPluginService(st, nil, nil, nil, nil, "")

				got, err := svc.GetInstalled(ctx, "mpp_1")
				if err != nil {
					t.Fatalf("GetInstalled: %v", err)
				}
				if got.ActiveEvalApproval == nil || got.ActiveEvalApproval.ID != "pea_1" {
					t.Fatalf("expected approval pea_1, got %+v", got.ActiveEvalApproval)
				}
				assertAllScopesReadOnly(t, base)
				if mode.isBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
					t.Fatalf("expected 2 batches / 2 RTTs, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
				results[mode.name] = got
			})

			t.Run(mode.name+"/WithDigestMissingApprovalIgnored", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.pluginEvalApprovals = nil
				st, base := mode.make(db)
				svc := NewModelGatewayProviderPluginService(st, nil, nil, nil, nil, "")

				got, err := svc.GetInstalled(ctx, "mpp_1")
				if err != nil {
					t.Fatalf("expected ErrNoRows approval to be ignored, got %v", err)
				}
				if got.ActiveEvalApproval != nil {
					t.Fatalf("expected nil approval, got %+v", got.ActiveEvalApproval)
				}
				if mode.isBatch && base.rtts.Load() != 2 {
					t.Fatalf("expected 2 RTTs, got %d", base.rtts.Load())
				}
			})

			t.Run(mode.name+"/EmptyDigestShortCircuits", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.errsByQuery = map[string]error{"GetActivePluginEvalApproval": errors.New("must not run")}
				st, base := mode.make(db)
				svc := NewModelGatewayProviderPluginService(st, nil, nil, nil, nil, "")

				got, err := svc.GetInstalled(ctx, "mpp_2")
				if err != nil {
					t.Fatalf("GetInstalled(empty digest): %v", err)
				}
				if got.ActiveEvalApproval != nil {
					t.Fatalf("expected nil approval, got %+v", got.ActiveEvalApproval)
				}
				if mode.isBatch && (base.batchCalls.Load() != 1 || base.rtts.Load() != 1) {
					t.Fatalf("expected 1 batch / 1 RTT short-circuit, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
			})

			t.Run(mode.name+"/NotFoundImmediately", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelGatewayProviderPluginService(st, nil, nil, nil, nil, "")

				_, err := svc.GetInstalled(ctx, "mpp_missing")
				if !isNotFound(err) {
					t.Fatalf("expected NotFound, got %v", err)
				}
				if mode.isBatch && base.rtts.Load() != 1 {
					t.Fatalf("expected 1 RTT on NotFound, got %d", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
				t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		}
	})
}

func TestModelRouteGroupReadsBatchParity(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ctx := mgReadTenantCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	t.Run("List_TwoStageAndEmptyShortCircuit", func(t *testing.T) {
		results := map[string]*Page[*RouteGroup]{}
		for _, mode := range mgReadModes() {
			t.Run(mode.name+"/NonEmpty", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

				page, err := svc.List(ctx, 1, "")
				if err != nil {
					t.Fatalf("List: %v", err)
				}
				if len(page.Items) != 1 {
					t.Fatalf("unexpected page length: len=%d next=%q", len(page.Items), page.NextPageToken)
				}
				if page.NextPageToken == "" || len(page.Items[0].Members) != 1 {
					t.Fatalf("unexpected page: len=%d next=%q members=%d", len(page.Items), page.NextPageToken, len(page.Items[0].Members))
				}
				assertAllScopesReadOnly(t, base)
				if mode.isBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
					t.Fatalf("expected 2 batches / 2 RTTs, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
				results[mode.name] = page
			})

			t.Run(mode.name+"/EmptyShortCircuits", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.routeGroups = nil
				db.errsByQuery = map[string]error{"ListModelRouteMembersByGroups": errors.New("must not run")}
				st, base := mode.make(db)
				svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

				page, err := svc.List(ctx, 10, "")
				if err != nil {
					t.Fatalf("List(empty): %v", err)
				}
				if len(page.Items) != 0 || page.NextPageToken != "" {
					t.Fatalf("expected empty page, got %+v", page)
				}
				if mode.isBatch && (base.batchCalls.Load() != 1 || base.rtts.Load() != 1) {
					t.Fatalf("expected 1 RTT short-circuit, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
			})
		}
		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
				t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		}
	})

	t.Run("Get_SingleStageAndErrorPrecedence", func(t *testing.T) {
		results := map[string]*RouteGroup{}
		for _, mode := range mgReadModes() {
			t.Run(mode.name+"/HappyPath", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

				got, err := svc.Get(ctx, "mrg_1")
				if err != nil {
					t.Fatalf("Get: %v", err)
				}
				if got.ID != "mrg_1" || len(got.Members) != 1 {
					t.Fatalf("unexpected group: %+v", got)
				}
				assertAllScopesReadOnly(t, base)
				if mode.isBatch && (base.batchCalls.Load() != 1 || base.rtts.Load() != 1) {
					t.Fatalf("expected 1 RTT, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
				results[mode.name] = got
			})

			t.Run(mode.name+"/NotFoundBeatsMembersError", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.errsByQuery = map[string]error{"ListModelRouteMembers": errors.New("members boom")}
				st, _ := mode.make(db)
				svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

				_, err := svc.Get(ctx, "mrg_missing")
				if !isNotFound(err) {
					t.Fatalf("expected NotFound before members error, got %v", err)
				}
			})
		}
		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
				t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		}
	})

	t.Run("ListRevisions_TwoStageEmptyAndPrecedence", func(t *testing.T) {
		results := map[string]*Page[*RouteRevision]{}
		for _, mode := range mgReadModes() {
			t.Run(mode.name+"/NonEmpty", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

				page, err := svc.ListRevisions(ctx, "mrg_1", 10, "")
				if err != nil {
					t.Fatalf("ListRevisions: %v", err)
				}
				if len(page.Items) != 2 {
					t.Fatalf("expected 2 revisions, got %d", len(page.Items))
				}
				if page.Items[0].ActiveContinuations == nil || *page.Items[0].ActiveContinuations != 7 {
					t.Fatalf("expected active continuations 7 on mrr_2, got %+v", page.Items[0].ActiveContinuations)
				}
				if page.Items[1].ActiveContinuations == nil || *page.Items[1].ActiveContinuations != 0 {
					t.Fatalf("expected active continuations 0 on mrr_1, got %+v", page.Items[1].ActiveContinuations)
				}
				if mode.isBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
					t.Fatalf("expected 2 batches / 2 RTTs, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
				results[mode.name] = page
			})

			t.Run(mode.name+"/EmptyShortCircuits", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.routeRevisions = nil
				db.errsByQuery = map[string]error{"CountActiveModelContinuationsByRevision": errors.New("must not run")}
				st, base := mode.make(db)
				svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

				page, err := svc.ListRevisions(ctx, "mrg_1", 10, "")
				if err != nil {
					t.Fatalf("ListRevisions(empty): %v", err)
				}
				if len(page.Items) != 0 {
					t.Fatalf("expected 0 items, got %d", len(page.Items))
				}
				if mode.isBatch && (base.batchCalls.Load() != 1 || base.rtts.Load() != 1) {
					t.Fatalf("expected 1 RTT short-circuit, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
			})

			t.Run(mode.name+"/MissingGroupBeatsListError", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.errsByQuery = map[string]error{"ListModelRouteRevisions": errors.New("revisions boom")}
				st, _ := mode.make(db)
				svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

				_, err := svc.ListRevisions(ctx, "mrg_missing", 10, "")
				if !isNotFound(err) {
					t.Fatalf("expected NotFound before revisions error, got %v", err)
				}
			})
		}
		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
				t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		}
	})

	t.Run("GetRevision_SingleStageAndErrorPrecedence", func(t *testing.T) {
		results := map[string]*RouteRevision{}
		for _, mode := range mgReadModes() {
			t.Run(mode.name+"/HappyPath", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

				rev, err := svc.GetRevision(ctx, "mrg_1", "mrr_2")
				if err != nil {
					t.Fatalf("GetRevision: %v", err)
				}
				if rev.ID != "mrr_2" || rev.ActiveContinuations == nil || *rev.ActiveContinuations != 7 {
					t.Fatalf("unexpected revision: %+v", rev)
				}
				assertAllScopesReadOnly(t, base)
				if mode.isBatch && (base.batchCalls.Load() != 1 || base.rtts.Load() != 1) {
					t.Fatalf("expected 1 RTT, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
				results[mode.name] = rev
			})

			t.Run(mode.name+"/NotFoundBeatsContinuationsError", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.errsByQuery = map[string]error{"CountActiveModelContinuationsByRevision": errors.New("count boom")}
				st, _ := mode.make(db)
				svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

				_, err := svc.GetRevision(ctx, "mrg_1", "mrr_missing")
				if !isNotFound(err) {
					t.Fatalf("expected NotFound before count error, got %v", err)
				}
			})

			t.Run(mode.name+"/DecodeErrorBeatsContinuationsError", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.routeRevisions[0].StrategySnapshot = []byte("{broken-json")
				db.errsByQuery = map[string]error{"CountActiveModelContinuationsByRevision": errors.New("count boom")}
				st, _ := mode.make(db)
				svc := NewModelRouteGroupService(st, nil, clocktest.New(now))

				_, err := svc.GetRevision(ctx, "mrg_1", "mrr_2")
				if err == nil || !strings.Contains(err.Error(), "decode strategy") {
					t.Fatalf("expected decode strategy error before count error, got %v", err)
				}
			})
		}
		if len(results) == 2 {
			if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
				t.Fatalf("parity mismatch: batch=%+v fallback=%+v", results["WithScopeReadBatch"], results["FallbackWithScope"])
			}
		}
	})
}

func TestModelGatewayAccountAndCatalogReadsBatchParity(t *testing.T) {
	ctx := mgReadTenantCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	t.Run("ListAccounts_And_GetAccount", func(t *testing.T) {
		listRes := map[string]*Page[*GatewayAccount]{}
		getRes := map[string]*GatewayAccount{}
		for _, mode := range mgReadModes() {
			t.Run(mode.name+"/ListAccounts", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				page, err := svc.ListAccounts(ctx, "mgp_1", 1, "")
				if err != nil {
					t.Fatalf("ListAccounts: %v", err)
				}
				if len(page.Items) != 1 || page.NextPageToken == "" || page.Items[0].CredentialLast4 != "4321" {
					t.Fatalf("unexpected accounts page: len=%d next=%q", len(page.Items), page.NextPageToken)
				}
				assertAllScopesReadOnly(t, base)
				if mode.isBatch && (base.batchCalls.Load() != 1 || base.rtts.Load() != 1) {
					t.Fatalf("expected 1 RTT, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
				listRes[mode.name] = page
			})

			t.Run(mode.name+"/ListAccountsProviderNotFoundPriority", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.errsByQuery = map[string]error{"ListModelGatewayAccounts": errors.New("accounts boom")}
				st, _ := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				_, err := svc.ListAccounts(ctx, "mgp_missing", 10, "")
				if !isNotFound(err) {
					t.Fatalf("expected provider NotFound priority, got %v", err)
				}
			})

			t.Run(mode.name+"/GetAccount", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				got, err := svc.GetAccount(ctx, "mgp_1", "mga_1")
				if err != nil {
					t.Fatalf("GetAccount: %v", err)
				}
				if got.ID != "mga_1" || got.CredentialLast4 != "4321" {
					t.Fatalf("unexpected account id=%s", got.ID)
				}
				if mode.isBatch && base.rtts.Load() != 1 {
					t.Fatalf("expected 1 RTT, got %d", base.rtts.Load())
				}
				getRes[mode.name] = got
			})
		}
		if len(listRes) == 2 && !reflect.DeepEqual(listRes["WithScopeReadBatch"], listRes["FallbackWithScope"]) {
			t.Fatalf("ListAccounts parity mismatch")
		}
		if len(getRes) == 2 && !reflect.DeepEqual(getRes["WithScopeReadBatch"], getRes["FallbackWithScope"]) {
			t.Fatalf("GetAccount parity mismatch")
		}
	})

	t.Run("ListCatalogEntries_And_GetCatalogEntry", func(t *testing.T) {
		listRes := map[string]*Page[CatalogEntryView]{}
		getRes := map[string]CatalogEntryView{}
		for _, mode := range mgReadModes() {
			t.Run(mode.name+"/ListCatalogEntries", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				page, err := svc.ListCatalogEntries(ctx, "mgp_1", 1, "")
				if err != nil {
					t.Fatalf("ListCatalogEntries: %v", err)
				}
				if len(page.Items) != 1 || page.NextPageToken == "" {
					t.Fatalf("unexpected catalog page: len=%d next=%q", len(page.Items), page.NextPageToken)
				}
				assertAllScopesReadOnly(t, base)
				if mode.isBatch && (base.batchCalls.Load() != 1 || base.rtts.Load() != 1) {
					t.Fatalf("expected 1 RTT, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
				listRes[mode.name] = page
			})

			t.Run(mode.name+"/ListCatalogProviderNotFoundPriority", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.errsByQuery = map[string]error{"ListModelCatalogEntries": errors.New("catalog boom")}
				st, _ := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				_, err := svc.ListCatalogEntries(ctx, "mgp_missing", 10, "")
				if !isNotFound(err) {
					t.Fatalf("expected provider NotFound priority, got %v", err)
				}
			})

			t.Run(mode.name+"/GetCatalogEntry", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				got, err := svc.GetCatalogEntry(ctx, "mgp_1", "mce_1")
				if err != nil {
					t.Fatalf("GetCatalogEntry: %v", err)
				}
				if got.ID != "mce_1" {
					t.Fatalf("unexpected catalog entry id=%s", got.ID)
				}
				if mode.isBatch && base.rtts.Load() != 1 {
					t.Fatalf("expected 1 RTT, got %d", base.rtts.Load())
				}
				getRes[mode.name] = got
			})
		}
		if len(listRes) == 2 && !reflect.DeepEqual(listRes["WithScopeReadBatch"], listRes["FallbackWithScope"]) {
			t.Fatalf("ListCatalogEntries parity mismatch")
		}
		if len(getRes) == 2 && !reflect.DeepEqual(getRes["WithScopeReadBatch"], getRes["FallbackWithScope"]) {
			t.Fatalf("GetCatalogEntry parity mismatch")
		}
	})
}

func TestModelGatewayProviderReadsBatchParity(t *testing.T) {
	ctx := mgReadTenantCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	t.Run("ListProviders_TwoStageDedupShortCircuitAndMissingRef", func(t *testing.T) {
		results := map[string]*Page[*GatewayProvider]{}
		for _, mode := range mgReadModes() {
			t.Run(mode.name+"/WithDedupedSecrets", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				page, err := svc.ListProviders(ctx, 10, "")
				if err != nil {
					t.Fatalf("ListProviders: %v", err)
				}
				if len(page.Items) != 2 {
					t.Fatalf("expected 2 providers, got %d", len(page.Items))
				}
				if page.Items[0].InferenceKeyLast4 != "1111" || page.Items[0].ManagementKeyLast4 != "2222" {
					t.Fatalf("unexpected last4 on provider 0")
				}
				if page.Items[1].InferenceKeyLast4 != "1111" || page.Items[1].ManagementKeyLast4 != "" {
					t.Fatalf("unexpected last4 on provider 1")
				}
				if !slices.Equal(db.lastSecretIDsBatch, []string{"sec_inf_1", "sec_mgmt_1"}) {
					t.Fatalf("expected deduplicated secret IDs [sec_inf_1 sec_mgmt_1], got %v", db.lastSecretIDsBatch)
				}
				assertAllScopesReadOnly(t, base)
				if mode.isBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
					t.Fatalf("expected 2 batches / 2 RTTs, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
				results[mode.name] = page
			})

			t.Run(mode.name+"/EmptyPageShortCircuits", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.gatewayProviderRows = nil
				db.errsByQuery = map[string]error{"ListModelGatewaySecretLast4ByIDs": errors.New("must not run")}
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				page, err := svc.ListProviders(ctx, 10, "")
				if err != nil {
					t.Fatalf("ListProviders(empty): %v", err)
				}
				if len(page.Items) != 0 {
					t.Fatalf("expected 0 items, got %d", len(page.Items))
				}
				if mode.isBatch && base.rtts.Load() != 1 {
					t.Fatalf("expected 1 RTT short-circuit, got %d", base.rtts.Load())
				}
			})

			t.Run(mode.name+"/NoSecretsShortCircuits", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.gatewayProviderRows = []sqlc.ListModelGatewayProvidersRow{{
					ID:           "mgp_3",
					PluginKey:    domain.GatewayPluginOpenGent,
					ProviderKind: domain.GatewayKindNative,
					Name:         "No Secrets",
					Status:       domain.GatewayStatusActive,
				}}
				db.errsByQuery = map[string]error{"ListModelGatewaySecretLast4ByIDs": errors.New("must not run")}
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				page, err := svc.ListProviders(ctx, 10, "")
				if err != nil {
					t.Fatalf("ListProviders(no secrets): %v", err)
				}
				if len(page.Items) != 1 {
					t.Fatalf("expected 1 item, got %d", len(page.Items))
				}
				if mode.isBatch && base.rtts.Load() != 1 {
					t.Fatalf("expected 1 RTT short-circuit, got %d", base.rtts.Load())
				}
			})

			t.Run(mode.name+"/MissingSecretRefPreserved", func(t *testing.T) {
				db := mgReadBaseFixture()
				delete(db.secretLast4, "sec_mgmt_1")
				st, _ := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				_, err := svc.ListProviders(ctx, 10, "")
				if err == nil || !errors.Is(err, pgx.ErrNoRows) || !strings.Contains(err.Error(), "sec_mgmt_1") {
					t.Fatalf("expected missing secret ref error wrapping ErrNoRows, got %v", err)
				}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("ListProviders parity mismatch")
		}
	})

	t.Run("GetProvider_TwoStagePrecedenceAndShortCircuit", func(t *testing.T) {
		results := map[string]*GatewayProvider{}
		for _, mode := range mgReadModes() {
			t.Run(mode.name+"/BothSecrets", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				got, err := svc.GetProvider(ctx, "mgp_1")
				if err != nil {
					t.Fatalf("GetProvider: %v", err)
				}
				if got.InferenceKeyLast4 != "1111" || got.ManagementKeyLast4 != "2222" {
					t.Fatalf("unexpected provider last4 values")
				}
				if !slices.Equal(db.lastSecretLookups, []string{"sec_inf_1", "sec_mgmt_1"}) {
					t.Fatalf("expected secret lookup order [sec_inf_1 sec_mgmt_1], got %v", db.lastSecretLookups)
				}
				assertAllScopesReadOnly(t, base)
				if mode.isBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
					t.Fatalf("expected 2 batches / 2 RTTs, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
				results[mode.name] = got
			})

			t.Run(mode.name+"/InferenceErrorBeatsManagementError", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.secretErrByID = map[string]error{
					"sec_inf_1":  errors.New("inference lookup failed"),
					"sec_mgmt_1": errors.New("management lookup failed"),
				}
				st, _ := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				_, err := svc.GetProvider(ctx, "mgp_1")
				if err == nil || !strings.Contains(err.Error(), "sec_inf_1") {
					t.Fatalf("expected inference secret error precedence, got %v", err)
				}
			})

			t.Run(mode.name+"/OnlyInferenceSecret", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				got, err := svc.GetProvider(ctx, "mgp_2")
				if err != nil {
					t.Fatalf("GetProvider(only inference): %v", err)
				}
				if got.InferenceKeyLast4 != "1111" || got.ManagementKeyLast4 != "" {
					t.Fatalf("unexpected provider last4 values for mgp_2")
				}
				if !slices.Equal(db.lastSecretLookups, []string{"sec_inf_1"}) {
					t.Fatalf("expected only inference lookup [sec_inf_1], got %v", db.lastSecretLookups)
				}
				if mode.isBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
					t.Fatalf("expected 2 batches / 2 RTTs, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
			})

			t.Run(mode.name+"/OnlyManagementSecret", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.gatewayProviders[1].InferenceSecretID = pgtype.Text{}
				db.gatewayProviders[1].ManagementSecretID = pgtype.Text{String: "sec_mgmt_1", Valid: true}
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				got, err := svc.GetProvider(ctx, "mgp_2")
				if err != nil {
					t.Fatalf("GetProvider(only management): %v", err)
				}
				if got.InferenceKeyLast4 != "" || got.ManagementKeyLast4 != "2222" {
					t.Fatalf("unexpected provider last4 values for management-only provider")
				}
				if !slices.Equal(db.lastSecretLookups, []string{"sec_mgmt_1"}) {
					t.Fatalf("expected only management lookup [sec_mgmt_1], got %v", db.lastSecretLookups)
				}
				if mode.isBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
					t.Fatalf("expected 2 batches / 2 RTTs, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
			})

			t.Run(mode.name+"/NoSecretsShortCircuits", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.errsByQuery = map[string]error{"GetModelGatewaySecretLast4": errors.New("must not run")}
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				got, err := svc.GetProvider(ctx, "mgp_3")
				if err != nil {
					t.Fatalf("GetProvider(no secrets): %v", err)
				}
				if got.ID != "mgp_3" || got.InferenceKeyLast4 != "" || got.ManagementKeyLast4 != "" {
					t.Fatalf("unexpected provider id=%s", got.ID)
				}
				if mode.isBatch && (base.batchCalls.Load() != 1 || base.rtts.Load() != 1) {
					t.Fatalf("expected 1 RTT short-circuit, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
			})

			t.Run(mode.name+"/NotFoundImmediately", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				_, err := svc.GetProvider(ctx, "mgp_missing")
				if !isNotFound(err) {
					t.Fatalf("expected NotFound, got %v", err)
				}
				if mode.isBatch && base.rtts.Load() != 1 {
					t.Fatalf("expected 1 RTT on NotFound, got %d", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("GetProvider parity mismatch")
		}
	})

	t.Run("ValidEmptySecretRefs_ListAndGet", func(t *testing.T) {
		listPresentRes := map[string]*Page[*GatewayProvider]{}
		getPresentRes := map[string]*GatewayProvider{}
		listMissingErr := map[string]string{}
		getMissingErr := map[string]string{}
		listPrecErr := map[string]string{}
		getPrecErr := map[string]string{}

		for _, mode := range mgReadModes() {
			t.Run(mode.name+"/ListProviders_ValidEmptyPresent", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.gatewayProviderRows = []sqlc.ListModelGatewayProvidersRow{{
					ID:                 "mgp_empty_ref",
					PluginKey:          "new_api",
					ProviderKind:       domain.GatewayKindExternal,
					Name:               "Valid Empty Ref",
					Status:             domain.GatewayStatusActive,
					InferenceSecretID:  pgtype.Text{String: "", Valid: true},
					ManagementSecretID: pgtype.Text{String: "sec_mgmt_1", Valid: true},
				}}
				db.secretLast4[""] = "0001"
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				page, err := svc.ListProviders(ctx, 10, "")
				if err != nil {
					t.Fatalf("ListProviders(valid-empty present): %v", err)
				}
				if len(page.Items) != 1 {
					t.Fatalf("expected 1 provider, got %d", len(page.Items))
				}
				if page.Items[0].InferenceKeyLast4 != "0001" || page.Items[0].ManagementKeyLast4 != "2222" {
					t.Fatalf("expected valid-empty secret last4 to be resolved")
				}
				if !slices.Equal(db.lastSecretIDsBatch, []string{"", "sec_mgmt_1"}) {
					t.Fatalf("expected batch secret IDs [\"\" sec_mgmt_1], got %q", db.lastSecretIDsBatch)
				}
				assertAllScopesReadOnly(t, base)
				if mode.isBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
					t.Fatalf("expected 2 batches / 2 RTTs, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
				listPresentRes[mode.name] = page
			})

			t.Run(mode.name+"/ListProviders_ValidEmptyMissingErrNoRows", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.gatewayProviderRows = []sqlc.ListModelGatewayProvidersRow{{
					ID:                "mgp_empty_ref",
					PluginKey:         "new_api",
					ProviderKind:      domain.GatewayKindExternal,
					Name:              "Valid Empty Missing",
					Status:            domain.GatewayStatusActive,
					InferenceSecretID: pgtype.Text{String: "", Valid: true},
				}}
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				_, err := svc.ListProviders(ctx, 10, "")
				if err == nil || !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("expected ErrNoRows for missing valid-empty secret ref, got %v", err)
				}
				if mode.isBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
					t.Fatalf("expected 2 batches / 2 RTTs, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
				listMissingErr[mode.name] = err.Error()
			})

			t.Run(mode.name+"/ListProviders_ValidEmptyInferenceMissingBeatsManagementMissing", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.gatewayProviderRows = []sqlc.ListModelGatewayProvidersRow{{
					ID:                 "mgp_empty_ref",
					PluginKey:          "new_api",
					ProviderKind:       domain.GatewayKindExternal,
					Name:               "Valid Empty Precedence",
					Status:             domain.GatewayStatusActive,
					InferenceSecretID:  pgtype.Text{String: "", Valid: true},
					ManagementSecretID: pgtype.Text{String: "sec_missing_mgmt", Valid: true},
				}}
				st, _ := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				_, err := svc.ListProviders(ctx, 10, "")
				if err == nil || !errors.Is(err, pgx.ErrNoRows) || strings.Contains(err.Error(), "sec_missing_mgmt") {
					t.Fatalf("expected valid-empty inference missing error before management missing error, got %v", err)
				}
				listPrecErr[mode.name] = err.Error()
			})

			t.Run(mode.name+"/GetProvider_ValidEmptyPresent", func(t *testing.T) {
				db := mgReadBaseFixture()
				p := db.gatewayProviders[0]
				p.ID = "mgp_empty_ref"
				p.InferenceSecretID = pgtype.Text{String: "", Valid: true}
				p.ManagementSecretID = pgtype.Text{String: "sec_mgmt_1", Valid: true}
				db.gatewayProviders = append(db.gatewayProviders, p)
				db.secretLast4[""] = "0001"
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				got, err := svc.GetProvider(ctx, "mgp_empty_ref")
				if err != nil {
					t.Fatalf("GetProvider(valid-empty present): %v", err)
				}
				if got.InferenceKeyLast4 != "0001" || got.ManagementKeyLast4 != "2222" {
					t.Fatalf("expected valid-empty secret last4 to be resolved")
				}
				if !slices.Equal(db.lastSecretLookups, []string{"", "sec_mgmt_1"}) {
					t.Fatalf("expected secret lookups [\"\" sec_mgmt_1], got %q", db.lastSecretLookups)
				}
				assertAllScopesReadOnly(t, base)
				if mode.isBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
					t.Fatalf("expected 2 batches / 2 RTTs, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
				getPresentRes[mode.name] = got
			})

			t.Run(mode.name+"/GetProvider_ValidEmptyMissingErrNoRows", func(t *testing.T) {
				db := mgReadBaseFixture()
				p := db.gatewayProviders[2]
				p.ID = "mgp_empty_missing"
				p.InferenceSecretID = pgtype.Text{String: "", Valid: true}
				p.ManagementSecretID = pgtype.Text{}
				db.gatewayProviders = append(db.gatewayProviders, p)
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				_, err := svc.GetProvider(ctx, "mgp_empty_missing")
				if err == nil || !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("expected ErrNoRows for missing valid-empty secret ref, got %v", err)
				}
				if mode.isBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
					t.Fatalf("expected 2 batches / 2 RTTs, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
				getMissingErr[mode.name] = err.Error()
			})

			t.Run(mode.name+"/GetProvider_ValidEmptyInferenceErrorBeatsManagementError", func(t *testing.T) {
				db := mgReadBaseFixture()
				p := db.gatewayProviders[0]
				p.ID = "mgp_empty_prec"
				p.InferenceSecretID = pgtype.Text{String: "", Valid: true}
				p.ManagementSecretID = pgtype.Text{String: "sec_mgmt_1", Valid: true}
				db.gatewayProviders = append(db.gatewayProviders, p)
				db.secretErrByID = map[string]error{
					"":           errors.New("valid-empty inference lookup failed"),
					"sec_mgmt_1": errors.New("management lookup failed"),
				}
				st, _ := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				_, err := svc.GetProvider(ctx, "mgp_empty_prec")
				if err == nil || !strings.Contains(err.Error(), "valid-empty inference lookup failed") {
					t.Fatalf("expected valid-empty inference error precedence, got %v", err)
				}
				getPrecErr[mode.name] = err.Error()
			})
		}

		if len(listPresentRes) == 2 && !reflect.DeepEqual(listPresentRes["WithScopeReadBatch"], listPresentRes["FallbackWithScope"]) {
			t.Fatalf("ListProviders valid-empty present parity mismatch")
		}
		if len(getPresentRes) == 2 && !reflect.DeepEqual(getPresentRes["WithScopeReadBatch"], getPresentRes["FallbackWithScope"]) {
			t.Fatalf("GetProvider valid-empty present parity mismatch")
		}
		if len(listMissingErr) == 2 && listMissingErr["WithScopeReadBatch"] != listMissingErr["FallbackWithScope"] {
			t.Fatalf("ListProviders valid-empty missing error parity mismatch: batch=%q fallback=%q", listMissingErr["WithScopeReadBatch"], listMissingErr["FallbackWithScope"])
		}
		if len(getMissingErr) == 2 && getMissingErr["WithScopeReadBatch"] != getMissingErr["FallbackWithScope"] {
			t.Fatalf("GetProvider valid-empty missing error parity mismatch: batch=%q fallback=%q", getMissingErr["WithScopeReadBatch"], getMissingErr["FallbackWithScope"])
		}
		if len(listPrecErr) == 2 && listPrecErr["WithScopeReadBatch"] != listPrecErr["FallbackWithScope"] {
			t.Fatalf("ListProviders valid-empty precedence error parity mismatch: batch=%q fallback=%q", listPrecErr["WithScopeReadBatch"], listPrecErr["FallbackWithScope"])
		}
		if len(getPrecErr) == 2 && getPrecErr["WithScopeReadBatch"] != getPrecErr["FallbackWithScope"] {
			t.Fatalf("GetProvider valid-empty precedence error parity mismatch: batch=%q fallback=%q", getPrecErr["WithScopeReadBatch"], getPrecErr["FallbackWithScope"])
		}
	})
}

func TestModelGatewayRotationReadsBatchParity(t *testing.T) {
	ctx := mgReadTenantCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	t.Run("GetOperation_And_ListProviderOperations", func(t *testing.T) {
		getRes := map[string]GatewayOperationView{}
		listRes := map[string]*Page[GatewayOperationView]{}
		for _, mode := range mgReadModes() {
			t.Run(mode.name+"/GetOperation", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				got, err := svc.GetOperation(ctx, "op_2")
				if err != nil {
					t.Fatalf("GetOperation: %v", err)
				}
				if got.ID != "op_2" {
					t.Fatalf("unexpected op id=%s", got.ID)
				}
				assertAllScopesReadOnly(t, base)
				if mode.isBatch && base.rtts.Load() != 1 {
					t.Fatalf("expected 1 RTT, got %d", base.rtts.Load())
				}
				getRes[mode.name] = got
			})

			t.Run(mode.name+"/ListProviderOperationsWithCursor", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				page1, err := svc.ListProviderOperations(ctx, "mgp_1", 1, "")
				if err != nil {
					t.Fatalf("ListProviderOperations page1: %v", err)
				}
				if len(page1.Items) != 1 || page1.NextPageToken == "" {
					t.Fatalf("expected 1 item + next token, got len=%d next=%q", len(page1.Items), page1.NextPageToken)
				}
				page2, err := svc.ListProviderOperations(ctx, "mgp_1", 1, page1.NextPageToken)
				if err != nil {
					t.Fatalf("ListProviderOperations page2: %v", err)
				}
				if len(page2.Items) != 1 || page2.Items[0].ID != "op_1" {
					t.Fatalf("expected op_1 on page2, got %+v", page2.Items)
				}
				if !db.lastOpCursorAt.Valid || db.lastOpCursorID != "op_2" {
					t.Fatalf("expected cursor id op_2, got valid=%v id=%q", db.lastOpCursorAt.Valid, db.lastOpCursorID)
				}
				if mode.isBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
					t.Fatalf("expected 1 RTT per page (2 total), got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
				listRes[mode.name] = page2
			})

			t.Run(mode.name+"/ListProviderOperationsProviderErrorPriority", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.errsByQuery = map[string]error{"ListModelGatewayProviderOperations": errors.New("ops boom")}
				st, _ := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				_, err := svc.ListProviderOperations(ctx, "mgp_missing", 10, "")
				if !isNotFound(err) {
					t.Fatalf("expected provider NotFound priority, got %v", err)
				}
			})
		}
		if len(getRes) == 2 && !reflect.DeepEqual(getRes["WithScopeReadBatch"], getRes["FallbackWithScope"]) {
			t.Fatalf("GetOperation parity mismatch")
		}
		if len(listRes) == 2 && !reflect.DeepEqual(listRes["WithScopeReadBatch"], listRes["FallbackWithScope"]) {
			t.Fatalf("ListProviderOperations parity mismatch")
		}
	})
}

func TestModelVirtualKeyReadsBatchParity(t *testing.T) {
	now := time.Date(2026, 12, 26, 15, 30, 0, 0, time.UTC)
	wantDayStart, wantMonthStart := utcBudgetWindowStarts(now)
	memberCtx := mgReadTenantCtx("tnt_1", "usr_member", authz.Member, false)
	adminCtx := mgReadTenantCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	t.Run("ListMine_SelfUserEnforcementUsageZeroFillAndShortCircuit", func(t *testing.T) {
		results := map[string]*ModelVirtualKeyPage{}
		for _, mode := range mgReadModes() {
			t.Run(mode.name+"/NonEmpty", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelVirtualKeyService(st, nil, clocktest.New(now), true, "https://example.invalid")

				page, err := svc.ListMine(memberCtx, 10, "")
				if err != nil {
					t.Fatalf("ListMine: %v", err)
				}
				if !db.lastVKListUserFilter.Valid || db.lastVKListUserFilter.String != "usr_member" {
					t.Fatalf("expected self UserID filter usr_member, got %+v", db.lastVKListUserFilter)
				}
				if len(page.Items) != 2 {
					t.Fatalf("expected 2 member keys (excluding usr_other), got %d", len(page.Items))
				}
				if page.Items[0].UsageUSDDaily == nil || *page.Items[0].UsageUSDDaily != 1.25 {
					t.Fatalf("expected usage 1.25 on mvk_1")
				}
				if page.Items[1].UsageUSDDaily == nil || *page.Items[1].UsageUSDDaily != 0 ||
					page.Items[1].UsageUSDMonthly == nil || *page.Items[1].UsageUSDMonthly != 0 ||
					page.Items[1].UsageTokensDaily == nil || *page.Items[1].UsageTokensDaily != 0 {
					t.Fatalf("expected non-nil zero-value usage pointers on mvk_2")
				}
				if !db.lastVKUsageDayStart.Time.Equal(wantDayStart.Time) || !db.lastVKUsageMonth.Time.Equal(wantMonthStart.Time) {
					t.Fatalf("UTC budget window mismatch: day=%v month=%v", db.lastVKUsageDayStart.Time, db.lastVKUsageMonth.Time)
				}
				assertAllScopesReadOnly(t, base)
				if mode.isBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
					t.Fatalf("expected 2 batches / 2 RTTs, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
				results[mode.name] = page
			})

			t.Run(mode.name+"/EmptyShortCircuits", func(t *testing.T) {
				db := mgReadBaseFixture()
				db.virtualKeys = nil
				db.errsByQuery = map[string]error{"ListVirtualKeysLLMUsageBudgetWindows": errors.New("must not run")}
				st, base := mode.make(db)
				svc := NewModelVirtualKeyService(st, nil, clocktest.New(now), true, "https://example.invalid")

				page, err := svc.ListMine(memberCtx, 10, "")
				if err != nil {
					t.Fatalf("ListMine(empty): %v", err)
				}
				if len(page.Items) != 0 || !page.Policy.Enabled {
					t.Fatalf("expected empty items with loaded policy, got len=%d enabled=%v", len(page.Items), page.Policy.Enabled)
				}
				if mode.isBatch && (base.batchCalls.Load() != 1 || base.rtts.Load() != 1) {
					t.Fatalf("expected 1 RTT short-circuit, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
				}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("ListMine parity mismatch")
		}
	})

	t.Run("ListTenant_AdminAuthzAndFilter", func(t *testing.T) {
		results := map[string]*ModelVirtualKeyPage{}
		for _, mode := range mgReadModes() {
			t.Run(mode.name+"/AdminAllowed", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelVirtualKeyService(st, nil, clocktest.New(now), true, "https://example.invalid")

				page, err := svc.ListTenant(adminCtx, ModelVirtualKeyFilter{ProjectID: "prj_2"}, 10, "")
				if err != nil {
					t.Fatalf("ListTenant: %v", err)
				}
				if len(page.Items) != 1 || page.Items[0].ID != "mvk_3" {
					t.Fatalf("expected only mvk_3 for prj_2, got len=%d", len(page.Items))
				}
				assertAllScopesReadOnly(t, base)
				results[mode.name] = page
			})

			t.Run(mode.name+"/MemberRejectedBeforeDB", func(t *testing.T) {
				db := mgReadBaseFixture()
				st, base := mode.make(db)
				svc := NewModelVirtualKeyService(st, nil, clocktest.New(now), true, "https://example.invalid")

				_, err := svc.ListTenant(memberCtx, ModelVirtualKeyFilter{}, 10, "")
				var e *errs.Error
				if !errors.As(err, &e) || e.Code != errs.CodePermissionDenied {
					t.Fatalf("expected PermissionDenied, got %v", err)
				}
				if base.rtts.Load() != 0 {
					t.Fatalf("expected 0 RTTs on authz failure, got %d", base.rtts.Load())
				}
			})
		}
		if len(results) == 2 && !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("ListTenant parity mismatch")
		}
	})
}

func TestModelGatewayPolicyReadsBatchParity(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ctx := mgReadTenantCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
	validPolicyID := "mgpol_01j90000000000000000000001"

	listRes := map[string]*Page[*domain.ModelGatewayPolicy]{}
	getRes := map[string]*domain.ModelGatewayPolicy{}
	for _, mode := range mgReadModes() {
		t.Run(mode.name+"/ListAndPagination", func(t *testing.T) {
			db := mgReadBaseFixture()
			st, base := mode.make(db)
			svc := NewModelGatewayPolicyService(st, nil, clocktest.New(now))

			page1, err := svc.List(ctx, 1, "")
			if err != nil {
				t.Fatalf("List page1: %v", err)
			}
			if len(page1.Items) != 1 || page1.NextPageToken == "" {
				t.Fatalf("expected 1 policy + next token, got len=%d next=%q", len(page1.Items), page1.NextPageToken)
			}
			page2, err := svc.List(ctx, 1, page1.NextPageToken)
			if err != nil {
				t.Fatalf("List page2: %v", err)
			}
			if len(page2.Items) != 1 || page2.Items[0].Priority != 20 {
				t.Fatalf("expected priority 20 policy on page2, got %+v", page2.Items)
			}
			assertAllScopesReadOnly(t, base)
			if mode.isBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
				t.Fatalf("expected 2 RTTs across 2 pages, got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
			}
			listRes[mode.name] = page2
		})

		t.Run(mode.name+"/PreAuthValidation", func(t *testing.T) {
			db := mgReadBaseFixture()
			st, base := mode.make(db)
			svc := NewModelGatewayPolicyService(st, nil, clocktest.New(now))

			if _, err := svc.List(context.Background(), 10, "not-valid-base64"); err == nil {
				t.Fatalf("expected invalid page_token error before auth")
			}
			if _, err := svc.Get(context.Background(), "bad-id"); !isNotFound(err) {
				t.Fatalf("expected NotFound for invalid policy ID before auth, got %v", err)
			}
			if base.rtts.Load() != 0 {
				t.Fatalf("expected 0 RTTs for pre-auth validation, got %d", base.rtts.Load())
			}
		})

		t.Run(mode.name+"/GetAndDecodeError", func(t *testing.T) {
			db := mgReadBaseFixture()
			st, base := mode.make(db)
			svc := NewModelGatewayPolicyService(st, nil, clocktest.New(now))

			got, err := svc.Get(ctx, validPolicyID)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if got.ID != validPolicyID {
				t.Fatalf("unexpected policy id=%s", got.ID)
			}
			if mode.isBatch && base.rtts.Load() != 1 {
				t.Fatalf("expected 1 RTT, got %d", base.rtts.Load())
			}
			getRes[mode.name] = got

			db.gatewayPolicies[0].Actions = []byte("{broken")
			if _, err := svc.Get(ctx, validPolicyID); err == nil || !strings.Contains(err.Error(), "decode actions") {
				t.Fatalf("expected decode actions error, got %v", err)
			}
		})
	}
	if len(listRes) == 2 && !reflect.DeepEqual(listRes["WithScopeReadBatch"], listRes["FallbackWithScope"]) {
		t.Fatalf("Policy.List parity mismatch")
	}
	if len(getRes) == 2 && !reflect.DeepEqual(getRes["WithScopeReadBatch"], getRes["FallbackWithScope"]) {
		t.Fatalf("Policy.Get parity mismatch")
	}
}

func TestModelGatewayPluginReadsBatchParity(t *testing.T) {
	tenantCtx := mgReadTenantCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
	superCtx := mgReadPlatformCtx("usr_super", true)
	nonSuperCtx := mgReadPlatformCtx("usr_regular", false)

	tenantRes := map[string][]TenantGatewayPlugin{}
	platformRes := map[string][]PlatformGatewayPlugin{}
	for _, mode := range mgReadModes() {
		t.Run(mode.name+"/ListTenantPlugins", func(t *testing.T) {
			db := mgReadBaseFixture()
			st, base := mode.make(db)
			svc := NewModelGatewayPluginService(st, nil, mgReadCatalogEntries())

			got, err := svc.ListTenantPlugins(tenantCtx)
			if err != nil {
				t.Fatalf("ListTenantPlugins: %v", err)
			}
			if len(got) != 1 || got[0].ID != "plg_1" {
				t.Fatalf("unexpected tenant plugins: %+v", got)
			}
			assertAllScopesReadOnly(t, base)
			if mode.isBatch && base.rtts.Load() != 1 {
				t.Fatalf("expected 1 RTT, got %d", base.rtts.Load())
			}
			tenantRes[mode.name] = got
		})

		t.Run(mode.name+"/ListPlatformPluginsScopeAndAuthz", func(t *testing.T) {
			db := mgReadBaseFixture()
			st, base := mode.make(db)
			svc := NewModelGatewayPluginService(st, nil, mgReadCatalogEntries())

			if _, err := svc.ListPlatformPlugins(nonSuperCtx); err == nil {
				t.Fatalf("expected non-superadmin rejection")
			}
			if base.rtts.Load() != 0 {
				t.Fatalf("expected 0 RTTs for rejected platform caller, got %d", base.rtts.Load())
			}

			got, err := svc.ListPlatformPlugins(superCtx)
			if err != nil {
				t.Fatalf("ListPlatformPlugins: %v", err)
			}
			if len(got) != 1 || got[0].ID != "plg_1" {
				t.Fatalf("unexpected platform plugins: %+v", got)
			}
			scopes := base.scopesUsed()
			if len(scopes) != 1 || !scopes[0].Platform || scopes[0].UserID != "usr_super" || !scopes[0].ReadOnly {
				t.Fatalf("expected Platform=true UserID=usr_super ReadOnly=true, got %+v", scopes)
			}
			if mode.isBatch && base.rtts.Load() != 1 {
				t.Fatalf("expected 1 RTT, got %d", base.rtts.Load())
			}
			platformRes[mode.name] = got
		})
	}
	if len(tenantRes) == 2 && !reflect.DeepEqual(tenantRes["WithScopeReadBatch"], tenantRes["FallbackWithScope"]) {
		t.Fatalf("ListTenantPlugins parity mismatch")
	}
	if len(platformRes) == 2 && !reflect.DeepEqual(platformRes["WithScopeReadBatch"], platformRes["FallbackWithScope"]) {
		t.Fatalf("ListPlatformPlugins parity mismatch")
	}
}

func TestModelProviderReadsBatchParity(t *testing.T) {
	ctx := mgReadTenantCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)
	memberCtx := mgReadTenantCtx("tnt_1", "usr_member", authz.Member, false)

	listRes := map[string][]*ModelProvider{}
	getRes := map[string]*ModelProvider{}
	for _, mode := range mgReadModes() {
		t.Run(mode.name+"/ListAndGet", func(t *testing.T) {
			db := mgReadBaseFixture()
			st, base := mode.make(db)
			svc := NewModelProviderService(st, nil, nil)

			if _, err := svc.List(memberCtx); err == nil {
				t.Fatalf("expected member rejection for ModelProviderManage")
			}
			if base.rtts.Load() != 0 {
				t.Fatalf("expected 0 RTTs on authz failure, got %d", base.rtts.Load())
			}

			list, err := svc.List(ctx)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if len(list) != 1 || list[0].KeyLast4 != "6789" {
				t.Fatalf("unexpected model providers list len=%d", len(list))
			}
			got, err := svc.Get(ctx, "mp_1")
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if got.ID != "mp_1" || got.KeyLast4 != "6789" {
				t.Fatalf("unexpected model provider id=%s", got.ID)
			}
			assertAllScopesReadOnly(t, base)
			if mode.isBatch && (base.batchCalls.Load() != 2 || base.rtts.Load() != 2) {
				t.Fatalf("expected 1 RTT each (2 total), got batch=%d rtts=%d", base.batchCalls.Load(), base.rtts.Load())
			}
			listRes[mode.name] = list
			getRes[mode.name] = got
		})

		t.Run(mode.name+"/NotFoundAndDecodeError", func(t *testing.T) {
			db := mgReadBaseFixture()
			st, _ := mode.make(db)
			svc := NewModelProviderService(st, nil, nil)

			if _, err := svc.Get(ctx, "mp_missing"); !isNotFound(err) {
				t.Fatalf("expected NotFound, got %v", err)
			}
			db.legacyModelProviders[0].Models = []byte("{broken")
			if _, err := svc.Get(ctx, "mp_1"); err == nil || !strings.Contains(err.Error(), "decode models") {
				t.Fatalf("expected decode models error, got %v", err)
			}
		})
	}
	if len(listRes) == 2 && !reflect.DeepEqual(listRes["WithScopeReadBatch"], listRes["FallbackWithScope"]) {
		t.Fatalf("ModelProvider.List parity mismatch")
	}
	if len(getRes) == 2 && !reflect.DeepEqual(getRes["WithScopeReadBatch"], getRes["FallbackWithScope"]) {
		t.Fatalf("ModelProvider.Get parity mismatch")
	}
}

func assertAllScopesReadOnlyRepeatableRead(t *testing.T, base *mgReadBaseStore, wantTenantID, wantUserID string) {
	t.Helper()
	scopes := base.scopesUsed()
	if len(scopes) == 0 {
		t.Fatalf("expected at least 1 scope recorded")
	}
	for i, sc := range scopes {
		if !sc.ReadOnly || !sc.RepeatableRead || sc.Platform || sc.TenantID != wantTenantID || sc.UserID != wantUserID {
			t.Fatalf("scope[%d] = %+v, want ReadOnly=true RepeatableRead=true Platform=false TenantID=%q UserID=%q",
				i, sc, wantTenantID, wantUserID)
		}
	}
}

func legacyGetModelSync(ctx context.Context, s *ModelGatewayService, id string) (*ModelSyncView, error) {
	var out *ModelSyncView
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, id, false)
		if err != nil {
			return err
		}
		rows, err := q.ListModelCatalogEntriesForSyncRead(ctx, sqlc.ListModelCatalogEntriesForSyncReadParams{TenantID: tenantID, ProviderID: id})
		if err != nil {
			return err
		}
		cat := make([]string, 0, len(rows))
		entries := make([]SyncDisabledEntry, 0, len(rows))
		missing := map[string]bool{}
		for _, r := range rows {
			cat = append(cat, r.BackendModel)
			entries = append(entries, SyncDisabledEntry{ID: r.ID, BackendModel: r.BackendModel, ModelSlug: r.ModelSlug})
			if !r.Enabled && r.DisabledReason == domain.CatalogDisabledUpstreamMissing {
				missing[r.ID] = true
			}
		}
		out = modelSyncView(p, cat)
		out.Reappeared = reappearedEntries(syncModels(p), entries, missing)
		return nil
	})
	return out, err
}

func legacyProviderCapabilities(ctx context.Context, s *ModelGatewayService, id string) (*ProviderCapabilities, error) {
	var out ProviderCapabilities
	err := s.manage(ctx, func(q *sqlc.Queries, tenantID, _ string) error {
		p, err := loadGatewayProvider(ctx, q, tenantID, id, false)
		if err != nil {
			return err
		}
		out, err = s.connectionCapabilities(ctx, q, tenantID, p)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func legacyListProviderPluginCatalog(ctx context.Context, s *ModelGatewayProviderPluginService, query string) (ProviderPluginCatalogResponse, error) {
	var resp ProviderPluginCatalogResponse
	var installedBySpec map[string]string
	var platSettings domain.ModelGatewaySettings
	var tenantSwitches domain.ModelGatewayD129Switches
	err := withGatewayAction(ctx, s.store, authz.ModelGatewayManage, func(q *sqlc.Queries, tenantID, _ string) error {
		plat, err := modelGatewaySettings(ctx, q)
		if err != nil {
			return err
		}
		pol, err := loadSecurityPolicy(ctx, q, tenantID)
		if err != nil {
			return err
		}
		resp.D129Platform = plat.AllowProviderPlugins
		resp.D129Tenant = pol.ModelGatewayProviderPlugins
		resp.D129Effective = plat.AllowProviderPlugins && pol.ModelGatewayProviderPlugins
		platSettings = plat
		tenantSwitches = pol.ModelGatewayD129Switches
		rows, err := q.ListTenantProviderPlugins(ctx, tenantID)
		if err != nil {
			return err
		}
		installedBySpec = make(map[string]string, len(rows))
		for _, r := range rows {
			installedBySpec[r.Spec] = r.ID
		}
		return nil
	})
	if err != nil {
		return ProviderPluginCatalogResponse{}, fmt.Errorf("provider plugin catalog: %w", err)
	}
	items, remote := s.catalog.List(ctx, query)
	filtered := make([]domain.MagpiePluginCatalogEntry, 0, len(items))
	for _, it := range items {
		evalPlat := platSettings
		evalPlat.AllowProviderPlugins = true
		evalTen := tenantSwitches
		evalTen.ModelGatewayProviderPlugins = true
		it.Allowed = domain.EvaluateProviderPluginSpecAdmission(it.Spec, evalPlat, evalTen).Allowed
		if id, ok := installedBySpec[it.Spec]; ok {
			it.Installed = true
			it.PluginID = id
		}
		if domain.IsUnapprovedSubscriptionPluginSpec(it.Spec) && !it.Allowed && !it.Installed {
			continue
		}
		filtered = append(filtered, it)
	}
	resp.Items = filtered
	resp.RemoteLoaded = remote
	return resp, nil
}

func mgModelSyncFixture() *mgReadFakeDB {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	db := mgReadBaseFixture()
	upstreamJSON, _ := json.Marshal([]modelgateway.UpstreamModel{
		{ID: "gpt-4o", DisplayName: "GPT-4o"},
		{ID: "gpt-5", DisplayName: "GPT-5"},
		{ID: "claude-reappeared", DisplayName: "Claude Reappeared"},
		{ID: "claude-manual-disabled", DisplayName: "Claude Manual"},
	})
	db.gatewayProviders[0].ModelSync = "manual"
	db.gatewayProviders[0].AutoDisableMissing = true
	db.gatewayProviders[0].DisableOnEmptyList = false
	db.gatewayProviders[0].NotifyEmail = true
	db.gatewayProviders[0].LastSyncedAt = mgReadTS(now.Add(-15 * time.Minute))
	db.gatewayProviders[0].LastSyncResult = domain.ModelSyncResultOK
	db.gatewayProviders[0].LastSyncModelsAt = mgReadTS(now.Add(-15 * time.Minute))
	db.gatewayProviders[0].LastSyncModels = upstreamJSON
	db.gatewayProviders[0].LastSyncTruncated = true

	db.catalogEntries = append(db.catalogEntries,
		sqlc.ModelCatalogEntry{
			ID:             "mce_3",
			TenantID:       "tnt_1",
			ProviderID:     "mgp_1",
			BackendModel:   "claude-reappeared",
			ModelSlug:      "claude-reappeared",
			Enabled:        false,
			DisabledReason: domain.CatalogDisabledUpstreamMissing,
			CreatedAt:      mgReadTS(now.Add(-45 * time.Minute)),
			UpdatedAt:      mgReadTS(now),
		},
		sqlc.ModelCatalogEntry{
			ID:             "mce_4",
			TenantID:       "tnt_1",
			ProviderID:     "mgp_1",
			BackendModel:   "claude-manual-disabled",
			ModelSlug:      "claude-manual-disabled",
			Enabled:        false,
			DisabledReason: "",
			CreatedAt:      mgReadTS(now.Add(-30 * time.Minute)),
			UpdatedAt:      mgReadTS(now),
		},
		sqlc.ModelCatalogEntry{
			ID:             "mce_5",
			TenantID:       "tnt_1",
			ProviderID:     "mgp_1",
			BackendModel:   "gemini-still-missing",
			ModelSlug:      "gemini-still-missing",
			Enabled:        false,
			DisabledReason: domain.CatalogDisabledUpstreamMissing,
			CreatedAt:      mgReadTS(now.Add(-20 * time.Minute)),
			UpdatedAt:      mgReadTS(now),
		},
	)
	return db
}

func mgCapabilitiesFixture() (*mgReadFakeDB, []catalog.Entry) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	db := mgReadBaseFixture()
	db.gatewayProviders[0].PluginVersion = "1.0.0"
	db.gatewayProviders[0].ManagementScope = domain.GatewayManagementScopeDedicated
	db.gatewayProviders[0].ManagementResult = domain.GatewayManagementProbeOK
	db.gatewayProviders[0].DedicatedAttestedAt = mgReadTS(now.Add(-10 * time.Minute))
	db.gatewayProviders[0].ManagementGrants = []string{modelgateway.GrantTokenIssue}
	db.gatewayProviders[0].InferenceHostKey = pgtype.Text{String: domain.BackendHostKey("https://ext.example.invalid/v1"), Valid: true}

	db.tenantPluginStates = []sqlc.ListTenantModelGatewayPluginStatesRow{
		{
			PluginKey:                "new_api",
			PlatformStatus:           domain.GatewayPluginAllowed,
			TenantDefaultStatus:      domain.GatewayPluginEnabled,
			AllowDedicatedManagement: true,
			TenantStatus:             pgtype.Text{String: domain.GatewayPluginEnabled, Valid: true},
		},
		{
			PluginKey:                domain.GatewayPluginOpenGent,
			PlatformStatus:           domain.GatewayPluginAllowed,
			TenantDefaultStatus:      domain.GatewayPluginEnabled,
			AllowDedicatedManagement: false,
			TenantStatus:             pgtype.Text{String: domain.GatewayPluginEnabled, Valid: true},
		},
	}

	entries := []catalog.Entry{
		{
			Manifest: modelgateway.Manifest{
				PluginKey:    "new_api",
				Version:      "2.1.0",
				Kind:         modelgateway.KindExternalConnector,
				Capabilities: []string{modelgateway.CapabilityInference, modelgateway.CapabilityHealth, modelgateway.CapabilityModels, modelgateway.CapabilityQuotaRead, modelgateway.CapabilityUsageRead, modelgateway.CapabilityTokensIssue},
				CapabilityTiers: map[string]modelgateway.ManagementTier{
					modelgateway.CapabilityQuotaRead:   modelgateway.TierSelf,
					modelgateway.CapabilityUsageRead:   modelgateway.TierSelf,
					modelgateway.CapabilityTokensIssue: modelgateway.TierDedicated,
				},
			},
			Compatibility: catalog.Compatibility{
				PluginKey:            "new_api",
				VerifiedCapabilities: []string{modelgateway.CapabilityInference, modelgateway.CapabilityHealth, modelgateway.CapabilityModels, modelgateway.CapabilityQuotaRead, modelgateway.CapabilityUsageRead, modelgateway.CapabilityTokensIssue},
			},
			Integrity: catalog.IntegrityVerified,
		},
		{
			Manifest: modelgateway.Manifest{
				PluginKey:    domain.GatewayPluginOpenGent,
				Version:      "1.4.0",
				Kind:         modelgateway.KindNative,
				Capabilities: []string{modelgateway.CapabilityInference, modelgateway.CapabilityHealth, modelgateway.CapabilityModels},
			},
			Compatibility: catalog.Compatibility{
				PluginKey:            domain.GatewayPluginOpenGent,
				VerifiedCapabilities: []string{modelgateway.CapabilityInference, modelgateway.CapabilityHealth, modelgateway.CapabilityModels},
			},
			Integrity: catalog.IntegrityVerified,
		},
	}
	return db, entries
}

func TestModelGatewayGetModelSyncReadBatchParity(t *testing.T) {
	adminCtx := mgReadTenantCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	t.Run("HappyPath_ParityAndRTTs", func(t *testing.T) {
		legacyDB := mgModelSyncFixture()
		legacyStore := &mgReadFallbackStore{mgReadBaseStore: mgReadBaseStore{db: legacyDB}}
		legacySvc := NewModelGatewayService(legacyStore, nil, nil)
		legacyOut, err := legacyGetModelSync(adminCtx, legacySvc, "mgp_1")
		if err != nil {
			t.Fatalf("legacyGetModelSync: %v", err)
		}
		if legacyStore.rtts.Load() != 4 || legacyStore.readWriteTxs.Load() != 1 || legacyStore.readOnlyTxs.Load() != 0 {
			t.Fatalf("legacy baseline expected 4 RW RTTs, got rtts=%d rw=%d ro=%d",
				legacyStore.rtts.Load(), legacyStore.readWriteTxs.Load(), legacyStore.readOnlyTxs.Load())
		}

		results := map[string]*ModelSyncView{}
		for _, mode := range mgReadModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := mgModelSyncFixture()
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				got, err := svc.GetModelSync(adminCtx, "mgp_1")
				if err != nil {
					t.Fatalf("GetModelSync: %v", err)
				}
				if got.ModelSync != "manual" || !got.AutoDisableMissing || !got.NotifyEmail || !got.Truncated || got.Result != domain.ModelSyncResultOK {
					t.Fatalf("unexpected sync metadata: %+v", got)
				}
				if len(got.Addable) != 1 || got.Addable[0].ID != "gpt-5" {
					t.Fatalf("expected single addable model gpt-5, got %+v", got.Addable)
				}
				if len(got.Reappeared) != 1 || got.Reappeared[0].ID != "mce_3" || got.Reappeared[0].BackendModel != "claude-reappeared" {
					t.Fatalf("expected single reappeared entry mce_3, got %+v", got.Reappeared)
				}
				wantOrder := []string{"GetModelGatewayProvider", "ListModelCatalogEntriesForSyncRead"}
				if gotOrder := db.snapshotQueryOrder(); !slices.Equal(gotOrder, wantOrder) {
					t.Fatalf("query order=%v want %v", gotOrder, wantOrder)
				}
				assertAllScopesReadOnlyRepeatableRead(t, base, "tnt_1", "usr_admin")
				if base.readOnlyTxs.Load() != 1 || base.readWriteTxs.Load() != 0 {
					t.Fatalf("expected 1 RO tx / 0 RW tx, got ro=%d rw=%d", base.readOnlyTxs.Load(), base.readWriteTxs.Load())
				}
				if mode.isBatch {
					if base.batchCalls.Load() != 1 || base.rtts.Load() != 1 || db.queries.Load() != 2 {
						t.Fatalf("expected 1 batch / 1 RTT / 2 queries, got batch=%d rtts=%d queries=%d",
							base.batchCalls.Load(), base.rtts.Load(), db.queries.Load())
					}
				} else if base.withScopeCalls.Load() != 1 || base.rtts.Load() != 4 || db.queries.Load() != 2 {
					t.Fatalf("expected 1 WithScope / 4 RTTs / 2 queries, got calls=%d rtts=%d queries=%d",
						base.withScopeCalls.Load(), base.rtts.Load(), db.queries.Load())
				}
				if !reflect.DeepEqual(got, legacyOut) {
					t.Fatalf("DTO mismatch vs legacy:\n got=%+v\nwant=%+v", got, legacyOut)
				}
				results[mode.name] = got
			})
		}
		if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("dual-mode DTO parity mismatch: batch=%+v fallback=%+v",
				results["WithScopeReadBatch"], results["FallbackWithScope"])
		}
	})

	t.Run("EmptyCatalogAndEmptySyncModels", func(t *testing.T) {
		results := map[string]*ModelSyncView{}
		for _, mode := range mgReadModes() {
			t.Run(mode.name, func(t *testing.T) {
				db := mgReadBaseFixture()
				db.catalogEntries = nil
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				got, err := svc.GetModelSync(adminCtx, "mgp_2")
				if err != nil {
					t.Fatalf("GetModelSync(empty): %v", err)
				}
				if got.Addable == nil || len(got.Addable) != 0 || len(got.Reappeared) != 0 {
					t.Fatalf("unexpected empty sync view: %+v", got)
				}
				assertAllScopesReadOnlyRepeatableRead(t, base, "tnt_1", "usr_admin")
				if mode.isBatch && base.rtts.Load() != 1 {
					t.Fatalf("expected 1 RTT, got %d", base.rtts.Load())
				}
				results[mode.name] = got
			})
		}
		if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
			t.Fatalf("empty sync parity mismatch")
		}
	})

	t.Run("AuthBeforeDB", func(t *testing.T) {
		cases := []struct {
			name string
			ctx  context.Context
			code errs.Code
		}{
			{name: "member", ctx: mgReadTenantCtx("tnt_1", "usr_member", authz.Member, false), code: errs.CodePermissionDenied},
			{name: "outsider", ctx: mgReadTenantCtx("tnt_1", "usr_out", "", false), code: errs.CodeNotFound},
			{name: "missing_scope", ctx: context.Background(), code: errs.CodeInternal},
		}
		for _, tc := range cases {
			for _, mode := range mgReadModes() {
				t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
					db := mgModelSyncFixture()
					st, base := mode.make(db)
					svc := NewModelGatewayService(st, nil, nil)

					got, err := svc.GetModelSync(tc.ctx, "mgp_1")
					if got != nil {
						t.Fatalf("expected nil result on auth failure, got %+v", got)
					}
					if errs.From(err).Code != tc.code {
						t.Fatalf("expected %s, got %v", tc.code, err)
					}
					if db.queries.Load() != 0 || base.rtts.Load() != 0 || base.txs.Load() != 0 {
						t.Fatalf("expected 0 DB queries / 0 RTTs on auth failure, got queries=%d rtts=%d txs=%d",
							db.queries.Load(), base.rtts.Load(), base.txs.Load())
					}
				})
			}
		}
	})

	t.Run("MissingProviderNotFoundPrecedenceAndDBErrors", func(t *testing.T) {
		for _, mode := range mgReadModes() {
			t.Run(mode.name+"/MissingProviderBeatsCatalogError", func(t *testing.T) {
				db := mgModelSyncFixture()
				db.errsByQuery = map[string]error{"ListModelCatalogEntriesForSyncRead": errors.New("sync catalog boom")}
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				got, err := svc.GetModelSync(adminCtx, "mgp_missing")
				if got != nil {
					t.Fatalf("expected nil result, got %+v", got)
				}
				if !isNotFound(err) || !strings.Contains(err.Error(), "model gateway provider") || strings.Contains(err.Error(), "sync catalog boom") {
					t.Fatalf("expected NotFound(model gateway provider) before catalog error, got %v", err)
				}
				assertAllScopesReadOnlyRepeatableRead(t, base, "tnt_1", "usr_admin")
				if mode.isBatch {
					if base.rtts.Load() != 1 {
						t.Fatalf("expected 1 RTT in batch mode, got %d", base.rtts.Load())
					}
					if base.dispatchedQueries.Load() != 2 {
						t.Fatalf("expected 2 dispatched SQL queries in batch mode, got %d", base.dispatchedQueries.Load())
					}
					if db.queries.Load() != 1 {
						t.Fatalf("expected 1 replayed query before step-0 NotFound, got %d", db.queries.Load())
					}
					dispatched := base.snapshotBatchDispatchedSQL()
					if len(dispatched) != 2 ||
						!strings.Contains(dispatched[0], "name: GetModelGatewayProvider :one") ||
						!strings.Contains(dispatched[1], "name: ListModelCatalogEntriesForSyncRead :many") {
						t.Fatalf("unexpected dispatched batch SQL: %q", dispatched)
					}
				} else {
					if base.rtts.Load() != 3 {
						t.Fatalf("expected 3 RTTs in fallback mode on missing provider, got %d", base.rtts.Load())
					}
					if base.dispatchedQueries.Load() != 1 || db.queries.Load() != 1 {
						t.Fatalf("expected fallback short-circuit after 1 query, got dispatched=%d replayed=%d",
							base.dispatchedQueries.Load(), db.queries.Load())
					}
					if gotOrder := db.snapshotQueryOrder(); !slices.Equal(gotOrder, []string{"GetModelGatewayProvider"}) {
						t.Fatalf("expected fallback query order [GetModelGatewayProvider], got %v", gotOrder)
					}
				}
			})

			t.Run(mode.name+"/ProviderDBErrorBeatsCatalogError", func(t *testing.T) {
				db := mgModelSyncFixture()
				db.errsByQuery = map[string]error{
					"GetModelGatewayProvider":            errors.New("provider db boom"),
					"ListModelCatalogEntriesForSyncRead": errors.New("sync catalog boom"),
				}
				st, _ := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				got, err := svc.GetModelSync(adminCtx, "mgp_1")
				if got != nil {
					t.Fatalf("expected nil result, got %+v", got)
				}
				if err == nil || !strings.Contains(err.Error(), "provider db boom") || strings.Contains(err.Error(), "sync catalog boom") {
					t.Fatalf("expected provider DB error precedence, got %v", err)
				}
			})

			t.Run(mode.name+"/CatalogDBErrorPropagated", func(t *testing.T) {
				db := mgModelSyncFixture()
				db.errsByQuery = map[string]error{"ListModelCatalogEntriesForSyncRead": errors.New("sync catalog boom")}
				st, _ := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil)

				got, err := svc.GetModelSync(adminCtx, "mgp_1")
				if got != nil {
					t.Fatalf("expected nil result, got %+v", got)
				}
				if err == nil || !strings.Contains(err.Error(), "sync catalog boom") {
					t.Fatalf("expected catalog DB error propagation, got %v", err)
				}
			})
		}
	})
}

func TestModelGatewayProviderCapabilitiesReadBatchParity(t *testing.T) {
	adminCtx := mgReadTenantCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	t.Run("HappyPath_ExternalDedicatedNativeAndBundledParity", func(t *testing.T) {
		for _, tc := range []struct {
			name          string
			providerID    string
			failedPlugins []string
			bundledURLs   []string
			wantTiers     []string
		}{
			{
				name:       "external_dedicated",
				providerID: "mgp_1",
				wantTiers:  []string{domain.GatewayTierInference, domain.GatewayTierSelf, domain.GatewayTierDedicated},
			},
			{
				name:        "external_bundled_downgrades_dedicated",
				providerID:  "mgp_1",
				bundledURLs: []string{"https://ext.example.invalid/v1"},
				wantTiers:   []string{domain.GatewayTierInference},
			},
			{
				name:          "external_failed_plugin_integrity",
				providerID:    "mgp_1",
				failedPlugins: []string{"new_api"},
				wantTiers:     []string{domain.GatewayTierInference, domain.GatewayTierSelf, domain.GatewayTierDedicated},
			},
			{
				name:       "native_provider",
				providerID: "mgp_2",
				wantTiers:  nil,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				legacyDB, entries := mgCapabilitiesFixture()
				legacyStore := &mgReadFallbackStore{mgReadBaseStore: mgReadBaseStore{db: legacyDB}}
				legacySvc := NewModelGatewayService(legacyStore, nil, nil).
					WithPluginCatalog(entries).
					WithPluginIntegrityFailures(tc.failedPlugins).
					WithBundledBackends(tc.bundledURLs)
				legacyOut, err := legacyProviderCapabilities(adminCtx, legacySvc, tc.providerID)
				if err != nil {
					t.Fatalf("legacyProviderCapabilities: %v", err)
				}
				if legacyStore.rtts.Load() != 4 || legacyStore.readWriteTxs.Load() != 1 || legacyStore.readOnlyTxs.Load() != 0 {
					t.Fatalf("legacy baseline expected 4 RW RTTs, got rtts=%d rw=%d ro=%d",
						legacyStore.rtts.Load(), legacyStore.readWriteTxs.Load(), legacyStore.readOnlyTxs.Load())
				}

				results := map[string]*ProviderCapabilities{}
				for _, mode := range mgReadModes() {
					t.Run(mode.name, func(t *testing.T) {
						db, modeEntries := mgCapabilitiesFixture()
						st, base := mode.make(db)
						svc := NewModelGatewayService(st, nil, nil).
							WithPluginCatalog(modeEntries).
							WithPluginIntegrityFailures(tc.failedPlugins).
							WithBundledBackends(tc.bundledURLs)

						got, err := svc.ProviderCapabilities(adminCtx, tc.providerID)
						if err != nil {
							t.Fatalf("ProviderCapabilities: %v", err)
						}
						if got.ProviderID != tc.providerID {
							t.Fatalf("provider_id=%q want %q", got.ProviderID, tc.providerID)
						}
						if !slices.Equal(got.AvailableTiers, tc.wantTiers) {
							t.Fatalf("available_tiers=%v want %v", got.AvailableTiers, tc.wantTiers)
						}
						if db.lastPluginStatesTenantID != "tnt_1" {
							t.Fatalf("expected plugin states tenant_id=tnt_1, got %q", db.lastPluginStatesTenantID)
						}
						wantOrder := []string{"GetModelGatewayProvider", "ListTenantModelGatewayPluginStates"}
						if gotOrder := db.snapshotQueryOrder(); !slices.Equal(gotOrder, wantOrder) {
							t.Fatalf("query order=%v want %v", gotOrder, wantOrder)
						}
						assertAllScopesReadOnlyRepeatableRead(t, base, "tnt_1", "usr_admin")
						if base.readOnlyTxs.Load() != 1 || base.readWriteTxs.Load() != 0 {
							t.Fatalf("expected 1 RO tx / 0 RW tx, got ro=%d rw=%d", base.readOnlyTxs.Load(), base.readWriteTxs.Load())
						}
						if mode.isBatch {
							if base.batchCalls.Load() != 1 || base.rtts.Load() != 1 || db.queries.Load() != 2 {
								t.Fatalf("expected 1 batch / 1 RTT / 2 queries, got batch=%d rtts=%d queries=%d",
									base.batchCalls.Load(), base.rtts.Load(), db.queries.Load())
							}
						} else if base.withScopeCalls.Load() != 1 || base.rtts.Load() != 4 || db.queries.Load() != 2 {
							t.Fatalf("expected 1 WithScope / 4 RTTs / 2 queries, got calls=%d rtts=%d queries=%d",
								base.withScopeCalls.Load(), base.rtts.Load(), db.queries.Load())
						}
						if !reflect.DeepEqual(got, legacyOut) {
							t.Fatalf("DTO mismatch vs legacy:\n got=%+v\nwant=%+v", got, legacyOut)
						}
						results[mode.name] = got
					})
				}
				if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
					t.Fatalf("dual-mode DTO parity mismatch: batch=%+v fallback=%+v",
						results["WithScopeReadBatch"], results["FallbackWithScope"])
				}
			})
		}
	})

	t.Run("AuthBeforeDB", func(t *testing.T) {
		cases := []struct {
			name string
			ctx  context.Context
			code errs.Code
		}{
			{name: "member", ctx: mgReadTenantCtx("tnt_1", "usr_member", authz.Member, false), code: errs.CodePermissionDenied},
			{name: "outsider", ctx: mgReadTenantCtx("tnt_1", "usr_out", "", false), code: errs.CodeNotFound},
			{name: "missing_scope", ctx: context.Background(), code: errs.CodeInternal},
		}
		for _, tc := range cases {
			for _, mode := range mgReadModes() {
				t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
					db, entries := mgCapabilitiesFixture()
					st, base := mode.make(db)
					svc := NewModelGatewayService(st, nil, nil).WithPluginCatalog(entries)

					got, err := svc.ProviderCapabilities(tc.ctx, "mgp_1")
					if got != nil {
						t.Fatalf("expected nil result on auth failure, got %+v", got)
					}
					if errs.From(err).Code != tc.code {
						t.Fatalf("expected %s, got %v", tc.code, err)
					}
					if db.queries.Load() != 0 || base.rtts.Load() != 0 || base.txs.Load() != 0 {
						t.Fatalf("expected 0 DB queries / 0 RTTs on auth failure, got queries=%d rtts=%d txs=%d",
							db.queries.Load(), base.rtts.Load(), base.txs.Load())
					}
				})
			}
		}
	})

	t.Run("MissingProviderNotFoundPrecedenceAndDBErrors", func(t *testing.T) {
		for _, mode := range mgReadModes() {
			t.Run(mode.name+"/MissingProviderBeatsPluginStatesError", func(t *testing.T) {
				db, entries := mgCapabilitiesFixture()
				db.errsByQuery = map[string]error{"ListTenantModelGatewayPluginStates": errors.New("plugin states boom")}
				st, base := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil).WithPluginCatalog(entries)

				got, err := svc.ProviderCapabilities(adminCtx, "mgp_missing")
				if got != nil {
					t.Fatalf("expected nil result, got %+v", got)
				}
				if !isNotFound(err) || !strings.Contains(err.Error(), "model gateway provider") || strings.Contains(err.Error(), "plugin states boom") {
					t.Fatalf("expected NotFound(model gateway provider) before plugin states error, got %v", err)
				}
				assertAllScopesReadOnlyRepeatableRead(t, base, "tnt_1", "usr_admin")
				if mode.isBatch {
					if base.rtts.Load() != 1 {
						t.Fatalf("expected 1 RTT in batch mode, got %d", base.rtts.Load())
					}
					if base.dispatchedQueries.Load() != 2 {
						t.Fatalf("expected 2 dispatched SQL queries in batch mode, got %d", base.dispatchedQueries.Load())
					}
					if db.queries.Load() != 1 {
						t.Fatalf("expected 1 replayed query before step-0 NotFound, got %d", db.queries.Load())
					}
					dispatched := base.snapshotBatchDispatchedSQL()
					if len(dispatched) != 2 ||
						!strings.Contains(dispatched[0], "name: GetModelGatewayProvider :one") ||
						!strings.Contains(dispatched[1], "name: ListTenantModelGatewayPluginStates :many") {
						t.Fatalf("unexpected dispatched batch SQL: %q", dispatched)
					}
				} else {
					if base.rtts.Load() != 3 {
						t.Fatalf("expected 3 RTTs in fallback mode on missing provider, got %d", base.rtts.Load())
					}
					if base.dispatchedQueries.Load() != 1 || db.queries.Load() != 1 {
						t.Fatalf("expected fallback short-circuit after 1 query, got dispatched=%d replayed=%d",
							base.dispatchedQueries.Load(), db.queries.Load())
					}
					if gotOrder := db.snapshotQueryOrder(); !slices.Equal(gotOrder, []string{"GetModelGatewayProvider"}) {
						t.Fatalf("expected fallback query order [GetModelGatewayProvider], got %v", gotOrder)
					}
				}
			})

			t.Run(mode.name+"/ProviderDBErrorBeatsPluginStatesError", func(t *testing.T) {
				db, entries := mgCapabilitiesFixture()
				db.errsByQuery = map[string]error{
					"GetModelGatewayProvider":            errors.New("provider db boom"),
					"ListTenantModelGatewayPluginStates": errors.New("plugin states boom"),
				}
				st, _ := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil).WithPluginCatalog(entries)

				got, err := svc.ProviderCapabilities(adminCtx, "mgp_1")
				if got != nil {
					t.Fatalf("expected nil result, got %+v", got)
				}
				if err == nil || !strings.Contains(err.Error(), "provider db boom") || strings.Contains(err.Error(), "plugin states boom") {
					t.Fatalf("expected provider DB error precedence, got %v", err)
				}
			})

			t.Run(mode.name+"/PluginStatesDBErrorPropagated", func(t *testing.T) {
				db, entries := mgCapabilitiesFixture()
				db.errsByQuery = map[string]error{"ListTenantModelGatewayPluginStates": errors.New("plugin states boom")}
				st, _ := mode.make(db)
				svc := NewModelGatewayService(st, nil, nil).WithPluginCatalog(entries)

				got, err := svc.ProviderCapabilities(adminCtx, "mgp_1")
				if got != nil {
					t.Fatalf("expected nil result, got %+v", got)
				}
				if err == nil || !strings.Contains(err.Error(), "plugin states boom") {
					t.Fatalf("expected plugin states DB error propagation, got %v", err)
				}
			})
		}
	})
}

func TestModelGatewayProviderPluginListCatalogReadBatchParity(t *testing.T) {
	adminCtx := mgReadTenantCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	const taggedCatalogPayload = `{
		"version": 1,
		"generated": "2026-12-26T00:00:00Z",
		"plugins": [
			{"spec": "@example/plugin-b@1.0.0", "package": "@example/plugin-b", "name": "Plugin B", "provider": "plug-b", "stars": 50, "version": "1.0.0", "website": "https://example.invalid/b"},
			{"spec": "@example/plugin-a@1.0.0", "package": "@example/plugin-a", "name": "Plugin A", "provider": "plug-a", "stars": 200, "version": "1.0.0", "website": "https://example.invalid/a"},
			{"spec": "@magpie-community/opencode-copilot-auth@1.0.0", "package": "@magpie-community/opencode-copilot-auth", "name": "Copilot Auth", "provider": "copilot", "stars": 500, "version": "1.0.0"},
			{"spec": "@magpie-community/opencode-cursor-auth@1.0.0", "package": "@magpie-community/opencode-cursor-auth", "name": "Cursor Auth", "provider": "cursor", "stars": 120, "version": "1.0.0"},
			{"spec": "@other/disallowed-plugin@1.0.0", "package": "@other/disallowed-plugin", "name": "Other Disallowed", "provider": "other", "stars": 10, "version": "1.0.0"}
		]
	}`

	newCatalogFixture := func(platformAllowed bool) *mgReadFakeDB {
		now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
		db := mgReadBaseFixture()
		settingsBytes, _ := json.Marshal(domain.ModelGatewaySettings{
			AllowProviderPlugins:       platformAllowed,
			ProviderPluginAllowedSpecs: []string{"@example/*"},
		})
		db.gatewaySettingsRaw = settingsBytes
		db.providerPlugins = append(db.providerPlugins, sqlc.ModelGatewayProviderPlugin{
			ID:              "mpp_cursor",
			TenantID:        "tnt_1",
			Spec:            "@magpie-community/opencode-cursor-auth@1.0.0",
			PackageName:     "@magpie-community/opencode-cursor-auth",
			ResolvedVersion: "1.0.0",
			ProviderID:      "cursor",
			DisplayName:     "Cursor Auth",
			Status:          domain.ProviderPluginStatusReady,
			InstalledAt:     mgReadTS(now.Add(-30 * time.Minute)),
			UpdatedAt:       mgReadTS(now),
		})
		return db
	}

	t.Run("HappyPath_SortingFilteringAdmissionAndD129Flags", func(t *testing.T) {
		var httpHits atomic.Int64
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			httpHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(taggedCatalogPayload))
		}))
		defer ts.Close()

		for _, tc := range []struct {
			name            string
			platformAllowed bool
			query           string
			wantSpecs       []string
			wantEffective   bool
		}{
			{
				name:            "full_catalog_d129_enabled",
				platformAllowed: true,
				query:           "",
				wantSpecs: []string{
					"@example/plugin-a@1.0.0",
					"@magpie-community/opencode-cursor-auth@1.0.0",
					"@example/plugin-b@1.0.0",
					"@other/disallowed-plugin@1.0.0",
				},
				wantEffective: true,
			},
			{
				name:            "full_catalog_platform_disabled_still_evaluates_spec_admission",
				platformAllowed: false,
				query:           "",
				wantSpecs: []string{
					"@example/plugin-a@1.0.0",
					"@magpie-community/opencode-cursor-auth@1.0.0",
					"@example/plugin-b@1.0.0",
					"@other/disallowed-plugin@1.0.0",
				},
				wantEffective: false,
			},
			{
				name:            "query_filter_matches_single_plugin",
				platformAllowed: true,
				query:           "plugin-a",
				wantSpecs:       []string{"@example/plugin-a@1.0.0"},
				wantEffective:   true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				legacyDB := newCatalogFixture(tc.platformAllowed)
				legacyStore := &mgReadFallbackStore{mgReadBaseStore: mgReadBaseStore{db: legacyDB}}
				legacySvc := NewModelGatewayProviderPluginService(legacyStore, nil, nil, nil, nil, "off")
				legacySvc.catalog = magpieplugin.NewCatalogClient(ts.URL, ts.Client())
				legacyOut, err := legacyListProviderPluginCatalog(adminCtx, legacySvc, tc.query)
				if err != nil {
					t.Fatalf("legacyListProviderPluginCatalog: %v", err)
				}
				if legacyStore.rtts.Load() != 5 || legacyStore.readWriteTxs.Load() != 1 || legacyStore.readOnlyTxs.Load() != 0 {
					t.Fatalf("legacy baseline expected 5 RW RTTs, got rtts=%d rw=%d ro=%d",
						legacyStore.rtts.Load(), legacyStore.readWriteTxs.Load(), legacyStore.readOnlyTxs.Load())
				}

				results := map[string]ProviderPluginCatalogResponse{}
				for _, mode := range mgReadModes() {
					t.Run(mode.name, func(t *testing.T) {
						db := newCatalogFixture(tc.platformAllowed)
						st, base := mode.make(db)
						svc := NewModelGatewayProviderPluginService(st, nil, nil, nil, nil, "off")
						svc.catalog = magpieplugin.NewCatalogClient(ts.URL, ts.Client())

						got, err := svc.ListCatalog(adminCtx, tc.query)
						if err != nil {
							t.Fatalf("ListCatalog: %v", err)
						}
						if !got.RemoteLoaded {
							t.Fatalf("expected RemoteLoaded=true")
						}
						if got.D129Platform != tc.platformAllowed || !got.D129Tenant || got.D129Effective != tc.wantEffective {
							t.Fatalf("unexpected D129 flags: plat=%v ten=%v eff=%v",
								got.D129Platform, got.D129Tenant, got.D129Effective)
						}
						gotSpecs := make([]string, 0, len(got.Items))
						for _, it := range got.Items {
							gotSpecs = append(gotSpecs, it.Spec)
						}
						if !slices.Equal(gotSpecs, tc.wantSpecs) {
							t.Fatalf("catalog specs=%v want %v", gotSpecs, tc.wantSpecs)
						}
						if tc.query == "" {
							if !got.Items[0].Allowed || !got.Items[0].Installed || got.Items[0].PluginID != "mpp_1" {
								t.Fatalf("unexpected item[0] (plugin-a): %+v", got.Items[0])
							}
							if got.Items[1].Allowed || !got.Items[1].Installed || got.Items[1].PluginID != "mpp_cursor" {
								t.Fatalf("unexpected item[1] (installed unapproved cursor): %+v", got.Items[1])
							}
							if got.Items[3].Allowed || got.Items[3].Installed || got.Items[3].PluginID != "" {
								t.Fatalf("unexpected item[3] (disallowed): %+v", got.Items[3])
							}
						}
						wantOrder := []string{
							"GetModelGatewaySettings",
							"GetTenantSecurityPolicy",
							"ListTenantProviderPlugins",
						}
						if gotOrder := db.snapshotQueryOrder(); !slices.Equal(gotOrder, wantOrder) {
							t.Fatalf("query order=%v want %v", gotOrder, wantOrder)
						}
						assertAllScopesReadOnlyRepeatableRead(t, base, "tnt_1", "usr_admin")
						if base.readOnlyTxs.Load() != 1 || base.readWriteTxs.Load() != 0 {
							t.Fatalf("expected 1 RO tx / 0 RW tx, got ro=%d rw=%d", base.readOnlyTxs.Load(), base.readWriteTxs.Load())
						}
						if mode.isBatch {
							if base.batchCalls.Load() != 1 || base.rtts.Load() != 1 || db.queries.Load() != 3 {
								t.Fatalf("expected 1 batch / 1 RTT / 3 queries, got batch=%d rtts=%d queries=%d",
									base.batchCalls.Load(), base.rtts.Load(), db.queries.Load())
							}
						} else if base.withScopeCalls.Load() != 1 || base.rtts.Load() != 5 || db.queries.Load() != 3 {
							t.Fatalf("expected 1 WithScope / 5 RTTs / 3 queries, got calls=%d rtts=%d queries=%d",
								base.withScopeCalls.Load(), base.rtts.Load(), db.queries.Load())
						}
						if !reflect.DeepEqual(got, legacyOut) {
							t.Fatalf("DTO mismatch vs legacy:\n got=%+v\nwant=%+v", got, legacyOut)
						}
						results[mode.name] = got
					})
				}
				if !reflect.DeepEqual(results["WithScopeReadBatch"], results["FallbackWithScope"]) {
					t.Fatalf("dual-mode DTO parity mismatch: batch=%+v fallback=%+v",
						results["WithScopeReadBatch"], results["FallbackWithScope"])
				}
			})
		}
		if httpHits.Load() == 0 {
			t.Fatalf("expected catalog HTTP server to be queried")
		}
	})

	t.Run("AuthBeforeDBAndBeforeHTTP", func(t *testing.T) {
		var httpHits atomic.Int64
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			httpHits.Add(1)
			_, _ = w.Write([]byte(taggedCatalogPayload))
		}))
		defer ts.Close()

		cases := []struct {
			name string
			ctx  context.Context
			code errs.Code
		}{
			{name: "member", ctx: mgReadTenantCtx("tnt_1", "usr_member", authz.Member, false), code: errs.CodePermissionDenied},
			{name: "outsider", ctx: mgReadTenantCtx("tnt_1", "usr_out", "", false), code: errs.CodeNotFound},
			{name: "missing_scope", ctx: context.Background(), code: errs.CodeInternal},
		}
		for _, tc := range cases {
			for _, mode := range mgReadModes() {
				t.Run(tc.name+"/"+mode.name, func(t *testing.T) {
					db := newCatalogFixture(true)
					st, base := mode.make(db)
					svc := NewModelGatewayProviderPluginService(st, nil, nil, nil, nil, "off")
					svc.catalog = magpieplugin.NewCatalogClient(ts.URL, ts.Client())

					_, err := svc.ListCatalog(tc.ctx, "")
					if errs.From(err).Code != tc.code {
						t.Fatalf("expected %s, got %v", tc.code, err)
					}
					if db.queries.Load() != 0 || base.rtts.Load() != 0 || base.txs.Load() != 0 {
						t.Fatalf("expected 0 DB queries / 0 RTTs on auth failure, got queries=%d rtts=%d txs=%d",
							db.queries.Load(), base.rtts.Load(), base.txs.Load())
					}
				})
			}
		}
		if httpHits.Load() != 0 {
			t.Fatalf("expected 0 catalog HTTP calls on auth failure, got %d", httpHits.Load())
		}
	})

	t.Run("MalformedSettingsAndErrorPrecedence", func(t *testing.T) {
		var httpHits atomic.Int64
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			httpHits.Add(1)
			_, _ = w.Write([]byte(taggedCatalogPayload))
		}))
		defer ts.Close()

		for _, mode := range mgReadModes() {
			t.Run(mode.name+"/MalformedSettingsTolerated", func(t *testing.T) {
				db := newCatalogFixture(true)
				db.gatewaySettingsRaw = []byte("{not-json")
				st, base := mode.make(db)
				svc := NewModelGatewayProviderPluginService(st, nil, nil, nil, nil, "off")

				got, err := svc.ListCatalog(adminCtx, "")
				if err != nil {
					t.Fatalf("expected malformed settings to be tolerated, got %v", err)
				}
				if got.D129Platform || !got.D129Tenant || got.D129Effective || got.RemoteLoaded {
					t.Fatalf("unexpected response on malformed settings: %+v", got)
				}
				assertAllScopesReadOnlyRepeatableRead(t, base, "tnt_1", "usr_admin")
			})

			t.Run(mode.name+"/SettingsDBErrorBeatsPolicyAndPluginsErrors", func(t *testing.T) {
				db := newCatalogFixture(true)
				db.errsByQuery = map[string]error{
					"GetModelGatewaySettings":   errors.New("step0 settings boom"),
					"GetTenantSecurityPolicy":   errors.New("step1 policy boom"),
					"ListTenantProviderPlugins": errors.New("step2 plugins boom"),
				}
				st, _ := mode.make(db)
				svc := NewModelGatewayProviderPluginService(st, nil, nil, nil, nil, "off")
				svc.catalog = magpieplugin.NewCatalogClient(ts.URL, ts.Client())

				_, err := svc.ListCatalog(adminCtx, "")
				if err == nil || !strings.Contains(err.Error(), "step0 settings boom") || strings.Contains(err.Error(), "step1") {
					t.Fatalf("expected step0 settings error precedence, got %v", err)
				}
			})

			t.Run(mode.name+"/PolicyDecodeErrorBeatsPluginsError", func(t *testing.T) {
				db := newCatalogFixture(true)
				db.securityPolicyRaw["tnt_1"] = []byte("{broken-policy")
				db.errsByQuery = map[string]error{"ListTenantProviderPlugins": errors.New("step2 plugins boom")}
				st, _ := mode.make(db)
				svc := NewModelGatewayProviderPluginService(st, nil, nil, nil, nil, "off")
				svc.catalog = magpieplugin.NewCatalogClient(ts.URL, ts.Client())

				_, err := svc.ListCatalog(adminCtx, "")
				if err == nil || !strings.Contains(err.Error(), "decode security policy") || strings.Contains(err.Error(), "step2 plugins boom") {
					t.Fatalf("expected step1 decode security policy error precedence, got %v", err)
				}
			})

			t.Run(mode.name+"/PluginsDBErrorPropagated", func(t *testing.T) {
				db := newCatalogFixture(true)
				db.errsByQuery = map[string]error{"ListTenantProviderPlugins": errors.New("step2 plugins boom")}
				st, _ := mode.make(db)
				svc := NewModelGatewayProviderPluginService(st, nil, nil, nil, nil, "off")
				svc.catalog = magpieplugin.NewCatalogClient(ts.URL, ts.Client())

				_, err := svc.ListCatalog(adminCtx, "")
				if err == nil || !strings.Contains(err.Error(), "provider plugin catalog") || !strings.Contains(err.Error(), "step2 plugins boom") {
					t.Fatalf("expected wrapped plugins DB error, got %v", err)
				}
			})
		}
		if httpHits.Load() != 0 {
			t.Fatalf("expected 0 HTTP calls on DB errors, got %d", httpHits.Load())
		}
	})
}

func BenchmarkModelGatewayR3ReadsBatch(b *testing.B) {
	adminCtx := mgReadTenantCtx("tnt_1", "usr_admin", authz.TenantAdmin, false)

	reportMetrics := func(b *testing.B, base *mgReadBaseStore, db *mgReadFakeDB, n int64) {
		b.Helper()
		if n <= 0 {
			return
		}
		b.ReportMetric(float64(base.rtts.Load())/float64(n), "rtts/op")
		b.ReportMetric(float64(base.readWriteTxs.Load())/float64(n), "rw_tx/op")
		b.ReportMetric(float64(base.readOnlyTxs.Load())/float64(n), "ro_tx/op")
		b.ReportMetric(float64(base.dispatchedQueries.Load())/float64(n), "queries/op")
		b.ReportMetric(float64(db.queries.Load())/float64(n), "replayed_queries/op")
	}

	for _, rttDelay := range []time.Duration{0, time.Millisecond} {
		suffix := "0ms"
		if rttDelay > 0 {
			suffix = "1ms"
		}

		b.Run("GetModelSync/before-RW-WithScope-4rtt-"+suffix, func(b *testing.B) {
			db := mgModelSyncFixture()
			db.skipHistory = true
			st := &mgReadFallbackStore{mgReadBaseStore: mgReadBaseStore{db: db, skipHistory: true, rttDelay: rttDelay}}
			svc := NewModelGatewayService(st, nil, nil)
			b.ReportAllocs()
			b.ResetTimer()
			var n int64
			for b.Loop() {
				n++
				if _, err := legacyGetModelSync(adminCtx, svc, "mgp_1"); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			reportMetrics(b, &st.mgReadBaseStore, db, n)
		})

		b.Run("GetModelSync/after-RO-ReadBatch-1rtt-"+suffix, func(b *testing.B) {
			db := mgModelSyncFixture()
			db.skipHistory = true
			st := &mgReadBatchStore{mgReadBaseStore: mgReadBaseStore{db: db, skipHistory: true, rttDelay: rttDelay}}
			svc := NewModelGatewayService(st, nil, nil)
			b.ReportAllocs()
			b.ResetTimer()
			var n int64
			for b.Loop() {
				n++
				if _, err := svc.GetModelSync(adminCtx, "mgp_1"); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			reportMetrics(b, &st.mgReadBaseStore, db, n)
		})

		b.Run("GetModelSyncMissing/before-RW-WithScope-3rtt-"+suffix, func(b *testing.B) {
			db := mgModelSyncFixture()
			db.skipHistory = true
			st := &mgReadFallbackStore{mgReadBaseStore: mgReadBaseStore{db: db, skipHistory: true, rttDelay: rttDelay}}
			svc := NewModelGatewayService(st, nil, nil)
			b.ReportAllocs()
			b.ResetTimer()
			var n int64
			for b.Loop() {
				n++
				if _, err := legacyGetModelSync(adminCtx, svc, "mgp_missing"); !isNotFound(err) {
					b.Fatalf("expected NotFound, got %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, &st.mgReadBaseStore, db, n)
		})

		b.Run("GetModelSyncMissing/after-RO-ReadBatch-1rtt-"+suffix, func(b *testing.B) {
			db := mgModelSyncFixture()
			db.skipHistory = true
			st := &mgReadBatchStore{mgReadBaseStore: mgReadBaseStore{db: db, skipHistory: true, rttDelay: rttDelay}}
			svc := NewModelGatewayService(st, nil, nil)
			b.ReportAllocs()
			b.ResetTimer()
			var n int64
			for b.Loop() {
				n++
				if _, err := svc.GetModelSync(adminCtx, "mgp_missing"); !isNotFound(err) {
					b.Fatalf("expected NotFound, got %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, &st.mgReadBaseStore, db, n)
		})

		b.Run("ProviderCapabilities/before-RW-WithScope-4rtt-"+suffix, func(b *testing.B) {
			db, entries := mgCapabilitiesFixture()
			db.skipHistory = true
			st := &mgReadFallbackStore{mgReadBaseStore: mgReadBaseStore{db: db, skipHistory: true, rttDelay: rttDelay}}
			svc := NewModelGatewayService(st, nil, nil).WithPluginCatalog(entries)
			b.ReportAllocs()
			b.ResetTimer()
			var n int64
			for b.Loop() {
				n++
				if _, err := legacyProviderCapabilities(adminCtx, svc, "mgp_1"); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			reportMetrics(b, &st.mgReadBaseStore, db, n)
		})

		b.Run("ProviderCapabilities/after-RO-ReadBatch-1rtt-"+suffix, func(b *testing.B) {
			db, entries := mgCapabilitiesFixture()
			db.skipHistory = true
			st := &mgReadBatchStore{mgReadBaseStore: mgReadBaseStore{db: db, skipHistory: true, rttDelay: rttDelay}}
			svc := NewModelGatewayService(st, nil, nil).WithPluginCatalog(entries)
			b.ReportAllocs()
			b.ResetTimer()
			var n int64
			for b.Loop() {
				n++
				if _, err := svc.ProviderCapabilities(adminCtx, "mgp_1"); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			reportMetrics(b, &st.mgReadBaseStore, db, n)
		})

		b.Run("ProviderCapabilitiesMissing/before-RW-WithScope-3rtt-"+suffix, func(b *testing.B) {
			db, entries := mgCapabilitiesFixture()
			db.skipHistory = true
			st := &mgReadFallbackStore{mgReadBaseStore: mgReadBaseStore{db: db, skipHistory: true, rttDelay: rttDelay}}
			svc := NewModelGatewayService(st, nil, nil).WithPluginCatalog(entries)
			b.ReportAllocs()
			b.ResetTimer()
			var n int64
			for b.Loop() {
				n++
				if _, err := legacyProviderCapabilities(adminCtx, svc, "mgp_missing"); !isNotFound(err) {
					b.Fatalf("expected NotFound, got %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, &st.mgReadBaseStore, db, n)
		})

		b.Run("ProviderCapabilitiesMissing/after-RO-ReadBatch-1rtt-"+suffix, func(b *testing.B) {
			db, entries := mgCapabilitiesFixture()
			db.skipHistory = true
			st := &mgReadBatchStore{mgReadBaseStore: mgReadBaseStore{db: db, skipHistory: true, rttDelay: rttDelay}}
			svc := NewModelGatewayService(st, nil, nil).WithPluginCatalog(entries)
			b.ReportAllocs()
			b.ResetTimer()
			var n int64
			for b.Loop() {
				n++
				if _, err := svc.ProviderCapabilities(adminCtx, "mgp_missing"); !isNotFound(err) {
					b.Fatalf("expected NotFound, got %v", err)
				}
			}
			b.StopTimer()
			reportMetrics(b, &st.mgReadBaseStore, db, n)
		})

		b.Run("ListCatalog/before-RW-WithScope-5rtt-"+suffix, func(b *testing.B) {
			db := mgReadBaseFixture()
			db.skipHistory = true
			st := &mgReadFallbackStore{mgReadBaseStore: mgReadBaseStore{db: db, skipHistory: true, rttDelay: rttDelay}}
			svc := NewModelGatewayProviderPluginService(st, nil, nil, nil, nil, "off")
			b.ReportAllocs()
			b.ResetTimer()
			var n int64
			for b.Loop() {
				n++
				if _, err := legacyListProviderPluginCatalog(adminCtx, svc, ""); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			reportMetrics(b, &st.mgReadBaseStore, db, n)
		})

		b.Run("ListCatalog/after-RO-ReadBatch-1rtt-"+suffix, func(b *testing.B) {
			db := mgReadBaseFixture()
			db.skipHistory = true
			st := &mgReadBatchStore{mgReadBaseStore: mgReadBaseStore{db: db, skipHistory: true, rttDelay: rttDelay}}
			svc := NewModelGatewayProviderPluginService(st, nil, nil, nil, nil, "off")
			b.ReportAllocs()
			b.ResetTimer()
			var n int64
			for b.Loop() {
				n++
				if _, err := svc.ListCatalog(adminCtx, ""); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			reportMetrics(b, &st.mgReadBaseStore, db, n)
		})
	}
}
