package e2bwire_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/cubesandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2b"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/space"
)

func TestTemplateIdentityRejectedBeforeLookup(t *testing.T) {
	for _, name := range []string{"", ".", "..", "alias/other", "%2F", " leading", "name?query"} {
		err := (&e2bwire.Client{}).RemoveTemplate(t.Context(), sandbox.Target{}, sandbox.Template{Name: name, ResourceID: "a"})
		require.ErrorIs(t, err, sandbox.ErrTemplateIdentity, "invalid name %q", name)
	}
}

func TestTemplateIdentitySweep(t *testing.T) {
	t.Parallel()
	identity := sandbox.ErrTemplateIdentity
	for _, tc := range []struct {
		name, stored, alias string
		changed             bool
		retryAlias          string
		lastPage            string
		want                error
		deletes, pages      int32
	}{
		{"legacy", "", "a", false, "", "[]", identity, 0, 0},
		{"invalid stored", "../a", "a", false, "", "[]", identity, 0, 0},
		{"missing alias ID", "a", "-", false, "", "[]", identity, 0, 0},
		{"unsafe alias ID", "a", "..", false, "", "[]", identity, 0, 0},
		{"alias replaced", "a", "b", false, "", "[]", identity, 0, 0},
		{"account changed", "a", "b", true, "", "[]", identity, 0, 0},
		{"absent after rotation", "a", "", true, "", "[]", identity, 0, 0},
		{"already removed", "a", "", false, "", "[]", nil, 0, 0},
		{"same resource after rotation", "a", "a", true, "", "[]", nil, 1, 2},
		{"last page ID", "a", "a", false, "", `[{"templateID":"a"}]`, sandbox.ErrTemplateInUse, 0, 2},
		{"last page alias", "a", "a", false, "", `[{"alias":"owned"}]`, sandbox.ErrTemplateInUse, 0, 2},
		{"missing reference", "a", "a", false, "", "[{}]", identity, 0, 2},
		{"invalid reference", "a", "a", false, "", `[{"templateID":"../bad"}]`, identity, 0, 2},
		{"retry absent after rotation", "a", "a", true, "404", "[]", identity, 1, 2},
		{"retry already absent", "a", "a", false, "404", "[]", nil, 1, 2},
		{"retry busy", "a", "a", false, "a", `[{"templateID":"a"}]`, sandbox.ErrTemplateInUse, 1, 4},
		{"retry replaced", "a", "a", false, "b", "[]", identity, 1, 2},
		{"retry same", "a", "a", false, "a", "[]", nil, 2, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var deletes, pages atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /templates/aliases/owned":
					alias := tc.alias
					if deletes.Load() > 0 {
						alias = tc.retryAlias
					}
					if alias == "" || alias == "404" {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					if alias == "-" {
						alias = ""
					}
					_ = json.NewEncoder(w).Encode(map[string]string{"templateID": alias})
				case "GET /templates/a":
					w.WriteHeader(http.StatusNotFound)
				case "GET /v2/sandboxes":
					pages.Add(1)
					if r.URL.Query().Get("nextToken") == "" {
						w.Header().Set("X-Next-Token", "next")
						_, _ = w.Write([]byte(`[{"templateID":"unrelated"}]`))
						return
					}
					if tc.retryAlias != "" && deletes.Load() == 0 {
						_, _ = w.Write([]byte("[]"))
						return
					}
					_, _ = w.Write([]byte(tc.lastPage))
				case "DELETE /templates/a":
					if deletes.Add(1) == 1 && tc.retryAlias != "" {
						w.WriteHeader(http.StatusConflict)
					}
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer srv.Close()
			err := (&e2bwire.Client{HTTP: srv.Client()}).RemoveTemplate(t.Context(), sandbox.Target{Endpoint: srv.URL}, sandbox.Template{Name: "owned", ResourceID: tc.stored, ConfigurationChanged: tc.changed})
			require.ErrorIs(t, err, tc.want)
			assert.Equal(t, tc.deletes, deletes.Load())
			assert.Equal(t, tc.pages, pages.Load())
		})
	}
}

