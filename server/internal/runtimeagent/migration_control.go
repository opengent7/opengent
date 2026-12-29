package runtimeagent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/oginit"
)

var (
	ErrStaleBootEpoch             = errors.New("STALE_BOOT_EPOCH")
	ErrSnapshotCancelledTombstone = errors.New("SNAPSHOT_CANCELLED_TOMBSTONED")
	ErrMigrationSnapshotFailed    = errors.New("MIGRATION_SNAPSHOT_ALREADY_FAILED")
)

type CancelSnapshotResponse struct {
	UploadQuiesced     bool   `json:"upload_quiesced"`
	TombstonePersisted bool   `json:"tombstone_persisted"`
	BootEpoch          string `json:"boot_epoch"`
}

type MigrationJobCoordinator struct {
	mu        sync.Mutex
	bootEpoch string
	store     *oginit.ControlStateStore

	cancelled map[string]bool
	failed    map[string]bool

	running      bool
	activeKind   string
	activeID     string
	activeStatus *JobStatus
	activeCancel context.CancelFunc
	activeDone   chan struct{}
	activeRest   *domain.RestoreIdentity

	last map[string]*JobStatus
}

func NewMigrationJobCoordinator(bootEpoch string, store *oginit.ControlStateStore) *MigrationJobCoordinator {
	return &MigrationJobCoordinator{
		bootEpoch: bootEpoch,
		store:     store,
		cancelled: map[string]bool{},
		failed:    map[string]bool{},
		last:      map[string]*JobStatus{},
	}
}

