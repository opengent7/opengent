package vercel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

const (
	maxSnapshotPages      = 100
	maxSnapshots          = maxSnapshotPages * 50
	snapshotDeleteWorkers = 8
)

var errSnapshotBusy = errors.New("vercel: snapshot is still changing")

func (s apiSnapshot) matchesScope(t sandbox.Target, name string) bool {
	return validHandle(s.ID) && validHandle(s.SourceSessionID) &&
		(s.SandboxName == nil || *s.SandboxName == name) &&
		(s.TeamID == nil || *s.TeamID == t.Options[OptionTeamID]) &&
		(s.ProjectID == nil || *s.ProjectID == t.Options[OptionProjectID]) &&
		(s.Region == "" || t.Options[OptionRegion] == "" || s.Region == t.Options[OptionRegion])
}

func (d *Driver) snapshots(ctx context.Context, t sandbox.Target, name string) (map[string]string, error) {
	sources := make(map[string]string)
	seen := make(map[string]bool)
	cursors := make(map[string]bool)
	q := url.Values{"project": {t.Options[OptionProjectID]}, "name": {name}, "limit": {"50"}}
	for range maxSnapshotPages {
		var res struct {
			Snapshots  []apiSnapshot `json:"snapshots"`
			Pagination struct {
				Count *int            `json:"count"`
				Next  json.RawMessage `json:"next"`
			} `json:"pagination"`
		}
		if err := d.do(ctx, t, http.MethodGet, "/v2/sandboxes/snapshots", q, nil, &res); err != nil {
			return nil, fmt.Errorf("vercel: list snapshots of sandbox %s: %w", name, err)
		}
		if res.Snapshots == nil || len(res.Snapshots) > 50 || len(res.Pagination.Next) == 0 ||
			res.Pagination.Count == nil || *res.Pagination.Count != len(res.Snapshots) {
			return nil, fmt.Errorf("%w: invalid snapshot page", ErrOwnership)
		}
		for _, s := range res.Snapshots {
			if !s.matchesScope(t, name) {
				return nil, fmt.Errorf("%w: snapshot scope or handle", ErrOwnership)
			}
			if seen[s.ID] {
				return nil, fmt.Errorf("%w: duplicate snapshot", ErrOwnership)
			}
			seen[s.ID] = true
			switch s.Status {
			case "deleted":
				continue
			case "created", "ready":
				sources[s.ID] = s.SourceSessionID
			case "creating", "pending", "deleting", "snapshotting":
				return nil, errSnapshotBusy
			default:
				return nil, fmt.Errorf("%w: unknown snapshot status", ErrOwnership)
			}
		}
		next := string(res.Pagination.Next)
		if next == "null" || next == `""` {
			return sources, nil
		}
		if next[0] == '"' {
			if err := json.Unmarshal(res.Pagination.Next, &next); err != nil || strings.TrimSpace(next) == "" || len(next) > 4096 {
				return nil, fmt.Errorf("%w: invalid snapshot cursor", ErrOwnership)
			}
		} else if _, err := strconv.ParseUint(next, 10, 64); err != nil {
			return nil, fmt.Errorf("%w: invalid numeric snapshot cursor", ErrOwnership)
		}
		if cursors[next] {
			return nil, fmt.Errorf("%w: snapshot pagination loop", ErrOwnership)
		}
		cursors[next] = true
		q.Set("cursor", next)
	}
	return nil, fmt.Errorf("%w: snapshot pagination exceeded %d pages", ErrOwnership, maxSnapshotPages)
}

