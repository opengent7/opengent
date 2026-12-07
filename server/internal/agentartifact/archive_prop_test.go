package agentartifact

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

type tarSpecEntry struct {
	name     string
	typeflag byte
	mode     int64
	body     []byte
	linkname string
}

func buildTarGz(t *testing.T, entries []tarSpecEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, e := range entries {
		hdr := &tar.Header{
			Name:     e.name,
			Typeflag: e.typeflag,
			Mode:     e.mode,
			Size:     int64(len(e.body)),
			Linkname: e.linkname,
			ModTime:  now,
			Format:   tar.FormatPAX,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header %q: %v", e.name, err)
		}
		if len(e.body) > 0 {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatalf("write tar body %q: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func validManifestJSON(t *testing.T, entry string) []byte {
	t.Helper()
	b, err := json.Marshal(Manifest{
		Format:   Format,
		Agent:    "codex",
		Version:  "1.2.3",
		Platform: "linux-x64",
		Entry:    entry,
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func assertOuterUntouched(t *testing.T, outerDir, canaryPath string, canaryData []byte) {
	t.Helper()
	entries, err := os.ReadDir(outerDir)
	if err != nil {
		t.Fatalf("readdir outer: %v", err)
	}
	for _, e := range entries {
		if e.Name() != "pkg" && e.Name() != "canary.txt" {
			t.Fatalf("archive extraction escaped target dir and created %q in outer dir", e.Name())
		}
	}
	gotCanary, err := os.ReadFile(canaryPath)
	if err != nil || !bytes.Equal(gotCanary, canaryData) {
		t.Fatalf("outer canary file tampered or missing: err=%v got=%q", err, gotCanary)
	}
}

func TestPropAgentArtifactAdversarialArchiveConfinement(t *testing.T) {
	proptest.Check(t, 120, func(t *testing.T, g *proptest.Gen) {
		outer := t.TempDir()
		target := filepath.Join(outer, "pkg")
		if err := os.Mkdir(target, 0o750); err != nil {
			t.Fatal(err)
		}
		canaryPath := filepath.Join(outer, "canary.txt")
		canaryData := []byte("CANARY_" + g.AlphaNum(8, 16))
		if err := os.WriteFile(canaryPath, canaryData, 0o600); err != nil {
			t.Fatal(err)
		}

		segA := "d" + strings.ToLower(g.AlphaNum(2, 5))
		segB := "s" + strings.ToLower(g.AlphaNum(2, 5))
		entryPath := "bin/run"
		baseEntries := []tarSpecEntry{
			{name: ManifestName, typeflag: tar.TypeReg, mode: 0o644, body: validManifestJSON(t, entryPath)},
			{name: entryPath, typeflag: tar.TypeReg, mode: 0o755, body: []byte("#!/bin/sh\necho ok\n")},
		}

		attackKind := g.Int(0, 7)
		var archive []byte
		switch attackKind {
		case 0:
			// Multi-hop symlink chain escape: a/b/s -> ../../a, t -> a/b/s/../..
			entries := append(baseEntries,
				tarSpecEntry{name: segA + "/" + segB + "/s", typeflag: tar.TypeSymlink, mode: 0o777, linkname: "../../" + segA},
				tarSpecEntry{name: "escape", typeflag: tar.TypeSymlink, mode: 0o777, linkname: segA + "/" + segB + "/s/../.."},
			)
			archive = buildTarGz(t, proptest.Shuffle(g, entries))
		case 1:
			// Direct parent traversal in file or symlink name.
			badName := proptest.OneOf(g, "../canary.txt", segA+"/../../canary.txt", "../../outside")
			entries := append(baseEntries,
				tarSpecEntry{name: badName, typeflag: tar.TypeReg, mode: 0o644, body: []byte("pwned")},
			)
			archive = buildTarGz(t, entries)
		case 2:
			// Absolute path in file name or symlink target.
			if g.Bool() {
				entries := append(baseEntries,
					tarSpecEntry{name: "/etc/passwd", typeflag: tar.TypeReg, mode: 0o644, body: []byte("pwned")},
				)
				archive = buildTarGz(t, entries)
			} else {
				entries := append(baseEntries,
					tarSpecEntry{name: segA + "/abs", typeflag: tar.TypeSymlink, mode: 0o777, linkname: canaryPath},
				)
				archive = buildTarGz(t, entries)
			}
		case 3:
			// Entry placed beneath a symlink directory.
			entries := append(baseEntries,
				tarSpecEntry{name: segA, typeflag: tar.TypeSymlink, mode: 0o777, linkname: segB},
				tarSpecEntry{name: segA + "/nested.txt", typeflag: tar.TypeReg, mode: 0o644, body: []byte("under-link")},
			)
			archive = buildTarGz(t, proptest.Shuffle(g, entries))
		case 4:
			// Symlink cycle of length 2..5.
			cycleLen := g.Int(2, 5)
			entries := append([]tarSpecEntry(nil), baseEntries...)
			for i := range cycleLen {
				cur := fmtLinkName(segA, i)
				next := fmtLinkName(segA, (i+1)%cycleLen)
				entries = append(entries, tarSpecEntry{
					name: cur, typeflag: tar.TypeSymlink, mode: 0o777, linkname: next,
				})
			}
			archive = buildTarGz(t, proptest.Shuffle(g, entries))
		case 5:
			// Over-deep symlink chain (> maxLinkHops = 40).
			entries := append([]tarSpecEntry(nil), baseEntries...)
			chainLen := maxLinkHops + g.Int(2, 10)
			for i := range chainLen {
				cur := fmtLinkName(segB, i)
				next := fmtLinkName(segB, i+1)
				entries = append(entries, tarSpecEntry{
					name: cur, typeflag: tar.TypeSymlink, mode: 0o777, linkname: next,
				})
			}
			archive = buildTarGz(t, entries)
		case 6:
			// Unsupported entry type (hardlink / FIFO).
			tf := proptest.OneOf(g, byte(tar.TypeLink), byte(tar.TypeFifo))
			entries := append(baseEntries,
				tarSpecEntry{name: segA + "/bad", typeflag: tf, mode: 0o644, linkname: entryPath},
			)
			archive = buildTarGz(t, entries)
		case 7:
			// Zip archive (wrong format / disguised container) must fail cleanly without creating files outside target.
			var zbuf bytes.Buffer
			zw := zip.NewWriter(&zbuf)
			fw, err := zw.Create("../canary.txt")
			if err != nil {
				t.Fatal(err)
			}
			_, _ = fw.Write([]byte("zip-escape"))
			_ = zw.Close()
			archive = zbuf.Bytes()
		}

		// Both Inspect and Extract must reject every adversarial archive.
		if _, err := Inspect(bytes.NewReader(archive)); err == nil {
			t.Fatalf("Inspect accepted adversarial archive (kind=%d)", attackKind)
		}
		if _, err := Extract(bytes.NewReader(archive), target); err == nil {
			t.Fatalf("Extract accepted adversarial archive (kind=%d)", attackKind)
		}
		assertOuterUntouched(t, outer, canaryPath, canaryData)
	})
}

func fmtLinkName(prefix string, i int) string {
	return prefix + "_l_" + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26))
}

func TestPropAgentArtifactValidArchiveRoundTripAndConfinement(t *testing.T) {
	proptest.Check(t, 80, func(t *testing.T, g *proptest.Gen) {
		outer := t.TempDir()
		target := filepath.Join(outer, "pkg")
		if err := os.Mkdir(target, 0o750); err != nil {
			t.Fatal(err)
		}
		canaryPath := filepath.Join(outer, "canary.txt")
		canaryData := []byte("SAFE_CANARY")
		if err := os.WriteFile(canaryPath, canaryData, 0o600); err != nil {
			t.Fatal(err)
		}

		entryPath := "bin/agent-" + strings.ToLower(g.AlphaNum(2, 6))
		entryBody := []byte("#!/bin/sh\necho " + g.AlphaNum(4, 16) + "\n")
		wantFiles := map[string][]byte{
			ManifestName: validManifestJSON(t, entryPath),
			entryPath:    entryBody,
		}
		entries := []tarSpecEntry{
			{name: ManifestName, typeflag: tar.TypeReg, mode: 0o644, body: wantFiles[ManifestName]},
			{name: entryPath, typeflag: tar.TypeReg, mode: 0o755, body: entryBody},
		}

		// Add random valid regular files in nested dirs.
		usedPaths := map[string]bool{ManifestName: true, entryPath: true, EntryLink: true}
		nFiles := g.Int(1, 6)
		var filePaths []string
		for range nFiles {
			dir := "lib/" + strings.ToLower(g.AlphaNum(2, 5))
			name := dir + "/" + strings.ToLower(g.AlphaNum(2, 8)) + ".js"
			if usedPaths[name] {
				continue
			}
			usedPaths[name] = true
			body := g.Bytes(0, 256)
			mode := int64(0o644)
			if g.Bool() {
				mode = 0o755
			}
			wantFiles[name] = body
			filePaths = append(filePaths, name)
			entries = append(entries, tarSpecEntry{name: name, typeflag: tar.TypeReg, mode: mode, body: body})
		}

		// Add 1..2 valid internal relative symlinks pointing to existing files.
		wantLinks := map[string]string{}
		for i := range g.Int(1, 2) {
			if len(filePaths) == 0 {
				break
			}
			dst := filePaths[g.Int(0, len(filePaths)-1)]
			linkPath := "links/ref" + string(rune('0'+i))
			if usedPaths[linkPath] {
				continue
			}
			usedPaths[linkPath] = true
			relTarget, err := filepath.Rel(path.Dir(linkPath), dst)
			if err != nil {
				t.Fatal(err)
			}
			relTarget = filepath.ToSlash(relTarget)
			wantLinks[linkPath] = relTarget
			entries = append(entries, tarSpecEntry{name: linkPath, typeflag: tar.TypeSymlink, mode: 0o777, linkname: relTarget})
		}

		archive := buildTarGz(t, proptest.Shuffle(g, entries))

		inspected, err := Inspect(bytes.NewReader(archive))
		if err != nil {
			t.Fatalf("Inspect rejected valid archive: %v", err)
		}
		extracted, err := Extract(bytes.NewReader(archive), target)
		if err != nil {
			t.Fatalf("Extract rejected valid archive: %v", err)
		}
		if inspected.Entry != entryPath || extracted.Entry != entryPath {
			t.Fatalf("manifest entry mismatch: inspected=%q extracted=%q want=%q", inspected.Entry, extracted.Entry, entryPath)
		}

		// Verify all files round-tripped intact.
		for rel, wantBody := range wantFiles {
			gotBody, err := os.ReadFile(filepath.Join(target, filepath.FromSlash(rel)))
			if err != nil {
				t.Fatalf("missing extracted file %q: %v", rel, err)
			}
			if !bytes.Equal(gotBody, wantBody) {
				t.Fatalf("extracted file %q content mismatch", rel)
			}
		}

		// Verify EntryLink and every symlink resolves strictly inside target.
		realTarget, err := filepath.EvalSymlinks(target)
		if err != nil {
			t.Fatal(err)
		}
		gotEntryLink, err := os.Readlink(filepath.Join(target, EntryLink))
		if err != nil || gotEntryLink != entryPath {
			t.Fatalf("EntryLink = %q (err=%v), want %q", gotEntryLink, err, entryPath)
		}
		for lp, wantTarget := range wantLinks {
			full := filepath.Join(target, filepath.FromSlash(lp))
			gotLink, err := os.Readlink(full)
			if err != nil || gotLink != wantTarget {
				t.Fatalf("symlink %q = %q (err=%v), want %q", lp, gotLink, err, wantTarget)
			}
			resolved, err := filepath.EvalSymlinks(full)
			if err != nil {
				t.Fatalf("eval symlink %q: %v", lp, err)
			}
			if resolved != realTarget && !strings.HasPrefix(resolved, realTarget+string(filepath.Separator)) {
				t.Fatalf("symlink %q escaped target dir: resolved=%q target=%q", lp, resolved, realTarget)
			}
		}
		assertOuterUntouched(t, outer, canaryPath, canaryData)
	})
}
