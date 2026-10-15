package gateway

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var desktopDownloadName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func (o Options) desktopDownload(w http.ResponseWriter, r *http.Request) {
	channel, name := r.PathValue("channel"), r.PathValue("file")
	if o.DownloadsDir == "" || (channel != "stable" && channel != "beta") || !desktopDownloadName.MatchString(name) {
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
	if strings.HasSuffix(name, ".yml") {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Type", "application/yaml")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	http.ServeContent(w, r, name, st.ModTime(), f)
}
