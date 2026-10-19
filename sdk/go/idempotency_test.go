package opengent

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// The server's TestAuthenticatedWritesDeclareIdempotency checks the OpenAPI
// header declarations against public operations and credential exclusions. This
// checks the other end of that contract without adding a YAML/runtime dependency
// to the independent SDK module: generated Params preserve those declarations.
func TestIdempotencyPolicyMatchesGeneratedContract(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "gen/client.gen.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	declared := make(map[string]bool)
	ast.Inspect(file, func(node ast.Node) bool {
		typ, ok := node.(*ast.TypeSpec)
		if !ok {
			return true
		}
		fields, ok := typ.Type.(*ast.StructType)
		if !ok {
			return false
		}
		for _, field := range fields.Fields.List {
			for _, name := range field.Names {
				if name.Name == "IdempotencyKey" {
					declared[typ.Name.Name] = true
				}
			}
		}
		return false
	})
	c, err := New(Options{BaseURL: "https://platform.example/prefix"})
	if err != nil {
		t.Fatal(err)
	}
	for id, op := range operationTable {
		t.Run(id, func(t *testing.T) {
			req, err := http.NewRequestWithContext(context.Background(), op.Method, c.baseURL+APIPrefix+concreteOperationPath(op.Path), nil)
			if err != nil {
				t.Fatal(err)
			}
			want := declared[strings.ToUpper(id[:1])+id[1:]+"Params"]
			if got := c.supportsIdempotency(req); got != want {
				t.Fatalf("%s %s: SDK support=%t, generated Idempotency-Key declaration=%t", op.Method, op.Path, got, want)
			}
		})
	}
}

func concreteOperationPath(path string) string {
	for start := strings.IndexByte(path, '{'); start >= 0; start = strings.IndexByte(path, '{') {
		end := strings.IndexByte(path, '}')
		path = path[:start] + "resource_1" + path[end+1:]
	}
	return path
}

func TestUnsupportedWritesNeverRetry(t *testing.T) {
	operations := []string{
		"login", "logout", "refreshToken", "getOIDCVerificationInfo", "verifyOIDCEmail",
		"previewInvitation", "acceptInvitation", "exchangeNativeAuthorization",
		"createTenant", "connectInstance", "createGatewayTicket", "createRegistrationToken",
		"createNativeAuthorization", "createMyAPIToken", "createServiceAccountKey", "unknown",
	}
	for _, id := range operations {
		for _, explicit := range []bool{false, true} {
			for _, failure := range []string{"503", "disconnect"} {
				name := id + "/" + failure
				if explicit {
					name += "/explicit-key"
				}
				t.Run(name, func(t *testing.T) {
					var calls atomic.Int32
					c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
						calls.Add(1)
						if r.Header.Get("Idempotency-Key") != "" || r.Header.Get("X-Idempotency-Key") != "" {
							t.Error("unsupported write carried a replay-enabling header")
						}
						if failure == "disconnect" {
							conn, _, err := w.(http.Hijacker).Hijack()
							if err != nil {
								t.Error(err)
								return
							}
							_ = conn.Close()
							return
						}
						w.WriteHeader(http.StatusServiceUnavailable)
					})
					op, ok := operationTable[id]
					if !ok {
						op.Method, op.Path = http.MethodPost, "/unknown"
					}
					path := concreteOperationPath(op.Path)
					req, err := http.NewRequestWithContext(context.Background(), op.Method, c.baseURL+APIPrefix+path, strings.NewReader(`{}`))
					if err != nil {
						t.Fatal(err)
					}
					if explicit {
						req.Header.Set("Idempotency-Key", "caller-key")
						req.Header.Set("X-Idempotency-Key", "caller-key")
					}
					resp, err := c.http.Do(req)
					if resp != nil {
						_ = resp.Body.Close()
					}
					if calls.Load() != 1 || (failure == "disconnect" && err == nil) {
						t.Fatalf("calls=%d error=%v, want one attempt", calls.Load(), err)
					}
				})
			}
		}
	}
}

func TestSupportedRequestsRetry(t *testing.T) {
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/projects"},
		{http.MethodHead, "/projects"},
		{http.MethodPost, "/instances/ins_1:rebuild"},
		{http.MethodPatch, "/projects/prj_1"},
		{http.MethodPut, "/me/password"},
		{http.MethodDelete, "/instances/ins_1"},
	} {
		t.Run(tc.method, func(t *testing.T) {
			var calls atomic.Int32
			var key string
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet && r.Method != http.MethodHead {
					current := r.Header.Get("Idempotency-Key")
					if current == "" || (key != "" && key != current) {
						t.Error("supported write must reuse its key")
					}
					key = current
				}
				if calls.Add(1) == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			})
			if err := c.Do(context.Background(), tc.method, tc.path, nil, nil, nil); err != nil || calls.Load() != 2 {
				t.Fatalf("calls=%d error=%v", calls.Load(), err)
			}
		})
	}
}

func TestDisabledAutoIdempotencyRequiresExplicitKey(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		for _, explicit := range []bool{false, true} {
			name := method
			if explicit {
				name += "/explicit-key"
			}
			t.Run(name, func(t *testing.T) {
				var calls atomic.Int32
				c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					if explicit && r.Header.Get("Idempotency-Key") != "caller-key" {
						t.Error("explicit key was changed")
					}
					w.WriteHeader(http.StatusServiceUnavailable)
				}, func(o *Options) { o.DisableAutoIdempotency = true })
				path := "/instances"
				switch method {
				case http.MethodPut:
					path = "/me/password"
				case http.MethodDelete:
					path = "/instances/ins_1"
				}
				req, err := http.NewRequestWithContext(context.Background(), method, c.baseURL+APIPrefix+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				if explicit {
					req.Header.Set("Idempotency-Key", "caller-key")
				}
				resp, err := c.http.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				want := int32(1)
				if explicit {
					want = 3
				}
				if calls.Load() != want {
					t.Fatalf("calls=%d, want %d", calls.Load(), want)
				}
			})
		}
	}
}
