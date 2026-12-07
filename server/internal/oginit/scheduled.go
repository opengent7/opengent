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

const SQLiteBin = "/usr/bin/sqlite3"

const nextScheduledRunQuery = "SELECT next_run_at FROM scheduled_tasks WHERE enabled = 1 AND next_run_at IS NOT NULL ORDER BY next_run_at LIMIT 1;"

var errScheduledTasksMissing = errors.New("scheduled tasks table does not exist")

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
