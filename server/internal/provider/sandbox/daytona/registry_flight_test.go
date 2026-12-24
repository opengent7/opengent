package daytona

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

type registryWaiter struct {
	context.Context
	joined chan struct{}
	once   sync.Once
}

func (w *registryWaiter) Done() <-chan struct{} {
	w.once.Do(func() { close(w.joined) })
	return w.Context.Done()
}

func registryFixture(endpoint string) (sandbox.Target, provider.RegistryAuth) {
	target := sandbox.Target{
		ID: "target", TenantID: "tenant", ConfigurationRevision: 1,
		Endpoint: endpoint, APIKey: "fixture-api-key",
		Options:      map[string]string{"organizationId": "one"},
		ExtraOptions: map[string]string{"org": "a"},
	}
	return target, provider.RegistryAuth{
		Server: "registry.example", Scope: "registry.example/team",
		Username: "robot", Password: "fixture-password", Token: "fixture-token",
	}
}

func TestRegistryFlight(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*sandbox.Target, *provider.RegistryAuth)
	}{
		{"cancel leader", nil},
		{"revision", func(s *sandbox.Target, _ *provider.RegistryAuth) { s.ConfigurationRevision++ }},
		{"tenant", func(s *sandbox.Target, _ *provider.RegistryAuth) { s.TenantID += "2" }},
		{"target", func(s *sandbox.Target, _ *provider.RegistryAuth) { s.ID += "2" }},
		{"endpoint", func(s *sandbox.Target, _ *provider.RegistryAuth) { s.Endpoint += "/other" }},
		{"api key", func(s *sandbox.Target, _ *provider.RegistryAuth) { s.APIKey += "2" }},
		{"organization", func(s *sandbox.Target, _ *provider.RegistryAuth) { s.Options["organizationId"] = "two" }},
		{"extra options", func(s *sandbox.Target, _ *provider.RegistryAuth) { s.ExtraOptions["org"] = "b" }},
		{"server", func(_ *sandbox.Target, a *provider.RegistryAuth) { a.Server += "2" }},
		{"scope", func(_ *sandbox.Target, a *provider.RegistryAuth) { a.Scope += "2" }},
		{"username", func(_ *sandbox.Target, a *provider.RegistryAuth) { a.Username += "2" }},
		{"password", func(_ *sandbox.Target, a *provider.RegistryAuth) { a.Password += "2" }},
		{"token", func(_ *sandbox.Target, a *provider.RegistryAuth) { a.Token += "2" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			var gets, writes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api-keys/current" {
					_, _ = w.Write([]byte(`{"organizationId":"org"}`))
					return
				}
				if strings.HasPrefix(r.URL.Path, "/sandbox/") || strings.HasPrefix(r.URL.Path, "/snapshots/") {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if !strings.HasSuffix(r.URL.Path, "/docker-registry") {
					t.Error("unexpected registry path")
					w.WriteHeader(500)
					return
				}
				if r.Method == http.MethodPost {
					var body map[string]string
					if tc.change == nil && (json.NewDecoder(r.Body).Decode(&body) != nil || body["password"] != "fixture-password") {
						t.Error("shared request lost credential snapshot")
					}
					writes.Add(1)
					return
				}
				if gets.Add(1) == 1 {
					close(started)
					<-release
					if tc.change != nil {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
				}
				_, _ = w.Write([]byte("[]"))
			}))
			defer srv.Close()
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			d := &Driver{HTTP: srv.Client()}
			target, auth := registryFixture(srv.URL)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			leader, stop := context.WithCancel(ctx)
			defer stop()
			first := make(chan error, 1)
			go func() {
				first <- d.Ensure(leader, target, provider.EnsureRequest{
					Instance:        provider.Instance{ID: "ins_1", TenantID: target.TenantID},
					AllowCreateData: true, RegistryAuth: &auth, Image: "registry.example/team/runtime:v1",
				})
			}()
			select {
			case <-started:
			case <-first:
				t.Fatal("Ensure exited before registration")
			case <-ctx.Done():
				t.Fatal("registration never started")
			}
			next, credential := registryFixture(srv.URL)
			if tc.change != nil {
				tc.change(&next, &credential)
			}
			waiter := &registryWaiter{Context: ctx, joined: make(chan struct{})}
			second := make(chan error, 1)
			go func() { second <- d.ensureRegistry(waiter, next, &credential) }()
			select {
			case <-waiter.joined:
			case <-ctx.Done():
				t.Fatal("waiter never joined")
			}
			wantGets := int32(2)
			if tc.change == nil {
				wantGets = 1
				stop()
				select {
				case err := <-first:
					if !errors.Is(err, context.Canceled) {
						t.Fatal("leader did not cancel")
					}
				case <-ctx.Done():
					t.Fatal("leader blocked on shared request")
				}
				auth.Password = "changed-after-return"
				target.Options["organizationId"] = "changed"
				target.ExtraOptions["org"] = "changed"
			} else {
				unblock()
				if !statusIs(<-first, http.StatusUnauthorized) {
					t.Fatal("expected leader rejection")
				}
			}
			unblock()
			if <-second != nil || gets.Load() != wantGets || writes.Load() != 1 {
				t.Fatalf("healthy waiter failed or wrong flight count: GET=%d writes=%d", gets.Load(), writes.Load())
			}
		})
	}
}

