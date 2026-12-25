package oginit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const t3MigrationsQuery = "SELECT migration_id, COALESCE(name, '') FROM effect_sql_migrations ORDER BY migration_id;"

type diskUsageOutput struct {
	WorkspaceDiskBytes int64 `json:"workspace_disk_bytes"`
	AgentHomeDiskBytes int64 `json:"agent_home_disk_bytes"`
}

func dirDiskBytes(root string) int64 {
	if root == "" {
		return 0
	}
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // best-effort usage collection
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

func DiskUsageCommand(workspaceDir, homeDir string) error {
	return json.NewEncoder(os.Stdout).Encode(diskUsageOutput{
		WorkspaceDiskBytes: dirDiskBytes(workspaceDir),
		AgentHomeDiskBytes: dirDiskBytes(homeDir),
	})
}

func (a *AgentExec) DiskUsage(ctx context.Context) (workspaceBytes, agentHomeBytes int64, err error) {
	out, err := a.runFor(ctx, 5*time.Second, nil, a.Self, "disk-usage", a.Workspace, a.Home)
	if err != nil {
		return 0, 0, err
	}
	var res diskUsageOutput
	if err := json.Unmarshal(lastJSON(out), &res); err != nil {
		return 0, 0, fmt.Errorf("disk-usage output: %w", err)
	}
	return res.WorkspaceDiskBytes, res.AgentHomeDiskBytes, nil
}

type t3MigrationsOutput struct {
	Migrations []T3MigrationEntry `json:"migrations,omitempty"`
}

func parseT3MigrationsOutput(raw []byte) ([]T3MigrationEntry, error) {
	var out []T3MigrationEntry
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		idStr, name, _ := strings.Cut(line, "\t")
		id, err := strconv.Atoi(strings.TrimSpace(idStr))
		if err != nil {
			return nil, fmt.Errorf("parse migration id %q: %w", idStr, err)
		}
		out = append(out, T3MigrationEntry{ID: id, Name: strings.TrimSpace(name)})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func ReadT3MigrationsFromDB(ctx context.Context, sqliteBin, t3Home string) ([]T3MigrationEntry, error) {
	if sqliteBin == "" {
		sqliteBin = SQLiteBin
	}
	db := filepath.Join(t3Home, "userdata", "statev2.sqlite")
	if _, err := os.Stat(db); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(qctx, sqliteBin, "-readonly", "-noheader", "-separator", "\t", db, t3MigrationsQuery) //nolint:gosec // fixed binary and query
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if strings.Contains(stderr.String(), "no such table: effect_sql_migrations") {
			return nil, nil
		}
		return nil, commandError(sqliteBin, []string{"-readonly"}, err)
	}
	return parseT3MigrationsOutput(stdout.Bytes())
}

func ReadT3MigrationsCommand(ctx context.Context, t3Home string) error {
	entries, err := ReadT3MigrationsFromDB(ctx, SQLiteBin, t3Home)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(t3MigrationsOutput{Migrations: entries})
}

func (a *AgentExec) T3MigrationDBPath() string {
	if a.T3Home == "" {
		return ""
	}
	return filepath.Join(a.T3Home, "userdata", "statev2.sqlite")
}

func (a *AgentExec) T3MigrationDBScope() (string, uint32, uint32) {
	if a.skipCredentials {
		return a.Home, uint32(os.Geteuid()), uint32(os.Getegid()) //nolint:gosec // effective uid/gid are non-negative on Unix
	}
	return a.Home, a.UID, a.GID
}

func (a *AgentExec) ReadT3Migrations(ctx context.Context) ([]T3MigrationEntry, error) {
	out, err := a.runFor(ctx, 10*time.Second, nil, a.Self, "read-t3-migrations", a.T3Home)
	if err != nil {
		return nil, err
	}
	var res t3MigrationsOutput
	if err := json.Unmarshal(lastJSON(out), &res); err != nil {
		return nil, fmt.Errorf("read-t3-migrations output: %w", err)
	}
	return res.Migrations, nil
}

func ProbeT3LoopbackReady(ctx context.Context, port int) bool {
	if port <= 0 {
		port = 3773
	}
	var d net.Dialer
	d.Timeout = time.Second
	c, err := d.DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.WriteString(c, "GET /.well-known/t3/desktop-readiness HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n"); err != nil {
		return false
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return false
	}
	fields := strings.Fields(line)
	if len(fields) < 2 || (fields[0] != "HTTP/1.1" && fields[0] != "HTTP/1.0") || len(fields[1]) != 3 {
		return false
	}
	code, err := strconv.Atoi(fields[1])
	return err == nil && code >= 200 && code < 500
}
