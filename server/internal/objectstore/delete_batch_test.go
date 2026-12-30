package objectstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type closeHookReadCloser struct {
	io.ReadCloser
	onClose func()
}

func (c *closeHookReadCloser) Close() error {
	err := c.ReadCloser.Close()
	if c.onClose != nil {
		c.onClose()
		c.onClose = nil
	}
	return err
}

func (m *mockS3Server) storeWithMaxRetries(tb testing.TB, maxRetries int) *Store {
	tb.Helper()
	cli, err := minio.New(strings.TrimPrefix(m.srv.URL, "http://"), &minio.Options{
		Creds:        credentials.NewStaticV4("ak", "sk", ""),
		Secure:       false,
		Region:       "us-east-1",
		BucketLookup: minio.BucketLookupPath,
		MaxRetries:   maxRetries,
	})
	if err != nil {
		tb.Fatalf("minio.New: %v", err)
	}
	return &Store{cli: cli, bucket: "bench-bucket", ttl: 5 * time.Minute}
}

func TestObjectStoreDeleteBatchFailClosedScopeValidation(t *testing.T) {
	scopeA, err := TenantScope(tenantA)
	if err != nil {
		t.Fatal(err)
	}
	scopeB, err := TenantScope(tenantB)
	if err != nil {
		t.Fatal(err)
	}
	platScope := PlatformScope()

	validA := func(i int) string {
		k, err := scopeA.Key("instances", "ins_1", "packs", fmt.Sprintf("pck_%04d.pack", i))
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	validB, err := scopeB.Key("instances", "ins_1", "packs", "secret.pack")
	if err != nil {
		t.Fatal(err)
	}
	validPlat, err := platScope.Key("agent-artifacts", "sha256", "abc.tar.gz")
	if err != nil {
		t.Fatal(err)
	}

	manyValid := make([]string, 1200)
	for i := range manyValid {
		manyValid[i] = validA(i)
	}

	cases := []struct {
		name    string
		scope   Scope
		keys    []string
		wantErr error
	}{
		{
			name:    "zero scope with empty keys",
			scope:   Scope{},
			keys:    nil,
			wantErr: ErrOutOfScope,
		},
		{
			name:    "zero scope with key",
			scope:   Scope{},
			keys:    []string{validA(0)},
			wantErr: ErrOutOfScope,
		},
		{
			name:    "cross-tenant key at index 0",
			scope:   scopeA,
			keys:    []string{validB, validA(0), validA(1)},
			wantErr: ErrOutOfScope,
		},
		{
			name:    "cross-tenant key in middle",
			scope:   scopeA,
			keys:    []string{validA(0), validB, validA(1)},
			wantErr: ErrOutOfScope,
		},
		{
			name:    "cross-tenant key at exact index 1001 in chunk 2",
			scope:   scopeA,
			keys:    append(append(slices.Clone(manyValid[:1001]), validB), manyValid[1001:]...),
			wantErr: ErrOutOfScope,
		},
		{
			name:    "dot-dot traversal at exact index 1001 in chunk 2",
			scope:   scopeA,
			keys:    append(append(slices.Clone(manyValid[:1001]), "tenants/"+tenantA+"/../"+tenantB+"/escape.pack"), manyValid[1001:]...),
			wantErr: ErrInvalidKey,
		},
		{
			name:    "cross-tenant key at last index past chunk boundary (1200+1)",
			scope:   scopeA,
			keys:    append(slices.Clone(manyValid), validB),
			wantErr: ErrOutOfScope,
		},
		{
			name:    "dot-dot traversal escaping tenant",
			scope:   scopeA,
			keys:    []string{validA(0), "tenants/" + tenantA + "/../" + tenantB + "/x"},
			wantErr: ErrInvalidKey,
		},
		{
			name:    "empty key in slice",
			scope:   scopeA,
			keys:    []string{validA(0), ""},
			wantErr: ErrOutOfScope,
		},
		{
			name:    "bare scope prefix",
			scope:   scopeA,
			keys:    []string{validA(0), "tenants/" + tenantA + "/"},
			wantErr: ErrOutOfScope,
		},
		{
			name:    "double slash segment",
			scope:   scopeA,
			keys:    []string{validA(0), "tenants/" + tenantA + "//x"},
			wantErr: ErrInvalidKey,
		},
		{
			name:    "hidden dot segment",
			scope:   scopeA,
			keys:    []string{validA(0), "tenants/" + tenantA + "/.hidden"},
			wantErr: ErrInvalidKey,
		},
		{
			name:    "tenant prefix lookalike without slash",
			scope:   scopeA,
			keys:    []string{"tenants/" + tenantA + "x/y"},
			wantErr: ErrOutOfScope,
		},
		{
			name:    "platform key inside tenant scope",
			scope:   scopeA,
			keys:    []string{validA(0), validPlat},
			wantErr: ErrOutOfScope,
		},
		{
			name:    "tenant key inside platform scope",
			scope:   platScope,
			keys:    []string{validPlat, validA(0)},
			wantErr: ErrOutOfScope,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newMockS3Server(mockS3Config{recordKeys: true})
			defer srv.close()
			st := srv.store(t)

			err := st.DeleteBatch(context.Background(), tc.scope, tc.keys)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("DeleteBatch() err = %v, want %v", err, tc.wantErr)
			}
			var batchErr *DeleteBatchError
			if errors.As(err, &batchErr) {
				t.Fatalf("scope validation error must NOT be wrapped as *DeleteBatchError: %v", err)
			}
			if got := srv.totalReqs.Load(); got != 0 {
				t.Fatalf("HTTP requests = %d, want 0 (fail-closed before any S3 call)", got)
			}
			if len(srv.deletedKeys) != 0 {
				t.Fatalf("deletedKeys = %v, want empty", srv.deletedKeys)
			}
		})
	}
}

