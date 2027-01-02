package imagebuild

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/opengent7/opengent/server/internal/domain"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

func TestSmokeScriptOptionalCLIs(t *testing.T) {
	t.Parallel()

	writeExec := func(t *testing.T, path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil { //nolint:gosec // 测试可执行脚本
			t.Fatal(err)
		}
	}

	setupBase := func(t *testing.T, modular bool) (root, optDir, localBin string) {
		t.Helper()
		root = t.TempDir()
		optDir = filepath.Join(root, "opt", "opengent")
		localBin = filepath.Join(root, "usr", "local", "bin")
		if err := os.MkdirAll(localBin, 0o750); err != nil {
			t.Fatal(err)
		}
		if modular {
			if err := os.MkdirAll(filepath.Join(optDir, "runtime.d", "cli"), 0o750); err != nil {
				t.Fatal(err)
			}
		}
		writeExec(t, filepath.Join(optDir, "runtime", "og-init"), `printf '{"name":"t3","status":"pass"}\n'`)
		writeExec(t, filepath.Join(optDir, "runtime", "runtime-agent"), `exit 0`)
		writeExec(t, filepath.Join(localBin, "t3"), `echo "t3 v0.1.15"`)
		writeExec(t, filepath.Join(localBin, "node"), `echo "v24.22.0"`)
		writeExec(t, filepath.Join(localBin, "bash"), `echo "`+filepath.Join(localBin, "t3")+`"`)
		writeExec(t, filepath.Join(optDir, "bin", "codex"), `exit 127`)
		writeExec(t, filepath.Join(optDir, "bin", "claude"), `exit 127`)
		return root, optDir, localBin
	}

	runSmoke := func(t *testing.T, optDir, localBin string, includeWrapperOnPath bool) (string, error) {
		t.Helper()
		script := SmokeScript(nil)
		script = strings.ReplaceAll(script, "/opt/opengent", optDir)
		script = strings.ReplaceAll(script, "/usr/local/bin", localBin)
		pathVal := localBin + ":/usr/bin:/bin"
		if includeWrapperOnPath {
			pathVal = filepath.Join(optDir, "bin") + ":" + pathVal
		}
		cmd := exec.Command("/bin/sh", "-c", script) //nolint:gosec // 测试执行受控 SmokeScript
		cmd.Env = []string{"PATH=" + pathVal, "TMPDIR=" + t.TempDir()}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	t.Run("modular codex-only skips missing claude and passes", func(t *testing.T) {
		t.Parallel()
		_, optDir, localBin := setupBase(t, true)
		if err := os.WriteFile(filepath.Join(optDir, "runtime.d", "cli", "codex.json"), []byte(`{"key":"codex","version":"0.162.1"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		writeExec(t, filepath.Join(localBin, "codex"), `echo "codex-cli 0.162.1"`)

		out, err := runSmoke(t, optDir, localBin, false)
		if err != nil {
			t.Fatalf("expected smoke pass, got %v:\n%s", err, out)
		}
		if !strings.Contains(out, "[smoke] ok   codex: codex-cli 0.162.1") || !strings.Contains(out, "[smoke] skip claude: not installed") {
			t.Fatalf("unexpected smoke output:\n%s", out)
		}
	})

	t.Run("modular base skips both even when wrappers are on PATH", func(t *testing.T) {
		t.Parallel()
		_, optDir, localBin := setupBase(t, true)

		out, err := runSmoke(t, optDir, localBin, true)
		if err != nil {
			t.Fatalf("expected smoke pass, got %v:\n%s", err, out)
		}
		if !strings.Contains(out, "[smoke] skip codex: not installed") || !strings.Contains(out, "[smoke] skip claude: not installed") {
			t.Fatalf("unexpected smoke output:\n%s", out)
		}
	})

	t.Run("modular codex-only fails when selected codex binary is broken", func(t *testing.T) {
		t.Parallel()
		_, optDir, localBin := setupBase(t, true)
		if err := os.WriteFile(filepath.Join(optDir, "runtime.d", "cli", "codex.json"), []byte(`{"key":"codex","version":"0.162.1"}`), 0o600); err != nil {
			t.Fatal(err)
		}

		out, err := runSmoke(t, optDir, localBin, false)
		if err == nil {
			t.Fatalf("expected smoke failure when declared codex is missing:\n%s", out)
		}
		if !strings.Contains(out, "[smoke] FAIL codex:") {
			t.Fatalf("expected codex failure in output:\n%s", out)
		}
	})

	t.Run("modular base runs tenant-installed claude binary", func(t *testing.T) {
		t.Parallel()
		_, optDir, localBin := setupBase(t, true)
		writeExec(t, filepath.Join(localBin, "claude"), `echo "2.1.300 (Claude Code)"`)

		out, err := runSmoke(t, optDir, localBin, false)
		if err != nil {
			t.Fatalf("expected smoke pass, got %v:\n%s", err, out)
		}
		if !strings.Contains(out, "[smoke] skip codex: not installed") || !strings.Contains(out, "[smoke] ok   claude: 2.1.300") {
			t.Fatalf("unexpected smoke output:\n%s", out)
		}
	})

	t.Run("legacy monolithic runtime requires both codex and claude", func(t *testing.T) {
		t.Parallel()
		_, optDir, localBin := setupBase(t, false)
		writeExec(t, filepath.Join(localBin, "codex"), `echo "codex-cli 0.162.1"`)

		out, err := runSmoke(t, optDir, localBin, false)
		if err == nil {
			t.Fatalf("expected legacy runtime without claude to fail:\n%s", out)
		}
		if !strings.Contains(out, "[smoke] FAIL claude:") {
			t.Fatalf("expected claude failure in output:\n%s", out)
		}
	})
}

type referenceTrivyReport struct {
	Results []struct {
		Target          string `json:"Target"`
		Type            string `json:"Type"`
		Vulnerabilities []struct {
			VulnerabilityID  string `json:"VulnerabilityID"`
			PkgName          string `json:"PkgName"`
			InstalledVersion string `json:"InstalledVersion"`
			FixedVersion     string `json:"FixedVersion"`
			Severity         string `json:"Severity"`
			Status           string `json:"Status"`
			Title            string `json:"Title"`
			Layer            struct {
				DiffID string `json:"DiffID"`
			} `json:"Layer"`
		} `json:"Vulnerabilities"`
	} `json:"Results"`
}

func parseTrivyReportReference(raw []byte, baseDiffIDs []string) (*tunnelv1.ImageScanResult, error) {
	var rep referenceTrivyReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		return nil, err
	}
	out := &tunnelv1.ImageScanResult{Ok: true}
	var all []*tunnelv1.ImageVulnerability
	for _, res := range rep.Results {
		for _, v := range res.Vulnerabilities {
			all = append(all, &tunnelv1.ImageVulnerability{
				Id: clip(v.VulnerabilityID, 64), Pkg: clip(v.PkgName, 256), Installed: clip(v.InstalledVersion, 128),
				Fixed: clip(v.FixedVersion, 256), Severity: domain.NormalizeSeverity(v.Severity), Status: clip(v.Status, 32),
				Base:   v.Layer.DiffID != "" && slices.Contains(baseDiffIDs, v.Layer.DiffID),
				Target: clip(res.Target, 256), Type: clip(res.Type, 32), Title: clip(v.Title, 200),
			})
		}
	}
	slices.SortStableFunc(all, func(a, b *tunnelv1.ImageVulnerability) int {
		if a.GetBase() != b.GetBase() {
			if a.GetBase() {
				return 1
			}
			return -1
		}
		if d := domain.SeverityRank(b.GetSeverity()) - domain.SeverityRank(a.GetSeverity()); d != 0 {
			return d
		}
		return strings.Compare(a.GetId(), b.GetId())
	})
	out.Total = int32(min(len(all), 1<<30)) //nolint:gosec // bounded in test helper
	if len(all) > MaxReportedVulns {
		all, out.Truncated = all[:MaxReportedVulns], true
	}
	out.Vulnerabilities = all
	return out, nil
}

func TestParseTrivyReportReaderDifferentialTable(t *testing.T) {
	t.Parallel()
	baseIDs := []string{"sha256:base1", "sha256:base2"}
	longUTF8 := strings.Repeat("é", 160)

	validCases := []struct {
		name    string
		raw     string
		baseIDs []string
	}{
		{name: "null root", raw: `null`, baseIDs: baseIDs},
		{name: "null root with whitespace", raw: "  \n\t null \r\n ", baseIDs: baseIDs},
		{name: "empty object", raw: `{}`, baseIDs: baseIDs},
		{name: "results null", raw: `{"Results":null}`, baseIDs: baseIDs},
		{name: "results empty", raw: `{"Results":[]}`, baseIDs: baseIDs},
		{name: "results with null element", raw: `{"Results":[null,{},{"Target":"t","Vulnerabilities":null},{"Target":"t2","Vulnerabilities":[]}]}`, baseIDs: baseIDs},
		{name: "unknown top-level keys and huge exponent", raw: `{"SchemaVersion":2,"BigNum":1e1000,"Metadata":{"OS":{"Name":"debian"},"Arr":[1,true,null,{"k":"v"}]},"Results":[{"Target":"img","Type":"debian","Packages":[{"ID":"p1"}],"Vulnerabilities":[{"VulnerabilityID":"CVE-2026-0001","PkgName":"libc","Severity":"high","Layer":{"DiffID":"sha256:base1"}}]}],"TrailingKey":{"x":[1,2,3]}}`, baseIDs: baseIDs},
		{name: "target and type after vulnerabilities", raw: `{"Results":[{"Vulnerabilities":[{"VulnerabilityID":"CVE-2026-0002","PkgName":"pkg","Severity":"CRITICAL","Title":"boom","Layer":{"DiffID":"sha256:added"}}],"Type":"alpine","Target":"after-target"}]}`, baseIDs: baseIDs},
		{name: "duplicate target and type last wins and null noop", raw: `{"Results":[{"Target":"first","Type":"first-type","Vulnerabilities":[{"VulnerabilityID":"CVE-2026-0003","Severity":"MEDIUM"}],"target":"second","Target":null,"type":"second-type","Type":null}]}`, baseIDs: baseIDs},
		{name: "case insensitive fields and unicode escapes", raw: `{"r\u0065sults":[{"tArGeT":"img","tYpE":"deb","vUlNeRaBiLiTiEs":[{"vulnerabilityid":"CVE-1","pkgname":"p","installedversion":"1","fixedversion":"2","severity":"critical","status":"fixed","title":"t","layer":{"diffid":"sha256:base2"}}]}]}`, baseIDs: baseIDs},
		{name: "duplicate results last wins", raw: `{"Results":[{"Target":"a","Vulnerabilities":[{"VulnerabilityID":"CVE-OLD","Severity":"CRITICAL"}]}],"results":[{"Target":"b","Vulnerabilities":[{"VulnerabilityID":"CVE-NEW","Severity":"LOW"}]}]}`, baseIDs: baseIDs},
		{name: "duplicate results overridden by null", raw: `{"Results":[{"Target":"a","Vulnerabilities":[{"VulnerabilityID":"CVE-OLD","Severity":"CRITICAL"}]}],"Results":null}`, baseIDs: baseIDs},
		{name: "duplicate results overridden by empty", raw: `{"Results":[{"Target":"a","Vulnerabilities":[{"VulnerabilityID":"CVE-OLD","Severity":"CRITICAL"}]}],"Results":[]}`, baseIDs: baseIDs},
		{name: "duplicate vulnerabilities in same result", raw: `{"Results":[{"Target":"a","Type":"deb","Vulnerabilities":[{"VulnerabilityID":"CVE-1","Severity":"CRITICAL"}],"Vulnerabilities":[{"VulnerabilityID":"CVE-2","Severity":"HIGH"}]}]}`, baseIDs: baseIDs},
		{name: "duplicate vulnerabilities overridden by null", raw: `{"Results":[{"Target":"a","Vulnerabilities":[{"VulnerabilityID":"CVE-1"}]},{"Target":"b","Vulnerabilities":[{"VulnerabilityID":"CVE-2"}],"Vulnerabilities":null}]}`, baseIDs: baseIDs},
		{name: "null vulnerability element and null layer", raw: `{"Results":[{"Target":"a","Type":"deb","Vulnerabilities":[null,{"VulnerabilityID":"CVE-1","Layer":null},{"VulnerabilityID":"CVE-2","Layer":{"DiffID":null}}]}]}`, baseIDs: baseIDs},
		{name: "empty baseDiffIDs and empty diffID", raw: `{"Results":[{"Target":"a","Vulnerabilities":[{"VulnerabilityID":"CVE-1","Layer":{"DiffID":""}}]}]}`, baseIDs: []string{""}},
		{name: "duplicate layer and escaped quotes fallback", raw: `{"Results":[{"Target":"a","Type":"deb","Vulnerabilities":[{"VulnerabilityID":"CVE-ESC","PkgName":"p","Title":"quoted \"title\" \u0041","Severity":"high","Layer":{"DiffID":"sha256:base1"},"layer":{},"Layer":null},{"VulnerabilityID":"CVE-PLAIN","PkgName":"p2","Title":"plain","Severity":"LOW","Layer":{"DiffID":"sha256:base2"}}]}]}`, baseIDs: baseIDs},
		{name: "clipping long utf8 fields", raw: fmt.Sprintf(`{"Results":[{"Target":%q,"Type":%q,"Vulnerabilities":[{"VulnerabilityID":%q,"PkgName":%q,"InstalledVersion":%q,"FixedVersion":%q,"Severity":"bogus","Status":%q,"Title":%q}]}]}`, longUTF8, longUTF8, longUTF8, longUTF8, longUTF8, longUTF8, longUTF8, longUTF8), baseIDs: nil},
	}

	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want, wantErr := parseTrivyReportReference([]byte(tc.raw), tc.baseIDs)
			if wantErr != nil {
				t.Fatalf("reference failed unexpectedly: %v", wantErr)
			}
			got, gotErr := ParseTrivyReportReader(strings.NewReader(tc.raw), tc.baseIDs)
			if gotErr != nil {
				t.Fatalf("ParseTrivyReportReader failed: %v", gotErr)
			}
			if !proto.Equal(got, want) {
				t.Fatalf("mismatch:\ngot:  %+v\nwant: %+v", got, want)
			}
			gotBytes, gotBytesErr := ParseTrivyReport([]byte(tc.raw), tc.baseIDs)
			if gotBytesErr != nil || !proto.Equal(gotBytes, want) {
				t.Fatalf("ParseTrivyReport mismatch: err=%v got=%+v want=%+v", gotBytesErr, gotBytes, want)
			}
		})
	}

	invalidCases := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: ``},
		{name: "whitespace only", raw: " \n\t\r "},
		{name: "array root", raw: `[]`},
		{name: "string root", raw: `"hello"`},
		{name: "number root", raw: `42`},
		{name: "bool root", raw: `true`},
		{name: "truncated root", raw: `{`},
		{name: "truncated results array", raw: `{"Results":[`},
		{name: "truncated result object", raw: `{"Results":[{`},
		{name: "truncated vuln array", raw: `{"Results":[{"Vulnerabilities":[{`},
		{name: "trailing comma root", raw: `{"a":1,}`},
		{name: "trailing comma results", raw: `{"Results":[{},]}`},
		{name: "trailing comma vulns", raw: `{"Results":[{"Vulnerabilities":[{},]}]}`},
		{name: "missing comma root", raw: `{"a":1 "b":2}`},
		{name: "missing comma vulns", raw: `{"Results":[{"Vulnerabilities":[{} {}]}]}`},
		{name: "leading comma vulns", raw: `{"Results":[{"Vulnerabilities":[,]}]}`},
		{name: "trailing object", raw: `{}{}`},
		{name: "trailing number", raw: `{} 123`},
		{name: "trailing null", raw: `{} null`},
		{name: "trailing null after null", raw: `null null`},
		{name: "trailing garbage", raw: `{} garbage`},
		{name: "trailing delim", raw: `{} ]`},
		{name: "results wrong type object", raw: `{"Results":{}}`},
		{name: "results wrong type string", raw: `{"Results":"x"}`},
		{name: "result elem wrong type", raw: `{"Results":[123]}`},
		{name: "result elem wrong type array", raw: `{"Results":[[]]}`},
		{name: "target wrong type", raw: `{"Results":[{"Target":123}]}`},
		{name: "type wrong type", raw: `{"Results":[{"Type":true}]}`},
		{name: "vulns wrong type object", raw: `{"Results":[{"Vulnerabilities":{}}]}`},
		{name: "vuln elem wrong type", raw: `{"Results":[{"Vulnerabilities":[123]}]}`},
		{name: "vuln field wrong type", raw: `{"Results":[{"Vulnerabilities":[{"VulnerabilityID":123}]}]}`},
		{name: "layer wrong type", raw: `{"Results":[{"Vulnerabilities":[{"Layer":"bad"}]}]}`},
		{name: "malformed skipped top value", raw: `{"Extra":[1,2}`},
		{name: "malformed skipped result value", raw: `{"Results":[{"Packages":{"bad":}}]}`},
		{name: "excessive nesting in skipped value", raw: `{"Extra":` + strings.Repeat(`[`, 10005) + strings.Repeat(`]`, 10005) + `}`},
	}

	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			t.Parallel()
			if _, refErr := parseTrivyReportReference([]byte(tc.raw), baseIDs); refErr == nil {
				t.Fatalf("expected reference parser to reject %q", tc.name)
			}
			if _, gotErr := ParseTrivyReportReader(strings.NewReader(tc.raw), baseIDs); gotErr == nil {
				t.Fatalf("expected ParseTrivyReportReader to reject %q", tc.name)
			}
		})
	}
}

func TestParseTrivyReportReaderTruncationAndRandomDifferential(t *testing.T) {
	t.Parallel()
	//nolint:gosec
	rng := rand.New(rand.NewPCG(20270102, 42))
	baseDiffIDs := []string{"sha256:b0", "sha256:b1", "sha256:b2"}
	allDiffIDs := []string{"", "sha256:b0", "sha256:b1", "sha256:b2", "sha256:a0", "sha256:a1"}
	sevs := []string{"CRITICAL", "HIGH", "MEDIUM", "LOW", "UNKNOWN", "high", "critical", "weird", ""}

	counts := []int{0, 1, 17, 2999, 3000, 3001, 3500, 4200}
	for round, totalVulns := range counts {
		t.Run(fmt.Sprintf("count_%d_round_%d", totalVulns, round), func(t *testing.T) {
			var b strings.Builder
			b.WriteString(`{"SchemaVersion":2,"Noise":{"n":[1,2,3]},"Results":[`)
			numResults := 1 + rng.IntN(6)
			remaining := totalVulns
			for r := range numResults {
				if r > 0 {
					b.WriteByte(',')
				}
				if rng.IntN(8) == 0 && remaining == 0 {
					b.WriteString(`null`)
					continue
				}
				n := remaining
				if r < numResults-1 && remaining > 0 {
					n = rng.IntN(remaining + 1)
				}
				remaining -= n
				target := fmt.Sprintf("target-%d-%s", r, strings.Repeat("x", rng.IntN(20)))
				typ := fmt.Sprintf("type-%d", r)
				order := rng.IntN(3)
				b.WriteByte('{')
				switch order {
				case 0:
					fmt.Fprintf(&b, `"Target":%q,"Type":%q,"Extra":[1,{"k":"v"}],`, target, typ)
				case 1:
					fmt.Fprintf(&b, `"Target":"stale-%d",`, r)
				}
				b.WriteString(`"Vulnerabilities":[`)
				for i := range n {
					if i > 0 {
						b.WriteByte(',')
					}
					if rng.IntN(50) == 0 {
						b.WriteString(`null`)
						continue
					}
					cveID := fmt.Sprintf("CVE-2026-%03d", rng.IntN(25))
					diff := allDiffIDs[rng.IntN(len(allDiffIDs))]
					sev := sevs[rng.IntN(len(sevs))]
					fmt.Fprintf(
						&b,
						`{"VulnerabilityID":%q,"PkgName":"pkg-%d","InstalledVersion":"%d.0","FixedVersion":"%d.1","Severity":%q,"Status":"fixed","Title":"title-%d","Layer":{"DiffID":%q},"Description":"ignored verbose field","References":["https://example.invalid/%d"]}`,
						cveID, i, i, i, sev, i, diff, i,
					)
				}
				b.WriteByte(']')
				switch order {
				case 1:
					fmt.Fprintf(&b, `,"Type":%q,"Target":%q`, typ, target)
				case 2:
					fmt.Fprintf(&b, `,"Type":%q,"Target":%q,"Packages":[{"Name":"ignored"}]`, typ, target)
				}
				b.WriteByte('}')
			}
			b.WriteString(`]}`)
			raw := []byte(b.String())

			want, err := parseTrivyReportReference(raw, baseDiffIDs)
			if err != nil {
				t.Fatalf("reference failed: %v", err)
			}
			got, err := ParseTrivyReportReader(bytes.NewReader(raw), baseDiffIDs)
			if err != nil {
				t.Fatalf("ParseTrivyReportReader failed: %v", err)
			}
			if !proto.Equal(got, want) {
				t.Fatalf("total=%d got.Total=%d want.Total=%d got.Trunc=%v want.Trunc=%v gotLen=%d wantLen=%d",
					totalVulns, got.GetTotal(), want.GetTotal(), got.GetTruncated(), want.GetTruncated(),
					len(got.GetVulnerabilities()), len(want.GetVulnerabilities()))
			}
		})
	}
}

func TestParseScanReportWithLimitBoundaries(t *testing.T) {
	t.Parallel()
	smallValid := `{"Results":[{"Target":"img","Type":"debian","Vulnerabilities":[{"VulnerabilityID":"CVE-1","Severity":"HIGH"}]}]}`
	exactLimit := int64(len(smallValid))

	t.Run("exact limit succeeds", func(t *testing.T) {
		res, err := parseScanReportWithLimit(strings.NewReader(smallValid), exactLimit, nil)
		if err != nil || res.GetTotal() != 1 {
			t.Fatalf("got res=%+v err=%v", res, err)
		}
	})

	t.Run("one byte trailing space over limit fails", func(t *testing.T) {
		_, err := parseScanReportWithLimit(strings.NewReader(smallValid+" "), exactLimit, nil)
		if !errors.Is(err, errScanReportTooLarge) {
			t.Fatalf("got err=%v, want %v", err, errScanReportTooLarge)
		}
	})

	t.Run("valid prefix plus >64KiB trailing whitespace over limit fails", func(t *testing.T) {
		limit := int64(70 << 10)
		payload := smallValid + strings.Repeat(" ", int(limit)-len(smallValid)+1)
		_, err := parseScanReportWithLimit(strings.NewReader(payload), limit, nil)
		if !errors.Is(err, errScanReportTooLarge) {
			t.Fatalf("got err=%v, want %v", err, errScanReportTooLarge)
		}
	})

	t.Run("large valid JSON exceeding limit fails", func(t *testing.T) {
		limit := int64(256)
		large := `{"Results":[{"Target":"img","Vulnerabilities":[{"VulnerabilityID":"CVE-1","Title":"` + strings.Repeat("a", 500) + `"}]}]}`
		_, err := parseScanReportWithLimit(strings.NewReader(large), limit, nil)
		if !errors.Is(err, errScanReportTooLarge) {
			t.Fatalf("got err=%v, want %v", err, errScanReportTooLarge)
		}
	})

	t.Run("valid prefix plus trailing garbage fails", func(t *testing.T) {
		_, err := parseScanReportWithLimit(strings.NewReader(smallValid+" garbage"), 1<<20, nil)
		if err == nil {
			t.Fatal("expected trailing garbage error")
		}
	})
}
