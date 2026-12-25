package opensandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

func dispatchFixture(intercept func(*http.Request) (*http.Response, error)) (*Driver, sandbox.Target, provider.EnsureRequest, *fakeServer) {
	inst := provider.Instance{ID: "ins_one", TenantID: "tnt_one", ProjectID: "prj_one", TargetID: "tgt_one"}
	target := sandbox.Target{Endpoint: "https://sandbox.example", APIKey: "key", ID: inst.TargetID, TenantID: inst.TenantID}
	req := provider.EnsureRequest{Instance: inst, AttemptID: "op_one.2", FenceSeq: 7, AllowCreateData: true}
	f := &fakeServer{sandboxes: map[string]*fakeSandbox{"sb": {id: "sb", instance: inst.ID, state: "Running", metadata: map[string]string{
		metaInstance: inst.ID, metaTenant: inst.TenantID, metaProject: inst.ProjectID, metaTarget: inst.TargetID, metaStorage: retainedStorage,
	}}}}
	client := &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
		if intercept != nil {
			if resp, err := intercept(r); resp != nil || err != nil {
				return resp, err
			}
		}
		w := httptest.NewRecorder()
		f.ServeHTTP(w, r)
		return w.Result(), nil
	})}
	return &Driver{HTTP: client, PollInterval: time.Millisecond}, target, req, f
}

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestRetainedPauseFenced(t *testing.T) {
	d, target, r, f := dispatchFixture(nil)
	denied := errors.New("stale attempt")
	calls := 0
	d.WithDispatch = func(_ context.Context, _ sandbox.Target, inst provider.Instance, attempt string, seq uint64, _ func(context.Context) error) error {
		calls++
		if inst != r.Instance || attempt != r.AttemptID || seq != r.FenceSeq {
			t.Fatal("lost dispatch identity")
		}
		return denied
	}
	err := d.Delete(t.Context(), target, provider.DeleteRequest{Instance: r.Instance, AttemptID: r.AttemptID, FenceSeq: r.FenceSeq})
	if !errors.Is(err, denied) || calls != 1 || f.sandboxes["sb"].state != "Running" {
		t.Fatalf("retained pause: calls=%d state=%s err=%v", calls, f.sandboxes["sb"].state, err)
	}
}

func TestLifecycleReadsRecheckDispatch(t *testing.T) {
	for _, phase := range []string{"ensure", "stop", "delete", "retry", "next-page", "before-command", "before-upload"} {
		t.Run(phase, func(t *testing.T) {
			stale := phase == "ensure" || phase == "stop" || phase == "delete"
			var calls, late int
			d, target, r, f := dispatchFixture(func(req *http.Request) (*http.Response, error) {
				calls++
				if stale {
					late++
					return reply(http.StatusForbidden, ""), nil
				}
				switch phase {
				case "retry":
					stale = true
					return reply(http.StatusServiceUnavailable, ""), nil
				case "next-page":
					stale = true
					return reply(http.StatusOK, `{"items":[],"pagination":{"hasNextPage":true}}`), nil
				case "before-command":
					stale = req.URL.Path == "/v1/sandboxes"
				case "before-upload":
					stale = strings.HasSuffix(req.URL.Path, "/command")
				}
				return nil, nil
			})
			d.WithDispatch = func(ctx context.Context, got sandbox.Target, inst provider.Instance, attempt string, seq uint64, action func(context.Context) error) error {
				if got.ID != target.ID || inst != r.Instance || attempt != r.AttemptID || seq != r.FenceSeq {
					t.Fatal("lost operation identity")
				}
				if stale {
					return ErrDispatchRejected
				}
				return action(ctx)
			}
			var err error
			switch phase {
			case "stop":
				err = d.Stop(t.Context(), target, provider.StopRequest{Instance: r.Instance, AttemptID: r.AttemptID, FenceSeq: r.FenceSeq})
			case "delete":
				err = d.Delete(t.Context(), target, provider.DeleteRequest{Instance: r.Instance, AttemptID: r.AttemptID, FenceSeq: r.FenceSeq})
			default:
				err = d.EnsureWithToken(t.Context(), target, r, "test")
			}
			if !errors.Is(err, ErrDispatchRejected) || late != 0 || len(f.uploads) != 0 {
				t.Fatalf("requests=%d stale=%d uploads=%d err=%v", calls, late, len(f.uploads), err)
			}
			if phase == "before-upload" && len(f.commands) != 1 {
				t.Fatal("expected invalidation after the mount check")
			}
		})
	}
}