type templateHistory []sandbox.Template

func (h *templateHistory) RecordSandboxTemplate(_ context.Context, _ sandbox.Target, tpl sandbox.Template) error {
	*h = append(*h, tpl)
	return nil
}

func TestTemplateIdentityBuild(t *testing.T) {
	t.Parallel()
	for _, driver := range []string{"e2b", "cubesandbox", "space"} {
		for _, tc := range []struct {
			name, existing, created, status string
			wantError                       bool
			recorded                        []string
		}{
			{"create", "", "new", "ready", false, []string{"building", "ready"}},
			{"create conflict", "", "", "conflict", true, nil},
			{"failed build", "", "new", "failed", true, []string{"building", "failed"}},
			{"invalid build ID", "", "new", "bad-job", true, nil},
			{"missing ID", "", "", "ready", true, nil},
			{"invalid ID", "", "../bad", "ready", true, nil},
			{"invalid alias", "..", "", "ready", true, nil},
			{"reuse", "ready", "", "ready", false, nil},
			{"wait", "building", "", "ready", false, nil},
			{"wait failure", "building", "", "failed", true, nil},
			{"failed existing", "failed", "foreign", "ready", true, nil},
		} {
			if driver == "space" && tc.existing != "" && tc.existing != "ready" && tc.existing != ".." {
				continue
			}
			t.Run(driver+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				var reads atomic.Int32
				var published atomic.Bool
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					out := json.NewEncoder(w)
					switch {
					case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/templates/aliases/"):
						if published.Load() {
							_ = out.Encode(map[string]string{"templateID": tc.created})
							return
						}
						if tc.existing == "" {
							w.WriteHeader(http.StatusNotFound)
							return
						}
						id := "foreign"
						if tc.existing == ".." {
							id = ".."
						}
						_ = out.Encode(map[string]string{"templateID": id})
					case r.URL.Path == "/templates/foreign":
						status := tc.existing
						if reads.Add(1) > 1 {
							status = tc.status
						}
						_ = out.Encode(map[string]any{"status": status, "builds": []any{map[string]string{"buildID": "job", "status": status}}})
					case r.URL.Path == "/v3/templates" || r.URL.Path == "/templates":
						if tc.status == "conflict" {
							w.WriteHeader(http.StatusConflict)
							return
						}
						job := "job"
						if tc.status == "bad-job" {
							job = ".."
						}
						_ = out.Encode(map[string]string{"templateID": tc.created, "jobID": job, "buildID": job})
					case r.URL.Path == "/v2/templates/new/builds/job":
						w.WriteHeader(http.StatusNoContent)
					case r.URL.Path == "/templates/new/builds/job/status" || r.URL.Path == "/templates/foreign/builds/job/status":
						published.Store(tc.existing == "" && tc.status == "ready")
						_ = out.Encode(map[string]string{"status": tc.status})
					default:
						t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
						w.WriteHeader(http.StatusBadRequest)
					}
				}))
				defer srv.Close()
				var history templateHistory
				drivers := map[string]sandbox.TemplatePreparer{
					"e2b":         &e2b.Driver{HTTP: srv.Client(), Templates: &history},
					"space":       &space.Driver{HTTP: srv.Client(), Templates: &history},
					"cubesandbox": &cubesandbox.Driver{HTTP: srv.Client(), Templates: &history},
				}
				err := drivers[driver].Prepare(t.Context(), sandbox.Target{Endpoint: srv.URL}, "image", provider.Resources{})
				if tc.status == "conflict" {
					require.True(t, e2bwire.Conflict(err))
				} else if tc.wantError && tc.status != "failed" {
					require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
				} else if tc.wantError {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
				}
				var statuses []string
				for _, rec := range history {
					assert.Equal(t, "new", rec.ResourceID)
					statuses = append(statuses, rec.Status)
				}
				assert.Equal(t, tc.recorded, statuses)
			})
		}
	}
}

type failedTemplateWrite struct{ status string }

