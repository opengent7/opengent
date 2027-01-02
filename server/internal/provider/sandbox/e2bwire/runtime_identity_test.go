package e2bwire_test

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/cubesandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2b"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/space"
)

type runtimeRegistration struct{ sandbox.TemplateRegistration }

func (r runtimeRegistration) LookupSandboxTemplate(context.Context, sandbox.Target, sandbox.Template) (sandbox.TemplateRegistration, error) {
	return r.TemplateRegistration, nil
}

func (runtimeRegistration) RecordSandboxTemplate(context.Context, sandbox.Target, sandbox.Template) error {
	return sandbox.ErrTemplateIdentity
}

func (runtimeRegistration) ClaimSandboxTemplateBuild(context.Context, sandbox.Target, sandbox.Template) error {
	return sandbox.ErrTemplateIdentity
}

func TestRuntimeTemplateIdentity(t *testing.T) {
	const (
		lostReply    = -1
		legacy       = -2
		missingID    = -3
		recovery     = 0
		unregistered = -4
	)
	for _, dialect := range []string{"e2b", "cubesandbox", "space"} {
		for _, tc := range []struct {
			name                    string
			status                  int
			listed, reply, connect  string
			changeAt                int32
			wantConnect, wantStarts int32
		}{
			{"alias replaced", 201, "original", "original", "", 0, 0, 2},
			{"omitted session template ID", 201, "original", "", "", 0, 0, 2},
			{"wrong create response", 201, "original", "other", "", 0, 0, 0},
			{"invalid list ID", 201, "../other", "original", "", 0, 0, 0},
			{"wrong list", 201, "other", "original", "", 0, 0, 0},
			{"missing list ID", 201, "", "original", "", 0, 0, 0},
			{"409 original", 409, "original", "", "original", 0, 1, 2},
			{"409 replacement", 409, "other", "", "", 0, 0, 0},
			{"lost reply original", lostReply, "original", "", "", 0, 1, 2},
			{"lost reply replacement", lostReply, "other", "", "", 0, 0, 0},
			{"409 missing ID", 409, "", "", "", 0, 0, 0},
			{"recovery missing ID", recovery, "", "", "", 0, 0, 0},
			{"wrong connect", 409, "original", "", "other", 0, 1, 0},
			{"before start", 201, "original", "original", "", 2, 0, 0},
			{"before delivery", 201, "original", "original", "", 3, 0, 1},
			{"recovery", recovery, "original", "", "original", 0, 1, 2},
			{"recovery replacement", recovery, "other", "", "", 0, 0, 0},
			{"legacy unregistered", unregistered, "original", "", "", 0, 1, 2},
			{"legacy", legacy, "original", "", "", 0, 1, 2},
			{"legacy replacement", legacy, "other", "", "", 0, 0, 0},
			{"bound without ID", missingID, "other", "", "", 0, 0, 0},
		} {
			t.Run(dialect+"/"+tc.name, func(t *testing.T) {
				var starts, connects, reads, creates atomic.Int32
				var created atomic.Bool
				exists := tc.status == recovery || tc.status == legacy || tc.status == unregistered
				created.Store(exists)
				meta := map[string]string{"opengent.instance": "ins", "opengent.tenant": "tenant"}
				if tc.status == recovery {
					meta["opengent.template"] = "original"
				}
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					out := json.NewEncoder(w)
					switch {
					case r.URL.Path == "/v2/sandboxes":
						if !created.Load() {
							_, _ = io.WriteString(w, "[]")
							return
						}
						id := tc.listed
						if n := reads.Add(1); tc.changeAt > 0 && n >= tc.changeAt {
							id = "other"
						}
						_ = out.Encode([]e2bwire.Listed{{SandboxID: "sb", State: "running", TemplateID: id, Metadata: meta}})
					case strings.HasPrefix(r.URL.Path, "/templates/aliases/"):
						_, _ = io.WriteString(w, `{"templateID":"original"}`)
					case r.URL.Path == "/templates/original":
						_, _ = io.WriteString(w, `{"templateID":"original","status":"ready","builds":[{"status":"ready","buildID":"job"}]}`)
					case r.URL.Path == "/sandboxes":
						creates.Add(1)
						var body struct {
							TemplateID string
							Metadata   map[string]string
						}
						assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
						assert.Equal(t, "original", body.TemplateID, "alias now resolves to another template")
						assert.Equal(t, "original", body.Metadata["opengent.template"])
						meta = body.Metadata
						created.Store(true)
						if tc.status == lostReply {
							panic(http.ErrAbortHandler)
						}
						if tc.status != 201 {
							w.WriteHeader(http.StatusConflict)
							return
						}
						w.WriteHeader(201)
						_ = out.Encode(map[string]string{"sandboxID": "sb", "templateID": tc.reply, "domain": "proxy.test"})
					case r.URL.Path == "/sandboxes/sb/connect":
						connects.Add(1)
						_ = out.Encode(map[string]string{"sandboxID": "sb", "templateID": tc.connect, "domain": "proxy.test"})
					case strings.HasSuffix(r.URL.Path, "/process.Process/Start"):
						starts.Add(1)
						const payload = `{"event":{"end":{"exitCode":0}}}`
						var header [5]byte
						binary.BigEndian.PutUint32(header[1:], uint32(len(payload)))
						_, _ = w.Write(header[:])
						_, _ = io.WriteString(w, payload)
					default:
						t.Errorf("unexpected %s", r.URL.Path)
						w.WriteHeader(400)
					}
				}))
				defer srv.Close()
				reg := runtimeRegistration{sandbox.TemplateRegistration{Bound: true, Status: "ready", ResourceID: "original"}}
				if tc.status == unregistered || tc.status == recovery {
					reg = runtimeRegistration{}
				}
				if tc.status == missingID {
					reg.ResourceID = ""
				}
				drivers := map[string]sandbox.EnsureTokenDriver{
					"e2b":         &e2b.Driver{HTTP: srv.Client(), Templates: reg, PollInterval: time.Millisecond},
					"space":       &space.Driver{HTTP: srv.Client(), Templates: reg, PollInterval: time.Millisecond},
					"cubesandbox": &cubesandbox.Driver{HTTP: srv.Client(), Templates: reg, PollInterval: time.Millisecond},
				}
				target := sandbox.Target{Endpoint: srv.URL, SandboxURL: srv.URL, TenantID: "tenant"}
				req := provider.EnsureRequest{Instance: provider.Instance{ID: "ins", TenantID: "tenant"}, Image: "source:v1", AllowCreateData: true}
				driver := drivers[dialect]
				err := driver.EnsureWithToken(t.Context(), target, req, "test-only")
				if tc.wantStarts == 2 {
					require.NoError(t, err)
				} else {
					require.ErrorIs(t, err, sandbox.ErrTemplateIdentity)
				}
				assert.Equal(t, tc.wantConnect, connects.Load())
				assert.Equal(t, tc.wantStarts, starts.Load())
				if exists || tc.status == missingID {
					assert.Zero(t, creates.Load())
				} else {
					assert.EqualValues(t, 1, creates.Load())
				}
				if tc.listed == "other" && tc.status != legacy && tc.status != missingID {
					require.ErrorIs(t, driver.EnsureWithToken(t.Context(), target, req, "test-only"), sandbox.ErrTemplateIdentity)
					require.ErrorIs(t, driver.(sandbox.TokenDeliverer).DeliverToken(t.Context(), target, req.Instance, "test-only"), sandbox.ErrTemplateIdentity)
					assert.Zero(t, connects.Load())
					assert.Zero(t, starts.Load())
				}
			})
		}
	}
}

func TestBoundTemplateRequiresUsableID(t *testing.T) {
	for _, id := range []string{"", " ", "..", "bad/id", "bad%2fid"} {
		for _, rotated := range []bool{false, true} {
			prior := sandbox.TemplateRegistration{Bound: true, ResourceID: id, CredentialChanged: rotated}
			client := e2bwire.Client{}
			_, err := client.LookupTemplateForBuild(t.Context(), sandbox.Target{}, sandbox.Template{Name: "alias", Prior: &prior})
			require.ErrorIs(t, err, sandbox.ErrTemplateIdentity, "id=%q rotated=%t", id, rotated)
		}
	}
}
