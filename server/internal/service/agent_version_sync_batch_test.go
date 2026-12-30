package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/agentartifact"
	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type agentSyncAuditRecord struct {
	ID           string
	TenantID     pgtype.Text
	ActorType    string
	ActorID      string
	ActorRole    string
	Action       string
	ResourceType string
	ResourceID   string
	Params       map[string]any
	Result       string
}

type agentSyncFakeDB struct {
	mu sync.Mutex

	now time.Time

	agents map[string]sqlc.AgentDefinition

	versions     []sqlc.AgentVersion
	byAgentVer   map[string]int
	byID         map[string]int
	audits       []agentSyncAuditRecord
	sqlNames     []string
	skipHistory  bool
	reverseBatch bool

	failListVersionsErr    error
	failListVersionsOnCall int
	listVersionsCalls      int
	failCreateErr          error
	failCreateOnCall       int
	createCalls            int
	failPublishErr         error
	failPublishOnCall      int
	publishCalls           int
	failAuditErr           error
	failAuditOnCall        int
	auditCalls             int
	omitPublishID          string

	sqlStmts atomic.Int64
}

func newAgentSyncFakeDB(now time.Time, agents ...sqlc.AgentDefinition) *agentSyncFakeDB {
	agentMap := make(map[string]sqlc.AgentDefinition, len(agents)*2)
	for _, a := range agents {
		agentMap[a.ID] = a
		agentMap[a.Key] = a
	}
	return &agentSyncFakeDB{
		now:        now,
		agents:     agentMap,
		byAgentVer: map[string]int{},
		byID:       map[string]int{},
	}
}

func (db *agentSyncFakeDB) seedVersions(rows []sqlc.AgentVersion) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.versions = db.versions[:0]
	clear(db.byAgentVer)
	clear(db.byID)
	for _, r := range rows {
		idx := len(db.versions)
		db.versions = append(db.versions, r)
		db.byAgentVer[r.AgentID+"\x00"+r.Version] = idx
		db.byID[r.ID] = idx
	}
}

func (db *agentSyncFakeDB) resetMutableState(seed []sqlc.AgentVersion) {
	db.versions = db.versions[:0]
	clear(db.byAgentVer)
	clear(db.byID)
	for _, r := range seed {
		idx := len(db.versions)
		db.versions = append(db.versions, r)
		db.byAgentVer[r.AgentID+"\x00"+r.Version] = idx
		db.byID[r.ID] = idx
	}
	db.audits = db.audits[:0]
}

func (db *agentSyncFakeDB) snapshot() ([]sqlc.AgentVersion, []agentSyncAuditRecord) {
	db.mu.Lock()
	defer db.mu.Unlock()
	return slices.Clone(db.versions), slices.Clone(db.audits)
}

func (db *agentSyncFakeDB) restore(versions []sqlc.AgentVersion, audits []agentSyncAuditRecord) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.versions = versions
	clear(db.byAgentVer)
	clear(db.byID)
	for idx, r := range db.versions {
		db.byAgentVer[r.AgentID+"\x00"+r.Version] = idx
		db.byID[r.ID] = idx
	}
	db.audits = audits
}

func agentSyncSQLName(query string) string {
	line, _, _ := strings.Cut(query, "\n")
	line = strings.TrimPrefix(line, "-- name: ")
	name, _, _ := strings.Cut(line, " ")
	return strings.TrimSpace(name)
}

func (db *agentSyncFakeDB) recordSQL(query string) string {
	db.sqlStmts.Add(1)
	name := agentSyncSQLName(query)
	if !db.skipHistory {
		db.mu.Lock()
		db.sqlNames = append(db.sqlNames, name)
		db.mu.Unlock()
	}
	return name
}

func (db *agentSyncFakeDB) listAgentVersionsSortedLocked(agentID string) []sqlc.AgentVersion {
	out := make([]sqlc.AgentVersion, 0, len(db.versions))
	for _, v := range db.versions {
		if v.AgentID == agentID {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b sqlc.AgentVersion) int {
		if !a.CreatedAt.Time.Equal(b.CreatedAt.Time) {
			if a.CreatedAt.Time.After(b.CreatedAt.Time) {
				return -1
			}
			return 1
		}
		return strings.Compare(b.ID, a.ID)
	})
	return out
}

func (db *agentSyncFakeDB) Exec(_ context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	name := db.recordSQL(query)
	switch name {
	case "InsertAuditLog", "InsertAuditLogIdempotent":
		db.mu.Lock()
		db.auditCalls++
		call := db.auditCalls
		failOn := db.failAuditOnCall
		failErr := db.failAuditErr
		db.mu.Unlock()
		if failErr != nil && (failOn == 0 || call == failOn) {
			return pgconn.CommandTag{}, failErr
		}
		if !db.skipHistory {
			var params map[string]any
			if raw, ok := args[10].([]byte); ok && len(raw) > 0 {
				_ = json.Unmarshal(raw, &params)
			}
			rec := agentSyncAuditRecord{
				ID:           args[0].(string),
				TenantID:     args[1].(pgtype.Text),
				ActorType:    args[2].(string),
				ActorID:      args[3].(string),
				ActorRole:    args[4].(string),
				Action:       args[7].(string),
				ResourceType: args[8].(string),
				ResourceID:   args[9].(string),
				Params:       params,
				Result:       args[11].(string),
			}
			db.mu.Lock()
			db.audits = append(db.audits, rec)
			db.mu.Unlock()
		}
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	default:
		return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec %q: %s", name, query)
	}
}