func (r failedTemplateWrite) RecordSandboxTemplate(_ context.Context, _ sandbox.Target, tpl sandbox.Template) error {
	if tpl.Status == r.status {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func TestTemplateBuildRegistrationFailure(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"building", "ready"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			var polls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				if r.URL.Path == "/templates/aliases/alias" {
					_, _ = io.WriteString(w, `{"templateID":"new"}`)
					return
				}
				assert.Equal(t, "/templates/new/builds/job/status", r.URL.Path)
				polls.Add(1)
				_, _ = io.WriteString(w, `{"status":"ready"}`)
			}))
			defer srv.Close()
			c := e2bwire.Client{HTTP: srv.Client(), Templates: failedTemplateWrite{status}}
			target := sandbox.Target{Endpoint: srv.URL}
			tpl := sandbox.Template{Name: "alias", Image: "source:v1"}
			err := c.RecordBuild(t.Context(), target, &tpl, "", "new", "job")
			if err == nil {
				err = c.WaitBuild(t.Context(), target, "new", "job", tpl)
			}
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			if status == "building" {
				require.Zero(t, polls.Load())
			} else {
				require.EqualValues(t, 1, polls.Load())
			}
		})
	}
}

func TestStartBuildUnconfirmed(t *testing.T) {
	t.Parallel()
	for _, code := range []int{400, 401, 403, 404, 408, 409, 422, 429, 500, 502, 503, 504} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			t.Parallel()
			const password = "template-registry-test-password"
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, "/v2/templates/id/builds/job", r.URL.Path)
				w.WriteHeader(code)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": "rejected " + password})
			}))
			defer remote.Close()
			var history templateHistory
			client := e2bwire.Client{HTTP: remote.Client(), Templates: &history}
			target := sandbox.Target{Endpoint: remote.URL}
			rec := sandbox.Template{Name: "template", ResourceID: "id", BuildID: "job", Status: "building"}
			err := client.StartBuild(t.Context(), target, rec, nil, password)
			require.Error(t, err)
			require.NotContains(t, err.Error(), password)
			require.Contains(t, err.Error(), "[redacted]")
			switch code {
			case http.StatusBadRequest, http.StatusUnprocessableEntity:
				require.Len(t, history, 1)
				require.Equal(t, "failed", history[0].Status)
				require.NotContains(t, history[0].Error, password)
			default:
				require.Empty(t, history)
				require.ErrorContains(t, err, "reconciliation required")
			}
		})
	}
}

func TestTemplatePublicationBeforeEnsure(t *testing.T) {
	t.Parallel()
	for _, driver := range []string{"e2b", "space", "cubesandbox"} {
		for _, alias := range []string{"", "replacement", "new"} {
			t.Run(driver+"/"+alias, func(t *testing.T) {
				t.Parallel()
				var creates atomic.Int32
				var ready atomic.Bool
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.URL.Path == "/v2/sandboxes":
						_, _ = io.WriteString(w, "[]")
					case strings.HasPrefix(r.URL.Path, "/templates/aliases/"):
						if !ready.Load() || alias == "" {
							w.WriteHeader(http.StatusNotFound)
							return
						}
						_ = json.NewEncoder(w).Encode(map[string]string{"templateID": alias})
					case r.URL.Path == "/templates" || r.URL.Path == "/v3/templates":
						_, _ = io.WriteString(w, `{"templateID":"new","jobID":"job","buildID":"job"}`)
					case r.URL.Path == "/v2/templates/new/builds/job":
						w.WriteHeader(http.StatusNoContent)
					case r.URL.Path == "/templates/new/builds/job/status":
						ready.Store(true)
						_, _ = io.WriteString(w, `{"status":"ready"}`)
					case r.Method == http.MethodPost && r.URL.Path == "/sandboxes":
						creates.Add(1)
						w.WriteHeader(http.StatusBadRequest)
					default:
						t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
						w.WriteHeader(http.StatusBadRequest)
					}
				}))
				defer srv.Close()
				var history templateHistory
				drivers := map[string]sandbox.Driver{
					"e2b":         &e2b.Driver{HTTP: srv.Client(), Templates: &history},
					"space":       &space.Driver{HTTP: srv.Client(), Templates: &history},
					"cubesandbox": &cubesandbox.Driver{HTTP: srv.Client(), Templates: &history},
				}
				req := provider.EnsureRequest{Instance: provider.Instance{ID: "ins_publish", TenantID: "tnt_1"}, Image: "source:v1", AllowCreateData: true}
				err := drivers[driver].Ensure(t.Context(), sandbox.Target{Endpoint: srv.URL}, req)
				require.True(t, ready.Load())
				require.Error(t, err)
				if alias == "new" {
					require.EqualValues(t, 1, creates.Load())
					require.Len(t, history, 2)
					require.Equal(t, "ready", history[1].Status)
				} else {
					require.Zero(t, creates.Load())
					require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
					require.Len(t, history, 1)
					require.Equal(t, "building", history[0].Status)
				}
			})
		}
	}
}

