package runtimeagent

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
)

// runVerify proxies declarative verification requests to og-init and returns strictly
// metadata (exit code, counts, duration, recipe digest, local log path) per D-144 R2.
func (a *Agent) runVerify(w http.ResponseWriter, r *http.Request) {
	var req oginit.VerifyRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid verify request"})
		return
	}
	if err := oginit.ValidateVerifyRequest(req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	timeout := time.Duration(req.TimeoutSeconds)*time.Second + 15*time.Second
	if req.TimeoutSeconds <= 0 {
		timeout = 5*time.Minute + 15*time.Second
	}
	var extraEnv map[string]string
	if strings.HasPrefix(req.RecipeID, "gate-b-") || strings.HasPrefix(req.RecipeID, "eval-") {
		extraEnv = map[string]string{}
		if a.cfg.RuntimeAddr != "" {
			extraEnv["OPENGENT_T3_ADDR"] = a.cfg.RuntimeAddr
		}
		if base := a.modelBaseURL(); base != "" {
			if id := a.identity.Load(); id != nil {
				if ph, perr := id.Placeholder(); perr == nil && ph != "" {
					extraEnv["OPENGENT_MODEL_GATEWAY_URL"] = base
					extraEnv["OPENGENT_MODEL_GATEWAY_TOKEN"] = ph
				}
			}
		}
		if strings.HasPrefix(req.RecipeID, "eval-") {
			a.applyMu.Lock()
			runEnv := a.runEnv
			a.applyMu.Unlock()
			for k, v := range runEnv {
				if strings.HasPrefix(k, oginit.AgentHomeEnvPrefix) {
					extraEnv[k] = v
				}
			}
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	resp, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpRunVerify, Verify: &req, Env: extraEnv})
	if err != nil || resp == nil || !resp.OK || resp.Verify == nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "run_verify failed"})
		return
	}
	writeJSON(w, http.StatusOK, resp.Verify)
}

// RunVerify invokes POST /v1/run-verify on the runtime agent and returns metadata only.
func (c *Client) RunVerify(ctx context.Context, req oginit.VerifyRequest) (*oginit.VerifyResult, error) {
	var out oginit.VerifyResult
	if err := c.do(ctx, http.MethodPost, "/v1/run-verify", req, &out, http.StatusOK); err != nil {
		return nil, err
	}
	return &out, nil
}
