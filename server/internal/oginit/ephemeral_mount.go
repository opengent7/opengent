package oginit

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	tmpfsMagic = 0x01021994
	ramfsMagic = 0x858458f6

	stNoSuid = 0x2
	stNoDev  = 0x4
	stNoExec = 0x8
	stValid  = 0x20

	capSysAdminBit       = 21
	capMknodBit          = 27
	maxK8sEphemeralBytes = 16 << 20

	defaultProcMountInfoPath = "/proc/self/mountinfo"
	defaultProcStatusPath    = "/proc/self/status"
)

type tmpfsMountState struct {
	fsType              int64
	flags               uint64
	flagsValid          bool
	sizeBytes           uint64
	noNewPrivs          bool
	capBnd              uint64
	capBndKnown         bool
	allowK8sEmptyDir    bool
	mountInfoFound      bool
	mountInfoFSType     string
	mountInfoMountPoint string
}

type mountInfoEntry struct {
	mountPoint string
	fsType     string
	flags      uint64
	found      bool
}

type tmpfsProcSnapshot struct {
	mountInfoPath   string
	procStatusPath  string
	onMountInfoRead func()
	onStatusRead    func()

	mountInfoLoaded bool
	rawMountInfo    []byte
	mountInfoOK     bool

	statusLoaded bool
	noNewPrivs   bool
	capBnd       uint64
	capBndKnown  bool
}

func (s *tmpfsProcSnapshot) lookupMountInfo(targetDir string) mountInfoEntry {
	if !s.mountInfoLoaded {
		s.mountInfoLoaded = true
		p := s.mountInfoPath
		if p == "" {
			p = defaultProcMountInfoPath
		}
		raw, err := os.ReadFile(p) //nolint:gosec // /proc/self/mountinfo or test fixture path
		if err == nil {
			s.rawMountInfo = raw
			s.mountInfoOK = true
			if s.onMountInfoRead != nil {
				s.onMountInfoRead()
			}
		}
	}
	if !s.mountInfoOK {
		return mountInfoEntry{}
	}
	return parseMountInfoBytes(s.rawMountInfo, targetDir)
}

func (s *tmpfsProcSnapshot) procStatusSecurity() (noNewPrivs bool, capBnd uint64, capBndKnown bool) {
	if !s.statusLoaded {
		s.statusLoaded = true
		p := s.procStatusPath
		if p == "" {
			p = defaultProcStatusPath
		}
		raw, err := os.ReadFile(p) //nolint:gosec // /proc/self/status or test fixture path
		if err == nil {
			if s.onStatusRead != nil {
				s.onStatusRead()
			}
			s.noNewPrivs, s.capBnd, s.capBndKnown = parseProcStatusSecurityBytes(raw)
		}
	}
	return s.noNewPrivs, s.capBnd, s.capBndKnown
}

func verifyTmpfsMountWithSnapshot(dir string, fsType int64, flags uint64, flagsValid bool, sizeBytes uint64, allowK8sEmptyDir bool, snap *tmpfsProcSnapshot) error {
	if snap == nil {
		snap = &tmpfsProcSnapshot{}
	}
	mi := snap.lookupMountInfo(dir)
	if !flagsValid && mi.found {
		flags = mi.flags
		flagsValid = true
	} else if flagsValid && mi.found {
		flags &= mi.flags | ^uint64(stNoExec|stNoSuid|stNoDev)
	}
	var noNewPrivs, capBndKnown bool
	var capBnd uint64
	const requiredFlags = uint64(stNoExec | stNoSuid | stNoDev)
	if allowK8sEmptyDir && (!flagsValid || flags&requiredFlags != requiredFlags) {
		noNewPrivs, capBnd, capBndKnown = snap.procStatusSecurity()
	}
	return validateTmpfsMount(dir, tmpfsMountState{
		fsType:              fsType,
		flags:               flags,
		flagsValid:          flagsValid,
		sizeBytes:           sizeBytes,
		noNewPrivs:          noNewPrivs,
		capBnd:              capBnd,
		capBndKnown:         capBndKnown,
		allowK8sEmptyDir:    allowK8sEmptyDir,
		mountInfoFound:      mi.found,
		mountInfoFSType:     mi.fsType,
		mountInfoMountPoint: mi.mountPoint,
	})
}