func TestObjectStoreDeleteBatchChunkingAndDedup(t *testing.T) {
	scope, err := TenantScope(tenantA)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name           string
		n              int
		duplicate      bool
		wantBatchReqs  int64
		wantSingleReqs int64
		wantMaxBatch   int64
		wantDeleted    int
	}{
		{name: "empty", n: 0, wantBatchReqs: 0, wantSingleReqs: 0, wantMaxBatch: 0, wantDeleted: 0},
		{name: "single", n: 1, wantBatchReqs: 0, wantSingleReqs: 1, wantMaxBatch: 0, wantDeleted: 1},
		{name: "single_dedup", n: 1, duplicate: true, wantBatchReqs: 0, wantSingleReqs: 1, wantMaxBatch: 0, wantDeleted: 1},
		{name: "pair", n: 2, wantBatchReqs: 1, wantSingleReqs: 0, wantMaxBatch: 2, wantDeleted: 2},
		{name: "dedup_duplicates", n: 5, duplicate: true, wantBatchReqs: 1, wantSingleReqs: 0, wantMaxBatch: 5, wantDeleted: 5},
		{name: "boundary_999", n: 999, wantBatchReqs: 1, wantSingleReqs: 0, wantMaxBatch: 999, wantDeleted: 999},
		{name: "boundary_1000", n: 1000, wantBatchReqs: 1, wantSingleReqs: 0, wantMaxBatch: 1000, wantDeleted: 1000},
		{name: "boundary_1001", n: 1001, wantBatchReqs: 2, wantSingleReqs: 0, wantMaxBatch: 1000, wantDeleted: 1001},
		{name: "boundary_2000", n: 2000, wantBatchReqs: 2, wantSingleReqs: 0, wantMaxBatch: 1000, wantDeleted: 2000},
		{name: "boundary_2500", n: 2500, wantBatchReqs: 3, wantSingleReqs: 0, wantMaxBatch: 1000, wantDeleted: 2500},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newMockS3Server(mockS3Config{recordKeys: true})
			defer srv.close()
			st := srv.store(t)

			keys := makeBenchKeys(t, scope, tc.n)
			input := keys
			if tc.duplicate {
				input = append(slices.Clone(keys), keys...)
			}

			if err := st.DeleteBatch(context.Background(), scope, input); err != nil {
				t.Fatalf("DeleteBatch() err = %v", err)
			}
			if got := srv.batchDeleteReqs.Load(); got != tc.wantBatchReqs {
				t.Fatalf("batchDeleteReqs = %d, want %d", got, tc.wantBatchReqs)
			}
			if got := srv.singleDeleteReqs.Load(); got != tc.wantSingleReqs {
				t.Fatalf("singleDeleteReqs = %d, want %d", got, tc.wantSingleReqs)
			}
			if got := srv.maxBatchSize.Load(); got != tc.wantMaxBatch {
				t.Fatalf("maxBatchSize = %d, want %d", got, tc.wantMaxBatch)
			}
			if len(srv.deletedKeys) != tc.wantDeleted {
				t.Fatalf("deleted keys count = %d, want %d", len(srv.deletedKeys), tc.wantDeleted)
			}
			if !slices.Equal(srv.deletedKeys, keys) {
				t.Fatalf("deleted keys order/content mismatch")
			}
		})
	}

	t.Run("duplicates spanning across chunk boundary collapse before chunking", func(t *testing.T) {
		unique1000 := makeBenchKeys(t, scope, 1000)
		input := make([]string, 0, 1250)
		input = append(input, unique1000...)
		for i := range 250 {
			input = append(input, unique1000[i*4])
		}

		srv := newMockS3Server(mockS3Config{recordKeys: true})
		defer srv.close()
		st := srv.store(t)

		if err := st.DeleteBatch(context.Background(), scope, input); err != nil {
			t.Fatalf("DeleteBatch() err = %v", err)
		}
		if got := srv.batchDeleteReqs.Load(); got != 1 {
			t.Fatalf("batchDeleteReqs = %d, want 1 (duplicates past index 1000 must collapse before chunking)", got)
		}
		if len(srv.deletedKeys) != 1000 || !slices.Equal(srv.deletedKeys, unique1000) {
			t.Fatalf("deletedKeys len = %d, want exact 1000 unique keys", len(srv.deletedKeys))
		}
	})

	t.Run("duplicates interleaved across 2 chunks collapse cleanly and preserve partial errors", func(t *testing.T) {
		unique1005 := makeBenchKeys(t, scope, 1005)
		input := make([]string, 0, 1300)
		input = append(input, unique1005[:1000]...)
		input = append(input, unique1005[10], unique1005[500], unique1005[999])
		input = append(input, unique1005[1000:]...)
		input = append(input, unique1005[1002], unique1005[10], unique1005[1004])

		failKeys := map[string]mockS3DeleteErr{
			unique1005[10]:   {Key: unique1005[10], Code: "AccessDenied", Message: "denied 10"},
			unique1005[1002]: {Key: unique1005[1002], Code: "AccessDenied", Message: "denied 1002"},
		}
		srv := newMockS3Server(mockS3Config{failKeys: failKeys, recordKeys: true})
		defer srv.close()
		st := srv.store(t)

		err := st.DeleteBatch(context.Background(), scope, input)
		var batchErr *DeleteBatchError
		if !errors.As(err, &batchErr) {
			t.Fatalf("expected *DeleteBatchError, got %v", err)
		}
		if got := srv.batchDeleteReqs.Load(); got != 2 {
			t.Fatalf("batchDeleteReqs = %d, want 2", got)
		}
		if len(batchErr.Failed) != 2 || batchErr.Failed[unique1005[10]] == nil || batchErr.Failed[unique1005[1002]] == nil {
			t.Fatalf("unexpected Failed map: %v", batchErr.Failed)
		}
		if len(srv.deletedKeys) != 1003 {
			t.Fatalf("deletedKeys = %d, want 1003 (zero duplicate deletes)", len(srv.deletedKeys))
		}
	})
}

