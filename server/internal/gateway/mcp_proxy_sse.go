package gateway

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

func normalizedOrigin(u *url.URL) (scheme, hostPort string, ok bool) {
	if u == nil || u.Host == "" {
		return "", "", false
	}
	scheme = strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", "", false
	}
	port := u.Port()
	if port == "" {
		switch scheme {
		case "https":
			port = "443"
		case "http":
			port = "80"
		default:
			return "", "", false
		}
	}
	return scheme, host + ":" + port, true
}

func sameOrigin(a, b *url.URL) bool {
	sa, ha, oka := normalizedOrigin(a)
	sb, hb, okb := normalizedOrigin(b)
	return oka && okb && sa == sb && ha == hb
}

func rewriteSSEEndpointURL(rawData string, baseURL *url.URL, instanceID, mcpID string, sign func(instanceID, mcpID, rawEscaped, rawQuery string) string) (string, error) {
	trimmed := strings.TrimSpace(rawData)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n\x00\\") {
		return "", errCrossOriginMCPEndpoint
	}
	ref, err := url.Parse(trimmed)
	if err != nil || ref.User != nil || ref.Fragment != "" {
		return "", errCrossOriginMCPEndpoint
	}
	if !safeEscapedSubPath(ref.EscapedPath()) {
		return "", errCrossOriginMCPEndpoint
	}
	resolved := baseURL.ResolveReference(ref)
	if resolved.User != nil || resolved.Fragment != "" || !sameOrigin(baseURL, resolved) {
		return "", errCrossOriginMCPEndpoint
	}
	var rawEscaped string
	switch {
	case ref.IsAbs() || ref.Host != "" || strings.HasPrefix(ref.EscapedPath(), "/"):
		rawEscaped = ref.EscapedPath()
		if rawEscaped == "" {
			rawEscaped = "/"
		}
	case ref.EscapedPath() == "":
		rawEscaped = baseURL.EscapedPath()
		if rawEscaped == "" {
			rawEscaped = "/"
		}
	default:
		baseEsc := baseURL.EscapedPath()
		baseDir := "/"
		if idx := strings.LastIndexByte(baseEsc, '/'); idx >= 0 {
			baseDir = baseEsc[:idx+1]
		}
		rawEscaped = baseDir + ref.EscapedPath()
	}
	if !strings.HasPrefix(rawEscaped, "/") || !safeEscapedSubPath(rawEscaped) {
		return "", errCrossOriginMCPEndpoint
	}
	decodedPath, err := url.PathUnescape(rawEscaped)
	if err != nil || !safeSubSegments(strings.TrimPrefix(decodedPath, "/")) {
		return "", errCrossOriginMCPEndpoint
	}
	sig := sign(instanceID, mcpID, rawEscaped, resolved.RawQuery)
	rewritten := fmt.Sprintf("/mcp/%s/%s%s%s", mcpID, mcpSSEEndpointPrefix, sig, rawEscaped)
	if resolved.RawQuery != "" {
		rewritten += "?" + resolved.RawQuery
	}
	return rewritten, nil
}

type pooledSSEGunzip struct {
	br *bufio.Reader
	gr *gzip.Reader
}

var sseGzipReaderPool sync.Pool

type gzipReadCloser struct {
	pooled     *pooledSSEGunzip
	underlying io.ReadCloser
	readErr    error
	closed     bool
}

func (g *gzipReadCloser) Read(p []byte) (int, error) {
	if g.pooled == nil || g.pooled.gr == nil {
		return 0, io.EOF
	}
	n, err := g.pooled.gr.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		g.readErr = err
	}
	return n, err
}

func (g *gzipReadCloser) Close() error {
	if g.closed {
		return nil
	}
	g.closed = true
	p := g.pooled
	g.pooled = nil
	var gerr error
	if p != nil && p.gr != nil {
		gerr = p.gr.Close()
		if gerr == nil && g.readErr == nil {
			p.br.Reset(nil)
			sseGzipReaderPool.Put(p)
		}
	}
	return errors.Join(gerr, g.underlying.Close())
}

