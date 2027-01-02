package agentartifact

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync"
	"testing"

	"github.com/Masterminds/semver/v3"
)

func TestNPMResolveWithCacheDifferentialSemverMatrix(t *testing.T) {
	rawVersions := []string{
		"0.0.1", "0.0.2", "0.0.9", "0.1.0", "0.1.1-alpha.1", "0.1.1-beta.1", "0.1.1",
		"0.2.0-rc.1", "0.2.0", "0.9.9",
		"1.0.0-0", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta",
		"1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "1.0.1", "1.0.2",
		"1.1.0-alpha.1", "1.1.0", "1.2.0", "1.2.3", "1.2.10", "1.9.0",
		"2.0.0-alpha.1", "2.0.0-rc.1", "2.0.0", "2.0.1", "2.1.0", "2.1.5", "2.3.4",
		"3.0.0-0", "3.0.0-canary.1", "3.0.0-canary.2", "3.0.0", "3.1.0", "3.2.0",
		"4.0.0", "4.0.1", "4.1.0-pre.1", "4.1.0", "4.2.0",
		"5.0.0", "5.0.0-beta.1", "5.1.0", "5.1.1",
		"10.0.0", "10.0.1", "10.2.3", "10.10.0",
		"not-a-semver", "", "1.2.3.4",
	}
	versions := make(map[string]npmVersion, len(rawVersions))
	for _, v := range rawVersions {
		versions[v] = npmVersion{Name: "diff-pkg", Version: v}
	}

	specs := []string{
		"*", "", ">=0.0.0", ">=0.0.0-0",
		"^0.0.1", "^0.0.2", "^0.1.0", "^0.1.1-alpha.1", "^0.2.0-rc.1", "^0.2.0",
		"^1.0.0", "^1.0.0-alpha", "^1.0.0-beta.2", "^1.0.0-rc.1", "^1.1.0-alpha.1", "^1.2.0", "^1.2.3",
		"^2.0.0", "^2.0.0-alpha.1", "^2.1.0", "^3.0.0-canary.1", "^3.0.0", "^4.0.0", "^5.0.0", "^10.0.0",
		"~0.0.1", "~0.1.0", "~1.0.0", "~1.2.0", "~1.2.3", "~2.0.0", "~2.1.0", "~3.0.0", "~4.1.0", "~10.0.0",
		">=1.0.0 <2.0.0", ">=1.0.0 <=1.2.3", ">1.0.0 <1.2.0", ">=2.0.0 <4.0.0", ">=3.0.0-0 <3.1.0",
		">=1.0.0-alpha <1.0.0", ">=1.0.0-alpha.1 <=1.0.0-beta.2", ">=2.0.0-alpha.1 <2.0.0",
		">=0.1.0 <0.2.0", ">=4.0.0 <5.0.0", ">=5.0.0 <10.0.0", ">=10.0.0 <11.0.0",
		"1.x", "1.2.x", "2.x", "0.x", "0.1.x", "10.x",
		"1.0.0 - 1.2.3", "1.2.0 - 2.1.0", "0.1.0 - 0.9.9", "2.0.0 - 4.1.0",
		"1.0.0 || 2.0.0", "^1.0.0 || ^3.0.0", "~1.2.0 || ~2.1.0", ">=1.0.0 <1.1.0 || >=2.1.0 <2.2.0",
		"!=10.10.0", "<2.0.0", "<=2.0.1", "<1.0.0", "<0.1.0", "<0.0.2",
		"latest", "next",
		">=99.0.0", "^99.0.0", "~99.0.0", "<0.0.1", ">=1.3.0 <1.9.0",
	}

	baselinePick := func(doc *npmPackument, spec string) (string, error) {
		if v := doc.DistTags[spec]; v != "" {
			return v, nil
		}
		if spec == "" || spec == "*" {
			spec = ">=0.0.0"
		}
		c, err := semver.NewConstraint(spec)
		if err != nil {
			return "", err
		}
		var best *semver.Version
		for v := range doc.Versions {
			sv, err := semver.NewVersion(v)
			if err != nil || !c.Check(sv) {
				continue
			}
			if best == nil || sv.GreaterThan(best) {
				best = sv
			}
		}
		if best == nil {
			return "", fmt.Errorf("no match")
		}
		return best.Original(), nil
	}

	doc := &npmPackument{
		DistTags: map[string]string{"latest": "10.10.0", "next": "3.0.0-canary.2"},
		Versions: versions,
	}
	cache := newNPMResolveCache()
	cache.packuments["diff-pkg"] = doc
	builder := &NPMBuilder{Registry: "https://registry.example.invalid"}
	ctx := context.Background()

	for _, spec := range specs {
		wantVer, wantErr := baselinePick(doc, spec)
		gotMeta, gotErr := builder.resolveWithCache(ctx, cache, "diff-pkg", spec)
		if (wantErr != nil) != (gotErr != nil) {
			t.Fatalf("spec %q: err mismatch got=%v want=%v", spec, gotErr, wantErr)
		}
		if wantErr == nil && gotMeta.Version != wantVer {
			t.Fatalf("spec %q: got=%q want=%q", spec, gotMeta.Version, wantVer)
		}
	}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range specs {
				spec := specs[(i+id)%len(specs)]
				wantVer, wantErr := baselinePick(doc, spec)
				gotMeta, gotErr := builder.resolveWithCache(ctx, cache, "diff-pkg", spec)
				if (wantErr != nil) != (gotErr != nil) {
					t.Errorf("concurrent spec %q: err mismatch got=%v want=%v", spec, gotErr, wantErr)
					return
				}
				if wantErr == nil && gotMeta.Version != wantVer {
					t.Errorf("concurrent spec %q: got=%q want=%q", spec, gotMeta.Version, wantVer)
					return
				}
			}
		}(g)
	}
	wg.Wait()

	metaDoc := &npmPackument{
		DistTags: map[string]string{},
		Versions: map[string]npmVersion{
			"1.0.0+build.1": {Name: "meta-pkg", Version: "1.0.0+build.1"},
			"1.0.0+build.2": {Name: "meta-pkg", Version: "1.0.0+build.2"},
		},
	}
	metaCache := newNPMResolveCache()
	metaCache.packuments["meta-pkg"] = metaDoc
	first, err := builder.resolveWithCache(ctx, metaCache, "meta-pkg", "^1.0.0")
	if err != nil || first.Version != "1.0.0+build.2" {
		t.Fatalf("build-metadata tiebreak: got (%+v, %v), want 1.0.0+build.2", first, err)
	}
	for range 10 {
		again, err := builder.resolveWithCache(ctx, metaCache, "meta-pkg", "^1.0.0")
		if err != nil || again.Version != first.Version {
			t.Fatalf("non-deterministic build-metadata selection: %q vs %q", again.Version, first.Version)
		}
	}
}