func TestRegistryPasswordRefresh(t *testing.T) {
	var patches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`[{"id":"entry","name":"opengent-team","url":"registry.example/team","username":"robot"}]`))
			return
		}
		var body map[string]string
		if r.Method != http.MethodPatch || r.URL.Path != "/docker-registry/entry" || json.NewDecoder(r.Body).Decode(&body) != nil || body["password"] != "fixture-password" {
			t.Error("wrong credential refresh")
			return
		}
		patches.Add(1)
	}))
	defer srv.Close()
	target, auth := registryFixture(srv.URL)
	d := &Driver{HTTP: srv.Client()}
	if d.ensureRegistry(t.Context(), target, &auth) != nil || patches.Load() != 1 {
		t.Fatal("write-only password was not refreshed in place")
	}
}

func TestRegistryFlightKey(t *testing.T) {
	target, auth := registryFixture("https://example.invalid")
	auth.Username = "a|b"
	auth.Scope += "/path"
	key := registryFlightKey(target, auth)
	if len(key) != sha256.Size || strings.Contains(key, target.APIKey) || strings.Contains(key, auth.Password) || strings.Contains(key, auth.Token) {
		t.Fatal("flight key must be an opaque digest")
	}
	auth.Username = "b"
	auth.Scope += "|a"
	if registryFlightKey(target, auth) == key {
		t.Fatal("ambiguous field boundaries")
	}
}

func TestRegistryFlightCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		target, auth := registryFixture("https://example.invalid")
		var calls atomic.Int32
		d := &Driver{HTTP: &http.Client{Transport: responseTransport(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			<-r.Context().Done()
			return nil, r.Context().Err()
		})}}
		canceled, stop := context.WithCancel(t.Context())
		stop()
		if !errors.Is(d.ensureRegistry(canceled, target, &auth), context.Canceled) {
			t.Fatal("pre-canceled caller did not exit")
		}
		synctest.Wait()
		if calls.Load() != 0 {
			t.Fatal("pre-canceled caller started registry I/O")
		}
		result := make(chan error, 1)
		start := time.Now()
		go func() { result <- d.ensureRegistry(t.Context(), target, &auth) }()
		synctest.Wait()
		waiter, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if !errors.Is(d.ensureRegistry(waiter, target, &auth), context.DeadlineExceeded) || time.Since(start) != time.Second {
			t.Fatal("waiter deadline ignored")
		}
		if !errors.Is(<-result, context.DeadlineExceeded) || time.Since(start) != callTimeout || calls.Load() != 1 {
			t.Fatal("shared GET exceeded its budget or inherited waiter cancellation")
		}
	})
}