func decodeSSEBody(resp *http.Response) (io.ReadCloser, error) {
	var encodings []string
	for _, hdr := range resp.Header.Values("Content-Encoding") {
		for _, tok := range strings.Split(hdr, ",") {
			enc := strings.ToLower(strings.TrimSpace(tok))
			if enc == "" {
				continue
			}
			encodings = append(encodings, enc)
		}
	}
	if len(encodings) == 0 || (len(encodings) == 1 && encodings[0] == "identity") {
		return resp.Body, nil
	}
	if len(encodings) == 1 && encodings[0] == "gzip" {
		var p *pooledSSEGunzip
		var err error
		if v, ok := sseGzipReaderPool.Get().(*pooledSSEGunzip); ok && v != nil {
			v.br.Reset(resp.Body)
			if err = v.gr.Reset(v.br); err == nil {
				p = v
			}
		} else {
			br := bufio.NewReader(resp.Body)
			var gr *gzip.Reader
			gr, err = gzip.NewReader(br)
			if err == nil {
				p = &pooledSSEGunzip{br: br, gr: gr}
			}
		}
		if err != nil {
			_ = resp.Body.Close()
			return nil, errUnsupportedSSEEncoding
		}
		resp.Header.Del("Content-Encoding")
		resp.Uncompressed = true
		return &gzipReadCloser{pooled: p, underlying: resp.Body}, nil
	}
	_ = resp.Body.Close()
	return nil, errUnsupportedSSEEncoding
}

var (
	sseLFBytes       = []byte("\n")
	sseCRLFBytes     = []byte("\r\n")
	sseCRBytes       = []byte("\r")
	sseBOMBytes      = []byte{0xEF, 0xBB, 0xBF}
	sseFieldEvent    = []byte("event")
	sseFieldData     = []byte("data")
	sseEventEndpoint = []byte("endpoint")
)

func trimSSELineEnd(line []byte) []byte {
	for len(line) > 0 && (line[len(line)-1] == '\n' || line[len(line)-1] == '\r') {
		line = line[:len(line)-1]
	}
	return line
}

func parseSSEFieldBytes(line []byte) (name, value []byte, ok bool) {
	if len(line) == 0 || line[0] == ':' {
		return nil, nil, false
	}
	if idx := bytes.IndexByte(line, ':'); idx >= 0 {
		val := line[idx+1:]
		if len(val) > 0 && val[0] == ' ' {
			val = val[1:]
		}
		return line[:idx], val, true
	}
	return line, nil, true
}

func indexCRLF(b []byte) int {
	nl := bytes.IndexByte(b, '\n')
	if nl >= 0 {
		if cr := bytes.IndexByte(b[:nl], '\r'); cr >= 0 {
			return cr
		}
		return nl
	}
	return bytes.IndexByte(b, '\r')
}

type sseEndpointRewriter struct {
	src        io.ReadCloser
	br         *bufio.Reader
	baseURL    *url.URL
	instanceID string
	mcpID      string
	sign       func(instanceID, mcpID, cleanPath, rawQuery string) string
	onReject   func()

	out              bytes.Buffer
	lineBuf          []byte
	pendingBuf       []byte
	pendingEnds      []int
	pendingBytes     int
	eventType        string
	blockPassthrough bool
	inLongLine       bool
	pendingCR        bool
	started          bool
	eof              bool
	err              error
}

func newSSEEndpointRewriter(
	src io.ReadCloser,
	baseURL *url.URL,
	instanceID, mcpID string,
	sign func(instanceID, mcpID, cleanPath, rawQuery string) string,
	onReject func(),
) *sseEndpointRewriter {
	return &sseEndpointRewriter{
		src:        src,
		br:         bufio.NewReaderSize(src, maxSSELineChunk),
		baseURL:    baseURL,
		instanceID: instanceID,
		mcpID:      mcpID,
		sign:       sign,
		onReject:   onReject,
	}
}

