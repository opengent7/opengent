package snapshot

import (
	"bytes"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func buildWorkspaceTarFixture(b *testing.B, numDirs, numFiles int) []byte {
	b.Helper()
	base := b.TempDir()
	home := filepath.Join(base, "home")
	ws := filepath.Join(base, "workspace")
	if err := os.MkdirAll(home, 0o700); err != nil {
		b.Fatal(err)
	}
	if err := os.MkdirAll(ws, 0o700); err != nil {
		b.Fatal(err)
	}
	dirs := make([]string, 0, numDirs)
	for i := range numDirs {
		parent := ws
		if i%5 == 0 {
			parent = home
		}
		d := filepath.Join(parent, fmt.Sprintf("pkg-%02d", i/10), fmt.Sprintf("sub-%03d", i))
		if err := os.MkdirAll(d, 0o700); err != nil {
			b.Fatal(err)
		}
		dirs = append(dirs, d)
	}
	payload := bytes.Repeat([]byte("package sample\nfunc Hello() string { return \"world\" }\n"), 16)
	for i := range numFiles {
		dir := dirs[i%len(dirs)]
		p := filepath.Join(dir, fmt.Sprintf("file-%04d.go", i))
		if err := os.WriteFile(p, payload, 0o600); err != nil {
			b.Fatal(err)
		}
	}
	var buf bytes.Buffer
	if err := PackTar(&buf, Roots{"home": home, "workspace": ws}); err != nil {
		b.Fatal(err)
	}
	return buf.Bytes()
}

func realisticWorkspaceBytes(size int, seed uint64) []byte {
	r := mrand.New(mrand.NewPCG(seed, seed^0x9e3779b97f4a7c15)) //nolint:gosec // benchmark fixture
	out := make([]byte, size)
	const block = 4096
	for off := 0; off < size; off += block {
		end := min(off+block, size)
		if (off/block)%3 == 0 {
			for i := off; i < end; i++ {
				out[i] = byte(r.Uint32()) //nolint:gosec // low byte
			}
		} else {
			pattern := fmt.Sprintf("file_%08d_line_content_with_some_entropy_%016x\n", off/block, r.Uint64())
			for i := off; i < end; {
				i += copy(out[i:end], pattern)
			}
		}
	}
	return out
}

type syncMemPacks struct {
	mu    sync.RWMutex
	data  map[string][]byte
	delay time.Duration
}

func (m *syncMemPacks) put(names []string) func(int, []byte) error {
	return func(i int, b []byte) error {
		if m.delay > 0 {
			time.Sleep(m.delay)
		}
		cp := append([]byte(nil), b...)
		m.mu.Lock()
		m.data[names[i]] = cp
		m.mu.Unlock()
		return nil
	}
}

func (m *syncMemPacks) fetch(pack string, off, n int64) (io.ReadCloser, error) {
	if m.delay > 0 {
		time.Sleep(m.delay)
	}
	m.mu.RLock()
	b, ok := m.data[pack]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("pack %s missing", pack)
	}
	return io.NopCloser(bytes.NewReader(b[off : off+n])), nil
}

