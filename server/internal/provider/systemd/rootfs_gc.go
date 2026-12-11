package systemd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 展平 rootfs 的引用计数回收：回收持 pullMu 写锁、Ensure 持读锁互斥，绝不删除被实例单元（含保留卷实例）引用的目录。

const RootfsUnreferencedTTL = 24 * time.Hour

func (p *Provider) SetRootfsUnreferencedTTL(d time.Duration) {
	if d < 0 {
		d = 0
	}
	p.rootfsTTL.Store(int64(d))
}

func (p *Provider) rootfsUnreferencedTTL() time.Duration {
	if d := time.Duration(p.rootfsTTL.Load()); d > 0 {
		return d
	}
	return RootfsUnreferencedTTL
}

const unreferencedFile = "runtimes-unreferenced.json"

func (p *Provider) runtimesDir() string { return filepath.Join(p.o.DataDir, "runtimes") }

func (p *Provider) PruneImages(_ context.Context, now time.Time) ([]string, error) {
	p.pullMu.Lock()
	defer p.pullMu.Unlock()
	ttl := p.rootfsUnreferencedTTL()
	referenced := map[string]bool{}
	p.mu.Lock()
	for _, r := range p.recs {
		if r.Rootfs != "" {
			referenced[filepath.Base(filepath.Dir(r.Rootfs))] = true
		}
	}
	p.mu.Unlock()
	entries, err := os.ReadDir(p.runtimesDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	statePath := filepath.Join(p.o.DataDir, unreferencedFile)
	since := map[string]time.Time{}
	if b, err := os.ReadFile(statePath); err == nil { //nolint:gosec // 固定的状态文件
		if err := json.Unmarshal(b, &since); err != nil {
			since = map[string]time.Time{}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var removed []string
	present := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(p.runtimesDir(), name)
		if strings.HasPrefix(name, ".pull-") {
			if p.inFlightPulls.Load() > 0 {
				// 后台仍有脱离调用方取消的共享拉取在解包，跳过清理，留待下次无在途拉取时回收。
				continue
			}
			if err := removeTree(dir); err != nil {
				return removed, err
			}
			removed = append(removed, name)
			continue
		}
		if strings.HasPrefix(name, ".") {
			continue
		}
		present[name] = true
		if referenced[name] {
			delete(since, name)
			continue
		}
		start, ok := since[name]
		if !ok {
			since[name] = now
			continue
		}
		if now.Sub(start) < ttl {
			continue
		}
		if err := removeTree(dir); err != nil {
			return removed, fmt.Errorf("remove rootfs %s: %w", name, err)
		}
		delete(since, name)
		removed = append(removed, name)
	}
	for name := range since {
		if !present[name] {
			delete(since, name)
		}
	}
	b, err := json.Marshal(since)
	if err != nil {
		return removed, err
	}
	if err := os.WriteFile(statePath, b, 0o600); err != nil {
		return removed, err
	}
	return removed, nil
}

// 先恢复目录写权限，避免镜像中的只读目录导致非 root 删除失败。
func removeTree(dir string) error {
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Type()&fs.ModeSymlink == 0 {
			_ = os.Chmod(path, 0o700) //nolint:gosec // 即将删除的目录
		}
		return nil
	})
	return os.RemoveAll(dir)
}
