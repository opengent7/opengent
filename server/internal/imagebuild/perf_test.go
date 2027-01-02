package imagebuild

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	stdlog "log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	ggcrregistry "github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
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

func buildSyntheticTrivyReportFile(tb testing.TB, targetBytes int) (string, []string, int64) {
	tb.Helper()
	reportPath := filepath.Join(tb.TempDir(), ScanReport)
	f, err := os.OpenFile(reportPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		tb.Fatal(err)
	}
	bw := bufio.NewWriterSize(f, 256<<10)
	baseDiffIDs := []string{
		"sha256:" + strings.Repeat("1", 64),
		"sha256:" + strings.Repeat("2", 64),
		"sha256:" + strings.Repeat("3", 64),
		"sha256:" + strings.Repeat("4", 64),
	}
	addedDiffIDs := []string{
		"sha256:" + strings.Repeat("a", 64),
		"sha256:" + strings.Repeat("b", 64),
	}
	sevs := []string{"CRITICAL", "HIGH", "MEDIUM", "LOW", "UNKNOWN"}
	desc := strings.Repeat("A verbose CVE description covering affected package versions, exploit conditions, and remediation advice. ", 5)
	refs := `["https://avd.aquasec.com/nvd/cve-2026-00001","https://nvd.nist.gov/vuln/detail/CVE-2026-00001","https://security-tracker.debian.org/tracker/CVE-2026-00001","https://access.redhat.com/security/cve/CVE-2026-00001"]`
	cvss := `{"nvd":{"V3Vector":"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H","V3Score":9.8},"redhat":{"V3Vector":"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H","V3Score":9.8}}`

	_, _ = bw.WriteString(`{"SchemaVersion":2,"ArtifactName":"opengent/runtime:latest","ArtifactType":"container_image","Metadata":{"OS":{"Family":"debian","Name":"12.8"},"ImageID":"sha256:0000000000000000000000000000000000000000000000000000000000000000","DiffIDs":["sha256:1111111111111111111111111111111111111111111111111111111111111111"]},"Results":[`)
	written := bw.Buffered()
	totalWritten := int64(written)
	flushCount := func() {
		totalWritten += int64(bw.Buffered())
		if err := bw.Flush(); err != nil {
			tb.Fatal(err)
		}
	}
	flushCount()
	const numResults = 8
	perResultTarget := targetBytes / numResults
	vulnSeq := 0
	for r := range numResults {
		if r > 0 {
			_ = bw.WriteByte(',')
		}
		_, _ = fmt.Fprintf(bw, `{"Target":"layer-%d/var/lib/dpkg/status","Class":"os-pkgs","Type":"debian","Packages":[{"ID":"pkg-pad-%d","Name":"libpad-%d","Version":"1.0.0"}],"Vulnerabilities":[`, r, r, r)
		resultStart := totalWritten + int64(bw.Buffered())
		first := true
		for (totalWritten+int64(bw.Buffered()))-resultStart < int64(perResultTarget) || vulnSeq < 52000*(r+1)/numResults {
			if !first {
				_ = bw.WriteByte(',')
			}
			first = false
			diff := baseDiffIDs[vulnSeq%len(baseDiffIDs)]
			if vulnSeq%10 == 0 {
				diff = addedDiffIDs[vulnSeq%len(addedDiffIDs)]
			}
			sev := sevs[vulnSeq%len(sevs)]
			_, _ = fmt.Fprintf(
				bw,
				`{"VulnerabilityID":"CVE-2026-%06d","PkgID":"pkg-%d@1.2.3","PkgName":"libexample-%d","InstalledVersion":"1.2.3-1","FixedVersion":"1.2.4-1","Status":"fixed","Layer":{"DiffID":%q},"SeveritySource":"debian","PrimaryURL":"https://avd.aquasec.com/nvd/cve-2026-%06d","Title":"Buffer overflow in libexample-%d component","Description":%q,"Severity":%q,"CweIDs":["CWE-787","CWE-120"],"CVSS":%s,"References":%s}`,
				vulnSeq, vulnSeq%2000, vulnSeq%2000, diff, vulnSeq, vulnSeq%2000, desc, sev, cvss, refs,
			)
			vulnSeq++
			if bw.Buffered() > 192<<10 {
				flushCount()
			}
		}
		_, _ = bw.WriteString(`]}`)
		flushCount()
	}
	_, _ = bw.WriteString(`]}`)
	flushCount()
	if err := f.Close(); err != nil {
		tb.Fatal(err)
	}
	st, err := os.Stat(reportPath)
	if err != nil {
		tb.Fatal(err)
	}
	return reportPath, baseDiffIDs, st.Size()
}