func BenchmarkRestoreStaged2000Files200Dirs(b *testing.B) {
	archive := buildWorkspaceTarFixture(b, 200, 2000)
	b.ReportAllocs()
	b.SetBytes(int64(len(archive)))
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		base := b.TempDir()
		dst := Roots{
			"home":      filepath.Join(base, "home"),
			"workspace": filepath.Join(base, "workspace"),
		}
		for _, dir := range dst {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				b.Fatal(err)
			}
		}
		b.StartTimer()
		if err := UnpackTar(bytes.NewReader(archive), dst); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRestoreStaged2000Files200Dirs_BulkSyncFS(b *testing.B) {
	archive := buildWorkspaceTarFixture(b, 200, 2000)
	policy := restoreSyncStrategy{
		bulkSync: true,
		syncFS:   func(int) error { return nil },
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(archive)))
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		base := b.TempDir()
		dst := Roots{
			"home":      filepath.Join(base, "home"),
			"workspace": filepath.Join(base, "workspace"),
		}
		for _, dir := range dst {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				b.Fatal(err)
			}
		}
		b.StartTimer()
		if err := restoreArchiveWithStrategy(bytes.NewReader(archive), dst, nil, policy); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRestoreStaged2000Files200Dirs_PrePopulatedReset(b *testing.B) {
	archive := buildWorkspaceTarFixture(b, 200, 2000)
	policy := restoreSyncStrategy{
		bulkSync: true,
		syncFS:   func(int) error { return nil },
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(archive)))
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		base := b.TempDir()
		dst := Roots{
			"home":      filepath.Join(base, "home"),
			"workspace": filepath.Join(base, "workspace"),
		}
		for _, dir := range dst {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				b.Fatal(err)
			}
		}
		if err := restoreArchiveWithStrategy(bytes.NewReader(archive), dst, nil, policy); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if err := restoreArchiveWithStrategy(bytes.NewReader(archive), dst, nil, policy); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRestoreStaged2000Files200Dirs_SyncFallback1ms(b *testing.B) {
	archive := buildWorkspaceTarFixture(b, 200, 2000)
	policy := restoreSyncStrategy{
		bulkSync: true,
		syncFS:   func(int) error { return errSyncFSUnsupported },
		syncFileFn: func(f *os.File) error {
			time.Sleep(time.Millisecond)
			return f.Close()
		},
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(archive)))
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		base := b.TempDir()
		dst := Roots{
			"home":      filepath.Join(base, "home"),
			"workspace": filepath.Join(base, "workspace"),
		}
		for _, dir := range dst {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				b.Fatal(err)
			}
		}
		b.StartTimer()
		if err := restoreArchiveWithStrategy(bytes.NewReader(archive), dst, nil, policy); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkV2Backup32MiB(b *testing.B) {
	key, err := NewKey()
	if err != nil {
		b.Fatal(err)
	}
	keys, err := DeriveKeys(key)
	if err != nil {
		b.Fatal(err)
	}
	data := realisticWorkspaceBytes(32<<20, 42)
	names := make([]string, 32)
	for i := range names {
		names[i] = fmt.Sprintf("pack-%05d", i)
	}

	for _, tc := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "CPUOnly", delay: 0},
		{name: "With20msUpload", delay: 20 * time.Millisecond},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			b.ResetTimer()
			for range b.N {
				packs := &syncMemPacks{data: map[string][]byte{}, delay: tc.delay}
				_, err := Backup(bytes.NewReader(data), BackupOptions{
					Keys:       keys,
					SnapshotID: "snp_bench",
					Packs:      names,
					PutPack:    packs.put(names),
					PackSize:   4 << 20,
				})
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkV2Restore32Spans(b *testing.B) {
	key, err := NewKey()
	if err != nil {
		b.Fatal(err)
	}
	keys, err := DeriveKeys(key)
	if err != nil {
		b.Fatal(err)
	}
	data := realisticWorkspaceBytes(32<<20, 99)
	names := make([]string, 64)
	for i := range names {
		names[i] = fmt.Sprintf("span-%05d", i)
	}
	packs := &syncMemPacks{data: map[string][]byte{}}
	res, err := Backup(bytes.NewReader(data), BackupOptions{
		Keys:       keys,
		SnapshotID: "snp_restore_bench",
		Packs:      names,
		PutPack:    packs.put(names),
		PackSize:   512 << 10,
		Chunker:    func(r io.Reader) *Chunker { return NewChunkerSizes(r, 512<<10, 1<<20, 2<<20) },
	})
	if err != nil {
		b.Fatal(err)
	}
	if len(res.NewPacks) < 16 {
		b.Fatalf("expected >= 16 spans, got %d", len(res.NewPacks))
	}

	for _, tc := range []struct {
		name  string
		delay time.Duration
	}{
		{name: "CPUOnly", delay: 0},
		{name: "With5msFetchRTT", delay: 5 * time.Millisecond},
	} {
		b.Run(tc.name, func(b *testing.B) {
			packs.delay = tc.delay
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			b.ResetTimer()
			for range b.N {
				if err := Restore(io.Discard, res.Index, keys, packs.fetch); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkV1CryptRoundTrip16MiB(b *testing.B) {
	key, err := NewKey()
	if err != nil {
		b.Fatal(err)
	}
	data := realisticWorkspaceBytes(16<<20, 7)
	var encrypted bytes.Buffer
	encrypted.Grow(len(data) + 4096)

	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for range b.N {
		encrypted.Reset()
		enc, err := NewEncrypter(&encrypted, key, "snp_v1_bench")
		if err != nil {
			b.Fatal(err)
		}
		if _, err := enc.Write(data); err != nil {
			b.Fatal(err)
		}
		if err := enc.Close(); err != nil {
			b.Fatal(err)
		}
		dec, err := NewDecrypter(bytes.NewReader(encrypted.Bytes()), key, "snp_v1_bench")
		if err != nil {
			b.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, dec); err != nil {
			b.Fatal(err)
		}
	}
}
