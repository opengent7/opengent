package handler

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func TestStreamPipeCancellationUnblocksWriter(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader, writer, closeStream := newStreamPipe(ctx)
	defer closeStream()
	defer func() {
		if err := reader.Close(); err != nil {
			t.Error(err)
		}
	}()

	written := make(chan error, 1)
	go func() {
		_, err := io.WriteString(writer, ": connected\n\n")
		written <- err
	}()

	cancel()
	select {
	case err := <-written:
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("write error = %v, want closed pipe", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled stream writer remained blocked")
	}
}

func TestStreamPipeCloseFinishesReader(t *testing.T) {
	reader, _, closeStream := newStreamPipe(context.Background())
	defer func() {
		if err := reader.Close(); err != nil {
			t.Error(err)
		}
	}()
	closeStream()
	closeStream()
	if _, err := reader.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("read error = %v, want EOF", err)
	}
}
