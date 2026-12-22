package service

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/auth"
	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/pkg/clock"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type queriesTestStore struct {
	instanceErrorStore
}

func (s queriesTestStore) Queries() *sqlc.Queries { return s.q }

func (s queriesTestStore) WithTx(_ context.Context, fn func(*sqlc.Queries) error) error {
	return fn(s.q)
}

func (s queriesTestStore) WithScopeTx(_ context.Context, _ store.Scope, fn func(*sqlc.Queries, pgx.Tx) error) error {
	return fn(s.q, nil)
}

type fakeRuntimePairing struct {
	issueCalls   int
	bgCalls      int
	revokeCalls  int
	abortCalls   int
	lastAbortID  string
	lastRevokeLb string
}

func (f *fakeRuntimePairing) IssuePairing(context.Context, sqlc.AgentInstance) (runtimeagent.Pairing, error) {
	f.issueCalls++
	return runtimeagent.Pairing{ID: "inner_pair", Credential: "inner_tok"}, nil
}

func (f *fakeRuntimePairing) IssueBreakGlassPairing(context.Context, sqlc.AgentInstance, []string, string) (runtimeagent.Pairing, error) {
	f.bgCalls++
	return runtimeagent.Pairing{ID: "inner_bg", Credential: "inner_bg_tok"}, nil
}

func (f *fakeRuntimePairing) RevokeBreakGlassSessions(_ context.Context, _ sqlc.AgentInstance, label string) error {
	f.revokeCalls++
	f.lastRevokeLb = label
	return nil
}

func (f *fakeRuntimePairing) AbortBreakGlassPairing(_ context.Context, _ sqlc.AgentInstance, pairingID string) error {
	f.abortCalls++
	f.lastAbortID = pairingID
	return nil
}

func TestTrustedIssuerUsesEffectiveRuntimeVersionAndDelegates(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	signer, err := auth.NewAssertionSigner(priv.Seed(), "https://opengent.example", clock.Real{})
	require.NoError(t, err)

	featuresByID := map[string][]string{
		"rtv_new": {domain.RuntimeFeatureTrustedIssuer},
		"rtv_old": {},
	}
	var queriedRuntimeIDs []string
	q := sqlc.New(mockQueryDB{
		queryRow: func(query string, args ...any) pgx.Row {
			if strings.Contains(query, "-- name: GetRuntimeVersionFeatures ") {
				rtID := args[0].(string)
				queriedRuntimeIDs = append(queriedRuntimeIDs, rtID)
				feats, ok := featuresByID[rtID]
				if !ok {
					return instanceErrorRow{err: pgx.ErrNoRows}
				}
				return funcRow{scan: func(dest ...any) error {
					*dest[0].(*[]string) = feats
					return nil
				}}
			}
			return instanceErrorRow{err: pgx.ErrNoRows}
		},
	})
	inner := &fakeRuntimePairing{}
	st := queriesTestStore{instanceErrorStore{q: q}}
	ti := NewTrustedIssuer(st, signer, inner)

	staleSandbox := sqlc.AgentInstance{
		ID:                      "ins_sbx",
		OwnerID:                 "usr_1",
		RuntimeVersionID:        "rtv_new",
		SandboxRuntimeVersionID: pgtype.Text{String: "rtv_old", Valid: true},
	}
	env, err := ti.Env(context.Background(), staleSandbox)
	require.NoError(t, err)
	assert.Nil(t, env)

	pair, err := ti.IssuePairing(context.Background(), staleSandbox)
	require.NoError(t, err)
	assert.Equal(t, "inner_pair", pair.ID)
	assert.Equal(t, 1, inner.issueCalls)

	bgPair, err := ti.IssueBreakGlassPairing(context.Background(), staleSandbox, []string{"env:read"}, "opengent-share-bkg_1")
	require.NoError(t, err)
	assert.Equal(t, "inner_bg", bgPair.ID)
	assert.Equal(t, 1, inner.bgCalls)
	assert.Equal(t, []string{"rtv_old", "rtv_old", "rtv_old"}, queriedRuntimeIDs)

	modern := sqlc.AgentInstance{
		ID:               "ins_modern",
		OwnerID:          "usr_1",
		RuntimeVersionID: "rtv_new",
	}
	env, err = ti.Env(context.Background(), modern)
	require.NoError(t, err)
	assert.Equal(t, "https://opengent.example", env[envTrustedIssuer])
	assert.Equal(t, "ins_modern", env[envTrustedAudience])
	assert.NotEmpty(t, env[envTrustedPublicKey])

	signedPair, err := ti.IssuePairing(context.Background(), modern)
	require.NoError(t, err)
	assert.NotEmpty(t, signedPair.ID)
	assert.False(t, strings.HasPrefix(signedPair.ID, "jti:"))
	assert.NotEmpty(t, signedPair.Credential)

	signedBG, err := ti.IssueBreakGlassPairing(context.Background(), modern, []string{"env:read"}, "opengent-break-glass-bkg_1")
	require.NoError(t, err)
	assert.NotEmpty(t, signedBG.ID)
	assert.False(t, strings.HasPrefix(signedBG.ID, "jti:"))

	require.NoError(t, ti.RevokeBreakGlassSessions(context.Background(), modern, "opengent-break-glass-bkg_1"))
	assert.Equal(t, 1, inner.revokeCalls)
	assert.Equal(t, "opengent-break-glass-bkg_1", inner.lastRevokeLb)

	require.NoError(t, ti.AbortBreakGlassPairing(context.Background(), modern, signedBG.ID))
	assert.Equal(t, 1, inner.abortCalls)
	assert.Equal(t, signedBG.ID, inner.lastAbortID)

	nilInner := NewTrustedIssuer(st, signer, nil)
	require.NoError(t, nilInner.AbortBreakGlassPairing(context.Background(), modern, "id_1"))
}
