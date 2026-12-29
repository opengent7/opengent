package cloudvm

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"sort"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/egress/policy"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

const (
	TokenDropUser          = "og-tokendrop"
	TokenDropForcedCommand = "/opt/opengent/runtime/og-tokendrop-client"     //nolint:gosec // executable path, not a credential
	TokenDropServeCommand  = "/opt/opengent/runtime/og-init tokendrop-serve" //nolint:gosec // G101: executable command path, not a credential
)

var (
	ErrNoCloudConfigInvalid = errors.New("NOCLOUD_CONFIG_INVALID")
	ErrForbiddenNetAddress  = errors.New("FORBIDDEN_NETWORK_ADDRESS")
)

var netguardBlockedCIDRs = []string{
	"169.254.0.0/16",
	"100.64.0.0/10",
	"100.100.100.200/32",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"0.0.0.0/8",
	"fd00:ec2::254/128",
	"fd20:ce::254/128",
	"fe80::/10",
	"fc00::/7",
}

func NetguardBlockedCIDRs() []string {
	return slices.Clone(netguardBlockedCIDRs)
}

type PlacementHostKey struct {
	PublicKeyAuthorized string
	priv                ed25519.PrivateKey
	privPEM             []byte
}

func GeneratePlacementHostKey() (*PlacementHostKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate placement ed25519 host key: %w", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		clear(priv)
		return nil, fmt.Errorf("encode placement ssh host public key: %w", err)
	}
	pemBlock, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		clear(priv)
		return nil, fmt.Errorf("marshal placement ssh host private key: %w", err)
	}
	privPEM := pem.EncodeToMemory(pemBlock)
	clear(pemBlock.Bytes)
	return &PlacementHostKey{
		PublicKeyAuthorized: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))),
		priv:                priv,
		privPEM:             privPEM,
	}, nil
}

func (k *PlacementHostKey) PrivateKeyPEM() []byte {
	if k == nil {
		return nil
	}
	return k.privPEM
}

func (k *PlacementHostKey) Zero() {
	if k == nil {
		return
	}
	clear(k.priv)
	clear(k.privPEM)
	k.priv = nil
	k.privPEM = nil
}

type NoCloudSeedConfig struct {
	InstanceID            string
	PlacementID           string
	HostKey               *PlacementHostKey
	ClientAuthorizedKey   string
	PlatformAllowAddrs    []string
	TokenDropAllowedCIDRs []string
	Env                   map[string]string
}

type NoCloudSeed struct {
	MetaData []byte
	UserData []byte
}

func (s *NoCloudSeed) Zero() {
	if s == nil {
		return
	}
	clear(s.MetaData)
	clear(s.UserData)
	s.MetaData = nil
	s.UserData = nil
}

func validSeedToken(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

func validHostCharacters(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for i := range len(host) {
		c := host[i]
		if c <= 0x20 || c >= 0x7f {
			return false
		}
		switch c {
		case '/', '?', '#', '@', '\\', '\'', '"', ';', ',', '%':
			return false
		}
	}
	return true
}

func ValidatePublicPlatformAddr(addr string) error {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" {
		return fmt.Errorf("%w: empty platform address", ErrForbiddenNetAddress)
	}
	host := trimmed
	if h, port, err := net.SplitHostPort(trimmed); err == nil {
		if port == "" {
			return fmt.Errorf("%w: missing port in %q", ErrForbiddenNetAddress, trimmed)
		}
		host = h
	}
	host = strings.Trim(host, "[]")
	if !validHostCharacters(host) {
		return fmt.Errorf("%w: invalid platform host %q", ErrForbiddenNetAddress, host)
	}
	if egress.ForbiddenHost(host) || egress.IsPrivateHost(host) || policy.IsLoopbackHost(host) {
		return fmt.Errorf("%w: forbidden platform host %q", ErrForbiddenNetAddress, host)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" || egress.ForbiddenAddr(ip) || policy.IsPrivate(ip) || egress.IsLoopbackAddr(ip) {
			return fmt.Errorf("%w: forbidden platform ip %s", ErrForbiddenNetAddress, ip)
		}
	}
	return nil
}