func TestSpaceLegacyTemplateCleanup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, build, after string
		missing, refused   bool
	}{
		{name: "removed"},
		{name: "unconfirmed delete", refused: true},
		{name: "still present", after: "original"},
		{name: "replaced", after: "other"},
		{name: "missing before delete", missing: true},
		{name: "invalid job", build: ".."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var deletes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /templates/aliases/owned":
					id := "original"
					if deletes.Load() != 0 {
						id = tc.after
					}
					if tc.missing || id == "" {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]string{"templateID": id})
				case "GET /v2/sandboxes":
					_, _ = io.WriteString(w, "[]")
				case "DELETE /templates/original":
					deletes.Add(1)
					if tc.refused {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer srv.Close()
			tpl := sandbox.Template{Name: "owned", ResourceID: "original", BuildID: tc.build}
			err := (&space.Driver{HTTP: srv.Client()}).RemoveTemplate(t.Context(), sandbox.Target{Endpoint: srv.URL}, tpl)
			if tc.name == "removed" {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
			}
			if tc.missing || tc.build != "" {
				require.Zero(t, deletes.Load())
			} else {
				require.EqualValues(t, 1, deletes.Load())
			}
		})
	}
}

func TestTemplateSweepHiddenAlias(t *testing.T) {
	t.Parallel()
	for _, driver := range []string{"e2b", "cubesandbox", "space"} {
		for _, tc := range []struct {
			name     string
			response int
			detail   int
		}{
			{"hidden", 0, 200},
			{"unavailable", 0, 503},
			{"gone", 0, 404},
			{"conflict hidden", 409, 200},
			{"conflict gone", 409, 404},
			{"accepted pending", 202, 200},
			{"accepted unavailable", 202, 503},
			{"accepted gone", 202, 404},
			{"delete missing but present", 404, 200},
			{"delete missing gone", 404, 404},
			{"delete no content but present", 204, 200},
		} {
			t.Run(driver+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				var deletes, lookups atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.Method + " " + r.URL.Path {
					case "GET /templates/aliases/owned":
						if tc.response != 0 && deletes.Load() == 0 {
							_, _ = io.WriteString(w, `{"templateID":"original"}`)
							return
						}
						w.WriteHeader(http.StatusNotFound)
					case "GET /templates/original", "GET /templates/original/builds/job/status":
						if driver == "space" {
							assert.Equal(t, "/templates/original/builds/job/status", r.URL.Path)
						} else {
							assert.Equal(t, "/templates/original", r.URL.Path)
						}
						lookups.Add(1)
						w.WriteHeader(tc.detail)
						_, _ = io.WriteString(w, `{"templateID":"original","buildID":"job","status":"building"}`)
					case "GET /v2/sandboxes":
						_, _ = io.WriteString(w, "[]")
					case "DELETE /templates/original":
						deletes.Add(1)
						w.WriteHeader(tc.response)
					default:
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
						w.WriteHeader(http.StatusBadRequest)
					}
				}))
				defer srv.Close()
				drivers := map[string]sandbox.TemplateRemover{
					"e2b":         &e2b.Driver{HTTP: srv.Client()},
					"space":       &space.Driver{HTTP: srv.Client()},
					"cubesandbox": &cubesandbox.Driver{HTTP: srv.Client()},
				}
				err := drivers[driver].RemoveTemplate(t.Context(), sandbox.Target{Endpoint: srv.URL}, sandbox.Template{Name: "owned", ResourceID: "original", BuildID: "job"})
				if tc.detail == 404 {
					require.NoError(t, err)
				} else {
					require.Error(t, err)
				}
				require.EqualValues(t, 1, lookups.Load())
				if tc.response != 0 {
					require.EqualValues(t, 1, deletes.Load())
				} else {
					require.Zero(t, deletes.Load())
				}
			})
		}
	}
}

