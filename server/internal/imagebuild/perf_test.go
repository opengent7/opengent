package imagebuild

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/opengent7/opengent/server/internal/domain"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func buildBenchBaseImage(tb testing.TB, fileCount, fileSize int) v1.Image {
	tb.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	writeFile := func(name string, content []byte) {
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len(content)),
		}); err != nil {
			tb.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			tb.Fatal(err)
		}
	}
	writeFile("etc/passwd", []byte("root:x:0:0:root:/root:/bin/bash\nagent:x:10001:10001::/home/agent:/bin/bash\nog-runtime:x:10002:10002::/nonexistent:/usr/sbin/nologin\n"))
	writeFile("etc/group", []byte("root:x:0:\nagent:x:10001:\nog-runtime:x:10002:\n"))
	writeFile("opt/opengent/bin/agent", []byte("binary-payload"))
	payload := bytes.Repeat([]byte("a"), fileSize)
	for i := range fileCount {
		writeFile(fmt.Sprintf("usr/share/data/file-%04d.dat", i), payload)
	}
	if err := tw.Close(); err != nil {
		tb.Fatal(err)
	}
	raw := buf.Bytes()
	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(raw)), nil
	}, tarball.WithMediaType(types.OCILayer))
	if err != nil {
		tb.Fatal(err)
	}
	img, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		tb.Fatal(err)
	}
	return img
}

