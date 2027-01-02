package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestComputeFastPathParity(t *testing.T) {
	t.Parallel()

	t.Run("normalizeLF", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name string
			in   string
			want string
		}{
			{"empty", "", ""},
			{"lf_only", "a\nb\nc\n", "a\nb\nc\n"},
			{"crlf", "a\r\nb\r\nc\r\n", "a\nb\nc\n"},
			{"cr_only", "a\rb\rc\r", "a\nb\nc\n"},
			{"mixed", "a\r\nb\rc\nd\r\r\ne", "a\nb\nc\nd\n\ne"},
		}
		for _, tc := range cases {
			got := string(normalizeLF([]byte(tc.in)))
			if got != tc.want {
				t.Errorf("%s: normalizeLF(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
			}
		}
	})

	t.Run("normalizeForJSONParity", func(t *testing.T) {
		t.Parallel()
		now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
		var yamlBinary map[string]any
		if err := yaml.Unmarshal([]byte("bin: !!binary /+8=\n"), &yamlBinary); err != nil {
			t.Fatalf("yaml binary unmarshal: %v", err)
		}
		samples := []any{
			nil,
			true,
			false,
			"hello",
			string([]byte{0xff, 0xfe, 'a'}),
			0,
			-42,
			int64(9007199254740993),
			uint64(18446744073709551615),
			3.14159,
			1e-7,
			1e-6,
			1e6,
			1e20,
			1e21,
			math.Copysign(0, -1),
			float32(1.5),
			float32(1e6),
			json.Number("12345678901234567890"),
			json.Number(""),
			now,
			yamlBinary,
			map[string]any(nil),
			[]any(nil),
			map[string]any{
				string([]byte{0xff}): "first",
				string([]byte{0xfe}): "second",
			},
			map[string]any{
				"int":   7,
				"float": 1e6,
				"time":  now,
				"empty": json.Number(""),
				"bad":   string([]byte{'x', 0x80, 'y'}),
				"list":  []any{"a", int32(9), uint16(3), float32(1e6), map[string]any{"nested": true}},
			},
			struct {
				A string `json:"a"`
				B int    `json:"b"`
			}{A: "x", B: 2},
		}
		for i, sample := range samples {
			got, err := normalizeForJSON(sample)
			want, wantErr := normalizeForJSONSlow(sample)
			if (err != nil) != (wantErr != nil) {
				t.Fatalf("sample[%d]: err=%v wantErr=%v", i, err, wantErr)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("sample[%d]: got %#v (%T), want %#v (%T)", i, got, got, want, want)
			}
		}
		for _, bad := range []any{
			math.NaN(),
			math.Inf(1),
			math.Inf(-1),
			float32(math.NaN()),
			json.Number("01"),
			json.Number("NaN"),
			json.Number("1e"),
			map[string]any{"nested": json.Number("01")},
			[]any{json.Number("NaN")},
		} {
			if _, err := normalizeForJSON(bad); err == nil {
				t.Errorf("expected error for invalid JSON value %#v", bad)
			}
		}
	})

	t.Run("parseStrictYAMLDocParity", func(t *testing.T) {
		t.Parallel()
		for _, raw := range []string{"", "   \n\t\n"} {
			m, doc, err := parseStrictYAMLDoc([]byte(raw), "empty.yaml")
			if err != nil || len(m) != 0 || doc != nil {
				t.Fatalf("empty YAML %q: m=%v doc=%v err=%v", raw, m, doc, err)
			}
		}
		if _, _, err := parseStrictYAMLDoc([]byte("   \n# comment only\n"), "comment.yaml"); err == nil {
			t.Fatalf("expected comment-only YAML EOF error matching decodeStrictSingleYAML")
		}
		if _, _, err := parseStrictYAMLDoc([]byte("a: 1\n---\nb: 2\n"), "multi.yaml"); err == nil {
			t.Fatalf("expected multi-document YAML rejection")
		}
		if _, _, err := parseStrictYAMLDoc([]byte("a: 1\na: 2\n"), "dup.yaml"); err == nil {
			t.Fatalf("expected duplicate key rejection")
		}
		if _, _, err := parseStrictYAMLDoc([]byte("- item1\n- item2\n"), "seq.yaml"); err == nil {
			t.Fatalf("expected non-mapping top-level YAML rejection")
		}
		m, doc, err := parseStrictYAMLDoc([]byte("base: &b\n  k: v\nref: *b\n"), "alias.yaml")
		if err != nil || doc == nil {
			t.Fatalf("alias YAML failed: err=%v", err)
		}
		if ref, ok := m["ref"].(map[string]any); !ok || ref["k"] != "v" {
			t.Fatalf("unexpected alias map: %#v", m)
		}
	})

	t.Run("computeFactoryDigestParity", func(t *testing.T) {
		t.Parallel()
		tmp := t.TempDir()
		fdir := filepath.Join(tmp, ".factory")
		if err := os.MkdirAll(filepath.Join(fdir, "nested", "deep"), 0o750); err != nil {
			t.Fatal(err)
		}
		files := map[string][]byte{
			"empty.txt":            []byte(""),
			"factory.yaml":         []byte("name: test\r\nversion: 1\r\n"),
			"nested/deep/notes.md": []byte("line1\rline2\r"),
			"nested/plain.json":    []byte("{\"ok\":true}\n"),
		}
		for rel, content := range files {
			if err := os.WriteFile(filepath.Join(fdir, filepath.FromSlash(rel)), content, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		expectedOrder := []string{"empty.txt", "factory.yaml", "nested/deep/notes.md", "nested/plain.json"}
		expectedNormalized := map[string][]byte{
			"empty.txt":            []byte(""),
			"factory.yaml":         []byte("name: test\nversion: 1\n"),
			"nested/deep/notes.md": []byte("line1\nline2\n"),
			"nested/plain.json":    []byte("{\"ok\":true}\n"),
		}
		h := sha256.New()
		for _, rel := range expectedOrder {
			_, _ = h.Write([]byte(rel))
			_, _ = h.Write([]byte{0})
			_, _ = h.Write(expectedNormalized[rel])
			_, _ = h.Write([]byte{0})
		}
		wantDigest := "sha256:" + hex.EncodeToString(h.Sum(nil))
		gotDigest, err := computeFactoryDigest(fdir)
		if err != nil {
			t.Fatalf("computeFactoryDigest: %v", err)
		}
		if gotDigest != wantDigest {
			t.Fatalf("independent digest mismatch: got=%s want=%s", gotDigest, wantDigest)
		}

		snap, err := scanFactoryTree(fdir)
		if err != nil {
			t.Fatalf("scanFactoryTree: %v", err)
		}
		if err := os.WriteFile(filepath.Join(fdir, "late-added.yaml"), []byte("late: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(fdir, "nested", "plain.json")); err != nil {
			t.Fatal(err)
		}
		if snapDigest := computeFactoryDigestFromSnapshot(snap); snapDigest != wantDigest {
			t.Fatalf("snapshot digest drifted after post-capture filesystem mutation: got=%s want=%s", snapDigest, wantDigest)
		}
		if _, ok := snap.files["late-added.yaml"]; ok {
			t.Fatalf("late-added file must not appear in captured snapshot")
		}

		if err := os.Symlink(filepath.Join(fdir, "factory.yaml"), filepath.Join(fdir, "link.yaml")); err != nil {
			t.Fatal(err)
		}
		if _, err := scanFactoryTree(fdir); err == nil || !strings.Contains(err.Error(), "symlinks are forbidden") {
			t.Fatalf("expected symlink rejection, got: %v", err)
		}
	})

	t.Run("optionalReservedDirectoryRejectsRegularFile", func(t *testing.T) {
		t.Parallel()
		for _, reservedDir := range []string{"runners", "webhooks", "scorers", "automations", "benchmarks"} {
			t.Run(reservedDir, func(t *testing.T) {
				t.Parallel()
				repo := copyFactoryFixture(t)
				target := filepath.Join(repo, ".factory", reservedDir)
				if err := os.RemoveAll(target); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(target, []byte("not a directory\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				_, err := LoadAndValidateFactory(repo)
				if err == nil || !strings.Contains(err.Error(), "not a directory") {
					t.Fatalf("expected not-a-directory error for regular file at .factory/%s, got: %v", reservedDir, err)
				}
			})
		}
	})
}