func ValidateTokenDropAllowedCIDR(raw string) error {
	p, err := netip.ParsePrefix(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("%w: invalid cidr %q", ErrForbiddenNetAddress, raw)
	}
	if p.Bits() == 0 {
		return fmt.Errorf("%w: wildcard cidr %q is forbidden", ErrForbiddenNetAddress, raw)
	}
	addr := p.Masked().Addr().Unmap()
	if addr.Is4() && p.Bits() != 32 {
		return fmt.Errorf("%w: ipv4 tokendrop window requires /32, got %q", ErrForbiddenNetAddress, raw)
	}
	if addr.Is6() && p.Bits() != 128 {
		return fmt.Errorf("%w: ipv6 tokendrop window requires /128, got %q", ErrForbiddenNetAddress, raw)
	}
	if egress.ForbiddenAddr(addr) || policy.IsPrivate(addr) || egress.IsLoopbackAddr(addr) {
		return fmt.Errorf("%w: tokendrop cidr %q points to metadata, loopback, or private range", ErrForbiddenNetAddress, raw)
	}
	return nil
}

func BuildNoCloudSeed(cfg NoCloudSeedConfig) (*NoCloudSeed, error) {
	if !validSeedToken(cfg.InstanceID) {
		return nil, fmt.Errorf("%w: invalid instance_id", ErrNoCloudConfigInvalid)
	}
	if !validSeedToken(cfg.PlacementID) {
		return nil, fmt.Errorf("%w: invalid placement_id", ErrNoCloudConfigInvalid)
	}
	if cfg.HostKey == nil || len(cfg.HostKey.PrivateKeyPEM()) == 0 {
		return nil, fmt.Errorf("%w: placement ed25519 host keypair is required", ErrNoCloudConfigInvalid)
	}
	if _, err := ParseExpectedSSHHostPubKey(cfg.HostKey.PublicKeyAuthorized); err != nil {
		return nil, fmt.Errorf("%w: invalid host public key: %w", ErrNoCloudConfigInvalid, err)
	}
	if _, err := ParseExpectedSSHHostPubKey(cfg.ClientAuthorizedKey); err != nil {
		return nil, fmt.Errorf("%w: invalid tokendrop client public key: %w", ErrNoCloudConfigInvalid, err)
	}
	if _, leaked := cfg.Env[sandbox.TokenEnv]; leaked {
		return nil, fmt.Errorf("%w: bootstrap token must never be placed in NoCloud seed env", ErrNoCloudConfigInvalid)
	}
	for _, addr := range cfg.PlatformAllowAddrs {
		if err := ValidatePublicPlatformAddr(addr); err != nil {
			return nil, err
		}
	}
	normalizedCIDRs := make([]string, 0, len(cfg.TokenDropAllowedCIDRs))
	for _, cidr := range cfg.TokenDropAllowedCIDRs {
		if err := ValidateTokenDropAllowedCIDR(cidr); err != nil {
			return nil, err
		}
		p := netip.MustParsePrefix(strings.TrimSpace(cidr)).Masked()
		normalizedCIDRs = append(normalizedCIDRs, p.String())
	}

	envBuf, err := renderBootstrapEnv(cfg.InstanceID, cfg.PlacementID, cfg.Env)
	if err != nil {
		return nil, err
	}

	sshdConf := strings.Join([]string{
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
	}, "\n")

	fromPrefix := ""
	if len(normalizedCIDRs) > 0 {
		fromPrefix = fmt.Sprintf("from=%q,", strings.Join(normalizedCIDRs, ","))
	}
	authKeysLine := fmt.Sprintf(
		"%scommand=%q,no-port-forwarding,no-X11-forwarding,no-agent-forwarding,no-pty %s\n",
		fromPrefix,
		TokenDropForcedCommand,
		strings.TrimSpace(cfg.ClientAuthorizedKey),
	)

	netguardUnit := renderNetguardUnit()
	mountsUnit := renderRuntimeMountsUnit()
	tokenDropUnit := renderTokenDropServiceUnit()
	privPEM := strings.TrimRight(string(cfg.HostKey.PrivateKeyPEM()), "\n")
	indentedPrivLines := strings.Split(privPEM, "\n")
	for i := range indentedPrivLines {
		indentedPrivLines[i] = "    " + indentedPrivLines[i]
	}
	sshdB64 := base64.StdEncoding.EncodeToString([]byte(sshdConf))
	authB64 := base64.StdEncoding.EncodeToString([]byte(authKeysLine))
	netguardB64 := base64.StdEncoding.EncodeToString([]byte(netguardUnit))
	mountsB64 := base64.StdEncoding.EncodeToString([]byte(mountsUnit))
	tokenDropB64 := base64.StdEncoding.EncodeToString([]byte(tokenDropUnit))
	envB64 := base64.StdEncoding.EncodeToString(envBuf)

	var ud bytes.Buffer
	ud.WriteString("#cloud-config\n")
	ud.WriteString("datasource_list: [ NoCloud ]\n")
	ud.WriteString("ssh_deletekeys: true\n")
	ud.WriteString("ssh_genkeytypes: []\n")
	ud.WriteString("ssh_keys:\n")
	ud.WriteString("  ed25519_private: |\n")
	ud.WriteString(strings.Join(indentedPrivLines, "\n") + "\n")
	ud.WriteString("  ed25519_public: " + strings.TrimSpace(cfg.HostKey.PublicKeyAuthorized) + "\n")
	ud.WriteString("write_files:\n")
	writeCloudFile(&ud, "/etc/ssh/sshd_config.d/99-opengent-tokendrop.conf", "root:root", "0644", sshdB64)
	writeCloudFile(&ud, "/home/"+TokenDropUser+"/.ssh/authorized_keys", TokenDropUser+":"+TokenDropUser, "0600", authB64)
	writeCloudFile(&ud, "/etc/systemd/system/opengent-netguard.service", "root:root", "0644", netguardB64)
	writeCloudFile(&ud, "/etc/systemd/system/opengent-runtime-mounts.service", "root:root", "0644", mountsB64)
	writeCloudFile(&ud, "/etc/systemd/system/opengent-tokendrop.service", "root:root", "0644", tokenDropB64)
	writeCloudFile(&ud, "/etc/opengent/bootstrap-env.json", "root:root", "0600", envB64)
	ud.WriteString("runcmd:\n")
	ud.WriteString("  - [ sh, -c, \"rm -f /etc/ssh/ssh_host_rsa_* /etc/ssh/ssh_host_ecdsa_* /etc/ssh/ssh_host_dsa_*\" ]\n")
	ud.WriteString("  - [ install, -d, -m, '0700', -o, '0', -g, '0', " + oginit.DefaultControlDir + " ]\n")
	ud.WriteString("  - [ systemctl, daemon-reload ]\n")
	ud.WriteString("  - [ systemctl, enable, --now, opengent-netguard.service ]\n")
	ud.WriteString("  - [ systemctl, enable, --now, opengent-runtime-mounts.service ]\n")
	ud.WriteString("  - [ systemctl, enable, --now, opengent-tokendrop.service ]\n")
	ud.WriteString("  - [ sh, -c, \"shred -u /var/lib/cloud/instance/user-data.txt /var/lib/cloud/instance/user-data.txt.i 2>/dev/null || rm -f /var/lib/cloud/instance/user-data.txt /var/lib/cloud/instance/user-data.txt.i; rm -rf /var/lib/cloud/instances/*/user-data.txt* /var/lib/cloud/seed/nocloud; umount /dev/disk/by-label/cidata 2>/dev/null || true\" ]\n")
	ud.WriteString("  - [ systemctl, restart, sshd ]\n")

	meta := fmt.Sprintf("instance-id: %s\nlocal-hostname: %s\nplacement-id: %s\ndsmode: local\nimds-disabled: true\n",
		cfg.InstanceID, cfg.InstanceID, cfg.PlacementID)

	return &NoCloudSeed{
		MetaData: []byte(meta),
		UserData: ud.Bytes(),
	}, nil
}