func (s *sseEndpointRewriter) Close() error { return s.src.Close() }

func (s *sseEndpointRewriter) reject() error {
	if s.onReject != nil {
		s.onReject()
	}
	return errCrossOriginMCPEndpoint
}

func (s *sseEndpointRewriter) Read(p []byte) (int, error) {
	for s.out.Len() == 0 {
		if s.err != nil {
			return 0, s.err
		}
		if s.eof {
			return 0, io.EOF
		}
		if err := s.pump(); err != nil {
			if errors.Is(err, io.EOF) {
				s.eof = true
				if s.out.Len() > 0 {
					break
				}
				return 0, io.EOF
			}
			s.err = err
			return 0, err
		}
	}
	return s.out.Read(p)
}

func (s *sseEndpointRewriter) resetPending() {
	s.pendingBuf = s.pendingBuf[:0]
	s.pendingEnds = s.pendingEnds[:0]
	s.pendingBytes = 0
	s.eventType = ""
}

func (s *sseEndpointRewriter) flushPending() {
	if len(s.pendingBuf) > 0 {
		s.out.Write(s.pendingBuf)
	}
	s.resetPending()
}

func (s *sseEndpointRewriter) readSSELine() (chunk []byte, hitLimit, crTrailLF bool, err error) {
	out := s.lineBuf[:0]
	if s.pendingCR {
		b, rerr := s.br.ReadByte()
		if rerr != nil {
			s.lineBuf = out
			return nil, false, false, rerr
		}
		s.pendingCR = false
		if b == '\n' {
			s.lineBuf = out
			return sseLFBytes, false, true, nil
		}
		out = append(out, b)
		if b == '\r' {
			s.pendingCR = true
			s.lineBuf = out
			return out, false, false, nil
		}
	}
	for len(out) < maxSSELineChunk {
		avail := s.br.Buffered()
		if avail == 0 {
			if _, perr := s.br.Peek(1); perr != nil {
				s.lineBuf = out
				return out, false, false, perr
			}
			avail = s.br.Buffered()
		}
		need := maxSSELineChunk - len(out)
		if avail > need {
			avail = need
		}
		buf, _ := s.br.Peek(avail)
		if idx := indexCRLF(buf); idx >= 0 {
			end := idx + 1
			isCR := buf[idx] == '\r'
			_, _ = s.br.Discard(end)
			if isCR {
				s.pendingCR = true
			}
			if len(out) == 0 {
				s.lineBuf = out
				return buf[:end], false, false, nil
			}
			out = append(out, buf[:end]...)
			s.lineBuf = out
			return out, false, false, nil
		}
		_, _ = s.br.Discard(len(buf))
		if len(out) == 0 && len(buf) == maxSSELineChunk {
			s.lineBuf = out
			return buf, true, false, nil
		}
		out = append(out, buf...)
	}
	s.lineBuf = out
	return out, true, false, nil
}

func (s *sseEndpointRewriter) pump() error {
	chunk, hitLimit, crTrailLF, err := s.readSSELine()
	if crTrailLF {
		if len(s.pendingEnds) > 0 {
			s.pendingBuf = append(s.pendingBuf, '\n')
			s.pendingEnds[len(s.pendingEnds)-1]++
			s.pendingBytes++
		} else {
			s.out.WriteByte('\n')
		}
		return nil
	}
	if len(chunk) > 0 {
		if !s.started {
			s.started = true
			chunk = bytes.TrimPrefix(chunk, sseBOMBytes)
		}
		if len(chunk) > 0 {
			if perr := s.processChunk(chunk, hitLimit); perr != nil {
				return perr
			}
		}
	}
	if err != nil {
		if errors.Is(err, io.EOF) {
			if len(s.pendingEnds) > 0 {
				if s.eventType == "endpoint" {
					if rerr := s.emitEndpointBlock(nil); rerr != nil {
						return rerr
					}
				} else {
					s.flushPending()
				}
			}
			return io.EOF
		}
		return err
	}
	return nil
}

