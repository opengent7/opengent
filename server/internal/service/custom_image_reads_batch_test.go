package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/opengent7/opengent/server/internal/authz"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/pkg/pagination"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/store/storetest"
)

type customImageReadsRevKey struct {
	tenantID string
	imageID  string
	revision int32
}

type customImageReadsFakeDB struct {
	mu sync.Mutex

	roles            map[createInstanceRoleKey]string
	images           map[string]sqlc.CustomImage
	revisionsByImage map[string][]sqlc.CustomImageRevision
	revisionsByKey   map[customImageReadsRevKey]sqlc.CustomImageRevision
	buildsByID       map[string]sqlc.CustomImageBuild
	buildsByImage    map[string][]sqlc.CustomImageBuild
	tenants          map[string]sqlc.Tenant
	platformSettings sqlc.PlatformSetting

	listRolesErr        error
	getImageErr         error
	listRevisionsErr    error
	getRevisionErr      error
	listBuildsErr       error
	getBuildErr         error
	platformSettingsErr error
	getTenantErr        error

	ops                []string
	listBuildArgs      []sqlc.ListCustomImageBuildsPageParams
	getRevisionArgs    []sqlc.GetCustomImageRevisionParams
	listRevisionArgs   []sqlc.ListCustomImageRevisionsParams
	getImageArgs       []sqlc.GetCustomImageParams
	getBuildArgs       []sqlc.GetCustomImageBuildParams
	queries            atomic.Int64
	settingsQueries    atomic.Int64
	tenantQueries      atomic.Int64
	projectRoleQueries atomic.Int64
}

func (d *customImageReadsFakeDB) recordOp(name string) {
	d.mu.Lock()
	d.ops = append(d.ops, name)
	d.mu.Unlock()
}

func (d *customImageReadsFakeDB) snapshotOps() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.ops...)
}

func (d *customImageReadsFakeDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	d.queries.Add(1)
	return pgconn.CommandTag{}, fmt.Errorf("unexpected Exec in read path: %s", sql)
}

func (d *customImageReadsFakeDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "-- name: ListProjectRolesOfUser :many"):
		d.recordOp("ListProjectRolesOfUser")
		d.projectRoleQueries.Add(1)
		d.mu.Lock()
		err := d.listRolesErr
		tenantID, userID := args[0].(string), args[1].(string)
		var out []sqlc.ListProjectRolesOfUserRow
		for k, role := range d.roles {
			if k.tenantID == tenantID && k.userID == userID {
				out = append(out, sqlc.ListProjectRolesOfUserRow{ProjectID: k.projectID, Role: role})
			}
		}
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.ListProjectRolesOfUserRow]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListCustomImageRevisions :many"):
		d.recordOp("ListCustomImageRevisions")
		d.mu.Lock()
		err := d.listRevisionsErr
		params := sqlc.ListCustomImageRevisionsParams{
			TenantID:      args[0].(string),
			CustomImageID: args[1].(string),
		}
		d.listRevisionArgs = append(d.listRevisionArgs, params)
		var out []sqlc.CustomImageRevision
		for _, rev := range d.revisionsByImage[params.CustomImageID] {
			if rev.TenantID == params.TenantID {
				out = append(out, rev)
			}
		}
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.CustomImageRevision]{rows: out, idx: -1}, nil

	case strings.Contains(sql, "-- name: ListCustomImageBuildsPage :many"):
		d.recordOp("ListCustomImageBuildsPage")
		d.mu.Lock()
		err := d.listBuildsErr
		params := sqlc.ListCustomImageBuildsPageParams{
			TenantID:        args[0].(string),
			CustomImageID:   args[1].(string),
			BeforeCreatedAt: args[2].(pgtype.Timestamptz),
			BeforeID:        args[3].(pgtype.Text),
			PageLimit:       args[4].(int32),
		}
		d.listBuildArgs = append(d.listBuildArgs, params)
		var filtered []sqlc.ListCustomImageBuildsPageRow
		for _, b := range d.buildsByImage[params.CustomImageID] {
			if b.TenantID != params.TenantID {
				continue
			}
			if params.BeforeCreatedAt.Valid {
				bt := b.CreatedAt.Time
				ct := params.BeforeCreatedAt.Time
				if bt.After(ct) || (bt.Equal(ct) && b.ID >= params.BeforeID.String) {
					continue
				}
			}
			filtered = append(filtered, projectCustomImageBuildRow(b))
			if len(filtered) >= int(params.PageLimit) {
				break
			}
		}
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return &structRows[sqlc.ListCustomImageBuildsPageRow]{rows: filtered, idx: -1}, nil

	default:
		return nil, fmt.Errorf("unexpected Query: %s", sql)
	}
}

func (d *customImageReadsFakeDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	d.queries.Add(1)
	switch {
	case strings.Contains(sql, "-- name: GetCustomImage :one"):
		d.recordOp("GetCustomImage")
		d.mu.Lock()
		err := d.getImageErr
		params := sqlc.GetCustomImageParams{TenantID: args[0].(string), ID: args[1].(string)}
		d.getImageArgs = append(d.getImageArgs, params)
		img, ok := d.images[params.ID]
		d.mu.Unlock()
		if err != nil {
			return createInstanceErrorRow{err: err}
		}
		if !ok || img.TenantID != params.TenantID {
			return createInstanceErrorRow{err: pgx.ErrNoRows}
		}
		return createInstanceStructRow[sqlc.CustomImage]{val: img}

	case strings.Contains(sql, "-- name: GetCustomImageRevision :one"):
		d.recordOp("GetCustomImageRevision")
		d.mu.Lock()
		err := d.getRevisionErr
		params := sqlc.GetCustomImageRevisionParams{
			TenantID:      args[0].(string),
			CustomImageID: args[1].(string),
			Revision:      args[2].(int32),
		}
		d.getRevisionArgs = append(d.getRevisionArgs, params)
		rev, ok := d.revisionsByKey[customImageReadsRevKey{
			tenantID: params.TenantID,
			imageID:  params.CustomImageID,
			revision: params.Revision,
		}]
		d.mu.Unlock()
		if err != nil {
			return createInstanceErrorRow{err: err}
		}
		if !ok {
			return createInstanceErrorRow{err: pgx.ErrNoRows}
		}
		return createInstanceStructRow[sqlc.CustomImageRevision]{val: rev}

	case strings.Contains(sql, "-- name: GetCustomImageBuild :one"):
		d.recordOp("GetCustomImageBuild")
		d.mu.Lock()
		err := d.getBuildErr
		params := sqlc.GetCustomImageBuildParams{TenantID: args[0].(string), ID: args[1].(string)}
		d.getBuildArgs = append(d.getBuildArgs, params)
		b, ok := d.buildsByID[params.ID]
		d.mu.Unlock()
		if err != nil {
			return createInstanceErrorRow{err: err}
		}
		if !ok || b.TenantID != params.TenantID {
			return createInstanceErrorRow{err: pgx.ErrNoRows}
		}
		return createInstanceStructRow[sqlc.CustomImageBuild]{val: b}

	case strings.Contains(sql, "-- name: GetPlatformSettings :one"):
		d.recordOp("GetPlatformSettings")
		d.settingsQueries.Add(1)
		d.mu.Lock()
		err := d.platformSettingsErr
		ps := d.platformSettings
		d.mu.Unlock()
		if err != nil {
			return createInstanceErrorRow{err: err}
		}
		return createInstanceStructRow[sqlc.PlatformSetting]{val: ps}

	case strings.Contains(sql, "-- name: GetTenant :one"):
		d.recordOp("GetTenant")
		d.tenantQueries.Add(1)
		d.mu.Lock()
		err := d.getTenantErr
		tenantID := args[0].(string)
		t, ok := d.tenants[tenantID]
		d.mu.Unlock()
		if err != nil {
			return createInstanceErrorRow{err: err}
		}
		if !ok {
			return createInstanceErrorRow{err: pgx.ErrNoRows}
		}
		return createInstanceStructRow[sqlc.Tenant]{val: t}

	default:
		return createInstanceErrorRow{err: fmt.Errorf("unexpected QueryRow: %s", sql)}
	}
}

func sqlNameFromQuery(sql string) string {
	line, _, _ := strings.Cut(sql, "\n")
	if rest, ok := strings.CutPrefix(line, "-- name: "); ok {
		name, _, _ := strings.Cut(rest, " ")
		return name
	}
	return line
}

type customImageReadsBaseStore struct {
	db *customImageReadsFakeDB

	mu              sync.Mutex
	withScopeScopes []store.Scope
	batchScopes     []store.Scope
	batchCaptured   [][]string

	withScopeCalls atomic.Int64
	writeTxCalls   atomic.Int64
	batchCalls     atomic.Int64
	rtts           atomic.Int64
}

func (s *customImageReadsBaseStore) Queries() *sqlc.Queries { return sqlc.New(s.db) }

func (s *customImageReadsBaseStore) WithTx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	return s.WithScope(ctx, store.Scope{}, fn)
}

