package imagebuild

import (
	"archive/tar"
	"bytes"
	"cmp"
	"container/heap"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/opengent7/opengent/server/internal/domain"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const DefaultTrivyImage = "aquasec/trivy:0.76.1@sha256:790fd66d1697395d8693d1acaa1ea702406a20f109b6fc7bac8db623eca6c06c"

const MaxReportedVulns = 3000

const maxScanDBBytes = 16 << 30

type ScanDBKind struct {
	Kind, File string
}

var (
	VulnDB = ScanDBKind{Kind: "db", File: "trivy.db"}
	JavaDB = ScanDBKind{Kind: "java-db", File: "trivy-java.db"}
)

type ScanDBMeta struct {
	NextUpdate time.Time `json:"NextUpdate"`
	UpdatedAt  time.Time `json:"UpdatedAt"`
}

func ReadScanDBMeta(dir string, k ScanDBKind) (ScanDBMeta, bool) {
	var m ScanDBMeta
	raw, err := os.ReadFile(filepath.Join(dir, "metadata.json")) //nolint:gosec // 构建机的漏洞库目录
	if err != nil || json.Unmarshal(raw, &m) != nil {
		return m, false
	}
	if st, err := os.Stat(filepath.Join(dir, k.File)); err != nil || !st.Mode().IsRegular() {
		return m, false
	}
	return m, true
}

func DownloadScanDB(ctx context.Context, k ScanDBKind, repo string, reg Registry, root, dir string) error {
	ref, err := name.ParseReference(repo)
	if err != nil {
		return err
	}
	img, err := remote.Image(ref, reg.options(ctx)...)
	if err != nil {
		return err
	}
	layers, err := img.Layers()
	if err != nil {
		return err
	}
	if len(layers) != 1 {
		return fmt.Errorf("expected one layer, got %d", len(layers))
	}
	if err := os.MkdirAll(root, 0o755); err != nil { //nolint:gosec // 扫描容器（同一用户）读取
		return err
	}
	tmp, err := os.MkdirTemp(root, ".download-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	rc, err := layers[0].Uncompressed()
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	if err := ExtractScanDB(rc, tmp, k.File); err != nil {
		return err
	}
	if _, ok := ReadScanDBMeta(tmp, k); !ok {
		return errors.New("the artifact does not contain the database and metadata.json")
	}
	old := dir + ".old"
	_ = os.RemoveAll(old)
	if err := os.Rename(dir, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(tmp, dir); err != nil {
		_ = os.Rename(old, dir)
		return err
	}
	_ = os.Chmod(dir, 0o755) //nolint:gosec // 扫描容器读取
	_ = os.RemoveAll(old)
	return nil
}

func RegistryHost(repo string) string {
	ref, err := name.ParseReference(repo)
	if err != nil {
		return ""
	}
	return ref.Context().RegistryStr()
}

func ExtractScanDB(r io.Reader, dir, file string) error {
	tr := tar.NewReader(r)
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		base := filepath.Base(filepath.Clean("/" + h.Name))
		if h.Typeflag != tar.TypeReg || (base != file && base != "metadata.json") {
			continue
		}
		if h.Size < 0 || h.Size > maxScanDBBytes-total {
			return errors.New("the vulnerability database is too large")
		}
		total += h.Size
		f, err := os.OpenFile(filepath.Join(dir, base), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644) //nolint:gosec // 名称固定；扫描容器读取
		if err != nil {
			return err
		}
		_, err = io.CopyN(f, tr, h.Size)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
}

func TrivyArgs(input, output, cacheDir string, timeout time.Duration, javaDB bool) []string {
	args := []string{
		"image", "--input", input, "--cache-dir", cacheDir,
		"--skip-db-update", "--skip-java-db-update", "--offline-scan", "--scanners", "vuln", "--list-all-pkgs=false",
		"--disable-telemetry", "--skip-version-check", "--format", "json", "--output", output, "--quiet",
		"--timeout", timeout.String(),
	}
	if !javaDB {
		// external: Trivy fails on JAR files when no offline Java DB is present.
		for _, g := range []string{"**/*.jar", "**/*.war", "**/*.ear", "**/*.par"} {
			args = append(args, "--skip-files", g)
		}
	}
	return args
}

const maxJSONSkipDepth = 10000

type trivyVuln struct {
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
}

type trivyResultMeta struct {
	target string
	typ    string
}

type trivyHeapItem struct {
	base    bool
	sevRank int
	id      string
	seq     uint64
	meta    *trivyResultMeta
	vuln    *tunnelv1.ImageVulnerability
}

func trivyKeyLess(base bool, sevRank int, id string, seq uint64, b *trivyHeapItem) bool {
	if base != b.base {
		return !base
	}
	if sevRank != b.sevRank {
		return sevRank > b.sevRank
	}
	if id != b.id {
		return id < b.id
	}
	return seq < b.seq
}

type trivyVulnHeap []trivyHeapItem

func (h trivyVulnHeap) Len() int { return len(h) }

func (h trivyVulnHeap) Less(i, j int) bool {
	return trivyKeyLess(h[j].base, h[j].sevRank, h[j].id, h[j].seq, &h[i])
}

func (h trivyVulnHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }

func (h *trivyVulnHeap) Push(x any) { *h = append(*h, x.(trivyHeapItem)) }

func (h *trivyVulnHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	old[n-1] = trivyHeapItem{}
	*h = old[:n-1]
	return item
}

type trivyScanState struct {
	baseSet     map[string]struct{}
	heap        trivyVulnHeap
	total       int64
	seq         uint64
	seenResults bool
}

func (s *trivyScanState) reset() {
	clear(s.heap)
	s.heap = s.heap[:0]
	s.total = 0
	s.seq = 0
}

func (s *trivyScanState) dropResultVulns(meta *trivyResultMeta, count int) {
	s.total -= int64(count)
	n := 0
	for i := range s.heap {
		if s.heap[i].meta != meta {
			s.heap[n] = s.heap[i]
			n++
		}
	}
	clear(s.heap[n:])
	s.heap = s.heap[:n]
	heap.Init(&s.heap)
}

func (s *trivyScanState) addVuln(v *trivyVuln, meta *trivyResultMeta) {
	seq := s.seq
	s.seq++
	s.total++
	base := false
	if v.Layer.DiffID != "" && len(s.baseSet) > 0 {
		_, base = s.baseSet[v.Layer.DiffID]
	}
	sev := domain.NormalizeSeverity(v.Severity)
	sevRank := domain.SeverityRank(sev)
	id := clip(v.VulnerabilityID, 64)
	if len(s.heap) < MaxReportedVulns {
		s.heap = append(s.heap, trivyHeapItem{
			base:    base,
			sevRank: sevRank,
			id:      id,
			seq:     seq,
			meta:    meta,
			vuln: &tunnelv1.ImageVulnerability{
				Id:        id,
				Pkg:       clip(v.PkgName, 256),
				Installed: clip(v.InstalledVersion, 128),
				Fixed:     clip(v.FixedVersion, 256),
				Severity:  sev,
				Status:    clip(v.Status, 32),
				Base:      base,
				Title:     clip(v.Title, 200),
			},
		})
		heap.Fix(&s.heap, len(s.heap)-1)
		return
	}
	worst := &s.heap[0]
	if !trivyKeyLess(base, sevRank, id, seq, worst) {
		return
	}
	dst := worst.vuln
	dst.Id = id
	dst.Pkg = clip(v.PkgName, 256)
	dst.Installed = clip(v.InstalledVersion, 128)
	dst.Fixed = clip(v.FixedVersion, 256)
	dst.Severity = sev
	dst.Status = clip(v.Status, 32)
	dst.Base = base
	dst.Target = ""
	dst.Type = ""
	dst.Title = clip(v.Title, 200)
	worst.base = base
	worst.sevRank = sevRank
	worst.id = id
	worst.seq = seq
	worst.meta = meta
	heap.Fix(&s.heap, 0)
}

type rawTrivyVuln struct {
	id        []byte
	pkg       []byte
	installed []byte
	fixed     []byte
	severity  []byte
	status    []byte
	title     []byte
	diffID    []byte
}

func equalFoldASCII(b []byte, target string) bool {
	if len(b) != len(target) {
		return false
	}
	for i := range len(target) {
		c := b[i]
		t := target[i]
		if c == t {
			continue
		}
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		if t >= 'a' && t <= 'z' {
			t -= 'a' - 'A'
		}
		if c != t {
			return false
		}
	}
	return true
}

func normalizeSeverityBytes(b []byte) (string, int) {
	switch len(b) {
	case 8:
		if equalFoldASCII(b, domain.SeverityCritical) {
			return domain.SeverityCritical, 4
		}
	case 4:
		if equalFoldASCII(b, domain.SeverityHigh) {
			return domain.SeverityHigh, 3
		}
	case 6:
		if equalFoldASCII(b, domain.SeverityMedium) {
			return domain.SeverityMedium, 2
		}
	case 3:
		if equalFoldASCII(b, domain.SeverityLow) {
			return domain.SeverityLow, 1
		}
	}
	return domain.SeverityUnknown, 0
}

func compareBytesString(b []byte, s string) int {
	n := min(len(b), len(s))
	for i := range n {
		if b[i] != s[i] {
			if b[i] < s[i] {
				return -1
			}
			return 1
		}
	}
	return cmp.Compare(len(b), len(s))
}

func trivyKeyLessBytes(base bool, sevRank int, id []byte, seq uint64, b *trivyHeapItem) bool {
	if base != b.base {
		return !base
	}
	if sevRank != b.sevRank {
		return sevRank > b.sevRank
	}
	if c := compareBytesString(id, b.id); c != 0 {
		return c < 0
	}
	return seq < b.seq
}

func clipASCIIBytes(b []byte, n int) string {
	if len(b) > n {
		b = b[:n]
	}
	return string(b)
}

func (s *trivyScanState) addRawVuln(rv *rawTrivyVuln, meta *trivyResultMeta) {
	seq := s.seq
	s.seq++
	s.total++
	base := false
	if len(rv.diffID) > 0 && len(s.baseSet) > 0 {
		_, base = s.baseSet[string(rv.diffID)]
	}
	sev, sevRank := normalizeSeverityBytes(rv.severity)
	rawID := rv.id
	if len(rawID) > 64 {
		rawID = rawID[:64]
	}
	if len(s.heap) < MaxReportedVulns {
		id := string(rawID)
		s.heap = append(s.heap, trivyHeapItem{
			base:    base,
			sevRank: sevRank,
			id:      id,
			seq:     seq,
			meta:    meta,
			vuln: &tunnelv1.ImageVulnerability{
				Id:        id,
				Pkg:       clipASCIIBytes(rv.pkg, 256),
				Installed: clipASCIIBytes(rv.installed, 128),
				Fixed:     clipASCIIBytes(rv.fixed, 256),
				Severity:  sev,
				Status:    clipASCIIBytes(rv.status, 32),
				Base:      base,
				Title:     clipASCIIBytes(rv.title, 200),
			},
		})
		heap.Fix(&s.heap, len(s.heap)-1)
		return
	}
	worst := &s.heap[0]
	if !trivyKeyLessBytes(base, sevRank, rawID, seq, worst) {
		return
	}
	id := string(rawID)
	dst := worst.vuln
	dst.Id = id
	dst.Pkg = clipASCIIBytes(rv.pkg, 256)
	dst.Installed = clipASCIIBytes(rv.installed, 128)
	dst.Fixed = clipASCIIBytes(rv.fixed, 256)
	dst.Severity = sev
	dst.Status = clipASCIIBytes(rv.status, 32)
	dst.Base = base
	dst.Target = ""
	dst.Type = ""
	dst.Title = clipASCIIBytes(rv.title, 200)
	worst.base = base
	worst.sevRank = sevRank
	worst.id = id
	worst.seq = seq
	worst.meta = meta
	heap.Fix(&s.heap, 0)
}

func skipJSONSpaces(data []byte, i int) int {
	for i < len(data) {
		switch data[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func scanPlainASCIIString(data []byte, i int) ([]byte, int, bool) {
	if i >= len(data) || data[i] != '"' {
		return nil, i, false
	}
	i++
	start := i
	for i < len(data) {
		c := data[i]
		if c == '"' {
			return data[start:i], i + 1, true
		}
		if c == '\\' || c < 0x20 || c >= 0x80 {
			return nil, i, false
		}
		i++
	}
	return nil, i, false
}

func skipRawJSONString(data []byte, i int) (int, bool) {
	if i >= len(data) || data[i] != '"' {
		return i, false
	}
	i++
	for i < len(data) {
		c := data[i]
		if c == '"' {
			return i + 1, true
		}
		if c == '\\' {
			i += 2
			continue
		}
		i++
	}
	return i, false
}

func skipRawJSONValue(data []byte, i int) (int, bool) {
	i = skipJSONSpaces(data, i)
	if i >= len(data) {
		return i, false
	}
	switch data[i] {
	case '"':
		return skipRawJSONString(data, i)
	case '{', '[':
		depth := 1
		i++
		for i < len(data) && depth > 0 {
			switch data[i] {
			case '"':
				var ok bool
				i, ok = skipRawJSONString(data, i)
				if !ok {
					return i, false
				}
			case '{', '[':
				depth++
				i++
			case '}', ']':
				depth--
				i++
			default:
				i++
			}
		}
		return i, depth == 0
	default:
		for i < len(data) {
			switch data[i] {
			case ',', '}', ']', ' ', '\t', '\r', '\n':
				return i, true
			default:
				i++
			}
		}
		return i, true
	}
}

func scanRawStringOrNull(data []byte, i int, dst *[]byte) (int, bool) {
	i = skipJSONSpaces(data, i)
	if i >= len(data) {
		return i, false
	}
	if data[i] == '"' {
		val, next, ok := scanPlainASCIIString(data, i)
		if !ok {
			return next, false
		}
		*dst = val
		return next, true
	}
	if i+4 <= len(data) && string(data[i:i+4]) == "null" {
		return i + 4, true
	}
	return i, false
}

func parseRawLayerObject(data []byte, i int, diffID *[]byte) (int, bool) {
	i = skipJSONSpaces(data, i)
	if i >= len(data) {
		return i, false
	}
	if i+4 <= len(data) && string(data[i:i+4]) == "null" {
		return i + 4, true
	}
	if data[i] != '{' {
		return i, false
	}
	i = skipJSONSpaces(data, i+1)
	if i < len(data) && data[i] == '}' {
		return i + 1, true
	}
	for {
		key, next, ok := scanPlainASCIIString(data, i)
		if !ok {
			return next, false
		}
		i = skipJSONSpaces(data, next)
		if i >= len(data) || data[i] != ':' {
			return i, false
		}
		i++
		if equalFoldASCII(key, "DiffID") {
			i, ok = scanRawStringOrNull(data, i, diffID)
		} else {
			i, ok = skipRawJSONValue(data, i)
		}
		if !ok {
			return i, false
		}
		i = skipJSONSpaces(data, i)
		if i >= len(data) {
			return i, false
		}
		if data[i] == '}' {
			return i + 1, true
		}
		if data[i] != ',' {
			return i, false
		}
		i = skipJSONSpaces(data, i+1)
	}
}

func parseTrivyVulnFast(data []byte, out *rawTrivyVuln) bool {
	i := skipJSONSpaces(data, 0)
	if i >= len(data) || data[i] != '{' {
		return false
	}
	i = skipJSONSpaces(data, i+1)
	if i < len(data) && data[i] == '}' {
		return skipJSONSpaces(data, i+1) == len(data)
	}
	for {
		key, next, ok := scanPlainASCIIString(data, i)
		if !ok {
			return false
		}
		i = skipJSONSpaces(data, next)
		if i >= len(data) || data[i] != ':' {
			return false
		}
		i++
		switch len(key) {
		case 15:
			if equalFoldASCII(key, "VulnerabilityID") {
				i, ok = scanRawStringOrNull(data, i, &out.id)
			} else {
				i, ok = skipRawJSONValue(data, i)
			}
		case 7:
			if equalFoldASCII(key, "PkgName") {
				i, ok = scanRawStringOrNull(data, i, &out.pkg)
			} else {
				i, ok = skipRawJSONValue(data, i)
			}
		case 16:
			if equalFoldASCII(key, "InstalledVersion") {
				i, ok = scanRawStringOrNull(data, i, &out.installed)
			} else {
				i, ok = skipRawJSONValue(data, i)
			}
		case 12:
			if equalFoldASCII(key, "FixedVersion") {
				i, ok = scanRawStringOrNull(data, i, &out.fixed)
			} else {
				i, ok = skipRawJSONValue(data, i)
			}
		case 8:
			if equalFoldASCII(key, "Severity") {
				i, ok = scanRawStringOrNull(data, i, &out.severity)
			} else {
				i, ok = skipRawJSONValue(data, i)
			}
		case 6:
			if equalFoldASCII(key, "Status") {
				i, ok = scanRawStringOrNull(data, i, &out.status)
			} else {
				i, ok = skipRawJSONValue(data, i)
			}
		case 5:
			switch {
			case equalFoldASCII(key, "Title"):
				i, ok = scanRawStringOrNull(data, i, &out.title)
			case equalFoldASCII(key, "Layer"):
				i, ok = parseRawLayerObject(data, i, &out.diffID)
			default:
				i, ok = skipRawJSONValue(data, i)
			}
		default:
			i, ok = skipRawJSONValue(data, i)
		}
		if !ok {
			return false
		}
		i = skipJSONSpaces(data, i)
		if i >= len(data) {
			return false
		}
		if data[i] == '}' {
			return skipJSONSpaces(data, i+1) == len(data)
		}
		if data[i] != ',' {
			return false
		}
		i = skipJSONSpaces(data, i+1)
	}
}

type trivyVulnStreamHook struct {
	state *trivyScanState
	meta  *trivyResultMeta
	raw   rawTrivyVuln
	slow  trivyVuln
}

func (h *trivyVulnStreamHook) UnmarshalJSON(data []byte) error {
	h.raw = rawTrivyVuln{}
	if parseTrivyVulnFast(data, &h.raw) {
		h.state.addRawVuln(&h.raw, h.meta)
		return nil
	}
	h.slow = trivyVuln{}
	if err := json.Unmarshal(data, &h.slow); err != nil {
		return err
	}
	h.state.addVuln(&h.slow, h.meta)
	return nil
}

func (s *trivyScanState) finish() *tunnelv1.ImageScanResult {
	out := &tunnelv1.ImageScanResult{
		Ok:        true,
		Total:     int32(min(s.total, int64(1<<30))), //nolint:gosec // 已限制范围
		Truncated: s.total > MaxReportedVulns,
	}
	if len(s.heap) == 0 {
		return out
	}
	slices.SortFunc(s.heap, func(a, b trivyHeapItem) int {
		if a.base != b.base {
			if a.base {
				return 1
			}
			return -1
		}
		if d := b.sevRank - a.sevRank; d != 0 {
			return d
		}
		if c := strings.Compare(a.id, b.id); c != 0 {
			return c
		}
		return cmp.Compare(a.seq, b.seq)
	})
	all := make([]*tunnelv1.ImageVulnerability, len(s.heap))
	for i := range s.heap {
		item := &s.heap[i]
		item.vuln.Target = item.meta.target
		item.vuln.Type = item.meta.typ
		all[i] = item.vuln
	}
	out.Vulnerabilities = all
	return out
}

func skipJSONValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	if d != '{' && d != '[' {
		return fmt.Errorf("unexpected json delimiter %q", d)
	}
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{', '[':
				depth++
				if depth > maxJSONSkipDepth {
					return errors.New("json nesting depth exceeded")
				}
			case '}', ']':
				depth--
			}
		}
	}
	return nil
}

func (s *trivyScanState) parseRootObject(dec *json.Decoder) error {
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := tok.(string)
		if !ok {
			return fmt.Errorf("expected object key, got %v", tok)
		}
		if strings.EqualFold(key, "Results") {
			if err := s.parseResultsField(dec); err != nil {
				return err
			}
			continue
		}
		if err := skipJSONValue(dec); err != nil {
			return err
		}
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('}') {
		return fmt.Errorf("expected closing object delimiter, got %v", tok)
	}
	return nil
}

func (s *trivyScanState) parseResultsField(dec *json.Decoder) error {
	if s.seenResults {
		s.reset()
	}
	s.seenResults = true
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		return nil
	}
	if tok != json.Delim('[') {
		return fmt.Errorf("expected Results array, got %v", tok)
	}
	for dec.More() {
		if err := s.parseResultElem(dec); err != nil {
			return err
		}
	}
	tok, err = dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim(']') {
		return fmt.Errorf("expected closing array delimiter, got %v", tok)
	}
	return nil
}

func (s *trivyScanState) parseResultElem(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		return nil
	}
	if tok != json.Delim('{') {
		return fmt.Errorf("expected Result object, got %v", tok)
	}
	meta := &trivyResultMeta{}
	seenVulns := false
	resultCount := 0
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := tok.(string)
		if !ok {
			return fmt.Errorf("expected object key, got %v", tok)
		}
		switch {
		case strings.EqualFold(key, "Target"):
			if err := dec.Decode(&meta.target); err != nil {
				return err
			}
		case strings.EqualFold(key, "Type"):
			if err := dec.Decode(&meta.typ); err != nil {
				return err
			}
		case strings.EqualFold(key, "Vulnerabilities"):
			if seenVulns {
				s.dropResultVulns(meta, resultCount)
			}
			seenVulns = true
			n, err := s.parseVulnsField(dec, meta)
			if err != nil {
				return err
			}
			resultCount = n
		default:
			if err := skipJSONValue(dec); err != nil {
				return err
			}
		}
	}
	tok, err = dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('}') {
		return fmt.Errorf("expected closing object delimiter, got %v", tok)
	}
	meta.target = clip(meta.target, 256)
	meta.typ = clip(meta.typ, 32)
	return nil
}

func (s *trivyScanState) parseVulnsField(dec *json.Decoder, meta *trivyResultMeta) (int, error) {
	tok, err := dec.Token()
	if err != nil {
		return 0, err
	}
	if tok == nil {
		return 0, nil
	}
	if tok != json.Delim('[') {
		return 0, fmt.Errorf("expected Vulnerabilities array, got %v", tok)
	}
	hook := trivyVulnStreamHook{state: s, meta: meta}
	hp := any(&hook)
	count := 0
	for dec.More() {
		if err := dec.Decode(hp); err != nil {
			return 0, err
		}
		count++
	}
	tok, err = dec.Token()
	if err != nil {
		return 0, err
	}
	if tok != json.Delim(']') {
		return 0, fmt.Errorf("expected closing array delimiter, got %v", tok)
	}
	return count, nil
}

func clip(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.ToValidUTF8(s, "")
}

func ParseTrivyReportReader(r io.Reader, baseDiffIDs []string) (*tunnelv1.ImageScanResult, error) {
	dec := json.NewDecoder(r)
	dec.UseNumber()

	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	var state trivyScanState
	if len(baseDiffIDs) > 0 {
		state.baseSet = make(map[string]struct{}, len(baseDiffIDs))
		for _, id := range baseDiffIDs {
			state.baseSet[id] = struct{}{}
		}
	}

	switch tok {
	case nil:
	case json.Delim('{'):
		if err := state.parseRootObject(dec); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unexpected root token %v", tok)
	}

	if extra, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("unexpected trailing token %v", extra)
	}
	return state.finish(), nil
}

