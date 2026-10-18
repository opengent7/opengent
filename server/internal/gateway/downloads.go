package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/opengent7/opengent/server/internal/objectstore"
)

var desktopDownloadName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// DesktopObjects 读取对象存储中的桌面端更新源（*objectstore.Store 满足该接口）。
type DesktopObjects interface {
	Get(ctx context.Context, scope objectstore.Scope, key string) (io.ReadCloser, objectstore.ObjectInfo, error)
}

// desktopObjectKey 是更新清单与安装包在对象存储中的位置（平台作用域，M2 S5）。
func desktopObjectKey(channel, name string) (string, error) {
	return objectstore.PlatformScope().Key("downloads", "desktop", channel, name)
}

func (o Options) desktopDownload(w http.ResponseWriter, r *http.Request) {
	channel, name := r.PathValue("channel"), r.PathValue("file")
	if (o.DownloadsDir == "" && o.DesktopObjects == nil) || (channel != "stable" && channel != "beta") || !desktopDownloadName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	// 对象存储优先；没有该对象时回退到本地目录（迁移期间两处并存）。
	if o.DesktopObjects != nil {
		served, err := o.serveDesktopObject(w, r, channel, name)
		if served {
			return
		}
		if err != nil {
			o.Logger.WarnContext(r.Context(), "read desktop download from object storage", "channel", channel, "file", name, "error", err)
			http.Error(w, "download unavailable", http.StatusBadGateway)
			return
		}
	}
	if o.DownloadsDir == "" {
		http.NotFound(w, r)
		return
	}
	// Root 同时阻止本地符号链接把请求引到下载目录之外。
	root, err := os.OpenRoot(o.DownloadsDir)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(filepath.Join("desktop", channel, name))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	setDesktopHeaders(w, name)
	http.ServeContent(w, r, name, st.ModTime(), f)
}

// serveDesktopObject 从对象存储返回文件；对象不存在时返回 false 与 nil（由调用方回退到本地目录）。经 Gateway 转发而不是
// 重定向到预签名地址：URL 与缓存行为不变，对象存储也不必对客户端可达。支持 Range（差量更新读取安装包的分块）。
func (o Options) serveDesktopObject(w http.ResponseWriter, r *http.Request, channel, name string) (bool, error) {
	key, err := desktopObjectKey(channel, name)
	if err != nil {
		return false, nil
	}
	body, info, err := o.DesktopObjects.Get(r.Context(), objectstore.PlatformScope(), key)
	if errors.Is(err, objectstore.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = body.Close() }()
	setDesktopHeaders(w, name)
	if rs, ok := body.(io.ReadSeeker); ok {
		http.ServeContent(w, r, name, info.LastModified, rs)
		return true, nil
	}
	w.Header().Set("Last-Modified", info.LastModified.UTC().Format(http.TimeFormat))
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size, 10))
	if r.Method != http.MethodHead {
		_, _ = io.Copy(w, body)
	}
	return true, nil
}

// setDesktopHeaders 设置更新源的缓存策略：清单不缓存，安装包按版本命名、长期缓存。
func setDesktopHeaders(w http.ResponseWriter, name string) {
	if strings.HasSuffix(name, ".yml") {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Type", "application/yaml")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.Header().Set("Content-Type", "application/octet-stream")
	}
}
