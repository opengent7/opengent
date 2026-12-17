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
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
)

const (
	DrainTimeout = 20 * time.Second
	drainLease   = 15 * time.Minute
)

type DrainResult struct {
	// true 表示已拒新 run 且无在途/到期 outbox 副作用（T3 未运行时也为 true）。
	Settled        bool `json:"settled"`
	RuntimeRunning bool `json:"runtime_running"`
	RunningEffects int  `json:"running_effects"`
	EffectsDue     bool `json:"effects_due"`
}

type DrainIfIdleResult struct {
	Drained         bool     `json:"drained"`
	Settled         bool     `json:"settled"`
	RuntimeRunning  bool     `json:"runtime_running"`
	Busy            bool     `json:"busy"`
	RollbackPending bool     `json:"rollback_pending,omitempty"`
	RunningEffects  int      `json:"running_effects"`
	EffectsDue      bool     `json:"effects_due"`
	Activity        Activity `json:"activity"`
}

type drainer struct {
	init        InitClient
	runtimeAddr string
	client      *http.Client
	timeout     time.Duration

	opOnce    sync.Once
	opSem     chan struct{}
	heldUntil atomic.Int64
	mu        sync.Mutex
	token     string
}

func (d *drainer) setDraining(active bool) {
	if d == nil {
		return
	}
	if active {
		d.heldUntil.Store(time.Now().Add(drainLease).UnixNano())
	} else {
		d.heldUntil.Store(0)
	}
}