func TestRegistryFlightErrorPrivacy(t *testing.T) {
	target, auth := registryFixture("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte("[]"))
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": auth.Password + " " + auth.Token, "error": target.APIKey})
	}))
	defer srv.Close()
	target.Endpoint = srv.URL
	d := &Driver{HTTP: srv.Client()}
	err := d.ensureRegistry(t.Context(), target, &auth)
	var api *APIError
	if !errors.As(err, &api) || api.Status != http.StatusForbidden || !strings.Contains(err.Error(), RegistryPermission) {
		t.Fatal("permission status lost")
	}
	for _, secret := range []string{auth.Password, auth.Token, target.APIKey} {
		if strings.Contains(err.Error(), secret) || strings.Contains(api.Message+api.Kind, secret) {
			t.Fatal("registry failure exposed credentials")
		}
	}
}

func TestRegistryScopeOwnership(t *testing.T) {
	good := registryEntry{ID: "entry", Name: "opengent-team", URL: "registry.example/team"}
	foreign := registryEntry{ID: "foreign", Name: good.Name, URL: "other.example/team"}
	other := registryEntry{ID: "other", Name: "different", URL: good.URL}
	for _, tc := range []struct {
		name    string
		entries []registryEntry
		method  string
	}{
		{"new", []registryEntry{}, "POST"},
		{"missing list", nil, ""},
		{"unrelated", []registryEntry{{ID: "other", Name: "unrelated", URL: "registry.example/another"}}, "POST"},
		{"rotate", []registryEntry{good}, "PATCH"},
		{"normalized", []registryEntry{{ID: "entry", Name: good.Name, URL: "https://registry.example/team/"}}, "PATCH"},
		{"http", []registryEntry{{ID: "entry", Name: good.Name, URL: "http://registry.example/team/"}}, "PATCH"},
		{"wrong scope", []registryEntry{foreign}, ""},
		{"wrong name", []registryEntry{other}, ""},
		{"name first", []registryEntry{foreign, good}, ""},
		{"name last", []registryEntry{good, foreign}, ""},
		{"split name first", []registryEntry{foreign, other}, ""},
		{"split name last", []registryEntry{other, foreign}, ""},
		{"duplicate", []registryEntry{good, good}, ""},
		{"duplicate url", []registryEntry{good, other}, ""},
		{"duplicate ID", []registryEntry{good, {ID: good.ID, Name: "different", URL: "registry.example/another"}}, ""},
		{"prefix", []registryEntry{{ID: "entry", Name: good.Name, URL: good.URL + "/suffix"}}, ""},
		{"malformed", []registryEntry{{ID: "entry", Name: good.Name, URL: "http://https://" + good.URL}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) { checkRegistryWrite(t, tc.entries, tc.method) })
	}
	for _, id := range []string{"", ".", "..", "a/b", "a?b", "%2f", "a b", "a:b", "a@b"} {
		t.Run("invalid ID "+id, func(t *testing.T) {
			bad := good
			bad.ID = id
			checkRegistryWrite(t, []registryEntry{bad}, "")
		})
	}
}

func checkRegistryWrite(t *testing.T, entries []registryEntry, method string) {
	t.Helper()
	var writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(entries)
			return
		}
		writes.Add(1)
		if r.Method != method || method == "PATCH" && r.URL.Path != "/docker-registry/entry" {
			t.Errorf("unexpected registry write %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	target, auth := registryFixture(srv.URL)
	d := Driver{HTTP: srv.Client()}
	err := d.ensureRegistry(t.Context(), target, &auth)
	if method == "" {
		if err == nil || writes.Load() != 0 || strings.Contains(err.Error(), auth.Password) {
			t.Fatal("expected rejection without any registry write or credential disclosure")
		}
	} else if err != nil || writes.Load() != 1 {
		t.Fatalf("expected one successful %s", method)
	}
}

func TestRegistryScopeValidation(t *testing.T) {
	for _, scope := range []string{"", "registry.example/", "/team", "registry.example//team", "registry.example/../team", "https://registry.example/team", "registry.example/a?b"} {
		if validRegistryScope(scope) {
			t.Errorf("accepted invalid scope %q", scope)
		}
	}
	if !validRegistryScope("registry.example:5000/org/team") || RegistryName("registry.example/org/team/") != "opengent-team" {
		t.Fatal("invalid nested registry scope handling")
	}
}
