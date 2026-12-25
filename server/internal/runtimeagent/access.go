package runtimeagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
)

const (
	runtimePairingPath        = "/api/opengent/pairing"
	runtimeAbortPairingPath   = "/api/opengent/pairing/abort"
	runtimeRevokeSessionsPath = "/api/opengent/sessions/revoke"
	revokeOverallTimeout      = 45 * time.Second
)

var (
	errLoopbackAccessUnsupported = errors.New("loopback runtime access endpoint unsupported")
	ErrAbortPairingUnsupported   = errors.New("abort pairing is not supported by this runtime")
)

type revokeCall struct {
	done    chan struct{}
	revoked int
	err     error
}

type accessManager struct {
	init        InitClient
	runtimeAddr string
	client      *http.Client

	tokenMu sync.Mutex
	token   string

	revokeMu     sync.Mutex
	revokeActive bool
	nextRevoke   *revokeCall
}

func newAccessManager(init InitClient, runtimeAddr string) *accessManager {
	return &accessManager{
		init:        init,
		runtimeAddr: runtimeAddr,
		client:      oginit.NewT3LoopbackClient(10 * time.Second),
	}
}

func (m *accessManager) adminToken(ctx context.Context, renew bool) (string, error) {
	m.tokenMu.Lock()
	defer m.tokenMu.Unlock()
	if m.token != "" && !renew {
		return m.token, nil
	}
	resp, err := m.init.Do(ctx, oginit.Request{Op: oginit.OpIssueAdminSession})
	if resp != nil && !resp.OK {
		switch resp.Error {
		case "unknown operation", "t3 auth: exit status 2":
			return "", errLoopbackAccessUnsupported
		}
	}
	if err != nil {
		return "", err
	}
	if resp == nil || !resp.OK || resp.Token == "" {
		return "", errors.New("missing T3 admin session")
	}
	m.token = resp.Token
	return m.token, nil
}

func (m *accessManager) doLoopbackJSON(ctx context.Context, path string, reqBody any, out any) error {
	if m == nil || m.runtimeAddr == "" {
		return errLoopbackAccessUnsupported
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return err
	}
	url := "http://" + m.runtimeAddr + path
	for attempt := 0; attempt < 2; attempt++ {
		token, err := m.adminToken(ctx, attempt > 0)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := m.client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("T3 control request failed")
		}
		const maxReply = 64 << 10
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
		_ = resp.Body.Close()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if readErr != nil || len(body) > maxReply {
			return errors.New("invalid T3 control response")
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			continue
		}
		if resp.StatusCode == http.StatusNotFound ||
			resp.StatusCode == http.StatusMethodNotAllowed ||
			resp.StatusCode == http.StatusNotImplemented {
			return errLoopbackAccessUnsupported
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("loopback %s: HTTP %d", path, resp.StatusCode)
		}
		if out != nil {
			if err := json.Unmarshal(body, out); err != nil {
				return fmt.Errorf("decode loopback %s: %w", path, err)
			}
		}
		return nil
	}
	return errors.New("loopback runtime access unauthorized")
}

func (m *accessManager) issuePairing(ctx context.Context, scopes []string, label string) (*oginit.Pairing, error) {
	if len(scopes) > 0 || label != "" {
		if err := oginit.ValidBreakGlassPairing(scopes, label); err != nil {
			return nil, err
		}
	}
	var p oginit.Pairing
	err := m.doLoopbackJSON(ctx, runtimePairingPath, pairingRequest{Scopes: scopes, Label: label}, &p)
	if err == nil {
		if !p.Valid() {
			return nil, errors.New("incomplete T3 pairing receipt")
		}
		return &p, nil
	}
	if !errors.Is(err, errLoopbackAccessUnsupported) {
		return nil, err
	}
	resp, err := m.init.Do(ctx, oginit.Request{Op: oginit.OpIssuePairing, Scopes: scopes, Label: label})
	if err != nil {
		return nil, err
	}
	if resp == nil || !resp.OK || !resp.Pairing.Valid() {
		return nil, errors.New("incomplete og-init pairing receipt")
	}
	return resp.Pairing, nil
}

