package runtimeagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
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
type drainer struct {
	init        InitClient
	runtimeAddr string
	client      *http.Client
	timeout     time.Duration

	mu    sync.Mutex
	token string
}

// t3DrainStatus 是 T3 排空接口响应中用到的字段。
type t3DrainStatus struct {
	Settled        bool `json:"settled"`
	RunningEffects int  `json:"runningEffects"`
	EffectsDue     bool `json:"effectsDue"`
}

func (d *drainer) drain(ctx context.Context) (DrainResult, error) {
	url := "http://" + d.runtimeAddr + "/api/opengent/drain?timeoutMs=" + strconv.FormatInt(d.timeout.Milliseconds(), 10)
	for attempt := 0; attempt < 2; attempt++ {
		token, err := d.sessionToken(ctx, attempt > 0)
		if err != nil {
			return DrainResult{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
		if err != nil {
			return DrainResult{}, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := d.client.Do(req)
		if err != nil {
			return DrainResult{}, fmt.Errorf("drain runtime: %w", err)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			continue // 会话过期或被吊销（例如成员撤销了全部会话），重新签发一次
		}
		if err != nil || resp.StatusCode != http.StatusOK {
			return DrainResult{}, fmt.Errorf("drain runtime: HTTP %d", resp.StatusCode)
		}
		var st t3DrainStatus
		if err := json.Unmarshal(body, &st); err != nil {
			return DrainResult{}, fmt.Errorf("decode drain status: %w", err)
		}
		return DrainResult{Settled: st.Settled, RuntimeRunning: true, RunningEffects: st.RunningEffects, EffectsDue: st.EffectsDue}, nil
	}
	return DrainResult{}, errors.New("drain runtime: unauthorized")
}

func (d *drainer) undrain(ctx context.Context) error {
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
			return fmt.Errorf("undrain runtime: %w", err)
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			continue
		}
		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
			return fmt.Errorf("undrain runtime: HTTP %d", resp.StatusCode)
		}
		return nil
	}
	return errors.New("undrain runtime: unauthorized")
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
// 控制面在休眠 / 停止前调用，之后才让节点停止容器（SIGTERM）。T3 没有运行时直接返回 settled。
func (a *Agent) drainRuntime(w http.ResponseWriter, r *http.Request) {
	if resp, err := a.cfg.Init.Do(r.Context(), oginit.Request{Op: oginit.OpStatus}); err == nil && resp.Status != nil && !resp.Status.RuntimeRunning {
		writeJSON(w, http.StatusOK, DrainResult{Settled: true})
		return
	}
	res, err := a.drain.drain(r.Context())
	if err != nil {
		a.cfg.Logger.Warn("drain runtime", "error", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "drain failed"})
		return
	}
	a.cfg.Logger.Info("runtime drained", "settled", res.Settled, "running_effects", res.RunningEffects, "effects_due", res.EffectsDue)
	writeJSON(w, http.StatusOK, res)
}

// undrainRuntime 解除 T3 的排空状态，恢复接收新回合（用于自动能力重启条件排空复核不通过时释放门闸，D-126）。
func (a *Agent) undrainRuntime(w http.ResponseWriter, r *http.Request) {
	if resp, err := a.cfg.Init.Do(r.Context(), oginit.Request{Op: oginit.OpStatus}); err == nil && resp != nil && resp.Status != nil && !resp.Status.RuntimeRunning {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := a.drain.undrain(r.Context()); err != nil {
		a.cfg.Logger.Warn("undrain runtime", "error", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "undrain failed"})
		return
	}
	a.cfg.Logger.Info("runtime undrained")
	w.WriteHeader(http.StatusNoContent)
}