func (d *Driver) Delete(ctx context.Context, t sandbox.Target, req provider.DeleteRequest) error {
	if req.KeepData {
		return provider.ErrDataNotProtected
	}
	wait := d.PurgeWait
	if wait <= 0 {
		wait = time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	r, release, err := d.acquire(ctx, t, req.Instance)
	if err != nil {
		return err
	}
	defer release()
	if handle := strings.TrimSpace(req.ProviderHandle); handle != "" && handle != r.proof.Scope.Name && (r.proof.Session == "" || handle != r.proof.Session) {
		return fmt.Errorf("%w: provider handle %q does not match sandbox %q", ErrOwnership, handle, r.proof.Scope.Name)
	}
	discoverOnMissingHandle := strings.TrimSpace(req.ProviderHandle) == "" && req.OnDiscoveredHandle != nil
	if discoverOnMissingHandle {
		cur, gerr := r.get(ctx)
		if gerr != nil {
			return gerr
		}
		if cur != nil {
			req.OnDiscoveredHandle(cur.Sandbox.Name)
			return fmt.Errorf("%w: %s", provider.ErrDiscoveredHandleRequiresPersist, cur.Sandbox.Name)
		}
	}
	var onDiscover func(string)
	if discoverOnMissingHandle {
		onDiscover = req.OnDiscoveredHandle
	}
	if err := r.purge(ctx, onDiscover); err != nil {
		if errors.Is(err, provider.ErrDiscoveredHandleRequiresPersist) {
			return err
		}
		return fmt.Errorf("%w: %w", ErrDataCleanupRequired, err)
	}
	return nil
}

type deleteProgress struct {
	session           string
	primaryAccepted   bool
	finalSnapshot     string
	acceptedSnapshots map[string]bool
	onDiscover        func(string)
}

func (r *resource) purge(ctx context.Context, onDiscover func(string)) error {
	progress := &deleteProgress{session: r.proof.Session, acceptedSnapshots: make(map[string]bool), onDiscover: onDiscover}
	failures := 0
	backoff := r.d.interval()
	for {
		done, immediate, err := r.deleteStep(ctx, progress)
		if done {
			return err
		}
		if err == nil && immediate {
			failures = 0
			backoff = r.d.interval()
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("vercel: waiting for verified deletion: %w", err)
			}
			continue
		}
		wait := r.d.interval()
		switch {
		case err == nil:
			failures = 0
			backoff = r.d.interval()
		case isBusy(err) || isConflict(err) || errors.Is(err, errSnapshotBusy):
			wait = backoff
			backoff = min(backoff*2, 5*time.Second)
		default:
			e, ok := asAPI(err)
			if !ok || failures >= 2 || (e.Status < 500 && e.Status != http.StatusTooManyRequests) || e.RetryAfter > maxRetryAfter {
				return err
			}
			failures++
			wait = max(e.RetryAfter, wait)
		}
		if err := r.d.sleepFor(ctx, wait, "waiting for verified deletion"); err != nil {
			return err
		}
	}
}

func isRetryableDeleteErr(err error) bool {
	if isBusy(err) || isConflict(err) || errors.Is(err, errSnapshotBusy) {
		return true
	}
	e, ok := asAPI(err)
	return ok && (e.Status >= 500 || e.Status == http.StatusTooManyRequests) && e.RetryAfter <= maxRetryAfter
}