func TestTokenRetryBoundary(t *testing.T) {
	for _, phase := range []string{"command", "upload"} {
		for _, code := range []int{401, 403, 409, 429, 503} {
			t.Run(fmt.Sprintf("%s/%d", phase, code), func(t *testing.T) {
				calls := 0
				d, target, r, f := dispatchFixture(func(req *http.Request) (*http.Response, error) {
					if strings.HasSuffix(req.URL.Path, "/"+phase) {
						calls++
						if calls == 1 {
							return reply(code, ""), nil
						}
					}
					return nil, nil
				})
				err := d.EnsureWithToken(t.Context(), target, r, "test")
				if code == 429 || code == 503 {
					if err != nil || calls != 2 || len(f.uploads) != 1 {
						t.Fatalf("retry calls=%d uploads=%d err=%v", calls, len(f.uploads), err)
					}
					if phase == "upload" && len(f.commands) != 2 {
						t.Fatalf("mount checks=%d, want one per upload attempt", len(f.commands))
					}
				} else if err == nil || calls != 1 || len(f.uploads) != 0 {
					t.Fatalf("permanent error: calls=%d uploads=%d err=%v", calls, len(f.uploads), err)
				}
			})
		}
	}
}

func TestTokenHandleMustStillBeRunning(t *testing.T) {
	for _, state := range []string{"Paused", "Pausing", "Pending", "Resuming", "Failed", "Terminated", "Unknown", ""} {
		t.Run(state, func(t *testing.T) {
			var f *fakeServer
			d, target, r, f := dispatchFixture(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/v1/sandboxes/sb" && len(f.commands) > 0 {
					f.sandboxes["sb"].state = state
				}
				return nil, nil
			})
			err := d.EnsureWithToken(t.Context(), target, r, "test")
			if err == nil || len(f.commands) != 1 || len(f.uploads) != 0 {
				t.Fatalf("commands=%d uploads=%d err=%v", len(f.commands), len(f.uploads), err)
			}
		})
	}
}

func TestPollRetriesTransientReadsAndRechecksOwner(t *testing.T) {
	for _, test := range []string{"transient", "foreign", "missing-id", "different-id"} {
		t.Run(test, func(t *testing.T) {
			var f *fakeServer
			reads := 0
			d, target, r, f := dispatchFixture(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/v1/sandboxes/sb" {
					reads++
					s := f.sandboxes["sb"]
					switch test {
					case "transient":
						switch reads {
						case 1:
							return reply(503, ""), nil
						case 2:
							return reply(429, ""), nil
						case 3:
							return nil, io.EOF
						}
					case "foreign":
						s.metadata[metaTenant] = "other"
					case "missing-id":
						s.id = ""
					case "different-id":
						s.id = "other"
					}
					s.state = "Paused"
				}
				return nil, nil
			})
			f.sandboxes["sb"].state = "Pausing"
			err := d.Stop(t.Context(), target, provider.StopRequest{Instance: r.Instance})
			if test == "transient" {
				if err != nil || reads != 4 {
					t.Fatalf("poll reads=%d err=%v", reads, err)
				}
			} else if !errors.Is(err, provider.ErrStopNotDispatched) || reads != 1 {
				t.Fatalf("untrusted poll: reads=%d err=%v", reads, err)
			}
		})
	}
}

