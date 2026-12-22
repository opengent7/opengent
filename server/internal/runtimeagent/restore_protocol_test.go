package runtimeagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/snapshot"
)

type restoreProtocolInit struct {
	protocol      string
	crossSanitize bool
	statusErr     error
	unpackErr     error
	sanitizeErr   error
	stops         atomic.Int32
	unpackCalls   atomic.Int32
	sanitizeCalls atomic.Int32
	data          []byte
}

func (i *restoreProtocolInit) Do(_ context.Context, req oginit.Request) (*oginit.Response, error) {
	if req.Op == oginit.OpStatus {
		return &oginit.Response{
			OK: true,
			Status: &oginit.Status{
				RestoreProtocol:       i.protocol,
				CrossInstanceSanitize: i.crossSanitize,
			},
		}, i.statusErr
	}
	if req.Op == oginit.OpStopRuntime {
		i.stops.Add(1)
	}
	if req.Op == oginit.OpSanitizeCrossInstanceSecrets {
		i.sanitizeCalls.Add(1)
		if i.sanitizeErr != nil {
			return nil, i.sanitizeErr
		}
	}
	return &oginit.Response{OK: true}, nil
}
func (*restoreProtocolInit) PackVolumes(context.Context, io.Writer, int) error { return nil }
func (i *restoreProtocolInit) UnpackVolumes(_ context.Context, r io.Reader, _ int) error {
	i.unpackCalls.Add(1)
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if i.unpackErr != nil {
		return i.unpackErr
	}
	i.data = data
	return nil
}