func (db *agentSyncFakeDB) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	name := db.recordSQL(query)
	switch name {
	case "ListAgentVersions":
		db.mu.Lock()
		db.listVersionsCalls++
		call := db.listVersionsCalls
		failOn := db.failListVersionsOnCall
		failErr := db.failListVersionsErr
		if failErr != nil && (failOn == 0 || call == failOn) {
			db.mu.Unlock()
			return nil, failErr
		}
		agentID := args[0].(string)
		rows := db.listAgentVersionsSortedLocked(agentID)
		db.mu.Unlock()
		return &agentSyncVersionRows{rows: rows, idx: -1}, nil

	case "CreateAgentVersionsBatchIfNotExists":
		db.mu.Lock()
		defer db.mu.Unlock()
		db.createCalls++
		if db.failCreateErr != nil && (db.failCreateOnCall == 0 || db.createCalls == db.failCreateOnCall) {
			return nil, db.failCreateErr
		}
		idsList := args[0].([]string)
		agentID := args[1].(string)
		versionsList := args[2].([]string)
		packagesList := args[3].([]string)
		pubAtsList := args[4].([]pgtype.Timestamptz)

		created := make([]sqlc.AgentVersion, 0, len(idsList))
		tsNow := pgtype.Timestamptz{Time: db.now, Valid: true}
		for i := range idsList {
			key := agentID + "\x00" + versionsList[i]
			if _, exists := db.byAgentVer[key]; exists {
				continue
			}
			row := sqlc.AgentVersion{
				ID:                  idsList[i],
				AgentID:             agentID,
				Version:             versionsList[i],
				Status:              domain.AgentVersionDiscovered,
				Packages:            []byte(packagesList[i]),
				CompatibleRuntime:   "",
				Verification:        []byte("{}"),
				BlockedReason:       "",
				CreatedAt:           tsNow,
				UpdatedAt:           tsNow,
				UpstreamPublishedAt: pubAtsList[i],
			}
			idx := len(db.versions)
			db.versions = append(db.versions, row)
			db.byAgentVer[key] = idx
			db.byID[row.ID] = idx
			created = append(created, row)
		}
		if db.reverseBatch {
			slices.Reverse(created)
		}
		return &agentSyncVersionRows{rows: created, idx: -1}, nil

	case "PublishAgentVersionsBatch":
		db.mu.Lock()
		defer db.mu.Unlock()
		db.publishCalls++
		if db.failPublishErr != nil && (db.failPublishOnCall == 0 || db.publishCalls == db.failPublishOnCall) {
			return nil, db.failPublishErr
		}
		status := args[0].(string)
		channel := args[1].(pgtype.Text)
		releasedAt := args[2].(pgtype.Timestamptz)
		agentID := args[3].(string)
		idsList := args[4].([]string)

		want := make(map[string]struct{}, len(idsList))
		for _, id := range idsList {
			if db.omitPublishID != "" && id == db.omitPublishID {
				continue
			}
			want[id] = struct{}{}
		}
		tsNow := pgtype.Timestamptz{Time: db.now, Valid: true}
		updated := make([]sqlc.AgentVersion, 0, len(want))
		for idx := range db.versions {
			v := &db.versions[idx]
			if v.AgentID != agentID {
				continue
			}
			if _, ok := want[v.ID]; !ok {
				continue
			}
			v.Status = status
			v.Channel = channel
			if !v.ReleasedAt.Valid {
				v.ReleasedAt = releasedAt
			}
			v.UpdatedAt = tsNow
			updated = append(updated, *v)
		}
		if db.reverseBatch {
			slices.Reverse(updated)
		}
		return &agentSyncVersionRows{rows: updated, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query %q: %s", name, query)
	}
}

func (db *agentSyncFakeDB) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	name := db.recordSQL(query)
	switch name {
	case "GetAgentDefinition":
		ref := args[0].(string)
		db.mu.Lock()
		a, ok := db.agents[ref]
		db.mu.Unlock()
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		return agentSyncDefRow{a: a}

	case "CreateAgentVersionIfNotExists":
		db.mu.Lock()
		defer db.mu.Unlock()
		db.createCalls++
		if db.failCreateErr != nil && (db.failCreateOnCall == 0 || db.createCalls == db.failCreateOnCall) {
			return errRow{err: db.failCreateErr}
		}
		id := args[0].(string)
		agentID := args[1].(string)
		version := args[2].(string)
		compat := args[3].(string)
		pkgs := args[4].([]byte)
		upTS := args[5].(pgtype.Timestamptz)

		key := agentID + "\x00" + version
		if _, exists := db.byAgentVer[key]; exists {
			return errRow{err: pgx.ErrNoRows}
		}
		tsNow := pgtype.Timestamptz{Time: db.now, Valid: true}
		row := sqlc.AgentVersion{
			ID:                  id,
			AgentID:             agentID,
			Version:             version,
			Status:              domain.AgentVersionDiscovered,
			Packages:            slices.Clone(pkgs),
			CompatibleRuntime:   compat,
			Verification:        []byte("{}"),
			BlockedReason:       "",
			CreatedAt:           tsNow,
			UpdatedAt:           tsNow,
			UpstreamPublishedAt: upTS,
		}
		idx := len(db.versions)
		db.versions = append(db.versions, row)
		db.byAgentVer[key] = idx
		db.byID[row.ID] = idx
		return agentSyncVersionRow{v: row}

	case "UpdateAgentVersionStatus":
		db.mu.Lock()
		defer db.mu.Unlock()
		db.publishCalls++
		if db.failPublishErr != nil && (db.failPublishOnCall == 0 || db.publishCalls == db.failPublishOnCall) {
			return errRow{err: db.failPublishErr}
		}
		status := args[0].(string)
		channel := args[1].(pgtype.Text)
		blockedReason := args[2].(string)
		releasedAt := args[3].(pgtype.Timestamptz)
		id := args[4].(string)
		idx, ok := db.byID[id]
		if !ok {
			return errRow{err: pgx.ErrNoRows}
		}
		v := &db.versions[idx]
		v.Status = status
		v.Channel = channel
		v.BlockedReason = blockedReason
		if !v.ReleasedAt.Valid {
			v.ReleasedAt = releasedAt
		}
		v.UpdatedAt = pgtype.Timestamptz{Time: db.now, Valid: true}
		return agentSyncVersionRow{v: *v}

	default:
		return errRow{err: fmt.Errorf("unexpected QueryRow %q: %s", name, query)}
	}
}

type agentSyncDefRow struct{ a sqlc.AgentDefinition }

func (r agentSyncDefRow) Scan(dest ...any) error {
	*dest[0].(*string) = r.a.ID
	*dest[1].(*string) = r.a.Key
	*dest[2].(*string) = r.a.DisplayName
	*dest[3].(*string) = r.a.T3Provider
	*dest[4].(*[]byte) = r.a.Source
	*dest[5].(*string) = r.a.InstallTemplate
	*dest[6].(*string) = r.a.Executable
	*dest[7].(*[]string) = r.a.EnvRequirements
	*dest[8].(*[]string) = r.a.AuthMethods
	*dest[9].(*bool) = r.a.EnabledByDefault
	*dest[10].(*pgtype.Timestamptz) = r.a.CreatedAt
	*dest[11].(*pgtype.Timestamptz) = r.a.UpdatedAt
	*dest[12].(*string) = r.a.Kind
	*dest[13].(*[]byte) = r.a.Acp
	*dest[14].(*[]byte) = r.a.VersionPolicy
	return nil
}

type agentSyncVersionRow struct{ v sqlc.AgentVersion }

func (r agentSyncVersionRow) Scan(dest ...any) error {
	*dest[0].(*string) = r.v.ID
	*dest[1].(*string) = r.v.AgentID
	*dest[2].(*string) = r.v.Version
	*dest[3].(*string) = r.v.Status
	*dest[4].(*pgtype.Text) = r.v.Channel
	*dest[5].(*[]byte) = r.v.Packages
	*dest[6].(*string) = r.v.CompatibleRuntime
	*dest[7].(*[]byte) = r.v.Verification
	*dest[8].(*pgtype.Timestamptz) = r.v.ReleasedAt
	*dest[9].(*string) = r.v.BlockedReason
	*dest[10].(*pgtype.Timestamptz) = r.v.CreatedAt
	*dest[11].(*pgtype.Timestamptz) = r.v.UpdatedAt
	*dest[12].(*pgtype.Timestamptz) = r.v.UpstreamPublishedAt
	return nil
}

type agentSyncVersionRows struct {
	rows []sqlc.AgentVersion
	idx  int
}

