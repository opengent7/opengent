package runtimeagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
)

const capabilityRevocationPath = "/v1/capabilities/revoke"

func decodeCapabilityRevocation(r io.Reader) (domain.CapabilityRevocation, error) {
	req := domain.CapabilityRevocation{CapabilityRevision: -1}
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || !req.Valid() {
		return domain.CapabilityRevocation{}, errors.New("invalid capability revocation")
	}
	return req, nil
}

func (c *Client) RevokeCapabilities(ctx context.Context, req domain.CapabilityRevocation) error {
	if !req.Valid() {
		return errors.New("invalid capability revocation")
	}
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodPost, capabilityRevocationPath, req, &raw, http.StatusOK); err != nil {
		return err
	}
	ack, err := decodeCapabilityRevocation(bytes.NewReader(raw))
	if err != nil || ack != req {
		return errors.New("capability revocation not confirmed")
	}
	return nil
}

func (a *Agent) revokeCapabilities(w http.ResponseWriter, r *http.Request) {
	req, err := decodeCapabilityRevocation(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	a.applyMu.Lock()
	defer a.applyMu.Unlock()
	res, err := a.cfg.Init.Do(r.Context(), oginit.Request{Op: oginit.OpRevokeCapabilities, CapabilityRevocation: &req})
	if res != nil && res.Stale {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "stale capability revocation"})
		return
	}
	if err != nil || res == nil || !res.OK || res.CapabilityRevocation == nil || *res.CapabilityRevocation != req {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "capability revocation not confirmed"})
		return
	}
	writeJSON(w, http.StatusOK, req)
}
