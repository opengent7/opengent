package runtimeagent

import (
	"bufio"
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func buildSyntheticProcRoot(tb testing.TB, totalPIDs int, longStatus bool) string {
	tb.Helper()
	root := tb.TempDir()
	const pts = 34816
	padding := ""
	if longStatus {
		padding = strings.Repeat("VmData:\t    1024 kB\n", 260)
	}
	writeEntry := func(pid int, comm string, state byte, ppid, uid, pgrp, tty, tpgid int) {
		pidStr := strconv.Itoa(pid)
		dir := filepath.Join(root, pidStr)
		if err := os.Mkdir(dir, 0o750); err != nil {
			tb.Fatal(err)
		}
		stat := fmt.Sprintf("%d (%s) %c %d %d %d %d %d 4194304 0 0 0 0 12 3 0 0 20 0 1 0 123456 0 0 0 0 0 0 0 0 0 0 0 0 0 0 17 0 0 0 0 0 0\n",
			pid, comm, state, ppid, pgrp, ppid, tty, tpgid)
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o600); err != nil {
			tb.Fatal(err)
		}
		status := fmt.Sprintf("Name:\t%s\nState:\t%c (sleeping)\nTgid:\t%d\nPid:\t%d\nPPid:\t%d\n%sUid:\t%d\t%d\t%d\t%d\nGid:\t%d\t%d\t%d\t%d\n",
			comm, state, pid, pid, ppid, padding, uid, uid, uid, uid, uid, uid, uid, uid)
		if err := os.WriteFile(filepath.Join(dir, "status"), []byte(status), 0o600); err != nil {
			tb.Fatal(err)
		}
	}

	writeEntry(1, "og-init", 'S', 0, 0, 1, 0, -1)
	writeEntry(2, "t3", 'S', 1, 10001, 2, 0, -1)
	writeEntry(3, "bash", 'S', 1, 10001, 3, pts, 3)

	comms := []string{
		"Web Content (1)",
		"worker (pool (2))",
		"python3",
		"dbus-daemon",
		"kworker/u8:1",
		"gopls (main)",
	}
	for pid := 10; pid < 10+totalPIDs-3; pid++ {
		comm := comms[pid%len(comms)]
		uid := 0
		ppid := 1
		tty := 0
		tpgid := -1
		if pid%3 == 0 {
			uid = 10001
			ppid = 2
		}
		if pid%200 == 0 {
			uid = 10001
			ppid = 3
			tty = pts
			tpgid = pid
		}
		writeEntry(pid, comm, 'S', ppid, uid, pid, tty, tpgid)
	}
	for _, nonPID := range []string{"self", "thread-self", "cpuinfo", "meminfo", "loadavg", "uptime", "sys", "fs", "bus", "net"} {
		if err := os.Mkdir(filepath.Join(root, nonPID), 0o750); err != nil {
			tb.Fatal(err)
		}
	}
	return root
}

