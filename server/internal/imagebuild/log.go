package imagebuild

import (
	"bytes"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/domain"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

// LogFlushInterval 是日志分块的发送间隔。
const LogFlushInterval = time.Second

// LogChunker 把构建输出按行切成 ≤ 64 KiB 的分块（留出掩码替换的余量），对令牌做掩码后交给 send；超过上限时截断并
// 标记，之后的输出丢弃。并发安全。与 Node Agent 的构建日志规则相同（plan-custom-images.md 4.6）。
type LogChunker struct {
	buildID, tenantID string
	limit             int64
	secrets           []string
	send              func(*tunnelv1.ImageBuildLog)

	mu        sync.Mutex
	buf       []byte
	seq       int32
	sent      int64
	truncated bool
	closed    bool
	stop      chan struct{}
	done      chan struct{}
}

// NewLogChunker 创建 LogChunker 并开始按 LogFlushInterval 发送完整的行。limit 不大于 0 时为 10 MiB；不足 8 个字符的
// secrets 不参与掩码。
func NewLogChunker(buildID, tenantID string, limit int64, secrets []string, send func(*tunnelv1.ImageBuildLog)) *LogChunker {
	if limit <= 0 {
		limit = 10 << 20
	}
	l := &LogChunker{buildID: buildID, tenantID: tenantID, limit: limit, send: send, stop: make(chan struct{}), done: make(chan struct{})}
	for _, s := range secrets {
		if len(s) >= 8 {
			l.secrets = append(l.secrets, s)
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

// Write 缓冲输出；缓冲超过一个分块时立即发送完整的行。
func (l *LogChunker) Write(p []byte) (int, error) {
	l.mu.Lock()
	if !l.closed && !l.truncated {
		l.buf = append(l.buf, p...)
	}
	full := len(l.buf) >= domain.MaxBuildLogChunk
	l.mu.Unlock()
	if full {
		l.flush(false)
	}
	return len(p), nil
}

// Close 发送剩余的输出并停止（只能调用一次）。
func (l *LogChunker) Close() {
	close(l.stop)
	<-l.done
	l.flush(true)
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
}

func (l *LogChunker) flush(final bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for len(l.buf) > 0 && !l.truncated {
		n := len(l.buf)
		if n > domain.MaxBuildLogChunk-1024 {
			n = domain.MaxBuildLogChunk - 1024
		}
		if !final || n < len(l.buf) {
			if i := bytes.LastIndexByte(l.buf[:n], '\n'); i >= 0 {
				n = i + 1
			} else if n < domain.MaxBuildLogChunk-1024 && !final {
				return // 等待行结束
			}
		}
		for k := n; k > 0 && k < len(l.buf); k-- {
			if utf8.RuneStart(l.buf[k]) {
				n = k
				break
			}
		}
		chunk, consumed := redactLogPrefix(l.buf, n, final, l.secrets)
		if consumed == 0 {
			return // 可能是跨 Write 的令牌前缀，等后续数据后再决定。
		}
		l.buf = l.buf[consumed:]
		// 短令牌替换为 [redacted] 后可能变长，分块上限必须在掩码之后检查。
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
			l.send(&tunnelv1.ImageBuildLog{BuildId: l.buildID, TenantId: l.tenantID, Seq: l.seq, Data: part, Truncated: trunc})
			l.seq++
		}
	}
}

// redactLogPrefix 在原始缓冲上匹配令牌，允许完整匹配越过分块边界；未收齐的前缀留给下次 Write。
func redactLogPrefix(buf []byte, n int, final bool, secrets []string) ([]byte, int) {
	chunk := make([]byte, 0, n)
	i := 0
	for i < n {
		matched := 0
		for _, secret := range secrets {
			if !final && len(buf)-i < len(secret) && bytes.HasPrefix([]byte(secret), buf[i:]) {
				return chunk, i
			}
			if bytes.HasPrefix(buf[i:], []byte(secret)) {
				matched = max(matched, len(secret))
			}
		}
		if matched > 0 {
			chunk = append(chunk, "[redacted]"...)
			i += matched
			continue
		}
		chunk = append(chunk, buf[i])
		i++
	}
	return chunk, i
}
