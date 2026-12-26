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
	maxCgroupValBytes       = 128
	maxStatFileBytes        = 64 << 10

	defaultProcCgroup = "/proc/self/cgroup"
	defaultCgroupRoot = "/sys/fs/cgroup"
)

type Result struct {
	Applied     bool
	CgroupBytes int64
	LimitBytes  int64
	Source      string
	Reason      string
}

type options struct {
	ratio       float64
	procCgroup  string
	cgroupRoot  string
	ignoreOS    bool
	setMemLimit func(int64) int64
}

func Apply(logger *slog.Logger) Result {
	return applyWithLogger(options{
		ratio:       DefaultRatio,
		procCgroup:  defaultProcCgroup,
		cgroupRoot:  defaultCgroupRoot,
		setMemLimit: debug.SetMemoryLimit,
	}, logger)
}

func ApplyWithRatio(ratio float64, logger *slog.Logger) Result {
	return applyWithLogger(options{
		ratio:       ratio,
		procCgroup:  defaultProcCgroup,
		cgroupRoot:  defaultCgroupRoot,
		setMemLimit: debug.SetMemoryLimit,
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
	// math.MaxInt64 indicates no limit has been configured.
	if cur := setMemLimit(-1); cur != math.MaxInt64 {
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

	cgroupBytes, source, ok := detectCgroupLimit(opts.procCgroup, opts.cgroupRoot)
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

func detectCgroupLimit(procCgroupPath, cgroupRoot string) (int64, string, bool) {
	raw, err := readLimitedPath(procCgroupPath, maxProcFileBytes)
	if err != nil {
		return 0, "", false
	}
	paths := parseProcCgroup(raw)
	if !paths.v2Found && !paths.v1Found {
		return 0, "", false
	}

	root, err := os.OpenRoot(cgroupRoot)
	if err != nil {
		return 0, "", false
	}
	defer func() { _ = root.Close() }()

	var best int64
	var bestSource string
	found := false

	if paths.v2Found {
		if limit, ok := readCgroupV2Limit(root, paths.v2Path); ok {
			best = limit
			bestSource = "cgroupv2"
			found = true
		}
	}
	if paths.v1Found {
		if limit, ok := readCgroupV1Limit(root, paths.v1Path); ok {
			if !found || limit < best {
				best = limit
				bestSource = "cgroupv1"
				found = true
			}
		}
	}
	return best, bestSource, found
}

func parseProcCgroup(data []byte) cgroupPaths {
	var out cgroupPaths
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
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
	if !strings.HasPrefix(p, "/") {
		return false
	}
	if strings.ContainsAny(p, "\\\x00") {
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
		base := "memory"
		if dir != "" {
			base = path.Join("memory", dir)
		}
		if raw, err := readLimitedFromRoot(root, path.Join(base, "memory.limit_in_bytes"), maxCgroupValBytes); err == nil {
			if limit, ok := parseMemoryLimit(string(raw)); ok {
				if !found || limit < minLimit {
					minLimit = limit
					found = true
				}
			}
		}
		// external: Linux cgroup v1 exposes the effective ancestor ceiling as hierarchical_memory_limit in memory.stat.
		if raw, err := readLimitedFromRoot(root, path.Join(base, "memory.stat"), maxStatFileBytes); err == nil {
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