func (r *resource) deleteStep(ctx context.Context, progress *deleteProgress) (done, immediate bool, err error) {
	if err := r.checkRevision(ctx); err != nil {
		return false, false, err
	}
	p := &r.proof
	s, err := r.get(ctx)
	if err != nil {
		return false, false, err
	}
	if s != nil {
		if progress.onDiscover != nil {
			progress.onDiscover(s.Sandbox.Name)
			return true, false, fmt.Errorf("%w: %s", provider.ErrDiscoveredHandleRequiresPersist, s.Sandbox.Name)
		}
		if p.Removed {
			return false, false, fmt.Errorf("%w: sandbox reappeared after deletion", ErrOwnership)
		}
		if progress.session != "" && progress.session != s.Sandbox.CurrentSessionID {
			return false, false, fmt.Errorf("%w: session changed during cleanup", ErrOwnership)
		}
		progress.session = s.Sandbox.CurrentSessionID
		if err := r.bind(ctx, s, false); err != nil {
			return false, false, err
		}
		if progress.primaryAccepted {
			return false, false, nil
		}
		p.Deleting = true
		if err := r.saveBound(ctx, s); err != nil {
			return false, false, err
		}
		if err := r.recheck(ctx, s); err != nil {
			return false, false, err
		}
		q := url.Values{"projectId": {p.Scope.Project}}
		if s.Sandbox.Status == "stopped" {
			q.Set("deleteOrphanSnapshots", "true")
		}
		var ack struct {
			Sandbox *apiSandbox `json:"sandbox"`
		}
		err = r.d.do(ctx, r.t, http.MethodDelete, "/v2/sandboxes/"+url.PathEscape(p.Scope.Name), q, nil, &ack)
		if err != nil {
			if isNotFound(err) {
				return false, false, nil
			}
			return false, false, err
		}
		if sb := ack.Sandbox; sb != nil {
			if err := p.Scope.verifySandbox(*sb); err != nil || sb.CurrentSessionID != p.Session ||
				s.Sandbox.Status == "stopped" && sb.CurrentSnapshotID != p.Snapshot {
				return false, false, fmt.Errorf("%w: wrong sandbox in deletion response", ErrOwnership)
			}
			if sb.CurrentSnapshotID != p.Snapshot {
				progress.finalSnapshot = sb.CurrentSnapshotID
			}
		}
		progress.primaryAccepted = true
		return false, progress.finalSnapshot == "", nil
	}
	snaps, err := r.d.snapshots(ctx, r.t, p.Scope.Name)
	if err != nil {
		return false, false, err
	}
	if r.raw == nil && len(snaps) > 0 {
		return false, false, fmt.Errorf("%w: unproven orphan snapshots", ErrOwnership)
	}
	if progress.finalSnapshot != "" {
		if snaps[progress.finalSnapshot] != progress.session {
			return false, false, fmt.Errorf("%w: final snapshot does not match deletion response", ErrOwnership)
		}
		progress.finalSnapshot = ""
	}
	if current, err := r.get(ctx); err != nil || current != nil {
		if err != nil {
			return false, false, err
		}
		if progress.onDiscover != nil {
			progress.onDiscover(current.Sandbox.Name)
			return true, false, fmt.Errorf("%w: %s", provider.ErrDiscoveredHandleRequiresPersist, current.Sandbox.Name)
		}
		return false, false, fmt.Errorf("%w: sandbox reappeared during cleanup", ErrOwnership)
	}
	p.Deleting, p.Removed = true, true
	if err := r.verifySnapshots(snaps, ""); err != nil {
		return false, false, err
	}
	if len(snaps) > 0 && progress.onDiscover != nil {
		progress.onDiscover(p.Scope.Name)
		return true, false, fmt.Errorf("%w: %s", provider.ErrDiscoveredHandleRequiresPersist, p.Scope.Name)
	}
	if r.raw != nil {
		if err := r.save(ctx); err != nil {
			return false, false, err
		}
	}
	remaining, err := r.d.snapshots(ctx, r.t, p.Scope.Name)
	if err != nil {
		return false, false, err
	}
	if !maps.Equal(remaining, snaps) {
		if err := r.verifySnapshots(remaining, ""); err != nil {
			return false, false, err
		}
		if len(remaining) > 0 && progress.onDiscover != nil {
			progress.onDiscover(p.Scope.Name)
			return true, false, fmt.Errorf("%w: %s", provider.ErrDiscoveredHandleRequiresPersist, p.Scope.Name)
		}
		return false, false, nil
	}
	if len(snaps) == 0 {
		return true, false, r.replace(ctx, nil)
	}
	if err := r.checkRevision(ctx); err != nil {
		return false, false, err
	}
	return r.deleteSnapshots(ctx, snaps, progress)
}

