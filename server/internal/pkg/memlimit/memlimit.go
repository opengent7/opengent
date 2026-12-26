package memlimit

import (
	"bufio"
	"bytes"
	"io"
	"log/slog"
	"math"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
)

const (
	DefaultRatio = 0.85

	minCgroupBytes    int64 = 32 << 20
	maxCgroupBytes    int64 = 1 << 60
	minTargetBytes    int64 = 16 << 20
	minHeadroomBytes  int64 = 4 << 20
	maxAncestorDepth        = 64
	maxProcFileBytes        = 64 << 10
	maxMountInfoBytes       = 4 << 20
	maxCgroupValBytes       = 128
	maxStatFileBytes        = 64 << 10

	defaultProcCgroup    = "/proc/self/cgroup"
	defaultProcMountInfo = "/proc/self/mountinfo"
	defaultCgroupRoot    = "/sys/fs/cgroup"
)

type Result struct {
	Applied     bool
	CgroupBytes int64
	LimitBytes  int64
	Source      string
	Reason      string
}

type options struct {
	ratio         float64
	explicitEnv   bool
	procCgroup    string
	procMountInfo string
	cgroupRoot    string
	ignoreOS      bool
	setMemLimit   func(int64) int64
}

func Apply(logger *slog.Logger, explicitEnv bool) Result {
	return applyWithLogger(options{
		ratio:         DefaultRatio,
		explicitEnv:   explicitEnv,
		procCgroup:    defaultProcCgroup,
		procMountInfo: defaultProcMountInfo,
		cgroupRoot:    defaultCgroupRoot,
		setMemLimit:   debug.SetMemoryLimit,
	}, logger)
}

func applyWithLogger(opts options, logger *slog.Logger) Result {
	res := apply(opts)
	if logger == nil {
		return res
	}
	if res.Applied {
		logger.Info("configured GOMEMLIMIT from cgroup memory limit",
			"gomemlimit_bytes", res.LimitBytes,
			"cgroup_memory_bytes", res.CgroupBytes,
			"source", res.Source,
		)
	} else {
		logger.Debug("skipped cgroup GOMEMLIMIT auto-tuning",
			"reason", res.Reason,
			"gomemlimit_bytes", res.LimitBytes,
			"cgroup_memory_bytes", res.CgroupBytes,
		)
	}
	return res
}

func apply(opts options) Result {
	setMemLimit := opts.setMemLimit
	if setMemLimit == nil {
		setMemLimit = debug.SetMemoryLimit
	}
	// external: Go runtime initializes debug.SetMemoryLimit from GOMEMLIMIT at process start;
	// math.MaxInt64 is returned both when unset and when GOMEMLIMIT=off or max int64, so
	// explicitEnv disambiguates operator-disabled limits.
	if cur := setMemLimit(-1); opts.explicitEnv || cur != math.MaxInt64 {
		return Result{
			Applied:    false,
			LimitBytes: cur,
			Reason:     "already_configured",
		}
	}
	if !opts.ignoreOS && runtime.GOOS != "linux" {
		return Result{
			Applied: false,
			Reason:  "no_cgroup_limit",
		}
	}

	cgroupBytes, source, ok := detectCgroupLimit(opts.procCgroup, opts.procMountInfo, opts.cgroupRoot)
	if !ok {
		return Result{
			Applied: false,
			Reason:  "no_cgroup_limit",
		}
	}
	if cgroupBytes < minCgroupBytes {
		return Result{
			Applied:     false,
			CgroupBytes: cgroupBytes,
			Source:      source,
			Reason:      "limit_too_small",
		}
	}

	target := computeTarget(cgroupBytes, opts.ratio)
	setMemLimit(target)
	return Result{
		Applied:     true,
		CgroupBytes: cgroupBytes,
		LimitBytes:  target,
		Source:      source,
		Reason:      "applied",
	}
}

func computeTarget(cgroupBytes int64, ratio float64) int64 {
	if ratio <= 0 || ratio >= 1 || math.IsNaN(ratio) || math.IsInf(ratio, 0) {
		ratio = DefaultRatio
	}
	target := int64(float64(cgroupBytes) * ratio)
	maxTarget := cgroupBytes - minHeadroomBytes
	if target < minTargetBytes {
		target = minTargetBytes
	}
	if target > maxTarget {
		target = maxTarget
	}
	return target
}

type cgroupPaths struct {
	v2Path  string
	v2Found bool
	v1Path  string
	v1Found bool
}

type cgroupMount struct {
	mountRoot  string
	mountPoint string
	subDir     string
}

type mountInfo struct {
	validLines int
	v2Mounts   []cgroupMount
	v1Mounts   []cgroupMount
}

