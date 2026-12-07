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

type DesktopObjects interface {
	Get(ctx context.Context, scope objectstore.Scope, key string) (io.ReadCloser, objectstore.ObjectInfo, error)
}

func desktopObjectKey(channel, name string) (string, error) {
	return objectstore.PlatformScope().Key("downloads", "desktop", channel, name)
}

func (o Options) desktopDownload(w http.ResponseWriter, r *http.Request) {
	channel, name := r.PathValue("channel"), r.PathValue("file")
	if (o.DownloadsDir == "" && o.DesktopObjects == nil) || (channel != "stable" && channel != "beta") || !desktopDownloadName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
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

// 经 Gateway 代理对象而非重定向预签名 URL，保持内网隔离与缓存策略。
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

func setDesktopHeaders(w http.ResponseWriter, name string) {
	if strings.HasSuffix(name, ".yml") {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Type", "application/yaml")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.Header().Set("Content-Type", "application/octet-stream")
	}
}
