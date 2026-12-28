package service

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	deadlockMaxAttempts = 5
	deadlockMinBackoff  = 10 * time.Millisecond
	deadlockMaxBackoff  = 100 * time.Millisecond
)

func isPGDeadlock(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40P01"
}

func withDeadlockRetry(ctx context.Context, fn func() error) error {
	var err error
	for attempt := 0; attempt < deadlockMaxAttempts; attempt++ {
		err = fn()
		if err == nil || !isPGDeadlock(err) || attempt == deadlockMaxAttempts-1 {
			return err
		}
		delay := jitteredDeadlockBackoff()
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
	return err
}

func jitteredDeadlockBackoff() time.Duration {
	span := uint64(deadlockMaxBackoff - deadlockMinBackoff)
	var b [8]byte
	_, _ = rand.Read(b[:])
	return deadlockMinBackoff + time.Duration(binary.LittleEndian.Uint64(b[:])%span)
}