func (d *drainer) isDraining() bool {
	return d != nil && d.heldUntil.Load() > time.Now().UnixNano()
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

type t3DrainIfIdleStatus struct {
	Draining       bool              `json:"draining"`
	Drained        bool              `json:"drained"`
	Settled        bool              `json:"settled"`
	Busy           bool              `json:"busy"`
	RunningEffects int               `json:"runningEffects"`
	EffectsDue     bool              `json:"effectsDue"`
	Activity       t3ActivityPayload `json:"activity"`
}

var errDrainIfIdleEndpointUnsupported = errors.New("loopback runtime drain-if-idle endpoint unsupported")

func (d *drainer) drainIfIdle(ctx context.Context, holder, expectedRunOpID string, reader *activityReader, ideConnections func() int) (DrainIfIdleResult, error) {
	unlock, err := d.acquireOp(ctx)
	if err != nil {
		return DrainIfIdleResult{}, err
	}
	defer unlock()
	stateResp, err := d.drainState(ctx, oginit.DrainCommand{
		Action:  oginit.DrainAcquire,
		Holder:  holder,
		RunOpID: expectedRunOpID,
	})
	if err != nil {
		return DrainIfIdleResult{}, err
	}
	if stateResp.Stale {
		return DrainIfIdleResult{}, ErrStaleRunOp
	}
	if !stateResp.Drain.RuntimeRunning {
		return DrainIfIdleResult{Drained: true, Settled: true, Activity: Activity{Known: true}}, nil
	}
	d.setDraining(true)

	rollbackHolder := func(undrainT3 bool) error {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		var (
			stillHeld bool
			rbErr     error
		)
		if holder != "" && !stateResp.Drain.AlreadyHeld {
			rb, rerr := d.drainState(rctx, oginit.DrainCommand{
				Action:  oginit.DrainRollback,
				Holder:  holder,
				RunOpID: expectedRunOpID,
			})
			if rerr == nil && rb != nil && rb.Drain != nil {
				stillHeld = rb.Drain.StillHeld
			} else {
				stillHeld = true
				if rerr != nil {
					rbErr = rerr
				} else {
					rbErr = errors.New("rollback drain holder: empty response")
				}
			}
		} else {
			stillHeld = true
		}
		if !stillHeld {
			d.setDraining(false)
			if undrainT3 {
				if uerr := d.undrainLocked(rctx); uerr != nil {
					return errors.Join(rbErr, uerr)
				}
			}
		}
		return rbErr
	}

	t3Res, t3Err := d.callT3DrainIfIdle(ctx)
	var (
		res       DrainIfIdleResult
		t3Drained bool
	)
	switch {
	case t3Err == nil:
		act := t3Res.Activity.toActivity()
		res = DrainIfIdleResult{
			Drained:        t3Res.Drained,
			Settled:        t3Res.Settled,
			RuntimeRunning: true,
			Busy:           t3Res.Busy,
			RunningEffects: t3Res.RunningEffects,
			EffectsDue:     t3Res.EffectsDue,
			Activity:       act,
		}
		t3Drained = t3Res.Drained
	case errors.Is(t3Err, errDrainIfIdleEndpointUnsupported):
		// 旧版 T3 无 /api/opengent/drain-if-idle：先查活跃度，空闲再排空并复核。
		if reader != nil {
			pre := reader.read(ctx)
			if ideConnections != nil {
				pre.IDEConnections = ideConnections()
			}
			reader.recordLocalWork(&pre)
			if busy, _ := pre.BusyWorkReason(); busy {
				rbErr := rollbackHolder(false)
				return DrainIfIdleResult{
					Drained: false, Settled: false, RuntimeRunning: true, Busy: true,
					RollbackPending: rbErr != nil, Activity: pre,
				}, nil
			}
		}
		st, derr := d.callT3Drain(ctx)
		if derr != nil {
			// T3 可能在超时/断连前已关闸，按需尝试撤回避免门闸泄漏。
			_ = rollbackHolder(true)
			return DrainIfIdleResult{}, derr
		}
		t3Drained = true
		var act Activity
		if reader != nil {
			act = reader.read(ctx)
		}
		busy, _ := act.BusyWorkReason()
		res = DrainIfIdleResult{
			Drained:        st.Settled && !busy,
			Settled:        st.Settled,
			RuntimeRunning: true,
			Busy:           !st.Settled || busy,
			RunningEffects: st.RunningEffects,
			EffectsDue:     st.EffectsDue,
			Activity:       act,
		}
	default:
		// 请求异常时 T3 可能已开启排空门闸，尝试撤回并由控制面继续保留/补偿释放 holder。
		_ = rollbackHolder(true)
		return DrainIfIdleResult{}, t3Err
	}

	if reader != nil && t3Err == nil {
		reader.mergeLocalProcesses(ctx, &res.Activity)
	}
	if ideConnections != nil {
		res.Activity.IDEConnections = ideConnections()
	}
	if reader != nil {
		reader.recordLocalWork(&res.Activity)
	}
	if busy, _ := res.Activity.BusyWorkReason(); busy || !res.Settled || !res.Drained {
		res.Drained = false
		res.Busy = true
		if rbErr := rollbackHolder(t3Drained); rbErr != nil {
			res.RollbackPending = true
		}
		return res, nil
	}
	return res, nil
}

func (d *drainer) callT3Drain(ctx context.Context) (t3DrainStatus, error) {
	url := "http://" + d.runtimeAddr + "/api/opengent/drain?timeoutMs=" + strconv.FormatInt(d.timeout.Milliseconds(), 10)
	for attempt := 0; attempt < 2; attempt++ {
		token, err := d.sessionToken(ctx, attempt > 0)
		if err != nil {
			return t3DrainStatus{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
		if err != nil {
			return t3DrainStatus{}, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := d.client.Do(req)
		if err != nil {
			return t3DrainStatus{}, fmt.Errorf("drain runtime: %w", err)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			continue
		}
		if err != nil || resp.StatusCode != http.StatusOK {
			return t3DrainStatus{}, fmt.Errorf("drain runtime: HTTP %d", resp.StatusCode)
		}
		var st t3DrainStatus
		if err := json.Unmarshal(body, &st); err != nil {
			return t3DrainStatus{}, fmt.Errorf("decode drain status: %w", err)
		}
		return st, nil
	}
	return t3DrainStatus{}, errors.New("drain runtime: unauthorized")
}

func (d *drainer) callT3DrainIfIdle(ctx context.Context) (t3DrainIfIdleStatus, error) {
	url := "http://" + d.runtimeAddr + "/api/opengent/drain-if-idle?timeoutMs=" + strconv.FormatInt(d.timeout.Milliseconds(), 10)
	for attempt := 0; attempt < 2; attempt++ {
		token, err := d.sessionToken(ctx, attempt > 0)
		if err != nil {
			return t3DrainIfIdleStatus{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
		if err != nil {
			return t3DrainIfIdleStatus{}, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := d.client.Do(req)
		if err != nil {
			return t3DrainIfIdleStatus{}, fmt.Errorf("conditional drain runtime: %w", err)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			continue
		}
		ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
		isJSON := strings.HasPrefix(ct, "application/json")
		if resp.StatusCode == http.StatusNotFound ||
			resp.StatusCode == http.StatusMethodNotAllowed ||
			resp.StatusCode == http.StatusNotImplemented ||
			(resp.StatusCode == http.StatusOK && strings.HasPrefix(ct, "text/html")) ||
			(resp.StatusCode == http.StatusServiceUnavailable && !isJSON) {
			return t3DrainIfIdleStatus{}, errDrainIfIdleEndpointUnsupported
		}
		if readErr != nil || resp.StatusCode != http.StatusOK {
			return t3DrainIfIdleStatus{}, fmt.Errorf("conditional drain runtime: HTTP %d", resp.StatusCode)
		}
		var st t3DrainIfIdleStatus
		if err := json.Unmarshal(body, &st); err != nil {
			if !isJSON {
				return t3DrainIfIdleStatus{}, errDrainIfIdleEndpointUnsupported
			}
			return t3DrainIfIdleStatus{}, fmt.Errorf("decode conditional drain status: %w", err)
		}
		if st.Activity.Version < 1 {
			return t3DrainIfIdleStatus{}, errDrainIfIdleEndpointUnsupported
		}
		return st, nil
	}
	return t3DrainIfIdleStatus{}, errors.New("conditional drain runtime: unauthorized")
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
	d.setDraining(true)

	rollbackHolder := func() {
		// AlreadyHeld 时复核失败绝不回滚既有持有权，防其他持有者释放后提前开闸。
		if holder == "" || stateResp.Drain.AlreadyHeld {
			return
		}
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if rb, rerr := d.drainState(rctx, oginit.DrainCommand{
			Action:  oginit.DrainRollback,
			Holder:  holder,
			RunOpID: expectedRunOpID,
		}); rerr == nil && rb != nil && rb.Drain != nil && !rb.Drain.StillHeld {
			d.setDraining(false)
		}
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
		d.setDraining(false)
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
		d.setDraining(false)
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
		d.setDraining(false)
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

func (a *Agent) drainIfIdleRuntime(w http.ResponseWriter, r *http.Request) {
	holder := strings.TrimSpace(r.URL.Query().Get("holder"))
	runOpID := strings.TrimSpace(r.URL.Query().Get("run_op_id"))
	if len(holder) > 128 || len(runOpID) > 128 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid drain parameter"})
		return
	}
	res, err := a.drain.drainIfIdle(r.Context(), holder, runOpID, a.activity, func() int {
		if port := int(a.idePort.Load()); port != 0 {
			return a.previewConnections(port)
		}
		return 0
	})
	if errors.Is(err, ErrStaleRunOp) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "stale runtime run operation"})
		return
	}
	if err != nil {
		a.cfg.Logger.Warn("conditional drain runtime", "error", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "drain failed"})
		return
	}
	a.cfg.Logger.Info("runtime conditional drain evaluated", "drained", res.Drained, "busy", res.Busy, "settled", res.Settled, "scoped", holder != "")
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