func (s *customImageReadsBaseStore) WithScope(_ context.Context, scope store.Scope, fn func(q *sqlc.Queries) error) error {
	s.withScopeCalls.Add(1)
	if !scope.ReadOnly {
		s.writeTxCalls.Add(1)
	}
	s.mu.Lock()
	s.withScopeScopes = append(s.withScopeScopes, scope)
	s.mu.Unlock()

	s.rtts.Add(1)
	err := fn(sqlc.New(&storetest.CountingDBTX{DB: s.db, OnCall: func() { s.rtts.Add(1) }}))
	s.rtts.Add(1)
	return err
}

func (s *customImageReadsBaseStore) WithScopeTx(ctx context.Context, scope store.Scope, fn func(q *sqlc.Queries, tx pgx.Tx) error) error {
	return s.WithScope(ctx, scope, func(q *sqlc.Queries) error { return fn(q, nil) })
}

type customImageReadsFallbackStore struct {
	customImageReadsBaseStore
}

type customImageReadsBatchStore struct {
	customImageReadsBaseStore
}

func (s *customImageReadsBatchStore) WithScopeReadBatch(_ context.Context, scope store.Scope, steps ...func(q *sqlc.Queries) error) error {
	if len(steps) == 0 {
		return nil
	}
	scope.ReadOnly = true
	return storetest.RunReadBatch(s.db, func(captured []storetest.CapturedQuery) error {
		s.batchCalls.Add(1)
		s.rtts.Add(1)
		names := make([]string, len(captured))
		for i, q := range captured {
			names[i] = sqlNameFromQuery(q.SQL)
		}
		s.mu.Lock()
		s.batchScopes = append(s.batchScopes, scope)
		s.batchCaptured = append(s.batchCaptured, names)
		s.mu.Unlock()
		return nil
	}, steps...)
}

type customImageReadsStoreMode struct {
	name  string
	batch bool
	make  func(db *customImageReadsFakeDB) (Store, *customImageReadsBaseStore)
}

func customImageReadsStoreModes() []customImageReadsStoreMode {
	return []customImageReadsStoreMode{
		{
			name:  "WithScopeReadBatch",
			batch: true,
			make: func(db *customImageReadsFakeDB) (Store, *customImageReadsBaseStore) {
				st := &customImageReadsBatchStore{customImageReadsBaseStore: customImageReadsBaseStore{db: db}}
				return st, &st.customImageReadsBaseStore
			},
		},
		{
			name:  "FallbackWithScope",
			batch: false,
			make: func(db *customImageReadsFakeDB) (Store, *customImageReadsBaseStore) {
				st := &customImageReadsFallbackStore{customImageReadsBaseStore: customImageReadsBaseStore{db: db}}
				return st, &st.customImageReadsBaseStore
			},
		},
	}
}

func validRenderSpec() domain.CustomImageSpec {
	return domain.CustomImageSpec{
		Version: domain.CustomImageSpecVersion,
		Apt:     []string{"ripgrep"},
		Env:     map[string]string{"APP_ENV": "dev"},
	}
}

func secretRunRenderSpec() domain.CustomImageSpec {
	return domain.CustomImageSpec{
		Version: domain.CustomImageSpecVersion,
		Run:     []string{"curl -fsSL https://deploy:example@example.com/tool.tgz -o /tmp/t.tgz"},
	}
}

func newCustomImageReadsFixtureDB() *customImageReadsFakeDB {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	now := pgtype.Timestamptz{Time: base, Valid: true}

	specJSON := validRenderSpec().CanonicalJSON()
	settingsRaw, _ := json.Marshal(domain.DefaultImageBuildSettings())

	db := &customImageReadsFakeDB{
		roles: map[createInstanceRoleKey]string{
			{tenantID: "tnt_1", projectID: "prj_a", userID: "usr_padmin"}: authz.ProjectAdmin,
			{tenantID: "tnt_1", projectID: "prj_b", userID: "usr_padmin"}: authz.ProjectMember,
			{tenantID: "tnt_1", projectID: "prj_b", userID: "usr_member"}: authz.ProjectMember,
		},
		images: map[string]sqlc.CustomImage{
			"img_tenant_active": {
				ID: "img_tenant_active", TenantID: "tnt_1", Key: "base-py", Name: "Base Python",
				Status: domain.CustomImageActive, PublishedRevision: pgtype.Int4{Int32: 2, Valid: true},
				CreatedAt: now, UpdatedAt: now,
			},
			"img_tenant_draft": {
				ID: "img_tenant_draft", TenantID: "tnt_1", Key: "draft-go", Name: "Draft Go",
				Status: domain.CustomImageActive, PublishedRevision: pgtype.Int4{},
				CreatedAt: now, UpdatedAt: now,
			},
			"img_tenant_b_active": {
				ID: "img_tenant_b_active", TenantID: "tnt_1", Key: "beta-shared", Name: "Beta Shared",
				Status: domain.CustomImageActive, PublishedRevision: pgtype.Int4{Int32: 1, Valid: true},
				AllowedProjectIds: []string{"prj_b"},
				CreatedAt:         now, UpdatedAt: now,
			},
			"img_tenant_b_draft": {
				ID: "img_tenant_b_draft", TenantID: "tnt_1", Key: "beta-shared-draft", Name: "Beta Shared Draft",
				Status: domain.CustomImageActive, PublishedRevision: pgtype.Int4{},
				AllowedProjectIds: []string{"prj_b"},
				CreatedAt:         now, UpdatedAt: now,
			},
			"img_prj_a_deprecated": {
				ID: "img_prj_a_deprecated", TenantID: "tnt_1", ProjectID: pgtype.Text{String: "prj_a", Valid: true},
				Key: "alpha-old", Name: "Alpha Old", Status: "deprecated",
				PublishedRevision: pgtype.Int4{Int32: 1, Valid: true},
				CreatedAt:         now, UpdatedAt: now,
			},
			"img_prj_b_active": {
				ID: "img_prj_b_active", TenantID: "tnt_1", ProjectID: pgtype.Text{String: "prj_b", Valid: true},
				Key: "beta-node", Name: "Beta Node", Status: domain.CustomImageActive,
				PublishedRevision: pgtype.Int4{Int32: 1, Valid: true},
				CreatedAt:         now, UpdatedAt: now,
			},
			"img_prj_b_draft": {
				ID: "img_prj_b_draft", TenantID: "tnt_1", ProjectID: pgtype.Text{String: "prj_b", Valid: true},
				Key: "beta-draft", Name: "Beta Draft", Status: domain.CustomImageActive,
				PublishedRevision: pgtype.Int4{},
				CreatedAt:         now, UpdatedAt: now,
			},
			"img_prj_c_hidden": {
				ID: "img_prj_c_hidden", TenantID: "tnt_1", ProjectID: pgtype.Text{String: "prj_c", Valid: true},
				Key: "gamma-secret", Name: "Gamma Secret", Status: domain.CustomImageActive,
				PublishedRevision: pgtype.Int4{Int32: 1, Valid: true},
				CreatedAt:         now, UpdatedAt: now,
			},
			"img_empty_revs": {
				ID: "img_empty_revs", TenantID: "tnt_1", Key: "empty-revs", Name: "Empty Revisions",
				Status: domain.CustomImageActive, PublishedRevision: pgtype.Int4{},
				CreatedAt: now, UpdatedAt: now,
			},
		},
		revisionsByImage: make(map[string][]sqlc.CustomImageRevision),
		revisionsByKey:   make(map[customImageReadsRevKey]sqlc.CustomImageRevision),
		buildsByID:       make(map[string]sqlc.CustomImageBuild),
		buildsByImage:    make(map[string][]sqlc.CustomImageBuild),
		tenants: map[string]sqlc.Tenant{
			"tnt_1": {
				ID:          "tnt_1",
				Slug:        "acme",
				Status:      domain.TenantActive,
				ImagePolicy: []byte(`{}`),
			},
		},
		platformSettings: sqlc.PlatformSetting{
			ID:         "default",
			ImageBuild: settingsRaw,
		},
	}

	addRev := func(imageID string, rev int32, spec []byte) {
		r := sqlc.CustomImageRevision{
			TenantID:       "tnt_1",
			CustomImageID:  imageID,
			Revision:       rev,
			Spec:           spec,
			SpecHash:       validRenderSpec().Hash(),
			Dockerfile:     "FROM base\n",
			ApprovalStatus: domain.ApprovalApproved,
			CreatedAt:      pgtype.Timestamptz{Time: base.Add(time.Duration(rev) * time.Minute), Valid: true},
		}
		db.revisionsByImage[imageID] = append(db.revisionsByImage[imageID], r)
		db.revisionsByKey[customImageReadsRevKey{tenantID: "tnt_1", imageID: imageID, revision: rev}] = r
	}

	addRev("img_tenant_active", 2, specJSON)
	addRev("img_tenant_active", 1, specJSON)
	addRev("img_tenant_draft", 1, specJSON)
	addRev("img_tenant_b_active", 1, specJSON)
	addRev("img_tenant_b_draft", 1, []byte(`{corrupt`))
	addRev("img_prj_a_deprecated", 1, specJSON)
	addRev("img_prj_b_active", 1, specJSON)
	addRev("img_prj_b_draft", 1, []byte(`{corrupt`))
	addRev("img_prj_c_hidden", 1, []byte(`{corrupt`))

	addBuild := func(id, imageID string, createdAt time.Time, scanSummary, stripped []byte) {
		b := sqlc.CustomImageBuild{
			ID:                 id,
			TenantID:           "tnt_1",
			CustomImageID:      imageID,
			Revision:           1,
			RuntimeVersionID:   "rv_1",
			BaseImageRef:       "registry.example.com/runtime@sha256:1111",
			Platform:           "linux/amd64",
			Trigger:            domain.BuildTriggerManual,
			Status:             domain.BuildSucceeded,
			ScanStatus:         "passed",
			ScanSummary:        scanSummary,
			VerificationStatus: "passed",
			StrippedFiles:      stripped,
			CreatedAt:          pgtype.Timestamptz{Time: createdAt, Valid: true},
			UpdatedAt:          pgtype.Timestamptz{Time: createdAt, Valid: true},
		}
		db.buildsByID[id] = b
		db.buildsByImage[imageID] = append(db.buildsByImage[imageID], b)
	}

	addBuild("bld_ta_2", "img_tenant_active", base.Add(-1*time.Minute), []byte(`{"high":0}`), []byte(`[]`))
	addBuild("bld_ta_1", "img_tenant_active", base.Add(-2*time.Minute), []byte(`{"high":1}`), []byte(`["/tmp/a"]`))
	addBuild("bld_td_1", "img_tenant_draft", base.Add(-1*time.Minute), []byte(`{bad-json`), []byte(`[]`))
	addBuild("bld_pa_2", "img_prj_a_deprecated", base.Add(-1*time.Minute), []byte(`{"high":0}`), []byte(`[]`))
	addBuild("bld_pa_1", "img_prj_a_deprecated", base.Add(-2*time.Minute), []byte(`{"high":2}`), []byte(`[]`))
	addBuild("bld_pb_1", "img_prj_b_active", base.Add(-1*time.Minute), []byte(`{bad-json`), []byte(`[]`))
	addBuild("bld_pbd_1", "img_prj_b_draft", base.Add(-1*time.Minute), []byte(`{bad-json`), []byte(`[]`))
	addBuild("bld_pc_1", "img_prj_c_hidden", base.Add(-1*time.Minute), []byte(`{bad-json`), []byte(`[]`))
	addBuild("bld_orphan", "img_deleted_parent", base.Add(-1*time.Minute), []byte(`{}`), []byte(`[]`))

	return db
}