func (*agentSyncVersionRows) Close()                                       {}
func (*agentSyncVersionRows) Err() error                                   { return nil }
func (*agentSyncVersionRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (*agentSyncVersionRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (*agentSyncVersionRows) RawValues() [][]byte                          { return nil }
func (*agentSyncVersionRows) Conn() *pgx.Conn                              { return nil }
func (*agentSyncVersionRows) TypeMap() *pgtype.Map                         { return nil }
func (r *agentSyncVersionRows) Next() bool                                 { r.idx++; return r.idx < len(r.rows) }
func (r *agentSyncVersionRows) Values() ([]any, error)                     { return nil, nil }
func (r *agentSyncVersionRows) Scan(dest ...any) error {
	return (agentSyncVersionRow{v: r.rows[r.idx]}).Scan(dest...)
}

type agentSyncStore struct {
	db          *agentSyncFakeDB
	enableTx    bool
	skipHistory bool

	mu               sync.Mutex
	batchSizes       []int
	totalRTTs        atomic.Int64
	sqlExecs         atomic.Int64
	sendBatchCalls   atomic.Int64
	openBatches      atomic.Int64
	closedBatches    atomic.Int64
	txRollbacks      atomic.Int64
	withTxCalls      atomic.Int64
	withScopeTxCalls atomic.Int64
}

func (s *agentSyncStore) Queries() *sqlc.Queries {
	return sqlc.New(&agentSyncDirectDBTX{store: s})
}

func (s *agentSyncStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	s.withTxCalls.Add(1)
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *agentSyncStore) WithScope(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries) error) error {
	var snapV []sqlc.AgentVersion
	var snapA []agentSyncAuditRecord
	if !s.skipHistory {
		snapV, snapA = s.db.snapshot()
	}
	s.totalRTTs.Add(1)
	err := fn(sqlc.New(&agentSyncDirectDBTX{store: s}))
	s.totalRTTs.Add(1)
	if err != nil {
		s.txRollbacks.Add(1)
		if !s.skipHistory {
			s.db.restore(snapV, snapA)
		}
	}
	return err
}

func (s *agentSyncStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	s.withScopeTxCalls.Add(1)
	var snapV []sqlc.AgentVersion
	var snapA []agentSyncAuditRecord
	if !s.skipHistory {
		snapV, snapA = s.db.snapshot()
	}
	s.totalRTTs.Add(2)
	var err error
	if s.enableTx {
		tx := &agentSyncFakeTx{store: s}
		err = fn(sqlc.New(tx), tx)
	} else {
		err = fn(sqlc.New(&agentSyncDirectDBTX{store: s}), nil)
	}
	s.totalRTTs.Add(1)
	if err != nil {
		s.txRollbacks.Add(1)
		if !s.skipHistory {
			s.db.restore(snapV, snapA)
		}
	}
	return err
}

type agentSyncDirectDBTX struct {
	store *agentSyncStore
}

func (d *agentSyncDirectDBTX) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	d.store.sqlExecs.Add(1)
	d.store.totalRTTs.Add(1)
	return d.store.db.Exec(ctx, query, args...)
}

func (d *agentSyncDirectDBTX) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	d.store.sqlExecs.Add(1)
	d.store.totalRTTs.Add(1)
	return d.store.db.Query(ctx, query, args...)
}

func (d *agentSyncDirectDBTX) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	d.store.sqlExecs.Add(1)
	d.store.totalRTTs.Add(1)
	return d.store.db.QueryRow(ctx, query, args...)
}

type agentSyncFakeTx struct {
	pgx.Tx
	store *agentSyncStore
}

func (t *agentSyncFakeTx) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	return (&agentSyncDirectDBTX{store: t.store}).Exec(ctx, query, args...)
}

func (t *agentSyncFakeTx) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	return (&agentSyncDirectDBTX{store: t.store}).Query(ctx, query, args...)
}

func (t *agentSyncFakeTx) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	return (&agentSyncDirectDBTX{store: t.store}).QueryRow(ctx, query, args...)
}

func (t *agentSyncFakeTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	t.store.sendBatchCalls.Add(1)
	t.store.openBatches.Add(1)
	t.store.sqlExecs.Add(1)
	t.store.totalRTTs.Add(1)
	if !t.store.skipHistory {
		t.store.mu.Lock()
		t.store.batchSizes = append(t.store.batchSizes, len(b.QueuedQueries))
		t.store.mu.Unlock()
	}
	return &agentSyncBatchResults{
		ctx:     ctx,
		store:   t.store,
		queries: b.QueuedQueries,
	}
}

type agentSyncBatchResults struct {
	ctx     context.Context
	store   *agentSyncStore
	queries []*pgx.QueuedQuery
	idx     int
	closed  bool
}

