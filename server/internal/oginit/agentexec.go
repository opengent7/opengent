package oginit

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/opengent7/opengent/server/internal/snapshot"
)

type AgentExec struct {
	UID, GID        uint32
	Home            string
	Workspace       string
	T3Home          string
	T3Bin           string
	Self            string
	Port            int
	Signal          Signaler
	HTTPClient      *http.Client
	LoopbackBaseURL string
	skipCredentials bool
	sqliteBin       string
	migPathHasACL   func(string) bool

	authMu         sync.Mutex
	auth           *t3AuthBoot
	helperMu       sync.Mutex
	helperPath     string
	projClientOnce sync.Once
	projClient     *http.Client
	skillCacheMu   sync.Mutex
	skillCache     map[string]cachedSkillFingerprint
	skillNow       func() time.Time
}

type CapabilityApplyError struct {
	Failures []string
}

func (e *CapabilityApplyError) Error() string {
	return "capability apply failed: " + strings.Join(e.Failures, "; ")
}

func (a *AgentExec) baseEnv() []string {
	return []string{
		"HOME=" + a.Home, "USER=agent", "LOGNAME=agent", "T3CODE_HOME=" + a.T3Home, "LANG=C.UTF-8",
		"PATH=/opt/opengent/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
	}
}

func parseTrustedEgressProxy(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return ""
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil || host == "" {
		return ""
	}
	port, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || port == 0 {
		return ""
	}
	return "http://" + net.JoinHostPort(host, strconv.FormatUint(port, 10))
}

func (a *AgentExec) RuntimeSpec(env map[string]string) ProcSpec {
	a.helperMu.Lock()
	a.helperPath = "/run/opengent/t3-helper-sessions.json"
	a.helperMu.Unlock()
	e := a.baseEnv()
	for k, v := range env {
		if k == EnvT3EgressProxy || k == envT3AuthKeyStdin || k == envT3SessionKeyStdin || k == "T3CODE_BOOTSTRAP_FD" {
			continue
		}
		e = append(e, k+"="+v)
	}
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY"} {
		if v := env[k]; v != "" {
			e = append(e, strings.ToLower(k)+"="+v)
		}
	}
	if proxy := parseTrustedEgressProxy(os.Getenv("OPENGENT_EGRESS_PROXY")); proxy != "" { //nolint:forbidigo // container-injected egress proxy set by provider spec, not server config
		e = append(e, EnvT3EgressProxy+"="+proxy)
	}
	e = append(e, "T3CODE_SERVER_BROWSER_SANDBOX=0")
	e = append(e, "T3CODE_OPENGENT_PLATFORM=1")
	return ProcSpec{
		Path: a.T3Bin, Args: []string{"serve", "--host", "127.0.0.1", "--port", strconv.Itoa(cmp.Or(a.Port, 3773)), "--no-browser"},
		Env: e, UID: a.UID, GID: a.GID, Dir: a.Home, DropLine: dropSecretLine,
	}
}

var secretLine = regexp.MustCompile(`(?i)(token|pair|credential|secret|password)`)

func eqFoldASCII(s, lower string) bool {
	for i := range len(lower) {
		if (s[i] | 0x20) != lower[i] {
			return false
		}
	}
	return true
}

func eqFoldASCIIBytes(b []byte, lower string) bool {
	for i := range len(lower) {
		if (b[i] | 0x20) != lower[i] {
			return false
		}
	}
	return true
}

func dropSecretLine(line string) bool {
	for i := range len(line) {
		c := line[i]
		if c >= 0x80 {
			return secretLine.MatchString(line)
		}
		switch c | 0x20 {
		case 't':
			if i+5 <= len(line) && eqFoldASCII(line[i:i+5], "token") {
				return true
			}
		case 'p':
			if i+4 <= len(line) && eqFoldASCII(line[i:i+4], "pair") {
				return true
			}
			if i+8 <= len(line) && eqFoldASCII(line[i:i+8], "password") {
				return true
			}
		case 'c':
			if i+10 <= len(line) && eqFoldASCII(line[i:i+10], "credential") {
				return true
			}
		case 's':
			if i+6 <= len(line) && eqFoldASCII(line[i:i+6], "secret") {
				return true
			}
		}
	}
	return false
}

func dropSecretLineBytes(line []byte) bool {
	for i := range len(line) {
		c := line[i]
		if c >= 0x80 {
			return secretLine.Match(line)
		}
		switch c | 0x20 {
		case 't':
			if i+5 <= len(line) && eqFoldASCIIBytes(line[i:i+5], "token") {
				return true
			}
		case 'p':
			if i+4 <= len(line) && eqFoldASCIIBytes(line[i:i+4], "pair") {
				return true
			}
			if i+8 <= len(line) && eqFoldASCIIBytes(line[i:i+8], "password") {
				return true
			}
		case 'c':
			if i+10 <= len(line) && eqFoldASCIIBytes(line[i:i+10], "credential") {
				return true
			}
		case 's':
			if i+6 <= len(line) && eqFoldASCIIBytes(line[i:i+6], "secret") {
				return true
			}
		}
	}
	return false
}

func (a *AgentExec) run(ctx context.Context, stdin []byte, path string, args ...string) ([]byte, error) {
	return a.runFor(ctx, 60*time.Second, stdin, path, args...)
}

func (a *AgentExec) runFor(ctx context.Context, timeout time.Duration, stdin []byte, path string, args ...string) ([]byte, error) {
	return a.runEnv(ctx, timeout, nil, stdin, path, args...)
}

func (a *AgentExec) runEnv(ctx context.Context, timeout time.Duration, extraEnv []string, stdin []byte, path string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // 固定命令与参数，不来自外部输入
	cmd.Env = append(a.baseEnv(), extraEnv...)
	cmd.Dir = a.Home
	sysAttr := &syscall.SysProcAttr{Setpgid: true}
	if !a.skipCredentials {
		sysAttr.Credential = &syscall.Credential{Uid: a.UID, Gid: a.GID, Groups: []uint32{}}
	}
	cmd.SysProcAttr = sysAttr
	signaler := a.Signal
	if signaler == nil {
		if a.Self != "" && !a.skipCredentials {
			signaler = SignalAs(a.Self)
		} else {
			signaler = DirectSignal
		}
	}
	cmd.Cancel = func() error {
		if cmd.Process == nil || cmd.Process.Pid <= 0 {
			return nil
		}
		err := signaler(cmd.Process.Pid, syscall.SIGKILL, a.UID, a.GID)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin = bytes.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if path == SQLiteBin || (a.sqliteBin != "" && path == a.sqliteBin) {
			stderrStr := stderr.String()
			if strings.Contains(stderrStr, "no such table: scheduled_tasks") {
				err = errors.Join(err, errScheduledTasksMissing)
			}
			if strings.Contains(stderrStr, "no such table: effect_sql_migrations") {
				err = errors.Join(err, errT3MigrationsMissing)
			}
		}
		return nil, commandError(path, args, err)
	}
	return stdout.Bytes(), nil
}