func BenchmarkCachedBaseCheck(b *testing.B) {
	ctx := context.Background()
	cacheRoot := b.TempDir()
	baseDir := b.TempDir()
	workDir := b.TempDir()
	if err := os.MkdirAll(filepath.Join(workDir, WorkOut), 0o700); err != nil {
		b.Fatal(err)
	}

	baseImg := buildBenchBaseImage(b, 200, 16<<10)
	d, err := baseImg.Digest()
	if err != nil {
		b.Fatal(err)
	}
	mf, err := baseImg.Manifest()
	if err != nil {
		b.Fatal(err)
	}
	baseInfo := Base{Digest: d.String()}
	for _, l := range mf.Layers {
		baseInfo.Layers = append(baseInfo.Layers, l.Digest.String())
	}
	ref := "registry.example/opengent/runtime@" + d.String()
	const platform = domain.PlatformAMD64

	if err := storeBaseCacheContext(b.Context(), cacheRoot, ref, platform, baseImg, baseInfo); err != nil {
		b.Fatal(err)
	}
	if err := activateBaseCache(baseDir, cacheRoot, ref, platform, baseInfo); err != nil {
		b.Fatal(err)
	}

	var addBuf bytes.Buffer
	tw := tar.NewWriter(&addBuf)
	content := []byte("hello-tool\n")
	if err := tw.WriteHeader(&tar.Header{Name: "opt/tools/hello", Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(content))}); err != nil {
		b.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		b.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		b.Fatal(err)
	}
	addBytes := addBuf.Bytes()
	addLayer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(addBytes)), nil
	}, tarball.WithMediaType(types.OCILayer))
	if err != nil {
		b.Fatal(err)
	}
	derived, err := mutate.AppendLayers(baseImg, addLayer)
	if err != nil {
		b.Fatal(err)
	}
	lp, err := layout.Write(filepath.Join(b.TempDir(), "oci"), empty.Index)
	if err != nil {
		b.Fatal(err)
	}
	if err := lp.AppendImage(derived); err != nil {
		b.Fatal(err)
	}
	var outTar bytes.Buffer
	outTW := tar.NewWriter(&outTar)
	root := string(lp)
	if err := filepath.Walk(root, func(p string, info os.FileInfo, walkErr error) error {
		if walkErr != nil || info.IsDir() {
			return walkErr
		}
		rel, _ := filepath.Rel(root, p)
		raw, _ := os.ReadFile(p) //nolint:gosec // benchmark temp directory
		if err := outTW.WriteHeader(&tar.Header{Name: filepath.ToSlash(rel), Mode: 0o644, Size: int64(len(raw)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := outTW.Write(raw)
		return err
	}); err != nil {
		b.Fatal(err)
	}
	_ = outTW.Close()
	if err := os.WriteFile(filepath.Join(workDir, WorkOut, OutputFile), outTar.Bytes(), 0o600); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		scratchDir := b.TempDir()
		checkedDir := b.TempDir()
		a := stepArgs{
			step:      "check",
			baseImage: ref,
			platform:  platform,
			work:      workDir,
			base:      baseDir,
			checked:   checkedDir,
			scratch:   scratchDir,
			maxOutput: 100 << 20,
		}
		b.StartTimer()
		if err := check(ctx, a, io.Discard); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLogChunkerRedact(b *testing.B) {
	secrets := []string{
		"pull-token-0123456789abcdef0123456789",
		"push-token-fedcba9876543210fedcba9876",
		"db-secret-token-abcdefghijklmnopqrst",
		"rescan-secret-token-uvwxyz0123456789",
	}
	line := strings.Repeat("build step installing package dependencies and compiling modules... ", 4) + "\n"
	secretLine := "auth header bearer pull-token-0123456789abcdef0123456789 done\n"
	var payload bytes.Buffer
	for i := range 900 {
		if i%100 == 50 {
			payload.WriteString(secretLine)
		} else {
			payload.WriteString(line)
		}
	}
	data := payload.Bytes()
	b.SetBytes(int64(len(data)))
	l := NewLogChunker("cib_bench", "tnt_bench", 1<<60, secrets, func(*tunnelv1.ImageBuildLog) {})
	defer l.Close()
	b.ResetTimer()
	for range b.N {
		for off := 0; off < len(data); off += 4096 {
			_, _ = l.Write(data[off:min(off+4096, len(data))])
		}
		l.flush(false)
	}
}

func BenchmarkBaseIndexLookup(b *testing.B) {
	ctx := context.Background()
	baseImg := buildBenchBaseImage(b, 200, 16<<10)
	d, err := baseImg.Digest()
	if err != nil {
		b.Fatal(err)
	}
	b.Run("uncached_tar_extract", func(b *testing.B) {
		for range b.N {
			if _, err := BaseIndex(ctx, baseImg); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("cached_json_read", func(b *testing.B) {
		dir := b.TempDir()
		idx, err := BaseIndex(ctx, baseImg)
		if err != nil {
			b.Fatal(err)
		}
		if err := SaveBaseIndex(filepath.Join(dir, BaseIndexFile), d.String(), domain.PlatformAMD64, idx); err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		for range b.N {
			if _, err := loadOrBuildBaseIndex(ctx, dir, d.String(), domain.PlatformAMD64, baseImg); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func TestBaseIndexCacheCorruptedAndStaleFallback(t *testing.T) {
	ctx := context.Background()
	baseImg := buildBenchBaseImage(t, 10, 256)
	d, err := baseImg.Digest()
	if err != nil {
		t.Fatal(err)
	}
	want, err := BaseIndex(ctx, baseImg)
	if err != nil {
		t.Fatal(err)
	}

	validDir := t.TempDir()
	validPath := filepath.Join(validDir, BaseIndexFile)
	if err := SaveBaseIndex(validPath, d.String(), domain.PlatformAMD64, want); err != nil {
		t.Fatal(err)
	}
	validRaw, err := os.ReadFile(validPath) //nolint:gosec // test temp dir
	if err != nil {
		t.Fatal(err)
	}
	var validEnv cachedBaseIndex
	if err := json.Unmarshal(validRaw, &validEnv); err != nil {
		t.Fatal(err)
	}
	tamperFile := validEnv
	tamperFile.Index = domain.ImageBaseIndex{
		Files:  map[string]domain.ImageFileInfo{},
		Passwd: validEnv.Index.Passwd,
		Group:  validEnv.Index.Group,
	}
	for k, v := range validEnv.Index.Files {
		v.Mode = 0o777
		tamperFile.Index.Files[k] = v
	}
	tamperFileJSON, _ := json.Marshal(tamperFile)

	dropAccounts := validEnv
	dropAccounts.Index.Passwd = ""
	dropAccounts.Index.Group = ""
	dropAccountsJSON, _ := json.Marshal(dropAccounts)

	emptyFilesWithValidDigest := cachedBaseIndex{
		Version:      baseIndexSchemaVersion,
		BaseDigest:   d.String(),
		Platform:     domain.PlatformAMD64,
		PolicyDigest: baseIndexPolicyDigest(),
		FileCount:    0,
		Index:        domain.ImageBaseIndex{Files: map[string]domain.ImageFileInfo{}},
	}
	emptyIdxRaw, _ := json.Marshal(emptyFilesWithValidDigest.Index) //nolint:gosec // /etc/passwd index metadata, not a credential
	emptyFilesWithValidDigest.IntegritySHA256 = computeBaseIndexIntegrity(
		emptyFilesWithValidDigest.Version,
		emptyFilesWithValidDigest.BaseDigest,
		emptyFilesWithValidDigest.Platform,
		emptyFilesWithValidDigest.PolicyDigest,
		emptyFilesWithValidDigest.FileCount,
		emptyIdxRaw,
	)
	emptyFilesJSON, _ := json.Marshal(emptyFilesWithValidDigest)

	cases := []struct {
		name    string
		content string
	}{
		{name: "corrupted_json", content: "{not-valid-json"},
		{name: "empty_file", content: ""},
		{name: "wrong_version", content: fmt.Sprintf(`{"version":99,"base_digest":%q,"platform":%q,"policy_digest":%q,"index":{"files":{}}}`, d.String(), domain.PlatformAMD64, baseIndexPolicyDigest())},
		{name: "wrong_digest", content: fmt.Sprintf(`{"version":1,"base_digest":"sha256:deadbeef","platform":%q,"policy_digest":%q,"index":{"files":{}}}`, domain.PlatformAMD64, baseIndexPolicyDigest())},
		{name: "wrong_platform", content: fmt.Sprintf(`{"version":1,"base_digest":%q,"platform":"linux/arm64","policy_digest":%q,"index":{"files":{}}}`, d.String(), baseIndexPolicyDigest())},
		{name: "stale_policy", content: fmt.Sprintf(`{"version":1,"base_digest":%q,"platform":%q,"policy_digest":"old-policy-hash","index":{"files":{}}}`, d.String(), domain.PlatformAMD64)},
		{name: "null_files", content: fmt.Sprintf(`{"version":1,"base_digest":%q,"platform":%q,"policy_digest":%q,"index":{"files":null}}`, d.String(), domain.PlatformAMD64, baseIndexPolicyDigest())},
		{name: "tampered_file_record", content: string(tamperFileJSON)},
		{name: "removed_accounts", content: string(dropAccountsJSON)},
		{name: "empty_files_even_with_valid_digest", content: string(emptyFilesJSON)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			indexPath := filepath.Join(dir, BaseIndexFile)
			if err := os.WriteFile(indexPath, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, ok := LoadBaseIndex(indexPath, d.String(), domain.PlatformAMD64); ok {
				t.Fatalf("LoadBaseIndex unexpectedly accepted %s", tc.name)
			}
			got, err := loadOrBuildBaseIndex(ctx, dir, d.String(), domain.PlatformAMD64, baseImg)
			if err != nil {
				t.Fatalf("loadOrBuildBaseIndex fallback failed: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("fallback BaseIndex mismatch: got=%+v want=%+v", got, want)
			}
			reloaded, ok := LoadBaseIndex(indexPath, d.String(), domain.PlatformAMD64)
			if !ok || !reflect.DeepEqual(reloaded, want) {
				t.Fatalf("repaired LoadBaseIndex ok=%v mismatch", ok)
			}
		})
	}
}

func TestLogChunkerArbitraryBoundaryRedactionAndSlowSend(t *testing.T) {
	secrets := []string{
		"secret-token-alpha-1234",
		"secret-token-alpha-1234-extended",
		"another-key-9876543210",
	}
	payload := "prefix " + secrets[0] + " middle " + secrets[1] + " tail " + secrets[2] + " end\n"
	want := "prefix [redacted] middle [redacted] tail [redacted] end\n"

	for step := 1; step <= 25; step++ {
		var chunks []*tunnelv1.ImageBuildLog
		l := NewLogChunker("cib_split", "tnt_a", 1<<20, secrets, func(m *tunnelv1.ImageBuildLog) {
			chunks = append(chunks, m)
		})
		for off := 0; off < len(payload); off += step {
			_, _ = l.Write([]byte(payload[off:min(off+step, len(payload))]))
			l.flush(false)
		}
		l.Close()
		var got strings.Builder
		for i, c := range chunks {
			if c.GetSeq() != int32(i) {
				t.Fatalf("step=%d chunk %d seq=%d", step, i, c.GetSeq())
			}
			got.Write(c.GetData())
		}
		if got.String() != want {
			t.Fatalf("step=%d got=%q want=%q", step, got.String(), want)
		}
		for _, sec := range secrets {
			if strings.Contains(got.String(), sec) {
				t.Fatalf("step=%d leaked secret %q", step, sec)
			}
		}
	}

	sendStarted := make(chan struct{})
	releaseSend := make(chan struct{})
	var sendOnce sync.Once
	var mu sync.Mutex
	var received []*tunnelv1.ImageBuildLog
	l := NewLogChunker("cib_slow", "tnt_a", 1<<20, secrets, func(m *tunnelv1.ImageBuildLog) {
		sendOnce.Do(func() {
			close(sendStarted)
			<-releaseSend
		})
		mu.Lock()
		received = append(received, m)
		mu.Unlock()
	})

	_, _ = l.Write([]byte("line1 " + secrets[0] + "\n"))
	flushDone := make(chan struct{})
	go func() {
		defer close(flushDone)
		l.flush(false)
	}()

	<-sendStarted
	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		_, _ = l.Write([]byte("line2 " + secrets[2] + "\n"))
	}()
	select {
	case <-writeDone:
	case <-time.After(500 * time.Millisecond):
		close(releaseSend)
		t.Fatal("Write blocked while l.send was slow (l.mu was held during l.send)")
	}
	close(releaseSend)
	<-flushDone
	l.Close()

	mu.Lock()
	defer mu.Unlock()
	var full strings.Builder
	for i, c := range received {
		if c.GetSeq() != int32(i) {
			t.Fatalf("out-of-order seq: chunk[%d].Seq=%d", i, c.GetSeq())
		}
		full.Write(c.GetData())
	}
	if full.String() != "line1 [redacted]\nline2 [redacted]\n" {
		t.Fatalf("slow-send output = %q", full.String())
	}
}

func TestLogChunkerConcurrentWriteAndRepeatedCloseNeverLeaksOrPanics(t *testing.T) {
	const secret = "final-boundary-secret-0123456789"
	sendStarted := make(chan struct{})
	releaseSend := make(chan struct{})
	var sendOnce sync.Once
	var mu sync.Mutex
	var chunks []*tunnelv1.ImageBuildLog
	l := NewLogChunker("cib_close_race", "tnt_a", 1<<20, []string{secret}, func(m *tunnelv1.ImageBuildLog) {
		sendOnce.Do(func() {
			close(sendStarted)
			<-releaseSend
		})
		mu.Lock()
		chunks = append(chunks, m)
		mu.Unlock()
	})

	_, _ = l.Write([]byte("before-close\n" + secret[:10]))
	flushDone := make(chan struct{})
	go func() {
		defer close(flushDone)
		l.flush(false)
	}()
	<-sendStarted

	_, _ = l.Write([]byte(secret[10:] + "\n"))

	var closeWG sync.WaitGroup
	closeWG.Add(4)
	go func() {
		defer closeWG.Done()
		l.Close()
	}()

	deadline := time.Now().Add(time.Second)
	for {
		l.mu.Lock()
		isClosed := l.closed
		l.mu.Unlock()
		if isClosed {
			break
		}
		if time.Now().After(deadline) {
			close(releaseSend)
			t.Fatal("Close did not transition l.closed before waiting on sendMu")
		}
		time.Sleep(time.Millisecond)
	}

	for range 3 {
		go func() {
			defer closeWG.Done()
			l.Close()
		}()
	}

	var writeWG sync.WaitGroup
	writeWG.Add(4)
	for range 4 {
		go func() {
			defer writeWG.Done()
			for range 20 {
				_, _ = l.Write([]byte("after-close " + secret[:10]))
				_, _ = l.Write([]byte(secret[10:] + "\n"))
			}
		}()
	}

	writeWG.Wait()
	close(releaseSend)
	<-flushDone
	closeWG.Wait()

	l.Close()

	mu.Lock()
	defer mu.Unlock()
	var out strings.Builder
	for i, c := range chunks {
		if c.GetSeq() != int32(i) {
			t.Fatalf("seq mismatch at %d: got %d", i, c.GetSeq())
		}
		out.Write(c.GetData())
	}
	got := out.String()
	if strings.Contains(got, "after-close") || strings.Contains(got, secret) || strings.Contains(got, secret[:10]) || strings.Contains(got, secret[10:]) {
		t.Fatalf("post-close write or split secret leaked: %q", got)
	}
	if got != "before-close\n[redacted]\n" {
		t.Fatalf("output = %q, want %q", got, "before-close\n[redacted]\n")
	}
}
