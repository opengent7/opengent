package oginit

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"sync"
)

// BootRunPrefix 标识由 og-init 为旧控制面（未下发 run_op_id）生成的单次 T3 启动轮次 ID（D-126）。
const BootRunPrefix = "boot:"

// bootRandReader 是生成 boot:* 围栏 ID 使用的随机源（测试可替换以验证熵源故障时 fail closed）。
var bootRandReader = rand.Reader

// ResolveRunOpID 解析本次启动应绑定的排空轮次 ID：控制面提供时直接使用，
// 旧版控制面省略时从加密随机源生成唯一的 boot:<32-hex>；熵源失败时返回错误而非生成全零 ID（D-126）。
func ResolveRunOpID(runOpID string) (string, error) {
	if runOpID != "" {
		return runOpID, nil
	}
	var b [16]byte
	if _, err := io.ReadFull(bootRandReader, b[:]); err != nil {
		return "", fmt.Errorf("generate boot run_op_id: %w", err)
	}
	return BootRunPrefix + hex.EncodeToString(b[:]), nil
}

// DrainTracker 在 og-init 进程生命周期内保存当前 T3 启动轮次（run_op_id）与条件排空持有者集合（D-126）。
// 因为 og-init 独立监管 runtime-agent 与 T3，把排空状态保存在 og-init 中可确保 runtime-agent 单独重启时
// 不会丢失存活 T3 的 run_op_id 或已登记的排空持有者，避免错误地以 204 确认未释放的门闸。
type DrainTracker struct {
	mu            sync.Mutex
	runOpID       string
	holders       map[string]struct{}
	unconditional bool
}

// ResetForRun 原子切换当前 T3 启动轮次并清空旧轮次的排空持有者。
func (t *DrainTracker) ResetForRun(runOpID string) {
	t.mu.Lock()
	t.runOpID = runOpID
	t.holders = nil
	t.unconditional = false
	t.mu.Unlock()
}

// StartRun 为本次 T3 启动绑定可核验的轮次 ID：控制面提供 run_op_id（op_*）时直接使用，
// 旧版控制面省略 run_op_id 时由 og-init 生成唯一的 boot:<hex> 标识；熵源失败时返回错误且不破坏既有状态（D-126）。
func (t *DrainTracker) StartRun(runOpID string) (string, error) {
	resolved, err := ResolveRunOpID(runOpID)
	if err != nil {
		return "", err
	}
	t.ResetForRun(resolved)
	return resolved, nil
}

// RunOpID 返回最近一次由 start_runtime 绑定的启动操作 ID。
func (t *DrainTracker) RunOpID() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.runOpID
}

// Handle 执行一次 drain_state 操作。
func (t *DrainTracker) Handle(cmd DrainCommand, runtimeRunning bool) Response {
	if len(cmd.Holder) > 128 || len(cmd.RunOpID) > 128 {
		return Response{Error: "invalid drain parameter"}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch cmd.Action {
	case DrainAcquire:
		if cmd.RunOpID != "" && t.runOpID != cmd.RunOpID {
			return Response{OK: true, Stale: true, Drain: &DrainState{RuntimeRunning: runtimeRunning, RunOpID: t.runOpID}}
		}
		if !runtimeRunning {
			return Response{OK: true, Drain: &DrainState{RuntimeRunning: false, RunOpID: t.runOpID}}
		}
		alreadyHeld := false
		if cmd.Holder == "" {
			alreadyHeld = t.unconditional
			t.unconditional = true
		} else {
			if t.holders == nil {
				t.holders = map[string]struct{}{}
			}
			_, alreadyHeld = t.holders[cmd.Holder]
			t.holders[cmd.Holder] = struct{}{}
		}
		return Response{OK: true, Drain: &DrainState{RuntimeRunning: true, RunOpID: t.runOpID, AlreadyHeld: alreadyHeld}}
	case DrainRollback:
		if cmd.Holder != "" && (cmd.RunOpID == "" || t.runOpID == cmd.RunOpID) {
			delete(t.holders, cmd.Holder)
		}
		stillHeld := t.unconditional || len(t.holders) > 0
		return Response{OK: true, Drain: &DrainState{RuntimeRunning: runtimeRunning, StillHeld: stillHeld, RunOpID: t.runOpID}}
	case DrainPrepareRelease:
		if !runtimeRunning {
			t.releaseLocked(cmd.Holder)
			return Response{OK: true, Drain: &DrainState{RuntimeRunning: false, RunOpID: t.runOpID}}
		}
		if cmd.RunOpID != "" {
			if t.runOpID == "" {
				// T3 仍在运行但当前启动轮次未知：绝不伪造 204 确认释放，返回可重试错误等待轮次明确。
				return Response{Error: "runtime drain run_op_id is unknown while runtime is running"}
			}
			if t.runOpID != cmd.RunOpID {
				return Response{OK: true, Stale: true, Drain: &DrainState{RuntimeRunning: true, RunOpID: t.runOpID}}
			}
		}
		stillHeld := false
		if cmd.Holder != "" {
			otherCount := len(t.holders)
			if _, ok := t.holders[cmd.Holder]; ok {
				otherCount--
			}
			stillHeld = t.unconditional || otherCount > 0
			if stillHeld {
				delete(t.holders, cmd.Holder)
			}
		}
		return Response{OK: true, Drain: &DrainState{RuntimeRunning: true, StillHeld: stillHeld, RunOpID: t.runOpID}}
	case DrainCommitRelease:
		if cmd.RunOpID == "" || t.runOpID == cmd.RunOpID {
			t.releaseLocked(cmd.Holder)
		}
		stillHeld := t.unconditional || len(t.holders) > 0
		return Response{OK: true, Drain: &DrainState{RuntimeRunning: runtimeRunning, StillHeld: stillHeld, RunOpID: t.runOpID}}
	default:
		return Response{Error: "unknown drain action"}
	}
}

func (t *DrainTracker) releaseLocked(holder string) {
	if holder == "" {
		t.holders = nil
		t.unconditional = false
		return
	}
	delete(t.holders, holder)
}
