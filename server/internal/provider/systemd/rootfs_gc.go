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

// 展平 rootfs 的引用计数回收（自定义镜像 CI5，plan-custom-images.md 5.3"节点侧"）：每个镜像 digest 展平为一个 1–2 GB 的
// 只读目录，Runtime 升级与自定义镜像构建之后旧目录不再使用。引用 = 分配记录中实例单元使用的 rootfs（包括保留卷、尚未删除
// 的实例）；没有任何单元引用的目录记下开始时间，超过 RootfsUnreferencedTTL 才删除。绝不删除被单元引用的 rootfs：回收与
// Ensure（拉取 → 记录引用）以读写锁互斥。

// RootfsUnreferencedTTL 是 rootfs 不再被引用后保留的默认时间（平台设置 node_image_gc.rootfs_unreferenced_hours 可修改）。
const RootfsUnreferencedTTL = 24 * time.Hour

// SetRootfsUnreferencedTTL 设置 rootfs 不再被引用后保留的时间（控制面下发的节点设置，第 78 项）；不大于 0 时恢复默认值。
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

// unreferencedFile 记录各 rootfs 目录开始不被引用的时间（DataDir 下）。
const unreferencedFile = "runtimes-unreferenced.json"

func (p *Provider) runtimesDir() string { return filepath.Join(p.o.DataDir, "runtimes") }

// PruneImages 删除不再被任何实例单元引用超过 RootfsUnreferencedTTL 的展平 rootfs，以及中断的拉取留下的临时目录。
// 返回删除的目录名。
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
			// 持有写锁时没有进行中的拉取：临时目录是中断的拉取留下的。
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

// removeTree 删除目录树；先恢复目录的写权限（镜像中的只读目录会让非 root 进程删除失败）。
func removeTree(dir string) error {
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && d.Type()&fs.ModeSymlink == 0 {
			_ = os.Chmod(path, 0o700) //nolint:gosec // 即将删除的目录
		}
		return nil
	})
	return os.RemoveAll(dir)
}
