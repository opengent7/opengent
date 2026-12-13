package replay

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

// PGStore is the minimal transactional store interface satisfied by *store.Store.
type PGStore interface {
	WithScope(ctx context.Context, sc store.Scope, fn func(*sqlc.Queries) error) error
	WithScopeTx(ctx context.Context, sc store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error
}

// PGSessionStore persists replay verification metadata counters in PostgreSQL so Gate B
// sessions survive both T3 restarts and Gateway process restarts (D-144).
type PGSessionStore struct {
	st PGStore
}

var _ SessionStore = (*PGSessionStore)(nil)

func NewPGSessionStore(st PGStore) *PGSessionStore {
	return &PGSessionStore{st: st}
}

func (s *PGSessionStore) EnsureSession(ctx context.Context, key SessionKey, fixtureDigest string, expectedSteps int) (SessionState, error) {
	var row sqlc.ReplayVerificationSession
	err := s.st.WithScopeTx(ctx, store.Scope{TenantID: key.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		var qerr error
		row, qerr = q.UpsertReplayVerificationSession(ctx, sqlc.UpsertReplayVerificationSessionParams{
			VerificationRunID: key.VerificationRunID,
			InstanceCertID:    key.InstanceCertID,
			TenantID:          key.TenantID,
			FixtureDigest:     fixtureDigest,
			ExpectedSteps:     int32(expectedSteps), //nolint:gosec // bounded fixture step count
		})
		return qerr
	})
	if err != nil {
		return SessionState{}, fmt.Errorf("upsert replay session: %w", err)
	}
	return sessionStateFromRow(row), nil
}

func (s *PGSessionStore) GetSession(ctx context.Context, key SessionKey) (SessionState, error) {
	var row sqlc.ReplayVerificationSession
	err := s.st.WithScope(ctx, store.Scope{TenantID: key.TenantID}, func(q *sqlc.Queries) error {
		var qerr error
		row, qerr = q.GetReplayVerificationSession(ctx, sqlc.GetReplayVerificationSessionParams{
			TenantID:          key.TenantID,
			VerificationRunID: key.VerificationRunID,
			InstanceCertID:    key.InstanceCertID,
		})
		return qerr
	})
	if err != nil {
		return SessionState{}, err
	}
	return sessionStateFromRow(row), nil
}

func (s *PGSessionStore) MatchAndAdvance(ctx context.Context, key SessionKey, fixture Fixture, method, path, reqDigest string) (MatchOutcome, error) {
	digest, err := fixture.Digest()
	if err != nil {
		return MatchOutcome{}, err
	}
	var outcome MatchOutcome
	err = s.st.WithScopeTx(ctx, store.Scope{TenantID: key.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		row, qerr := q.LockReplayVerificationSession(ctx, sqlc.LockReplayVerificationSessionParams{
			TenantID:          key.TenantID,
			VerificationRunID: key.VerificationRunID,
			InstanceCertID:    key.InstanceCertID,
		})
		if errors.Is(qerr, pgx.ErrNoRows) {
			if row, qerr = q.UpsertReplayVerificationSession(ctx, sqlc.UpsertReplayVerificationSessionParams{
				VerificationRunID: key.VerificationRunID,
				InstanceCertID:    key.InstanceCertID,
				TenantID:          key.TenantID,
				FixtureDigest:     digest,
				ExpectedSteps:     int32(len(fixture.Steps)), //nolint:gosec // bounded fixture step count
			}); qerr != nil {
				return qerr
			}
			row, qerr = q.LockReplayVerificationSession(ctx, sqlc.LockReplayVerificationSessionParams{
				TenantID:          key.TenantID,
				VerificationRunID: key.VerificationRunID,
				InstanceCertID:    key.InstanceCertID,
			})
		}
		if qerr != nil {
			return qerr
		}
		if row.FixtureDigest != digest {
			updated, uerr := q.RecordReplayUnmatchedHit(ctx, sqlc.RecordReplayUnmatchedHitParams{
				TenantID: key.TenantID, VerificationRunID: key.VerificationRunID, InstanceCertID: key.InstanceCertID,
			})
			if uerr != nil {
				return uerr
			}
			outcome = MatchOutcome{Matched: false, State: sessionStateFromRow(updated)}
			return nil
		}
		if int(row.LastSeq) >= 0 && int(row.LastSeq) < len(fixture.Steps) && row.LastRequestDigest == reqDigest {
			updated, uerr := q.RecordReplayDuplicateHit(ctx, sqlc.RecordReplayDuplicateHitParams{
				TenantID: key.TenantID, VerificationRunID: key.VerificationRunID, InstanceCertID: key.InstanceCertID,
			})
			if uerr != nil {
				return uerr
			}
			outcome = MatchOutcome{Matched: true, Duplicate: true, StepIndex: int(row.LastSeq), State: sessionStateFromRow(updated)}
			return nil
		}
		consumed := int(row.ConsumedSteps)
		if consumed < len(fixture.Steps) && stepMatches(fixture.Steps[consumed], method, path, reqDigest) {
			updated, uerr := q.AdvanceReplayVerificationStep(ctx, sqlc.AdvanceReplayVerificationStepParams{
				TenantID:          key.TenantID,
				VerificationRunID: key.VerificationRunID,
				InstanceCertID:    key.InstanceCertID,
				ConsumedSteps:     int32(consumed + 1), //nolint:gosec // bounded step index
				LastSeq:           int32(consumed),     //nolint:gosec // bounded step index
				LastRequestDigest: reqDigest,
			})
			if uerr != nil {
				return uerr
			}
			outcome = MatchOutcome{Matched: true, Duplicate: false, StepIndex: consumed, State: sessionStateFromRow(updated)}
			return nil
		}
		updated, uerr := q.RecordReplayUnmatchedHit(ctx, sqlc.RecordReplayUnmatchedHitParams{
			TenantID: key.TenantID, VerificationRunID: key.VerificationRunID, InstanceCertID: key.InstanceCertID,
		})
		if uerr != nil {
			return uerr
		}
		outcome = MatchOutcome{Matched: false, State: sessionStateFromRow(updated)}
		return nil
	})
	if err != nil {
		return MatchOutcome{}, err
	}
	return outcome, nil
}

func (s *PGSessionStore) RecordT3Restart(ctx context.Context, key SessionKey) (SessionState, error) {
	var row sqlc.ReplayVerificationSession
	err := s.st.WithScopeTx(ctx, store.Scope{TenantID: key.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		var qerr error
		row, qerr = q.RecordReplayT3Restart(ctx, sqlc.RecordReplayT3RestartParams{
			TenantID: key.TenantID, VerificationRunID: key.VerificationRunID, InstanceCertID: key.InstanceCertID,
		})
		return qerr
	})
	if err != nil {
		return SessionState{}, err
	}
	return sessionStateFromRow(row), nil
}

func (s *PGSessionStore) RecordFallbackAttempt(ctx context.Context, key SessionKey) (SessionState, error) {
	var row sqlc.ReplayVerificationSession
	err := s.st.WithScopeTx(ctx, store.Scope{TenantID: key.TenantID}, func(q *sqlc.Queries, _ pgx.Tx) error {
		var qerr error
		row, qerr = q.RecordReplayFallbackAttempt(ctx, sqlc.RecordReplayFallbackAttemptParams{
			TenantID: key.TenantID, VerificationRunID: key.VerificationRunID, InstanceCertID: key.InstanceCertID,
		})
		return qerr
	})
	if err != nil {
		return SessionState{}, err
	}
	return sessionStateFromRow(row), nil
}

func sessionStateFromRow(r sqlc.ReplayVerificationSession) SessionState {
	return SessionState{
		Key: SessionKey{
			TenantID:          r.TenantID,
			VerificationRunID: r.VerificationRunID,
			InstanceCertID:    r.InstanceCertID,
		},
		FixtureDigest:      r.FixtureDigest,
		ExpectedSteps:      int(r.ExpectedSteps),
		ConsumedSteps:      int(r.ConsumedSteps),
		DuplicateHits:      int(r.DuplicateHits),
		UnmatchedHits:      int(r.UnmatchedHits),
		FallbackAttempts:   int(r.FallbackAttempts),
		T3RestartsObserved: int(r.T3RestartsObserved),
		LastSeq:            int(r.LastSeq),
		LastRequestDigest:  r.LastRequestDigest,
	}
}