func TestSpaceSweepBuildAndAlias(t *testing.T) {
	t.Parallel()
	for _, deletion := range []int{202, 204, 404} {
		for _, build := range []int{200, 404, 503} {
			for _, alias := range []string{"original", "replacement", "missing", "unavailable"} {
				t.Run(fmt.Sprintf("delete%d/build%d/%s", deletion, build, alias), func(t *testing.T) {
					t.Parallel()
					var deletes, checks atomic.Int32
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						switch r.Method + " " + r.URL.Path {
						case "GET /templates/aliases/owned":
							if deletes.Load() == 0 {
								_, _ = io.WriteString(w, `{"templateID":"original"}`)
								return
							}
							switch alias {
							case "missing":
								w.WriteHeader(404)
							case "unavailable":
								w.WriteHeader(503)
							default:
								_, _ = fmt.Fprintf(w, `{"templateID":%q}`, alias)
							}
						case "GET /v2/sandboxes":
							_, _ = io.WriteString(w, "[]")
						case "DELETE /templates/original":
							deletes.Add(1)
							w.WriteHeader(deletion)
						case "GET /templates/original/builds/job/status":
							checks.Add(1)
							w.WriteHeader(build)
							_, _ = io.WriteString(w, `{"status":"failed"}`)
						default:
							t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
						}
					}))
					defer srv.Close()
					err := (&space.Driver{HTTP: srv.Client()}).RemoveTemplate(t.Context(), sandbox.Target{Endpoint: srv.URL}, sandbox.Template{Name: "owned", ResourceID: "original", BuildID: "job"})
					require.EqualValues(t, 1, deletes.Load())
					require.EqualValues(t, 1, checks.Load())
					if build == 404 && alias == "missing" {
						require.NoError(t, err)
					} else {
						require.Error(t, err)
					}
				})
			}
		}
	}
}

type retryRegistry struct {
	templateHistory
	prior sandbox.TemplateRegistration
}

func (r *retryRegistry) LookupSandboxTemplate(context.Context, sandbox.Target, sandbox.Template) (sandbox.TemplateRegistration, error) {
	return r.prior, nil
}

func (*retryRegistry) ClaimSandboxTemplateBuild(context.Context, sandbox.Target, sandbox.Template) error {
	return nil
}

func TestTemplateRetryIdentity(t *testing.T) {
	t.Parallel()
	for _, driver := range []string{"e2b", "cubesandbox"} {
		for _, visible := range []bool{false, true} {
			for _, old := range []string{
				"failed", "error", "waiting", "building", "ready", "unknown", "missing", "unavailable",
				"replaced", "republished", "alias error", "wrong job", "no job", "legacy", "external",
				"ready missing", "ready republished", "ready failed", "ambiguous job", "partial time", "rotated", "empty",
			} {
				for _, next := range []string{"same", "different", "replay"} {
					t.Run(fmt.Sprintf("%s/visible=%t/%s/%s", driver, visible, old, next), func(t *testing.T) {
						t.Parallel()
						testTemplateRetryIdentity(t, driver, visible, old, next)
					})
				}
			}
		}
	}
}