func measurePeakHeapDelta(fn func()) uint64 {
	runtime.GC()
	debug.FreeOSMemory()
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	var peak atomic.Uint64
	peak.Store(base.HeapAlloc)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(time.Millisecond)
		defer t.Stop()
		var ms runtime.MemStats
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				runtime.ReadMemStats(&ms)
				for {
					cur := peak.Load()
					if ms.HeapAlloc <= cur || peak.CompareAndSwap(cur, ms.HeapAlloc) {
						break
					}
				}
			}
		}
	}()
	fn()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	close(stop)
	<-done
	maxHeap := max(peak.Load(), after.HeapAlloc)
	if maxHeap <= base.HeapAlloc {
		return 0
	}
	return maxHeap - base.HeapAlloc
}

func BenchmarkTrivyReport64MiB(b *testing.B) {
	reportPath, baseDiffIDs, reportSize := buildSyntheticTrivyReportFile(b, 64<<20)
	trivyDir := b.TempDir()
	dbDir := filepath.Join(trivyDir, VulnDB.Kind)
	if err := os.MkdirAll(dbDir, 0o700); err != nil {
		b.Fatal(err)
	}
	metaRaw, _ := json.Marshal(ScanDBMeta{
		UpdatedAt:  time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC),
		NextUpdate: time.Now().Add(time.Hour),
	})
	if err := os.WriteFile(filepath.Join(dbDir, "metadata.json"), metaRaw, 0o600); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dbDir, VulnDB.File), []byte("db"), 0o600); err != nil {
		b.Fatal(err)
	}
	scanDir := filepath.Dir(reportPath)
	if err := os.WriteFile(filepath.Join(scanDir, ScanExit), []byte("0\n"), 0o600); err != nil {
		b.Fatal(err)
	}
	args := stepArgs{trivy: trivyDir, scan: scanDir}

	b.Run("from_file", func(b *testing.B) {
		b.SetBytes(reportSize)
		b.ResetTimer()
		for range b.N {
			res := scanResult(args, baseDiffIDs, io.Discard)
			if !res.GetOk() || !res.GetTruncated() || len(res.GetVulnerabilities()) != MaxReportedVulns {
				b.Fatalf("unexpected scanResult: ok=%v trunc=%v len=%d total=%d", res.GetOk(), res.GetTruncated(), len(res.GetVulnerabilities()), res.GetTotal())
			}
		}
		b.StopTimer()
		var kept *tunnelv1.ImageScanResult
		peakDelta := measurePeakHeapDelta(func() {
			kept = scanResult(args, baseDiffIDs, io.Discard)
		})
		runtime.KeepAlive(kept)
		b.ReportMetric(float64(peakDelta)/(1<<20), "peak-heap-MiB")
	})

	raw, err := os.ReadFile(reportPath)
	if err != nil {
		b.Fatal(err)
	}
	b.Run("from_bytes", func(b *testing.B) {
		b.SetBytes(reportSize)
		b.ResetTimer()
		for range b.N {
			res, err := ParseTrivyReport(raw, baseDiffIDs)
			if err != nil || !res.GetTruncated() || len(res.GetVulnerabilities()) != MaxReportedVulns {
				b.Fatalf("unexpected ParseTrivyReport: err=%v trunc=%v len=%d", err, res.GetTruncated(), len(res.GetVulnerabilities()))
			}
		}
		b.StopTimer()
		var kept *tunnelv1.ImageScanResult
		peakDelta := measurePeakHeapDelta(func() {
			var err error
			kept, err = ParseTrivyReport(raw, baseDiffIDs)
			if err != nil {
				b.Fatal(err)
			}
		})
		runtime.KeepAlive(kept)
		b.ReportMetric(float64(peakDelta)/(1<<20), "peak-heap-MiB")
	})
}