func ParseTrivyReport(raw []byte, baseDiffIDs []string) (*tunnelv1.ImageScanResult, error) {
	return ParseTrivyReportReader(bytes.NewReader(raw), baseDiffIDs)
}

func DiffIDs(img v1.Image) ([]string, error) {
	cfg, err := img.ConfigFile()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(cfg.RootFS.DiffIDs))
	for _, d := range cfg.RootFS.DiffIDs {
		out = append(out, d.String())
	}
	return out, nil
}

func SmokeScript(envNames []string) string {
	var b strings.Builder
	b.WriteString(`fail=0
run() {
  name=$1; shift
  if out=$("$@" 2>&1 </dev/null); then
    printf '[smoke] ok   %s: %.120s\n' "$name" "$(printf '%s' "$out" | head -n 1)"
  else
    printf '[smoke] FAIL %s: %.200s\n' "$name" "$(printf '%s' "$out" | tail -n 1)"
    fail=1
  fi
}
run_optional_cli() {
  name=$1; key=$2; bin=$3; shift 3
  resolved=$(command -v "$bin" 2>/dev/null || true)
  if [ -f "/opt/opengent/runtime.d/cli/$key.json" ] || [ ! -d /opt/opengent/runtime.d/cli ] || [ -x "/usr/local/bin/$bin" ] || { [ -n "$resolved" ] && [ "$resolved" != "/opt/opengent/bin/$bin" ]; }; then
    run "$name" "$@"
  else
    printf '[smoke] skip %s: not installed\n' "$name"
  fi
}
run og-init test -x /opt/opengent/runtime/og-init
run runtime-agent test -x /opt/opengent/runtime/runtime-agent
run og-init-selfcheck sh -c 'h=$(mktemp -d) && HOME=$h /opt/opengent/runtime/og-init selfcheck t3 | grep -q "\"name\":\"t3\",\"status\":\"pass\""'
run t3 t3 --version
run node node --version
run_optional_cli codex codex codex codex --version
run_optional_cli claude claude-code claude claude --version
run login-shell-path bash -lc 'command -v t3'
`)
	names := slices.Clone(envNames)
	slices.Sort(names)
	for _, n := range names {
		fmt.Fprintf(&b, "run env.%s bash -lc 'test -n \"${%s+x}\"'\n", n, n)
	}
	b.WriteString("exit $fail\n")
	return b.String()
}