func BenchmarkPerf10WHTerminalProcesses_1000PIDs(b *testing.B) {
	b.Run("Normal", func(b *testing.B) {
		root := buildSyntheticProcRoot(b, 1000, false)
		r := &activityReader{procRoot: root, agentUID: 10001}
		if n, err := r.terminalProcesses(context.Background()); err != nil || n == 0 {
			b.Fatalf("warmup failed: n=%d err=%v", n, err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := r.terminalProcesses(context.Background()); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("LongStatusOver4KB", func(b *testing.B) {
		root := buildSyntheticProcRoot(b, 1000, true)
		r := &activityReader{procRoot: root, agentUID: 10001}
		if n, err := r.terminalProcesses(context.Background()); err != nil || n == 0 {
			b.Fatalf("warmup failed: n=%d err=%v", n, err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := r.terminalProcesses(context.Background()); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func refParseProcStat(raw []byte, pid int) (procInfo, bool) {
	s := string(raw)
	open, closing := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if open < 0 || closing < open {
		return procInfo{}, false
	}
	comm := s[open+1 : closing]
	f := strings.Fields(s[closing+1:])
	if len(f) < 6 {
		return procInfo{}, false
	}
	var state byte
	if len(f[0]) > 0 {
		state = f[0][0]
	}
	ppid, _ := strconv.Atoi(f[1])
	pgrp, _ := strconv.Atoi(f[2])
	ttyNr, _ := strconv.Atoi(f[4])
	tpgid, _ := strconv.Atoi(f[5])
	var cpuTicks uint64
	if len(f) >= 13 {
		u, _ := strconv.ParseUint(f[11], 10, 64)
		st, _ := strconv.ParseUint(f[12], 10, 64)
		cpuTicks = u + st
	}
	var startTime uint64
	if len(f) >= 20 {
		startTime, _ = strconv.ParseUint(f[19], 10, 64)
	}
	return procInfo{
		pid:       pid,
		comm:      comm,
		state:     state,
		ppid:      ppid,
		pgrp:      pgrp,
		ttyNr:     ttyNr,
		tpgid:     tpgid,
		cpuTicks:  cpuTicks,
		startTime: startTime,
	}, true
}

func refParseProcUID(raw []byte) int {
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), "Uid:"); ok {
			if fields := strings.Fields(rest); len(fields) > 0 {
				uid, err := strconv.Atoi(fields[0])
				if err == nil {
					return uid
				}
			}
		}
	}
	return -1
}

func TestProcStatAndUIDParserParity(t *testing.T) {
	t.Parallel()
	statCases := []struct {
		name string
		raw  string
	}{
		{"simple", "100 (bash) S 1 100 100 34816 100 4194304 0 0 0 0 11 22 0 0 20 0 1 0 98765 0\n"},
		{"comm_spaces", "101 (Web Content) R 1 101 101 0 -1 0 0 0 0 0 5 7 0 0 0 0 0 0 555\n"},
		{"comm_nested_parens", "102 (Web Content (1) (gpu)) S 2 102 2 0 -1 0 0 0 0 0 100 200 0 0 0 0 0 0 99999\n"},
		{"comm_newline", "103 (weird\ncomm (x)) D 1 103 1 0 -1 0 0 0 0 0 1 2\n"},
		{"comm_empty", "104 () S 1 104 1 0 -1\n"},
		{"missing_parens", "105 bash S 1 105 1 0 -1\n"},
		{"reversed_parens", "106 )bash( S 1 106 1 0 -1\n"},
		{"too_few_fields", "107 (bash) S 1 107 1 0\n"},
		{"exactly_6_fields", "108 (bash) S 1 108 1 0 -1\n"},
		{"12_fields_no_stime", "109 (bash) S 1 109 1 0 -1 0 0 0 0 0 55\n"},
		{"13_fields_with_stime", "110 (bash) S 1 110 1 0 -1 0 0 0 0 0 55 45\n"},
		{"19_fields_no_starttime", "111 (bash) S 1 111 1 0 -1 0 0 0 0 0 1 2 3 4 5 6 7 8\n"},
		{"malformed_numbers", "112 (bash) S bad 112 1 0 -bad 0 0 0 0 0 bad 2 0 0 0 0 0 0 bad\n"},
		{"tabs_and_crlf", "113 (tab\tcomm)\tS\t1\t113\t1\t34816\t113\t0\t0\t0\t0\t0\t3\t4\t0\t0\t0\t0\t0\t0\t777\r\n"},
	}
	for _, tc := range statCases {
		t.Run("stat/"+tc.name, func(t *testing.T) {
			want, wantOK := refParseProcStat([]byte(tc.raw), 42)
			got, gotOK := parseProcStatCore([]byte(tc.raw), 42, true)
			if gotOK != wantOK {
				t.Fatalf("ok=%v want %v", gotOK, wantOK)
			}
			got.commFlags = 0
			if got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}

	uidCases := []struct {
		name string
		raw  string
	}{
		{"line1", "Uid:\t10001\t10001\t10001\t10001\nGid:\t10001\n"},
		{"middle", "Name:\tbash\nState:\tS\nUid:\t10001\t10001\t10001\t10001\nGid:\t10001\n"},
		{"root_uid_0", "Name:\tog-init\nUid:\t0\t0\t0\t0\n"},
		{"missing", "Name:\tbash\nGid:\t10001\n"},
		{"decoy_prefix", "MyUid:\t999\nXUid:\t888\n"},
		{"no_trailing_newline", "Name:\tbash\nUid:\t1234"},
		{"crlf", "Name:\tbash\r\nUid:\t4321\t4321\r\n"},
		{"invalid_then_valid", "Uid:\tnotanint\nUid:\t777\t777\n"},
		{"empty", ""},
		{"over_4096_bytes", "Name:\tbig\n" + strings.Repeat("VmData:\t1024 kB\n", 300) + "Uid:\t10001\t10001\t10001\t10001\n"},
	}
	for _, tc := range uidCases {
		t.Run("uid/"+tc.name, func(t *testing.T) {
			want := refParseProcUID([]byte(tc.raw))
			got := parseProcUIDBytes([]byte(tc.raw))
			if got != want {
				t.Fatalf("got %d, want %d", got, want)
			}
		})
	}

	t.Run("scratch_growth_and_vanished_and_non_dir_entries", func(t *testing.T) {
		root := t.TempDir()
		bigStatus := "Name:\tpython3\n" + strings.Repeat("CapInh:\t0000000000000000\n", 300) + "Uid:\t10001\t10001\t10001\t10001\n"
		if len(bigStatus) <= procScratchInitSize {
			t.Fatalf("expected status > %d bytes, got %d", procScratchInitSize, len(bigStatus))
		}
		p10 := filepath.Join(root, "10")
		if err := os.Mkdir(p10, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p10, "status"), []byte(bigStatus), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p10, "stat"), []byte("10 (python3 (bg)) R 1 10 10 0 -1 0 0 0 0 0 10 20 0 0 0 0 0 0 12345\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "999"), []byte("not-a-dir"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(root, "self"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(root, "-5"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(root, "20"), 0o750); err != nil {
			t.Fatal(err)
		}
		r := &activityReader{procRoot: root, agentUID: 10001}
		n, err := r.terminalProcesses(context.Background())
		if err != nil || n != 1 {
			t.Fatalf("terminalProcesses = (%d, %v), want (1, nil)", n, err)
		}
		if got := procUID(filepath.Join(root, "vanished")); got != -1 {
			t.Fatalf("vanished procUID = %d, want -1", got)
		}
		if _, ok := procStat(filepath.Join(root, "vanished"), 9999); ok {
			t.Fatal("vanished procStat unexpectedly succeeded")
		}
	})

	t.Run("numeric_parser_bounds", func(t *testing.T) {
		if v, ok := parseASCIIInt([]byte(strconv.Itoa(math.MaxInt))); !ok || v != math.MaxInt {
			t.Fatalf("MaxInt = (%d, %v)", v, ok)
		}
		if v, ok := parseASCIIInt([]byte(strconv.Itoa(math.MinInt))); !ok || v != math.MinInt {
			t.Fatalf("MinInt = (%d, %v)", v, ok)
		}
		if _, ok := parseASCIIInt([]byte("99999999999999999999999")); ok {
			t.Fatal("expected overflow failure")
		}
		if v, ok := parseASCIIUint64([]byte(strconv.FormatUint(math.MaxUint64, 10))); !ok || v != math.MaxUint64 {
			t.Fatalf("MaxUint64 = (%d, %v)", v, ok)
		}
		if _, ok := parseASCIIUint64([]byte("18446744073709551616")); ok {
			t.Fatal("expected uint64 overflow failure")
		}
		for _, bad := range []string{"", "-1", "+1", "12a", "self", "99999999999"} {
			if _, ok := parseProcPID(bad); ok {
				t.Fatalf("parseProcPID(%q) unexpectedly succeeded", bad)
			}
		}
	})
}