func TestObjectStoreDeleteBatchIdempotencyAndBucketErrors(t *testing.T) {
	scope, err := TenantScope(tenantA)
	if err != nil {
		t.Fatal(err)
	}
	keys := makeBenchKeys(t, scope, 10)

	t.Run("NoSuchKey in DeleteResult is idempotent success", func(t *testing.T) {
		srv := newMockS3Server(mockS3Config{
			failKeys: map[string]mockS3DeleteErr{
				keys[2]: {Key: keys[2], Code: minio.NoSuchKey, Message: "The specified key does not exist."},
				keys[7]: {Key: keys[7], Code: minio.NoSuchKey, Message: "The specified key does not exist."},
			},
		})
		defer srv.close()
		st := srv.store(t)

		if err := st.DeleteBatch(context.Background(), scope, keys); err != nil {
			t.Fatalf("DeleteBatch() with NoSuchKey err = %v, want nil", err)
		}
	})

	t.Run("single key NoSuchKey is idempotent and single key 403 returns DeleteBatchError", func(t *testing.T) {
		k := keys[0]
		srv := newMockS3Server(mockS3Config{
			singleNotFoundKeys: map[string]bool{k: true},
		})
		st := srv.store(t)
		if err := st.DeleteBatch(context.Background(), scope, []string{k}); err != nil {
			t.Fatalf("single key NoSuchKey err = %v, want nil", err)
		}
		srv.close()

		srvFail := newMockS3Server(mockS3Config{
			singleFailDetails: map[string]mockS3SingleFail{
				k: {status: http.StatusForbidden, code: "AccessDenied"},
			},
		})
		defer srvFail.close()
		err := srvFail.storeWithMaxRetries(t, 1).DeleteBatch(context.Background(), scope, []string{k})
		var batchErr *DeleteBatchError
		if !errors.As(err, &batchErr) || batchErr.Failed[k] == nil {
			t.Fatalf("single key 403 err = %v, want *DeleteBatchError with key %s", err, k)
		}
	})

	t.Run("single key ambiguous or non-NoSuchKey 404 fails closed", func(t *testing.T) {
		k := keys[0]
		cases := []struct {
			name            string
			detail          mockS3SingleFail
			wantUnconfirmed bool
			wantS3Code      string
		}{
			{
				name:            "empty body 404",
				detail:          mockS3SingleFail{status: http.StatusNotFound, rawBody: true, body: ""},
				wantUnconfirmed: true,
			},
			{
				name:            "malformed XML 404",
				detail:          mockS3SingleFail{status: http.StatusNotFound, rawBody: true, contentType: "application/xml", body: `<Error><Code>NoSuchBucket`},
				wantUnconfirmed: true,
			},
			{
				name:            "reverse proxy HTML 404",
				detail:          mockS3SingleFail{status: http.StatusNotFound, rawBody: true, contentType: "text/html", body: `<html><body>404 Not Found</body></html>`},
				wantUnconfirmed: true,
			},
			{
				name:       "empty Error XML without Code 404",
				detail:     mockS3SingleFail{status: http.StatusNotFound, rawBody: true, contentType: "application/xml", body: `<Error/>`},
				wantS3Code: "",
			},
			{
				name:       "explicit NoSuchBucket XML 404",
				detail:     mockS3SingleFail{status: http.StatusNotFound, code: minio.NoSuchBucket},
				wantS3Code: minio.NoSuchBucket,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv := newMockS3Server(mockS3Config{
					singleFailDetails: map[string]mockS3SingleFail{k: tc.detail},
				})
				defer srv.close()

				err := srv.storeWithMaxRetries(t, 1).DeleteBatch(context.Background(), scope, []string{k})
				if err == nil {
					t.Fatalf("DeleteBatch(%s) = nil, want fail-closed error", tc.name)
				}
				var batchErr *DeleteBatchError
				if !errors.As(err, &batchErr) || batchErr.Failed[k] == nil {
					t.Fatalf("DeleteBatch(%s) err = %v, want *DeleteBatchError containing %s", tc.name, err, k)
				}
				if errors.Is(err, ErrNotFound) || errors.Is(batchErr.Failed[k], ErrNotFound) {
					t.Fatalf("DeleteBatch(%s) must NOT be masked as ErrNotFound: %v", tc.name, err)
				}
				if tc.wantUnconfirmed && !errors.Is(batchErr.Failed[k], ErrUnconfirmedDelete) {
					t.Fatalf("DeleteBatch(%s) err = %v, want ErrUnconfirmedDelete", tc.name, batchErr.Failed[k])
				}
				if tc.wantS3Code != "" {
					var s3Err minio.ErrorResponse
					if !errors.As(batchErr.Failed[k], &s3Err) || s3Err.Code != tc.wantS3Code {
						t.Fatalf("DeleteBatch(%s) s3Err = %+v, want code %q", tc.name, s3Err, tc.wantS3Code)
					}
				}
			})
		}
	})

	t.Run("501 fallback single-key empty-body 404 fails closed", func(t *testing.T) {
		subKeys := keys[:3]
		srv := newMockS3Server(mockS3Config{
			batchUnsupported: http.StatusNotImplemented,
			singleFailDetails: map[string]mockS3SingleFail{
				subKeys[1]: {status: http.StatusNotFound, rawBody: true, body: ""},
			},
		})
		defer srv.close()

		err := srv.storeWithMaxRetries(t, 1).DeleteBatch(context.Background(), scope, subKeys)
		var batchErr *DeleteBatchError
		if !errors.As(err, &batchErr) || len(batchErr.Failed) != 1 || !errors.Is(batchErr.Failed[subKeys[1]], ErrUnconfirmedDelete) {
			t.Fatalf("501 fallback empty-body 404 err = %v, want ErrUnconfirmedDelete on %s only", err, subKeys[1])
		}
		if errors.Is(batchErr.Failed[subKeys[1]], ErrNotFound) {
			t.Fatalf("501 fallback empty-body 404 must not be masked as ErrNotFound: %v", batchErr.Failed[subKeys[1]])
		}
	})

	t.Run("NoSuchBucket 404 fails closed and is NOT swallowed", func(t *testing.T) {
		allKeys := makeBenchKeys(t, scope, 1200)
		srv := newMockS3Server(mockS3Config{
			batchHTTPStatus: http.StatusNotFound,
			batchErrorCode:  minio.NoSuchBucket,
		})
		defer srv.close()
		st := srv.store(t)

		err := st.DeleteBatch(context.Background(), scope, allKeys)
		if err == nil {
			t.Fatal("expected error for NoSuchBucket")
		}
		var batchErr *DeleteBatchError
		if !errors.As(err, &batchErr) {
			t.Fatalf("expected *DeleteBatchError, got %T: %v", err, err)
		}
		if len(batchErr.Failed) != len(allKeys) {
			t.Fatalf("failed count = %d, want %d (all keys)", len(batchErr.Failed), len(allKeys))
		}
		if errors.Is(err, ErrNotFound) {
			t.Fatalf("NoSuchBucket must not be masked as ErrNotFound: %v", err)
		}
		var s3Err minio.ErrorResponse
		if !errors.As(batchErr.Failed[allKeys[0]], &s3Err) || s3Err.Code != minio.NoSuchBucket {
			t.Fatalf("expected structured NoSuchBucket error, got %v (s3Err=%+v)", batchErr.Failed[allKeys[0]], s3Err)
		}
		if got := srv.batchDeleteReqs.Load(); got != 1 {
			t.Fatalf("expected bucket-level 404 to abort chunk 2; batchDeleteReqs = %d, want 1", got)
		}
	})
}

