package gateway

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

func TestBufferResponseWriterCapsSizeAndCancelsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	w := newBufferResponseWriter(maxDecisionReplyBytes, cancel)
	chunk := bytes.Repeat([]byte("a"), 32<<10)
	if n, err := w.Write(chunk); err != nil || n != len(chunk) {
		t.Fatalf("first write: n=%d err=%v", n, err)
	}
	if n, err := w.Write(chunk); err != nil || n != len(chunk) {
		t.Fatalf("second write filling exact cap: n=%d err=%v", n, err)
	}
	if w.overflow || ctx.Err() != nil {
		t.Fatalf("unexpected overflow/cancel at exact cap")
	}
	if _, err := w.Write([]byte("x")); !errors.Is(err, errDecisionReplyTooLarge) {
		t.Fatalf("expected errDecisionReplyTooLarge on overflow, got %v", err)
	}
	if !w.overflow {
		t.Fatalf("expected overflow flag to be set")
	}
	if ctx.Err() == nil {
		t.Fatalf("expected decision context to be cancelled on overflow")
	}
	if w.body.Len() != maxDecisionReplyBytes {
		t.Fatalf("buffer grew beyond cap: %d > %d", w.body.Len(), maxDecisionReplyBytes)
	}
}