func TestEmptyTokenStillChecksMounts(t *testing.T) {
	d, target, r, f := dispatchFixture(nil)
	f.commandExitCode = 3
	err := d.Ensure(t.Context(), target, r)
	if err == nil || len(f.commands) != 1 || len(f.uploads) != 0 {
		t.Fatalf("commands=%d uploads=%d err=%v", len(f.commands), len(f.uploads), err)
	}
}

func TestDispatchRejectionStopsImmediately(t *testing.T) {
	for _, phase := range []string{"command", "upload", "stop", "legacy"} {
		t.Run(phase, func(t *testing.T) {
			verified := 0
			d, target, r, f := dispatchFixture(func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodGet && req.URL.Path == "/v1/sandboxes/sb" {
					verified++
				}
				return nil, nil
			})
			wantVerified, wantCommands := 1, 0
			if phase == "upload" {
				wantVerified, wantCommands = 2, 1
			}
			calls := 0
			d.WithDispatch = func(ctx context.Context, _ sandbox.Target, inst provider.Instance, attempt string, seq uint64, action func(context.Context) error) error {
				calls++
				if inst != r.Instance || attempt != r.AttemptID || seq != r.FenceSeq {
					t.Fatal("incorrect fence")
				}
				if verified < wantVerified {
					return action(ctx)
				}
				return fmt.Errorf("operation check: %w: %w", ErrDispatchRejected, io.EOF)
			}
			wantCalls := 1 + wantVerified + wantCommands + 1
			var err error
			switch phase {
			case "legacy":
				wantCalls, wantVerified = 0, 0
				err = d.DeliverToken(t.Context(), target, r.Instance, "test")
			case "stop":
				err = d.Stop(t.Context(), target, provider.StopRequest{Instance: r.Instance, AttemptID: r.AttemptID, FenceSeq: r.FenceSeq})
				if !errors.Is(err, provider.ErrStopNotDispatched) {
					t.Fatalf("stop dispatch classification: %v", err)
				}
			default:
				err = d.EnsureWithToken(t.Context(), target, r, "test")
			}
			if verified != wantVerified || len(f.commands) != wantCommands {
				t.Fatalf("handle checks=%d commands=%d", verified, len(f.commands))
			}
			if !errors.Is(err, ErrDispatchRejected) || calls != wantCalls || len(f.uploads) != 0 || f.sandboxes["sb"].state != "Running" {
				t.Fatalf("calls=%d uploads=%d err=%v", calls, len(f.uploads), err)
			}
		})
	}
}

func TestMutationRequiresCurrentOwnership(t *testing.T) {
	for _, op := range []string{"resume", "stop", "delete", "retained-pause", "replace-failed", "probe", "upload"} {
		for _, key := range []string{metaTenant, metaInstance, metaProject, metaTarget, metaStorage} {
			t.Run(op+"/"+key, func(t *testing.T) {
				var f *fakeServer
				mutations := 0
				d, target, r, f := dispatchFixture(func(req *http.Request) (*http.Response, error) {
					if req.URL.Path == "/v1/sandboxes/sb" && req.Method == http.MethodGet && (op != "upload" || len(f.commands) > 0) {
						f.sandboxes["sb"].metadata[key] = "changed"
					}
					if req.Method != http.MethodGet {
						mutations++
					}
					return nil, nil
				})
				var err error
				wantMutations := 0
				switch op {
				case "stop":
					err = d.Stop(t.Context(), target, provider.StopRequest{Instance: r.Instance})
				case "delete", "retained-pause":
					err = d.Delete(t.Context(), target, provider.DeleteRequest{Instance: r.Instance, Rebuild: op == "delete"})
				default:
					switch op {
					case "resume":
						f.sandboxes["sb"].state = "Paused"
					case "replace-failed":
						f.sandboxes["sb"].state = "Failed"
					case "upload":
						wantMutations = 1
					}
					err = d.EnsureWithToken(t.Context(), target, r, "test")
				}
				if err == nil || mutations != wantMutations || len(f.uploads) > 0 {
					t.Fatalf("mutations=%d uploads=%d err=%v", mutations, len(f.uploads), err)
				}
			})
		}
	}
}