func TestObjectStoreDeleteBatchPartialAndMalformedFailures(t *testing.T) {
	scope, err := TenantScope(tenantA)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("multi-chunk partial per-key errors continue across chunks and report exact failed keys", func(t *testing.T) {
		keys := makeBenchKeys(t, scope, 1500)
		wantFail := map[string]mockS3DeleteErr{
			keys[3]:    {Key: keys[3], Code: "AccessDenied", Message: "denied 3"},
			keys[999]:  {Key: keys[999], Code: "AccessDenied", Message: "denied 999"},
			keys[1234]: {Key: keys[1234], Code: "AccessDenied", Message: "denied 1234"},
		}
		srv := newMockS3Server(mockS3Config{
			failKeys:   wantFail,
			recordKeys: true,
		})
		defer srv.close()
		st := srv.store(t)

		err := st.DeleteBatch(context.Background(), scope, keys)
		var batchErr *DeleteBatchError
		if !errors.As(err, &batchErr) {
			t.Fatalf("expected *DeleteBatchError, got %v", err)
		}
		if got := srv.batchDeleteReqs.Load(); got != 2 {
			t.Fatalf("batchDeleteReqs = %d, want 2 (must continue after per-key errors)", got)
		}
		if len(batchErr.Failed) != len(wantFail) {
			t.Fatalf("failed count = %d, want %d", len(batchErr.Failed), len(wantFail))
		}
		for k := range wantFail {
			if _, ok := batchErr.Failed[k]; !ok {
				t.Fatalf("expected key %s in Failed", k)
			}
		}
		if len(srv.deletedKeys) != len(keys)-len(wantFail) {
			t.Fatalf("deletedKeys = %d, want %d", len(srv.deletedKeys), len(keys)-len(wantFail))
		}
	})

	t.Run("malformed XML 200 OK response fails closed for every key in chunk", func(t *testing.T) {
		keys := makeBenchKeys(t, scope, 10)
		srv := newMockS3Server(mockS3Config{
			batchRawBody: `<DeleteResult><Deleted><Key>truncated`,
		})
		defer srv.close()
		st := srv.store(t)

		err := st.DeleteBatch(context.Background(), scope, keys)
		var batchErr *DeleteBatchError
		if !errors.As(err, &batchErr) {
			t.Fatalf("expected *DeleteBatchError, got %v", err)
		}
		if len(batchErr.Failed) != len(keys) {
			t.Fatalf("failed count = %d, want %d (fail-closed on corrupt XML)", len(batchErr.Failed), len(keys))
		}
	})

	t.Run("empty 200 OK body fails closed", func(t *testing.T) {
		keys := makeBenchKeys(t, scope, 5)
		srv := newMockS3Server(mockS3Config{
			batchRawBody: " ",
		})
		defer srv.close()
		st := srv.store(t)

		err := st.DeleteBatch(context.Background(), scope, keys)
		var batchErr *DeleteBatchError
		if !errors.As(err, &batchErr) {
			t.Fatalf("expected *DeleteBatchError, got %v", err)
		}
		if len(batchErr.Failed) != len(keys) {
			t.Fatalf("failed count = %d, want %d", len(batchErr.Failed), len(keys))
		}
	})

	t.Run("200 OK with partial NotImplemented per-key error does not drop error", func(t *testing.T) {
		keys := makeBenchKeys(t, scope, 2)
		srv := newMockS3Server(mockS3Config{
			failKeys: map[string]mockS3DeleteErr{
				keys[1]: {Key: keys[1], Code: minio.NotImplemented, Message: "odd per-key 501"},
			},
		})
		defer srv.close()
		st := srv.store(t)

		err := st.DeleteBatch(context.Background(), scope, keys)
		var batchErr *DeleteBatchError
		if !errors.As(err, &batchErr) {
			t.Fatalf("expected *DeleteBatchError, got %v", err)
		}
		if len(batchErr.Failed) != 1 || batchErr.Failed[keys[1]] == nil {
			t.Fatalf("expected only keys[1] failed, got %v", batchErr.Failed)
		}
	})

	t.Run("HTTP 403 bucket-level error aborts remaining chunks", func(t *testing.T) {
		keys := makeBenchKeys(t, scope, 1500)
		srv := newMockS3Server(mockS3Config{
			batchHTTPStatus: http.StatusForbidden,
			batchErrorCode:  "AccessDenied",
		})
		defer srv.close()
		st := srv.store(t)

		err := st.DeleteBatch(context.Background(), scope, keys)
		var batchErr *DeleteBatchError
		if !errors.As(err, &batchErr) {
			t.Fatalf("expected *DeleteBatchError, got %v", err)
		}
		if len(batchErr.Failed) != len(keys) {
			t.Fatalf("failed count = %d, want %d", len(batchErr.Failed), len(keys))
		}
		if got := srv.batchDeleteReqs.Load(); got != 1 {
			t.Fatalf("batchDeleteReqs = %d, want 1 (abort chunk 2)", got)
		}
	})

	t.Run("empty DeleteResult XML fails closed for every requested key and aborts chunk 2", func(t *testing.T) {
		keys := makeBenchKeys(t, scope, 1200)
		srv := newMockS3Server(mockS3Config{
			batchRawBody: `<?xml version="1.0" encoding="UTF-8"?><DeleteResult></DeleteResult>`,
		})
		defer srv.close()
		st := srv.store(t)

		err := st.DeleteBatch(context.Background(), scope, keys)
		var batchErr *DeleteBatchError
		if !errors.As(err, &batchErr) {
			t.Fatalf("expected *DeleteBatchError, got %v", err)
		}
		if !errors.Is(err, ErrUnconfirmedDelete) {
			t.Fatalf("expected ErrUnconfirmedDelete, got %v", err)
		}
		if len(batchErr.Failed) != len(keys) {
			t.Fatalf("failed count = %d, want %d (all keys)", len(batchErr.Failed), len(keys))
		}
		if got := srv.batchDeleteReqs.Load(); got != 1 {
			t.Fatalf("batchDeleteReqs = %d, want 1 (abort chunk 2 when server confirms nothing)", got)
		}
	})

	t.Run("partial DeleteResult confirming 2 of 5 keys marks the 3 omitted keys failed", func(t *testing.T) {
		keys := makeBenchKeys(t, scope, 5)
		srv := newMockS3Server(mockS3Config{
			batchRawBody: fmt.Sprintf(
				`<?xml version="1.0" encoding="UTF-8"?><DeleteResult><Deleted><Key>%s</Key></Deleted><Deleted><Key>%s</Key></Deleted></DeleteResult>`,
				keys[1], keys[3],
			),
		})
		defer srv.close()
		st := srv.store(t)

		err := st.DeleteBatch(context.Background(), scope, keys)
		var batchErr *DeleteBatchError
		if !errors.As(err, &batchErr) {
			t.Fatalf("expected *DeleteBatchError, got %v", err)
		}
		if !errors.Is(err, ErrUnconfirmedDelete) {
			t.Fatalf("expected ErrUnconfirmedDelete, got %v", err)
		}
		if len(batchErr.Failed) != 3 {
			t.Fatalf("failed count = %d, want 3: %v", len(batchErr.Failed), batchErr.Failed)
		}
		for _, idx := range []int{0, 2, 4} {
			if !errors.Is(batchErr.Failed[keys[idx]], ErrUnconfirmedDelete) {
				t.Fatalf("omitted key %s err = %v, want ErrUnconfirmedDelete", keys[idx], batchErr.Failed[keys[idx]])
			}
		}
		for _, idx := range []int{1, 3} {
			if _, failed := batchErr.Failed[keys[idx]]; failed {
				t.Fatalf("confirmed key %s must not be in Failed", keys[idx])
			}
		}
	})

	t.Run("spurious unexpected Deleted key is ignored and omitted requested keys fail closed", func(t *testing.T) {
		keys := makeBenchKeys(t, scope, 3)
		otherScope, _ := TenantScope(tenantB)
		spuriousKey, _ := otherScope.Key("instances", "ins_other", "packs", "evil.pack")
		srv := newMockS3Server(mockS3Config{
			batchRawBody: fmt.Sprintf(
				`<?xml version="1.0" encoding="UTF-8"?><DeleteResult><Deleted><Key>%s</Key></Deleted><Deleted><Key>%s</Key></Deleted></DeleteResult>`,
				spuriousKey, keys[0],
			),
		})
		defer srv.close()
		st := srv.store(t)

		err := st.DeleteBatch(context.Background(), scope, keys)
		var batchErr *DeleteBatchError
		if !errors.As(err, &batchErr) {
			t.Fatalf("expected *DeleteBatchError, got %v", err)
		}
		if len(batchErr.Failed) != 2 {
			t.Fatalf("failed count = %d, want 2: %v", len(batchErr.Failed), batchErr.Failed)
		}
		if _, exists := batchErr.Failed[spuriousKey]; exists {
			t.Fatalf("spurious key must not leak into Failed: %v", batchErr.Failed)
		}
		if batchErr.Failed[keys[1]] == nil || batchErr.Failed[keys[2]] == nil || batchErr.Failed[keys[0]] != nil {
			t.Fatalf("unexpected Failed map: %v", batchErr.Failed)
		}
	})

	t.Run("contradictory Deleted and Error for same key fails closed", func(t *testing.T) {
		keys := makeBenchKeys(t, scope, 2)
		srv := newMockS3Server(mockS3Config{
			batchRawBody: fmt.Sprintf(
				`<?xml version="1.0" encoding="UTF-8"?><DeleteResult><Deleted><Key>%s</Key></Deleted><Deleted><Key>%s</Key></Deleted><Error><Key>%s</Key><Code>AccessDenied</Code><Message>denied</Message></Error></DeleteResult>`,
				keys[0], keys[1], keys[1],
			),
		})
		defer srv.close()
		st := srv.store(t)

		err := st.DeleteBatch(context.Background(), scope, keys)
		var batchErr *DeleteBatchError
		if !errors.As(err, &batchErr) {
			t.Fatalf("expected *DeleteBatchError, got %v", err)
		}
		if len(batchErr.Failed) != 1 || batchErr.Failed[keys[1]] == nil {
			t.Fatalf("expected only keys[1] failed, got %v", batchErr.Failed)
		}
	})

	for _, tc := range []struct {
		name   string
		status int
		code   string
	}{
		{name: "HTTP_403_AccessDenied", status: http.StatusForbidden, code: "AccessDenied"},
		{name: "HTTP_429_SlowDown", status: http.StatusTooManyRequests, code: "SlowDown"},
		{name: "HTTP_500_InternalError", status: http.StatusInternalServerError, code: "InternalError"},
		{name: "HTTP_503_ServiceUnavailable", status: http.StatusServiceUnavailable, code: "ServiceUnavailable"},
	} {
		t.Run(tc.name+"_aborts_remaining_chunks_and_fails_all_keys", func(t *testing.T) {
			keys := makeBenchKeys(t, scope, 1500)
			srv := newMockS3Server(mockS3Config{
				batchHTTPStatus: tc.status,
				batchErrorCode:  tc.code,
			})
			defer srv.close()
			st := srv.storeWithMaxRetries(t, 1)

			err := st.DeleteBatch(context.Background(), scope, keys)
			var batchErr *DeleteBatchError
			if !errors.As(err, &batchErr) {
				t.Fatalf("expected *DeleteBatchError, got %v", err)
			}
			if len(batchErr.Failed) != len(keys) {
				t.Fatalf("failed count = %d, want %d", len(batchErr.Failed), len(keys))
			}
			if got := srv.batchDeleteReqs.Load(); got != 1 {
				t.Fatalf("batchDeleteReqs = %d, want 1 (must abort chunk 2)", got)
			}
		})
	}

	t.Run("HTTP 503 on chunk 2 preserves chunk 1 confirmed deletes and fails chunk 2 and 3", func(t *testing.T) {
		keys := makeBenchKeys(t, scope, 2500)
		srv := newMockS3Server(mockS3Config{
			batchHTTPStatus: http.StatusServiceUnavailable,
			batchFailReqNum: 2,
			batchErrorCode:  "ServiceUnavailable",
			recordKeys:      true,
		})
		defer srv.close()
		st := srv.storeWithMaxRetries(t, 1)

		err := st.DeleteBatch(context.Background(), scope, keys)
		var batchErr *DeleteBatchError
		if !errors.As(err, &batchErr) {
			t.Fatalf("expected *DeleteBatchError, got %v", err)
		}
		if got := srv.batchDeleteReqs.Load(); got != 2 {
			t.Fatalf("batchDeleteReqs = %d, want 2 (chunk 3 must be aborted)", got)
		}
		if len(batchErr.Failed) != 1500 {
			t.Fatalf("failed count = %d, want 1500 (chunk 2 + chunk 3)", len(batchErr.Failed))
		}
		for _, k := range keys[:1000] {
			if _, isFailed := batchErr.Failed[k]; isFailed {
				t.Fatalf("chunk 1 confirmed key %s must not be marked failed", k)
			}
		}
		for _, k := range keys[1000:] {
			if batchErr.Failed[k] == nil {
				t.Fatalf("chunk 2/3 key %s must be marked failed", k)
			}
		}
	})

	for _, midBody := range []bool{false, true} {
		name := "tcp_reset_before_headers"
		if midBody {
			name = "tcp_reset_mid_body_eof"
		}
		t.Run(name+"_chunk1_fails_all_keys", func(t *testing.T) {
			keys := makeBenchKeys(t, scope, 1500)
			srv := newMockS3Server(mockS3Config{
				tcpResetOnReq:   1,
				tcpResetMidBody: midBody,
			})
			defer srv.close()
			st := srv.storeWithMaxRetries(t, 1)

			err := st.DeleteBatch(context.Background(), scope, keys)
			var batchErr *DeleteBatchError
			if !errors.As(err, &batchErr) {
				t.Fatalf("expected *DeleteBatchError, got %v", err)
			}
			if len(batchErr.Failed) != len(keys) {
				t.Fatalf("failed count = %d, want %d", len(batchErr.Failed), len(keys))
			}
			if got := srv.batchDeleteReqs.Load(); got != 1 {
				t.Fatalf("batchDeleteReqs = %d, want 1", got)
			}
		})

		t.Run(name+"_chunk2_preserves_chunk1_and_fails_chunk2_and_3", func(t *testing.T) {
			keys := makeBenchKeys(t, scope, 2500)
			srv := newMockS3Server(mockS3Config{
				tcpResetOnReq:   2,
				tcpResetMidBody: midBody,
				recordKeys:      true,
			})
			defer srv.close()
			st := srv.storeWithMaxRetries(t, 1)

			err := st.DeleteBatch(context.Background(), scope, keys)
			var batchErr *DeleteBatchError
			if !errors.As(err, &batchErr) {
				t.Fatalf("expected *DeleteBatchError, got %v", err)
			}
			if got := srv.batchDeleteReqs.Load(); got != 2 {
				t.Fatalf("batchDeleteReqs = %d, want 2 (chunk 3 must be aborted)", got)
			}
			if len(batchErr.Failed) != 1500 {
				t.Fatalf("failed count = %d, want 1500", len(batchErr.Failed))
			}
			for _, k := range keys[:1000] {
				if _, isFailed := batchErr.Failed[k]; isFailed {
					t.Fatalf("chunk 1 key %s must not be marked failed", k)
				}
			}
			for _, k := range keys[1000:] {
				if batchErr.Failed[k] == nil {
					t.Fatalf("chunk 2/3 key %s must be marked failed", k)
				}
			}
		})
	}
}