func isSSEBlankLine(line []byte) bool {
	return (len(line) == 1 && (line[0] == '\n' || line[0] == '\r')) ||
		(len(line) == 2 && line[0] == '\r' && line[1] == '\n')
}

func (s *sseEndpointRewriter) processChunk(chunk []byte, hitLimit bool) error {
	atLineStart := !s.inLongLine
	s.inLongLine = hitLimit
	isBlank := atLineStart && !hitLimit && isSSEBlankLine(chunk)

	if s.blockPassthrough {
		if isBlank {
			s.out.Write(chunk)
			s.blockPassthrough = false
			s.eventType = ""
			return nil
		}
		if atLineStart && !hitLimit {
			if name, val, ok := parseSSEFieldBytes(trimSSELineEnd(chunk)); ok && bytes.Equal(name, sseFieldEvent) && bytes.Equal(val, sseEventEndpoint) {
				return s.reject()
			}
		}
		s.out.Write(chunk)
		return nil
	}

	if isBlank {
		if s.eventType == "endpoint" {
			return s.emitEndpointBlock(chunk)
		}
		s.flushPending()
		s.out.Write(chunk)
		return nil
	}
	if hitLimit {
		if s.eventType == "endpoint" {
			return s.reject()
		}
		s.flushPending()
		s.blockPassthrough = true
		s.out.Write(chunk)
		return nil
	}
	if len(s.pendingEnds) == 0 && len(chunk) > 0 && chunk[0] == ':' {
		s.out.Write(chunk)
		return nil
	}
	if name, val, ok := parseSSEFieldBytes(trimSSELineEnd(chunk)); ok && bytes.Equal(name, sseFieldEvent) {
		if bytes.Equal(val, sseEventEndpoint) {
			s.eventType = "endpoint"
		} else {
			s.eventType = ""
		}
	}
	if s.pendingBytes+len(chunk) > maxSSEEndpointBlockBytes {
		if s.eventType == "endpoint" {
			return s.reject()
		}
		s.flushPending()
		s.blockPassthrough = true
		s.out.Write(chunk)
		return nil
	}
	s.pendingBuf = append(s.pendingBuf, chunk...)
	s.pendingEnds = append(s.pendingEnds, len(s.pendingBuf))
	s.pendingBytes += len(chunk)
	return nil
}

func (s *sseEndpointRewriter) emitEndpointBlock(blank []byte) error {
	var dataParts []string
	type span struct{ start, end int }
	var otherSpans []span
	eol := "\n"
	start := 0
	for _, end := range s.pendingEnds {
		ln := s.pendingBuf[start:end]
		switch {
		case bytes.HasSuffix(ln, sseCRLFBytes):
			eol = "\r\n"
		case bytes.HasSuffix(ln, sseCRBytes):
			eol = "\r"
		case bytes.HasSuffix(ln, sseLFBytes):
			eol = "\n"
		}
		if name, val, ok := parseSSEFieldBytes(trimSSELineEnd(ln)); ok && bytes.Equal(name, sseFieldData) {
			dataParts = append(dataParts, string(val))
		} else {
			otherSpans = append(otherSpans, span{start: start, end: end})
		}
		start = end
	}
	if bytes.HasPrefix(blank, sseLFBytes) && eol == "\r" {
		eol = "\n"
	}
	if len(dataParts) == 0 {
		for _, sp := range otherSpans {
			s.out.Write(s.pendingBuf[sp.start:sp.end])
		}
		s.out.Write(blank)
		s.resetPending()
		return nil
	}
	rewritten, err := rewriteSSEEndpointURL(strings.Join(dataParts, "\n"), s.baseURL, s.instanceID, s.mcpID, s.sign)
	if err != nil {
		s.resetPending()
		return s.reject()
	}
	for _, sp := range otherSpans {
		s.out.Write(s.pendingBuf[sp.start:sp.end])
	}
	s.out.WriteString("data: ")
	s.out.WriteString(rewritten)
	s.out.WriteString(eol)
	s.out.Write(blank)
	s.resetPending()
	return nil
}
