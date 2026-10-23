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
		chunk := []byte(Redact(string(l.buf[:n]), l.secrets...))
		l.buf = l.buf[n:]
		trunc := false
		if l.sent+int64(len(chunk)) > l.limit {
			chunk = chunk[:max(l.limit-l.sent, 0)]
			for len(chunk) > 0 && !utf8.Valid(chunk) {
				chunk = chunk[:len(chunk)-1]
			}
			trunc, l.truncated, l.buf = true, true, nil
		}
		l.sent += int64(len(chunk))
		l.send(&tunnelv1.ImageBuildLog{BuildId: l.buildID, TenantId: l.tenantID, Seq: l.seq, Data: chunk, Truncated: trunc})
		l.seq++
	}
}
