package imagebuild

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/opengent7/opengent/server/internal/domain"
)

type tarSpec struct {
	name     string
	typeflag byte
	mode     int64
	uid, gid int
	linkname string
	body     string
}

func makeRawTarBytes(tb testing.TB, specs ...tarSpec) []byte {
	tb.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, s := range specs {
		tf := s.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		mode := s.mode
		if mode == 0 {
			if tf == tar.TypeDir {
				mode = 0o755
			} else {
				mode = 0o644
			}
		}
		h := &tar.Header{
			Name:     s.name,
			Typeflag: tf,
			Mode:     mode,
			Uid:      s.uid,
			Gid:      s.gid,
			Linkname: s.linkname,
		}
		if tf == tar.TypeReg {
			h.Size = int64(len(s.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			tb.Fatal(err)
		}
		if tf == tar.TypeReg && len(s.body) > 0 {
			if _, err := tw.Write([]byte(s.body)); err != nil {
				tb.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		tb.Fatal(err)
	}
	return buf.Bytes()
}

func makeSpecLayer(tb testing.TB, specs ...tarSpec) v1.Layer {
	tb.Helper()
	raw := makeRawTarBytes(tb, specs...)
	l, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(raw)), nil
	}, tarball.WithMediaType(types.OCILayer))
	if err != nil {
		tb.Fatal(err)
	}
	return l
}

func baseIndexViaMutateExtract(ctx context.Context, img v1.Image) (domain.ImageBaseIndex, error) {
	idx := domain.ImageBaseIndex{Files: map[string]domain.ImageFileInfo{}}
	rc := mutate.Extract(img)
	defer func() { _ = rc.Close() }()
	tr := tar.NewReader(rc)
	for {
		if err := ctx.Err(); err != nil {
			return idx, err
		}
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return idx, fmt.Errorf("read base image: %w", err)
		}
		p := domain.CleanImagePath(h.Name)
		if p == "" {
			continue
		}
		switch {
		case p == "/etc/passwd" && h.Typeflag == tar.TypeReg:
			idx.Passwd, err = readSmall(tr, h.Size)
		case p == "/etc/group" && h.Typeflag == tar.TypeReg:
			idx.Group, err = readSmall(tr, h.Size)
		}
		if err != nil {
			return idx, err
		}
		if domain.ImageIndexRelevant(p) {
			idx.Files[p] = fileInfo(h)
		}
	}
	return idx, nil
}