type failAfterNWriter struct {
	limit   int
	written int
	err     error
}

func (f *failAfterNWriter) Write(p []byte) (int, error) {
	if f.written >= f.limit {
		return 0, f.err
	}
	f.written += len(p)
	return len(p), nil
}

func TestParallelGzipWriterRFC1952ParityDeterminismAndErrorCleanup(t *testing.T) {
	var seed uint64 = 7
	for _, size := range []int{0, 128, parallelGzipBlockSize - 1, parallelGzipBlockSize, parallelGzipBlockSize + 1, 3*parallelGzipBlockSize + 137} {
		seed++
		curSeed := seed
		t.Run(fmt.Sprintf("size_%d", size), func(t *testing.T) {
			raw := []byte(makeRealisticMixedBundle(size, curSeed))

			compressWith := func(procs int) []byte {
				prev := runtime.GOMAXPROCS(procs)
				defer runtime.GOMAXPROCS(prev)
				var buf bytes.Buffer
				w := newParallelGzipWriter(&buf)
				defer w.Abort()
				for off := 0; off < len(raw); {
					step := min(37*1024, len(raw)-off)
					n, err := w.Write(raw[off : off+step])
					if err != nil || n != step {
						t.Fatalf("Write(%d): n=%d err=%v", step, n, err)
					}
					off += step
				}
				if err := w.Close(); err != nil {
					t.Fatalf("Close: %v", err)
				}
				return buf.Bytes()
			}

			out1 := compressWith(1)
			out4 := compressWith(4)
			if !bytes.Equal(out1, out4) {
				s1 := sha256.Sum256(out1)
				s4 := sha256.Sum256(out4)
				t.Fatalf("gzip output differed across GOMAXPROCS: %s vs %s", hex.EncodeToString(s1[:]), hex.EncodeToString(s4[:]))
			}

			gr, err := gzip.NewReader(bytes.NewReader(out4))
			if err != nil {
				t.Fatalf("stdlib gzip.NewReader: %v", err)
			}
			got, err := io.ReadAll(gr)
			if err != nil {
				t.Fatalf("stdlib gzip ReadAll: %v", err)
			}
			if err := gr.Close(); err != nil {
				t.Fatalf("stdlib gzip Close: %v", err)
			}
			if !bytes.Equal(got, raw) {
				t.Fatalf("decompressed bytes mismatch: got=%d want=%d", len(got), len(raw))
			}
		})
	}

	t.Run("downstream write error propagates cleanly without deadlock", func(t *testing.T) {
		wantErr := errors.New("disk full")
		dst := &failAfterNWriter{limit: 64 * 1024, err: wantErr}
		w := newParallelGzipWriter(dst)
		payload := []byte(makeRealisticMixedBundle(4*parallelGzipBlockSize, 99))
		_, writeErr := w.Write(payload)
		closeErr := w.Close()
		if !errors.Is(writeErr, wantErr) && !errors.Is(closeErr, wantErr) {
			t.Fatalf("expected disk full error, got writeErr=%v closeErr=%v", writeErr, closeErr)
		}
	})

	t.Run("abort mid-stream exits workers cleanly", func(t *testing.T) {
		w := newParallelGzipWriter(io.Discard)
		payload := []byte(makeRealisticMixedBundle(3*parallelGzipBlockSize+512, 42))
		if _, err := w.Write(payload); err != nil {
			t.Fatalf("Write: %v", err)
		}
		w.Abort()
		w.Abort()
	})
}
