package runtimeagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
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
		client:      &http.Client{Timeout: 10 * time.Second},
	}
}

func (m *accessManager) adminToken(ctx context.Context, renew bool) (string, error) {
	m.tokenMu.Lock()
	defer m.tokenMu.Unlock()
	if m.token != "" && !renew {
		return m.token, nil
	}
	resp, err := m.init.Do(ctx, oginit.Request{Op: oginit.OpIssueAdminSession})
	if err != nil {
		if resp != nil && !resp.OK {
			return "", errLoopbackAccessUnsupported
		}
		return "", err
	}
	if resp == nil || !resp.OK || resp.Token == "" {
		return "", errLoopbackAccessUnsupported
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
			return errLoopbackAccessUnsupported
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		if readErr != nil {
			return readErr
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
	if err == nil && p.Credential != "" {
		return &p, nil
	}
	if err != nil && !errors.Is(err, errLoopbackAccessUnsupported) {
		return nil, err
	}
	resp, err := m.init.Do(ctx, oginit.Request{Op: oginit.OpIssuePairing, Scopes: scopes, Label: label})
	if err != nil {
		return nil, err
	}
	if !resp.OK || resp.Pairing == nil {
		return nil, fmt.Errorf("issue pairing: %s", resp.Error)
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

func (m *accessManager) revokeSessionsOnce(ctx context.Context, label string) (int, error) {
	var res struct {
		Revoked int `json:"revoked"`
	}
	err := m.doLoopbackJSON(ctx, runtimeRevokeSessionsPath, pairingRequest{Label: label}, &res)
	if err == nil {
		return res.Revoked, nil
	}
	if !errors.Is(err, errLoopbackAccessUnsupported) {
		return 0, err
	}
	resp, err := m.init.Do(ctx, oginit.Request{Op: oginit.OpRevokeSessions, Label: label})
	if err != nil {
		return 0, err
	}
	if !resp.OK {
		return 0, fmt.Errorf("revoke sessions: %s", resp.Error)
	}
	return resp.Revoked, nil
}

func (m *accessManager) abortPairing(ctx context.Context, pairingID string) error {
	if pairingID == "" {
		return errors.New("pairing id is required")
	}
	var ack struct {
		Aborted bool `json:"aborted"`
	}
	err := m.doLoopbackJSON(ctx, runtimeAbortPairingPath, map[string]string{"id": pairingID}, &ack)
	if err == nil {
		if !ack.Aborted {
			return errors.New("abort pairing: runtime did not acknowledge aborted=true")
		}
		return nil
	}
	if !errors.Is(err, errLoopbackAccessUnsupported) {
		return err
	}
	resp, err := m.init.Do(ctx, oginit.Request{Op: oginit.OpAbortPairing, AbortPairingID: pairingID})
	if err != nil {
		return err
	}
	if !resp.OK {
		if strings.Contains(resp.Error, oginit.ErrAbortPairingUnsupported.Error()) || strings.Contains(resp.Error, "not supported") {
			return ErrAbortPairingUnsupported
		}
		return fmt.Errorf("abort pairing: %s", resp.Error)
	}
	return nil
}
