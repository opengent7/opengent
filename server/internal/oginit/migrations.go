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
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

const t3MigrationsQuery = "SELECT migration_id, COALESCE(name, '') FROM effect_sql_migrations ORDER BY migration_id;"

var errT3MigrationsMissing = errors.New("t3 migrations table does not exist")

type diskUsageOutput struct {
	WorkspaceDiskBytes int64 `json:"workspace_disk_bytes"`
	AgentHomeDiskBytes int64 `json:"agent_home_disk_bytes"`
}

func joinDirChild(dir, name string) string {
	if dir == "/" {
		return "/" + name
	}
	return dir + "/" + name
}

func scanDirDiskBytes(dir string, subdirs []string) (int64, []string) {
	subdirs = subdirs[:0]
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil || fd < 0 {
		return 0, subdirs
	}
	f := os.NewFile(uintptr(fd), dir)
	var localTotal int64
	var st unix.Stat_t
	for {
		entries, rerr := f.ReadDir(256)
		for _, d := range entries {
			typ := d.Type()
			if typ&fs.ModeSymlink != 0 {
				continue
			}
			if typ.IsDir() {
				subdirs = append(subdirs, joinDirChild(dir, d.Name()))
				continue
			}
			if typ == 0 {
				if unix.Fstatat(fd, d.Name(), &st, unix.AT_SYMLINK_NOFOLLOW) == nil {
					switch uint32(st.Mode) & unix.S_IFMT {
					case unix.S_IFREG:
						localTotal += st.Size
					case unix.S_IFDIR:
						subdirs = append(subdirs, joinDirChild(dir, d.Name()))
					}
				}
			}
		}
		if rerr != nil {
			break
		}
	}
	_ = f.Close()
	return localTotal, subdirs
}

func dirDiskBytes(root string) int64 {
	if root == "" {
		return 0
	}
	info, err := os.Lstat(root)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		return 0
	}
	if info.Mode().IsRegular() {
		return info.Size()
	}
	if !info.IsDir() {
		return 0
	}
	cleanRoot := filepath.Clean(root)
	firstBytes, subdirs := scanDirDiskBytes(cleanRoot, nil)
	if len(subdirs) == 0 {
		return firstBytes
	}

	workers := min(max(runtime.GOMAXPROCS(0)*2, 2), 8)
	var total atomic.Int64
	total.Store(firstBytes)

	var mu sync.Mutex
	cond := sync.NewCond(&mu)
	queue := subdirs
	pending := len(queue)

	runWorker := func() {
		var localTotal int64
		var localSubs []string
		for {
			mu.Lock()
			for len(queue) == 0 && pending > 0 {
				cond.Wait()
			}
			if len(queue) == 0 {
				mu.Unlock()
				if localTotal != 0 {
					total.Add(localTotal)
				}
				return
			}
			dir := queue[len(queue)-1]
			queue = queue[:len(queue)-1]
			mu.Unlock()

			for {
				n, subs := scanDirDiskBytes(dir, localSubs)
				localTotal += n
				localSubs = subs
				if len(subs) == 0 {
					mu.Lock()
					pending--
					if pending == 0 {
						cond.Broadcast()
					}
					mu.Unlock()
					break
				}
				if len(subs) == 1 {
					dir = subs[0]
					continue
				}
				dir = subs[0]
				mu.Lock()
				queue = append(queue, subs[1:]...)
				pending += len(subs) - 1
				cond.Broadcast()
				mu.Unlock()
			}
		}
	}

	var wg sync.WaitGroup
	wg.Add(workers - 1)
	for range workers - 1 {
		go func() {
			defer wg.Done()
			runWorker()
		}()
	}
	runWorker()
	wg.Wait()
	return total.Load()
}

func DiskUsageCommand(workspaceDir, homeDir string) error {
	var wsBytes, homeBytes int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		homeBytes = dirDiskBytes(homeDir)
	}()
	wsBytes = dirDiskBytes(workspaceDir)
	wg.Wait()
	return json.NewEncoder(os.Stdout).Encode(diskUsageOutput{
		WorkspaceDiskBytes: wsBytes,
		AgentHomeDiskBytes: homeBytes,
	})
}

func (a *AgentExec) DiskUsage(ctx context.Context) (workspaceBytes, agentHomeBytes int64, err error) {
	out, err := a.runFor(ctx, diskUsageRefreshTimeout, nil, a.Self, "disk-usage", a.Workspace, a.Home)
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

func (a *AgentExec) T3MigrationCredentials() (uint32, uint32) {
	if a.skipCredentials {
		return uint32(os.Geteuid()), uint32(os.Getegid()) //nolint:gosec // effective uid/gid are non-negative on Unix
	}
	return a.UID, a.GID
}

func canTrustMissingDB(dbPath string, uid, gid uint32, hasACL func(string) bool) bool {
	ancestors, ok := migrationAncestorDirs(filepath.Clean(dbPath))
	if !ok {
		return false
	}
	missingParent := false
	for _, dir := range ancestors {
		dk, ok := statDirKey(dir, uid, gid, hasACL)
		if !ok {
			return false
		}
		if missingParent && dk.exists {
			return false
		}
		if !dk.exists {
			missingParent = true
		}
	}
	return true
}

func (a *AgentExec) readT3MigrationsViaHelper(ctx context.Context) ([]T3MigrationEntry, error) {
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

func (a *AgentExec) ReadT3Migrations(ctx context.Context) ([]T3MigrationEntry, error) {
	db := a.T3MigrationDBPath()
	if db == "" {
		return nil, nil
	}
	hasACL := a.migPathHasACL
	if hasACL == nil {
		hasACL = pathHasAccessACL
	}
	info, lerr := os.Lstat(db)
	if lerr != nil {
		if errors.Is(lerr, os.ErrNotExist) {
			uid, gid := a.T3MigrationCredentials()
			if canTrustMissingDB(db, uid, gid, hasACL) {
				return nil, nil
			}
		}
		return a.readT3MigrationsViaHelper(ctx)
	}
	if !info.Mode().IsRegular() {
		return a.readT3MigrationsViaHelper(ctx)
	}
	sqliteBin := SQLiteBin
	if a.sqliteBin != "" {
		sqliteBin = a.sqliteBin
	}
	out, err := a.runFor(ctx, 10*time.Second, nil, sqliteBin, "-readonly", "-noheader", "-separator", "\t", db, t3MigrationsQuery)
	if err != nil {
		if errors.Is(err, errT3MigrationsMissing) {
			return nil, nil
		}
		return nil, err
	}
	return parseT3MigrationsOutput(out)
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