func TestInvalidDiscoveryNeverProvesAbsence(t *testing.T) {
	for _, body := range []string{`{}`, `{"items":null}`, `{"items":[{"id":"..","metadata":{"opengent.instance":"ins_one"},"status":{"state":"Running"}}]}`} {
		d, target, r, _ := dispatchFixture(func(*http.Request) (*http.Response, error) { return reply(200, body), nil })
		if absent, err := d.VerifyEphemeralAbsent(t.Context(), target, r.Instance, ""); err == nil || absent {
			t.Fatalf("absence=%v err=%v", absent, err)
		}
	}
}

func TestNoReplayOfAmbiguousMutation(t *testing.T) {
	for _, op := range []string{"create", "resume", "pause", "delete"} {
		t.Run(op, func(t *testing.T) {
			calls := 0
			d, target, r, f := dispatchFixture(func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodGet {
					return nil, nil
				}
				calls++
				if deadline, ok := req.Context().Deadline(); !ok || time.Until(deadline) > callTimeout {
					t.Fatal("mutation deadline missing")
				}
				return reply(503, ""), nil
			})
			var err error
			switch op {
			case "create":
				delete(f.sandboxes, "sb")
				err = d.Ensure(t.Context(), target, r)
			case "resume":
				f.sandboxes["sb"].state = "Paused"
				err = d.Ensure(t.Context(), target, r)
			case "pause":
				err = d.Stop(t.Context(), target, provider.StopRequest{Instance: r.Instance})
				if errors.Is(err, provider.ErrStopNotDispatched) {
					t.Fatal("ambiguous pause was marked not dispatched")
				}
			case "delete":
				err = d.Delete(t.Context(), target, provider.DeleteRequest{Instance: r.Instance, Rebuild: true})
			}
			if err == nil || calls != 1 {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestRetryCancellationAndMountProof(t *testing.T) {
	for _, fault := range []string{"cancel", "busy", "lost-stream", "denied", "missing-exit", "stale-upload", "replaced"} {
		t.Run(fault, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			checks, uploads := 0, 0
			var f *fakeServer
			d, target, r, f := dispatchFixture(func(req *http.Request) (*http.Response, error) {
				switch {
				case strings.HasSuffix(req.URL.Path, "/command"):
					checks++
					if checks == 1 {
						switch fault {
						case "cancel":
							cancel()
							return reply(503, ""), nil
						case "busy":
							return reply(200, `data: {"type":"execution_complete","exit_code":75}`), nil
						case "lost-stream":
							return reply(200, ""), nil
						case "missing-exit":
							return reply(200, `data: {"type":"execution_complete"}`), nil
						case "denied":
							return reply(200, `data: {"type":"error","exit_code":4}`), nil
						}
					}
				case strings.HasSuffix(req.URL.Path, "/upload"):
					uploads++
					if fault == "replaced" {
						f.sandboxes["sb"].metadata[metaProject] = "other"
						return reply(503, ""), nil
					}
					if fault == "stale-upload" && uploads == 1 {
						return reply(503, ""), nil
					}
				}
				return nil, nil
			})
			if fault == "stale-upload" {
				d.WithDispatch = func(ctx context.Context, _ sandbox.Target, _ provider.Instance, _ string, _ uint64, action func(context.Context) error) error {
					if uploads > 0 {
						return ErrDispatchRejected
					}
					return action(ctx)
				}
			}
			err := d.EnsureWithToken(ctx, target, r, "test")
			switch fault {
			case "busy", "lost-stream":
				if err != nil || checks != 2 || uploads != 1 {
					t.Fatalf("checks=%d uploads=%d err=%v", checks, uploads, err)
				}
			case "replaced", "stale-upload":
				if err == nil || checks != 1 || uploads != 1 || len(f.uploads) > 0 {
					t.Fatalf("checks=%d uploads=%d err=%v", checks, uploads, err)
				}
			default:
				if err == nil || checks != 1 || uploads > 0 {
					t.Fatalf("checks=%d uploads=%d err=%v", checks, uploads, err)
				}
			}
		})
	}
}

func TestTransientAndUnknownStatesDoNotMutate(t *testing.T) {
	for _, state := range []string{"Pending", "Resuming", "Unknown", "Stopping", ""} {
		t.Run(state, func(t *testing.T) {
			d, target, r, f := dispatchFixture(nil)
			f.sandboxes["sb"].state = state
			if err := d.Stop(t.Context(), target, provider.StopRequest{Instance: r.Instance}); !errors.Is(err, provider.ErrStopNotDispatched) {
				t.Fatalf("unsafe stop: %v", err)
			}
			for _, rebuild := range []bool{true, false} {
				if err := d.Delete(t.Context(), target, provider.DeleteRequest{Instance: r.Instance, Rebuild: rebuild}); err == nil {
					t.Fatal("unsafe delete succeeded")
				}
			}
			if len(f.deleted) != 0 || f.sandboxes["sb"].state != state {
				t.Fatal("unsafe mutation")
			}
		})
	}
}

func TestResumeReversalDoesNotReachTokenDelivery(t *testing.T) {
	var f *fakeServer
	reads := 0
	d, target, r, f := dispatchFixture(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/v1/sandboxes/sb" {
			reads++
			switch reads {
			case 2:
				f.sandboxes["sb"].state = "Resuming"
			case 3:
				f.sandboxes["sb"].state = "Paused"
			case 4:
				f.sandboxes["sb"].state = "Running"
			}
		}
		return nil, nil
	})
	f.sandboxes["sb"].state = "Paused"
	if err := d.EnsureWithToken(t.Context(), target, r, "test"); err == nil || reads != 3 || len(f.commands) != 0 || len(f.uploads) != 0 {
		t.Fatalf("reads=%d commands=%d uploads=%d err=%v", reads, len(f.commands), len(f.uploads), err)
	}
}

func TestProxyDeadlinesAndRetryLimit(t *testing.T) {
	var deadlines []time.Time
	d, target, r, _ := dispatchFixture(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPost {
			deadline, ok := req.Context().Deadline()
			if !ok || time.Until(deadline) > callTimeout {
				t.Fatal("missing proxy deadline")
			}
			deadlines = append(deadlines, deadline)
		}
		return nil, nil
	})
	if err := d.EnsureWithToken(t.Context(), target, r, "test"); err != nil {
		t.Fatal(err)
	}
	if len(deadlines) != 2 || !deadlines[1].After(deadlines[0]) {
		t.Fatal("command and upload need independent deadlines")
	}

	attempts := 0
	d, target, r, f := dispatchFixture(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPost {
			attempts++
			return reply(503, ""), nil
		}
		return nil, nil
	})
	if err := d.EnsureWithToken(t.Context(), target, r, "test"); err == nil || attempts != 10 || len(f.uploads) != 0 {
		t.Fatalf("attempts=%d uploads=%d err=%v", attempts, len(f.uploads), err)
	}
}

func TestMismatchedPlacementAndMissingMetadata(t *testing.T) {
	for _, field := range []string{"target", "tenant", "instance", metaInstance, metaTarget, metaTenant, metaProject, metaStorage} {
		t.Run(field, func(t *testing.T) {
			d, target, r, f := dispatchFixture(nil)
			switch field {
			case "target":
				target.ID = "other"
			case "tenant":
				target.TenantID = "other"
			case "instance":
				r.Instance.ID = ""
			default:
				delete(f.sandboxes["sb"].metadata, field)
			}
			if err := d.Ensure(t.Context(), target, r); err == nil {
				t.Fatal("unverified identity accepted")
			}
			if err := d.Delete(t.Context(), target, provider.DeleteRequest{Instance: r.Instance, Rebuild: true}); err == nil {
				t.Fatal("unverified cleanup accepted")
			}
			if len(f.commands)+len(f.uploads)+len(f.created)+len(f.deleted) != 0 {
				t.Fatal("unverified target was changed")
			}
		})
	}
}