func TestRestoreProtocolRequiresMatchingOGInit(t *testing.T) {
	for _, tc := range []struct {
		name, protocol string
		err            error
		want           int
	}{
		{"old-init", "", nil, http.StatusNotImplemented},
		{"unknown-protocol", "staged-v0", nil, http.StatusNotImplemented},
		{"init-unreachable", RestoreProtocolStagedV1, errors.New("socket unavailable"), http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			init := &restoreProtocolInit{protocol: tc.protocol, statusErr: tc.err}
			agent := &Agent{cfg: Config{Init: init, Logger: quiet}}
			status := httptest.NewRecorder()
			agent.status(status, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
			var got StatusResponse
			if err := json.Unmarshal(status.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.RestoreProtocol != "" {
				t.Fatalf("unsupported init advertised safe restore: %+v", got)
			}
			body, _ := json.Marshal(RestoreRequest{SnapshotID: "snp_test", Key: bytes.Repeat([]byte{7}, 32), URLs: []string{"https://objects.invalid/segment"}})
			response := httptest.NewRecorder()
			agent.startRestore(response, httptest.NewRequest(http.MethodPost, "/v1/restore", bytes.NewReader(body)))
			if response.Code != tc.want {
				t.Fatalf("restore status %d, want %d: %s", response.Code, tc.want, response.Body.String())
			}
			if _, started := agent.jobs.status("restore"); started || init.stops.Load() != 0 || init.unpackCalls.Load() != 0 {
				t.Fatal("unsupported restore changed runtime or started writing data")
			}
		})
	}
}

func TestSuccessfulRestoreReportsVerifiedProtocol(t *testing.T) {
	for _, format := range []int{snapshot.FormatV1, snapshot.FormatV2} {
		for _, failUnpack := range []bool{false, true} {
			t.Run(strconv.Itoa(format)+"/fail="+strconv.FormatBool(failUnpack), func(t *testing.T) {
				const id = "snp_protocol_test"
				key := bytes.Repeat([]byte{7}, 32)
				contents := bytes.Repeat([]byte("restorable workspace contents\n"), 100)
				objects := map[string][]byte{}
				if format == snapshot.FormatV1 {
					var encrypted bytes.Buffer
					enc, err := snapshot.NewEncrypter(&encrypted, key, id)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := enc.Write(contents); err != nil {
						t.Fatal(err)
					}
					if err := enc.Close(); err != nil {
						t.Fatal(err)
					}
					objects["/segment"] = encrypted.Bytes()
				} else {
					keys, err := snapshot.DeriveKeys(key)
					if err != nil {
						t.Fatal(err)
					}
					result, err := snapshot.Backup(bytes.NewReader(contents), snapshot.BackupOptions{Keys: keys, SnapshotID: id, Packs: []string{"pack"}, PutPack: func(_ int, data []byte) error { objects["/pack"] = bytes.Clone(data); return nil }})
					if err != nil {
						t.Fatal(err)
					}
					index, err := keys.SealIndex(result.Index, id)
					if err != nil {
						t.Fatal(err)
					}
					objects["/index"] = index
				}
				objectServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					data, ok := objects[r.URL.Path]
					if !ok {
						http.NotFound(w, r)
						return
					}
					http.ServeContent(w, r, "object", time.Time{}, bytes.NewReader(data))
				}))
				defer objectServer.Close()
				init := &restoreProtocolInit{protocol: RestoreProtocolStagedV1}
				if failUnpack {
					init.unpackErr = errors.New("staging verification failed")
				}
				agent := &Agent{cfg: Config{Init: init, Logger: quiet}}
				status := httptest.NewRecorder()
				agent.status(status, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
				var capability StatusResponse
				if err := json.Unmarshal(status.Body.Bytes(), &capability); err != nil {
					t.Fatal(err)
				}
				if capability.RestoreProtocol != RestoreProtocolStagedV1 {
					t.Fatalf("safe init not advertised: %+v", capability)
				}
				req := RestoreRequest{SnapshotID: id, Key: key, Format: format, URLs: []string{objectServer.URL + "/segment"}, IndexURL: objectServer.URL + "/index", PackURLs: map[string]string{"pack": objectServer.URL + "/pack"}}
				body, _ := json.Marshal(req)
				response := httptest.NewRecorder()
				agent.startRestore(response, httptest.NewRequest(http.MethodPost, "/v1/restore", bytes.NewReader(body)))
				if response.Code != http.StatusAccepted {
					t.Fatalf("restore rejected: %s", response.Body.String())
				}
				deadline := time.Now().Add(5 * time.Second)
				for {
					job, _ := agent.jobs.status("restore")
					if job.State != JobRunning {
						if failUnpack {
							if job.State != JobFailed || job.RestoreProtocol != "" {
								t.Fatalf("failed unpack claimed safe completion: %+v", job)
							}
						} else {
							if job.State != JobSucceeded || job.RestoreProtocol != RestoreProtocolStagedV1 {
								t.Fatalf("missing verified completion: %+v", job)
							}
							if !bytes.Equal(contents, init.data) {
								t.Fatal("decrypted restore contents changed")
							}
						}
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("restore did not finish")
					}
					time.Sleep(5 * time.Millisecond)
				}
			})
		}
	}
}