func detectCgroupLimit(procCgroupPath, procMountInfoPath, cgroupRoot string) (int64, string, bool) {
	raw, err := readLimitedPath(procCgroupPath, maxProcFileBytes)
	if err != nil {
		return 0, "", false
	}
	paths := parseProcCgroup(raw)
	if !paths.v2Found && !paths.v1Found {
		return 0, "", false
	}

	mi, haveMountInfo := loadMountInfo(procMountInfoPath)

	var best int64
	var bestSource string
	found := false

	if paths.v2Found {
		v2Mounts := mi.v2Mounts
		if !haveMountInfo {
			v2Mounts = []cgroupMount{{mountRoot: "/", mountPoint: cgroupRoot}}
		}
		if limit, ok := detectVersionLimit(paths.v2Path, v2Mounts, readCgroupV2Limit); ok {
			best = limit
			bestSource = "cgroupv2"
			found = true
		}
	}
	if paths.v1Found {
		v1Mounts := mi.v1Mounts
		if !haveMountInfo {
			v1Mounts = []cgroupMount{{mountRoot: "/", mountPoint: cgroupRoot, subDir: "memory"}}
		}
		if limit, ok := detectVersionLimit(paths.v1Path, v1Mounts, readCgroupV1Limit); ok {
			if !found || limit < best {
				best = limit
				bestSource = "cgroupv1"
				found = true
			}
		}
	}
	return best, bestSource, found
}

func detectVersionLimit(cgPath string, mounts []cgroupMount, reader func(*os.Root, string) (int64, bool)) (int64, bool) {
	var minLimit int64
	found := false
	for _, m := range mounts {
		relPath, ok := stripMountRoot(cgPath, m.mountRoot)
		if !ok {
			continue
		}
		root, err := openMountRoot(m)
		if err != nil {
			continue
		}
		limit, ok := reader(root, relPath)
		_ = root.Close()
		if ok && (!found || limit < minLimit) {
			minLimit = limit
			found = true
		}
	}
	return minLimit, found
}

func openMountRoot(m cgroupMount) (*os.Root, error) {
	root, err := os.OpenRoot(m.mountPoint)
	if err != nil {
		return nil, err
	}
	if m.subDir == "" {
		return root, nil
	}
	sub, err := root.OpenRoot(m.subDir)
	_ = root.Close()
	if err != nil {
		return nil, err
	}
	return sub, nil
}

func loadMountInfo(mountInfoPath string) (mountInfo, bool) {
	if mountInfoPath == "" {
		return mountInfo{}, false
	}
	dir := filepath.Dir(mountInfoPath)
	base := filepath.Base(mountInfoPath)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return mountInfo{}, false
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(base)
	if err != nil {
		return mountInfo{}, false
	}
	defer func() { _ = f.Close() }()

	mi := parseMountInfo(io.LimitReader(f, maxMountInfoBytes))
	return mi, mi.validLines > 0
}

func parseMountInfo(r io.Reader) mountInfo {
	var out mountInfo
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 64<<10)
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			continue
		}
		// external: Linux /proc/self/mountinfo separates optional fields from fstype/source/super-options with " - ".
		before, after, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		beforeFields := strings.Split(before, " ")
		afterFields := strings.Split(after, " ")
		if len(beforeFields) < 6 || len(afterFields) < 3 {
			continue
		}
		mountRoot, ok := unescapeMountInfoPath(beforeFields[3])
		if !ok || !strings.HasPrefix(mountRoot, "/") {
			continue
		}
		mountPoint, ok := unescapeMountInfoPath(beforeFields[4])
		if !ok || !strings.HasPrefix(mountPoint, "/") {
			continue
		}
		out.validLines++

		if !isSafeMountPath(mountRoot) || !isSafeMountPath(mountPoint) {
			continue
		}
		fsType := afterFields[0]
		superOpts := afterFields[2]
		switch fsType {
		case "cgroup2":
			out.v2Mounts = append(out.v2Mounts, cgroupMount{
				mountRoot:  mountRoot,
				mountPoint: mountPoint,
			})
		case "cgroup":
			if hasController(superOpts, "memory") {
				out.v1Mounts = append(out.v1Mounts, cgroupMount{
					mountRoot:  mountRoot,
					mountPoint: mountPoint,
				})
			}
		}
	}
	return out
}

func unescapeMountInfoPath(raw string) (string, bool) {
	if !strings.ContainsRune(raw, '\\') {
		if strings.ContainsRune(raw, '\x00') {
			return "", false
		}
		return raw, true
	}
	// external: Linux show_path escapes space, tab, newline, and backslash as 3-digit octal sequences (\040, \011, \012, \134).
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); {
		if raw[i] != '\\' {
			if raw[i] == 0 {
				return "", false
			}
			b.WriteByte(raw[i])
			i++
			continue
		}
		if i+3 >= len(raw) {
			return "", false
		}
		var val int
		for j := 1; j <= 3; j++ {
			d := raw[i+j]
			if d < '0' || d > '7' {
				return "", false
			}
			val = val*8 + int(d-'0')
		}
		if val == 0 || val > 0xFF {
			return "", false
		}
		b.WriteByte(byte(val))
		i += 4
	}
	return b.String(), true
}