func writeCloudFile(buf *bytes.Buffer, path, owner, perms, contentB64 string) {
	buf.WriteString("  - path: " + path + "\n")
	buf.WriteString("    owner: " + owner + "\n")
	buf.WriteString("    permissions: '" + perms + "'\n")
	buf.WriteString("    encoding: b64\n")
	buf.WriteString("    content: " + contentB64 + "\n")
}

func renderBootstrapEnv(instanceID, placementID string, env map[string]string) ([]byte, error) {
	keys := make([]string, 0, len(env))
	for k := range env {
		if k == sandbox.TokenEnv {
			return nil, fmt.Errorf("%w: bootstrap token is forbidden in bootstrap env", ErrNoCloudConfigInvalid)
		}
		if k == "" || strings.ContainsAny(k, "=\r\n\x00 \t") || strings.ContainsRune(env[k], 0) {
			return nil, fmt.Errorf("%w: invalid env key or value %q", ErrNoCloudConfigInvalid, k)
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]string, len(keys)+4)
	for _, k := range keys {
		out[k] = env[k]
	}
	out["OPENGENT_INSTANCE_ID"] = instanceID
	out["OPENGENT_PLACEMENT_ID"] = placementID
	out["OPENGENT_PERSISTENT_CONTROL_REQUIRED"] = "1"
	out["OPENGENT_TOKENDROP_SOCKET"] = oginit.DefaultTokenDropSocketPath
	return json.Marshal(out)
}

