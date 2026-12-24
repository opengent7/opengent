package runtimeagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
)

type revocationInit struct {
	response *oginit.Response
	received *domain.CapabilityRevocation
}

func (f *revocationInit) Do(_ context.Context, req oginit.Request) (*oginit.Response, error) {
	if req.Op != oginit.OpRevokeCapabilities {
		return nil, errors.New("unexpected operation")
	}
	f.received = req.CapabilityRevocation
	return f.response, nil
}

func TestCapabilityRevocationAcknowledgement(t *testing.T) {
	req := domain.CapabilityRevocation{RunOpID: "run-1", BootEpoch: "epoch-1", ConfigSeq: 4, PolicyGeneration: 3}
	other := req
	other.ConfigSeq++
	for _, tc := range []struct {
		name     string
		response *oginit.Response
		status   int
	}{
		{"unavailable", nil, 502},
		{"legacy", &oginit.Response{OK: true}, 502},
		{"stale", &oginit.Response{Stale: true}, 409},
		{"mismatch", &oginit.Response{OK: true, CapabilityRevocation: &other}, 502},
		{"refused", &oginit.Response{CapabilityRevocation: &req}, 502},
		{"exact", &oginit.Response{OK: true, CapabilityRevocation: &req}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			init := &revocationInit{response: tc.response}
			a := &Agent{cfg: Config{Init: init}}
			rec := callJSON(t, a.revokeCapabilities, req)
			if rec.Code != tc.status || init.received == nil || *init.received != req {
				t.Fatalf("response %d", rec.Code)
			}
			if tc.status == 200 {
				want, _ := json.Marshal(req)
				if !bytes.Equal(bytes.TrimSpace(rec.Body.Bytes()), want) {
					t.Fatal("acknowledgement must only echo the request")
				}
			}
		})
	}
}

func TestCapabilityRevocationClient(t *testing.T) {
	req := domain.CapabilityRevocation{RunOpID: "run-1", BootEpoch: "epoch-1", ConfigSeq: 4, PolicyGeneration: 3}
	good, _ := json.Marshal(req)
	for _, tc := range []struct {
		raw          []byte
		validRequest bool
		exact        bool
	}{
		{good, true, true},
		{[]byte("{}"), false, false},
		{bytes.ReplaceAll(good, []byte("epoch-1"), []byte("epoch-2")), true, false},
		{bytes.ReplaceAll(good, []byte(`,"capability_revision":0`), nil), false, false},
		{append(bytes.Clone(good), []byte(" {}")...), false, false},
		{bytes.ReplaceAll(good, []byte("}"), []byte(`,"loaded":true}`)), false, false},
	} {
		init := &revocationInit{}
		a := &Agent{cfg: Config{Init: init}}
		rec := httptest.NewRecorder()
		a.revokeCapabilities(rec, httptest.NewRequest(http.MethodPost, capabilityRevocationPath, bytes.NewReader(tc.raw)))
		if !tc.validRequest && (rec.Code != 400 || init.received != nil) {
			t.Fatal("malformed request reached supervisor")
		}
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var got domain.CapabilityRevocation
			if r.Method != http.MethodPost || r.URL.Path != "/v1/capabilities/revoke" || json.NewDecoder(r.Body).Decode(&got) != nil || got != req {
				t.Error("invalid request")
			}
			_, _ = w.Write(tc.raw)
		}))
		client := &Client{Dial: func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", srv.Listener.Addr().String())
		}}
		err := client.RevokeCapabilities(t.Context(), req)
		srv.Close()
		if (err == nil) != tc.exact {
			t.Fatalf("unexpected acknowledgement result %v", err)
		}
	}
}

func TestCapabilityRevocationPlatformOnly(t *testing.T) {
	h := start(t)
	req := domain.CapabilityRevocation{RunOpID: "run-1", BootEpoch: "epoch-1", ConfigSeq: 4, PolicyGeneration: 3}
	c := &Client{Cert: h.nodeCert(t), Dial: func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", h.ctl)
	}}
	var status *StatusError
	if err := c.RevokeCapabilities(t.Context(), req); !errors.As(err, &status) || status.Code != 403 {
		t.Fatalf("node certificate not rejected: %v", err)
	}
	c.Cert = h.platformCert(t)
	if err := c.RevokeCapabilities(t.Context(), req); !errors.As(err, &status) || status.Code != 502 {
		t.Fatalf("expected unconfirmed response from legacy init: %v", err)
	}
	if got := h.init.last(); got.Op != oginit.OpRevokeCapabilities || got.CapabilityRevocation == nil || *got.CapabilityRevocation != req {
		t.Fatal("platform request not forwarded")
	}
}