func stripMountRoot(cgPath, mountRoot string) (string, bool) {
	if mountRoot == "/" {
		return cgPath, true
	}
	if cgPath == mountRoot {
		return "/", true
	}
	if strings.HasPrefix(cgPath, mountRoot+"/") {
		return cgPath[len(mountRoot):], true
	}
	return "", false
}

func parseProcCgroup(data []byte) cgroupPaths {
	var out cgroupPaths
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			continue
		}
		// external: Linux /proc/self/cgroup lines follow "<hierarchy-ID>:<controller-list>:<cgroup-path>".
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		hierarchy, controllers, cgPath := parts[0], parts[1], parts[2]
		if !isSafeCgroupPath(cgPath) {
			continue
		}
		if hierarchy == "0" && controllers == "" {
			if !out.v2Found {
				out.v2Path = cgPath
				out.v2Found = true
			}
			continue
		}
		if hasController(controllers, "memory") && !out.v1Found {
			out.v1Path = cgPath
			out.v1Found = true
		}
	}
	return out
}

func hasController(controllers, target string) bool {
	if controllers == "" {
		return false
	}
	return slices.Contains(strings.Split(controllers, ","), target)
}

func isSafeCgroupPath(p string) bool {
	if strings.ContainsRune(p, '\\') {
		return false
	}
	return isSafeMountPath(p)
}

func isSafeMountPath(p string) bool {
	if !strings.HasPrefix(p, "/") {
		return false
	}
	if strings.ContainsRune(p, '\x00') {
		return false
	}
	if p == "/" {
		return true
	}
	trimmed := strings.TrimPrefix(p, "/")
	segments := strings.Split(trimmed, "/")
	if len(segments) > maxAncestorDepth {
		return false
	}
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func ancestorDirs(cgPath string) []string {
	if cgPath == "/" {
		return []string{""}
	}
	segments := strings.Split(strings.TrimPrefix(cgPath, "/"), "/")
	dirs := make([]string, 0, len(segments)+1)
	for i := len(segments); i >= 1; i-- {
		dirs = append(dirs, path.Join(segments[:i]...))
	}
	dirs = append(dirs, "")
	return dirs
}

func readCgroupV2Limit(root *os.Root, cgPath string) (int64, bool) {
	var minLimit int64
	found := false
	for _, dir := range ancestorDirs(cgPath) {
		rel := "memory.max"
		if dir != "" {
			rel = path.Join(dir, "memory.max")
		}
		raw, err := readLimitedFromRoot(root, rel, maxCgroupValBytes)
		if err != nil {
			continue
		}
		if limit, ok := parseMemoryLimit(string(raw)); ok {
			if !found || limit < minLimit {
				minLimit = limit
				found = true
			}
		}
	}
	return minLimit, found
}

func readCgroupV1Limit(root *os.Root, cgPath string) (int64, bool) {
	var minLimit int64
	found := false
	for _, dir := range ancestorDirs(cgPath) {
		limitRel := "memory.limit_in_bytes"
		statRel := "memory.stat"
		if dir != "" {
			limitRel = path.Join(dir, "memory.limit_in_bytes")
			statRel = path.Join(dir, "memory.stat")
		}
		if raw, err := readLimitedFromRoot(root, limitRel, maxCgroupValBytes); err == nil {
			if limit, ok := parseMemoryLimit(string(raw)); ok {
				if !found || limit < minLimit {
					minLimit = limit
					found = true
				}
			}
		}
		// external: Linux cgroup v1 exposes the effective ancestor ceiling as hierarchical_memory_limit in memory.stat.
		if raw, err := readLimitedFromRoot(root, statRel, maxStatFileBytes); err == nil {
			if limit, ok := parseHierarchicalMemoryLimit(raw); ok {
				if !found || limit < minLimit {
					minLimit = limit
					found = true
				}
			}
		}
	}
	return minLimit, found
}

func parseMemoryLimit(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "max" {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 || n >= maxCgroupBytes {
		return 0, false
	}
	return n, true
}

func parseHierarchicalMemoryLimit(data []byte) (int64, bool) {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 2 && fields[0] == "hierarchical_memory_limit" {
			return parseMemoryLimit(fields[1])
		}
	}
	return 0, false
}

func readLimitedPath(filePath string, limit int64) ([]byte, error) {
	dir := filepath.Dir(filePath)
	base := filepath.Base(filePath)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return readLimitedFromRoot(root, base, limit)
}

func readLimitedFromRoot(root *os.Root, rel string, limit int64) ([]byte, error) {
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, limit))
}
