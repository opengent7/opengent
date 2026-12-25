package imagebuild

import (
	"bytes"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/domain"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

const LogFlushInterval = time.Second

var redactedBytes = []byte("[redacted]")

type LogChunker struct {
	buildID, tenantID string
	limit             int64
	secrets           [][]byte
	maxSecretLen      int
	send              func(*tunnelv1.ImageBuildLog)

	sendMu    sync.Mutex
	mu        sync.Mutex
	buf       []byte
	seq       int32
	sent      int64
	truncated bool
	closed    bool
	closeDone chan struct{}
	stop      chan struct{}
	done      chan struct{}
}

func NewLogChunker(buildID, tenantID string, limit int64, secrets []string, send func(*tunnelv1.ImageBuildLog)) *LogChunker {
	if limit <= 0 {
		limit = 10 << 20
	}
	l := &LogChunker{
		buildID:  buildID,
		tenantID: tenantID,
		limit:    limit,
		send:     send,
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	seen := make(map[string]struct{}, len(secrets))
	for _, s := range secrets {
		if len(s) < 8 {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		b := []byte(s)
		l.secrets = append(l.secrets, b)
		if len(b) > l.maxSecretLen {
			l.maxSecretLen = len(b)
		}
	}
	go func() {
		defer close(l.done)
		t := time.NewTicker(LogFlushInterval)
		defer t.Stop()
		for {
			select {
			case <-l.stop:
				return
			case <-t.C:
				l.flush(false)
			}
		}
	}()
	return l
}

func (l *LogChunker) Write(p []byte) (int, error) {
	l.mu.Lock()
	if !l.closed && !l.truncated {
		l.buf = append(l.buf, p...)
	}
	full := !l.closed && len(l.buf) >= domain.MaxBuildLogChunk
	l.mu.Unlock()
	if full {
		l.flush(false)
	}
	return len(p), nil
}

func (l *LogChunker) Close() {
	l.mu.Lock()
	if l.closed {
		ch := l.closeDone
		l.mu.Unlock()
		<-ch
		return
	}
	l.closed = true
	ch := make(chan struct{})
	l.closeDone = ch
	l.mu.Unlock()

	defer close(ch)
	close(l.stop)
	<-l.done
	l.flush(true)
}

func (l *LogChunker) flush(final bool) {
	l.sendMu.Lock()
	defer l.sendMu.Unlock()
	for {
		msgs := l.drainLocked(final)
		if len(msgs) == 0 {
			return
		}
		for _, msg := range msgs {
			l.send(msg)
		}
	}
}

func (l *LogChunker) drainLocked(final bool) []*tunnelv1.ImageBuildLog {
	l.mu.Lock()
	defer l.mu.Unlock()
	var msgs []*tunnelv1.ImageBuildLog
	for len(l.buf) > 0 && !l.truncated {
		n := len(l.buf)
		if n > domain.MaxBuildLogChunk-1024 {
			n = domain.MaxBuildLogChunk - 1024
		}
		if !final || n < len(l.buf) {
			if i := bytes.LastIndexByte(l.buf[:n], '\n'); i >= 0 {
				n = i + 1
			} else if n < domain.MaxBuildLogChunk-1024 && !final {
				break
			}
		}
		for k := n; k > 0 && k < len(l.buf); k-- {
			if utf8.RuneStart(l.buf[k]) {
				n = k
				break
			}
		}
		chunk, consumed := redactLogPrefix(l.buf, n, final, l.secrets, l.maxSecretLen)
		if consumed == 0 {
			break
		}
		if consumed >= len(l.buf) {
			if cap(l.buf) > 4*domain.MaxBuildLogChunk {
				l.buf = nil
			} else {
				l.buf = l.buf[:0]
			}
		} else {
			rem := copy(l.buf, l.buf[consumed:])
			l.buf = l.buf[:rem]
		}
		for len(chunk) > 0 && !l.truncated {
			end := min(len(chunk), domain.MaxBuildLogChunk)
			for end > 0 && end < len(chunk) && !utf8.RuneStart(chunk[end]) {
				end--
			}
			if end == 0 {
				end = min(len(chunk), domain.MaxBuildLogChunk)
			}
			part := chunk[:end]
			chunk = chunk[end:]
			trunc := false
			if l.sent+int64(len(part)) > l.limit {
				part = part[:max(l.limit-l.sent, 0)]
				for len(part) > 0 && !utf8.Valid(part) {
					part = part[:len(part)-1]
				}
				trunc, l.truncated, l.buf = true, true, nil
			}
			l.sent += int64(len(part))
			msgs = append(msgs, &tunnelv1.ImageBuildLog{
				BuildId:   l.buildID,
				TenantId:  l.tenantID,
				Seq:       l.seq,
				Data:      part,
				Truncated: trunc,
			})
			l.seq++
		}
	}
	return msgs
}

// external: Go's arm64/amd64 bytealg.Index falls back to scalar Rabin-Karp when len(needle) > 32, so probe with a 16-byte SIMD prefix first.
func indexSecret(haystack, secret []byte) int {
	const simdProbeLen = 16
	if len(secret) <= simdProbeLen {
		return bytes.Index(haystack, secret)
	}
	probe := secret[:simdProbeLen]
	maxStart := len(haystack) - len(secret)
	off := 0
	for off <= maxStart {
		idx := bytes.Index(haystack[off:maxStart+simdProbeLen], probe)
		if idx < 0 {
			return -1
		}
		cand := off + idx
		if bytes.Equal(haystack[cand+simdProbeLen:cand+len(secret)], secret[simdProbeLen:]) {
			return cand
		}
		off = cand + 1
	}
	return -1
}

func redactLogPrefix(buf []byte, n int, final bool, secrets [][]byte, maxSecretLen int) ([]byte, int) {
	if len(secrets) == 0 {
		chunk := make([]byte, n)
		copy(chunk, buf[:n])
		return chunk, n
	}
	var nextStack [8]int
	var nextPos []int
	if len(secrets) <= len(nextStack) {
		nextPos = nextStack[:len(secrets)]
	} else {
		nextPos = make([]int, len(secrets))
	}
	for k := range nextPos {
		nextPos[k] = -2
	}
	chunk := make([]byte, 0, n)
	i := 0
	for i < n {
		bestPos := n
		bestLen := 0
		for k, secret := range secrets {
			pos := nextPos[k]
			if pos == -1 {
				continue
			}
			sLen := len(secret)
			if pos < i {
				end := min(len(buf), n-1+sLen)
				if end-i < sLen {
					nextPos[k] = -1
					continue
				}
				idx := indexSecret(buf[i:end], secret)
				if idx < 0 {
					nextPos[k] = -1
					continue
				}
				pos = i + idx
				nextPos[k] = pos
			}
			if pos < bestPos || (pos == bestPos && sLen > bestLen) {
				bestPos = pos
				bestLen = sLen
			}
		}
		if !final && maxSecretLen > 1 {
			tailStart := max(i, len(buf)-maxSecretLen+1)
			limit := n
			if bestPos < n {
				limit = bestPos + 1
			}
			for p := tailStart; p < limit; p++ {
				rem := buf[p:]
				remLen := len(rem)
				first := rem[0]
				for _, secret := range secrets {
					if remLen < len(secret) && secret[0] == first && bytes.HasPrefix(secret, rem) {
						chunk = append(chunk, buf[i:p]...)
						return chunk, p
					}
				}
			}
		}
		if bestPos < n {
			chunk = append(chunk, buf[i:bestPos]...)
			chunk = append(chunk, redactedBytes...)
			i = bestPos + bestLen
			continue
		}
		chunk = append(chunk, buf[i:n]...)
		return chunk, n
	}
	return chunk, i
}
