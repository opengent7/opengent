package pki

import (
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clock/clocktest"
)

func TestDynamicCertificateAutoRenewsBeforeExpiry(t *testing.T) {
	clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	ca, _, _, err := GenerateCA("test-ca", clk)
	if err != nil {
		t.Fatalf("GenerateCA: %v", err)
	}

	srv, err := NewDynamicServerCert(ca, []string{"gateway.internal"}, 90*24*time.Hour)
	if err != nil {
		t.Fatalf("NewDynamicServerCert: %v", err)
	}
	first, err := srv.GetCertificate(nil)
	if err != nil {
		t.Fatalf("first GetCertificate: %v", err)
	}

	// 59 天后仍复用同一张证书（剩余 31 天 > 30 天续签窗口）。
	clk.Advance(59 * 24 * time.Hour)
	cached, err := srv.GetCertificate(nil)
	if err != nil {
		t.Fatalf("cached GetCertificate: %v", err)
	}
	if cached.Leaf.SerialNumber.Cmp(first.Leaf.SerialNumber) != 0 {
		t.Fatalf("expected cached cert before renewal window")
	}

	// 61 天后进入 30 天续签窗口，自动签发新证书。
	clk.Advance(2 * 24 * time.Hour)
	renewed, err := srv.GetCertificate(nil)
	if err != nil {
		t.Fatalf("renewed GetCertificate: %v", err)
	}
	if renewed.Leaf.SerialNumber.Cmp(first.Leaf.SerialNumber) == 0 {
		t.Fatalf("expected renewed cert inside renewal window")
	}
	if !renewed.Leaf.NotAfter.After(first.Leaf.NotAfter) {
		t.Fatalf("renewed NotAfter = %v, want after %v", renewed.Leaf.NotAfter, first.Leaf.NotAfter)
	}

	cli, err := NewDynamicPlatformClientCert(ca, "control-plane", 90*24*time.Hour)
	if err != nil {
		t.Fatalf("NewDynamicPlatformClientCert: %v", err)
	}
	c1, err := cli.GetClientCertificate(nil)
	if err != nil {
		t.Fatalf("first GetClientCertificate: %v", err)
	}
	clk.Advance(65 * 24 * time.Hour)
	c2, err := cli.GetClientCertificate(nil)
	if err != nil {
		t.Fatalf("renewed GetClientCertificate: %v", err)
	}
	if c2.Leaf.SerialNumber.Cmp(c1.Leaf.SerialNumber) == 0 {
		t.Fatalf("expected renewed platform client cert")
	}
}