func TestObjectStoreDeleteBatchUnsupportedFallback(t *testing.T) {
	scope, err := TenantScope(tenantA)
	if err != nil {
		t.Fatal(err)
	}

	for _, status := range []int{http.StatusNotImplemented, http.StatusMethodNotAllowed} {
		t.Run(fmt.Sprintf("status_%d_multi_chunk_fallback", status), func(t *testing.T) {
			keys := makeBenchKeys(t, scope, 1200)
			srv := newMockS3Server(mockS3Config{
				batchUnsupported: status,
				recordKeys:       true,
			})
			defer srv.close()
			st := srv.store(t)

			if err := st.DeleteBatch(context.Background(), scope, keys); err != nil {
				t.Fatalf("DeleteBatch() err = %v", err)
			}
			if got := srv.batchDeleteReqs.Load(); got != 1 {
				t.Fatalf("batchDeleteReqs = %d, want 1 (must not retry batch on chunk 2)", got)
			}
			if got := srv.singleDeleteReqs.Load(); got != int64(len(keys)) {
				t.Fatalf("singleDeleteReqs = %d, want %d", got, len(keys))
			}
			if len(srv.deletedKeys) != len(keys) {
				t.Fatalf("deletedKeys = %d, want %d", len(srv.deletedKeys), len(keys))
			}
		})
	}

	for _, status := range []int{http.StatusNotImplemented, http.StatusMethodNotAllowed} {
		t.Run(fmt.Sprintf("status_%d_fallback_preserves_NoSuchKey_and_partial_errors", status), func(t *testing.T) {
			keys := makeBenchKeys(t, scope, 40)
			srv := newMockS3Server(mockS3Config{
				batchUnsupported: status,
				singleNotFoundKeys: map[string]bool{
					keys[4]:  true,
					keys[19]: true,
				},
				singleFailDetails: map[string]mockS3SingleFail{
					keys[7]:  {status: http.StatusForbidden, code: "AccessDenied"},
					keys[15]: {status: http.StatusInternalServerError, code: "InternalError"},
					keys[31]: {status: http.StatusNotFound, code: minio.NoSuchBucket},
				},
				recordKeys: true,
			})
			defer srv.close()
			st := srv.storeWithMaxRetries(t, 1)

			err := st.DeleteBatch(context.Background(), scope, keys)
			var batchErr *DeleteBatchError
			if !errors.As(err, &batchErr) {
				t.Fatalf("expected *DeleteBatchError, got %v", err)
			}
			if got := srv.batchDeleteReqs.Load(); got != 1 {
				t.Fatalf("batchDeleteReqs = %d, want 1", got)
			}
			if len(batchErr.Failed) != 3 {
				t.Fatalf("failed count = %d, want 3: %v", len(batchErr.Failed), batchErr.Failed)
			}
			if batchErr.Failed[keys[7]] == nil || batchErr.Failed[keys[15]] == nil || batchErr.Failed[keys[31]] == nil {
				t.Fatalf("unexpected failed keys: %v", batchErr.Failed)
			}
			if batchErr.Failed[keys[4]] != nil || batchErr.Failed[keys[19]] != nil {
				t.Fatalf("NoSuchKey entries must not be in Failed: %v", batchErr.Failed)
			}
			if errors.Is(batchErr.Failed[keys[31]], ErrNotFound) {
				t.Fatalf("NoSuchBucket in fallback must not be masked as ErrNotFound: %v", batchErr.Failed[keys[31]])
			}
		})
	}
}