func (r *resource) deleteSnapshots(ctx context.Context, snaps map[string]string, progress *deleteProgress) (done, immediate bool, err error) {
	pending := make([]string, 0, len(snaps))
	for id := range snaps {
		if !progress.acceptedSnapshots[id] {
			pending = append(pending, id)
		}
	}
	if len(pending) == 0 {
		return false, false, nil
	}
	slices.Sort(pending)

	if len(pending) == 1 {
		id := pending[0]
		accepted, err := r.deleteSnapshot(ctx, id, snaps[id])
		if err != nil {
			return false, false, err
		}
		if accepted {
			progress.acceptedSnapshots[id] = true
			return false, true, nil
		}
		return false, false, nil
	}

	batchCtx, cancelBatch := context.WithCancel(ctx)
	defer cancelBatch()

	workers := min(snapshotDeleteWorkers, len(pending))
	accepted := make([]bool, len(pending))
	var (
		next         atomic.Int64
		mu           sync.Mutex
		ownershipErr error
		batchErr     error
		wg           sync.WaitGroup
	)
	recordErr := func(err error) {
		mu.Lock()
		if errors.Is(err, ErrOwnership) {
			if ownershipErr == nil {
				ownershipErr = err
			}
			mu.Unlock()
			cancelBatch()
			return
		}
		if ctx.Err() == nil && (ownershipErr != nil || batchErr != nil) {
			if _, ok := asAPI(err); !ok {
				mu.Unlock()
				return
			}
		}
		if batchErr == nil || (isRetryableDeleteErr(batchErr) && !isRetryableDeleteErr(err)) {
			batchErr = err
		}
		mu.Unlock()
		cancelBatch()
	}

	for range workers {
		wg.Go(func() {
			for {
				if batchCtx.Err() != nil {
					return
				}
				i := int(next.Add(1) - 1)
				if i >= len(pending) {
					return
				}
				id := pending[i]
				ok, err := r.deleteSnapshot(batchCtx, id, snaps[id])
				if err != nil {
					recordErr(err)
					return
				}
				if ok {
					accepted[i] = true
				}
			}
		})
	}
	wg.Wait()

	newlyAccepted := 0
	for i, ok := range accepted {
		if ok {
			progress.acceptedSnapshots[pending[i]] = true
			newlyAccepted++
		}
	}
	if ownershipErr != nil {
		return false, false, ownershipErr
	}
	if batchErr != nil {
		return false, false, batchErr
	}
	if err := ctx.Err(); err != nil {
		return false, false, err
	}
	return false, newlyAccepted > 0, nil
}

func (r *resource) deleteSnapshot(ctx context.Context, id, expectedSource string) (accepted bool, err error) {
	var ack struct {
		Snapshot *apiSnapshot `json:"snapshot"`
	}
	if err := r.d.do(ctx, r.t, http.MethodDelete, "/v2/sandboxes/snapshots/"+url.PathEscape(id), nil, nil, &ack); err != nil {
		if isNotFound(err) {
			return false, nil
		}
		return false, err
	}
	if snap := ack.Snapshot; snap != nil && (snap.ID != id || snap.SourceSessionID != expectedSource || !snap.matchesScope(r.t, r.proof.Scope.Name)) {
		return false, fmt.Errorf("%w: wrong snapshot in deletion response", ErrOwnership)
	}
	return true, nil
}

func (d *Driver) VerifyEphemeralAbsent(ctx context.Context, t sandbox.Target, inst provider.Instance, providerHandle string) (bool, error) {
	r, err := d.resource(ctx, t, inst)
	if err != nil {
		return false, err
	}
	name := r.proof.Scope.Name
	if providerHandle != "" && providerHandle != name && providerHandle != r.proof.Session {
		return false, fmt.Errorf("%w: unknown provider handle", ErrOwnership)
	}
	if r.raw != nil {
		return false, nil
	}
	for range 2 {
		s, err := r.get(ctx)
		if err != nil || s != nil {
			return false, err
		}
		snaps, err := d.snapshots(ctx, t, name)
		if err != nil || len(snaps) != 0 {
			return false, err
		}
	}
	if err := r.checkRevision(ctx); err != nil {
		return false, err
	}
	return true, nil
}