func (m *accessManager) revokeSessions(ctx context.Context, label string) (int, error) {
	if label == "" {
		m.revokeMu.Lock()
		if m.revokeActive {
			call := m.nextRevoke
			if call == nil {
				call = &revokeCall{done: make(chan struct{})}
				m.nextRevoke = call
			}
			m.revokeMu.Unlock()
			select {
			case <-call.done:
				return call.revoked, call.err
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}
		m.revokeActive = true
		m.revokeMu.Unlock()

		runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeOverallTimeout)
		revoked, err := m.revokeSessionsOnce(runCtx, "")
		cancel()

		m.finishOrScheduleNextRevoke(ctx)
		return revoked, err
	}
	return m.revokeSessionsOnce(ctx, label)
}

func (m *accessManager) finishOrScheduleNextRevoke(baseCtx context.Context) {
	m.revokeMu.Lock()
	next := m.nextRevoke
	if next == nil {
		m.revokeActive = false
		m.revokeMu.Unlock()
		return
	}
	m.nextRevoke = nil
	m.revokeMu.Unlock()

	go func(call *revokeCall) {
		for {
			runCtx, cancel := context.WithTimeout(context.WithoutCancel(baseCtx), revokeOverallTimeout)
			call.revoked, call.err = m.revokeSessionsOnce(runCtx, "")
			cancel()
			close(call.done)

			m.revokeMu.Lock()
			queued := m.nextRevoke
			if queued == nil {
				m.revokeActive = false
				m.revokeMu.Unlock()
				return
			}
			m.nextRevoke = nil
			call = queued
			m.revokeMu.Unlock()
		}
	}(next)
}

type revocationReceipt struct {
	count int
}

func (r *revocationReceipt) UnmarshalJSON(data []byte) error {
	fields, err := oginit.AccessFields(data)
	if err != nil {
		return err
	}
	var count *int
	if json.Unmarshal(fields["revoked"], &count) != nil || count == nil || *count < 0 {
		return errors.New("missing or invalid revocation count")
	}
	r.count = *count
	return nil
}

func (m *accessManager) revokeSessionsOnce(ctx context.Context, label string) (int, error) {
	var res revocationReceipt
	err := m.doLoopbackJSON(ctx, runtimeRevokeSessionsPath, pairingRequest{Label: label}, &res)
	if err == nil {
		return res.count, nil
	}
	if !errors.Is(err, errLoopbackAccessUnsupported) {
		return 0, err
	}
	resp, err := m.init.Do(ctx, oginit.Request{Op: oginit.OpRevokeSessions, Label: label})
	if err != nil {
		return 0, err
	}
	if resp == nil || !resp.OK || resp.Revoked < 0 {
		return 0, errors.New("invalid og-init revocation receipt")
	}
	return resp.Revoked, nil
}

func (m *accessManager) abortPairing(ctx context.Context, pairingID string) error {
	if pairingID == "" {
		return errors.New("pairing id is required")
	}
	var ack json.RawMessage
	err := m.doLoopbackJSON(ctx, runtimeAbortPairingPath, map[string]string{"id": pairingID}, &ack)
	if err == nil {
		if !oginit.ValidAbortReceipt(ack) {
			return errors.New("abort pairing: runtime did not acknowledge aborted=true")
		}
		return nil
	}
	if !errors.Is(err, errLoopbackAccessUnsupported) {
		return err
	}
	resp, err := m.init.Do(ctx, oginit.Request{Op: oginit.OpAbortPairing, AbortPairingID: pairingID})
	if resp != nil && !resp.OK {
		switch resp.Error {
		case "unknown operation", "abort_pairing is not supported by this runtime", oginit.ErrAbortPairingUnsupported.Error():
			return ErrAbortPairingUnsupported
		}
	}
	if err != nil {
		return err
	}
	if resp == nil || !resp.OK {
		return errors.New("missing og-init abort acknowledgement")
	}
	return nil
}
