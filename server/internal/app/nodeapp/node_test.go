package nodeapp

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
)

type fakeRoutedInstanceStopper struct {
	called bool
	err    error
}

func (f *fakeRoutedInstanceStopper) StopRoutedInstances(ctx context.Context) (int, error) {
	f.called = true
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	return 2, f.err
}

func TestContainRoutedInstancesSurvivesCallerCancellation(t *testing.T) {
	want := errors.New("one instance could not be stopped")
	stopper := &fakeRoutedInstanceStopper{err: want}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := containRoutedInstances(ctx, stopper, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if !stopper.called || !errors.Is(err, want) {
		t.Fatalf("containRoutedInstances called=%v err=%v", stopper.called, err)
	}
}