func TestCustomImageReadsBatch_ListBuilds(t *testing.T) {
	for _, mode := range customImageReadsStoreModes() {
		t.Run(mode.name+"/InvalidPaginationBeforeAuthAndDB", func(t *testing.T) {
			for _, badToken := range []string{
				"!!!not-valid-token!!!",
				pagination.Encode(pagination.Cursor{CreatedAt: "not-a-timestamp", ID: "bld_1"}),
			} {
				db := newCustomImageReadsFixtureDB()
				st, base := mode.make(db)
				svc := NewCustomImageService(st, nil, true)

				_, err := svc.ListBuilds(context.Background(), "img_tenant_active", 10, badToken)
				if errs.From(err).Code != errs.CodeInvalidArgument {
					t.Fatalf("token %q: err = %v (code %s), want InvalidArgument", badToken, err, errs.From(err).Code)
				}
				if base.rtts.Load() != 0 || base.batchCalls.Load() != 0 || base.withScopeCalls.Load() != 0 || db.queries.Load() != 0 {
					t.Fatalf("invalid pagination must hit 0 DB calls: rtts=%d batch=%d withScope=%d queries=%d",
						base.rtts.Load(), base.batchCalls.Load(), base.withScopeCalls.Load(), db.queries.Load())
				}
			}
		})

		t.Run(mode.name+"/TenantAdminAndSuperAdmin_1RTT_DropsRoleQuery_AndPaginates", func(t *testing.T) {
			for _, tc := range []struct {
				name       string
				role       string
				superAdmin bool
			}{
				{name: "TenantAdmin", role: authz.TenantAdmin, superAdmin: false},
				{name: "SuperAdmin", role: "", superAdmin: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					db := newCustomImageReadsFixtureDB()
					st, base := mode.make(db)
					svc := NewCustomImageService(st, nil, true)
					ctx := createInstanceCtx("tnt_1", "usr_admin", tc.role, tc.superAdmin)

					p1, err := svc.ListBuilds(ctx, "img_tenant_active", 1, "")
					if err != nil {
						t.Fatalf("ListBuilds page 1: %v", err)
					}
					if len(p1.Items) != 1 || p1.Items[0].ID != "bld_ta_2" || p1.NextPageToken == "" {
						t.Fatalf("page 1 = %+v, want [bld_ta_2] with NextPageToken", p1)
					}

					wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true, RepeatableRead: true}
					wantOps := []string{"GetCustomImage", "ListCustomImageBuildsPage"}
					if !reflect.DeepEqual(db.snapshotOps(), wantOps) {
						t.Fatalf("ops = %v, want %v", db.snapshotOps(), wantOps)
					}
					if base.writeTxCalls.Load() != 0 {
						t.Fatalf("writeTxCalls = %d, want 0", base.writeTxCalls.Load())
					}
					if mode.batch {
						if base.rtts.Load() != 1 || base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("batch metrics: rtts=%d batch=%d withScope=%d, want 1/1/0",
								base.rtts.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
						}
						if !reflect.DeepEqual(base.batchScopes, []store.Scope{wantScope}) {
							t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
						}
						if !reflect.DeepEqual(base.batchCaptured, [][]string{wantOps}) {
							t.Fatalf("batchCaptured = %v, want [%v]", base.batchCaptured, wantOps)
						}
					} else {
						if !reflect.DeepEqual(base.withScopeScopes, []store.Scope{wantScope}) {
							t.Fatalf("withScopeScopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
						}
					}

					p2, err := svc.ListBuilds(ctx, "img_tenant_active", 1, p1.NextPageToken)
					if err != nil {
						t.Fatalf("ListBuilds page 2: %v", err)
					}
					if len(p2.Items) != 1 || p2.Items[0].ID != "bld_ta_1" || p2.NextPageToken != "" {
						t.Fatalf("page 2 = %+v, want [bld_ta_1] without NextPageToken", p2)
					}
					if len(p2.Items[0].Stripped) != 1 || p2.Items[0].Stripped[0] != "/tmp/a" {
						t.Fatalf("page 2 decoded fields mismatch: %+v", p2.Items[0])
					}
				})
			}
		})

		t.Run(mode.name+"/ProjectAdminOwnProject_1RTT_3Queries", func(t *testing.T) {
			db := newCustomImageReadsFixtureDB()
			st, base := mode.make(db)
			svc := NewCustomImageService(st, nil, true)
			ctx := createInstanceCtx("tnt_1", "usr_padmin", authz.Member, false)

			page, err := svc.ListBuilds(ctx, "img_prj_a_deprecated", 10, "")
			if err != nil {
				t.Fatalf("ListBuilds(img_prj_a_deprecated): %v", err)
			}
			if len(page.Items) != 2 || page.Items[0].ID != "bld_pa_2" || page.Items[1].ID != "bld_pa_1" {
				t.Fatalf("items = %+v, want [bld_pa_2 bld_pa_1]", page.Items)
			}
			wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_padmin", ReadOnly: true, RepeatableRead: true}
			wantOps := []string{"ListProjectRolesOfUser", "GetCustomImage", "ListCustomImageBuildsPage"}
			if !reflect.DeepEqual(db.snapshotOps(), wantOps) {
				t.Fatalf("ops = %v, want %v", db.snapshotOps(), wantOps)
			}
			if mode.batch {
				if base.rtts.Load() != 1 || base.batchCalls.Load() != 1 || !reflect.DeepEqual(base.batchScopes, []store.Scope{wantScope}) {
					t.Fatalf("batch metrics: rtts=%d batch=%d scopes=%+v", base.rtts.Load(), base.batchCalls.Load(), base.batchScopes)
				}
			}
		})

		t.Run(mode.name+"/AuthAndErrorPrecedenceMatrix", func(t *testing.T) {
			for _, tc := range []struct {
				name          string
				userID        string
				tenantRole    string
				imageID       string
				listRolesErr  error
				getImageErr   error
				listBuildsErr error
				wantCode      errs.Code
				wantMsgSubstr string
			}{
				{
					name:          "RolesDBErrorBeatsImageAndBuildsErrors",
					userID:        "usr_padmin",
					tenantRole:    authz.Member,
					imageID:       "img_missing",
					listRolesErr:  errors.New("roles db boom"),
					getImageErr:   errors.New("image db boom"),
					listBuildsErr: errors.New("builds db boom"),
					wantMsgSubstr: "roles db boom",
				},
				{
					name:          "MissingImageBeatsBuildsDBError",
					userID:        "usr_admin",
					tenantRole:    authz.TenantAdmin,
					imageID:       "img_missing",
					listBuildsErr: errors.New("builds db boom"),
					wantCode:      errs.CodeNotFound,
					wantMsgSubstr: "custom image",
				},
				{
					name:          "GetImageDBErrorBeatsBuildsDBError",
					userID:        "usr_admin",
					tenantRole:    authz.TenantAdmin,
					imageID:       "img_tenant_active",
					getImageErr:   errors.New("get image boom"),
					listBuildsErr: errors.New("builds db boom"),
					wantMsgSubstr: "get image boom",
				},
				{
					name:          "HiddenProjectImageNotFoundBeatsBuildsError",
					userID:        "usr_padmin",
					tenantRole:    authz.Member,
					imageID:       "img_prj_c_hidden",
					listBuildsErr: errors.New("builds db boom"),
					wantCode:      errs.CodeNotFound,
					wantMsgSubstr: "custom image",
				},
				{
					name:          "HiddenDraftProjectImageNotFoundBeatsPermissionDenied",
					userID:        "usr_member",
					tenantRole:    authz.Member,
					imageID:       "img_prj_b_draft",
					listBuildsErr: errors.New("builds db boom"),
					wantCode:      errs.CodeNotFound,
					wantMsgSubstr: "custom image",
				},
				{
					name:          "ProjectAdminCannotManageTenantWideActiveImage",
					userID:        "usr_padmin",
					tenantRole:    authz.Member,
					imageID:       "img_tenant_active",
					listBuildsErr: errors.New("builds db boom"),
					wantCode:      errs.CodePermissionDenied,
				},
				{
					name:       "ProjectAdminCannotManageTenantWideDraftImage",
					userID:     "usr_padmin",
					tenantRole: authz.Member,
					imageID:    "img_tenant_draft",
					wantCode:   errs.CodePermissionDenied,
				},
				{
					name:       "ProjectMemberCannotManageVisibleProjectImage",
					userID:     "usr_member",
					tenantRole: authz.Member,
					imageID:    "img_prj_b_active",
					wantCode:   errs.CodePermissionDenied,
				},
				{
					name:          "AuditorCannotSeeHiddenImageWithoutProjectRoles",
					userID:        "usr_auditor",
					tenantRole:    authz.Auditor,
					imageID:       "img_tenant_active",
					wantCode:      errs.CodeNotFound,
					wantMsgSubstr: "custom image",
				},
				{
					name:          "AuthorizedBuildsDBErrorPropagates",
					userID:        "usr_admin",
					tenantRole:    authz.TenantAdmin,
					imageID:       "img_tenant_active",
					listBuildsErr: errors.New("builds query boom"),
					wantMsgSubstr: "builds query boom",
				},
				{
					name:          "AuthorizedCorruptBuildJSONFailsDecode",
					userID:        "usr_admin",
					tenantRole:    authz.TenantAdmin,
					imageID:       "img_tenant_draft",
					wantMsgSubstr: "decode scan summary",
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					db := newCustomImageReadsFixtureDB()
					db.listRolesErr = tc.listRolesErr
					db.getImageErr = tc.getImageErr
					db.listBuildsErr = tc.listBuildsErr
					st, base := mode.make(db)
					svc := NewCustomImageService(st, nil, true)
					ctx := createInstanceCtx("tnt_1", tc.userID, tc.tenantRole, false)

					got, err := svc.ListBuilds(ctx, tc.imageID, 10, "")
					if err == nil {
						t.Fatalf("expected error, got %+v", got)
					}
					if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
						t.Fatalf("code = %s (%v), want %s", errs.From(err).Code, err, tc.wantCode)
					}
					if tc.wantMsgSubstr != "" && !strings.Contains(err.Error(), tc.wantMsgSubstr) {
						t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantMsgSubstr)
					}
					if base.writeTxCalls.Load() != 0 {
						t.Fatalf("writeTxCalls = %d, want 0", base.writeTxCalls.Load())
					}
					if mode.batch && base.rtts.Load() != 1 {
						t.Fatalf("batch rtts = %d, want 1", base.rtts.Load())
					}
				})
			}
		})
	}
}