func (c *MigrationJobCoordinator) StartSnapshot(ctx context.Context, snapshotID, expectedBootEpoch string) (*JobStatus, context.Context, chan struct{}, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if expectedBootEpoch != "" && expectedBootEpoch != c.bootEpoch {
		return nil, nil, nil, ErrStaleBootEpoch
	}
	if c.cancelled[snapshotID] || (c.store != nil && c.store.IsSnapshotCancelled(snapshotID)) {
		return nil, nil, nil, ErrSnapshotCancelledTombstone
	}
	if c.failed[snapshotID] {
		return nil, nil, nil, ErrMigrationSnapshotFailed
	}
	if cur := c.last["snapshot"]; cur != nil && cur.SnapshotID == snapshotID && (cur.State == JobRunning || cur.State == JobSucceeded) {
		return nil, nil, nil, nil
	}
	if c.running {
		return nil, nil, nil, errors.New("another snapshot or restore is running")
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	st := &JobStatus{SnapshotID: snapshotID, State: JobRunning}
	c.running = true
	c.activeKind = "snapshot"
	c.activeID = snapshotID
	c.activeStatus = st
	c.activeCancel = cancel
	c.activeDone = done
	c.last["snapshot"] = st
	return st, runCtx, done, nil
}

func (c *MigrationJobCoordinator) CancelSnapshot(ctx context.Context, snapshotID, expectedBootEpoch string) (CancelSnapshotResponse, error) {
	c.mu.Lock()
	if expectedBootEpoch == "" || expectedBootEpoch != c.bootEpoch {
		c.mu.Unlock()
		return CancelSnapshotResponse{}, ErrStaleBootEpoch
	}
	c.cancelled[snapshotID] = true
	var (
		cancelFn context.CancelFunc
		doneCh   chan struct{}
	)
	if c.running && c.activeKind == "snapshot" && c.activeID == snapshotID {
		cancelFn = c.activeCancel
		doneCh = c.activeDone
	}
	epoch := c.bootEpoch
	c.mu.Unlock()

	if c.store != nil {
		if err := c.store.RecordCancelledSnapshot(snapshotID, epoch); err != nil {
			return CancelSnapshotResponse{}, fmt.Errorf("persist cancelled snapshot tombstone: %w", err)
		}
	}
	if cancelFn != nil {
		cancelFn()
	}
	if doneCh != nil {
		select {
		case <-doneCh:
		case <-ctx.Done():
			return CancelSnapshotResponse{}, ctx.Err()
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bootEpoch != expectedBootEpoch {
		return CancelSnapshotResponse{}, ErrStaleBootEpoch
	}
	if c.running && c.activeKind == "snapshot" && c.activeID == snapshotID {
		return CancelSnapshotResponse{}, errors.New("snapshot upload goroutine still active after cancel")
	}
	return CancelSnapshotResponse{
		UploadQuiesced:     true,
		TombstonePersisted: c.store != nil,
		BootEpoch:          c.bootEpoch,
	}, nil
}

func (c *MigrationJobCoordinator) StartRestore(ctx context.Context, incoming domain.RestoreIdentity) (*JobStatus, context.Context, chan struct{}, bool, error) {
	c.mu.Lock()
	var (
		oldCancel context.CancelFunc
		oldDone   chan struct{}
	)
	if c.running {
		if c.activeKind != "restore" || c.activeRest == nil {
			c.mu.Unlock()
			return nil, nil, nil, false, errors.New("another snapshot or restore is running")
		}
		cmp := domain.CompareRestoreIdentity(*c.activeRest, incoming)
		switch cmp {
		case domain.RestoreIdempotentReplay:
			c.mu.Unlock()
			return nil, nil, nil, false, nil
		case domain.RestorePreemptUpgrade:
			oldCancel = c.activeCancel
			oldDone = c.activeDone
		case domain.RestoreRejectIdentityMismatch:
			c.mu.Unlock()
			return nil, nil, nil, false, oginit.ErrRestoreIdentityMismatch
		default:
			c.mu.Unlock()
			return nil, nil, nil, false, oginit.ErrRestoreStale
		}
	}
	if c.store != nil {
		cmp, committed, err := c.store.PrepareRestoreFence(incoming)
		if err != nil {
			c.mu.Unlock()
			return nil, nil, nil, false, err
		}
		if cmp == domain.RestoreIdempotentReplay && committed {
			st := &JobStatus{SnapshotID: incoming.SnapshotID, State: JobSucceeded}
			c.last["restore"] = st
			c.mu.Unlock()
			return nil, nil, nil, true, nil
		}
	}
	if oldCancel != nil || oldDone != nil {
		c.mu.Unlock()
		if oldCancel != nil {
			oldCancel()
		}
		if oldDone != nil {
			select {
			case <-oldDone:
			case <-ctx.Done():
				return nil, nil, nil, false, ctx.Err()
			}
		}

		c.mu.Lock()
		if c.running {
			c.mu.Unlock()
			return nil, nil, nil, false, errors.New("restore slot busy after preemption drain")
		}
		if c.store != nil {
			cmp, committed, err := c.store.PrepareRestoreFence(incoming)
			if err != nil {
				c.mu.Unlock()
				return nil, nil, nil, false, err
			}
			if cmp == domain.RestoreIdempotentReplay && committed {
				st := &JobStatus{SnapshotID: incoming.SnapshotID, State: JobSucceeded}
				c.last["restore"] = st
				c.mu.Unlock()
				return nil, nil, nil, true, nil
			}
		}
	}
	defer c.mu.Unlock()
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	idCopy := incoming
	newSt := &JobStatus{SnapshotID: incoming.SnapshotID, State: JobRunning}
	c.running = true
	c.activeKind = "restore"
	c.activeID = incoming.SnapshotID
	c.activeStatus = newSt
	c.activeCancel = cancel
	c.activeDone = done
	c.activeRest = &idCopy
	c.last["restore"] = newSt
	return newSt, runCtx, done, false, nil
}

func (c *MigrationJobCoordinator) Finish(st *JobStatus, done chan struct{}, update func(*JobStatus)) {
	c.mu.Lock()
	if update != nil {
		update(st)
	}
	if st.State == JobFailed && c.activeKind == "snapshot" && c.activeStatus == st {
		c.failed[st.SnapshotID] = true
	}
	if c.activeStatus == st {
		c.running = false
		c.activeCancel = nil
		c.activeDone = nil
		c.activeRest = nil
	}
	c.mu.Unlock()
	if done != nil {
		close(done)
	}
}

func (c *MigrationJobCoordinator) Status(kind string) (JobStatus, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if st := c.last[kind]; st != nil {
		return *st, true
	}
	return JobStatus{}, false
}

var _ = time.Second
