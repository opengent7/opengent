package oginit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SQLiteBin 是读取 T3 状态库的命令行工具（Runtime 镜像自带 sqlite3）。
const SQLiteBin = "/usr/bin/sqlite3"

// nextScheduledRunQuery 读取最早一个启用中的 T3 定时任务的下次运行时间（T3 的 scheduled_tasks 表，只读）。
const nextScheduledRunQuery = "SELECT next_run_at FROM scheduled_tasks WHERE enabled = 1 AND next_run_at IS NOT NULL ORDER BY next_run_at LIMIT 1;"

var errScheduledTasksMissing = errors.New("scheduled tasks table does not exist")

// NextScheduledRun 以 agent 身份只读查询 T3 定时任务的最早下次运行时间（M6 J）。没有状态库、没有表或没有任务时
// 返回 nil：定时任务由 T3 自己执行，平台只负责在它到期前唤醒休眠的实例。
func (a *AgentExec) NextScheduledRun(ctx context.Context) (*time.Time, error) {
	db := filepath.Join(a.T3Home, "userdata", "statev2.sqlite")
	if _, err := os.Stat(db); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	out, err := a.runFor(ctx, 10*time.Second, nil, SQLiteBin, "-readonly", "-noheader", db, nextScheduledRunQuery)
	if err != nil {
		if errors.Is(err, errScheduledTasksMissing) {
			return nil, nil
		}
		return nil, err
	}
	return parseNextRun(string(out))
}

func parseNextRun(out string) (*time.Time, error) {
	s := strings.TrimSpace(out)
	if s == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return nil, fmt.Errorf("parse next_run_at %q: %w", s, err)
	}
	t = t.UTC()
	return &t, nil
}
