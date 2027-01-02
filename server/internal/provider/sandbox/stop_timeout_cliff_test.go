package sandbox_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/cubesandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2b"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/e2bwire/e2bwiretest"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/space"
)

type inProcessHandlerTransport struct {
	handler http.Handler
}

func (t *inProcessHandlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	rec := httptest.NewRecorder()
	t.handler.ServeHTTP(rec, req)
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

func TestRouterStopDefaultPollClearsStopDispatchTimeout(t *testing.T) {
	t.Parallel()

	drivers := []struct {
		name    string
		dialect string
		makeDrv func(httpClient *http.Client) sandbox.Driver
	}{
		{
			name:    "e2b",
			dialect: e2bwiretest.DialectE2B,
			makeDrv: func(httpClient *http.Client) sandbox.Driver {
				return &e2b.Driver{HTTP: httpClient, SaaSHTTP: httpClient}
			},
		},
		{
			name:    "cubesandbox",
			dialect: e2bwiretest.DialectCubeSandbox,
			makeDrv: func(httpClient *http.Client) sandbox.Driver {
				return &cubesandbox.Driver{HTTP: httpClient}
			},
		},
		{
			name:    "space",
			dialect: e2bwiretest.DialectSpace,
			makeDrv: func(httpClient *http.Client) sandbox.Driver {
				return &space.Driver{HTTP: httpClient}
			},
		},
	}

	for _, dc := range drivers {
		for _, allowAbsent := range []bool{true, false} {
			mode := "strict"
			if allowAbsent {
				mode = "allow_absent"
			}
			t.Run(dc.name+"/absent/"+mode, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					f := e2bwiretest.New(dc.dialect)
					httpClient := &http.Client{Transport: &inProcessHandlerTransport{handler: f}}
					results := make(chan error, 1)
					router := &sandbox.Router{
						Drivers: map[string]sandbox.Driver{dc.name: dc.makeDrv(httpClient)},
						Lookup: func(context.Context, string, string) (sandbox.Target, error) {
							return sandbox.Target{
								ID:       "tgt_1",
								TenantID: "tnt_1",
								Driver:   dc.name,
								Endpoint: "https://sandbox.test",
								APIKey:   f.APIKey,
							}, nil
						},
						Report: func(_ context.Context, _ string, err error) error {
							results <- err
							return nil
						},
						Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
					}

					inst := provider.Instance{ID: "ins_router_absent", TenantID: "tnt_1", TargetID: "tgt_1"}
					start := time.Now()
					require.NoError(t, router.Stop(t.Context(), provider.StopRequest{
						AttemptID:   "att_1",
						Instance:    inst,
						AllowAbsent: allowAbsent,
					}))
					err := <-results
					elapsed := time.Since(start)

					assert.Equal(t, 15*time.Second, elapsed)
					f.Mu.Lock()
					lists := f.Lists
					f.Mu.Unlock()
					assert.Equal(t, e2bwire.MissingPolls+1, lists)
					if allowAbsent {
						require.NoError(t, err)
					} else {
						require.ErrorIs(t, err, provider.ErrStopNotDispatched)
						require.ErrorIs(t, err, e2bwire.ErrSandboxMissing)
						require.NotErrorIs(t, err, context.DeadlineExceeded)
					}
				})
			})
		}
	}

	t.Run("space/pause_503_vanished", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			f := e2bwiretest.New(e2bwiretest.DialectSpace)
			inst := provider.Instance{ID: "ins_space_503", TenantID: "tnt_1", TargetID: "tgt_1"}
			f.Sandboxes["sb_1"] = &e2bwiretest.Sandbox{
				ID:       "sb_1",
				Instance: inst.ID,
				State:    "running",
				Template: "tpl_1",
				Started:  time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC),
				Metadata: map[string]any{
					e2bwire.MetaInstance: inst.ID,
					e2bwire.MetaTenant:   inst.TenantID,
					e2bwire.MetaTemplate: "tpl_1",
				},
				Files: map[string]string{},
			}
			f.PauseBusy = true
			f.OnStop = func(sb *e2bwiretest.Sandbox) {
				delete(f.Sandboxes, sb.ID)
			}

			httpClient := &http.Client{Transport: &inProcessHandlerTransport{handler: f}}
			results := make(chan error, 1)
			router := &sandbox.Router{
				Drivers: map[string]sandbox.Driver{"space": &space.Driver{HTTP: httpClient}},
				Lookup: func(context.Context, string, string) (sandbox.Target, error) {
					return sandbox.Target{
						ID:       "tgt_1",
						TenantID: "tnt_1",
						Driver:   "space",
						Endpoint: "https://space.test",
						APIKey:   f.APIKey,
					}, nil
				},
				Report: func(_ context.Context, _ string, err error) error {
					results <- err
					return nil
				},
				Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			}

			start := time.Now()
			require.NoError(t, router.Stop(t.Context(), provider.StopRequest{
				AttemptID: "att_space_503",
				Instance:  inst,
			}))
			err := <-results
			elapsed := time.Since(start)

			assert.Equal(t, 15*time.Second, elapsed)
			f.Mu.Lock()
			lists := f.Lists
			f.Mu.Unlock()
			assert.Equal(t, e2bwire.MissingPolls+2, lists)
			require.ErrorContains(t, err, "disappeared")
			require.NotErrorIs(t, err, context.DeadlineExceeded)
		})
	})
}

