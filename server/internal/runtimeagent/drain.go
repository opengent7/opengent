package runtimeagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
)

const DrainTimeout = 20 * time.Second

type DrainResult struct {
	// true 表示已拒新 run 且无在途/到期 outbox 副作用（T3 未运行时也为 true）。
	Settled        bool `json:"settled"`
	RuntimeRunning bool `json:"runtime_running"`
	RunningEffects int  `json:"running_effects"`
	EffectsDue     bool `json:"effects_due"`
}

type drainer struct {
	init        InitClient
	runtimeAddr string
	client      *http.Client
	timeout     time.Duration

	opOnce sync.Once
	opSem  chan struct{}
	mu     sync.Mutex
	token  string
}

func (d *drainer) acquireOp(ctx context.Context) (func(), error) {
	d.opOnce.Do(func() { d.opSem = make(chan struct{}, 1) })
	select {
	case d.opSem <- struct{}{}:
		return func() { <-d.opSem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (d *drainer) drainState(ctx context.Context, cmd oginit.DrainCommand) (*oginit.Response, error) {
	if d.init == nil {
		return nil, errors.New("init client unavailable")
	}
	resp, err := d.init.Do(ctx, oginit.Request{Op: oginit.OpDrainState, Drain: &cmd})
	if err != nil {
		return nil, fmt.Errorf("drain state %s: %w", cmd.Action, err)
	}
	if resp == nil || !resp.OK || resp.Drain == nil {
		msg := "empty response"
		if resp != nil && resp.Error != "" {
			msg = resp.Error
		}
		return nil, fmt.Errorf("drain state %s: %s", cmd.Action, msg)
	}
	return resp, nil
}

type t3DrainStatus struct {
	Settled        bool `json:"settled"`
	RunningEffects int  `json:"runningEffects"`
	EffectsDue     bool `json:"effectsDue"`
}

func (d *drainer) drain(ctx context.Context, holder, expectedRunOpID string) (DrainResult, error) {
	unlock, err := d.acquireOp(ctx)
	if err != nil {
		return DrainResult{}, err
	}
	defer unlock()
	stateResp, err := d.drainState(ctx, oginit.DrainCommand{
		Action:  oginit.DrainAcquire,
		Holder:  holder,
		RunOpID: expectedRunOpID,
	})
	if err != nil {
		return DrainResult{}, err
	}
	if stateResp.Stale {
		return DrainResult{}, ErrStaleRunOp
	}
	if !stateResp.Drain.RuntimeRunning {
		return DrainResult{Settled: true}, nil
	}

	rollbackHolder := func() {
		// AlreadyHeld 时复核失败绝不回滚既有持有权，防其他持有者释放后提前开闸。
		if holder == "" || stateResp.Drain.AlreadyHeld {
			return
		}
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = d.drainState(rctx, oginit.DrainCommand{
			Action:  oginit.DrainRollback,
			Holder:  holder,
			RunOpID: expectedRunOpID,
		})
	}

	url := "http://" + d.runtimeAddr + "/api/opengent/drain?timeoutMs=" + strconv.FormatInt(d.timeout.Milliseconds(), 10)
	for attempt := 0; attempt < 2; attempt++ {
		token, err := d.sessionToken(ctx, attempt > 0)
		if err != nil {
			rollbackHolder()
			return DrainResult{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
		if err != nil {
			rollbackHolder()
			return DrainResult{}, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := d.client.Do(req)
		if err != nil {
			rollbackHolder()
			return DrainResult{}, fmt.Errorf("drain runtime: %w", err)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			continue // 会话过期或被吊销，重新签发一次
		}
		if err != nil || resp.StatusCode != http.StatusOK {
			rollbackHolder()
			return DrainResult{}, fmt.Errorf("drain runtime: HTTP %d", resp.StatusCode)
		}
		var st t3DrainStatus
		if err := json.Unmarshal(body, &st); err != nil {
			rollbackHolder()
			return DrainResult{}, fmt.Errorf("decode drain status: %w", err)
		}
		return DrainResult{Settled: st.Settled, RuntimeRunning: true, RunningEffects: st.RunningEffects, EffectsDue: st.EffectsDue}, nil
	}
	rollbackHolder()
	return DrainResult{}, errors.New("drain runtime: unauthorized")
}

func (d *drainer) undrain(ctx context.Context, holder, expectedRunOpID string) (released bool, err error) {
	unlock, err := d.acquireOp(ctx)
	if err != nil {
		return false, err
	}
	defer unlock()
	stateResp, err := d.drainState(ctx, oginit.DrainCommand{
		Action:  oginit.DrainPrepareRelease,
		Holder:  holder,
		RunOpID: expectedRunOpID,
	})
	if err != nil {
		return false, err
	}
	if stateResp.Stale {
		return false, nil
	}
	if !stateResp.Drain.RuntimeRunning {
		return true, nil
	}
	if stateResp.Drain.StillHeld {
		return false, nil
	}
	url := "http://" + d.runtimeAddr + "/api/opengent/drain"
	for attempt := 0; attempt < 2; attempt++ {
		token, err := d.sessionToken(ctx, attempt > 0)
		if err != nil {
			return false, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, nil)
		if err != nil {
			return false, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := d.client.Do(req)
		if err != nil {
			return false, fmt.Errorf("undrain runtime: %w", err)
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			continue
		}
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
			return false, fmt.Errorf("undrain runtime: HTTP %d", resp.StatusCode)
		}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		_, cerr := d.drainState(cctx, oginit.DrainCommand{
			Action:  oginit.DrainCommitRelease,
			Holder:  holder,
			RunOpID: expectedRunOpID,
		})
		cancel()
		if cerr != nil {
			return false, cerr
		}
		return true, nil
	}
	return false, errors.New("undrain runtime: unauthorized")
}

// undrainLocked 在调用方已持有 opSem 且 og-init DrainTracker 已为新轮次重置时直接解除存活 T3 的排空态。
func (d *drainer) undrainLocked(ctx context.Context) error {
	url := "http://" + d.runtimeAddr + "/api/opengent/drain"
	for attempt := 0; attempt < 2; attempt++ {
		token, err := d.sessionToken(ctx, attempt > 0)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := d.client.Do(req)
		if err != nil {
			return fmt.Errorf("undrain warm runtime: %w", err)
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			continue
		}
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
			return fmt.Errorf("undrain warm runtime: HTTP %d", resp.StatusCode)
		}
		return nil
	}
	return errors.New("undrain warm runtime: unauthorized")
}

func (d *drainer) sessionToken(ctx context.Context, renew bool) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.token != "" && !renew {
		return d.token, nil
	}
	resp, err := d.init.Do(ctx, oginit.Request{Op: oginit.OpIssueDrainSession})
	if err != nil {
		return "", fmt.Errorf("issue drain session: %w", err)
	}
	if !resp.OK || resp.Token == "" {
		return "", fmt.Errorf("issue drain session: %s", resp.Error)
	}
	d.token = resp.Token
	return d.token, nil
}

func (a *Agent) drainRuntime(w http.ResponseWriter, r *http.Request) {
	holder := strings.TrimSpace(r.URL.Query().Get("holder"))
	runOpID := strings.TrimSpace(r.URL.Query().Get("run_op_id"))
	if len(holder) > 128 || len(runOpID) > 128 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid drain parameter"})
		return
	}
	res, err := a.drain.drain(r.Context(), holder, runOpID)
	if errors.Is(err, ErrStaleRunOp) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "stale runtime run operation"})
		return
	}
	if err != nil {
		a.cfg.Logger.Warn("drain runtime", "error", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "drain failed"})
		return
	}
	a.cfg.Logger.Info("runtime drained", "settled", res.Settled, "running_effects", res.RunningEffects, "effects_due", res.EffectsDue, "scoped", holder != "")
	writeJSON(w, http.StatusOK, res)
}

func (a *Agent) undrainRuntime(w http.ResponseWriter, r *http.Request) {
	holder := strings.TrimSpace(r.URL.Query().Get("holder"))
	runOpID := strings.TrimSpace(r.URL.Query().Get("run_op_id"))
	if len(holder) > 128 || len(runOpID) > 128 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid drain parameter"})
		return
	}
	released, err := a.drain.undrain(r.Context(), holder, runOpID)
	if err != nil {
		a.cfg.Logger.Warn("undrain runtime", "error", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "undrain failed"})
		return
	}
	a.cfg.Logger.Info("runtime undrained", "released", released, "scoped", holder != "")
	w.WriteHeader(http.StatusNoContent)
}