const (
	skillStatCacheRacyGuard  = 20 * time.Millisecond
	maxSkillStatCacheEntries = 512
	skillMarkerFileName      = ".opengent-managed.json"
)

type skillStatEntry struct {
	rel   string
	isDir bool
	stat  fileStatKey
}

type skillDirSnapshot struct {
	opengent   fileStatKey
	skillsRoot fileStatKey
	entries    []skillStatEntry
}

type cachedSkillFingerprint struct {
	id           string
	tag          string
	rawZipDigest [sha256.Size]byte
	zipHex       string
	snap         skillDirSnapshot
}

type skillPlanEntry struct {
	ID     string          `json:"id"`
	Name   string          `json:"name"`
	Agents json.RawMessage `json:"agents,omitempty"`
	Tag    string          `json:"tag"`
	Zip    json.RawMessage `json:"zip,omitempty"`
}

func (a *AgentExec) currentSkillTime() time.Time {
	if a.skillNow != nil {
		return a.skillNow()
	}
	return time.Now()
}

func validCachedSkillName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\")
}

func lstatDirKeyNoSymlink(p string) (fileStatKey, bool) {
	info, err := os.Lstat(p)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fileStatKey{}, false
	}
	return statFileKeyFromInfo(info)
}

func sameDirIdentity(a, b fileStatKey) bool {
	return a.exists && b.exists &&
		a.dev == b.dev &&
		a.ino == b.ino &&
		a.mode == b.mode &&
		a.uid == b.uid &&
		a.gid == b.gid
}

func snapshotEqual(a, b skillDirSnapshot) bool {
	if !sameDirIdentity(a.opengent, b.opengent) || !sameDirIdentity(a.skillsRoot, b.skillsRoot) {
		return false
	}
	if len(a.entries) != len(b.entries) {
		return false
	}
	for i := range a.entries {
		if a.entries[i] != b.entries[i] {
			return false
		}
	}
	return true
}

func snapshotCtimOlderThan(snap skillDirSnapshot, cutoff time.Time) bool {
	for _, e := range snap.entries {
		if !time.Unix(e.stat.chgTimeSec, e.stat.chgTimeNsec).Before(cutoff) {
			return false
		}
	}
	return len(snap.entries) > 0
}

