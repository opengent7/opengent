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

// DrainTimeout 是 T3 排空的等待上限：超过后 T3 仍保持排空，Runtime Agent 返回 settled=false，平台照常停止。
const DrainTimeout = 20 * time.Second

// DrainResult 是 POST /v1/drain 的响应（M3 R6）。
type DrainResult struct {
	// Settled 表示 T3 已拒绝新的 run，且 outbox 中没有正在执行或已到期的副作用；T3 未运行时也为 true。
	Settled bool `json:"settled"`
	// RuntimeRunning 为 false 表示 T3 没有运行，无需排空。
	RuntimeRunning bool `json:"runtime_running"`
	RunningEffects int  `json:"running_effects"`
	EffectsDue     bool `json:"effects_due"`
}

// drainer 调用 T3 的 /api/opengent/drain。会话由 og-init 以 agent 身份签发（只有 oginit.DrainScopes），失效时重新签发。
// 支持按 holder 追踪条件排空持有者与无条件停止排空，避免并发能力同步任务互相解除仍在等待重启的排空门闸（D-126）。
type drainer struct {
	init        InitClient
	runtimeAddr string
	client      *http.Client
	timeout     time.Duration

	opOnce        sync.Once
	opSem         chan struct{}
	mu            sync.Mutex
	token         string
	runOpID       string
	holders       map[string]struct{}
	unconditional bool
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

func (d *drainer) setRunOpID(runOpID string) {
	d.mu.Lock()
	d.holders = nil
	d.unconditional = false
	d.runOpID = runOpID
	d.mu.Unlock()
}

func (d *drainer) releaseHolder(holder string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if holder == "" {
		d.holders = nil
		d.unconditional = false
		return false
	}
	delete(d.holders, holder)
	return d.unconditional || len(d.holders) > 0
}

// t3DrainStatus 是 T3 排空接口响应中用到的字段。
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
	d.mu.Lock()
	if expectedRunOpID != "" && d.runOpID != expectedRunOpID {
		d.mu.Unlock()
		return DrainResult{}, ErrStaleRunOp
	}
	d.mu.Unlock()
	if d.init != nil {
		if resp, err := d.init.Do(ctx, oginit.Request{Op: oginit.OpStatus}); err == nil && resp != nil && resp.Status != nil && !resp.Status.RuntimeRunning {
			return DrainResult{Settled: true}, nil
		}
	}
	d.mu.Lock()
	if holder == "" {
		d.unconditional = true
	} else {
		if d.holders == nil {
			d.holders = map[string]struct{}{}
		}
		d.holders[holder] = struct{}{}
	}
	d.mu.Unlock()

	rollbackHolder := func() {
		if holder == "" {
			return
		}
		d.mu.Lock()
		delete(d.holders, holder)
		d.mu.Unlock()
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
			continue // 会话过期或被吊销（例如成员撤销了全部会话），重新签发一次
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
	d.mu.Lock()
	if expectedRunOpID != "" && d.runOpID != expectedRunOpID {
		d.mu.Unlock()
		return false, nil
	}
	d.mu.Unlock()
	if d.init != nil {
		if resp, err := d.init.Do(ctx, oginit.Request{Op: oginit.OpStatus}); err == nil && resp != nil && resp.Status != nil && !resp.Status.RuntimeRunning {
			d.releaseHolder(holder)
			return true, nil
		}
	}
	d.mu.Lock()
	stillHeld := false
	if holder != "" {
		otherCount := len(d.holders)
		if _, ok := d.holders[holder]; ok {
			otherCount--
		}
		stillHeld = d.unconditional || otherCount > 0
		if stillHeld {
			delete(d.holders, holder)
		}
	}
	d.mu.Unlock()
	if stillHeld {
		// 仍有其他条件排空持有者或无条件停止排空在途：仅移除本 holder，保持 T3 处于排空门闸状态。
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
		d.releaseHolder(holder)
		return true, nil
	}
	return false, errors.New("undrain runtime: unauthorized")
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

// drainRuntime 让 T3 进入排空（拒绝新的 run），等待在途副作用提交后返回（需求文档 §5.3.2 第 2 步，M3 R6）。
// 控制面在休眠 / 停止前调用（不带 holder 表示无条件排空），能力变更自动重启则携带唯一 holder 与 run_op_id 参数：
// Runtime 在排空互斥锁内原子校验 run_op_id，拒绝旧启动轮次的迟到请求，防止其排空刚重启的新实例（D-126）。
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

// undrainRuntime 解除 T3 的排空状态，恢复接收新回合（用于自动能力重启条件排空复核不通过时释放门闸，D-126）。
// 携带 holder / run_op_id 时仅针对匹配启动轮次的该持有者生效；若启动轮次已变化或仍有其他持有者 / 无条件停止排空，保持 T3 状态并返回 204。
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
