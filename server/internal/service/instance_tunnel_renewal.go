package service

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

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
		if err := s.rotateTunnelCertificate(ctx, q, inst, oldSerial, newSerial); err != nil {
			return err
		}
		return q.ClearInstanceTunnelRenewal(ctx, sqlc.ClearInstanceTunnelRenewalParams{TenantID: inst.TenantID, InstanceID: id})
	})
}

func (s *InstanceTunnelService) rotateTunnelCertificate(ctx context.Context, q *sqlc.Queries, inst sqlc.LockInstanceTunnelIdentityRow, oldSerial, newSerial string) error {
	if inst.TunnelCertSerial != oldSerial || newSerial == "" || oldSerial == newSerial {
		return errInstanceTunnelClosed
	}
	rows, err := q.RenewInstanceTunnelCertSerial(ctx, sqlc.RenewInstanceTunnelCertSerialParams{
		ID: inst.ID, OldSerial: oldSerial, NewSerial: newSerial, ClosedStates: tunnelClosedStates,
	})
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
	id, err := pki.InstanceIDFromCertificate(previous)
	if err != nil {
		return nil, errInstanceTunnelClosed
	}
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
		if inst.TunnelCertSerial != oldSerial {
			cert, err = s.recoverTunnelCertificate(ctx, q, inst, oldSerial, csr)
			return err
		}
		cert, err = sign()
		if err != nil {
			return err
		}
		if !matchesTunnelRequest(cert, id, csr, now) {
			return errInstanceTunnelClosed
		}
		newSerial := cert.SerialNumber.Text(16)
		if err := s.rotateTunnelCertificate(ctx, q, inst, oldSerial, newSerial); err != nil {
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

func (s *InstanceTunnelService) recoverTunnelCertificate(ctx context.Context, q *sqlc.Queries, inst sqlc.LockInstanceTunnelIdentityRow, oldSerial string, csr *x509.CertificateRequest) (*x509.Certificate, error) {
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
	if err != nil || !now.Before(receipt.RecoverUntil.Time) || cert.SerialNumber.Text(16) != inst.TunnelCertSerial || !matchesTunnelRequest(cert, inst.ID, csr, now) {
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

func matchesTunnelRequest(cert *x509.Certificate, id string, csr *x509.CertificateRequest, now time.Time) bool {
	if cert == nil || cert.SerialNumber == nil {
		return false
	}
	certID, err := pki.InstanceIDFromCertificate(cert)
	return err == nil && certID == id && !now.Before(cert.NotBefore) && now.Before(cert.NotAfter) &&
		bytes.Equal(cert.RawSubjectPublicKeyInfo, csr.RawSubjectPublicKeyInfo)
}