func TestE2BWireStopAndSpace503RealHTTPServer(t *testing.T) {
	t.Parallel()

	t.Run("e2b_absent_allow_absent_and_strict", func(t *testing.T) {
		t.Parallel()
		f := e2bwiretest.New(e2bwiretest.DialectE2B)
		srv := httptest.NewServer(f)
		defer srv.Close()

		d := &e2b.Driver{HTTP: srv.Client(), SaaSHTTP: srv.Client(), PollInterval: time.Millisecond}
		inst := provider.Instance{ID: "ins_real_absent", TenantID: "tnt_1", TargetID: "tgt_1"}
		tgt := sandbox.Target{ID: "tgt_1", TenantID: "tnt_1", Driver: "e2b", Endpoint: srv.URL, APIKey: f.APIKey}

		require.NoError(t, d.Stop(t.Context(), tgt, provider.StopRequest{Instance: inst, AllowAbsent: true}))
		f.Mu.Lock()
		firstLists := f.Lists
		f.Mu.Unlock()
		assert.Equal(t, e2bwire.MissingPolls+1, firstLists)

		err := d.Stop(t.Context(), tgt, provider.StopRequest{Instance: inst, AllowAbsent: false})
		require.ErrorIs(t, err, provider.ErrStopNotDispatched)
		require.ErrorIs(t, err, e2bwire.ErrSandboxMissing)
		f.Mu.Lock()
		totalLists := f.Lists
		f.Mu.Unlock()
		assert.Equal(t, 2*(e2bwire.MissingPolls+1), totalLists)
	})

	t.Run("space_pause_503_vanished_real_http", func(t *testing.T) {
		t.Parallel()
		f := e2bwiretest.New(e2bwiretest.DialectSpace)
		inst := provider.Instance{ID: "ins_real_space_503", TenantID: "tnt_1", TargetID: "tgt_1"}
		f.Sandboxes["sb_real"] = &e2bwiretest.Sandbox{
			ID:       "sb_real",
			Instance: inst.ID,
			State:    "running",
			Template: "tpl_1",
			Started:  time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC),
			Metadata: map[string]any{
				e2bwire.MetaInstance: inst.ID,
				e2bwire.MetaTenant:   inst.TenantID,
				e2bwire.MetaTemplate: "tpl_1",
			},
			Files: map[string]string{},
		}
		f.PauseBusy = true
		f.OnStop = func(sb *e2bwiretest.Sandbox) {
			delete(f.Sandboxes, sb.ID)
		}
		srv := httptest.NewServer(f)
		defer srv.Close()

		d := &space.Driver{HTTP: srv.Client(), PollInterval: time.Millisecond}
		tgt := sandbox.Target{ID: "tgt_1", TenantID: "tnt_1", Driver: "space", Endpoint: srv.URL, APIKey: f.APIKey}

		err := d.Stop(t.Context(), tgt, provider.StopRequest{Instance: inst})
		require.ErrorContains(t, err, "disappeared")
		require.NotErrorIs(t, err, context.DeadlineExceeded)
		f.Mu.Lock()
		lists := f.Lists
		f.Mu.Unlock()
		assert.Equal(t, e2bwire.MissingPolls+2, lists)
	})
}