func SpecEnvNames(spec []byte) []string {
	s, err := domain.ParseCustomImageSpec(spec)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(s.Env))
	for k := range s.Env {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func ImageLayers(img v1.Image, baseLayers []string) ([]Layer, int64, int, error) {
	mf, err := img.Manifest()
	if err != nil {
		return nil, 0, 0, Fail(domain.BuildFailed, domain.BuildErrPublishFailed, "read the image manifest: %v", err)
	}
	built := make([]string, 0, len(mf.Layers))
	for _, l := range mf.Layers {
		built = append(built, l.Digest.String())
	}
	first, err := domain.CheckBaseLayers(baseLayers, built)
	if err != nil {
		return nil, 0, 0, Fail(domain.BuildRejected, domain.BuildErrBaseModified, "the image does not start with the base image layers")
	}
	var (
		out   []Layer
		added int64
	)
	for i, l := range mf.Layers {
		isBase := i < first
		if !isBase {
			added += l.Size
		}
		out = append(out, Layer{Digest: l.Digest.String(), Size: l.Size, Base: isBase})
	}
	return out, added, first, nil
}

func StorageNewBytes(layers []Layer, stored []string) int64 {
	var n int64
	seen := map[string]bool{}
	for _, l := range layers {
		if l.Base || seen[l.Digest] || slices.Contains(stored, l.Digest) {
			continue
		}
		seen[l.Digest] = true
		n += l.Size
	}
	return n
}