func TestCustomImageReadsBatch_GetBuild(t *testing.T) {
	for _, mode := range customImageReadsStoreModes() {
		t.Run(mode.name+"/TenantAdminAndSuperAdmin_2RTTs_2Queries", func(t *testing.T) {
			for _, tc := range []struct {
				name       string
				role       string
				superAdmin bool
			}{
				{name: "TenantAdmin", role: authz.TenantAdmin, superAdmin: false},
				{name: "SuperAdmin", role: "", superAdmin: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					db := newCustomImageReadsFixtureDB()
					st, base := mode.make(db)
					svc := NewCustomImageService(st, nil, true)
					ctx := createInstanceCtx("tnt_1", "usr_admin", tc.role, tc.superAdmin)

					got, err := svc.GetBuild(ctx, "bld_ta_1")
					if err != nil {
						t.Fatalf("GetBuild(bld_ta_1): %v", err)
					}
					if got.ID != "bld_ta_1" || got.CustomImageID != "img_tenant_active" || len(got.Stripped) != 1 || got.Stripped[0] != "/tmp/a" {
						t.Fatalf("unexpected build view: %+v", got)
					}
					wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true}
					wantOps := []string{"GetCustomImageBuild", "GetCustomImage"}
					if !reflect.DeepEqual(db.snapshotOps(), wantOps) {
						t.Fatalf("ops = %v, want %v", db.snapshotOps(), wantOps)
					}
					if base.writeTxCalls.Load() != 0 {
						t.Fatalf("writeTxCalls = %d, want 0", base.writeTxCalls.Load())
					}
					if mode.batch {
						if base.rtts.Load() != 2 || base.batchCalls.Load() != 2 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("batch metrics: rtts=%d batch=%d withScope=%d, want 2/2/0",
								base.rtts.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
						}
						if !reflect.DeepEqual(base.batchScopes, []store.Scope{wantScope, wantScope}) {
							t.Fatalf("batchScopes = %+v, want 2x %+v", base.batchScopes, wantScope)
						}
						wantCaptured := [][]string{{"GetCustomImageBuild"}, {"GetCustomImage"}}
						if !reflect.DeepEqual(base.batchCaptured, wantCaptured) {
							t.Fatalf("batchCaptured = %v, want %v", base.batchCaptured, wantCaptured)
						}
					} else {
						if !reflect.DeepEqual(base.withScopeScopes, []store.Scope{wantScope, wantScope}) {
							t.Fatalf("withScopeScopes = %+v, want 2x %+v", base.withScopeScopes, wantScope)
						}
					}
				})
			}
		})

		t.Run(mode.name+"/ProjectAdminOwnProject_2RTTs_3Queries", func(t *testing.T) {
			db := newCustomImageReadsFixtureDB()
			st, base := mode.make(db)
			svc := NewCustomImageService(st, nil, true)
			ctx := createInstanceCtx("tnt_1", "usr_padmin", authz.Member, false)

			got, err := svc.GetBuild(ctx, "bld_pa_2")
			if err != nil {
				t.Fatalf("GetBuild(bld_pa_2): %v", err)
			}
			if got.ID != "bld_pa_2" || got.CustomImageID != "img_prj_a_deprecated" {
				t.Fatalf("unexpected build view: %+v", got)
			}
			wantOps := []string{"ListProjectRolesOfUser", "GetCustomImageBuild", "GetCustomImage"}
			if !reflect.DeepEqual(db.snapshotOps(), wantOps) {
				t.Fatalf("ops = %v, want %v", db.snapshotOps(), wantOps)
			}
			if mode.batch {
				wantCaptured := [][]string{{"ListProjectRolesOfUser", "GetCustomImageBuild"}, {"GetCustomImage"}}
				if base.rtts.Load() != 2 || !reflect.DeepEqual(base.batchCaptured, wantCaptured) {
					t.Fatalf("rtts=%d captured=%v, want 2 / %v", base.rtts.Load(), base.batchCaptured, wantCaptured)
				}
			}
		})

		t.Run(mode.name+"/MissingBuild_1RTT_SkipsStage2", func(t *testing.T) {
			for _, tc := range []struct {
				name       string
				userID     string
				tenantRole string
				wantOps    []string
			}{
				{
					name:       "TenantAdmin",
					userID:     "usr_admin",
					tenantRole: authz.TenantAdmin,
					wantOps:    []string{"GetCustomImageBuild"},
				},
				{
					name:       "NonAdmin",
					userID:     "usr_padmin",
					tenantRole: authz.Member,
					wantOps:    []string{"ListProjectRolesOfUser", "GetCustomImageBuild"},
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					db := newCustomImageReadsFixtureDB()
					db.getImageErr = errors.New("stage 2 must not run")
					st, base := mode.make(db)
					svc := NewCustomImageService(st, nil, true)
					ctx := createInstanceCtx("tnt_1", tc.userID, tc.tenantRole, false)

					_, err := svc.GetBuild(ctx, "bld_missing")
					if errs.From(err).Code != errs.CodeNotFound || !strings.Contains(err.Error(), "custom image build") {
						t.Fatalf("err = %v (code %s), want NotFound(custom image build)", err, errs.From(err).Code)
					}
					if !reflect.DeepEqual(db.snapshotOps(), tc.wantOps) {
						t.Fatalf("ops = %v, want %v", db.snapshotOps(), tc.wantOps)
					}
					if mode.batch && base.rtts.Load() != 1 {
						t.Fatalf("missing build rtts = %d, want 1", base.rtts.Load())
					}
				})
			}
		})

		t.Run(mode.name+"/MaskingAndErrorPrecedenceMatrix", func(t *testing.T) {
			for _, tc := range []struct {
				name          string
				userID        string
				tenantRole    string
				buildID       string
				listRolesErr  error
				getBuildErr   error
				getImageErr   error
				wantCode      errs.Code
				wantMsgSubstr string
				wantBatchRTTs int64
			}{
				{
					name:          "RolesDBErrorBeatsMissingBuild",
					userID:        "usr_padmin",
					tenantRole:    authz.Member,
					buildID:       "bld_missing",
					listRolesErr:  errors.New("roles stage1 boom"),
					wantMsgSubstr: "roles stage1 boom",
					wantBatchRTTs: 1,
				},
				{
					name:          "GetBuildDBErrorSkipsStage2",
					userID:        "usr_admin",
					tenantRole:    authz.TenantAdmin,
					buildID:       "bld_ta_1",
					getBuildErr:   errors.New("build stage1 boom"),
					getImageErr:   errors.New("stage2 must not run"),
					wantMsgSubstr: "build stage1 boom",
					wantBatchRTTs: 1,
				},
				{
					name:          "MissingParentImageMaskedAsBuildNotFound",
					userID:        "usr_admin",
					tenantRole:    authz.TenantAdmin,
					buildID:       "bld_orphan",
					wantCode:      errs.CodeNotFound,
					wantMsgSubstr: "custom image build",
					wantBatchRTTs: 2,
				},
				{
					name:          "Stage2GetImageDBErrorNotMasked",
					userID:        "usr_admin",
					tenantRole:    authz.TenantAdmin,
					buildID:       "bld_ta_1",
					getImageErr:   errors.New("image stage2 boom"),
					wantMsgSubstr: "image stage2 boom",
					wantBatchRTTs: 2,
				},
				{
					name:          "HiddenProjectParentMaskedAsBuildNotFoundBeforeDecode",
					userID:        "usr_padmin",
					tenantRole:    authz.Member,
					buildID:       "bld_pc_1",
					wantCode:      errs.CodeNotFound,
					wantMsgSubstr: "custom image build",
					wantBatchRTTs: 2,
				},
				{
					name:          "HiddenDraftProjectParentMaskedAsBuildNotFoundBeforeDecode",
					userID:        "usr_member",
					tenantRole:    authz.Member,
					buildID:       "bld_pbd_1",
					wantCode:      errs.CodeNotFound,
					wantMsgSubstr: "custom image build",
					wantBatchRTTs: 2,
				},
				{
					name:          "ProjectAdminDeniedOnTenantWideImageBuildBeforeDecode",
					userID:        "usr_padmin",
					tenantRole:    authz.Member,
					buildID:       "bld_td_1",
					wantCode:      errs.CodePermissionDenied,
					wantBatchRTTs: 2,
				},
				{
					name:          "ProjectMemberDeniedOnVisibleProjectImageBuildBeforeDecode",
					userID:        "usr_member",
					tenantRole:    authz.Member,
					buildID:       "bld_pb_1",
					wantCode:      errs.CodePermissionDenied,
					wantBatchRTTs: 2,
				},
				{
					name:          "AuthorizedCorruptBuildJSONFailsDecode",
					userID:        "usr_admin",
					tenantRole:    authz.TenantAdmin,
					buildID:       "bld_td_1",
					wantMsgSubstr: "decode scan summary",
					wantBatchRTTs: 2,
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					db := newCustomImageReadsFixtureDB()
					db.listRolesErr = tc.listRolesErr
					db.getBuildErr = tc.getBuildErr
					db.getImageErr = tc.getImageErr
					st, base := mode.make(db)
					svc := NewCustomImageService(st, nil, true)
					ctx := createInstanceCtx("tnt_1", tc.userID, tc.tenantRole, false)

					got, err := svc.GetBuild(ctx, tc.buildID)
					if err == nil {
						t.Fatalf("expected error, got %+v", got)
					}
					if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
						t.Fatalf("code = %s (%v), want %s", errs.From(err).Code, err, tc.wantCode)
					}
					if tc.wantMsgSubstr != "" && !strings.Contains(err.Error(), tc.wantMsgSubstr) {
						t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantMsgSubstr)
					}
					if tc.wantCode == errs.CodeNotFound && strings.Contains(err.Error(), "custom image not found") {
						t.Fatalf("parent image NotFound must be masked as custom image build, got %q", err.Error())
					}
					if base.writeTxCalls.Load() != 0 {
						t.Fatalf("writeTxCalls = %d, want 0", base.writeTxCalls.Load())
					}
					if mode.batch && base.rtts.Load() != tc.wantBatchRTTs {
						t.Fatalf("batch rtts = %d, want %d", base.rtts.Load(), tc.wantBatchRTTs)
					}
				})
			}
		})
	}
}

