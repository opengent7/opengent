package oginit

import (
	"fmt"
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

func validateTmpfsMount(dir string, m tmpfsMountState) error {
	if m.fsType != tmpfsMagic && m.fsType != ramfsMagic {
		return fmt.Errorf("ephemeral directory %s is not mounted on tmpfs/ramfs (fs magic 0x%x)", dir, m.fsType)
	}
	if m.mountInfoFound && m.mountInfoFSType != "tmpfs" && m.mountInfoFSType != "ramfs" {
		return fmt.Errorf("ephemeral directory %s deepest mountpoint %s has non-tmpfs filesystem %q", dir, m.mountInfoMountPoint, m.mountInfoFSType)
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
	if m.sizeBytes == 0 || m.sizeBytes > maxK8sEphemeralBytes {
		return fmt.Errorf("ephemeral k8s emptyDir tmpfs %s size %d exceeds bounded limit %d", dir, m.sizeBytes, maxK8sEphemeralBytes)
	}
	return nil
}

func parseProcStatusSecurity(raw string) (noNewPrivs bool, capBnd uint64, capBndKnown bool) {
	for line := range strings.SplitSeq(raw, "\n") {
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		val = strings.TrimSpace(val)
		switch strings.TrimSpace(key) {
		case "NoNewPrivs":
			noNewPrivs = val == "1"
		case "CapBnd":
			if parsed, err := strconv.ParseUint(val, 16, 64); err == nil {
				capBnd = parsed
				capBndKnown = true
			}
		}
	}
	return noNewPrivs, capBnd, capBndKnown
}

func parseMountInfo(raw, targetDir string) mountInfoEntry {
	cleanTarget := filepath.Clean(targetDir)
	bestLen := -1
	var best mountInfoEntry
	for line := range strings.SplitSeq(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		sep := -1
		for i := 6; i < len(fields); i++ {
			if fields[i] == "-" {
				sep = i
				break
			}
		}
		fsType := ""
		if sep >= 6 && sep+1 < len(fields) {
			fsType = fields[sep+1]
		}
		mountPoint := unescapeMountInfoField(fields[4])
		cleanMP := filepath.Clean(mountPoint)
		if cleanTarget != cleanMP && !strings.HasPrefix(cleanTarget, strings.TrimSuffix(cleanMP, "/")+"/") {
			continue
		}
		if len(cleanMP) < bestLen {
			continue
		}
		bestLen = len(cleanMP)
		var flags uint64
		for opt := range strings.SplitSeq(fields[5], ",") {
			switch opt {
			case "noexec":
				flags |= stNoExec
			case "nosuid":
				flags |= stNoSuid
			case "nodev":
				flags |= stNoDev
			}
		}
		best = mountInfoEntry{
			mountPoint: cleanMP,
			fsType:     fsType,
			flags:      flags,
			found:      true,
		}
	}
	return best
}

func parseMountInfoFlags(raw, targetDir string) (flags uint64, found bool) {
	entry := parseMountInfo(raw, targetDir)
	return entry.flags, entry.found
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