func TestObjectStoreDeleteBatchContextCancellationAndNoGoroutineLeak(t *testing.T) {
	scope, err := TenantScope(tenantA)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("pre-canceled context makes zero HTTP calls", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		srv := newMockS3Server(mockS3Config{recordKeys: true})
		defer srv.close()
		st := srv.store(t)

		err := st.DeleteBatch(ctx, scope, makeBenchKeys(t, scope, 50))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("DeleteBatch() err = %v, want context.Canceled", err)
		}
		var batchErr *DeleteBatchError
		if errors.As(err, &batchErr) {
			t.Fatalf("pre-canceled ctx should return direct ctx error (0 deleted), got %T", err)
		}
		if got := srv.totalReqs.Load(); got != 0 {
			t.Fatalf("totalReqs = %d, want 0", got)
		}
	})

	t.Run("canceled mid-chunk 1 leaves zero leaked goroutines", func(t *testing.T) {
		keys := makeBenchKeys(t, scope, 1500)
		runtime.GC()
		beforeG := runtime.NumGoroutine()

		for range 3 {
			ctx, cancel := context.WithCancel(context.Background())
			srv := newMockS3Server(mockS3Config{
				rtt:                 30 * time.Millisecond,
				cancelAfterRequests: 1,
				cancelFn:            cancel,
			})
			st := srv.store(t)

			err := st.DeleteBatch(ctx, scope, keys)
			cancel()
			srv.close()

			if !errors.Is(err, context.Canceled) {
				t.Fatalf("DeleteBatch() err = %v, want context.Canceled", err)
			}
			var batchErr *DeleteBatchError
			if !errors.As(err, &batchErr) {
				t.Fatalf("expected *DeleteBatchError, got %T: %v", err, err)
			}
			if len(batchErr.Failed) != len(keys) {
				t.Fatalf("failed count = %d, want %d (all keys)", len(batchErr.Failed), len(keys))
			}
		}

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			runtime.GC()
			if runtime.NumGoroutine() <= beforeG+4 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if afterG := runtime.NumGoroutine(); afterG > beforeG+4 {
			t.Fatalf("goroutine leak detected: before=%d after=%d", beforeG, afterG)
		}
	})

	t.Run("canceled between chunk 1 and chunk 2 preserves chunk 1 confirmed deletes", func(t *testing.T) {
		keys := makeBenchKeys(t, scope, 1500)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		srv := newMockS3Server(mockS3Config{recordKeys: true})
		defer srv.close()

		var reqCount int
		baseRT := http.DefaultTransport.(*http.Transport).Clone()
		cli, err := minio.New(strings.TrimPrefix(srv.srv.URL, "http://"), &minio.Options{
			Creds:        credentials.NewStaticV4("ak", "sk", ""),
			Secure:       false,
			Region:       "us-east-1",
			BucketLookup: minio.BucketLookupPath,
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				resp, err := baseRT.RoundTrip(req)
				if err != nil {
					return nil, err
				}
				reqCount++
				if reqCount == 1 {
					resp.Body = &closeHookReadCloser{ReadCloser: resp.Body, onClose: cancel}
				}
				return resp, nil
			}),
		})
		if err != nil {
			t.Fatal(err)
		}
		st := &Store{cli: cli, bucket: "bench-bucket", ttl: 5 * time.Minute}

		err = st.DeleteBatch(ctx, scope, keys)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("DeleteBatch() err = %v, want context.Canceled", err)
		}
		var batchErr *DeleteBatchError
		if !errors.As(err, &batchErr) {
			t.Fatalf("expected *DeleteBatchError, got %T: %v", err, err)
		}
		if got := srv.batchDeleteReqs.Load(); got != 1 {
			t.Fatalf("batchDeleteReqs = %d, want 1 (chunk 2 must not be sent)", got)
		}
		if len(batchErr.Failed) != 500 {
			t.Fatalf("failed count = %d, want 500 (chunk 2 only)", len(batchErr.Failed))
		}
		for _, k := range keys[:1000] {
			if _, isFailed := batchErr.Failed[k]; isFailed {
				t.Fatalf("chunk 1 confirmed key %s must not be marked failed", k)
			}
		}
		for _, k := range keys[1000:] {
			if !errors.Is(batchErr.Failed[k], context.Canceled) {
				t.Fatalf("chunk 2 unsent key %s failed err = %v, want context.Canceled", k, batchErr.Failed[k])
			}
		}
	})

	t.Run("canceled mid-chunk 2 of 3 chunks preserves chunk 1 and fails chunk 2 and 3 with zero goroutine leak", func(t *testing.T) {
		keys := makeBenchKeys(t, scope, 2500)
		runtime.GC()
		beforeG := runtime.NumGoroutine()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		srv := newMockS3Server(mockS3Config{
			rtt:                 25 * time.Millisecond,
			cancelAfterRequests: 2,
			cancelFn:            cancel,
			recordKeys:          true,
		})
		st := srv.store(t)

		err := st.DeleteBatch(ctx, scope, keys)
		cancel()
		srv.close()

		if !errors.Is(err, context.Canceled) {
			t.Fatalf("DeleteBatch() err = %v, want context.Canceled", err)
		}
		var batchErr *DeleteBatchError
		if !errors.As(err, &batchErr) {
			t.Fatalf("expected *DeleteBatchError, got %T: %v", err, err)
		}
		if got := srv.batchDeleteReqs.Load(); got != 2 {
			t.Fatalf("batchDeleteReqs = %d, want 2 (chunk 3 must not be sent)", got)
		}
		if len(batchErr.Failed) != 1500 {
			t.Fatalf("failed count = %d, want 1500 (chunk 2 + chunk 3)", len(batchErr.Failed))
		}
		for _, k := range keys[:1000] {
			if _, isFailed := batchErr.Failed[k]; isFailed {
				t.Fatalf("chunk 1 confirmed key %s must not be marked failed", k)
			}
		}
		for _, k := range keys[1000:] {
			if !errors.Is(batchErr.Failed[k], context.Canceled) {
				t.Fatalf("chunk 2/3 key %s failed err = %v, want context.Canceled", k, batchErr.Failed[k])
			}
		}

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			runtime.GC()
			if runtime.NumGoroutine() <= beforeG+4 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if afterG := runtime.NumGoroutine(); afterG > beforeG+4 {
			t.Fatalf("goroutine leak detected: before=%d after=%d", beforeG, afterG)
		}
	})

	t.Run("501 fallback stops promptly on canceled context", func(t *testing.T) {
		keys := makeBenchKeys(t, scope, 200)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		srv := newMockS3Server(mockS3Config{
			batchUnsupported:    http.StatusNotImplemented,
			rtt:                 5 * time.Millisecond,
			cancelAfterRequests: 6,
			cancelFn:            cancel,
		})
		defer srv.close()
		st := srv.store(t)

		err := st.DeleteBatch(ctx, scope, keys)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("DeleteBatch() err = %v, want context.Canceled", err)
		}
		if got := srv.singleDeleteReqs.Load(); got >= int64(len(keys)) {
			t.Fatalf("expected fallback to abort before all %d keys, got %d reqs", len(keys), got)
		}
	})
}

func TestObjectStoreDeleteBatchErrorDeterministic(t *testing.T) {
	e := &DeleteBatchError{
		Failed: map[string]error{
			"z": errors.New("err-z"),
			"a": errors.New("err-a"),
			"m": errors.New("err-m"),
		},
	}
	wantMsg := "delete batch: 3 keys failed (first: err-a)"
	for range 20 {
		if got := e.Error(); got != wantMsg {
			t.Fatalf("Error() = %q, want %q", got, wantMsg)
		}
		unwrapped := e.Unwrap()
		if len(unwrapped) != 3 || unwrapped[0].Error() != "err-a" || unwrapped[1].Error() != "err-m" || unwrapped[2].Error() != "err-z" {
			t.Fatalf("Unwrap() not deterministically sorted: %v", unwrapped)
		}
	}
}
