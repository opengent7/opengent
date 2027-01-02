package cloudvm

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

func generateTestClientSigner(t *testing.T) (ssh.Signer, string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
}

func startFakeTokenDropSSHServer(t *testing.T, hostSigner ssh.Signer, clientPub ssh.PublicKey, sockPath string) (addr string, hits *atomic.Int32) {
	t.Helper()
	var counter atomic.Int32
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(key.Marshal(), clientPub.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("unauthorized client key")
		},
	}
	cfg.AddHostKey(hostSigner)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })

	go func() {
		for {
			rawConn, err := lis.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				_, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for newChan := range chans {
					if newChan.ChannelType() != "session" {
						_ = newChan.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					ch, chReqs, err := newChan.Accept()
					if err != nil {
						continue
					}
					go func(channel ssh.Channel, requests <-chan *ssh.Request) {
						defer func() { _ = channel.Close() }()
						for req := range requests {
							if req.Type == "exec" {
								_ = req.Reply(true, nil)
								counter.Add(1)
								var out bytes.Buffer
								err := oginit.RunTokenDropClient(context.Background(), sockPath, channel, &out)
								_, _ = channel.Write(out.Bytes())
								exitCode := uint32(0)
								if err != nil {
									exitCode = 1
								}
								_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{Status: exitCode}))
								return
							}
							_ = req.Reply(false, nil)
						}
					}(ch, chReqs)
				}
			}(rawConn)
		}
	}()
	return lis.Addr().String(), &counter
}