func validateTmpfsMount(dir string, m tmpfsMountState) error {
	if m.fsType != tmpfsMagic && m.fsType != ramfsMagic {
		return fmt.Errorf("ephemeral directory %s is not mounted on tmpfs/ramfs (fs magic 0x%x)", dir, m.fsType)
	}
	if m.mountInfoFound && m.mountInfoFSType != "tmpfs" && m.mountInfoFSType != "ramfs" {
		return fmt.Errorf("ephemeral directory %s deepest mountpoint %s has non-tmpfs filesystem %q", dir, m.mountInfoMountPoint, m.mountInfoFSType)
	}
	if m.sizeBytes == 0 || m.sizeBytes > maxK8sEphemeralBytes {
		return fmt.Errorf("ephemeral tmpfs %s size %d exceeds bounded limit %d", dir, m.sizeBytes, maxK8sEphemeralBytes)
	}
	var missing []string
	if !m.flagsValid || m.flags&stNoExec == 0 {
		missing = append(missing, "noexec")
	}
	if !m.flagsValid || m.flags&stNoSuid == 0 {
		missing = append(missing, "nosuid")
	}
	if !m.flagsValid || m.flags&stNoDev == 0 {
		missing = append(missing, "nodev")
	}
	if len(missing) == 0 {
		return nil
	}
	if !m.allowK8sEmptyDir {
		return fmt.Errorf("ephemeral tmpfs %s missing required mount flags: %s", dir, strings.Join(missing, ","))
	}
	if !m.noNewPrivs {
		return fmt.Errorf("ephemeral k8s emptyDir tmpfs %s missing mount flags (%s) and NoNewPrivs is not enabled", dir, strings.Join(missing, ","))
	}
	if !m.capBndKnown {
		return fmt.Errorf("ephemeral k8s emptyDir tmpfs %s missing mount flags (%s) and CapBnd could not be verified", dir, strings.Join(missing, ","))
	}
	if m.capBnd&(1<<capMknodBit) != 0 {
		return fmt.Errorf("ephemeral k8s emptyDir tmpfs %s missing nodev while CAP_MKNOD is still in CapBnd", dir)
	}
	if m.capBnd&(1<<capSysAdminBit) != 0 {
		return fmt.Errorf("ephemeral k8s emptyDir tmpfs %s missing noexec while CAP_SYS_ADMIN is still in CapBnd", dir)
	}
	return nil
}

func parseASCIIHexUint64(b []byte) (uint64, bool) {
	if len(b) == 0 || len(b) > 16 {
		return 0, false
	}
	var v uint64
	for i := 0; i < len(b); i++ {
		c := b[i]
		var d uint64
		switch {
		case c >= '0' && c <= '9':
			d = uint64(c - '0')
		case c >= 'a' && c <= 'f':
			d = uint64(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = uint64(c-'A') + 10
		default:
			return 0, false
		}
		v = (v << 4) | d
	}
	return v, true
}

func parseProcStatusSecurity(raw string) (noNewPrivs bool, capBnd uint64, capBndKnown bool) {
	return parseProcStatusSecurityBytes([]byte(raw))
}

func parseProcStatusSecurityBytes(raw []byte) (noNewPrivs bool, capBnd uint64, capBndKnown bool) {
	rem := raw
	for len(rem) > 0 {
		var line []byte
		if nl := bytes.IndexByte(rem, '\n'); nl >= 0 {
			line = rem[:nl]
			rem = rem[nl+1:]
		} else {
			line = rem
			rem = nil
		}
		colon := bytes.IndexByte(line, ':')
		if colon < 0 {
			continue
		}
		key := bytes.TrimSpace(line[:colon])
		switch string(key) {
		case "NoNewPrivs":
			val := bytes.TrimSpace(line[colon+1:])
			noNewPrivs = len(val) == 1 && val[0] == '1'
		case "CapBnd":
			val := bytes.TrimSpace(line[colon+1:])
			if parsed, ok := parseASCIIHexUint64(val); ok {
				capBnd = parsed
				capBndKnown = true
			}
		}
	}
	return noNewPrivs, capBnd, capBndKnown
}

func isMountSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\v' || b == '\f'
}

