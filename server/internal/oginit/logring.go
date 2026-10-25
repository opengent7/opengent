package oginit

import (
	"bytes"
	"io"
	"sync"
	"unicode/utf8"
)

// 实例系统日志的内存缓冲（`GET /instances/{id}/logs`，需求文档 §10.2.3）：og-init 把自己、Runtime Agent 与 T3 Runtime 写到
// 标准输出的行（与节点日志采集看到的内容相同，R12 约定只含系统日志，不含会话正文、提示词与密钥）同时保存在内存中，
// 只保留最近 LogRingLines 行，进程重启后清空。code-server 的输出不进入缓冲。
const (
	// LogRingLines 是缓冲保留的行数。
	LogRingLines = 2000
	// LogLineMax 是单行保存的上限（字节），超出部分截断并加上 LogLineCut。
	LogLineMax = 2048
	// LogTailMax 是一次读取的行数上限。
	LogTailMax = 1000
	// LogTailBytes 是一次读取返回的总字节上限（init.sock 与 Runtime Agent 响应的大小）。
	LogTailBytes = 768 << 10
	// LogLineCut 标记被截断的行。
	LogLineCut = " …[truncated]"
)

// LogRing 是线程安全的行缓冲，实现 io.Writer：按换行切分，未结束的行留到下一次写入。
type LogRing struct {
	mu      sync.Mutex
	lines   []string
	next    int
	full    bool
	partial []byte
	max     int
	lineMax int
}

// NewLogRing 创建保留 lines 行、每行至多 lineMax 字节的缓冲。
func NewLogRing(lines, lineMax int) *LogRing {
	return &LogRing{lines: make([]string, lines), max: lines, lineMax: lineMax}
}

// Write 追加 p 中的完整行；从不返回错误。
func (r *LogRing) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	data := p
	if len(r.partial) > 0 {
		data = append(r.partial, p...)
		r.partial = nil
	}
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		r.add(data[:i])
		data = data[i+1:]
	}
	if len(data) > 0 {
		// 一直没有换行的超长输出按上限切成一行，避免无限增长。
		if len(data) > r.lineMax {
			r.add(data)
		} else {
			r.partial = append([]byte(nil), data...)
		}
	}
	return len(p), nil
}

func (r *LogRing) add(line []byte) {
	line = bytes.TrimRight(line, "\r")
	s := string(line)
	if len(line) > r.lineMax {
		cut := r.lineMax
		for cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}
		s = string(line[:cut]) + LogLineCut
	}
	r.lines[r.next] = s
	r.next++
	if r.next == r.max {
		r.next, r.full = 0, true
	}
}

// Tail 返回最近 n 行（旧的在前，总字节不超过 LogTailBytes）；truncated 表示更早的行已不在返回结果中
// （被缓冲丢弃，或超出 n / 字节上限）。
func (r *LogRing) Tail(n int) (lines []string, truncated bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := r.next
	if r.full {
		count = r.max
	}
	if n <= 0 || n > LogTailMax {
		n = LogTailMax
	}
	truncated = r.full
	if n < count {
		truncated = true
	} else {
		n = count
	}
	out := make([]string, 0, n)
	size := 0
	for i := 1; i <= n; i++ {
		s := r.lines[(r.next-i+r.max)%r.max]
		if size+len(s) > LogTailBytes {
			truncated = true
			break
		}
		size += len(s)
		out = append(out, s)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, truncated
}

// Tee 返回同时写入 w 与 ring 的 Writer；ring 从不失败，w 的错误照常返回。
func Tee(w io.Writer, ring *LogRing) io.Writer { return teeWriter{w: w, ring: ring} }

type teeWriter struct {
	w    io.Writer
	ring *LogRing
}

// Write 保留日志副本，并把底层 Writer 的写入结果原样返回。
func (t teeWriter) Write(p []byte) (int, error) {
	_, _ = t.ring.Write(p)
	return t.w.Write(p)
}