func captureSkillDirSnapshot(home, skillName string) (skillDirSnapshot, bool) {
	if home == "" || !validCachedSkillName(skillName) {
		return skillDirSnapshot{}, false
	}
	opengentDir := filepath.Join(home, ".opengent")
	opengentKey, ok := lstatDirKeyNoSymlink(opengentDir)
	if !ok {
		return skillDirSnapshot{}, false
	}
	skillsDir := filepath.Join(opengentDir, "skills")
	skillsRootKey, ok := lstatDirKeyNoSymlink(skillsDir)
	if !ok {
		return skillDirSnapshot{}, false
	}
	skillRoot := filepath.Join(skillsDir, skillName)
	rootKey, ok := lstatDirKeyNoSymlink(skillRoot)
	if !ok {
		return skillDirSnapshot{}, false
	}

	entries := []skillStatEntry{{rel: ".", isDir: true, stat: rootKey}}
	hasMarker := false
	var walk func(absDir, relPrefix string, expectedKey fileStatKey) bool
	walk = func(absDir, relPrefix string, expectedKey fileStatKey) bool {
		fd, err := unix.Open(absDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		if err != nil || fd < 0 {
			return false
		}
		f := os.NewFile(uintptr(fd), absDir)
		fi, serr := f.Stat()
		if serr != nil {
			_ = f.Close()
			return false
		}
		openKey, ok := statFileKeyFromInfo(fi)
		if !ok || openKey.dev != expectedKey.dev || openKey.ino != expectedKey.ino {
			_ = f.Close()
			return false
		}
		dirEntries, rerr := f.ReadDir(-1)
		_ = f.Close()
		if rerr != nil {
			return false
		}
		for _, d := range dirEntries {
			if d.Type()&os.ModeSymlink != 0 {
				return false
			}
			name := d.Name()
			childAbs := joinDirChild(absDir, name)
			childRel := name
			if relPrefix != "" {
				childRel = relPrefix + "/" + name
			}
			cfi, lerr := os.Lstat(childAbs)
			if lerr != nil || cfi.Mode()&os.ModeSymlink != 0 {
				return false
			}
			sk, ok := statFileKeyFromInfo(cfi)
			if !ok {
				return false
			}
			if cfi.IsDir() {
				entries = append(entries, skillStatEntry{rel: childRel, isDir: true, stat: sk})
				if !walk(childAbs, childRel, sk) {
					return false
				}
				continue
			}
			if !cfi.Mode().IsRegular() {
				return false
			}
			if relPrefix == "" && name == skillMarkerFileName {
				hasMarker = true
			}
			entries = append(entries, skillStatEntry{rel: childRel, isDir: false, stat: sk})
		}
		return true
	}
	if !walk(skillRoot, "", rootKey) || !hasMarker {
		return skillDirSnapshot{}, false
	}
	slices.SortFunc(entries, func(a, b skillStatEntry) int {
		return cmp.Compare(a.rel, b.rel)
	})
	return skillDirSnapshot{
		opengent:   opengentKey,
		skillsRoot: skillsRootKey,
		entries:    entries,
	}, true
}

func (a *AgentExec) runCapabilitiesPlan(ctx context.Context, plan json.RawMessage) (CapabilityReport, error) {
	rep, _, err := a.runCapabilitiesPlanWithMisses(ctx, plan)
	return rep, err
}

func (a *AgentExec) runCapabilitiesPlanWithMisses(ctx context.Context, plan json.RawMessage) (CapabilityReport, []string, error) {
	out, err := a.runFor(ctx, 8*time.Minute, plan, a.Self, "write-capabilities")
	if err != nil {
		return CapabilityReport{}, nil, err
	}
	return decodeCapabilityReportWithMisses(out)
}

func mergeWarningsUnique(first, second []string) []string {
	if len(first) == 0 {
		return slices.Clone(second)
	}
	if len(second) == 0 {
		return slices.Clone(first)
	}
	out := make([]string, 0, len(first)+len(second))
	seen := make(map[string]struct{}, len(first)+len(second))
	for _, w := range first {
		if _, ok := seen[w]; !ok {
			seen[w] = struct{}{}
			out = append(out, w)
		}
	}
	for _, w := range second {
		if _, ok := seen[w]; !ok {
			seen[w] = struct{}{}
			out = append(out, w)
		}
	}
	return out
}

func mergeCapabilityReports(first, second CapabilityReport) CapabilityReport {
	return CapabilityReport{
		Removed:  mergeSortedUnique(first.Removed, second.Removed),
		Warnings: mergeWarningsUnique(first.Warnings, second.Warnings),
	}
}

func (a *AgentExec) SyncCapabilities(ctx context.Context, plan json.RawMessage) (CapabilityReport, error) {
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(plan, &rawMap); err != nil || rawMap == nil {
		return a.runCapabilitiesPlan(ctx, plan)
	}
	_, hadUntrustedPreVerified := rawMap["pre_verified_skills"]
	delete(rawMap, "pre_verified_skills")

	sanitizedPlan := plan
	if hadUntrustedPreVerified {
		b, err := json.Marshal(rawMap)
		if err != nil {
			return a.runCapabilitiesPlan(ctx, plan)
		}
		sanitizedPlan = b
	}

	rawSkills, hasSkills := rawMap["skills"]
	if a.Home == "" || !hasSkills || len(bytes.TrimSpace(rawSkills)) == 0 {
		return a.runCapabilitiesPlan(ctx, sanitizedPlan)
	}
	var skills []skillPlanEntry
	if err := json.Unmarshal(rawSkills, &skills); err != nil || len(skills) == 0 {
		return a.runCapabilitiesPlan(ctx, sanitizedPlan)
	}

	nameCount := make(map[string]int, len(skills))
	for _, s := range skills {
		nameCount[s.Name]++
	}

	type skillCheck struct {
		eligible     bool
		rawZipDigest [sha256.Size]byte
		preVerified  string
		preSnap      skillDirSnapshot
		hasPreSnap   bool
		invalidate   bool
	}
	checks := make([]skillCheck, len(skills))
	cutoff := a.currentSkillTime().Add(-skillStatCacheRacyGuard)

	a.skillCacheMu.Lock()
	cachedSnapshot := make(map[string]cachedSkillFingerprint, len(a.skillCache))
	for _, s := range skills {
		if c, ok := a.skillCache[s.Name]; ok {
			cachedSnapshot[s.Name] = c
		}
	}
	a.skillCacheMu.Unlock()

	checkOne := func(i int) {
		s := skills[i]
		if !validCachedSkillName(s.Name) || nameCount[s.Name] != 1 || s.Tag == "" {
			return
		}
		trimmedZip := bytes.TrimSpace(s.Zip)
		if len(trimmedZip) == 0 || bytes.Equal(trimmedZip, []byte("null")) {
			return
		}
		rawDigest := sha256.Sum256(trimmedZip)
		curSnap, snapOK := captureSkillDirSnapshot(a.Home, s.Name)
		chk := skillCheck{eligible: true, rawZipDigest: rawDigest}
		cached, hasCached := cachedSnapshot[s.Name]
		if hasCached && snapOK &&
			cached.id == s.ID &&
			cached.tag == s.Tag &&
			cached.rawZipDigest == rawDigest &&
			snapshotEqual(cached.snap, curSnap) &&
			snapshotCtimOlderThan(curSnap, cutoff) {
			chk.preVerified = cached.zipHex
		} else {
			if hasCached {
				chk.invalidate = true
			}
			if snapOK && snapshotCtimOlderThan(curSnap, cutoff) {
				chk.preSnap = curSnap
				chk.hasPreSnap = true
			}
		}
		checks[i] = chk
	}

	workers := min(max(runtime.GOMAXPROCS(0), 1), 4)
	workers = min(workers, len(skills))
	if workers <= 1 {
		for i := range skills {
			checkOne(i)
		}
	} else {
		var next atomic.Int64
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				for {
					i := int(next.Add(1) - 1)
					if i >= len(skills) {
						return
					}
					checkOne(i)
				}
			}()
		}
		wg.Wait()
	}

	preVerified := make(map[string]string)
	var toInvalidate []string
	for i, chk := range checks {
		if chk.preVerified != "" {
			preVerified[skills[i].Name] = chk.preVerified
		} else if chk.invalidate {
			toInvalidate = append(toInvalidate, skills[i].Name)
		}
	}
	if len(toInvalidate) > 0 {
		a.skillCacheMu.Lock()
		for _, name := range toInvalidate {
			delete(a.skillCache, name)
		}
		a.skillCacheMu.Unlock()
	}

	childPlan := sanitizedPlan
	if len(preVerified) > 0 {
		trimmed := make([]skillPlanEntry, len(skills))
		copy(trimmed, skills)
		for i := range trimmed {
			if _, ok := preVerified[trimmed[i].Name]; ok {
				trimmed[i].Zip = nil
			}
		}
		skillsJSON, err1 := json.Marshal(trimmed)
		pvJSON, err2 := json.Marshal(preVerified)
		if err1 == nil && err2 == nil {
			rawMap["skills"] = skillsJSON
			rawMap["pre_verified_skills"] = pvJSON
			if b, err3 := json.Marshal(rawMap); err3 == nil {
				childPlan = b
			} else {
				preVerified = nil
			}
		} else {
			preVerified = nil
		}
	}

	rep, misses, err := a.runCapabilitiesPlanWithMisses(ctx, childPlan)
	if err != nil {
		var applyErr *CapabilityApplyError
		if len(preVerified) > 0 && len(misses) > 0 && errors.As(err, &applyErr) && ctx.Err() == nil {
			a.skillCacheMu.Lock()
			for _, name := range misses {
				delete(a.skillCache, name)
			}
			a.skillCacheMu.Unlock()
			retryRep, retryErr := a.runCapabilitiesPlan(ctx, sanitizedPlan)
			return mergeCapabilityReports(rep, retryRep), retryErr
		}
		return rep, err
	}

	type cacheUpdate struct {
		name string
		fp   cachedSkillFingerprint
	}
	var candidateIdx []int
	for i, chk := range checks {
		if chk.eligible && chk.preVerified == "" && chk.hasPreSnap {
			candidateIdx = append(candidateIdx, i)
		}
	}
	updates := make([]cacheUpdate, len(candidateIdx))
	if len(candidateIdx) > 0 {
		postCheck := func(pos int) {
			i := candidateIdx[pos]
			s := skills[i]
			postSnap, postOK := captureSkillDirSnapshot(a.Home, s.Name)
			if !postOK || !snapshotEqual(checks[i].preSnap, postSnap) {
				return
			}
			var zipBytes []byte
			if err := json.Unmarshal(s.Zip, &zipBytes); err != nil || len(zipBytes) == 0 {
				return
			}
			zipSum := sha256.Sum256(zipBytes)
			updates[pos] = cacheUpdate{
				name: s.Name,
				fp: cachedSkillFingerprint{
					id:           s.ID,
					tag:          s.Tag,
					rawZipDigest: checks[i].rawZipDigest,
					zipHex:       hex.EncodeToString(zipSum[:]),
					snap:         postSnap,
				},
			}
		}
		pWorkers := min(max(runtime.GOMAXPROCS(0), 1), 4)
		pWorkers = min(pWorkers, len(candidateIdx))
		if pWorkers <= 1 {
			for pos := range candidateIdx {
				postCheck(pos)
			}
		} else {
			var next atomic.Int64
			var wg sync.WaitGroup
			wg.Add(pWorkers)
			for range pWorkers {
				go func() {
					defer wg.Done()
					for {
						pos := int(next.Add(1) - 1)
						if pos >= len(candidateIdx) {
							return
						}
						postCheck(pos)
					}
				}()
			}
			wg.Wait()
		}
	}

	a.skillCacheMu.Lock()
	if a.skillCache == nil {
		a.skillCache = make(map[string]cachedSkillFingerprint)
	}
	for name := range a.skillCache {
		if nameCount[name] == 0 {
			delete(a.skillCache, name)
		}
	}
	for _, u := range updates {
		if u.name == "" {
			continue
		}
		if len(a.skillCache) >= maxSkillStatCacheEntries {
			clear(a.skillCache)
		}
		a.skillCache[u.name] = u.fp
	}
	a.skillCacheMu.Unlock()

	return rep, nil
}

