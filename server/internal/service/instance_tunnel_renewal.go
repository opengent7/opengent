package service

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/audit"
	"github.com/opengent7/opengent/server/internal/pki"
	"github.com/opengent7/opengent/server/internal/store"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

var _ tunnel.InstanceCertificateRenewer = (*InstanceTunnelService)(nil)

func lockTunnelIdentity(ctx context.Context, q *sqlc.Queries, id string) (sqlc.LockInstanceTunnelIdentityRow, error) {
	inst, err := q.LockInstanceTunnelIdentity(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (inst.TunnelCertSerial == "" || slices.Contains(tunnelClosedStates, inst.State))) {
		return inst, errInstanceTunnelClosed
	}
	return inst, err
}

func (s *InstanceTunnelService) InstanceCertificateRenewed(ctx context.Context, id, oldSerial, newSerial string) error {
	return s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		inst, err := lockTunnelIdentity(ctx, q, id)
		if err != nil {
			return err
		}
		isV1 := inst.TunnelCertV1Serial != "" && inst.TunnelCertV1Serial == oldSerial
		if err := s.rotateTunnelCertificate(ctx, q, inst, oldSerial, newSerial, isV1); err != nil {
			return err
		}
		return q.ClearInstanceTunnelRenewal(ctx, sqlc.ClearInstanceTunnelRenewalParams{TenantID: inst.TenantID, InstanceID: id})
	})
}

func (s *InstanceTunnelService) rotateTunnelCertificate(ctx context.Context, q *sqlc.Queries, inst sqlc.LockInstanceTunnelIdentityRow, oldSerial, newSerial string, isV1 bool) error {
	if inst.TunnelCertSerial != oldSerial || newSerial == "" || oldSerial == newSerial {
		return errInstanceTunnelClosed
	}
	var (
		rows int64
		err  error
	)
	if isV1 {
		rows, err = q.RenewInstanceTunnelCertSerialV1(ctx, sqlc.RenewInstanceTunnelCertSerialV1Params{
			ID: inst.ID, OldSerial: oldSerial, NewSerial: newSerial, ClosedStates: tunnelClosedStates,
		})
	} else {
		rows, err = q.RenewInstanceTunnelCertSerial(ctx, sqlc.RenewInstanceTunnelCertSerialParams{
			ID: inst.ID, OldSerial: oldSerial, NewSerial: newSerial, ClosedStates: tunnelClosedStates,
		})
	}
	if err != nil {
		return err
	}
	if rows != 1 {
		return errInstanceTunnelClosed
	}
	return s.audit.Record(ctx, q, audit.Entry{
		TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "instance-tunnel",
		Action: "renewInstanceTunnelCertificate", ResourceType: "instance", ResourceID: inst.ID,
	})
}

func (s *InstanceTunnelService) RenewInstanceCertificate(ctx context.Context, previous *x509.Certificate, csr *x509.CertificateRequest, sign func() (*x509.Certificate, error)) (*x509.Certificate, error) {
	if previous == nil || previous.SerialNumber == nil || csr == nil || len(csr.RawSubjectPublicKeyInfo) == 0 || sign == nil {
		return nil, errInstanceTunnelClosed
	}
	prevIdent, err := pki.InstanceIdentityFromCertificate(previous)
	if err != nil {
		return nil, errInstanceTunnelClosed
	}
	id := prevIdent.InstanceID
	oldSerial := previous.SerialNumber.Text(16)
	var cert *x509.Certificate
	err = s.store.WithScope(ctx, store.Scope{Platform: true}, func(q *sqlc.Queries) error {
		inst, err := lockTunnelIdentity(ctx, q, id)
		if err != nil {
			return err
		}
		now := s.clock.Now()
		if now.Before(previous.NotBefore) || !now.Before(previous.NotAfter) {
			return errInstanceTunnelClosed
		}
		if prevIdent.BindingClaim != "" {
			if err := verifyBindingMatchesCurrentTopology(ctx, q, inst, prevIdent.BindingClaim); err != nil {
				return err
			}
		}
		if inst.TunnelCertSerial != oldSerial {
			cert, err = s.recoverTunnelCertificate(ctx, q, inst, oldSerial, prevIdent.BindingClaim, csr)
			return err
		}
		cert, err = sign()
		if err != nil {
			return err
		}
		if !matchesTunnelRequest(cert, id, prevIdent.BindingClaim, csr, now) {
			return errInstanceTunnelClosed
		}
		newSerial := cert.SerialNumber.Text(16)
		isV1 := prevIdent.BindingClaim != "" || (inst.TunnelCertV1Serial != "" && inst.TunnelCertV1Serial == oldSerial)
		if err := s.rotateTunnelCertificate(ctx, q, inst, oldSerial, newSerial, isV1); err != nil {
			return err
		}
		until := now.Add(tunnel.InstanceRenewalRecoveryWindow)
		if previous.NotAfter.Before(until) {
			until = previous.NotAfter
		}
		if cert.NotAfter.Before(until) {
			until = cert.NotAfter
		}
		return q.SaveInstanceTunnelRenewal(ctx, sqlc.SaveInstanceTunnelRenewalParams{
			TenantID: inst.TenantID, InstanceID: id, PreviousSerial: oldSerial, IssuedSerial: newSerial,
			CertificateDer: cert.Raw, RecoverUntil: ts(until),
		})
	})
	if err != nil {
		return nil, err
	}
	return cert, nil
}

