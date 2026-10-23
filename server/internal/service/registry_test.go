package service

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/secret"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestParseBasic(t *testing.T) {
	enc := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	cases := []struct {
		h          string
		user, pass string
		ok         bool
	}{
		{"Basic " + enc("tnt_x.rrc_y:p:w"), "tnt_x.rrc_y", "p:w", true},
		{"basic  " + enc("u:p"), "u", "p", true},
		{"Bearer " + enc("u:p"), "", "", false},
		{"Basic " + enc("u:"), "u", "", false},
		{"Basic " + enc(":p"), "", "p", false},
		{"Basic !!!", "", "", false},
		{"", "", "", false},
	}
	for _, c := range cases {
		u, p, ok := parseBasic(c.h)
		if ok != c.ok || (ok && (u != c.user || p != c.pass)) {
			t.Errorf("%q = %q %q %v", c.h, u, p, ok)
		}
	}
}

// 机器人凭据的密文绑定租户、目标与凭据 ID：换到其他租户或目标的记录上无法解密。
func TestRegistryRobotPurpose(t *testing.T) {
	box, err := secret.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	p := registryRobotPurpose("tnt_a", "tgt_a", "rrc_a")
	if p != "registry_robot:tnt_a:tgt_a:rrc_a" {
		t.Fatalf("purpose = %q", p)
	}
	ct, err := box.Seal([]byte("ogr_secret"), p)
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := box.Open(ct, p); err != nil || string(plain) != "ogr_secret" {
		t.Fatalf("open: %q %v", plain, err)
	}
	for _, other := range []string{
		registryRobotPurpose("tnt_b", "tgt_a", "rrc_a"),
		registryRobotPurpose("tnt_a", "tgt_b", "rrc_a"),
		registryRobotPurpose("tnt_a", "tgt_a", "rrc_b"),
		sandboxCredentialPurpose("tnt_a", "tgt_a"),
	} {
		if _, err := box.Open(ct, other); err == nil {
			t.Errorf("opened with purpose %q", other)
		}
	}
}

// 仓库未启用时：token 接口 503，实例不带凭据，推送令牌不签发。
func TestRegistryServiceDisabled(t *testing.T) {
	s := NewRegistryService(nil, nil, nil, nil, RegistryConfig{Enabled: true}, nil, nil, nil)
	if s.Enabled() {
		t.Fatal("enabled without a signer")
	}
	_, err := s.IssueToken(context.Background(), RegistryTokenRequest{})
	var e *errs.Error
	if !errors.As(err, &e) || e.Code != errs.CodeUnavailable {
		t.Fatalf("issue: %v", err)
	}
	if a, err := s.PullAuthForInstance(context.Background(), sqlc.AgentInstance{Image: "x"}); a != nil || err != nil {
		t.Fatalf("pull auth: %v %v", a, err)
	}
	if _, _, err := s.IssuePushToken("tnt_x", "k", "cib_x", time.Minute); err == nil {
		t.Fatal("push token issued while disabled")
	}
	if err := s.SweepImageGC(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
}
