package systemd

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// completeMarker 标记展平已经完成（中途中断的目录不会被使用）。
const completeMarker = ".opengent-complete"

// rootfsName 把镜像引用转换为目录名：按 digest 命名，同一个 Runtime 版本只展平一次。
func rootfsName(digest string) string {
	return strings.NewReplacer(":", "-", "/", "-").Replace(digest)
}

// insecureRegistry 报告仓库是否经明文 HTTP 访问：回环与私有地址（与 Docker 对回环仓库的默认处理一致，并覆盖测试环境的
// 本地仓库）。
func insecureRegistry(host string, extra []string) bool {
	for _, h := range extra {
		if h == host {
			return true
		}
	}
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		h = host
	}
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate())
}

// pullKeychain 选择拉取凭据：有控制面签发的仓库令牌时只用它（平台仓库中的租户镜像，自定义镜像 CI2），
// 否则沿用节点的默认凭据（公开仓库中的平台镜像）。
func pullKeychain(registryToken string) remote.Option {
	if registryToken != "" {
		return remote.WithAuth(authn.FromConfig(authn.AuthConfig{RegistryToken: registryToken}))
	}
	return remote.WithAuthFromKeychain(authn.DefaultKeychain)
}

// pullRootfs 拉取镜像并展平到 dir/<digest>/rootfs，返回 rootfs 路径。已展平的直接返回。
func pullRootfs(ctx context.Context, dir, image, registryToken string, insecure []string) (string, error) {
	ref, err := name.ParseReference(image)
	if err != nil {
		return "", fmt.Errorf("parse image %q: %w", image, err)
	}
	if insecureRegistry(ref.Context().RegistryStr(), insecure) {
		if ref, err = name.ParseReference(image, name.Insecure); err != nil {
			return "", fmt.Errorf("parse image %q: %w", image, err)
		}
	}
	img, err := remote.Image(ref, remote.WithContext(ctx), pullKeychain(registryToken),
		remote.WithPlatform(v1.Platform{OS: "linux", Architecture: runtime.GOARCH}))
	if err != nil {
		return "", fmt.Errorf("pull %s: %w", image, err)
	}
	digest, err := img.Digest()
	if err != nil {
		return "", err
	}
	final := filepath.Join(dir, rootfsName(digest.String()))
	rootfs := filepath.Join(final, "rootfs")
	if _, err := os.Stat(filepath.Join(final, completeMarker)); err == nil {
		// 之前展平的 rootfs 可能缺少挂载点（旧版本），补齐是幂等的。
		return rootfs, ensureMountPoints(rootfs)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // 只读 rootfs 的父目录
		return "", err
	}
	tmp, err := os.MkdirTemp(dir, ".pull-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	if err := os.Mkdir(filepath.Join(tmp, "rootfs"), 0o755); err != nil { //nolint:gosec // rootfs 根目录
		return "", err
	}
	rc := mutate.Extract(img)
	defer func() { _ = rc.Close() }()
	if err := extract(ctx, rc, filepath.Join(tmp, "rootfs")); err != nil {
		return "", fmt.Errorf("unpack %s: %w", image, err)
	}
	if err := ensureMountPoints(filepath.Join(tmp, "rootfs")); err != nil {
		return "", fmt.Errorf("prepare mount points in %s: %w", image, err)
	}
	if err := os.WriteFile(filepath.Join(tmp, completeMarker), []byte(digest.String()+"\n"), 0o644); err != nil { //nolint:gosec // 非机密标记
		return "", err
	}
	// 同一镜像可被不同实例并发拉取。完整目录是非空的，原子 rename 不会覆盖它；
	// 另一个调用先发布时复用其结果，绝不能删除已经被运行中单元挂载的目录。
	if err := os.Rename(tmp, final); err != nil {
		marker, readErr := os.ReadFile(filepath.Join(final, completeMarker)) //nolint:gosec // 固定缓存目录与镜像 digest，不含用户路径
		if readErr == nil && strings.TrimSpace(string(marker)) == digest.String() {
			return rootfs, nil
		}
		return "", fmt.Errorf("publish rootfs %s (existing incomplete directories must be inspected before removal): %w", final, err)
	}
	return rootfs, nil
}

// extract 把展平后的镜像文件系统写入 dst。所有写入经 os.Root 进行，镜像中的符号链接不能把写入引到 dst 之外；设备文件
// 与 FIFO 跳过；去掉 setuid / setgid 位（单元同时设置 NoNewPrivileges 与 RestrictSUIDSGID）。
func extract(ctx context.Context, r io.Reader, dst string) error {
	root, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	tr := tar.NewReader(r)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		p := path.Clean(strings.TrimPrefix(h.Name, "/"))
		if p == "." || p == ".." || strings.HasPrefix(p, "../") {
			continue
		}
		fm := h.FileInfo().Mode()
		mode := fm.Perm() | fm&fs.ModeSticky
		if dirOf := path.Dir(p); dirOf != "." {
			if err := root.MkdirAll(dirOf, 0o755); err != nil {
				return err
			}
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(p, 0o755); err != nil {
				return err
			}
			if err := root.Chmod(p, mode|fs.ModeDir); err != nil {
				return err
			}
		case tar.TypeReg:
			_ = root.Remove(p)
			f, err := root.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, tr) //nolint:gosec // 镜像大小由仓库决定
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
			if err := root.Chmod(p, mode); err != nil {
				return err
			}
		case tar.TypeSymlink:
			_ = root.Remove(p)
			if err := root.Symlink(h.Linkname, p); err != nil {
				return err
			}
		case tar.TypeLink:
			target := path.Clean(strings.TrimPrefix(h.Linkname, "/"))
			if strings.HasPrefix(target, "../") || target == ".." {
				continue
			}
			_ = root.Remove(p)
			if err := root.Link(target, p); err != nil {
				return err
			}
		default:
			continue
		}
		if err := root.Lchown(p, h.Uid, h.Gid); err != nil && !errors.Is(err, fs.ErrPermission) {
			return err
		}
		if h.Typeflag == tar.TypeReg || h.Typeflag == tar.TypeDir {
			// Lchown 会清除 setuid 位；属主修改之后再设一次权限（不含 setuid / setgid）。
			_ = root.Chmod(p, mode|map[bool]fs.FileMode{true: fs.ModeDir}[h.Typeflag == tar.TypeDir])
		}
	}
}

// ensureMountPoints 在 rootfs 中创建单元需要的挂载点（已存在的路径，包括符号链接，保持不变）。
func ensureMountPoints(rootfs string) error {
	root, err := os.OpenRoot(rootfs)
	if err != nil {
		return fmt.Errorf("open rootfs for mount points: %w", err)
	}
	defer func() { _ = root.Close() }()
	// 镜像中的父目录可能是符号链接；挂载点补齐与解包必须使用相同的 rootfs 边界。
	for _, d := range mountPointDirs {
		if _, err := root.Lstat(d); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("inspect mount point %s: %w", d, err)
		}
		if err := root.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("create mount point %s: %w", d, err)
		}
	}
	for _, name := range mountPointFiles {
		if _, err := root.Lstat(name); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("inspect mount point %s: %w", name, err)
		}
		if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return fmt.Errorf("create mount point parent %s: %w", name, err)
		}
		f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if errors.Is(err, fs.ErrExist) {
			continue // 同一 rootfs 可被多个实例同时补齐，已有挂载点不能截断。
		}
		if err != nil {
			return fmt.Errorf("create mount point %s: %w", name, err)
		}
		if err := f.Close(); err != nil {
			return fmt.Errorf("close mount point %s: %w", name, err)
		}
	}
	return nil
}