func (r *agentSyncBatchResults) Exec() (pgconn.CommandTag, error) {
	if r.idx >= len(r.queries) {
		return pgconn.CommandTag{}, errors.New("batch results exhausted")
	}
	qq := r.queries[r.idx]
	r.idx++
	return r.store.db.Exec(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *agentSyncBatchResults) Query() (pgx.Rows, error) {
	if r.idx >= len(r.queries) {
		return nil, errors.New("batch results exhausted")
	}
	qq := r.queries[r.idx]
	r.idx++
	return r.store.db.Query(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *agentSyncBatchResults) QueryRow() pgx.Row {
	if r.idx >= len(r.queries) {
		return errRow{err: errors.New("batch results exhausted")}
	}
	qq := r.queries[r.idx]
	r.idx++
	return r.store.db.QueryRow(r.ctx, qq.SQL, qq.Arguments...)
}

func (r *agentSyncBatchResults) Close() error {
	if !r.closed {
		r.closed = true
		r.store.closedBatches.Add(1)
	}
	return nil
}

type agentSyncStaticNPMDiscoverer struct {
	items          []agentartifact.DiscoveredNPMVersion
	skipped        int
	filterExisting bool
	err            error
}

func (d *agentSyncStaticNPMDiscoverer) DiscoverVersions(_ context.Context, _, _ string, existing map[string]bool, _ bool) ([]agentartifact.DiscoveredNPMVersion, int, error) {
	if d.err != nil {
		return nil, 0, d.err
	}
	if !d.filterExisting {
		return d.items, d.skipped, nil
	}
	out := make([]agentartifact.DiscoveredNPMVersion, 0, len(d.items))
	skipped := d.skipped
	for _, it := range d.items {
		if existing[it.Version] {
			skipped++
			continue
		}
		out = append(out, it)
	}
	return out, skipped, nil
}

type agentSyncStaticManifestDiscoverer struct {
	items   []agentartifact.DiscoveredBinaryVersion
	skipped int
	err     error
}

func (d *agentSyncStaticManifestDiscoverer) DiscoverManifestVersions(_ context.Context, _, _ string, _ map[string]bool) ([]agentartifact.DiscoveredBinaryVersion, int, error) {
	if d.err != nil {
		return nil, 0, d.err
	}
	return d.items, d.skipped, nil
}

func makeBenchACPAgent(autoPublish string) sqlc.AgentDefinition {
	policyJSON, _ := json.Marshal(domain.AgentVersionPolicy{
		Range:         ">=1.0.0 <99.0.0",
		AutoDiscover:  true,
		AutoPublish:   autoPublish,
		CooldownHours: 24,
	})
	return sqlc.AgentDefinition{
		ID:            "agt_qwen_bench",
		Key:           "qwen-code",
		DisplayName:   "Qwen Code",
		Kind:          domain.AgentKindACP,
		T3Provider:    "acp",
		Executable:    "qwen",
		Acp:           []byte(`{"protocol_version":1,"transport":"stdio","command":["qwen","--acp"],"npm_package":"@qwen-code/qwen-code","auth":{"mode":"env","env_keys":["QWEN_API_KEY"]}}`),
		Source:        []byte(`{}`),
		VersionPolicy: policyJSON,
	}
}

func makeBenchNPMItems(n int, publishedAt *time.Time) []agentartifact.DiscoveredNPMVersion {
	integrity := "sha512-" + strings.Repeat("A", 86) + "=="
	out := make([]agentartifact.DiscoveredNPMVersion, n)
	for i := range n {
		ver := fmt.Sprintf("1.%d.%d", i/100+1, i%100)
		out[i] = agentartifact.DiscoveredNPMVersion{
			Version:     ver,
			NPM:         "@qwen-code/qwen-code@" + ver,
			Integrity:   integrity,
			PublishedAt: publishedAt,
		}
	}
	return out
}

func makeBenchSeededVersions(agentID string, items []agentartifact.DiscoveredNPMVersion, createdAt time.Time) []sqlc.AgentVersion {
	out := make([]sqlc.AgentVersion, len(items))
	for i, it := range items {
		raw, _ := json.Marshal(domain.AgentPackages{NPM: it.NPM, Integrity: it.Integrity})
		var upTS pgtype.Timestamptz
		if it.PublishedAt != nil {
			upTS = pgtype.Timestamptz{Time: *it.PublishedAt, Valid: true}
		}
		out[i] = sqlc.AgentVersion{
			ID:                  fmt.Sprintf("agv_seed_%04d", i),
			AgentID:             agentID,
			Version:             it.Version,
			Status:              domain.AgentVersionDiscovered,
			Packages:            raw,
			Verification:        []byte("{}"),
			CreatedAt:           pgtype.Timestamptz{Time: createdAt, Valid: true},
			UpdatedAt:           pgtype.Timestamptz{Time: createdAt, Valid: true},
			UpstreamPublishedAt: upTS,
		}
	}
	return out
}

func TestAgentVersionSyncBatchBoundaryMatrix(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	pubPast := now.Add(-48 * time.Hour)
	pubRecent := now.Add(-2 * time.Hour)
	adminCtx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin", IsSuperAdmin: true})
	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("n0_sweep_skips_empty_tx_and_manual_records_summary_only", func(t *testing.T) {
		t.Parallel()
		agent := makeBenchACPAgent(domain.AgentAutoPublishOff)
		clk := clocktest.New(now)

		dbSweep := newAgentSyncFakeDB(now, agent)
		stSweep := &agentSyncStore{db: dbSweep, enableTx: true}
		syncerSweep := NewAgentVersionSyncer(stSweep, audit.NewRecorder(clk), clk, &agentSyncStaticNPMDiscoverer{skipped: 3}, discardLogger)

		res, err := syncerSweep.SyncAgent(context.Background(), agent.Key, false)
		require.NoError(t, err)
		assert.Empty(t, res.Discovered)
		assert.NotNil(t, res.Discovered)
		assert.Empty(t, res.Published)
		assert.NotNil(t, res.Published)
		assert.Equal(t, 3, res.SkippedCount)
		assert.Zero(t, stSweep.withScopeTxCalls.Load())
		assert.Empty(t, dbSweep.audits)

		dbManual := newAgentSyncFakeDB(now, agent)
		stManual := &agentSyncStore{db: dbManual, enableTx: true}
		syncerManual := NewAgentVersionSyncer(stManual, audit.NewRecorder(clk), clk, &agentSyncStaticNPMDiscoverer{skipped: 2}, discardLogger)
		trackedCtx, tracker := audit.WithTracker(adminCtx)

		resManual, err := syncerManual.SyncAgent(trackedCtx, agent.Key, true)
		require.NoError(t, err)
		assert.Empty(t, resManual.Discovered)
		assert.Empty(t, resManual.Published)
		assert.Equal(t, 2, resManual.SkippedCount)
		assert.Equal(t, int64(1), stManual.withScopeTxCalls.Load())
		assert.Zero(t, stManual.sendBatchCalls.Load())
		require.Len(t, dbManual.audits, 1)
		assert.Equal(t, "syncAgentUpstreamVersions", dbManual.audits[0].Action)
		assert.Equal(t, "agent", dbManual.audits[0].ResourceType)
		assert.Equal(t, agent.ID, dbManual.audits[0].ResourceID)
		assert.Equal(t, audit.ActorUser, dbManual.audits[0].ActorType)
		assert.Equal(t, "usr_admin", dbManual.audits[0].ActorID)
		assert.Equal(t, "super_admin", dbManual.audits[0].ActorRole)
		okRecorded, failRecorded := tracker.Recorded()
		assert.True(t, okRecorded)
		assert.False(t, failRecorded)
	})

	t.Run("n1_and_n100_order_parity_even_when_db_returns_reversed_rows", func(t *testing.T) {
		t.Parallel()
		for _, n := range []int{1, 100} {
			t.Run(fmt.Sprintf("n%d", n), func(t *testing.T) {
				t.Parallel()
				agent := makeBenchACPAgent(domain.AgentAutoPublishBeta)
				items := makeBenchNPMItems(n, &pubPast)
				db := newAgentSyncFakeDB(now, agent)
				db.reverseBatch = true
				st := &agentSyncStore{db: db, enableTx: true}
				clk := clocktest.New(now)
				syncer := NewAgentVersionSyncer(st, audit.NewRecorder(clk), clk, &agentSyncStaticNPMDiscoverer{items: items}, discardLogger)

				trackedCtx, tracker := audit.WithTracker(adminCtx)
				res, err := syncer.SyncAgent(trackedCtx, agent.Key, true)
				require.NoError(t, err)
				okRec, failRec := tracker.Recorded()
				assert.True(t, okRec)
				assert.False(t, failRec)
				wantDiscovered := make([]string, n)
				for i, it := range items {
					wantDiscovered[i] = it.Version
				}
				assert.Equal(t, wantDiscovered, res.Discovered)

				listed := db.listAgentVersionsSortedLocked(agent.ID)
				wantPublished := make([]string, len(listed))
				for i, row := range listed {
					wantPublished[i] = row.Version
				}
				assert.Equal(t, wantPublished, res.Published)
				assert.Equal(t, 0, res.SkippedCount)

				assert.Equal(t, int64(1), st.sendBatchCalls.Load())
				assert.Equal(t, int64(6), st.sqlExecs.Load())
				assert.Equal(t, 1, db.createCalls)
				assert.Equal(t, 1, db.publishCalls)
				require.Len(t, db.audits, 2*n+1)
				for i := range n {
					assert.Equal(t, "createAgentVersion", db.audits[i].Action)
					assert.Equal(t, wantDiscovered[i], db.audits[i].Params["version"])
					assert.Equal(t, true, db.audits[i].Params["auto_discover"])
					assert.Equal(t, items[i].NPM, db.audits[i].Params["npm"])
				}
				for i := range n {
					a := db.audits[n+i]
					assert.Equal(t, "publishAgentVersion", a.Action)
					assert.Equal(t, wantPublished[i], a.Params["version"])
					assert.Equal(t, domain.AgentVersionDiscovered, a.Params["from"])
					assert.Equal(t, domain.AgentVersionPublished, a.Params["to"])
					assert.Equal(t, domain.AgentAutoPublishBeta, a.Params["channel"])
					assert.Equal(t, true, a.Params["auto_publish"])
					assert.Equal(t, float64(24), a.Params["cooldown_hours"])
				}
				summary := db.audits[2*n]
				assert.Equal(t, "syncAgentUpstreamVersions", summary.Action)
				assert.Equal(t, "npm:@qwen-code/qwen-code", summary.Params["upstream_source"])
				assert.Equal(t, "@qwen-code/qwen-code", summary.Params["npm_package"])
			})
		}
	})

	t.Run("n600_multi_chunk_boundaries_and_order_parity", func(t *testing.T) {
		t.Parallel()
		const n = 600
		agent := makeBenchACPAgent(domain.AgentAutoPublishStable)
		items := makeBenchNPMItems(n, &pubPast)
		db := newAgentSyncFakeDB(now, agent)
		db.reverseBatch = true
		st := &agentSyncStore{db: db, enableTx: true}
		clk := clocktest.New(now)
		syncer := NewAgentVersionSyncer(st, audit.NewRecorder(clk), clk, &agentSyncStaticNPMDiscoverer{items: items}, discardLogger)

		res, err := syncer.SyncAgent(adminCtx, agent.Key, true)
		require.NoError(t, err)
		require.Len(t, res.Discovered, n)
		require.Len(t, res.Published, n)
		for i, it := range items {
			assert.Equal(t, it.Version, res.Discovered[i])
		}
		listed := db.listAgentVersionsSortedLocked(agent.ID)
		for i, row := range listed {
			assert.Equal(t, row.Version, res.Published[i])
		}
		assert.Equal(t, 2, db.createCalls)
		assert.Equal(t, 2, db.publishCalls)
		assert.Equal(t, []int{500, 500, 201}, st.batchSizes)
		assert.Equal(t, int64(3), st.sendBatchCalls.Load())
		assert.Equal(t, st.openBatches.Load(), st.closedBatches.Load())
		assert.Len(t, db.audits, 2*n+1)
	})

	t.Run("duplicate_versions_first_wins_invalid_precedence_and_existing_conflicts", func(t *testing.T) {
		t.Parallel()
		agent := makeBenchACPAgent(domain.AgentAutoPublishOff)
		integrityA := "sha512-" + strings.Repeat("A", 86) + "=="
		integrityB := "sha512-" + strings.Repeat("B", 86) + "=="
		existingItem := agentartifact.DiscoveredNPMVersion{
			Version:     "1.0.0",
			NPM:         "@qwen-code/qwen-code@1.0.0",
			Integrity:   integrityA,
			PublishedAt: &pubPast,
		}
		items := []agentartifact.DiscoveredNPMVersion{
			{Version: "1.0.0", NPM: "@qwen-code/qwen-code@1.0.0", Integrity: integrityA, PublishedAt: &pubPast},
			{Version: "1.0.0", NPM: "@qwen-code/qwen-code@1.0.0", Integrity: integrityB, PublishedAt: &pubPast},
			{Version: "1.1.0", NPM: "@qwen-code/qwen-code@1.1.0", Integrity: "bad-integrity", PublishedAt: &pubPast},
			{Version: "1.1.0", NPM: "@qwen-code/qwen-code@1.1.0", Integrity: integrityB, PublishedAt: &pubPast},
			{Version: "1.2.0", NPM: "@qwen-code/qwen-code@1.2.0", Integrity: integrityA, PublishedAt: &pubPast},
			{Version: "1.2.0", NPM: "@qwen-code/qwen-code@1.2.0", Integrity: integrityB, PublishedAt: &pubPast},
			{Version: "1.2.0", NPM: "@qwen-code/qwen-code@1.2.0", Integrity: "bad-integrity", PublishedAt: &pubPast},
			{Version: "1.3.0", NPM: "@qwen-code/qwen-code@1.3.0", Integrity: integrityA, PublishedAt: nil},
		}

		db := newAgentSyncFakeDB(now, agent)
		db.seedVersions(makeBenchSeededVersions(agent.ID, []agentartifact.DiscoveredNPMVersion{existingItem}, pubPast))
		st := &agentSyncStore{db: db, enableTx: true}
		clk := clocktest.New(now)
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logBuf, nil))
		syncer := NewAgentVersionSyncer(st, audit.NewRecorder(clk), clk, &agentSyncStaticNPMDiscoverer{items: items}, logger)

		res, err := syncer.SyncAgent(adminCtx, agent.Key, true)
		require.NoError(t, err)
		assert.Equal(t, []string{"1.1.0", "1.2.0", "1.3.0"}, res.Discovered)
		assert.Equal(t, 5, res.SkippedCount)

		assert.Equal(t, 2, strings.Count(logBuf.String(), "skip upstream version with invalid packages"))

		v120 := db.versions[db.byAgentVer[agent.ID+"\x001.2.0"]]
		pkgs120, err := PackagesOf(v120)
		require.NoError(t, err)
		assert.Equal(t, integrityA, pkgs120.Integrity)

		v110 := db.versions[db.byAgentVer[agent.ID+"\x001.1.0"]]
		pkgs110, err := PackagesOf(v110)
		require.NoError(t, err)
		assert.Equal(t, integrityB, pkgs110.Integrity)

		v130 := db.versions[db.byAgentVer[agent.ID+"\x001.3.0"]]
		assert.False(t, v130.UpstreamPublishedAt.Valid)
	})

	t.Run("acp_spec_error_precedence_only_when_discovered_non_empty", func(t *testing.T) {
		t.Parallel()
		agent := makeBenchACPAgent(domain.AgentAutoPublishOff)
		agent.Source = []byte(`{"npm":"@qwen-code/qwen-code"}`)
		agent.Acp = []byte(`{invalid-json`)
		clk := clocktest.New(now)

		dbEmpty := newAgentSyncFakeDB(now, agent)
		stEmpty := &agentSyncStore{db: dbEmpty, enableTx: true}
		syncerEmpty := NewAgentVersionSyncer(stEmpty, audit.NewRecorder(clk), clk, &agentSyncStaticNPMDiscoverer{}, discardLogger)
		res, err := syncerEmpty.SyncAgent(adminCtx, agent.Key, false)
		require.NoError(t, err)
		assert.Empty(t, res.Discovered)

		dbNonEmpty := newAgentSyncFakeDB(now, agent)
		stNonEmpty := &agentSyncStore{db: dbNonEmpty, enableTx: true}
		syncerNonEmpty := NewAgentVersionSyncer(stNonEmpty, audit.NewRecorder(clk), clk, &agentSyncStaticNPMDiscoverer{
			items: makeBenchNPMItems(2, &pubPast),
		}, discardLogger)
		_, err = syncerNonEmpty.SyncAgent(adminCtx, agent.Key, true)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "decode acp spec")
		assert.Zero(t, stNonEmpty.withScopeTxCalls.Load())
		assert.Empty(t, dbNonEmpty.versions)
		assert.Empty(t, dbNonEmpty.audits)
	})

	t.Run("manifest_binary_audit_params_sorted_platforms_and_system_actor", func(t *testing.T) {
		t.Parallel()
		policyJSON, _ := json.Marshal(domain.AgentVersionPolicy{
			Range:         ">=1.0.0 <2.0.0",
			AutoDiscover:  true,
			AutoPublish:   domain.AgentAutoPublishOff,
			CooldownHours: 24,
		})
		agent := sqlc.AgentDefinition{
			ID:            "agt_antigravity",
			Key:           "antigravity",
			DisplayName:   "Antigravity",
			Kind:          domain.AgentKindBuiltin,
			T3Provider:    "antigravity",
			Executable:    "agy",
			Source:        []byte(`{"manifest":"antigravity"}`),
			VersionPolicy: policyJSON,
		}
		sha := strings.Repeat("a", 128)
		manifestDisc := &agentSyncStaticManifestDiscoverer{
			items: []agentartifact.DiscoveredBinaryVersion{
				{
					Version: "1.5.1",
					Binary: map[string]agentartifact.DiscoveredBinaryPackage{
						"linux-x64":   {URL: "https://storage.googleapis.com/bucket/x64.tar.gz", SHA512: sha, Command: "agy"},
						"linux-arm64": {URL: "https://storage.googleapis.com/bucket/arm64.tar.gz", SHA512: sha, Command: "agy"},
					},
				},
				{
					Version: "1.5.2",
					Binary: map[string]agentartifact.DiscoveredBinaryPackage{
						"linux-x64": {URL: "http://insecure.example.com/bad.tar.gz", SHA512: sha, Command: "agy"},
					},
				},
			},
		}
		db := newAgentSyncFakeDB(now, agent)
		st := &agentSyncStore{db: db, enableTx: true}
		clk := clocktest.New(now)
		syncer := NewAgentVersionSyncer(st, audit.NewRecorder(clk), clk, nil, discardLogger)
		syncer.SetManifestDiscoverer(manifestDisc)

		res, err := syncer.SyncAgent(context.Background(), agent.Key, false)
		require.NoError(t, err)
		assert.Equal(t, "manifest:antigravity", res.UpstreamSource)
		assert.Equal(t, []string{"1.5.1"}, res.Discovered)
		assert.Equal(t, 1, res.SkippedCount)
		require.Len(t, db.audits, 1)
		assert.Equal(t, audit.ActorSystem, db.audits[0].ActorType)
		assert.Equal(t, agentVersionSyncActor, db.audits[0].ActorID)
		assert.Equal(t, "antigravity", db.audits[0].Params["manifest"])
		assert.Equal(t, []any{"linux-arm64", "linux-x64"}, db.audits[0].Params["binary_platforms"])
	})

	t.Run("auto_publish_filters_cooldown_range_status_packages_and_preserves_metadata", func(t *testing.T) {
		t.Parallel()
		policyJSON, _ := json.Marshal(domain.AgentVersionPolicy{
			Range:         ">=2.0.0 <3.0.0",
			AutoDiscover:  true,
			AutoPublish:   domain.AgentAutoPublishStable,
			CooldownHours: 24,
		})
		agent := makeBenchACPAgent(domain.AgentAutoPublishStable)
		agent.VersionPolicy = policyJSON
		integrity := "sha512-" + strings.Repeat("C", 86) + "=="
		validPkgs := func(v string) []byte {
			raw, _ := json.Marshal(domain.AgentPackages{NPM: "@qwen-code/qwen-code@" + v, Integrity: integrity})
			return raw
		}
		preExistingRelease := now.Add(-72 * time.Hour)
		seed := []sqlc.AgentVersion{
			{
				ID:                  "agv_disc_ok",
				AgentID:             agent.ID,
				Version:             "2.1.0",
				Status:              domain.AgentVersionDiscovered,
				Packages:            validPkgs("2.1.0"),
				CreatedAt:           pgtype.Timestamptz{Time: pubRecent, Valid: true},
				UpstreamPublishedAt: pgtype.Timestamptz{Time: pubPast, Valid: true},
			},
			{
				ID:            "agv_ver_ok_created_fallback",
				AgentID:       agent.ID,
				Version:       "2.2.0",
				Status:        domain.AgentVersionVerified,
				Packages:      validPkgs("2.2.0"),
				BlockedReason: "kept-note",
				ReleasedAt:    pgtype.Timestamptz{Time: preExistingRelease, Valid: true},
				CreatedAt:     pgtype.Timestamptz{Time: pubPast, Valid: true},
			},
			{
				ID:                  "agv_cooldown_not_elapsed",
				AgentID:             agent.ID,
				Version:             "2.3.0",
				Status:              domain.AgentVersionDiscovered,
				Packages:            validPkgs("2.3.0"),
				CreatedAt:           pgtype.Timestamptz{Time: pubPast, Valid: true},
				UpstreamPublishedAt: pgtype.Timestamptz{Time: pubRecent, Valid: true},
			},
			{
				ID:                  "agv_out_of_range",
				AgentID:             agent.ID,
				Version:             "3.0.0",
				Status:              domain.AgentVersionDiscovered,
				Packages:            validPkgs("3.0.0"),
				CreatedAt:           pgtype.Timestamptz{Time: pubPast, Valid: true},
				UpstreamPublishedAt: pgtype.Timestamptz{Time: pubPast, Valid: true},
			},
			{
				ID:                  "agv_blocked_status",
				AgentID:             agent.ID,
				Version:             "2.4.0",
				Status:              domain.AgentVersionBlocked,
				BlockedReason:       "cve",
				Packages:            validPkgs("2.4.0"),
				CreatedAt:           pgtype.Timestamptz{Time: pubPast, Valid: true},
				UpstreamPublishedAt: pgtype.Timestamptz{Time: pubPast, Valid: true},
			},
			{
				ID:                  "agv_empty_pkgs",
				AgentID:             agent.ID,
				Version:             "2.5.0",
				Status:              domain.AgentVersionDiscovered,
				Packages:            []byte(`{}`),
				CreatedAt:           pgtype.Timestamptz{Time: pubPast, Valid: true},
				UpstreamPublishedAt: pgtype.Timestamptz{Time: pubPast, Valid: true},
			},
		}
		db := newAgentSyncFakeDB(now, agent)
		db.seedVersions(seed)
		db.reverseBatch = true
		st := &agentSyncStore{db: db, enableTx: true}
		clk := clocktest.New(now)
		syncer := NewAgentVersionSyncer(st, audit.NewRecorder(clk), clk, &agentSyncStaticNPMDiscoverer{}, discardLogger)

		res, err := syncer.SyncAgent(context.Background(), agent.Key, false)
		require.NoError(t, err)
		assert.Equal(t, []string{"2.1.0", "2.2.0"}, res.Published)
		assert.Equal(t, 1, db.publishCalls)
		assert.Equal(t, int64(1), st.sendBatchCalls.Load())

		vVer := db.versions[db.byID["agv_ver_ok_created_fallback"]]
		assert.Equal(t, domain.AgentVersionPublished, vVer.Status)
		assert.Equal(t, "stable", vVer.Channel.String)
		assert.Equal(t, "kept-note", vVer.BlockedReason)
		assert.True(t, vVer.ReleasedAt.Time.Equal(preExistingRelease))

		vDisc := db.versions[db.byID["agv_disc_ok"]]
		assert.True(t, vDisc.ReleasedAt.Time.Equal(now))

		require.Len(t, db.audits, 2)
		assert.Equal(t, domain.AgentVersionDiscovered, db.audits[0].Params["from"])
		assert.Equal(t, "2.1.0", db.audits[0].Params["version"])
		assert.Equal(t, audit.ActorSystem, db.audits[0].ActorType)
		assert.Equal(t, agentVersionSyncActor, db.audits[0].ActorID)
		assert.Equal(t, domain.AgentVersionVerified, db.audits[1].Params["from"])
		assert.Equal(t, "2.2.0", db.audits[1].Params["version"])
	})

	t.Run("nil_tx_fallback_matches_batched_results_and_audits", func(t *testing.T) {
		t.Parallel()
		agent := makeBenchACPAgent(domain.AgentAutoPublishBeta)
		items := makeBenchNPMItems(5, &pubPast)
		db := newAgentSyncFakeDB(now, agent)
		st := &agentSyncStore{db: db, enableTx: false}
		clk := clocktest.New(now)
		syncer := NewAgentVersionSyncer(st, audit.NewRecorder(clk), clk, &agentSyncStaticNPMDiscoverer{items: items}, discardLogger)

		res, err := syncer.SyncAgent(adminCtx, agent.Key, true)
		require.NoError(t, err)
		assert.Len(t, res.Discovered, 5)
		assert.Len(t, res.Published, 5)
		assert.Zero(t, st.sendBatchCalls.Load())
		assert.Len(t, db.audits, 11)
	})

	t.Run("rollback_on_create_list_publish_missing_row_and_audit_errors", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("injected db failure")
		clk := clocktest.New(now)

		t.Run("create_chunk2_error", func(t *testing.T) {
			t.Parallel()
			agent := makeBenchACPAgent(domain.AgentAutoPublishOff)
			db := newAgentSyncFakeDB(now, agent)
			db.failCreateErr = boom
			db.failCreateOnCall = 2
			st := &agentSyncStore{db: db, enableTx: true}
			syncer := NewAgentVersionSyncer(st, audit.NewRecorder(clk), clk, &agentSyncStaticNPMDiscoverer{
				items: makeBenchNPMItems(510, &pubPast),
			}, discardLogger)

			_, err := syncer.SyncAgent(adminCtx, agent.Key, true)
			require.ErrorIs(t, err, boom)
			assert.Equal(t, int64(1), st.txRollbacks.Load())
			assert.Empty(t, db.versions)
			assert.Empty(t, db.audits)
		})

		t.Run("publish_error", func(t *testing.T) {
			t.Parallel()
			agent := makeBenchACPAgent(domain.AgentAutoPublishBeta)
			db := newAgentSyncFakeDB(now, agent)
			db.failPublishErr = boom
			st := &agentSyncStore{db: db, enableTx: true}
			syncer := NewAgentVersionSyncer(st, audit.NewRecorder(clk), clk, &agentSyncStaticNPMDiscoverer{
				items: makeBenchNPMItems(5, &pubPast),
			}, discardLogger)

			_, err := syncer.SyncAgent(adminCtx, agent.Key, true)
			require.ErrorIs(t, err, boom)
			assert.Equal(t, int64(1), st.txRollbacks.Load())
			assert.Empty(t, db.versions)
			assert.Empty(t, db.audits)
		})

		t.Run("publish_concurrent_delete_returns_no_rows", func(t *testing.T) {
			t.Parallel()
			agent := makeBenchACPAgent(domain.AgentAutoPublishBeta)
			seed := makeBenchSeededVersions(agent.ID, makeBenchNPMItems(3, &pubPast), pubPast)
			db := newAgentSyncFakeDB(now, agent)
			db.seedVersions(seed)
			db.omitPublishID = seed[1].ID
			st := &agentSyncStore{db: db, enableTx: true}
			syncer := NewAgentVersionSyncer(st, audit.NewRecorder(clk), clk, &agentSyncStaticNPMDiscoverer{}, discardLogger)

			_, err := syncer.SyncAgent(adminCtx, agent.Key, false)
			require.ErrorIs(t, err, pgx.ErrNoRows)
			assert.Equal(t, int64(1), st.txRollbacks.Load())
			assert.Equal(t, domain.AgentVersionDiscovered, db.versions[0].Status)
			assert.Empty(t, db.audits)
		})

		t.Run("batched_audit_error_closes_batch_and_rolls_back", func(t *testing.T) {
			t.Parallel()
			agent := makeBenchACPAgent(domain.AgentAutoPublishBeta)
			db := newAgentSyncFakeDB(now, agent)
			db.failAuditErr = boom
			db.failAuditOnCall = 3
			st := &agentSyncStore{db: db, enableTx: true}
			syncer := NewAgentVersionSyncer(st, audit.NewRecorder(clk), clk, &agentSyncStaticNPMDiscoverer{
				items: makeBenchNPMItems(5, &pubPast),
			}, discardLogger)

			trackedCtx, tracker := audit.WithTracker(adminCtx)
			_, err := syncer.SyncAgent(trackedCtx, agent.Key, true)
			require.ErrorIs(t, err, boom)
			assert.Contains(t, err.Error(), "insert audit log createAgentVersion")
			assert.Equal(t, int64(1), st.txRollbacks.Load())
			assert.Equal(t, st.openBatches.Load(), st.closedBatches.Load())
			assert.Empty(t, db.versions)
			assert.Empty(t, db.audits)
			okRec, failRec := tracker.Recorded()
			assert.True(t, okRec)
			assert.False(t, failRec)
		})

		t.Run("batched_audit_first_entry_error_does_not_mark_tracker", func(t *testing.T) {
			t.Parallel()
			agent := makeBenchACPAgent(domain.AgentAutoPublishOff)
			db := newAgentSyncFakeDB(now, agent)
			db.failAuditErr = boom
			db.failAuditOnCall = 1
			st := &agentSyncStore{db: db, enableTx: true}
			syncer := NewAgentVersionSyncer(st, audit.NewRecorder(clk), clk, &agentSyncStaticNPMDiscoverer{
				items: makeBenchNPMItems(3, &pubPast),
			}, discardLogger)

			trackedCtx, tracker := audit.WithTracker(adminCtx)
			_, err := syncer.SyncAgent(trackedCtx, agent.Key, true)
			require.ErrorIs(t, err, boom)
			assert.Contains(t, err.Error(), "insert audit log createAgentVersion")
			assert.Equal(t, int64(1), st.txRollbacks.Load())
			assert.Equal(t, st.openBatches.Load(), st.closedBatches.Load())
			okRec, failRec := tracker.Recorded()
			assert.False(t, okRec)
			assert.False(t, failRec)
		})

		t.Run("in_tx_list_versions_error", func(t *testing.T) {
			t.Parallel()
			agent := makeBenchACPAgent(domain.AgentAutoPublishBeta)
			db := newAgentSyncFakeDB(now, agent)
			db.failListVersionsErr = boom
			db.failListVersionsOnCall = 2
			st := &agentSyncStore{db: db, enableTx: true}
			syncer := NewAgentVersionSyncer(st, audit.NewRecorder(clk), clk, &agentSyncStaticNPMDiscoverer{
				items: makeBenchNPMItems(3, &pubPast),
			}, discardLogger)

			_, err := syncer.SyncAgent(adminCtx, agent.Key, true)
			require.ErrorIs(t, err, boom)
			assert.Equal(t, int64(1), st.txRollbacks.Load())
			assert.Empty(t, db.versions)
			assert.Empty(t, db.audits)
		})
	})
}