func buildMultiLayerBenchImage(tb testing.TB, layerCount, filesPerLayer, fileSize int) (v1.Image, int64) {
	tb.Helper()
	var (
		layers      []v1.Layer
		totalUncomp int64
	)
	pattern := make([]byte, fileSize)
	for i := range pattern {
		pattern[i] = byte('a' + (i*31+i/97)%26)
	}
	for l := range layerCount {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		writeEntry := func(h tar.Header, data []byte) {
			if h.Typeflag == tar.TypeReg {
				h.Size = int64(len(data))
				totalUncomp += h.Size
			}
			if h.Mode == 0 {
				if h.Typeflag == tar.TypeDir {
					h.Mode = 0o755
				} else {
					h.Mode = 0o644
				}
			}
			if err := tw.WriteHeader(&h); err != nil {
				tb.Fatal(err)
			}
			if len(data) > 0 {
				if _, err := tw.Write(data); err != nil {
					tb.Fatal(err)
				}
			}
		}
		switch l {
		case 0:
			writeEntry(tar.Header{Name: "etc", Typeflag: tar.TypeDir}, nil)
			writeEntry(tar.Header{Name: "etc/passwd", Typeflag: tar.TypeReg}, []byte("root:x:0:0:root:/root:/bin/bash\nagent:x:10001:10001::/home/agent:/bin/bash\n"))
			writeEntry(tar.Header{Name: "etc/group", Typeflag: tar.TypeReg}, []byte("root:x:0:\nagent:x:10001:\n"))
			writeEntry(tar.Header{Name: "opt", Typeflag: tar.TypeDir}, nil)
			writeEntry(tar.Header{Name: "opt/opengent", Typeflag: tar.TypeDir}, nil)
			writeEntry(tar.Header{Name: "opt/opengent/old.bin", Typeflag: tar.TypeReg}, []byte("old-binary"))
			writeEntry(tar.Header{Name: "etc/t3code", Typeflag: tar.TypeDir}, nil)
			writeEntry(tar.Header{Name: "etc/t3code/old.json", Typeflag: tar.TypeReg}, []byte(`{"old":true}`))
		case layerCount / 2:
			writeEntry(tar.Header{Name: "opt/opengent/.wh.old.bin", Typeflag: tar.TypeReg}, nil)
			writeEntry(tar.Header{Name: "opt/opengent/bin/og-init", Typeflag: tar.TypeReg, Mode: 0o755}, []byte("og-init-binary"))
			writeEntry(tar.Header{Name: "etc/t3code/.wh..wh..opq", Typeflag: tar.TypeReg}, nil)
			writeEntry(tar.Header{Name: "etc/t3code/policy.json", Typeflag: tar.TypeReg}, []byte(`{"policy":"v2"}`))
		case layerCount - 1:
			writeEntry(tar.Header{Name: "etc/passwd", Typeflag: tar.TypeReg}, []byte("root:x:0:0:root:/root:/bin/bash\nagent:x:10001:10001::/home/agent:/bin/bash\nog-runtime:x:10002:10002::/nonexistent:/usr/sbin/nologin\n"))
			writeEntry(tar.Header{Name: "etc/group", Typeflag: tar.TypeReg}, []byte("root:x:0:\nagent:x:10001:\nog-runtime:x:10002:\n"))
			writeEntry(tar.Header{Name: "usr/local/bin/t3", Typeflag: tar.TypeReg, Mode: 0o755}, []byte("t3-binary"))
		}
		for f := range filesPerLayer {
			shift := (l*131 + f*17) % max(len(pattern)/4, 1)
			payload := make([]byte, fileSize)
			copy(payload, pattern[shift:])
			copy(payload[len(pattern)-shift:], pattern[:shift])
			writeEntry(tar.Header{
				Name:     fmt.Sprintf("usr/share/bench/layer-%02d/file-%04d.dat", l, f),
				Typeflag: tar.TypeReg,
			}, payload)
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
		layers = append(layers, layer)
	}
	img, err := mutate.AppendLayers(empty.Image, layers...)
	if err != nil {
		tb.Fatal(err)
	}
	return img, totalUncomp
}

func BenchmarkStoreBaseCacheContextThrottled(b *testing.B) {
	ctx := context.Background()
	img, _ := buildMultiLayerBenchImage(b, 4, 32, 32<<10)
	mf, err := img.Manifest()
	if err != nil {
		b.Fatal(err)
	}
	layerDigestSet := make(map[string]struct{}, len(mf.Layers))
	for _, l := range mf.Layers {
		layerDigestSet[l.Digest.String()] = struct{}{}
	}
	reg := ggcrregistry.New(ggcrregistry.Logger(stdlog.New(io.Discard, "", 0)))
	var layerGets atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/blobs/") {
			dg := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			if _, ok := layerDigestSet[dg]; ok {
				layerGets.Add(1)
				time.Sleep(15 * time.Millisecond)
			}
		}
		reg.ServeHTTP(w, r)
	}))
	b.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	tag, err := name.NewTag(host + "/opengent/platform/runtime:bench")
	if err != nil {
		b.Fatal(err)
	}
	if err := remote.Write(tag, img); err != nil {
		b.Fatal(err)
	}
	d, err := img.Digest()
	if err != nil {
		b.Fatal(err)
	}
	ref := host + "/opengent/platform/runtime@" + d.String()

	b.ResetTimer()
	var totalGets int64
	for range b.N {
		b.StopTimer()
		remoteImg, baseInfo, err := baseImage(ctx, ref, domain.PlatformAMD64, Registry{})
		if err != nil {
			b.Fatal(err)
		}
		cacheRoot := b.TempDir()
		beforeGets := layerGets.Load()
		b.StartTimer()
		if err := storeBaseCacheContext(ctx, cacheRoot, ref, domain.PlatformAMD64, remoteImg, baseInfo); err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		totalGets += layerGets.Load() - beforeGets
	}
	b.ReportMetric(float64(totalGets)/float64(b.N), "layer-blob-gets/op")
}

func BenchmarkBaseIndex8LayerOCILayout(b *testing.B) {
	ctx := context.Background()
	img, totalUncomp := buildMultiLayerBenchImage(b, 8, 128, 64<<10)
	dir := b.TempDir()
	layoutDir := filepath.Join(dir, Layout)
	digest, err := writeLayout(layoutDir, img)
	if err != nil {
		b.Fatal(err)
	}
	digestPath := filepath.Join(dir, Digest)
	if err := os.WriteFile(digestPath, []byte(digest), 0o600); err != nil {
		b.Fatal(err)
	}
	localImg, err := openLayoutImage(layoutDir, digestPath)
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(totalUncomp)
	b.ResetTimer()
	for range b.N {
		idx, err := BaseIndex(ctx, localImg)
		if err != nil {
			b.Fatal(err)
		}
		if idx.Passwd == "" || idx.Group == "" || len(idx.Files) == 0 {
			b.Fatalf("incomplete base index: %+v", idx)
		}
	}
}