func TestBaseIndexDifferentialAgainstMutateExtract(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	cases := []struct {
		name   string
		layers [][]tarSpec
	}{
		{
			name:   "empty image",
			layers: nil,
		},
		{
			name: "single layer with relevant and irrelevant entries",
			layers: [][]tarSpec{{
				{name: "etc", typeflag: tar.TypeDir, mode: 0o755},
				{name: "etc/passwd", body: "root:x:0:0::/root:/bin/sh\n"},
				{name: "etc/group", body: "root:x:0:\n"},
				{name: "opt", typeflag: tar.TypeDir, mode: 0o755},
				{name: "opt/opengent", typeflag: tar.TypeDir, mode: 0o755, uid: 1000, gid: 1000},
				{name: "opt/opengent/runtime/og-init", mode: 0o755, body: "init"},
				{name: "etc/ld.so.preload", body: "/lib/x.so"},
				{name: "usr/share/noise.txt", body: "ignored"},
			}},
		},
		{
			name: "multi-layer whiteouts and 3-layer delete recreate",
			layers: [][]tarSpec{
				{
					{name: "opt", typeflag: tar.TypeDir},
					{name: "opt/opengent", typeflag: tar.TypeDir},
					{name: "opt/opengent/old.bin", body: "old"},
					{name: "opt/opengent/sub", typeflag: tar.TypeDir},
					{name: "opt/opengent/sub/deep.bin", body: "deep"},
					{name: "opt/t3", typeflag: tar.TypeDir},
					{name: "opt/t3/keep.bin", body: "keep"},
					{name: "etc/passwd", body: "v0"},
					{name: "etc/group", body: "g0"},
				},
				{
					{name: "opt/.wh.opengent", body: ""},
					{name: "opt/t3/.wh.keep.bin", body: ""},
					{name: "etc/.wh.group", body: ""},
				},
				{
					{name: "opt/opengent", typeflag: tar.TypeDir, mode: 0o750, uid: 10001},
					{name: "opt/opengent/new.bin", mode: 0o755, body: "new"},
				},
			},
		},
		{
			name: "3-layer ancestor whiteout and recreate hides lower descendants",
			layers: [][]tarSpec{
				{
					{name: "opt", typeflag: tar.TypeDir},
					{name: "opt/opengent", typeflag: tar.TypeDir},
					{name: "opt/opengent/legacy", body: "legacy"},
				},
				{
					{name: ".wh.opt", body: ""},
				},
				{
					{name: "opt", typeflag: tar.TypeDir, mode: 0o755},
				},
			},
		},
		{
			name: "opaque dir hides lower children keeps same-layer siblings and lower dir",
			layers: [][]tarSpec{
				{
					{name: "etc", typeflag: tar.TypeDir, mode: 0o755},
					{name: "etc/t3code", typeflag: tar.TypeDir, mode: 0o755, uid: 0, gid: 0},
					{name: "etc/t3code/old-a.json", body: "a"},
					{name: "etc/t3code/nested", typeflag: tar.TypeDir},
					{name: "etc/t3code/nested/old-b.json", body: "b"},
					{name: "etc/passwd", body: "base-passwd"},
					{name: "etc/group", body: "base-group"},
					{name: "usr/share/old.txt", body: "old"},
				},
				{
					{name: "etc/t3code/sibling-before.json", body: "sb"},
					{name: "etc/t3code/.wh..wh..opq", body: ""},
					{name: "etc/t3code/sibling-after.json", body: "sa"},
					{name: "usr/share/.wh..wh..opq", body: ""},
					{name: "usr/share/new.txt", body: "new"},
				},
			},
		},
		{
			name: "root opaque dir hides all lower layers except root dir",
			layers: [][]tarSpec{
				{
					{name: ".", typeflag: tar.TypeDir, mode: 0o755},
					{name: "opt/opengent/old", body: "old"},
					{name: "etc/passwd", body: "old-passwd"},
					{name: "etc/group", body: "old-group"},
				},
				{
					{name: ".wh..wh..opq", body: ""},
					{name: "opt/t3/fresh", body: "fresh"},
					{name: "etc/passwd", body: "fresh-passwd"},
				},
			},
		},
		{
			name: "dir replaced by regular file tombstones lower descendants",
			layers: [][]tarSpec{
				{
					{name: "opt", typeflag: tar.TypeDir},
					{name: "opt/opengent", typeflag: tar.TypeDir},
					{name: "opt/opengent/bin/og-init", body: "init"},
					{name: "etc", typeflag: tar.TypeDir},
					{name: "etc/passwd", body: "root:x:0:0::/root:/bin/sh\n"},
					{name: "etc/group", body: "root:x:0:\n"},
					{name: "etc/t3code/policy.json", body: "{}"},
				},
				{
					{name: "opt/opengent", typeflag: tar.TypeReg, body: "now-a-file"},
					{name: "etc", typeflag: tar.TypeSymlink, linkname: "/tmp/etc"},
				},
			},
		},
		{
			name: "file replaced by dir with new child",
			layers: [][]tarSpec{
				{
					{name: "etc/t3code", typeflag: tar.TypeReg, body: "file-not-dir"},
				},
				{
					{name: "etc/t3code", typeflag: tar.TypeDir, mode: 0o755},
					{name: "etc/t3code/policy.json", body: `{"v":1}`},
				},
			},
		},
		{
			name: "symlinks hardlinks and unsafe relative link filtering",
			layers: [][]tarSpec{
				{
					{name: "opt/opengent/keep", typeflag: tar.TypeReg, body: "lower-keep"},
					{name: "opt/opengent/hard-keep", typeflag: tar.TypeReg, body: "lower-hard"},
					{name: "usr/local/bin/t3", typeflag: tar.TypeReg, body: "lower-t3"},
					{name: "etc/t3code/policy.json", typeflag: tar.TypeReg, body: "lower-policy"},
				},
				{
					{name: "opt/opengent/keep", typeflag: tar.TypeSymlink, linkname: "../../../etc/shadow"},
					{name: "opt/opengent/hard-keep", typeflag: tar.TypeLink, linkname: "../../../etc/shadow"},
					{name: "opt/opengent/winlink", typeflag: tar.TypeSymlink, linkname: "C:/Windows/System32"},
					{name: "opt/opengent/rel-ok", typeflag: tar.TypeSymlink, linkname: "../t3/bin"},
					{name: "usr/local/bin/t3", typeflag: tar.TypeSymlink, linkname: "/opt/t3/bin/t3"},
					{name: "etc/t3code/hard-ok", typeflag: tar.TypeLink, linkname: "etc/t3code/policy.json"},
				},
			},
		},
		{
			name: "passwd and group overrides including empty file symlink and dir",
			layers: [][]tarSpec{
				{
					{name: "etc/passwd", body: "root:x:0:0::/root:/bin/sh\n"},
					{name: "etc/group", body: "root:x:0:\n"},
				},
				{
					{name: "etc/passwd", body: ""},
					{name: "etc/group", typeflag: tar.TypeSymlink, linkname: "/etc/group.real"},
				},
			},
		},
		{
			name: "passwd replaced by dir hides lower regular file",
			layers: [][]tarSpec{
				{
					{name: "etc/passwd", body: "root:x:0:0::/root:/bin/sh\n"},
					{name: "etc/group", body: "root:x:0:\n"},
				},
				{
					{name: "etc/passwd", typeflag: tar.TypeDir},
					{name: "etc/group", body: "root:x:0:\nagent:x:10001:\n"},
				},
			},
		},
		{
			name: "leading dot-slash and trailing slash normalization",
			layers: [][]tarSpec{
				{
					{name: "./etc/", typeflag: tar.TypeDir, mode: 0o755},
					{name: "./etc/passwd", body: "passwd-v1"},
					{name: "./opt//opengent/./bin/tool", mode: 0o755, body: "tool"},
					{name: "./etc/ld.so.preload", body: "preload"},
				},
				{
					{name: "./etc/.wh.ld.so.preload", body: ""},
					{name: "./etc/group", body: "group-v1"},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			layers := make([]v1.Layer, 0, len(tc.layers))
			for _, specs := range tc.layers {
				layers = append(layers, makeSpecLayer(t, specs...))
			}
			img, err := mutate.AppendLayers(empty.Image, layers...)
			if err != nil {
				t.Fatal(err)
			}
			want, err := baseIndexViaMutateExtract(ctx, img)
			if err != nil {
				t.Fatalf("mutate.Extract reference failed: %v", err)
			}
			got, err := BaseIndex(ctx, img)
			if err != nil {
				t.Fatalf("BaseIndex failed: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("BaseIndex mismatch:\ngot:  %+v\nwant: %+v", got, want)
			}

			dir := t.TempDir()
			layoutDir := filepath.Join(dir, Layout)
			dg, err := writeLayout(layoutDir, img)
			if err != nil {
				t.Fatal(err)
			}
			dgPath := filepath.Join(dir, Digest)
			if err := os.WriteFile(dgPath, []byte(dg), 0o600); err != nil {
				t.Fatal(err)
			}
			localImg, err := openLayoutImage(layoutDir, dgPath)
			if err != nil {
				t.Fatal(err)
			}
			gotLayout, err := BaseIndex(ctx, localImg)
			if err != nil {
				t.Fatalf("BaseIndex on OCI layout failed: %v", err)
			}
			if !reflect.DeepEqual(gotLayout, want) {
				t.Fatalf("BaseIndex on OCI layout mismatch:\ngot:  %+v\nwant: %+v", gotLayout, want)
			}
		})
	}
}

func TestBaseIndexSameLayerEffectiveSemantics(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("duplicate entries last wins for metadata and account files", func(t *testing.T) {
		t.Parallel()
		img, err := mutate.AppendLayers(empty.Image,
			makeSpecLayer(t,
				tarSpec{name: "etc/passwd", body: "lower-passwd"},
				tarSpec{name: "etc/group", body: "lower-group"},
				tarSpec{name: "opt/opengent/bin/tool", mode: 0o700, uid: 1, gid: 1, body: "lower"},
			),
			makeSpecLayer(t,
				tarSpec{name: "./etc/passwd", body: "first-passwd"},
				tarSpec{name: "etc/passwd", body: "second-passwd"},
				tarSpec{name: "./etc/group", body: "first-group"},
				tarSpec{name: "etc/group", body: "second-group"},
				tarSpec{name: "./opt//opengent/./bin/tool", mode: 0o755, uid: 10, gid: 10, body: "first"},
				tarSpec{name: "opt/opengent/bin/tool", mode: 0o600, uid: 20, gid: 30, body: "second"},
			),
		)
		if err != nil {
			t.Fatal(err)
		}
		got, err := BaseIndex(ctx, img)
		if err != nil {
			t.Fatalf("BaseIndex failed: %v", err)
		}
		if got.Passwd != "second-passwd" {
			t.Fatalf("Passwd = %q, want %q", got.Passwd, "second-passwd")
		}
		if got.Group != "second-group" {
			t.Fatalf("Group = %q, want %q", got.Group, "second-group")
		}
		fi, ok := got.Files["/opt/opengent/bin/tool"]
		if !ok {
			t.Fatalf("missing /opt/opengent/bin/tool in %+v", got.Files)
		}
		if fi.Mode != 0o600 || fi.UID != 20 || fi.GID != 30 {
			t.Fatalf("tool metadata = %+v, want mode=0600 uid=20 gid=30", fi)
		}
	})

	t.Run("same layer whiteout applies only to lower layers regardless of order", func(t *testing.T) {
		t.Parallel()
		img, err := mutate.AppendLayers(empty.Image,
			makeSpecLayer(t,
				tarSpec{name: "etc/passwd", body: "lower-passwd"},
				tarSpec{name: "etc/group", body: "lower-group"},
				tarSpec{name: "opt/opengent/a", mode: 0o644, body: "a0"},
				tarSpec{name: "opt/opengent/b", mode: 0o644, body: "b0"},
				tarSpec{name: "opt/opengent/deleted", mode: 0o644, body: "d0"},
			),
			makeSpecLayer(t,
				tarSpec{name: "etc/.wh.passwd", body: ""},
				tarSpec{name: "etc/passwd", body: "upper-passwd"},
				tarSpec{name: "etc/group", body: "upper-group"},
				tarSpec{name: "etc/.wh.group", body: ""},
				tarSpec{name: "opt/opengent/.wh.a", body: ""},
				tarSpec{name: "opt/opengent/a", mode: 0o750, body: "a1"},
				tarSpec{name: "opt/opengent/b", mode: 0o700, body: "b1"},
				tarSpec{name: "opt/opengent/.wh.b", body: ""},
				tarSpec{name: "opt/opengent/.wh.deleted", body: ""},
			),
		)
		if err != nil {
			t.Fatal(err)
		}
		got, err := BaseIndex(ctx, img)
		if err != nil {
			t.Fatalf("BaseIndex failed: %v", err)
		}
		if got.Passwd != "upper-passwd" {
			t.Fatalf("Passwd = %q, want %q", got.Passwd, "upper-passwd")
		}
		if got.Group != "upper-group" {
			t.Fatalf("Group = %q, want %q", got.Group, "upper-group")
		}
		if got.Files["/opt/opengent/a"].Mode != 0o750 {
			t.Fatalf("/opt/opengent/a = %+v, want mode 0750", got.Files["/opt/opengent/a"])
		}
		if got.Files["/opt/opengent/b"].Mode != 0o700 {
			t.Fatalf("/opt/opengent/b = %+v, want mode 0700", got.Files["/opt/opengent/b"])
		}
		if _, exists := got.Files["/opt/opengent/deleted"]; exists {
			t.Fatalf("/opt/opengent/deleted should be whited out")
		}
	})

	t.Run("same layer dir whiteout and recreate hides lower descendants", func(t *testing.T) {
		t.Parallel()
		img, err := mutate.AppendLayers(empty.Image,
			makeSpecLayer(t,
				tarSpec{name: "opt/opengent", typeflag: tar.TypeDir, mode: 0o755},
				tarSpec{name: "opt/opengent/old", body: "old"},
			),
			makeSpecLayer(t,
				tarSpec{name: "opt/opengent/new", mode: 0o755, body: "new"},
				tarSpec{name: "opt/.wh.opengent", body: ""},
				tarSpec{name: "opt/opengent", typeflag: tar.TypeDir, mode: 0o750},
			),
		)
		if err != nil {
			t.Fatal(err)
		}
		got, err := BaseIndex(ctx, img)
		if err != nil {
			t.Fatalf("BaseIndex failed: %v", err)
		}
		if _, ok := got.Files["/opt/opengent/old"]; ok {
			t.Fatalf("lower-layer /opt/opengent/old must be hidden")
		}
		if got.Files["/opt/opengent"].Mode != 0o750 {
			t.Fatalf("/opt/opengent = %+v, want mode 0750", got.Files["/opt/opengent"])
		}
		if got.Files["/opt/opengent/new"].Mode != 0o755 {
			t.Fatalf("/opt/opengent/new = %+v, want mode 0755", got.Files["/opt/opengent/new"])
		}
	})

	t.Run("same layer account file overrides oversized or regular with non-regular", func(t *testing.T) {
		t.Parallel()
		big := strings.Repeat("x", maxAccountFile+10)
		imgValidLast, err := mutate.AppendLayers(empty.Image,
			makeSpecLayer(t,
				tarSpec{name: "etc/passwd", body: big},
				tarSpec{name: "etc/passwd", body: "small-valid"},
				tarSpec{name: "etc/group", body: "group-reg"},
				tarSpec{name: "etc/group", typeflag: tar.TypeSymlink, linkname: "/etc/group.real"},
			),
		)
		if err != nil {
			t.Fatal(err)
		}
		got, err := BaseIndex(ctx, imgValidLast)
		if err != nil {
			t.Fatalf("BaseIndex failed when valid passwd overrides oversized: %v", err)
		}
		if got.Passwd != "small-valid" {
			t.Fatalf("Passwd = %q, want %q", got.Passwd, "small-valid")
		}
		if got.Group != "" {
			t.Fatalf("Group = %q, want empty when later symlink overwrites regular file", got.Group)
		}

		imgOversizedLast, err := mutate.AppendLayers(empty.Image,
			makeSpecLayer(t,
				tarSpec{name: "etc/passwd", body: "small-first"},
				tarSpec{name: "etc/passwd", body: big},
			),
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := BaseIndex(ctx, imgOversizedLast); err == nil {
			t.Fatalf("expected error when last same-layer passwd exceeds maxAccountFile")
		}
	})
}

func TestBaseIndexMixedLeadingSlashNormalization(t *testing.T) {
	t.Parallel()
	img, err := mutate.AppendLayers(empty.Image,
		makeSpecLayer(t,
			tarSpec{name: "/etc/passwd", body: "lower"},
			tarSpec{name: "/opt/opengent/old", body: "old"},
		),
		makeSpecLayer(t,
			tarSpec{name: "etc/passwd", body: "upper"},
			tarSpec{name: "opt/opengent/.wh.old", body: ""},
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	got, err := BaseIndex(t.Context(), img)
	if err != nil {
		t.Fatal(err)
	}
	if got.Passwd != "upper" {
		t.Fatalf("got Passwd=%q, want %q", got.Passwd, "upper")
	}
	if _, exists := got.Files["/opt/opengent/old"]; exists {
		t.Fatalf("expected /opt/opengent/old to be whited out: %+v", got.Files)
	}
}

type digestCheckReader struct {
	r      io.Reader
	hash   io.Writer
	sum    func() string
	expect string
}

func (d *digestCheckReader) Read(p []byte) (int, error) {
	n, err := d.r.Read(p)
	if n > 0 {
		_, _ = d.hash.Write(p[:n])
	}
	if errors.Is(err, io.EOF) {
		got := d.sum()
		if got != d.expect {
			return n, fmt.Errorf("checksum mismatch: got %s, want %s", got, d.expect)
		}
	}
	return n, err
}

func (d *digestCheckReader) Close() error { return nil }

type digestVerifyingLayer struct {
	v1.Layer
	tarBytes  []byte
	expectHex string
}

func (l *digestVerifyingLayer) Uncompressed() (io.ReadCloser, error) {
	h := sha256.New()
	return &digestCheckReader{
		r:      bytes.NewReader(l.tarBytes),
		hash:   h,
		sum:    func() string { return hex.EncodeToString(h.Sum(nil)) },
		expect: l.expectHex,
	}, nil
}

type customLayersImage struct {
	v1.Image
	layers []v1.Layer
}

func (c customLayersImage) Layers() ([]v1.Layer, error) { return c.layers, nil }

func TestBaseIndexRejectsCorruptLayerDigest(t *testing.T) {
	t.Parallel()
	goodTar := makeRawTarBytes(t,
		tarSpec{name: "etc/passwd", body: "root:x:0:0::/root:/bin/sh\n"},
		tarSpec{name: "opt/opengent/tool", body: "ok"},
	)
	goodSum := sha256.Sum256(goodTar)
	goodHex := hex.EncodeToString(goodSum[:])
	badHex := strings.Repeat("00", 32)

	t.Run("valid digest succeeds", func(t *testing.T) {
		img := customLayersImage{
			Image: empty.Image,
			layers: []v1.Layer{
				&digestVerifyingLayer{tarBytes: goodTar, expectHex: goodHex},
			},
		}
		idx, err := BaseIndex(t.Context(), img)
		if err != nil {
			t.Fatalf("expected valid digest to pass, got %v", err)
		}
		if idx.Passwd == "" {
			t.Fatal("expected passwd to be populated")
		}
	})

	t.Run("single corrupt layer rejected after drain", func(t *testing.T) {
		img := customLayersImage{
			Image: empty.Image,
			layers: []v1.Layer{
				&digestVerifyingLayer{tarBytes: goodTar, expectHex: badHex},
			},
		}
		_, err := BaseIndex(t.Context(), img)
		if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
			t.Fatalf("expected checksum mismatch error, got %v", err)
		}
	})

	t.Run("corrupt lower layer in multi-layer image rejected", func(t *testing.T) {
		upperTar := makeRawTarBytes(t, tarSpec{name: "usr/share/foo", body: "bar"})
		upperSum := sha256.Sum256(upperTar)
		img := customLayersImage{
			Image: empty.Image,
			layers: []v1.Layer{
				&digestVerifyingLayer{tarBytes: goodTar, expectHex: badHex},
				&digestVerifyingLayer{tarBytes: upperTar, expectHex: hex.EncodeToString(upperSum[:])},
				&digestVerifyingLayer{tarBytes: upperTar, expectHex: hex.EncodeToString(upperSum[:])},
			},
		}
		_, err := BaseIndex(t.Context(), img)
		if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
			t.Fatalf("expected checksum mismatch error, got %v", err)
		}
	})
}

func TestBaseIndexRejectsUnsafeTarPaths(t *testing.T) {
	t.Parallel()
	badPaths := []string{"../evil", "a/../../evil", `\evil`, "C:/evil", `foo\..\..\bar`}
	for _, p := range badPaths {
		t.Run(p, func(t *testing.T) {
			t.Parallel()
			img, err := mutate.AppendLayers(empty.Image,
				makeSpecLayer(t, tarSpec{name: p, body: "x"}),
				makeSpecLayer(t, tarSpec{name: "etc/passwd", body: "root:x:0:0::/root:/bin/sh\n"}),
			)
			if err != nil {
				t.Fatal(err)
			}
			_, err = BaseIndex(t.Context(), img)
			if err == nil || !strings.Contains(err.Error(), "unsafe tar path") {
				t.Fatalf("expected unsafe tar path error for %q, got %v", p, err)
			}
		})
	}
}

func TestBaseIndexAccountFileSizeBounds(t *testing.T) {
	t.Parallel()
	oversized := strings.Repeat("a", maxAccountFile+1)

	t.Run("winning oversized passwd fails", func(t *testing.T) {
		img, err := mutate.AppendLayers(empty.Image, makeSpecLayer(t, tarSpec{name: "etc/passwd", body: oversized}))
		if err != nil {
			t.Fatal(err)
		}
		_, err = BaseIndex(t.Context(), img)
		if err == nil || !strings.Contains(err.Error(), "account file too large") {
			t.Fatalf("expected account file too large error, got %v", err)
		}
	})

	t.Run("overridden oversized lower passwd succeeds", func(t *testing.T) {
		img, err := mutate.AppendLayers(empty.Image,
			makeSpecLayer(t, tarSpec{name: "etc/passwd", body: oversized}),
			makeSpecLayer(t, tarSpec{name: "etc/passwd", body: "root:x:0:0::/root:/bin/sh\n"}),
		)
		if err != nil {
			t.Fatal(err)
		}
		idx, err := BaseIndex(t.Context(), img)
		if err != nil {
			t.Fatalf("expected overridden oversized lower passwd to succeed, got %v", err)
		}
		if idx.Passwd != "root:x:0:0::/root:/bin/sh\n" {
			t.Fatalf("unexpected passwd: %q", idx.Passwd)
		}
	})

	t.Run("whited out oversized lower passwd succeeds", func(t *testing.T) {
		img, err := mutate.AppendLayers(empty.Image,
			makeSpecLayer(t, tarSpec{name: "etc/passwd", body: oversized}),
			makeSpecLayer(t, tarSpec{name: "etc/.wh.passwd", body: ""}),
		)
		if err != nil {
			t.Fatal(err)
		}
		idx, err := BaseIndex(t.Context(), img)
		if err != nil {
			t.Fatalf("expected whited out oversized lower passwd to succeed, got %v", err)
		}
		if idx.Passwd != "" {
			t.Fatalf("expected empty passwd, got %q", idx.Passwd)
		}
	})
}

func TestBaseIndexContextCanceled(t *testing.T) {
	t.Parallel()
	img, err := mutate.AppendLayers(empty.Image,
		makeSpecLayer(t, tarSpec{name: "etc/passwd", body: "root:x:0:0::/root:/bin/sh\n"}),
		makeSpecLayer(t, tarSpec{name: "opt/opengent/tool", body: "ok"}),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = BaseIndex(ctx, img)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}