func TestCustomImageReadsBatch_ListRevisions(t *testing.T) {
	for _, mode := range customImageReadsStoreModes() {
		t.Run(mode.name+"/TenantAdminAndSuperAdmin_1RTT_2Queries", func(t *testing.T) {
			for _, tc := range []struct {
				name       string
				role       string
				superAdmin bool
			}{
				{name: "TenantAdmin", role: authz.TenantAdmin, superAdmin: false},
				{name: "SuperAdmin", role: "", superAdmin: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					db := newCustomImageReadsFixtureDB()
					st, base := mode.make(db)
					svc := NewCustomImageService(st, nil, true)
					ctx := createInstanceCtx("tnt_1", "usr_admin", tc.role, tc.superAdmin)

					revs, err := svc.ListRevisions(ctx, "img_tenant_active")
					if err != nil {
						t.Fatalf("ListRevisions(img_tenant_active): %v", err)
					}
					if len(revs) != 2 || revs[0].Revision != 2 || revs[1].Revision != 1 {
						t.Fatalf("revs = %+v, want [rev2 rev1]", revs)
					}
					wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true, RepeatableRead: true}
					wantOps := []string{"GetCustomImage", "ListCustomImageRevisions"}
					if !reflect.DeepEqual(db.snapshotOps(), wantOps) {
						t.Fatalf("ops = %v, want %v", db.snapshotOps(), wantOps)
					}
					if mode.batch {
						if base.rtts.Load() != 1 || base.batchCalls.Load() != 1 || !reflect.DeepEqual(base.batchScopes, []store.Scope{wantScope}) {
							t.Fatalf("batch metrics: rtts=%d batch=%d scopes=%+v", base.rtts.Load(), base.batchCalls.Load(), base.batchScopes)
						}
					}

					empty, err := svc.ListRevisions(ctx, "img_empty_revs")
					if err != nil {
						t.Fatalf("ListRevisions(img_empty_revs): %v", err)
					}
					if empty == nil || len(empty) != 0 {
						t.Fatalf("empty revisions = %#v, want non-nil empty slice", empty)
					}
				})
			}
		})

		t.Run(mode.name+"/ProjectAdminRevisionReaderAccessOnTenantWideAndOwnProject_1RTT", func(t *testing.T) {
			for _, imageID := range []string{"img_tenant_active", "img_tenant_draft", "img_prj_a_deprecated"} {
				t.Run(imageID, func(t *testing.T) {
					db := newCustomImageReadsFixtureDB()
					st, base := mode.make(db)
					svc := NewCustomImageService(st, nil, true)
					ctx := createInstanceCtx("tnt_1", "usr_padmin", authz.Member, false)

					revs, err := svc.ListRevisions(ctx, imageID)
					if err != nil {
						t.Fatalf("ListRevisions(%s): %v", imageID, err)
					}
					if len(revs) == 0 {
						t.Fatalf("expected revisions for %s, got empty", imageID)
					}
					wantOps := []string{"ListProjectRolesOfUser", "GetCustomImage", "ListCustomImageRevisions"}
					if !reflect.DeepEqual(db.snapshotOps(), wantOps) {
						t.Fatalf("ops = %v, want %v", db.snapshotOps(), wantOps)
					}
					if mode.batch && base.rtts.Load() != 1 {
						t.Fatalf("batch rtts = %d, want 1", base.rtts.Load())
					}
				})
			}
		})

		t.Run(mode.name+"/AuthAndErrorPrecedenceMatrix", func(t *testing.T) {
			for _, tc := range []struct {
				name             string
				userID           string
				tenantRole       string
				imageID          string
				listRolesErr     error
				listRevisionsErr error
				wantCode         errs.Code
				wantMsgSubstr    string
			}{
				{
					name:             "RolesDBErrorBeatsImageAndRevisionsErrors",
					userID:           "usr_padmin",
					tenantRole:       authz.Member,
					imageID:          "img_missing",
					listRolesErr:     errors.New("roles list boom"),
					listRevisionsErr: errors.New("revs boom"),
					wantMsgSubstr:    "roles list boom",
				},
				{
					name:             "MissingImageBeatsRevisionsError",
					userID:           "usr_admin",
					tenantRole:       authz.TenantAdmin,
					imageID:          "img_missing",
					listRevisionsErr: errors.New("revs boom"),
					wantCode:         errs.CodeNotFound,
					wantMsgSubstr:    "custom image",
				},
				{
					name:             "HiddenProjectImageNotFoundBeatsCorruptSpecAndRevsError",
					userID:           "usr_padmin",
					tenantRole:       authz.Member,
					imageID:          "img_prj_c_hidden",
					listRevisionsErr: errors.New("revs boom"),
					wantCode:         errs.CodeNotFound,
					wantMsgSubstr:    "custom image",
				},
				{
					name:          "TenantImageRestrictedToOtherProjectDraftIsHidden",
					userID:        "usr_padmin",
					tenantRole:    authz.Member,
					imageID:       "img_tenant_b_draft",
					wantCode:      errs.CodeNotFound,
					wantMsgSubstr: "custom image",
				},
				{
					name:             "TenantImageRestrictedToMemberOnlyProjectDeniedForProjectAdminOfOtherProject",
					userID:           "usr_padmin",
					tenantRole:       authz.Member,
					imageID:          "img_tenant_b_active",
					listRevisionsErr: errors.New("revs boom"),
					wantCode:         errs.CodePermissionDenied,
				},
				{
					name:             "ProjectMemberDeniedOnVisibleProjectImage",
					userID:           "usr_member",
					tenantRole:       authz.Member,
					imageID:          "img_prj_b_active",
					listRevisionsErr: errors.New("revs boom"),
					wantCode:         errs.CodePermissionDenied,
				},
				{
					name:             "ProjectMemberDeniedOnVisibleTenantWideImage",
					userID:           "usr_member",
					tenantRole:       authz.Member,
					imageID:          "img_tenant_active",
					listRevisionsErr: errors.New("revs boom"),
					wantCode:         errs.CodePermissionDenied,
				},
				{
					name:          "MemberWithNoRolesGetsNotFoundOnTenantWideImage",
					userID:        "usr_noroles",
					tenantRole:    authz.Member,
					imageID:       "img_tenant_active",
					wantCode:      errs.CodeNotFound,
					wantMsgSubstr: "custom image",
				},
				{
					name:             "AuthorizedRevisionsDBErrorPropagates",
					userID:           "usr_admin",
					tenantRole:       authz.TenantAdmin,
					imageID:          "img_tenant_active",
					listRevisionsErr: errors.New("revisions db boom"),
					wantMsgSubstr:    "revisions db boom",
				},
				{
					name:          "AuthorizedCorruptRevisionSpecFailsDecode",
					userID:        "usr_admin",
					tenantRole:    authz.TenantAdmin,
					imageID:       "img_prj_c_hidden",
					wantMsgSubstr: "decode spec",
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					db := newCustomImageReadsFixtureDB()
					db.listRolesErr = tc.listRolesErr
					db.listRevisionsErr = tc.listRevisionsErr
					st, base := mode.make(db)
					svc := NewCustomImageService(st, nil, true)
					ctx := createInstanceCtx("tnt_1", tc.userID, tc.tenantRole, false)

					got, err := svc.ListRevisions(ctx, tc.imageID)
					if err == nil {
						t.Fatalf("expected error, got %+v", got)
					}
					if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
						t.Fatalf("code = %s (%v), want %s", errs.From(err).Code, err, tc.wantCode)
					}
					if tc.wantMsgSubstr != "" && !strings.Contains(err.Error(), tc.wantMsgSubstr) {
						t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantMsgSubstr)
					}
					if base.writeTxCalls.Load() != 0 {
						t.Fatalf("writeTxCalls = %d, want 0", base.writeTxCalls.Load())
					}
					if mode.batch && base.rtts.Load() != 1 {
						t.Fatalf("batch rtts = %d, want 1", base.rtts.Load())
					}
				})
			}
		})
	}
}