func TestPlacementHostKeyAndNoCloudSeedSecurity(t *testing.T) {
	t.Parallel()

	k1, err := GeneratePlacementHostKey()
	if err != nil {
		t.Fatalf("GeneratePlacementHostKey 1: %v", err)
	}
	k2, err := GeneratePlacementHostKey()
	if err != nil {
		t.Fatalf("GeneratePlacementHostKey 2: %v", err)
	}
	defer k2.Zero()

	if k1.PublicKeyAuthorized == k2.PublicKeyAuthorized {
		t.Fatal("each placement must get a unique Ed25519 host key")
	}
	if !strings.HasPrefix(k1.PublicKeyAuthorized, "ssh-ed25519 ") {
		t.Fatalf("unexpected authorized key format: %q", k1.PublicKeyAuthorized)
	}
	if _, err := ParseExpectedSSHHostPubKey(k1.PublicKeyAuthorized); err != nil {
		t.Fatalf("ParseExpectedSSHHostPubKey valid: %v", err)
	}

	_, clientPub := generateTestClientSigner(t)
	seed, err := BuildNoCloudSeed(NoCloudSeedConfig{
		InstanceID:            "ins_cloudvm_1",
		PlacementID:           "plm_cloudvm_1",
		HostKey:               k1,
		ClientAuthorizedKey:   clientPub,
		PlatformAllowAddrs:    []string{"enroll.opengent.example:8443", "hub.opengent.example:8444"},
		TokenDropAllowedCIDRs: []string{"198.51.100.10/32", "2001:db8:1::10/128"},
		Env:                   map[string]string{"OPENGENT_TUNNEL_ENROLL": "enroll.opengent.example:8443"},
	})
	if err != nil {
		t.Fatalf("BuildNoCloudSeed: %v", err)
	}

	if err := validateNoCloudSeedTemplateContract(seed); err != nil {
		t.Fatalf("validateNoCloudSeedTemplateContract: %v", err)
	}
	ud := string(seed.UserData)
	for _, want := range []string{
		"datasource_list: [ NoCloud ]",
		"ssh_deletekeys: true",
		"ssh_genkeytypes: []",
		"ssh_keys:",
		"ed25519_private: |",
		"ed25519_public: " + k1.PublicKeyAuthorized,
		"/etc/ssh/sshd_config.d/99-opengent-tokendrop.conf",
		"opengent-netguard.service",
		"opengent-runtime-mounts.service",
		"opengent-tokendrop.service",
		oginit.DefaultControlDir,
		"/dev/disk/by-label/cidata",
	} {
		if !strings.Contains(ud, want) {
			t.Fatalf("NoCloud UserData missing %q", want)
		}
	}

	files, err := ExtractNoCloudFiles(seed.UserData)
	if err != nil {
		t.Fatalf("ExtractNoCloudFiles: %v", err)
	}
	simFS := map[string][]byte{
		"/etc/ssh/ssh_host_rsa_key":     []byte("template-rsa-stale"),
		"/etc/ssh/ssh_host_ed25519_key": []byte("template-ed25519-stale"),
	}
	for p, content := range files {
		simFS[p] = content
	}
	for p := range simFS {
		if strings.HasPrefix(p, "/etc/ssh/ssh_host_") {
			delete(simFS, p)
		}
	}
	privInstalled, pubInstalled, err := ExtractNoCloudHostKey(seed.UserData)
	if err != nil {
		t.Fatalf("ExtractNoCloudHostKey: %v", err)
	}
	simFS["/etc/ssh/ssh_host_ed25519_key"] = privInstalled
	simFS["/etc/ssh/ssh_host_ed25519_key.pub"] = []byte(pubInstalled + "\n")
	installedSigner, err := ssh.ParsePrivateKey(simFS["/etc/ssh/ssh_host_ed25519_key"])
	if err != nil {
		t.Fatalf("parse post-cc_ssh host key: %v", err)
	}
	if strings.TrimSpace(string(ssh.MarshalAuthorizedKey(installedSigner.PublicKey()))) != k1.PublicKeyAuthorized {
		t.Fatal("post-cc_ssh installed host key does not match pre-bound placement pubkey")
	}

	badWriteFilesSeed := &NoCloudSeed{
		MetaData: append([]byte(nil), seed.MetaData...),
		UserData: append(append([]byte(nil), seed.UserData...), []byte("  - path: /etc/ssh/ssh_host_ed25519_key\n    content: Zm9v\n")...),
	}
	if err := validateNoCloudSeedTemplateContract(badWriteFilesSeed); !errors.Is(err, ErrNoCloudConfigInvalid) {
		t.Fatalf("seed placing ssh host key in write_files must be rejected, got %v", err)
	}
	wantSSHConfB64 := base64.StdEncoding.EncodeToString([]byte(strings.Join([]string{
		"HostKey /etc/ssh/ssh_host_ed25519_key",
		"PasswordAuthentication no",
		"KbdInteractiveAuthentication no",
		"PermitRootLogin no",
		"AllowUsers " + TokenDropUser,
		"Match User " + TokenDropUser,
		"  ForceCommand " + TokenDropForcedCommand,
		"  AllowTcpForwarding no",
		"  X11Forwarding no",
		"  AllowAgentForwarding no",
		"  PermitTTY no",
		"",
	}, "\n")))
	if !strings.Contains(ud, wantSSHConfB64) {
		t.Fatal("NoCloud UserData missing base64 sshd ForceCommand config")
	}
	wantAuthLine := "from=\"198.51.100.10/32,2001:db8:1::10/128\",command=\"" + TokenDropForcedCommand + "\",no-port-forwarding,no-X11-forwarding,no-agent-forwarding,no-pty " + clientPub + "\n"
	if !strings.Contains(ud, base64.StdEncoding.EncodeToString([]byte(wantAuthLine))) {
		t.Fatal("NoCloud UserData missing authorized_keys from= CIDR restriction and forced command")
	}
	netguardUnit := renderNetguardUnit()
	if !strings.Contains(netguardUnit, "iptables -I OUTPUT ! -o lo -d 127.0.0.0/8 -j REJECT") ||
		!strings.Contains(netguardUnit, "ip6tables -I OUTPUT ! -o lo -d ::1/128 -j REJECT") {
		t.Fatalf("netguard unit must block off-interface loopback without breaking lo: %s", netguardUnit)
	}
	if strings.Contains(netguardUnit, "iptables -I OUTPUT -d 127.0.0.0/8 -j REJECT") {
		t.Fatalf("netguard unit must not block VM local lo interface: %s", netguardUnit)
	}
	if !strings.Contains(ud, base64.StdEncoding.EncodeToString([]byte(netguardUnit))) {
		t.Fatal("NoCloud UserData missing base64-encoded netguard unit")
	}
	for _, cidr := range NetguardBlockedCIDRs() {
		if !strings.Contains(netguardUnit, cidr) {
			t.Fatalf("netguard unit missing blocked CIDR %s", cidr)
		}
	}
	if !strings.Contains(string(seed.MetaData), "imds-disabled: true") {
		t.Fatalf("NoCloud MetaData missing imds-disabled: %s", string(seed.MetaData))
	}

	privCopy := append([]byte(nil), k1.PrivateKeyPEM()...)
	k1.Zero()
	if len(k1.PrivateKeyPEM()) != 0 {
		t.Fatal("Zero() did not clear private PEM slice")
	}
	if bytes.Equal(privCopy, make([]byte, len(privCopy))) {
		t.Fatal("sanity check: original PEM copy should be non-zero")
	}
	seed.Zero()
	if len(seed.UserData) != 0 || len(seed.MetaData) != 0 {
		t.Fatal("seed.Zero() did not clear buffers")
	}

	_, err = BuildNoCloudSeed(NoCloudSeedConfig{
		InstanceID:          "ins_1",
		PlacementID:         "plm_1",
		HostKey:             k2,
		ClientAuthorizedKey: clientPub,
		Env:                 map[string]string{sandbox.TokenEnv: "ogi_leaked"},
	})
	if !errors.Is(err, ErrNoCloudConfigInvalid) {
		t.Fatalf("expected ErrNoCloudConfigInvalid when TokenEnv present, got %v", err)
	}

	for _, badAddr := range []string{
		"169.254.169.254:80",
		"100.100.100.200:80",
		"100.64.0.1:443",
		"10.0.0.1:443",
		"172.16.0.1:443",
		"192.168.1.1:443",
		"127.0.0.1:8443",
		"0.0.0.0:443",
		"224.0.0.1:443",
		"[fd00:ec2::254]:80",
		"[fd20:ce::254]:80",
		"[fe80::1]:80",
		"[fe80::1%eth0]:80",
		"[::1]:8443",
		"[::]:443",
		"[::ffff:169.254.169.254]:80",
		"[::ffff:127.0.0.1]:8443",
		"[64:ff9b::169.254.169.254]:80",
		"metadata.google.internal:80",
		"evil.example;rm -rf /:443",
		"https://enroll.opengent.example:443",
	} {
		if err := ValidatePublicPlatformAddr(badAddr); !errors.Is(err, ErrForbiddenNetAddress) {
			t.Fatalf("ValidatePublicPlatformAddr(%q) = %v, want ErrForbiddenNetAddress", badAddr, err)
		}
	}

	for _, badCIDR := range []string{
		"0.0.0.0/0",
		"::/0",
		"198.51.100.0/24",
		"2001:db8:1::/64",
		"169.254.169.254/32",
		"100.100.100.200/32",
		"100.64.0.1/32",
		"10.0.0.5/32",
		"127.0.0.1/32",
		"fd00:ec2::254/128",
		"fd20:ce::254/128",
		"fe80::1/128",
		"::ffff:198.51.100.10/128",
		"64:ff9b::169.254.169.254/128",
	} {
		if err := ValidateTokenDropAllowedCIDR(badCIDR); !errors.Is(err, ErrForbiddenNetAddress) {
			t.Fatalf("ValidateTokenDropAllowedCIDR(%q) = %v, want ErrForbiddenNetAddress", badCIDR, err)
		}
	}
}