func renderNetguardUnit() string {
	var cmds []string
	for _, cidr := range netguardBlockedCIDRs {
		if strings.Contains(cidr, ":") {
			cmds = append(cmds, "ip6tables -I OUTPUT -d "+cidr+" -j REJECT")
		} else {
			cmds = append(cmds, "iptables -I OUTPUT -d "+cidr+" -j REJECT")
		}
	}
	cmds = append(cmds,
		"iptables -I OUTPUT ! -o lo -d 127.0.0.0/8 -j REJECT",
		"ip6tables -I OUTPUT ! -o lo -d ::1/128 -j REJECT",
	)
	return strings.Join([]string{
		"[Unit]",
		"Description=OpenGent Permanent IMDS and Private Range Guard",
		"DefaultDependencies=no",
		"Before=network-pre.target",
		"Wants=network-pre.target",
		"",
		"[Service]",
		"Type=oneshot",
		"RemainAfterExit=yes",
		"ExecStart=/bin/sh -ec '" + strings.Join(cmds, "; ") + "'",
		"",
		"[Install]",
		"WantedBy=network-pre.target",
		"",
	}, "\n")
}

func renderRuntimeMountsUnit() string {
	mountCmds := strings.Join([]string{
		"install -d -m 0700 -o 0 -g 0 " + oginit.DefaultControlDir,
		"install -d -m 0700 -o 10002 -g 10002 " + oginit.RuntimeStateDir,
		"install -d -m 0700 -o 10001 -g 10001 " + oginit.SecretsDir,
		"install -d -m 0700 -o 10001 -g 10001 " + oginit.T3EphemeralDir,
		"mountpoint -q " + oginit.RuntimeStateDir + " || mount -t tmpfs -o mode=0700,uid=10002,gid=10002,size=16m,rw,nosuid,nodev,noexec og-rt " + oginit.RuntimeStateDir,
		"install -d -m 0700 -o 10002 -g 10002 " + oginit.RuntimeStateDir + "/identity",
		"mountpoint -q " + oginit.SecretsDir + " || mount -t tmpfs -o mode=0700,uid=10001,gid=10001,size=16m,rw,nosuid,nodev,noexec og-sec " + oginit.SecretsDir,
		"mountpoint -q " + oginit.T3EphemeralDir + " || mount -t tmpfs -o mode=0700,uid=10001,gid=10001,size=16m,rw,nosuid,nodev,noexec og-eph " + oginit.T3EphemeralDir,
	}, "; ")
	return strings.Join([]string{
		"[Unit]",
		"Description=OpenGent Per-Boot Ephemeral Tmpfs and Persistent Control Mounts",
		"DefaultDependencies=no",
		"After=local-fs.target",
		"Before=opengent-tokendrop.service sshd.service",
		"",
		"[Service]",
		"Type=oneshot",
		"RemainAfterExit=yes",
		"ExecStart=/bin/sh -ec '" + mountCmds + "'",
		"",
		"[Install]",
		"WantedBy=multi-user.target",
		"",
	}, "\n")
}