func TestCustomImageReadsBatch_GetRevision(t *testing.T) {
	for _, mode := range customImageReadsStoreModes() {
		t.Run(mode.name+"/TenantAdminAndSuperAdmin_1RTT_2Queries", func(t *testing.T) {
			for _, tc := range []struct {
				name       string
				role       string
				superAdmin bool
			}{
				{name: "TenantAdmin", role: authz.TenantAdmin, superAdmin: false},
				{name: "SuperAdmin", role: "", superAdmin: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					db := newCustomImageReadsFixtureDB()
					st, base := mode.make(db)
					svc := NewCustomImageService(st, nil, true)
					ctx := createInstanceCtx("tnt_1", "usr_admin", tc.role, tc.superAdmin)

					rev, err := svc.GetRevision(ctx, "img_tenant_active", 2)
					if err != nil {
						t.Fatalf("GetRevision: %v", err)
					}
					if rev.Revision != 2 || rev.CustomImageID != "img_tenant_active" || !slices.Equal(rev.SpecDoc.Apt, []string{"ripgrep"}) {
						t.Fatalf("unexpected revision view: %+v", rev)
					}
					wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true, RepeatableRead: true}
					wantOps := []string{"GetCustomImage", "GetCustomImageRevision"}
					if !reflect.DeepEqual(db.snapshotOps(), wantOps) {
						t.Fatalf("ops = %v, want %v", db.snapshotOps(), wantOps)
					}
					if mode.batch {
						if base.rtts.Load() != 1 || base.batchCalls.Load() != 1 || !reflect.DeepEqual(base.batchScopes, []store.Scope{wantScope}) {
							t.Fatalf("batch metrics: rtts=%d batch=%d scopes=%+v", base.rtts.Load(), base.batchCalls.Load(), base.batchScopes)
						}
					}
				})
			}
		})

		t.Run(mode.name+"/ProjectAdminRevisionReaderAccessOnTenantWideAndOwnProject_1RTT", func(t *testing.T) {
			for _, tc := range []struct {
				imageID string
				rev     int32
			}{
				{imageID: "img_tenant_active", rev: 2},
				{imageID: "img_tenant_draft", rev: 1},
				{imageID: "img_prj_a_deprecated", rev: 1},
			} {
				t.Run(tc.imageID, func(t *testing.T) {
					db := newCustomImageReadsFixtureDB()
					st, base := mode.make(db)
					svc := NewCustomImageService(st, nil, true)
					ctx := createInstanceCtx("tnt_1", "usr_padmin", authz.Member, false)

					got, err := svc.GetRevision(ctx, tc.imageID, tc.rev)
					if err != nil {
						t.Fatalf("GetRevision(%s/%d): %v", tc.imageID, tc.rev, err)
					}
					if got.Revision != tc.rev || got.CustomImageID != tc.imageID {
						t.Fatalf("unexpected revision: %+v", got)
					}
					wantOps := []string{"ListProjectRolesOfUser", "GetCustomImage", "GetCustomImageRevision"}
					if !reflect.DeepEqual(db.snapshotOps(), wantOps) {
						t.Fatalf("ops = %v, want %v", db.snapshotOps(), wantOps)
					}
					if mode.batch && base.rtts.Load() != 1 {
						t.Fatalf("batch rtts = %d, want 1", base.rtts.Load())
					}
				})
			}
		})

		t.Run(mode.name+"/AuthAndMissingRevisionPrecedenceMatrix", func(t *testing.T) {
			for _, tc := range []struct {
				name            string
				userID          string
				tenantRole      string
				imageID         string
				revision        int32
				listRolesErr    error
				getRevErr       error
				wantCode        errs.Code
				wantMsgSubstr   string
				forbidMsgSubstr string
			}{
				{
					name:          "AuthorizedMissingRevisionReturnsRevisionNotFound",
					userID:        "usr_admin",
					tenantRole:    authz.TenantAdmin,
					imageID:       "img_tenant_active",
					revision:      99,
					wantCode:      errs.CodeNotFound,
					wantMsgSubstr: "custom image revision",
				},
				{
					name:          "ProjectAdminMissingRevisionOnTenantWideImageReturnsRevisionNotFound",
					userID:        "usr_padmin",
					tenantRole:    authz.Member,
					imageID:       "img_tenant_active",
					revision:      99,
					wantCode:      errs.CodeNotFound,
					wantMsgSubstr: "custom image revision",
				},
				{
					name:            "UnauthorizedMemberPermissionDeniedBeatsMissingRevisionNotFound",
					userID:          "usr_member",
					tenantRole:      authz.Member,
					imageID:         "img_prj_b_active",
					revision:        99,
					wantCode:        errs.CodePermissionDenied,
					forbidMsgSubstr: "custom image revision",
				},
				{
					name:            "UnauthorizedMemberOnTenantWideImagePermissionDeniedBeatsMissingRevisionNotFound",
					userID:          "usr_member",
					tenantRole:      authz.Member,
					imageID:         "img_tenant_active",
					revision:        99,
					wantCode:        errs.CodePermissionDenied,
					forbidMsgSubstr: "custom image revision",
				},
				{
					name:            "ProjectAdminOfOtherProjectPermissionDeniedBeatsMissingRevisionNotFound",
					userID:          "usr_padmin",
					tenantRole:      authz.Member,
					imageID:         "img_tenant_b_active",
					revision:        99,
					wantCode:        errs.CodePermissionDenied,
					forbidMsgSubstr: "custom image revision",
				},
				{
					name:       "UnauthorizedPermissionDeniedBeatsGetRevisionDBError",
					userID:     "usr_member",
					tenantRole: authz.Member,
					imageID:    "img_prj_b_active",
					revision:   1,
					getRevErr:  errors.New("rev db boom"),
					wantCode:   errs.CodePermissionDenied,
				},
				{
					name:            "HiddenProjectImageParentNotFoundBeatsMissingRevision",
					userID:          "usr_padmin",
					tenantRole:      authz.Member,
					imageID:         "img_prj_c_hidden",
					revision:        99,
					wantCode:        errs.CodeNotFound,
					wantMsgSubstr:   "custom image",
					forbidMsgSubstr: "custom image revision",
				},
				{
					name:            "HiddenProjectImageParentNotFoundBeatsCorruptSpec",
					userID:          "usr_padmin",
					tenantRole:      authz.Member,
					imageID:         "img_prj_c_hidden",
					revision:        1,
					wantCode:        errs.CodeNotFound,
					wantMsgSubstr:   "custom image",
					forbidMsgSubstr: "custom image revision",
				},
				{
					name:            "MissingParentImageParentNotFoundBeatsMissingRevision",
					userID:          "usr_admin",
					tenantRole:      authz.TenantAdmin,
					imageID:         "img_missing",
					revision:        99,
					wantCode:        errs.CodeNotFound,
					wantMsgSubstr:   "custom image",
					forbidMsgSubstr: "custom image revision",
				},
				{
					name:          "RolesDBErrorBeatsParentAndRevisionNotFound",
					userID:        "usr_padmin",
					tenantRole:    authz.Member,
					imageID:       "img_missing",
					revision:      99,
					listRolesErr:  errors.New("roles getrev boom"),
					wantMsgSubstr: "roles getrev boom",
				},
				{
					name:          "AuthorizedGetRevisionDBErrorPropagates",
					userID:        "usr_admin",
					tenantRole:    authz.TenantAdmin,
					imageID:       "img_tenant_active",
					revision:      1,
					getRevErr:     errors.New("get rev db boom"),
					wantMsgSubstr: "get rev db boom",
				},
				{
					name:          "AuthorizedCorruptSpecFailsDecode",
					userID:        "usr_admin",
					tenantRole:    authz.TenantAdmin,
					imageID:       "img_prj_c_hidden",
					revision:      1,
					wantMsgSubstr: "decode spec",
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					db := newCustomImageReadsFixtureDB()
					db.listRolesErr = tc.listRolesErr
					db.getRevisionErr = tc.getRevErr
					st, base := mode.make(db)
					svc := NewCustomImageService(st, nil, true)
					ctx := createInstanceCtx("tnt_1", tc.userID, tc.tenantRole, false)

					got, err := svc.GetRevision(ctx, tc.imageID, tc.revision)
					if err == nil {
						t.Fatalf("expected error, got %+v", got)
					}
					if tc.wantCode != "" && errs.From(err).Code != tc.wantCode {
						t.Fatalf("code = %s (%v), want %s", errs.From(err).Code, err, tc.wantCode)
					}
					if tc.wantMsgSubstr != "" && !strings.Contains(err.Error(), tc.wantMsgSubstr) {
						t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantMsgSubstr)
					}
					if tc.forbidMsgSubstr != "" && strings.Contains(err.Error(), tc.forbidMsgSubstr) {
						t.Fatalf("err = %q must not contain %q", err.Error(), tc.forbidMsgSubstr)
					}
					if base.writeTxCalls.Load() != 0 {
						t.Fatalf("writeTxCalls = %d, want 0", base.writeTxCalls.Load())
					}
					if mode.batch && base.rtts.Load() != 1 {
						t.Fatalf("batch rtts = %d, want 1", base.rtts.Load())
					}
				})
			}
		})
	}
}