func decodeCapabilityReport(out []byte) (CapabilityReport, error) {
	rep, _, err := decodeCapabilityReportWithMisses(out)
	return rep, err
}

func decodeCapabilityReportWithMisses(out []byte) (CapabilityReport, []string, error) {
	var rep struct {
		CapabilityReport
		Failures               []string `json:"failures"`
		PreVerifiedSkillMisses []string `json:"pre_verified_skill_misses"`
	}
	if err := json.Unmarshal(lastJSON(out), &rep); err != nil {
		return CapabilityReport{}, nil, fmt.Errorf("decode capability report: %w", err)
	}
	if len(rep.Failures) > 0 {
		return rep.CapabilityReport, rep.PreVerifiedSkillMisses, &CapabilityApplyError{Failures: rep.Failures}
	}
	return rep.CapabilityReport, rep.PreVerifiedSkillMisses, nil
}

func (a *AgentExec) WriteSecrets(ctx context.Context, files []SecretFile) error {
	if files == nil {
		files = []SecretFile{}
	}
	b, err := json.Marshal(files)
	if err != nil {
		return err
	}
	var extraEnv []string
	if mode := os.Getenv(EnvEphemeralTmpfsMode); mode != "" { //nolint:forbidigo // pod-injected tmpfs mode set by K8s provider spec, not server config
		extraEnv = append(extraEnv, EnvEphemeralTmpfsMode+"="+mode)
	}
	_, err = a.runEnv(ctx, 60*time.Second, extraEnv, b, a.Self, "write-secrets")
	return err
}

func (a *AgentExec) WriteT3EphemeralKey(ctx context.Context, key string) error {
	var extraEnv []string
	if mode := os.Getenv(EnvEphemeralTmpfsMode); mode != "" { //nolint:forbidigo // pod-injected tmpfs mode set by K8s provider spec, not server config
		extraEnv = append(extraEnv, EnvEphemeralTmpfsMode+"="+mode)
	}
	_, err := a.runEnv(ctx, 60*time.Second, extraEnv, []byte(key), a.Self, "write-ephemeral-key")
	return err
}

func WriteSecretsFromStdin(dir string) error {
	return writeSecretsVerified(os.Stdin, dir, func(d string) error {
		return VerifyEphemeralTmpfs(d, uint32(os.Geteuid()), uint32(os.Getegid())) //nolint:gosec // effective uid/gid are non-negative on Unix
	})
}