func renderTokenDropServiceUnit() string {
	return strings.Join([]string{
		"[Unit]",
		"Description=OpenGent Track 2A tokendrop.sock Listener",
		"After=opengent-netguard.service opengent-runtime-mounts.service",
		"Requires=opengent-netguard.service opengent-runtime-mounts.service",
		"Before=sshd.service",
		"",
		"[Service]",
		"Type=simple",
		"User=root",
		"Group=root",
		"ExecStart=" + TokenDropServeCommand + " --socket " + oginit.DefaultTokenDropSocketPath + " --env-file /etc/opengent/bootstrap-env.json",
		"Restart=on-failure",
		"RestartSec=2",
		"",
		"[Install]",
		"WantedBy=multi-user.target",
		"",
	}, "\n")
}

func ExtractNoCloudFiles(userData []byte) (map[string][]byte, error) {
	files := map[string][]byte{}
	lines := strings.Split(string(userData), "\n")
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		path, ok := strings.CutPrefix(trimmed, "- path: ")
		if !ok {
			continue
		}
		path = strings.TrimSpace(path)
		for j := i + 1; j < len(lines) && j < i+6; j++ {
			if b64, found := strings.CutPrefix(strings.TrimSpace(lines[j]), "content: "); found {
				raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
				if err != nil {
					return nil, fmt.Errorf("decode nocloud file %s: %w", path, err)
				}
				files[path] = raw
				break
			}
		}
	}
	return files, nil
}

func ExtractNoCloudHostKey(userData []byte) (privPEM []byte, pubAuthorized string, err error) {
	lines := strings.Split(string(userData), "\n")
	inSSHKeys := false
	inPrivBlock := false
	var privLines []string
	for _, line := range lines {
		if !inSSHKeys {
			if strings.TrimSpace(line) == "ssh_keys:" {
				inSSHKeys = true
			}
			continue
		}
		if line != "" && !strings.HasPrefix(line, " ") {
			break
		}
		if inPrivBlock {
			if strings.HasPrefix(line, "    ") {
				privLines = append(privLines, strings.TrimPrefix(line, "    "))
				continue
			}
			inPrivBlock = false
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "ed25519_private: |" {
			inPrivBlock = true
			continue
		}
		if pub, ok := strings.CutPrefix(trimmed, "ed25519_public: "); ok {
			pubAuthorized = strings.TrimSpace(pub)
		}
	}
	if len(privLines) == 0 {
		return nil, "", errors.New("ssh_keys.ed25519_private not found in NoCloud user-data")
	}
	if pubAuthorized == "" {
		return nil, "", errors.New("ssh_keys.ed25519_public not found in NoCloud user-data")
	}
	return []byte(strings.Join(privLines, "\n") + "\n"), pubAuthorized, nil
}

func ExtractNoCloudHostKeyPEM(userData []byte) ([]byte, error) {
	privPEM, _, err := ExtractNoCloudHostKey(userData)
	return privPEM, err
}

func ValidateNoCloudSeedTemplateContract(seed *NoCloudSeed) error {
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