func BenchmarkAgentVersionSyncUpstream(b *testing.B) {
	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	pubPast := now.Add(-48 * time.Hour)
	clk := clocktest.New(now)
	ctx := auth.WithIdentity(context.Background(), auth.Identity{UserID: "usr_admin", IsSuperAdmin: true})
	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, n := range []int{1, 20, 100, 300} {
		b.Run(fmt.Sprintf("n%d", n), func(b *testing.B) {
			agent := makeBenchACPAgent(domain.AgentAutoPublishBeta)
			items := makeBenchNPMItems(n, &pubPast)
			db := newAgentSyncFakeDB(now, agent)
			db.skipHistory = true
			st := &agentSyncStore{
				db:          db,
				enableTx:    true,
				skipHistory: true,
			}
			disc := &agentSyncStaticNPMDiscoverer{items: items}
			syncer := NewAgentVersionSyncer(st, audit.NewRecorder(clk), clk, disc, discardLogger)

			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				db.resetMutableState(nil)
				res, err := syncer.SyncAgent(ctx, agent.Key, true)
				if err != nil {
					b.Fatalf("SyncAgent: %v", err)
				}
				if len(res.Discovered) != n || len(res.Published) != n {
					b.Fatalf("unexpected result counts: discovered=%d published=%d want=%d", len(res.Discovered), len(res.Published), n)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(st.sqlExecs.Load())/float64(b.N), "sql_execs/op")
			b.ReportMetric(float64(st.totalRTTs.Load())/float64(b.N), "rtts/op")
			b.ReportMetric(float64(db.sqlStmts.Load())/float64(b.N), "sql_stmts/op")
		})
	}

	b.Run("bad_all_existing_n100", func(b *testing.B) {
		agent := makeBenchACPAgent(domain.AgentAutoPublishOff)
		items := makeBenchNPMItems(100, &pubPast)
		seed := makeBenchSeededVersions(agent.ID, items, pubPast)
		db := newAgentSyncFakeDB(now, agent)
		db.skipHistory = true
		db.seedVersions(seed)
		st := &agentSyncStore{
			db:          db,
			enableTx:    true,
			skipHistory: true,
		}
		disc := &agentSyncStaticNPMDiscoverer{items: items, filterExisting: false}
		syncer := NewAgentVersionSyncer(st, audit.NewRecorder(clk), clk, disc, discardLogger)

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			res, err := syncer.SyncAgent(ctx, agent.Key, true)
			if err != nil {
				b.Fatalf("SyncAgent: %v", err)
			}
			if len(res.Discovered) != 0 || res.SkippedCount != 100 {
				b.Fatalf("unexpected conflict result: discovered=%d skipped=%d", len(res.Discovered), res.SkippedCount)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.sqlExecs.Load())/float64(b.N), "sql_execs/op")
		b.ReportMetric(float64(st.totalRTTs.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.sqlStmts.Load())/float64(b.N), "sql_stmts/op")
	})

	b.Run("bad_already_synced_sweep_n100", func(b *testing.B) {
		agent := makeBenchACPAgent(domain.AgentAutoPublishOff)
		items := makeBenchNPMItems(100, &pubPast)
		seed := makeBenchSeededVersions(agent.ID, items, pubPast)
		db := newAgentSyncFakeDB(now, agent)
		db.skipHistory = true
		db.seedVersions(seed)
		st := &agentSyncStore{
			db:          db,
			enableTx:    true,
			skipHistory: true,
		}
		disc := &agentSyncStaticNPMDiscoverer{items: items, filterExisting: true}
		syncer := NewAgentVersionSyncer(st, audit.NewRecorder(clk), clk, disc, discardLogger)

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			res, err := syncer.SyncAgent(ctx, agent.Key, false)
			if err != nil {
				b.Fatalf("SyncAgent: %v", err)
			}
			if len(res.Discovered) != 0 || res.SkippedCount != 100 {
				b.Fatalf("unexpected sweep result: discovered=%d skipped=%d", len(res.Discovered), res.SkippedCount)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.sqlExecs.Load())/float64(b.N), "sql_execs/op")
		b.ReportMetric(float64(st.totalRTTs.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.sqlStmts.Load())/float64(b.N), "sql_stmts/op")
	})

	b.Run("bad_duplicates_n100", func(b *testing.B) {
		agent := makeBenchACPAgent(domain.AgentAutoPublishOff)
		unique := makeBenchNPMItems(20, &pubPast)
		items := make([]agentartifact.DiscoveredNPMVersion, 0, 100)
		for range 5 {
			items = append(items, unique...)
		}
		db := newAgentSyncFakeDB(now, agent)
		db.skipHistory = true
		st := &agentSyncStore{
			db:          db,
			enableTx:    true,
			skipHistory: true,
		}
		disc := &agentSyncStaticNPMDiscoverer{items: items}
		syncer := NewAgentVersionSyncer(st, audit.NewRecorder(clk), clk, disc, discardLogger)

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			db.resetMutableState(nil)
			res, err := syncer.SyncAgent(ctx, agent.Key, true)
			if err != nil {
				b.Fatalf("SyncAgent: %v", err)
			}
			if len(res.Discovered) != 20 || res.SkippedCount != 80 {
				b.Fatalf("unexpected duplicate result: discovered=%d skipped=%d", len(res.Discovered), res.SkippedCount)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.sqlExecs.Load())/float64(b.N), "sql_execs/op")
		b.ReportMetric(float64(st.totalRTTs.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.sqlStmts.Load())/float64(b.N), "sql_stmts/op")
	})

	b.Run("bad_invalid_mixed_n100", func(b *testing.B) {
		agent := makeBenchACPAgent(domain.AgentAutoPublishOff)
		items := makeBenchNPMItems(100, &pubPast)
		for i := 0; i < len(items); i += 2 {
			items[i].Integrity = "not-a-valid-integrity"
		}
		db := newAgentSyncFakeDB(now, agent)
		db.skipHistory = true
		st := &agentSyncStore{
			db:          db,
			enableTx:    true,
			skipHistory: true,
		}
		disc := &agentSyncStaticNPMDiscoverer{items: items}
		syncer := NewAgentVersionSyncer(st, audit.NewRecorder(clk), clk, disc, discardLogger)

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			db.resetMutableState(nil)
			res, err := syncer.SyncAgent(ctx, agent.Key, true)
			if err != nil {
				b.Fatalf("SyncAgent: %v", err)
			}
			if len(res.Discovered) != 50 || res.SkippedCount != 50 {
				b.Fatalf("unexpected invalid-mixed result: discovered=%d skipped=%d", len(res.Discovered), res.SkippedCount)
			}
		}
		b.StopTimer()
		b.ReportMetric(float64(st.sqlExecs.Load())/float64(b.N), "sql_execs/op")
		b.ReportMetric(float64(st.totalRTTs.Load())/float64(b.N), "rtts/op")
		b.ReportMetric(float64(db.sqlStmts.Load())/float64(b.N), "sql_stmts/op")
	})
}