func (s *InstanceTunnelService) recoverTunnelCertificate(ctx context.Context, q *sqlc.Queries, inst sqlc.LockInstanceTunnelIdentityRow, oldSerial, expectedBinding string, csr *x509.CertificateRequest) (*x509.Certificate, error) {
	receipt, err := q.GetInstanceTunnelRenewal(ctx, sqlc.GetInstanceTunnelRenewalParams{
		TenantID: inst.TenantID, InstanceID: inst.ID, PreviousSerial: oldSerial, IssuedSerial: inst.TunnelCertSerial,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errInstanceTunnelClosed
	}
	if err != nil {
		return nil, err
	}
	if !receipt.IssuedAt.Valid {
		return nil, errInstanceTunnelClosed
	}
	cert, err := x509.ParseCertificate(receipt.CertificateDer)
	now := s.clock.Now()
	if err != nil || !now.Before(receipt.RecoverUntil.Time) || cert.SerialNumber.Text(16) != inst.TunnelCertSerial || !matchesTunnelRequest(cert, inst.ID, expectedBinding, csr, now) {
		return nil, errInstanceTunnelClosed
	}
	if err := s.audit.Record(ctx, q, audit.Entry{
		TenantID: inst.TenantID, ActorType: audit.ActorSystem, ActorID: "instance-tunnel",
		Action: "recoverInstanceTunnelCertificate", ResourceType: "instance", ResourceID: inst.ID,
	}); err != nil {
		return nil, err
	}
	return cert, nil
}

func verifyBindingMatchesCurrentTopology(ctx context.Context, q *sqlc.Queries, inst sqlc.LockInstanceTunnelIdentityRow, claim string) error {
	return verifyTopologyBindingClaim(ctx, q, inst.ID, inst.TargetID, inst.NodeID, inst.DataGeneration, claim)
}

func verifyTopologyBindingClaim(ctx context.Context, q *sqlc.Queries, instanceID string, targetID, nodeID pgtype.Text, dataGeneration int32, claim string) error {
	if claim == "" {
		return nil
	}
	activePlm, err := q.GetActiveSandboxPlacementForInstance(ctx, instanceID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	hasActivePlm := err == nil && activePlm.ID != ""
	switch {
	case strings.HasPrefix(claim, "plm:"):
		if !hasActivePlm || claim != "plm:"+activePlm.ID {
			return errInstanceTunnelClosed
		}
		if !targetID.Valid || activePlm.TargetID != targetID.String || activePlm.DataGeneration != dataGeneration {
			return errInstanceTunnelClosed
		}
		return nil
	case strings.HasPrefix(claim, "node:"):
		if hasActivePlm {
			return errInstanceTunnelClosed
		}
		if !targetID.Valid || targetID.String == "" || !nodeID.Valid || nodeID.String == "" {
			return errInstanceTunnelClosed
		}
		want := "node:" + targetID.String + ":" + nodeID.String + ":" + formatInt32(dataGeneration)
		if claim != want {
			return errInstanceTunnelClosed
		}
		return nil
	default:
		return errInstanceTunnelClosed
	}
}

func formatInt32(v int32) string {
	return strconv.FormatInt(int64(v), 10)
}

func matchesTunnelRequest(cert *x509.Certificate, id, expectedBinding string, csr *x509.CertificateRequest, now time.Time) bool {
	if cert == nil || cert.SerialNumber == nil {
		return false
	}
	ident, err := pki.InstanceIdentityFromCertificate(cert)
	if err != nil || ident.InstanceID != id || ident.BindingClaim != expectedBinding {
		return false
	}
	return !now.Before(cert.NotBefore) && now.Before(cert.NotAfter) &&
		bytes.Equal(cert.RawSubjectPublicKeyInfo, csr.RawSubjectPublicKeyInfo)
}
