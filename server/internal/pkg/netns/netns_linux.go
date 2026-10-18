//go:build linux

// Package netns 创建与使用命名网络命名空间（/run/netns/<name>，与 ip netns 相同的约定）：SSH 目标的每个实例在自己的
// 网络命名空间中运行，只有回环接口（D-065）。
package netns

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"golang.org/x/sys/unix"
)

// Dir 是命名网络命名空间的挂载目录。
const Dir = "/run/netns"

// Path 返回命名空间的路径。
func Path(name string) string { return filepath.Join(Dir, name) }

// Exists 报告命名空间是否存在（已挂载）。
func Exists(name string) bool {
	var st unix.Statfs_t
	if err := unix.Statfs(Path(name), &st); err != nil {
		return false
	}
	return st.Type == unix.NSFS_MAGIC
}

// Create 创建命名空间并启用其中的回环接口；已存在时什么也不做。
func Create(name string) error {
	if Exists(name) {
		return nil
	}
	if err := os.MkdirAll(Dir, 0o755); err != nil { //nolint:gosec // 与 ip netns 相同
		return err
	}
	path := Path(name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDONLY, 0o444) //nolint:gosec // 挂载点
	if err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if f != nil {
		_ = f.Close()
	}
	errc := make(chan error, 1)
	go func() {
		// 新的命名空间只在这个线程上生效：线程结束时丢弃（不调用 UnlockOSThread），不会把其他 goroutine 留在里面。
		runtime.LockOSThread()
		if err := unix.Unshare(unix.CLONE_NEWNET); err != nil {
			errc <- fmt.Errorf("unshare: %w", err)
			return
		}
		self := fmt.Sprintf("/proc/self/task/%d/ns/net", unix.Gettid())
		if err := unix.Mount(self, path, "none", unix.MS_BIND, ""); err != nil {
			errc <- fmt.Errorf("bind %s: %w", path, err)
			return
		}
		errc <- loopbackUp()
	}()
	if err := <-errc; err != nil {
		_ = unix.Unmount(path, unix.MNT_DETACH)
		_ = os.Remove(path)
		return err
	}
	return nil
}

// loopbackUp 在当前线程所在的命名空间中启用 lo。
func loopbackUp() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	req, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, req); err != nil {
		return fmt.Errorf("get lo flags: %w", err)
	}
	req.SetUint16(req.Uint16() | unix.IFF_UP)
	if err := unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, req); err != nil {
		return fmt.Errorf("bring lo up: %w", err)
	}
	return nil
}

// Delete 卸载并删除命名空间；不存在时什么也不做。命名空间中仍有进程时，它们继续使用原来的命名空间直到退出。
func Delete(name string) error {
	path := Path(name)
	if err := unix.Unmount(path, unix.MNT_DETACH); err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("unmount %s: %w", path, err)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Do 在命名空间中执行 fn（用于在其中创建监听或发起连接：套接字创建后归属该命名空间，可以在任何线程上使用）。
func Do(name string, fn func() error) error {
	target, err := os.Open(Path(name))
	if err != nil {
		return err
	}
	defer func() { _ = target.Close() }()
	errc := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		// 线程切换过命名空间：如果没能切回原命名空间，就不解锁，线程随 goroutine 结束而销毁。
		orig, err := os.Open(fmt.Sprintf("/proc/self/task/%d/ns/net", unix.Gettid()))
		if err != nil {
			errc <- err
			return
		}
		defer func() { _ = orig.Close() }()
		if err := unix.Setns(int(target.Fd()), unix.CLONE_NEWNET); err != nil { //nolint:gosec // 文件描述符
			errc <- fmt.Errorf("setns %s: %w", name, err)
			return
		}
		ferr := fn()
		if err := unix.Setns(int(orig.Fd()), unix.CLONE_NEWNET); err == nil { //nolint:gosec // 文件描述符
			runtime.UnlockOSThread()
		}
		errc <- ferr
	}()
	return <-errc
}