func TestParseExpectedSSHHostPubKeyMatrix(t *testing.T) {
	t.Parallel()

	rsaPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaPub, err := ssh.NewPublicKey(&rsaPriv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	edKey, err := GeneratePlacementHostKey()
	if err != nil {
		t.Fatal(err)
	}
	defer edKey.Zero()

	cases := []struct {
		name    string
		input   string
		wantErr error
	}{
		{"empty", "", ErrSSHHostKeyMissing},
		{"whitespace", "   ", ErrSSHHostKeyMissing},
		{"malformed", "not-an-ssh-key", ErrSSHHostKeyInvalid},
		{"rsa rejected", strings.TrimSpace(string(ssh.MarshalAuthorizedKey(rsaPub))), ErrSSHHostKeyInvalid},
		{"multiline rejected", edKey.PublicKeyAuthorized + "\n" + edKey.PublicKeyAuthorized, ErrSSHHostKeyInvalid},
		{"valid ed25519", edKey.PublicKeyAuthorized, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseExpectedSSHHostPubKey(tc.input)
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestDeliverTokenOverSSHFixedHostKeyAndRedlines(t *testing.T) {
	t.Parallel()

	base, err := os.MkdirTemp("", "ogssh-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	stateDir := filepath.Join(base, "rt")
	if err := os.MkdirAll(filepath.Join(stateDir, "identity"), 0o700); err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(base, "td.sock")

	unixLis, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	tdSrv := &oginit.TokenDropServer{
		PeerCred:            func(net.Conn) (oginit.PeerCred, error) { return oginit.PeerCred{UID: 10050, GID: 10050, PID: 77}, nil },
		AllowedUID:          10050,
		HasAllowedUID:       true,
		AllowedGID:          10050,
		RequireGID:          true,
		RuntimeStateDir:     stateDir,
		ExpectedInstanceID:  "ins_ssh_1",
		ExpectedPlacementID: "plm_ssh_1",
		VerifyTmpfs:         func(string, uint32, uint32) error { return nil },
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- tdSrv.ServeContext(ctx, unixLis) }()
	t.Cleanup(func() {
		cancel()
		_ = unixLis.Close()
		<-done
	})

	hostKey, err := GeneratePlacementHostKey()
	if err != nil {
		t.Fatal(err)
	}
	defer hostKey.Zero()
	hostSigner, err := ssh.ParsePrivateKey(hostKey.PrivateKeyPEM())
	if err != nil {
		t.Fatal(err)
	}
	otherHostKey, err := GeneratePlacementHostKey()
	if err != nil {
		t.Fatal(err)
	}
	defer otherHostKey.Zero()

	clientSigner, _ := generateTestClientSigner(t)
	sshAddr, hits := startFakeTokenDropSSHServer(t, hostSigner, clientSigner.PublicKey(), sockPath)

	localDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}

	frame := oginit.TokenDropFrame{
		Version:     1,
		InstanceID:  "ins_ssh_1",
		PlacementID: "plm_ssh_1",
		RunID:       "op_ssh.1",
		Token:       "ogi_ssh_secret_token_999999",
	}

	if err := DeliverTokenOverSSH(ctx, TokenDropSSHRequest{
		Address:            sshAddr,
		ExpectedHostPubKey: otherHostKey.PublicKeyAuthorized,
		ClientSigner:       clientSigner,
		Frame:              frame,
		DialContext:        localDial,
	}); !errors.Is(err, ErrHostKeyMismatch) {
		t.Fatalf("mismatched host key err = %v, want ErrHostKeyMismatch", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("mismatched host key must never execute tokendrop command, hits=%d", hits.Load())
	}

	if err := DeliverTokenOverSSH(ctx, TokenDropSSHRequest{
		Address:            sshAddr,
		ExpectedHostPubKey: hostKey.PublicKeyAuthorized,
		ClientSigner:       clientSigner,
		Frame:              frame,
		DialContext:        localDial,
	}); err != nil {
		t.Fatalf("pinned host key DeliverTokenOverSSH: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 tokendrop execution, got %d", hits.Load())
	}
	gotToken, err := os.ReadFile(filepath.Join(stateDir, "identity", oginit.TokenDropTokenFile))
	if err != nil || string(gotToken) != frame.Token {
		t.Fatalf("written token = %q, err = %v; want %q", string(gotToken), err, frame.Token)
	}

	for _, forbiddenAddr := range []string{
		"169.254.169.254:22",
		"169.254.0.1:22",
		"100.100.100.200:22",
		"100.64.0.1:22",
		"10.0.0.1:22",
		"172.16.0.1:22",
		"192.168.1.1:22",
		"127.0.0.1:22",
		"0.0.0.0:22",
		"224.0.0.1:22",
		"[fd00:ec2::254]:22",
		"[fd20:ce::254]:22",
		"[fe80::1]:22",
		"[fe80::1%eth0]:22",
		"[fc00::1]:22",
		"[::1]:22",
		"[::]:22",
		"[::ffff:169.254.169.254]:22",
		"[64:ff9b::169.254.169.254]:22",
		"metadata.google.internal:22",
	} {
		err := DeliverTokenOverSSH(ctx, TokenDropSSHRequest{
			Address:            forbiddenAddr,
			ExpectedHostPubKey: hostKey.PublicKeyAuthorized,
			ClientSigner:       clientSigner,
			Frame:              frame,
		})
		if !errors.Is(err, ErrForbiddenVMAddress) {
			t.Fatalf("default dialer for %s = %v, want ErrForbiddenVMAddress", forbiddenAddr, err)
		}
		if strings.Contains(err.Error(), frame.Token) {
			t.Fatalf("error for %s leaked token: %v", forbiddenAddr, err)
		}
	}

	var _ io.Writer = (*limitedBuffer)(nil)
}

func TestDeriveAndDefaultTokenDropClientSignerRealSSHHandshake(t *testing.T) {
	t.Parallel()

	if _, err := DeriveTokenDropClientSigner([]byte("too-short")); err == nil {
		t.Fatal("expected error for short seed")
	}
	seed := []byte("0123456789abcdef0123456789abcdef")
	s1, err := DeriveTokenDropClientSigner(seed)
	if err != nil {
		t.Fatalf("DeriveTokenDropClientSigner 1: %v", err)
	}
	s2, err := DeriveTokenDropClientSigner(seed)
	if err != nil {
		t.Fatalf("DeriveTokenDropClientSigner 2: %v", err)
	}
	if !bytes.Equal(s1.PublicKey().Marshal(), s2.PublicKey().Marshal()) {
		t.Fatal("DeriveTokenDropClientSigner must be deterministic across restarts/replicas")
	}

	awsProf, _ := LookupProfile("aws-ec2")
	defaultDrv := NewDriver(awsProf, nil)
	defaultSigner, err := defaultDrv.tokenDropClientSigner()
	if err != nil {
		t.Fatalf("default fallback tokenDropClientSigner: %v", err)
	}

	for _, tc := range []struct {
		name   string
		signer ssh.Signer
	}{
		{"derived_persistent_signer", s2},
		{"default_fallback_signer", defaultSigner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, err := os.MkdirTemp("", "ogsign-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(base) })
			stateDir := filepath.Join(base, "rt")
			if err := os.MkdirAll(filepath.Join(stateDir, "identity"), 0o700); err != nil {
				t.Fatal(err)
			}
			sockPath := filepath.Join(base, "td.sock")
			unixLis, err := net.Listen("unix", sockPath)
			if err != nil {
				t.Fatal(err)
			}
			tdSrv := &oginit.TokenDropServer{
				PeerCred:            func(net.Conn) (oginit.PeerCred, error) { return oginit.PeerCred{UID: 10050, GID: 10050, PID: 88}, nil },
				AllowedUID:          10050,
				HasAllowedUID:       true,
				RuntimeStateDir:     stateDir,
				ExpectedInstanceID:  "ins_signer_test",
				ExpectedPlacementID: "plm_signer_test",
				VerifyTmpfs:         func(string, uint32, uint32) error { return nil },
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- tdSrv.ServeContext(ctx, unixLis) }()
			t.Cleanup(func() {
				cancel()
				_ = unixLis.Close()
				<-done
			})

			hostKey, err := GeneratePlacementHostKey()
			if err != nil {
				t.Fatal(err)
			}
			defer hostKey.Zero()
			hostSigner, err := ssh.ParsePrivateKey(hostKey.PrivateKeyPEM())
			if err != nil {
				t.Fatal(err)
			}
			sshAddr, hits := startFakeTokenDropSSHServer(t, hostSigner, tc.signer.PublicKey(), sockPath)
			localDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, network, addr)
			}
			tok := "ogi_signer_handshake_" + tc.name
			if err := DeliverTokenOverSSH(ctx, TokenDropSSHRequest{
				Address:            sshAddr,
				ExpectedHostPubKey: hostKey.PublicKeyAuthorized,
				ClientSigner:       tc.signer,
				Frame: oginit.TokenDropFrame{
					Version:     1,
					InstanceID:  "ins_signer_test",
					PlacementID: "plm_signer_test",
					RunID:       "op_sign.1",
					Token:       tok,
				},
				DialContext: localDial,
			}); err != nil {
				t.Fatalf("DeliverTokenOverSSH(%s): %v", tc.name, err)
			}
			if hits.Load() != 1 {
				t.Fatalf("expected 1 ssh tokendrop hit, got %d", hits.Load())
			}
			got, err := os.ReadFile(filepath.Join(stateDir, "identity", oginit.TokenDropTokenFile))
			if err != nil || string(got) != tok {
				t.Fatalf("delivered token = %q, err = %v; want %q", string(got), err, tok)
			}
		})
	}
}

func validateNoCloudSeedTemplateContract(seed *NoCloudSeed) error {
	if seed == nil || len(seed.UserData) == 0 || len(seed.MetaData) == 0 {
		return fmt.Errorf("%w: empty nocloud seed", ErrNoCloudConfigInvalid)
	}
	ud := string(seed.UserData)
	for _, requiredLine := range []string{
		"datasource_list: [ NoCloud ]",
		"ssh_deletekeys: true",
		"ssh_genkeytypes: []",
		"ssh_keys:",
		"systemctl, enable, --now, opengent-netguard.service",
		"systemctl, enable, --now, opengent-runtime-mounts.service",
		"systemctl, enable, --now, opengent-tokendrop.service",
		"shred -u /var/lib/cloud/instance/user-data.txt",
	} {
		if !strings.Contains(ud, requiredLine) {
			return fmt.Errorf("%w: missing required nocloud directive %q", ErrNoCloudConfigInvalid, requiredLine)
		}
	}
	privPEM, pubAuth, err := ExtractNoCloudHostKey(seed.UserData)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNoCloudConfigInvalid, err)
	}
	defer clear(privPEM)
	signer, err := ssh.ParsePrivateKey(privPEM)
	if err != nil {
		return fmt.Errorf("%w: invalid ssh_keys.ed25519_private: %w", ErrNoCloudConfigInvalid, err)
	}
	expectedPub, err := ParseExpectedSSHHostPubKey(pubAuth)
	if err != nil {
		return fmt.Errorf("%w: invalid ssh_keys.ed25519_public: %w", ErrNoCloudConfigInvalid, err)
	}
	if !bytes.Equal(signer.PublicKey().Marshal(), expectedPub.Marshal()) {
		return fmt.Errorf("%w: ssh_keys private/public pair mismatch", ErrNoCloudConfigInvalid)
	}
	files, err := ExtractNoCloudFiles(seed.UserData)
	if err != nil {
		return err
	}
	if _, badWrite := files["/etc/ssh/ssh_host_ed25519_key"]; badWrite {
		return fmt.Errorf("%w: ssh host key must be installed via ssh_keys, not write_files (cc_ssh runs after write_files)", ErrNoCloudConfigInvalid)
	}
	if _, badWritePub := files["/etc/ssh/ssh_host_ed25519_key.pub"]; badWritePub {
		return fmt.Errorf("%w: ssh host pubkey must be installed via ssh_keys, not write_files", ErrNoCloudConfigInvalid)
	}
	for _, reqPath := range []string{
		"/etc/ssh/sshd_config.d/99-opengent-tokendrop.conf",
		"/home/" + TokenDropUser + "/.ssh/authorized_keys",
		"/etc/systemd/system/opengent-netguard.service",
		"/etc/systemd/system/opengent-runtime-mounts.service",
		"/etc/systemd/system/opengent-tokendrop.service",
		"/etc/opengent/bootstrap-env.json",
	} {
		if len(files[reqPath]) == 0 {
			return fmt.Errorf("%w: missing required file %s", ErrNoCloudConfigInvalid, reqPath)
		}
	}
	if !strings.Contains(string(files["/etc/ssh/sshd_config.d/99-opengent-tokendrop.conf"]), "ForceCommand "+TokenDropForcedCommand) {
		return fmt.Errorf("%w: sshd config missing forced tokendrop client command", ErrNoCloudConfigInvalid)
	}
	mountsBody := string(files["/etc/systemd/system/opengent-runtime-mounts.service"])
	for _, dir := range []string{oginit.RuntimeStateDir, oginit.SecretsDir, oginit.T3EphemeralDir, oginit.DefaultControlDir} {
		if !strings.Contains(mountsBody, dir) {
			return fmt.Errorf("%w: runtime mounts unit missing %s", ErrNoCloudConfigInvalid, dir)
		}
	}
	tdBody := string(files["/etc/systemd/system/opengent-tokendrop.service"])
	if !strings.Contains(tdBody, TokenDropServeCommand) || !strings.Contains(tdBody, oginit.DefaultTokenDropSocketPath) {
		return fmt.Errorf("%w: tokendrop unit missing serve command or socket path", ErrNoCloudConfigInvalid)
	}
	var envMap map[string]string
	if err := json.Unmarshal(files["/etc/opengent/bootstrap-env.json"], &envMap); err != nil {
		return fmt.Errorf("%w: invalid bootstrap-env.json: %w", ErrNoCloudConfigInvalid, err)
	}
	if _, leaked := envMap[sandbox.TokenEnv]; leaked {
		return fmt.Errorf("%w: bootstrap-env.json leaked bootstrap token", ErrNoCloudConfigInvalid)
	}
	return nil
}