func TestCustomImageReadsBatch_Render(t *testing.T) {
	for _, mode := range customImageReadsStoreModes() {
		t.Run(mode.name+"/TenantAdminAndSuperAdmin_1RTT_2Queries_SecretScanScopeParity", func(t *testing.T) {
			for _, tc := range []struct {
				name          string
				role          string
				superAdmin    bool
				imagePolicy   string
				spec          domain.CustomImageSpec
				wantValid     bool
				wantViolation string
			}{
				{
					name:        "TenantAdmin_ValidSpec_DefaultScope",
					role:        authz.TenantAdmin,
					imagePolicy: `{}`,
					spec:        validRenderSpec(),
					wantValid:   true,
				},
				{
					name:        "SuperAdmin_ValidSpec_DefaultScope",
					role:        "",
					superAdmin:  true,
					imagePolicy: `{}`,
					spec:        validRenderSpec(),
					wantValid:   true,
				},
				{
					name:          "TenantAdmin_RunSecretBlockedUnderDefaultFilesEnvRun",
					role:          authz.TenantAdmin,
					imagePolicy:   `{}`,
					spec:          secretRunRenderSpec(),
					wantValid:     false,
					wantViolation: "run[0]",
				},
				{
					name:        "TenantAdmin_RunSecretAllowedUnderFilesOnlyPolicy",
					role:        authz.TenantAdmin,
					imagePolicy: `{"secret_scan_scope":"files_only"}`,
					spec:        secretRunRenderSpec(),
					wantValid:   true,
				},
				{
					name:        "TenantAdmin_FileSecretStillBlockedUnderFilesOnlyPolicy",
					role:        authz.TenantAdmin,
					imagePolicy: `{"secret_scan_scope":"files_only"}`,
					spec: domain.CustomImageSpec{
						Version: domain.CustomImageSpecVersion,
						Files:   []domain.CustomImageFile{{Path: "/etc/npmrc", Content: "//registry.npmjs.org/:_authToken=abc"}},
					},
					wantValid:     false,
					wantViolation: "files[0].content",
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					db := newCustomImageReadsFixtureDB()
					ten := db.tenants["tnt_1"]
					ten.ImagePolicy = []byte(tc.imagePolicy)
					db.tenants["tnt_1"] = ten

					st, base := mode.make(db)
					svc := NewCustomImageService(st, nil, true)
					ctx := createInstanceCtx("tnt_1", "usr_admin", tc.role, tc.superAdmin)

					got, err := svc.Render(ctx, tc.spec)
					if err != nil {
						t.Fatalf("Render: %v", err)
					}
					if got.Valid != tc.wantValid {
						t.Fatalf("Valid = %v, want %v (violations=%+v)", got.Valid, tc.wantValid, got.Violations)
					}
					if got.SpecHash != tc.spec.Hash() {
						t.Fatalf("SpecHash = %q, want %q", got.SpecHash, tc.spec.Hash())
					}
					if tc.wantValid {
						if got.Dockerfile == "" || got.Violations == nil || len(got.Violations) != 0 {
							t.Fatalf("valid render mismatch: %+v", got)
						}
					} else {
						if len(got.Violations) == 0 || got.Violations[0].Field != tc.wantViolation || got.Dockerfile != "" {
							t.Fatalf("invalid render mismatch: %+v, want violation %q", got, tc.wantViolation)
						}
					}

					wantScope := store.Scope{TenantID: "tnt_1", UserID: "usr_admin", ReadOnly: true}
					wantOps := []string{"GetPlatformSettings", "GetTenant"}
					if !reflect.DeepEqual(db.snapshotOps(), wantOps) {
						t.Fatalf("ops = %v, want %v", db.snapshotOps(), wantOps)
					}
					if db.projectRoleQueries.Load() != 0 {
						t.Fatalf("admin Render must not query ListProjectRolesOfUser, got %d", db.projectRoleQueries.Load())
					}
					if base.writeTxCalls.Load() != 0 {
						t.Fatalf("writeTxCalls = %d, want 0", base.writeTxCalls.Load())
					}
					if mode.batch {
						if base.rtts.Load() != 1 || base.batchCalls.Load() != 1 || base.withScopeCalls.Load() != 0 {
							t.Fatalf("batch metrics: rtts=%d batch=%d withScope=%d, want 1/1/0",
								base.rtts.Load(), base.batchCalls.Load(), base.withScopeCalls.Load())
						}
						if !reflect.DeepEqual(base.batchScopes, []store.Scope{wantScope}) {
							t.Fatalf("batchScopes = %+v, want [%+v]", base.batchScopes, wantScope)
						}
						if !reflect.DeepEqual(base.batchCaptured, [][]string{wantOps}) {
							t.Fatalf("batchCaptured = %v, want [%v]", base.batchCaptured, wantOps)
						}
					} else {
						if !reflect.DeepEqual(base.withScopeScopes, []store.Scope{wantScope}) {
							t.Fatalf("withScopeScopes = %+v, want [%+v]", base.withScopeScopes, wantScope)
						}
					}
				})
			}
		})

		t.Run(mode.name+"/ProjectAdmin_2RTTs_3Queries_RespectsSecretScanScope", func(t *testing.T) {
			db := newCustomImageReadsFixtureDB()
			ten := db.tenants["tnt_1"]
			ten.ImagePolicy = []byte(`{"secret_scan_scope":"files_only"}`)
			db.tenants["tnt_1"] = ten

			st, base := mode.make(db)
			svc := NewCustomImageService(st, nil, true)
			ctx := createInstanceCtx("tnt_1", "usr_padmin", authz.Member, false)

			got, err := svc.Render(ctx, secretRunRenderSpec())
			if err != nil {
				t.Fatalf("project_admin Render: %v", err)
			}
			if !got.Valid || got.Dockerfile == "" || len(got.Violations) != 0 {
				t.Fatalf("project_admin Render under files_only = %+v, want valid", got)
			}
			wantOps := []string{"ListProjectRolesOfUser", "GetPlatformSettings", "GetTenant"}
			if !reflect.DeepEqual(db.snapshotOps(), wantOps) {
				t.Fatalf("ops = %v, want %v", db.snapshotOps(), wantOps)
			}
			if base.writeTxCalls.Load() != 0 {
				t.Fatalf("writeTxCalls = %d, want 0", base.writeTxCalls.Load())
			}
			if mode.batch {
				wantCaptured := [][]string{{"ListProjectRolesOfUser"}, {"GetPlatformSettings", "GetTenant"}}
				if base.rtts.Load() != 2 || base.batchCalls.Load() != 2 || !reflect.DeepEqual(base.batchCaptured, wantCaptured) {
					t.Fatalf("rtts=%d batches=%d captured=%v, want 2/2/%v",
						base.rtts.Load(), base.batchCalls.Load(), base.batchCaptured, wantCaptured)
				}
			}
		})

		t.Run(mode.name+"/UnauthorizedNonAdmin_1RTT_ZeroSettingsReads", func(t *testing.T) {
			for _, tc := range []struct {
				name       string
				userID     string
				tenantRole string
			}{
				{name: "ProjectMemberOnly", userID: "usr_member", tenantRole: authz.Member},
				{name: "MemberNoProjects", userID: "usr_noroles", tenantRole: authz.Member},
				{name: "AuditorNoProjectAdmin", userID: "usr_auditor", tenantRole: authz.Auditor},
			} {
				t.Run(tc.name, func(t *testing.T) {
					db := newCustomImageReadsFixtureDB()
					db.platformSettingsErr = errors.New("settings must not be read")
					db.getTenantErr = errors.New("tenant must not be read")
					st, base := mode.make(db)
					svc := NewCustomImageService(st, nil, true)
					ctx := createInstanceCtx("tnt_1", tc.userID, tc.tenantRole, false)

					got, err := svc.Render(ctx, validRenderSpec())
					if errs.From(err).Code != errs.CodePermissionDenied {
						t.Fatalf("err = %v (code %s), want PermissionDenied (got=%+v)", err, errs.From(err).Code, got)
					}
					if db.settingsQueries.Load() != 0 || db.tenantQueries.Load() != 0 {
						t.Fatalf("unauthorized Render must make 0 settings/tenant queries, got settings=%d tenant=%d",
							db.settingsQueries.Load(), db.tenantQueries.Load())
					}
					wantOps := []string{"ListProjectRolesOfUser"}
					if !reflect.DeepEqual(db.snapshotOps(), wantOps) {
						t.Fatalf("ops = %v, want %v", db.snapshotOps(), wantOps)
					}
					if base.writeTxCalls.Load() != 0 {
						t.Fatalf("writeTxCalls = %d, want 0", base.writeTxCalls.Load())
					}
					if mode.batch && (base.rtts.Load() != 1 || base.batchCalls.Load() != 1) {
						t.Fatalf("unauthorized Render batch metrics: rtts=%d batch=%d, want 1/1",
							base.rtts.Load(), base.batchCalls.Load())
					}
				})
			}
		})

		t.Run(mode.name+"/ErrorPrecedenceMatrix", func(t *testing.T) {
			for _, tc := range []struct {
				name                string
				userID              string
				tenantRole          string
				listRolesErr        error
				platformSettingsErr error
				badPlatformJSON     bool
				getTenantErr        error
				badTenantPolicyJSON bool
				wantMsgSubstr       string
				wantSettingsReads   int64
				wantBatchRTTs       int64
			}{
				{
					name:                "RolesErrorSkipsSettingsStage",
					userID:              "usr_padmin",
					tenantRole:          authz.Member,
					listRolesErr:        errors.New("render roles boom"),
					platformSettingsErr: errors.New("must not run"),
					wantMsgSubstr:       "render roles boom",
					wantSettingsReads:   0,
					wantBatchRTTs:       1,
				},
				{
					name:                "PlatformSettingsErrorBeatsTenantError",
					userID:              "usr_admin",
					tenantRole:          authz.TenantAdmin,
					platformSettingsErr: errors.New("platform settings boom"),
					getTenantErr:        errors.New("tenant boom"),
					wantMsgSubstr:       "platform settings boom",
					wantSettingsReads:   1,
					wantBatchRTTs:       1,
				},
				{
					name:              "InvalidPlatformSettingsJSONBeatsTenantError",
					userID:            "usr_admin",
					tenantRole:        authz.TenantAdmin,
					badPlatformJSON:   true,
					getTenantErr:      errors.New("tenant boom"),
					wantMsgSubstr:     "decode platform image build settings",
					wantSettingsReads: 1,
					wantBatchRTTs:     1,
				},
				{
					name:              "GetTenantErrorPropagates",
					userID:            "usr_admin",
					tenantRole:        authz.TenantAdmin,
					getTenantErr:      errors.New("tenant fetch boom"),
					wantMsgSubstr:     "tenant fetch boom",
					wantSettingsReads: 1,
					wantBatchRTTs:     1,
				},
				{
					name:                "InvalidTenantImagePolicyJSONPropagates",
					userID:              "usr_admin",
					tenantRole:          authz.TenantAdmin,
					badTenantPolicyJSON: true,
					wantMsgSubstr:       "invalid image policy",
					wantSettingsReads:   1,
					wantBatchRTTs:       1,
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					db := newCustomImageReadsFixtureDB()
					db.listRolesErr = tc.listRolesErr
					db.platformSettingsErr = tc.platformSettingsErr
					db.getTenantErr = tc.getTenantErr
					if tc.badPlatformJSON {
						db.platformSettings.ImageBuild = []byte(`{invalid-json`)
					}
					if tc.badTenantPolicyJSON {
						ten := db.tenants["tnt_1"]
						ten.ImagePolicy = []byte(`{invalid-json`)
						db.tenants["tnt_1"] = ten
					}
					st, base := mode.make(db)
					svc := NewCustomImageService(st, nil, true)
					ctx := createInstanceCtx("tnt_1", tc.userID, tc.tenantRole, false)

					_, err := svc.Render(ctx, validRenderSpec())
					if err == nil {
						t.Fatal("expected error, got nil")
					}
					if !strings.Contains(err.Error(), tc.wantMsgSubstr) {
						t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantMsgSubstr)
					}
					if db.settingsQueries.Load() != tc.wantSettingsReads {
						t.Fatalf("settingsQueries = %d, want %d", db.settingsQueries.Load(), tc.wantSettingsReads)
					}
					if mode.batch && base.rtts.Load() != tc.wantBatchRTTs {
						t.Fatalf("batch rtts = %d, want %d", base.rtts.Load(), tc.wantBatchRTTs)
					}
				})
			}
		})

		t.Run(mode.name+"/UnauthenticatedReturnsBeforeDB", func(t *testing.T) {
			db := newCustomImageReadsFixtureDB()
			st, base := mode.make(db)
			svc := NewCustomImageService(st, nil, true)

			for _, call := range []struct {
				name string
				fn   func() error
			}{
				{name: "ListBuilds", fn: func() error { _, err := svc.ListBuilds(context.Background(), "img_1", 10, ""); return err }},
				{name: "GetBuild", fn: func() error { _, err := svc.GetBuild(context.Background(), "bld_1"); return err }},
				{name: "ListRevisions", fn: func() error { _, err := svc.ListRevisions(context.Background(), "img_1"); return err }},
				{name: "GetRevision", fn: func() error { _, err := svc.GetRevision(context.Background(), "img_1", 1); return err }},
				{name: "Render", fn: func() error { _, err := svc.Render(context.Background(), validRenderSpec()); return err }},
			} {
				if err := call.fn(); err == nil {
					t.Fatalf("%s: expected unauthenticated error, got nil", call.name)
				}
			}
			if base.rtts.Load() != 0 || db.queries.Load() != 0 {
				t.Fatalf("unauthenticated calls must make 0 DB calls: rtts=%d queries=%d", base.rtts.Load(), db.queries.Load())
			}
		})
	}
}