func testTemplateRetryIdentity(t *testing.T, driver string, visible bool, old, next string) {
	reg := &retryRegistry{prior: sandbox.TemplateRegistration{Bound: true, Status: "failed", ResourceID: "a", BuildID: "j"}}
	if strings.HasPrefix(old, "ready ") {
		reg.prior.Status = "ready"
	}
	if old == "legacy" {
		reg.prior.BuildID = ""
	}
	reg.prior.CredentialChanged = old == "rotated"
	if old == "external" {
		reg.prior = sandbox.TemplateRegistration{}
	}
	id, job := "a", "k"
	if next == "different" {
		id = "b"
	}
	if next == "replay" {
		job = "j"
	}
	var creates, checks, aliases, starts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/templates/aliases/"):
			switch {
			case creates.Load() > 0:
				_, _ = fmt.Fprintf(w, `{"templateID":%q}`, id)
			case aliases.Add(1) == 1 && !visible:
				w.WriteHeader(404)
			case old == "replaced":
				_, _ = io.WriteString(w, `{"templateID":"b"}`)
			case old == "alias error":
				w.WriteHeader(503)
			case visible || old == "republished" || old == "ready republished":
				_, _ = io.WriteString(w, `{"templateID":"a"}`)
			default:
				w.WriteHeader(404)
			}
		case r.Method == "GET" && r.URL.Path == "/templates/a":
			checks.Add(1)
			status, task := "failed", "j"
			switch old {
			case "missing", "ready missing", "republished", "ready republished", "replaced", "alias error":
				w.WriteHeader(404)
				return
			case "unavailable":
				w.WriteHeader(503)
				return
			case "waiting", "building", "ready", "unknown", "error":
				status = old
			case "partial time":
				_, _ = io.WriteString(w, `{"status":"failed","jobID":"other","builds":[{"status":"failed","buildID":"j","createdAt":"2026-01-01T00:00:00Z"},{"status":"building","buildID":"other"}]}`)
				return
			case "ambiguous job":
				_, _ = io.WriteString(w, `{"status":"failed","jobID":"j","buildID":"other","builds":[{"status":"failed","buildID":"j"},{"status":"building","buildID":"other"}]}`)
				return
			case "empty":
				_, _ = io.WriteString(w, `{}`)
				return
			case "wrong job":
				task = "other"
			case "no job":
				task = ""
			}
			_, _ = fmt.Fprintf(w, `{"templateID":"a","status":%[1]q,"jobID":%[2]q,"builds":[{"status":%[1]q,"buildID":%[2]q}]}`, status, task)
		case r.Method == "POST" && (r.URL.Path == "/templates" || r.URL.Path == "/v3/templates"):
			creates.Add(1)
			_, _ = fmt.Fprintf(w, `{"templateID":%[1]q,"jobID":%[2]q,"buildID":%[2]q}`, id, job)
		case r.Method == "POST" && r.URL.Path == "/v2/templates/"+id+"/builds/"+job:
			starts.Add(1)
			w.WriteHeader(204)
		case r.Method == "GET" && r.URL.Path == "/templates/"+id+"/builds/"+job+"/status":
			_, _ = io.WriteString(w, `{"status":"ready"}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	var d sandbox.TemplatePreparer = &e2b.Driver{HTTP: srv.Client(), Templates: reg}
	if driver == "cubesandbox" {
		d = &cubesandbox.Driver{HTTP: srv.Client(), Templates: reg}
	}
	err := d.Prepare(t.Context(), sandbox.Target{Endpoint: srv.URL}, "image", provider.Resources{})
	absent := !visible && (old == "missing" || old == "ready missing")
	external := old == "external"
	retry := old == "failed" || old == "error"
	if absent || external || retry {
		assert.EqualValues(t, 1, creates.Load())
	} else {
		assert.Zero(t, creates.Load())
	}
	if absent || retry {
		assert.EqualValues(t, 1, checks.Load())
	}
	if absent {
		assert.EqualValues(t, 2, aliases.Load())
	}
	newResource := (external || absent) && next == "different"
	newTask := (retry || absent && old == "missing") && next == "same"
	if external && !visible || newResource || newTask {
		require.NoError(t, err)
		require.Len(t, reg.templateHistory, 2)
		for i, status := range []string{"building", "ready"} {
			rec := reg.templateHistory[i]
			assert.Equal(t, status, rec.Status)
			assert.Equal(t, id, rec.ResourceID)
			assert.Equal(t, job, rec.BuildID)
			if absent {
				assert.Equal(t, "a", rec.ConfirmedAbsentID)
			} else {
				assert.Empty(t, rec.ConfirmedAbsentID)
			}
		}
		return
	}
	require.Error(t, err)
	require.Empty(t, reg.templateHistory)
	require.Zero(t, starts.Load())
}

func TestE2BBuildOrderBeforeEnsure(t *testing.T) {
	t.Parallel()
	for _, prior := range []string{"ready", "building", "failed"} {
		for _, status := range []string{"ready", "waiting", "building", "failed"} {
			for _, visible := range []bool{true, false} {
				for _, reverse := range []bool{true, false} {
					for _, order := range []string{"equal", "partial", "missing", "foreign", "duplicate", "older", "newer"} {
						t.Run(fmt.Sprintf("%s/%s/visible=%t/reverse=%t/%s", prior, status, visible, reverse, order), func(t *testing.T) {
							t.Parallel()
							testE2BBuildOrder(t, prior, status, order, visible, reverse)
						})
					}
				}
			}
		}
	}
}

func testE2BBuildOrder(t *testing.T, prior, status, order string, visible, reverse bool) {
	const now = "2026-01-02T00:00:00Z"
	a := map[string]string{"buildID": "j", "status": status, "createdAt": now}
	b := map[string]string{"buildID": "other", "status": "building", "createdAt": now}
	switch order {
	case "missing":
		delete(a, "createdAt")
		delete(b, "createdAt")
	case "partial":
		delete(b, "createdAt")
	case "newer":
		b["createdAt"] = "2026-01-03T00:00:00Z"
	case "older", "foreign", "duplicate":
		b["createdAt"] = "2026-01-01T00:00:00Z"
		if order == "foreign" {
			b["templateID"] = "other"
		}
		if order == "duplicate" {
			b["buildID"] = "j"
		}
	}
	if reverse {
		a, b = b, a
	}
	reg := &retryRegistry{prior: sandbox.TemplateRegistration{Bound: true, ResourceID: "a", BuildID: "j", Status: prior}}
	var writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method != http.MethodGet:
			writes.Add(1)
			w.WriteHeader(http.StatusBadRequest)
		case r.URL.Path == "/v2/sandboxes":
			_, _ = io.WriteString(w, "[]")
		case strings.HasPrefix(r.URL.Path, "/templates/aliases/"):
			if !visible {
				w.WriteHeader(404)
				return
			}
			_, _ = io.WriteString(w, `{"templateID":"a"}`)
		case r.URL.Path == "/templates/a":
			_ = json.NewEncoder(w).Encode(map[string]any{"templateID": "a", "builds": []map[string]string{a, b}})
		case r.URL.Path == "/templates/a/builds/j/status":
			if !visible && status == "waiting" {
				_, _ = io.WriteString(w, `{"status":"waiting","buildID":"j"}`)
				return
			}
			_, _ = io.WriteString(w, `{"status":"ready","buildID":"j"}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer srv.Close()
	driver := &e2b.Driver{HTTP: srv.Client(), Templates: reg}
	req := provider.EnsureRequest{Instance: provider.Instance{ID: "ins_order", TenantID: "tnt_1"}, Image: "source:v1", AllowCreateData: true}
	req.RegistryAuth = &provider.RegistryAuth{Username: "fixture", Password: "fixture"}
	err := driver.EnsureWithToken(t.Context(), sandbox.Target{Endpoint: srv.URL}, req, "fixture")
	require.Error(t, err)
	if order == "older" {
		use := prior != "failed" && (status == "ready" || status == "building")
		resume := prior == "building" && (status == "waiting" || status == "failed")
		retry := prior == "failed" && status == "failed"
		if visible && (use || resume) || retry || prior == "building" && status == "waiting" {
			require.EqualValues(t, 1, writes.Load())
		} else {
			require.Zero(t, writes.Load())
		}
		return
	}
	require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
	require.Zero(t, writes.Load())
	require.Empty(t, reg.templateHistory)
}