func writeSecretsVerified(r io.Reader, dir string, verifyMount func(string) error) error {
	var files []SecretFile
	if err := json.NewDecoder(r).Decode(&files); err != nil {
		return fmt.Errorf("decode secrets: %w", err)
	}
	if err := ValidateSecrets(files); err != nil {
		return err
	}
	info, lerr := os.Lstat(dir)
	if errors.Is(lerr, os.ErrNotExist) {
		if len(files) == 0 {
			return nil
		}
		return fmt.Errorf("the secrets directory %s is not mounted", dir)
	}
	if lerr != nil {
		return lerr
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("the secrets directory %s must not be a symlink", dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("the secrets path %s is not a directory", dir)
	}
	if verifyMount != nil {
		if err := verifyMount(dir); err != nil {
			if len(files) == 0 {
				return nil
			}
			return err
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, f := range files {
		keep[f.Name] = true
		dst := filepath.Join(dir, f.Name)
		if err := writeAtomicFile(dst, []byte(f.Content), 0o400); err != nil {
			return err
		}
	}
	for _, e := range entries {
		if !keep[e.Name()] {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func (a *AgentExec) WriteFiles(ctx context.Context, files []File) error {
	b, err := json.Marshal(files)
	if err != nil {
		return err
	}
	_, err = a.run(ctx, b, a.Self, "write-files")
	return err
}

func (a *AgentExec) SignalProviderReload(ctx context.Context, revision int64) error {
	f, err := providerReloadFile(a.Home, a.T3Home, revision, time.Now())
	if err != nil {
		return err
	}
	return a.WriteFiles(ctx, []File{f})
}

func providerReloadFile(home, t3Home string, revision int64, now time.Time) (File, error) {
	rel, err := filepath.Rel(home, t3Home)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return File{}, fmt.Errorf("t3 home %s is not inside the agent home", t3Home)
	}
	b, err := json.Marshal(map[string]any{"revision": revision, "at": now.UTC().Format(time.RFC3339Nano)})
	if err != nil {
		return File{}, err
	}
	return File{Path: filepath.ToSlash(filepath.Join(rel, ProviderReloadFile)), Content: string(b), Mode: 0o600}, nil
}

func (a *AgentExec) IssuePairing(ctx context.Context, scopes []string, label string) (*Pairing, error) {
	args := []string{"pairing", "create", "--json", "--label", label}
	for _, s := range scopes {
		args = append(args, "--scope", s)
	}
	out, err := a.runT3Auth(ctx, a.authBoot(), args...)
	if err != nil {
		return nil, err
	}
	var p Pairing
	if err := json.Unmarshal(lastJSON(out), &p); err != nil {
		return nil, errors.New("unexpected output from t3 auth pairing create")
	}
	return &p, nil
}

type helperSession struct {
	Label     string `json:"label"`
	Digest    string `json:"digest"`
	ExpiresAt int64  `json:"expiresAt"`
}

func (a *AgentExec) IssueSession(ctx context.Context, scopes []string, ttl, label string) (string, error) {
	_, token, _, err := a.issueSessionWithExpiry(ctx, scopes, ttl, label)
	return token, err
}

func (a *AgentExec) issueSessionWithExpiry(ctx context.Context, scopes []string, ttl, label string) (*t3AuthBoot, string, time.Time, error) {
	if !isInternalHelperSessionRequest(label, scopes, ttl) {
		return nil, "", time.Time{}, errors.New("unsupported internal session scope")
	}
	a.helperMu.Lock()
	defer a.helperMu.Unlock()
	if a.helperPath == "" {
		return nil, "", time.Time{}, errors.New("T3 helper registry unavailable")
	}
	boot := a.authBoot()
	out, err := a.runT3Auth(ctx, boot, "session", "issue", "--json", "--ttl", ttl, "--label", label, "--scope", scopes[0])
	if err != nil {
		return nil, "", time.Time{}, err
	}
	var result struct {
		ID        string    `json:"sessionId"`
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expiresAt"`
	}
	now := time.Now()
	lifetime, _ := time.ParseDuration(ttl)
	if json.Unmarshal(lastJSON(out), &result) != nil || result.ID == "" || result.Token == "" ||
		!result.ExpiresAt.After(now) || result.ExpiresAt.After(now.Add(lifetime)) {
		return nil, "", time.Time{}, errors.New("unexpected output from t3 auth session issue")
	}
	digest := sha256.Sum256([]byte(result.Token))
	registered, err := readHelperSessions(a.helperPath)
	if err != nil {
		return nil, "", time.Time{}, err
	}
	updated := make(map[string]helperSession, len(registered)+1)
	for id, entry := range registered {
		if entry.ExpiresAt > now.UnixMilli() {
			updated[id] = entry
		}
	}
	updated[result.ID] = helperSession{Label: label, Digest: hex.EncodeToString(digest[:]), ExpiresAt: result.ExpiresAt.UnixMilli()}
	a.authMu.Lock()
	defer a.authMu.Unlock()
	if a.auth != boot || !boot.active() {
		return nil, "", time.Time{}, errAuthBootChanged
	}
	if err := writeHelperSessions(a.helperPath, updated); err != nil {
		return nil, "", time.Time{}, err
	}
	return boot, result.Token, result.ExpiresAt, nil
}

const projectionSessionRefreshSkew = 30 * time.Second

func (a *AgentExec) projectionSessionToken(ctx context.Context, forceRefresh bool) (*t3AuthBoot, string, error) {
	a.authMu.Lock()
	boot := a.auth
	var cached string
	var expiresAt time.Time
	if boot != nil && !forceRefresh && len(boot.projToken) > 0 {
		cached = string(boot.projToken)
		expiresAt = boot.projTokenExpiry
	}
	a.authMu.Unlock()
	if boot == nil || !boot.active() {
		return nil, "", errAuthBootChanged
	}
	if cached != "" && time.Now().Add(projectionSessionRefreshSkew).Before(expiresAt) {
		return boot, cached, nil
	}
	issuedBoot, token, expiry, err := a.issueSessionWithExpiry(ctx, DrainScopes, "10m", "opengent-drain")
	if err != nil {
		return nil, "", err
	}
	a.authMu.Lock()
	if a.auth == issuedBoot && issuedBoot != nil {
		clear(issuedBoot.projToken)
		issuedBoot.projToken = []byte(token)
		issuedBoot.projTokenExpiry = expiry
	}
	a.authMu.Unlock()
	return issuedBoot, token, nil
}

func (a *AgentExec) invalidateProjectionSessionToken(boot *t3AuthBoot, token string) {
	if boot == nil {
		return
	}
	a.authMu.Lock()
	defer a.authMu.Unlock()
	if a.auth == boot && len(boot.projToken) > 0 && string(boot.projToken) == token {
		clear(boot.projToken)
		boot.projToken = nil
		boot.projTokenExpiry = time.Time{}
	}
}

func (a *AgentExec) projectionHTTPClient() *http.Client {
	if a.HTTPClient != nil {
		return a.HTTPClient
	}
	a.projClientOnce.Do(func() {
		a.projClient = NewT3LoopbackClient(10 * time.Second)
	})
	return a.projClient
}

func writeHelperSessions(path string, helpers map[string]helperSession) error {
	dir := filepath.Dir(path)
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm()&0o022 != 0 || int(stat.Uid) != os.Geteuid() {
		return errors.New("unsafe helper session directory")
	}
	if existing, err := os.Lstat(path); err == nil {
		owner, ok := existing.Sys().(*syscall.Stat_t)
		if !ok || !existing.Mode().IsRegular() || int(owner.Uid) != os.Geteuid() {
			return errors.New("unsafe helper session registry target")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".t3-helpers-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err = json.NewEncoder(tmp).Encode(helpers); err == nil {
		err = tmp.Chmod(0o444) //nolint:gosec // Only public session metadata and SHA-256 digests.
	}
	if closeErr := tmp.Close(); err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	return os.Rename(tmp.Name(), path)
}

func readHelperSessions(path string) (map[string]helperSession, error) {
	if path == "" {
		return map[string]helperSession{}, nil
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]helperSession{}, nil
	}
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || int(stat.Uid) != os.Geteuid() || info.Mode().Perm()&0o022 != 0 {
		return nil, errors.New("unsafe helper session registry")
	}
	data, err := os.ReadFile(path) //nolint:gosec // Fixed root-owned path under /run/opengent.
	if err != nil {
		return nil, err
	}
	var helpers map[string]helperSession
	if err := json.Unmarshal(data, &helpers); err != nil || helpers == nil {
		return nil, errors.New("invalid helper session registry")
	}
	return helpers, nil
}

func isInternalHelperSessionRequest(label string, scopes []string, ttl string) bool {
	if !isInternalHelperSession(label, scopes) {
		return false
	}
	if label == "opengent-activity" {
		return ttl == "24h"
	}
	return ttl == "10m"
}

func (a *AgentExec) agentHomeDir() string {
	return a.Home
}

func (a *AgentExec) isIssuedHelper(id, label string, scopes []string) bool {
	a.helperMu.Lock()
	registered, err := readHelperSessions(a.helperPath)
	a.helperMu.Unlock()
	if err != nil {
		return false
	}
	return isIssuedHelperInRegistry(registered, id, label, scopes, time.Now().UnixMilli())
}

func isIssuedHelperInRegistry(registered map[string]helperSession, id, label string, scopes []string, nowMS int64) bool {
	entry, ok := registered[id]
	return ok && entry.Label == label && entry.ExpiresAt > nowMS && isInternalHelperSession(label, scopes)
}

func isInternalHelperSession(label string, scopes []string) bool {
	if len(scopes) != 1 {
		return false
	}
	switch label {
	case "opengent-admin":
		return scopes[0] == "access:write"
	case "opengent-drain":
		return scopes[0] == "environment:maintain"
	case "opengent-activity":
		return scopes[0] == "orchestration:read"
	default:
		return false
	}
}

const maxConcurrentSessionRevokes = 8

func (a *AgentExec) RevokeSessions(ctx context.Context, label string) (int, error) {
	boot := a.authBoot()
	out, err := a.runT3Auth(ctx, boot, "session", "list", "--json")
	if err != nil {
		return 0, err
	}
	var sessions []struct {
		SessionID string   `json:"sessionId"`
		Scopes    []string `json:"scopes"`
		Client    struct {
			Label string `json:"label"`
		} `json:"client"`
	}
	if err := json.Unmarshal(lastJSON(out), &sessions); err != nil || sessions == nil {
		return 0, errors.New("unexpected output from t3 auth session list")
	}
	for _, s := range sessions {
		if s.SessionID == "" || strings.TrimSpace(s.SessionID) != s.SessionID || strings.HasPrefix(s.SessionID, "-") {
			return 0, errors.New("invalid session identifier in t3 auth session list")
		}
	}
	var registered map[string]helperSession
	var nowMS int64
	if label == "" && len(sessions) > 0 {
		a.helperMu.Lock()
		helpers, rerr := readHelperSessions(a.helperPath)
		a.helperMu.Unlock()
		if rerr == nil {
			registered = helpers
			nowMS = time.Now().UnixMilli()
		}
	}
	targets := make([]string, 0, len(sessions))
	for _, s := range sessions {
		if label != "" {
			if s.Client.Label != label {
				continue
			}
		} else if isIssuedHelperInRegistry(registered, s.SessionID, s.Client.Label, s.Scopes, nowMS) {
			continue
		}
		targets = append(targets, s.SessionID)
	}
	if len(targets) == 0 {
		return 0, nil
	}
	if len(targets) == 1 {
		if _, err := a.runT3Auth(ctx, boot, "session", "revoke", targets[0]); err != nil {
			return 0, err
		}
		return 1, nil
	}

	revokeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	workers := min(maxConcurrentSessionRevokes, len(targets))
	var (
		next         atomic.Int64
		revoked      atomic.Int64
		firstErrOnce sync.Once
		firstErr     error
		wg           sync.WaitGroup
	)
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for {
				if revokeCtx.Err() != nil {
					return
				}
				idx := int(next.Add(1) - 1)
				if idx >= len(targets) {
					return
				}
				if _, err := a.runT3Auth(revokeCtx, boot, "session", "revoke", targets[idx]); err != nil {
					firstErrOnce.Do(func() {
						firstErr = err
						cancel()
					})
					return
				}
				revoked.Add(1)
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return int(revoked.Load()), firstErr
	}
	if err := ctx.Err(); err != nil {
		return int(revoked.Load()), err
	}
	return int(revoked.Load()), nil
}

const loopbackAbortPairingPath = "/api/opengent/pairing/abort"

var ErrAbortPairingUnsupported = errors.New("abort_pairing endpoint is not supported by this runtime")

func (a *AgentExec) AbortPairing(ctx context.Context, pairingID string) error {
	pairingID = strings.TrimSpace(pairingID)
	if pairingID == "" {
		return errors.New("abort_pairing_id is required")
	}
	token, err := a.IssueSession(ctx, AdminScopes, "10m", "opengent-admin")
	if err != nil {
		return fmt.Errorf("issue admin session for abort_pairing: %w", err)
	}
	payload, err := json.Marshal(map[string]string{
		"id": pairingID,
	})
	if err != nil {
		return err
	}
	baseURL := strings.TrimRight(a.LoopbackBaseURL, "/")
	if baseURL == "" {
		baseURL = fmt.Sprintf("http://127.0.0.1:%d", cmp.Or(a.Port, 3773))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+loopbackAbortPairingPath, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	client := NewT3LoopbackClient(10 * time.Second)
	if a.HTTPClient != nil {
		client.Transport = a.HTTPClient.Transport
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("loopback abort_pairing: %w", err)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, (16<<10)+1))
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return ErrAbortPairingUnsupported
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("loopback abort_pairing: HTTP %d", resp.StatusCode)
	}
	if readErr != nil || len(body) > 16<<10 || !ValidAbortReceipt(body) {
		return errors.New("loopback abort_pairing: runtime did not acknowledge aborted=true")
	}
	return nil
}

func lastJSON(out []byte) []byte {
	trimmed := bytes.TrimSpace(out)
	if len(trimmed) == 0 {
		return out
	}
	if last := trimmed[len(trimmed)-1]; last == '}' || last == ']' {
		var stack []byte
		inString := false
		for i := len(trimmed) - 1; i >= 0; i-- {
			b := trimmed[i]
			if inString {
				if b == '"' {
					backslashes := 0
					for j := i - 1; j >= 0 && trimmed[j] == '\\'; j-- {
						backslashes++
					}
					if backslashes%2 == 0 {
						inString = false
					}
				}
				continue
			}
			switch b {
			case '"':
				inString = true
			case '}':
				stack = append(stack, '{')
			case ']':
				stack = append(stack, '[')
			case '{', '[':
				if len(stack) == 0 || stack[len(stack)-1] != b {
					return trimmed
				}
				stack = stack[:len(stack)-1]
				if len(stack) == 0 {
					if json.Valid(trimmed[i:]) {
						return trimmed[i:]
					}
					return trimmed
				}
			}
		}
	}
	return trimmed
}

func WriteFilesFromStdin(home, t3Home string) error {
	var files []File
	if err := json.NewDecoder(os.Stdin).Decode(&files); err != nil {
		return fmt.Errorf("decode files: %w", err)
	}
	if err := ValidateFiles(files); err != nil {
		return err
	}
	if err := os.MkdirAll(t3Home, 0o700); err != nil {
		return err
	}
	seedT3CompileCache(home, DefaultT3CompileCacheSeedDir)
	for _, f := range files {
		dst := filepath.Join(home, filepath.Clean(f.Path))
		if !strings.HasPrefix(dst, filepath.Clean(home)+string(filepath.Separator)) {
			return fmt.Errorf("file path %q escapes the home directory", f.Path)
		}
		if f.Delete {
			if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		content := []byte(f.Content)
		if f.MergeJSON {
			cleanPath := filepath.ToSlash(filepath.Clean(f.Path))
			mode := os.FileMode(f.Mode)
			if mode == 0 {
				mode = 0o600
			}
			if err := mergeAndWriteJSONFile(dst, cleanPath, f, mode); err != nil {
				return err
			}
			continue
		}
		mode := os.FileMode(f.Mode)
		if mode == 0 {
			mode = 0o600
		}
		if err := writeAtomicFile(dst, content, mode); err != nil {
			return err
		}
	}
	return nil
}

func writeAtomicFile(dst string, content []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(dst), snapshot.WriterTempPrefix+"*")
	if err != nil {
		return fmt.Errorf("create temporary file: %w", err)
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if err := f.Chmod(mode); err != nil {
		return errors.Join(fmt.Errorf("set file permissions: %w", err), f.Close())
	}
	_, writeErr := f.Write(content)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return fmt.Errorf("write temporary file: %w", err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		return fmt.Errorf("replace file: %w", err)
	}
	return nil
}

const (
	DefaultT3CompileCacheSeedDir = "/opt/t3/compile-cache-seed"
	compileCacheSeedMarker       = ".seeded"
	compileCacheSeedDigestFile   = ".seed-digest"
)

type compileCacheSeedEngine struct {
	name  string
	files []string
}

func seedEngineDirs(seedDir string) ([]string, bool) {
	engines, err := os.ReadDir(seedDir)
	if err != nil {
		return nil, false
	}
	var names []string
	for _, eng := range engines {
		if !eng.IsDir() || strings.HasPrefix(eng.Name(), ".") {
			continue
		}
		names = append(names, eng.Name())
	}
	return names, len(names) > 0
}

func allSeedEngineDirsPresent(dstRoot string, engineNames []string) bool {
	for _, name := range engineNames {
		info, err := os.Stat(filepath.Join(dstRoot, name))
		if err != nil || !info.IsDir() {
			return false
		}
	}
	return len(engineNames) > 0
}

func t3CompileCacheSeedFingerprint(seedDir string) (string, []compileCacheSeedEngine, bool) {
	engines, err := os.ReadDir(seedDir)
	if err != nil {
		return "", nil, false
	}
	h := sha256.New()
	var list []compileCacheSeedEngine
	for _, eng := range engines {
		if !eng.IsDir() || strings.HasPrefix(eng.Name(), ".") {
			continue
		}
		srcEngine := filepath.Join(seedDir, eng.Name())
		entries, err := os.ReadDir(srcEngine)
		if err != nil {
			continue
		}
		var files []string
		for _, f := range entries {
			if strings.HasPrefix(f.Name(), ".") || f.Type()&os.ModeSymlink != 0 {
				continue
			}
			info, err := f.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			files = append(files, f.Name())
			_, _ = fmt.Fprintf(h, "%s/%s:%d\n", eng.Name(), f.Name(), info.Size())
		}
		if len(files) > 0 {
			list = append(list, compileCacheSeedEngine{name: eng.Name(), files: files})
		}
	}
	if len(list) == 0 {
		return "", nil, false
	}
	return hex.EncodeToString(h.Sum(nil)), list, true
}

// external: Persistent volume mounts (K8s PVC / systemd bind mount) mask /home/agent/.cache baked into the image.
func seedT3CompileCache(home, seedDir string) {
	dstRoot := filepath.Join(home, ".cache", "t3code", "compile-cache")
	markerPath := filepath.Join(dstRoot, compileCacheSeedMarker)
	var precomputedDigest string
	if rawDigest, err := os.ReadFile(filepath.Join(seedDir, compileCacheSeedDigestFile)); err == nil { //nolint:gosec // 只读镜像固定种子目录
		if d := strings.TrimSpace(string(rawDigest)); d != "" {
			precomputedDigest = d
			if rawMarker, merr := os.ReadFile(markerPath); merr == nil && strings.TrimSpace(string(rawMarker)) == d { //nolint:gosec // 固定家目录缓存标记路径
				if engineNames, ok := seedEngineDirs(seedDir); ok && allSeedEngineDirsPresent(dstRoot, engineNames) {
					return
				}
			}
		}
	}
	fp, engines, ok := t3CompileCacheSeedFingerprint(seedDir)
	if !ok {
		return
	}
	if precomputedDigest != "" {
		fp = precomputedDigest
	}
	if raw, err := os.ReadFile(markerPath); err == nil && strings.TrimSpace(string(raw)) == fp { //nolint:gosec // 固定家目录缓存标记路径
		engineNames := make([]string, len(engines))
		for i, eng := range engines {
			engineNames[i] = eng.name
		}
		if allSeedEngineDirsPresent(dstRoot, engineNames) {
			return
		}
	}
	complete := true
	for _, eng := range engines {
		srcEngine := filepath.Join(seedDir, eng.name)
		dstEngine := filepath.Join(dstRoot, eng.name)
		createdDir := false
		for _, name := range eng.files {
			dstFile := filepath.Join(dstEngine, name)
			if _, err := os.Lstat(dstFile); err == nil {
				continue
			}
			if !createdDir {
				if err := os.MkdirAll(dstEngine, 0o700); err != nil {
					complete = false
					break
				}
				createdDir = true
			}
			data, err := os.ReadFile(filepath.Join(srcEngine, name)) //nolint:gosec // 只读镜像固定种子目录
			if err != nil {
				complete = false
				continue
			}
			if err := writeAtomicFile(dstFile, data, 0o600); err != nil {
				complete = false
			}
		}
	}
	if complete {
		if err := os.MkdirAll(dstRoot, 0o700); err == nil {
			_ = writeAtomicFile(markerPath, []byte(fp), 0o600)
		}
	}
}

func commandError(path string, args []string, err error) error {
	command := filepath.Base(path)
	if len(args) > 0 {
		command += " " + args[0]
	}
	return fmt.Errorf("%s: %w", command, err)
}

const (
	settingsFileLockSuffix = ".lock"
	settingsFileLockWait   = 5 * time.Second
	settingsFileLockRetry  = 15 * time.Millisecond
)

func readOptionalFile(path string) ([]byte, bool, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // 路径已校验在 agent 家目录内
	if err == nil {
		return raw, true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	return nil, false, err
}

func acquireSettingsFileLock(dst string, timeout time.Duration) (func(), error) {
	lockPath := dst + settingsFileLockSuffix
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // 固定锁文件路径位于已校验的 agent 家目录内
	if err != nil {
		return nil, fmt.Errorf("acquire lock %q: %w", lockPath, err)
	}
	deadline := time.Now().Add(timeout)
	for {
		flockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if flockErr == nil {
			var once sync.Once
			return func() {
				once.Do(func() {
					_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
					_ = f.Close()
				})
			}, nil
		}
		if errors.Is(flockErr, syscall.EINTR) {
			if !time.Now().Before(deadline) {
				_ = f.Close()
				return nil, fmt.Errorf("timed out waiting for lock %q", lockPath)
			}
			continue
		}
		if !errors.Is(flockErr, syscall.EWOULDBLOCK) && !errors.Is(flockErr, syscall.EAGAIN) {
			_ = f.Close()
			return nil, fmt.Errorf("acquire lock %q: %w", lockPath, flockErr)
		}
		if !time.Now().Before(deadline) {
			_ = f.Close()
			return nil, fmt.Errorf("timed out waiting for lock %q", lockPath)
		}
		time.Sleep(settingsFileLockRetry)
	}
}

func mergeAndWriteJSONFile(dst, cleanPath string, f File, mode os.FileMode) error {
	if cleanPath == T3SettingsFile {
		unlock, err := acquireSettingsFileLock(dst, settingsFileLockWait)
		if err != nil {
			return err
		}
		defer unlock()
	}
	patch := []byte(f.Content)
	existing, existed, err := readOptionalFile(dst)
	if err != nil {
		return fmt.Errorf("read existing %q: %w", f.Path, err)
	}
	content, err := mergeJSONBytes(existing, existed, patch)
	if err != nil {
		return fmt.Errorf("merge %q: %w", f.Path, err)
	}
	if cleanPath == T3SettingsFile {
		content, err = preserveProviderUserSettings(existing, content)
		if err != nil {
			return fmt.Errorf("preserve provider usage access in %q: %w", f.Path, err)
		}
		content, err = applyPlatformSettingsDefaults(content)
		if err != nil {
			return fmt.Errorf("apply platform defaults in %q: %w", f.Path, err)
		}
	}
	if len(f.ModelLists) > 0 {
		content, err = normalizeModelSelections(content, f.ModelLists)
		if err != nil {
			return fmt.Errorf("normalize model selections in %q: %w", f.Path, err)
		}
	}
	return writeAtomicFile(dst, content, mode)
}

func mergeJSONBytes(existing []byte, existed bool, patch []byte) ([]byte, error) {
	merged := map[string]json.RawMessage{}
	if existed {
		if err := unmarshalLenientJSON(existing, &merged); err != nil {
			return nil, fmt.Errorf("existing file is not a JSON object: %w", err)
		}
		if merged == nil {
			return nil, errors.New("existing file is not a JSON object")
		}
	}
	var updates map[string]json.RawMessage
	if err := json.Unmarshal(patch, &updates); err != nil {
		return nil, fmt.Errorf("patch is not a JSON object: %w", err)
	}
	if updates == nil {
		return nil, errors.New("patch is not a JSON object")
	}
	for key, value := range updates {
		merged[key] = value
	}
	return json.MarshalIndent(merged, "", "  ")
}

func (a *AgentExec) PackVolumes(ctx context.Context, w io.Writer, format int) error {
	return a.stream(ctx, "snapshot-pack", format, nil, w)
}

func (a *AgentExec) UnpackVolumes(ctx context.Context, r io.Reader, format int) error {
	return a.stream(ctx, "snapshot-unpack", format, r, nil)
}

func (a *AgentExec) SanitizeCrossInstanceSecrets(ctx context.Context) error {
	_, err := a.run(ctx, nil, a.Self, "sanitize-cross-instance-secrets")
	return err
}

func (a *AgentExec) stream(ctx context.Context, sub string, format int, stdin io.Reader, stdout io.Writer) error {
	args := []string{sub}
	if format == snapshotFormatRaw {
		args = append(args, "--raw")
	}
	if stdin != nil {
		args = append(args, "--framed")
	}
	cmd := exec.CommandContext(ctx, a.Self, args...) //nolint:gosec // 固定子命令与参数
	cmd.Env = a.baseEnv()
	cmd.Dir = a.Home
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: a.UID, Gid: a.GID, Groups: []uint32{}}}
	cmd.Stdout = stdout
	cmd.Stderr = io.Discard
	var err error
	if stdin != nil {
		err = runFramedInput(cmd, stdin)
	} else {
		err = cmd.Run()
	}
	if err != nil {
		return fmt.Errorf("og-init %s: %w", sub, err)
	}
	return nil
}

// external: Go os/exec stdin pipes close silently on upstream read errors without returning the reader error.
// 会让 snapshot-unpack 误以为正常 EOF 而提交未认证的恢复数据。
func runFramedInput(cmd *exec.Cmd, r io.Reader) error {
	w, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		_ = w.Close()
		return err
	}
	fw := FrameWriter{W: w}
	_, streamErr := io.Copy(fw, r)
	if streamErr == nil {
		streamErr = fw.Close()
	}
	closeErr := w.Close()
	return errors.Join(streamErr, closeErr, cmd.Wait())
}
