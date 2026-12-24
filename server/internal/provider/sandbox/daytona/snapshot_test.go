package daytona

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

func snapshotResponse(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestSnapshotRemovalProof(t *testing.T) {
	const (
		current = `{"id":"snap-1","name":"alias","state":"active"}`
		other   = `{"id":"snap-2","name":"alias","state":"active"}`
		empty   = `{"items":[],"nextCursor":null}`
		first   = `{"items":[],"nextCursor":"c1"}`
		second  = `{"items":[],"nextCursor":"c2"}`
	)
	for _, tc := range []struct {
		name               string
		snapshot           string
		pages              []string
		changed, missingID bool
		wantErr            error
		delete             bool
		afterDelete        string
	}{
		{name: "last permitted page", snapshot: current, pages: append(make([]string, 99), empty), delete: true},
		{name: "missing cursor", snapshot: current, pages: []string{`{"items":[]}`}, delete: true},
		{name: "empty", snapshot: current, pages: []string{empty}, delete: true},
		{name: "terminal", snapshot: current, pages: []string{first, `{"items":[{"state":"destroyed"},{"snapshot":"another","state":"started"}],"nextCursor":""}`}, delete: true},
		{name: "rotated same ID", snapshot: current, changed: true, pages: []string{empty}, delete: true},
		{name: "replaced after delete", snapshot: current, pages: []string{empty}, delete: true, afterDelete: other, wantErr: sandbox.ErrTemplateIdentity},
		{name: "absent"},
		{name: "absent after rotation", changed: true, wantErr: sandbox.ErrTemplateIdentity},
		{name: "no binding", snapshot: current, missingID: true, wantErr: sandbox.ErrTemplateIdentity},
		{name: "replaced", snapshot: other, wantErr: sandbox.ErrTemplateIdentity},
		{name: "wrong source", snapshot: `{"id":"snap-1","name":"alias","imageName":"other:v2","state":"active"}`, wantErr: sandbox.ErrTemplateIdentity},
		{name: "wrong name", snapshot: `{"id":"snap-1","name":"another"}`, wantErr: sandbox.ErrTemplateIdentity},
		{name: "missing response id", snapshot: `{"name":"alias"}`, wantErr: sandbox.ErrTemplateIdentity},
		{name: "repeat", snapshot: current, pages: []string{first, first}},
		{name: "cycle", snapshot: current, pages: []string{first, second, first}},
		{name: "limit", snapshot: current, pages: make([]string, 100)},
		{name: "late user", snapshot: current, pages: []string{first, `{"items":[{"snapshot":"alias","state":"stopped"}]}`}, wantErr: sandbox.ErrTemplateInUse},
		{name: "unknown reference", snapshot: current, pages: []string{`{"items":[{}]}`}, wantErr: sandbox.ErrTemplateInUse},
		{name: "failed", snapshot: current, pages: []string{first, "fail"}},
		{name: "cancelled", snapshot: current, pages: []string{first, "cancel"}, wantErr: context.Canceled},
		{name: "null", snapshot: current, pages: []string{"null"}},
		{name: "missing items", snapshot: current, pages: []string{"{}"}},
		{name: "null items", snapshot: current, pages: []string{`{"items":null}`}},
		{name: "blank cursor", snapshot: current, pages: []string{`{"items":[],"nextCursor":" "}`}},
		{name: "malformed cursor", snapshot: current, pages: []string{`{"items":[],"nextCursor":3}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			tpl := sandbox.Template{Name: "alias", Image: "source:v1", ResourceID: "snap-1", ConfigurationChanged: tc.changed}
			if tc.missingID {
				tpl.ResourceID = ""
			}
			var pages, deletes, confirmed int
			d := Driver{HTTP: &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api-keys/current":
					return snapshotResponse(200, `{"organizationId":"org"}`)
				case "GET /snapshots/snap-1":
					return snapshotResponse(404, "")
				case "GET /snapshots/alias":
					if deletes > 0 {
						confirmed++
						if tc.afterDelete != "" && confirmed == 1 {
							return snapshotResponse(200, tc.afterDelete)
						}
					}
					if deletes > 0 || tc.snapshot == "" {
						return snapshotResponse(404, "")
					}
					return snapshotResponse(200, tc.snapshot)
				case "GET /sandbox":
					require.Equal(t, "alias", r.URL.Query().Get("snapshots"))
					if pages >= len(tc.pages) {
						pages++
						return snapshotResponse(500, "")
					}
					if pages > 0 {
						require.Equal(t, fmt.Sprintf("c%d", pages), r.URL.Query().Get("cursor"))
					}
					page := tc.pages[pages]
					pages++
					switch page {
					case "fail":
						return snapshotResponse(503, "")
					case "cancel":
						cancel()
						return nil, ctx.Err()
					case "":
						page = fmt.Sprintf(`{"items":[],"nextCursor":"c%d"}`, pages)
					}
					return snapshotResponse(200, page)
				default:
					if r.Method == "DELETE" {
						deletes++
						require.Equal(t, "/snapshots/snap-1", r.URL.Path)
						return snapshotResponse(204, "")
					}
					t.Fatal("unexpected request")
					return nil, nil
				}
			})}}
			target := sandbox.Target{Endpoint: "https://local.invalid"}
			if tc.changed {
				account, err := d.snapshotAccount(ctx, target)
				require.NoError(t, err)
				tpl.ResourceAccount = account
			}
			err := d.RemoveTemplate(ctx, target, tpl)
			if tc.delete {
				require.Equal(t, 1, deletes)
				require.Equal(t, 1, confirmed)
			} else {
				require.Zero(t, deletes)
			}
			require.Equal(t, len(tc.pages), pages)
			switch {
			case tc.wantErr != nil:
				require.ErrorIs(t, err, tc.wantErr)
			case tc.delete || tc.snapshot == "":
				require.NoError(t, err)
			default:
				require.Error(t, err)
			}
		})
	}
}

type snapshotRecords []sandbox.Template

func (records *snapshotRecords) RecordSandboxTemplate(_ context.Context, _ sandbox.Target, tpl sandbox.Template) error {
	*records = append(*records, tpl)
	return nil
}

func TestSnapshotCreationProof(t *testing.T) {
	const image = "example:v1"
	name, _, _, _ := SnapshotName(image, "", provider.Resources{})
	dto := func(id, state string) string { return fmt.Sprintf(`{"id":%q,"name":%q,"state":%q}`, id, name, state) }
	created := dto("snap-1", "pending")
	active := dto("snap-1", "active")
	failed := dto("snap-1", "build_failed")
	for _, tc := range []struct {
		name, existing, create, poll string
		wantErr                      error
		cleanupSnapshot              string
		records                      int
	}{
		{name: "created", create: created, poll: active, records: 2},
		{name: "existing", existing: active},
		{name: "matching image", existing: fmt.Sprintf(`{"id":"snap-1","name":%q,"state":"active","imageName":%q}`, name, image)},
		{name: "existing pending", existing: created, poll: active},
		{name: "existing failed", existing: failed, wantErr: sandbox.ErrTemplateIdentity},
		{name: "conflict", create: "conflict", poll: active},
		{name: "conflict failed", create: "conflict", poll: failed, wantErr: sandbox.ErrTemplateIdentity},
		{name: "empty", wantErr: sandbox.ErrTemplateIdentity},
		{name: "wrong image", create: fmt.Sprintf(`{"id":"snap-1","name":%q,"imageName":"other"}`, name), wantErr: sandbox.ErrTemplateIdentity},
		{name: "disappeared", create: created, wantErr: sandbox.ErrTemplateIdentity, records: 1},
		{name: "missing ID", create: dto("", "pending"), wantErr: sandbox.ErrTemplateIdentity},
		{name: "invalid ID", create: dto("..", "pending"), wantErr: sandbox.ErrTemplateIdentity},
		{name: "wrong name", create: `{"id":"snap-1","name":"other"}`, wantErr: sandbox.ErrTemplateIdentity},
		{name: "replaced during poll", create: created, poll: dto("snap-2", "active"), wantErr: sandbox.ErrTemplateIdentity, records: 1},
		{name: "replaced failed", create: created, poll: dto("snap-2", "error"), wantErr: sandbox.ErrTemplateIdentity, records: 1},
		{name: "replaced before failed cleanup", create: created, poll: failed, cleanupSnapshot: dto("snap-2", "active"), wantErr: sandbox.ErrTemplateIdentity, records: 2},
		{name: "referenced before failed cleanup", create: created, poll: failed, cleanupSnapshot: failed, wantErr: sandbox.ErrTemplateInUse, records: 2},
		{name: "existing replaced", existing: created, poll: dto("snap-2", "active"), wantErr: sandbox.ErrTemplateIdentity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var records snapshotRecords
			var reads, deletes, creates int
			d := Driver{Templates: &records, PollInterval: time.Millisecond, HTTP: &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
				switch r.Method + " " + r.URL.Path {
				case "GET /snapshots/" + name:
					reads++
					if reads == 1 {
						if tc.existing == "" {
							return snapshotResponse(404, "")
						}
						return snapshotResponse(200, tc.existing)
					}
					if reads == 3 && tc.cleanupSnapshot != "" {
						return snapshotResponse(200, tc.cleanupSnapshot)
					}
					if tc.poll == "" {
						return snapshotResponse(404, "")
					}
					return snapshotResponse(200, tc.poll)
				case "POST /snapshots":
					creates++
					if tc.create == "conflict" {
						return snapshotResponse(409, "")
					}
					return snapshotResponse(201, tc.create)
				case "GET /sandbox":
					return snapshotResponse(200, `{"items":[{"state":"started"}]}`)
				default:
					if r.Method == "DELETE" {
						deletes++
						return snapshotResponse(204, "")
					}
					t.Fatal("unexpected request")
					return nil, nil
				}
			})}}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			err := d.Prepare(ctx, sandbox.Target{Endpoint: "https://local.invalid"}, image, provider.Resources{})
			require.Zero(t, deletes)
			if tc.existing != "" {
				require.Zero(t, creates)
			} else {
				require.Equal(t, 1, creates)
			}
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Len(t, records, tc.records)
			if tc.cleanupSnapshot != "" {
				require.Equal(t, "failed", records[1].Status)
			}
			for _, rec := range records {
				require.Equal(t, "snap-1", rec.ResourceID)
			}
		})
	}
}

type snapshotWriteFailure struct {
	failAt string
}

func (r snapshotWriteFailure) RecordSandboxTemplate(_ context.Context, _ sandbox.Target, tpl sandbox.Template) error {
	if tpl.Status == r.failAt {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func TestSnapshotCreateStopsBeforeUse(t *testing.T) {
	const image = "registry.example/runtime:v1"
	name, _, _, _ := SnapshotName(image, "", provider.Resources{})
	snapshot := func(state, source string) string {
		return fmt.Sprintf(`{"id":"same-id","name":%q,"state":%q,"imageName":%q}`, name, state, source)
	}
	wrong := snapshot("active", "other:v2")
	pending := snapshot("pending", image)
	active := snapshot("active", image)
	for _, tc := range []struct {
		name, existing, poll, failAt string
		conflict                     bool
	}{
		{name: "existing active", existing: wrong},
		{name: "existing inactive", existing: snapshot("inactive", "other:v2")},
		{name: "wrong while pending", existing: snapshot("pending", "other:v2"), poll: active},
		{name: "changed on activation", existing: pending, poll: wrong},
		{name: "create conflict", conflict: true, poll: wrong},
		{name: "created then changed", poll: wrong},
		{name: "wrong before failure cleanup", poll: snapshot("error", "other:v2")},
		{name: "building registration", failAt: "building", poll: active},
		{name: "ready registration", failAt: "ready", poll: active},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads, creates int
			var unexpected []string
			d := Driver{Templates: snapshotWriteFailure{tc.failAt}, PollInterval: time.Millisecond}
			d.HTTP = &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api-keys/current":
					return snapshotResponse(200, `{"organizationId":"org"}`)
				case "GET /sandbox/og-test":
					return snapshotResponse(404, "")
				case "GET /snapshots/" + name:
					reads++
					if reads == 1 {
						if tc.existing == "" {
							return snapshotResponse(404, "")
						}
						return snapshotResponse(200, tc.existing)
					}
					if reads == 2 && tc.poll != "" {
						return snapshotResponse(200, tc.poll)
					}
				case "POST /snapshots":
					creates++
					if tc.conflict {
						return snapshotResponse(409, "")
					}
					return snapshotResponse(201, pending)
				}
				unexpected = append(unexpected, r.Method+" "+r.URL.Path)
				return snapshotResponse(400, "")
			})}
			req := provider.EnsureRequest{Image: image, AllowCreateData: true, Instance: provider.Instance{ID: "ins_test", TenantID: "tenant"}}
			err := d.Ensure(t.Context(), sandbox.Target{Endpoint: "https://local.invalid", TenantID: "tenant"}, req)
			require.Empty(t, unexpected)
			if tc.existing == "" {
				require.Equal(t, 1, creates)
			} else {
				require.Zero(t, creates)
			}
			if tc.failAt != "" {
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			} else {
				require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
			}
		})
	}
}