func nextMountField(line []byte, i int) (tok []byte, next int, ok bool) {
	n := len(line)
	for i < n && isMountSpace(line[i]) {
		i++
	}
	if i >= n {
		return nil, i, false
	}
	start := i
	for i < n && !isMountSpace(line[i]) {
		i++
	}
	return line[start:i], i, true
}

func isCleanAbsMountPath(b []byte) bool {
	if len(b) == 0 || b[0] != '/' {
		return false
	}
	if len(b) == 1 {
		return true
	}
	if b[len(b)-1] == '/' {
		return false
	}
	for i := 0; i < len(b); i++ {
		if b[i] == '\\' {
			return false
		}
		if b[i] == '/' {
			if i+1 < len(b) && b[i+1] == '/' {
				return false
			}
			if i+1 < len(b) && b[i+1] == '.' {
				if i+2 == len(b) || b[i+2] == '/' {
					return false
				}
				if b[i+2] == '.' && (i+3 == len(b) || b[i+3] == '/') {
					return false
				}
			}
		}
	}
	return true
}

func mountPathMatchesTargetBytes(cleanMP []byte, cleanTarget string) bool {
	if len(cleanMP) == len(cleanTarget) {
		return string(cleanMP) == cleanTarget
	}
	if len(cleanMP) == 1 && cleanMP[0] == '/' {
		return len(cleanTarget) > 0 && cleanTarget[0] == '/'
	}
	return len(cleanMP) < len(cleanTarget) &&
		cleanTarget[len(cleanMP)] == '/' &&
		cleanTarget[:len(cleanMP)] == string(cleanMP)
}

func parseMountInfoFlagsBytes(opts []byte) uint64 {
	var flags uint64
	rem := opts
	for len(rem) > 0 {
		var opt []byte
		if comma := bytes.IndexByte(rem, ','); comma >= 0 {
			opt = rem[:comma]
			rem = rem[comma+1:]
		} else {
			opt = rem
			rem = nil
		}
		switch string(opt) {
		case "noexec":
			flags |= stNoExec
		case "nosuid":
			flags |= stNoSuid
		case "nodev":
			flags |= stNoDev
		}
	}
	return flags
}

func parseMountInfo(raw, targetDir string) mountInfoEntry {
	return parseMountInfoBytes([]byte(raw), targetDir)
}

func parseMountInfoBytes(raw []byte, targetDir string) mountInfoEntry {
	cleanTarget := filepath.Clean(targetDir)
	bestLen := -1
	var best mountInfoEntry
	rem := raw
	for len(rem) > 0 {
		var line []byte
		if nl := bytes.IndexByte(rem, '\n'); nl >= 0 {
			line = rem[:nl]
			rem = rem[nl+1:]
		} else {
			line = rem
			rem = nil
		}
		pos := 0
		var ok bool
		for range 4 {
			_, pos, ok = nextMountField(line, pos)
			if !ok {
				break
			}
		}
		if !ok {
			continue
		}
		mpField, pos, ok := nextMountField(line, pos)
		if !ok {
			continue
		}
		optField, pos, ok := nextMountField(line, pos)
		if !ok {
			continue
		}
		var cleanMP string
		if isCleanAbsMountPath(mpField) {
			if len(mpField) < bestLen || !mountPathMatchesTargetBytes(mpField, cleanTarget) {
				continue
			}
			cleanMP = string(mpField)
		} else {
			cleanMP = filepath.Clean(unescapeMountInfoField(string(mpField)))
			if len(cleanMP) < bestLen {
				continue
			}
			if cleanTarget != cleanMP && !strings.HasPrefix(cleanTarget, strings.TrimSuffix(cleanMP, "/")+"/") {
				continue
			}
		}
		fsType := ""
		for {
			tok, nextPos, has := nextMountField(line, pos)
			if !has {
				break
			}
			pos = nextPos
			if len(tok) == 1 && tok[0] == '-' {
				if fsTok, _, hasFS := nextMountField(line, pos); hasFS {
					fsType = string(fsTok)
				}
				break
			}
		}
		bestLen = len(cleanMP)
		best = mountInfoEntry{
			mountPoint: cleanMP,
			fsType:     fsType,
			flags:      parseMountInfoFlagsBytes(optField),
			found:      true,
		}
	}
	return best
}

func unescapeMountInfoField(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