func TestRestoreCrossInstanceSanitization(t *testing.T) {
	for _, format := range []int{snapshot.FormatV1, snapshot.FormatV2} {
		for _, tc := range []struct {
			name            string
			crossInstance   bool
			crossSanitize   bool
			sanitizeErr     error
			wantHTTP        int
			wantState       string
			wantSanitize    int32
			wantSanitizedOk bool
		}{
			{name: "same-instance-legacy-init", crossInstance: false, crossSanitize: false, wantHTTP: http.StatusAccepted, wantState: JobSucceeded, wantSanitize: 0, wantSanitizedOk: false},
			{name: "cross-instance-legacy-init-rejected", crossInstance: true, crossSanitize: false, wantHTTP: http.StatusNotImplemented, wantSanitize: 0},
			{name: "cross-instance-ok", crossInstance: true, crossSanitize: true, wantHTTP: http.StatusAccepted, wantState: JobSucceeded, wantSanitize: 1, wantSanitizedOk: true},
			{name: "cross-instance-fail-closed", crossInstance: true, crossSanitize: true, sanitizeErr: errors.New("sanitize error"), wantHTTP: http.StatusAccepted, wantState: JobFailed, wantSanitize: 1, wantSanitizedOk: false},
		} {
			t.Run("v"+strconv.Itoa(format)+"/"+tc.name, func(t *testing.T) {
				key, err := snapshot.NewKey()
				if err != nil {
					t.Fatal(err)
				}
				id := "snp_cross_" + strconv.Itoa(format) + "_" + tc.name
				contents := []byte("restored-cross-instance")
				objects := map[string][]byte{}
				if format == snapshot.FormatV1 {
					var buf bytes.Buffer
					enc, err := snapshot.NewEncrypter(&buf, key, id)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := enc.Write(contents); err != nil {
						t.Fatal(err)
					}
					if err := enc.Close(); err != nil {
						t.Fatal(err)
					}
					objects["/segment"] = buf.Bytes()
				} else {
					keys, err := snapshot.DeriveKeys(key)
					if err != nil {
						t.Fatal(err)
					}
					result, err := snapshot.Backup(bytes.NewReader(contents), snapshot.BackupOptions{
						Keys:       keys,
						SnapshotID: id,
						Packs:      []string{"pack"},
						PutPack: func(_ int, data []byte) error {
							objects["/pack"] = bytes.Clone(data)
							return nil
						},
					})
					if err != nil {
						t.Fatal(err)
					}
					index, err := keys.SealIndex(result.Index, id)
					if err != nil {
						t.Fatal(err)
					}
					objects["/index"] = index
				}
				objectServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					data, ok := objects[r.URL.Path]
					if !ok {
						http.NotFound(w, r)
						return
					}
					http.ServeContent(w, r, "object", time.Time{}, bytes.NewReader(data))
				}))
				defer objectServer.Close()

				init := &restoreProtocolInit{
					protocol:      RestoreProtocolStagedV1,
					crossSanitize: tc.crossSanitize,
					sanitizeErr:   tc.sanitizeErr,
				}
				agent := &Agent{cfg: Config{Init: init, Logger: quiet}}
				stRec := httptest.NewRecorder()
				agent.status(stRec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
				var stResp StatusResponse
				if err := json.Unmarshal(stRec.Body.Bytes(), &stResp); err != nil {
					t.Fatal(err)
				}
				if stResp.CrossInstanceSanitize != tc.crossSanitize {
					t.Fatalf("status CrossInstanceSanitize=%v want=%v", stResp.CrossInstanceSanitize, tc.crossSanitize)
				}

				req := RestoreRequest{
					SnapshotID:    id,
					Key:           key,
					Format:        format,
					URLs:          []string{objectServer.URL + "/segment"},
					IndexURL:      objectServer.URL + "/index",
					PackURLs:      map[string]string{"pack": objectServer.URL + "/pack"},
					CrossInstance: tc.crossInstance,
				}
				body, _ := json.Marshal(req)
				resp := httptest.NewRecorder()
				agent.startRestore(resp, httptest.NewRequest(http.MethodPost, "/v1/restore", bytes.NewReader(body)))
				if resp.Code != tc.wantHTTP {
					t.Fatalf("restore HTTP=%d want=%d body=%s", resp.Code, tc.wantHTTP, resp.Body.String())
				}
				if tc.wantHTTP != http.StatusAccepted {
					if init.unpackCalls.Load() != 0 || init.sanitizeCalls.Load() != 0 {
						t.Fatal("rejected legacy cross-instance restore must not unpack or sanitize")
					}
					return
				}
				deadline := time.Now().Add(5 * time.Second)
				for {
					job, _ := agent.jobs.status("restore")
					if job.State != JobRunning {
						if job.State != tc.wantState {
							t.Fatalf("got state=%s want=%s job=%+v", job.State, tc.wantState, job)
						}
						if got := init.sanitizeCalls.Load(); got != tc.wantSanitize {
							t.Fatalf("got sanitizeCalls=%d want=%d", got, tc.wantSanitize)
						}
						if job.CrossInstanceSanitized != tc.wantSanitizedOk {
							t.Fatalf("got CrossInstanceSanitized=%v want=%v", job.CrossInstanceSanitized, tc.wantSanitizedOk)
						}
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("restore did not finish")
					}
					time.Sleep(5 * time.Millisecond)
				}
			})
		}
	}
}
