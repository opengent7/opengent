//go:build integration

package test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/lifecycle"
	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/pkg/ids"
	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/instancetunnel"
	"github.com/opengent7/opengent/server/internal/provider/providertest"
	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/cloudvm"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/gpucontainer"
	"github.com/opengent7/opengent/server/internal/runtimeagent"
	"github.com/opengent7/opengent/server/internal/service"
	"github.com/opengent7/opengent/server/internal/tunnel"
)

func startPhase1CTokenDropSSH(t *testing.T, hostSigner ssh.Signer, clientPub ssh.PublicKey, sockPath string) string {
	t.Helper()
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(key.Marshal(), clientPub.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("unauthorized ssh client key")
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
			conn, err := lis.Accept()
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
								var out bytes.Buffer
								err := oginit.RunTokenDropClient(context.Background(), sockPath, channel, &out)
								_, _ = channel.Write(out.Bytes())
								code := uint32(0)
								if err != nil {
									code = 1
								}
								_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{Status: code}))
								return
							}
							_ = req.Reply(false, nil)
						}
					}(ch, chReqs)
				}
			}(conn)
		}
	}()
	return lis.Addr().String()
}

func parseNoCloudPlacementID(metaData []byte) string {
	for _, line := range strings.Split(string(metaData), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "placement-id: "); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func parseNoCloudEnv(userData []byte) map[string]string {
	out := map[string]string{}
	lines := strings.Split(string(userData), "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == "- path: /etc/opengent/bootstrap-env.json" {
			for j := i + 1; j < len(lines) && j < i+6; j++ {
				if b64, ok := strings.CutPrefix(strings.TrimSpace(lines[j]), "content: "); ok {
					raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
					if err != nil {
						return out
					}
					_ = json.Unmarshal(raw, &out)
					return out
				}
			}
		}
	}
	return out
}

type fakePhase1CRuntime struct {
	t       *testing.T
	baseCtx context.Context
	enroll  string
	hub     string
	runtime string
	mu      sync.Mutex
	dirs    map[string]string
	cancels map[string]context.CancelFunc
}

func startFakePhase1CRuntime(t *testing.T, lp *lifecyclePlatform, label string) *fakePhase1CRuntime {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(runtimeagent.StatusResponse{
			Ready:                true,
			RuntimeRunning:       true,
			Version:              label + "-fake",
			Identity:             true,
			RuntimeIdentityReady: true,
			SecretInjectionReady: true,
			T3EphemeralReady:     true,
		})
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: lp.built.CA.Pool()}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	baseCtx, baseCancel := context.WithCancel(context.Background())
	rt := &fakePhase1CRuntime{
		t:       t,
		baseCtx: baseCtx,
		enroll:  lp.enrollAddr,
		hub:     lp.hubAddr,
		runtime: srv.Listener.Addr().String(),
		dirs:    map[string]string{},
		cancels: map[string]context.CancelFunc{},
	}
	t.Cleanup(func() {
		baseCancel()
		rt.mu.Lock()
		defer rt.mu.Unlock()
		for _, c := range rt.cancels {
			c()
		}
	})
	return rt
}

func (rt *fakePhase1CRuntime) identityDir(instanceID string) string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if dir, ok := rt.dirs[instanceID]; ok {
		return dir
	}
	base, err := os.MkdirTemp("", "ogp1c-")
	if err != nil {
		rt.t.Fatal(err)
	}
	rt.t.Cleanup(func() { _ = os.RemoveAll(base) })
	idDir := filepath.Join(base, "identity")
	if err := os.MkdirAll(idDir, 0o700); err != nil {
		rt.t.Fatal(err)
	}
	rt.dirs[instanceID] = idDir
	return idDir
}

func (rt *fakePhase1CRuntime) stateDir(instanceID string) string {
	return filepath.Dir(rt.identityDir(instanceID))
}

func (rt *fakePhase1CRuntime) deliverFile(instanceID, token string) {
	if token == "" {
		return
	}
	_ = os.WriteFile(filepath.Join(rt.identityDir(instanceID), runtimeagent.BootstrapTokenFile), []byte(token), 0o600)
}

func (rt *fakePhase1CRuntime) start(parent context.Context, instanceID string, env map[string]string) {
	dir := rt.identityDir(instanceID)
	ctx, cancel := context.WithCancel(parent)
	rt.mu.Lock()
	if old, ok := rt.cancels[instanceID]; ok {
		old()
	}
	rt.cancels[instanceID] = cancel
	rt.mu.Unlock()

	go func() {
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(filepath.Join(dir, runtimeagent.BootstrapTokenFile)); err == nil {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
		identity, err := runtimeagent.LoadOrEnrollIdentity(ctx, runtimeagent.IdentityConfig{
			InstanceID:    instanceID,
			EnrollAddr:    rt.enroll,
			ServerName:    env[service.EnvTunnelServerName],
			CAFingerprint: env[service.EnvTunnelCAFingerprint],
			Token:         env[service.EnvTunnelToken],
			Dir:           dir,
			Version:       "phase1c-fake",
			Logger:        discard,
		})
		if err != nil {
			return
		}
		_ = runtimeagent.RunInstanceTunnel(ctx, runtimeagent.TunnelConfig{
			InstanceID: instanceID,
			HubAddr:    rt.hub,
			ServerName: env[service.EnvTunnelServerName],
			Identity:   identity,
			Version:    "phase1c-fake",
			Targets:    map[uint32]string{runtimeagent.ControlPort: rt.runtime},
			Logger:     discard,
		})
	}()
}

func (rt *fakePhase1CRuntime) stop(instanceID string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if c, ok := rt.cancels[instanceID]; ok {
		c()
		delete(rt.cancels, instanceID)
	}
	if dir, ok := rt.dirs[instanceID]; ok {
		for _, name := range []string{"instance.pem", "instance-key.pem", "ca.pem", runtimeagent.BootstrapTokenFile, runtimeagent.BootstrapTokenFile + ".pending"} {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

type fakeInstanceFirewall struct {
	defaultDeny          bool
	imdsDisabled         bool
	requireBothLayers    bool
	externalBlockedCIDRs []netip.Prefix
	guestBlockedCIDRs    []netip.Prefix
	allowedAddrs         map[string]bool
}

func prefixesContain(prefixes []netip.Prefix, ip netip.Addr) (netip.Prefix, bool) {
	u := ip.Unmap()
	for _, p := range prefixes {
		if p.Contains(u) {
			return p, true
		}
	}
	return netip.Prefix{}, false
}

func (fw fakeInstanceFirewall) blocksIP(ip netip.Addr) (string, bool) {
	extPrefix, extOK := prefixesContain(fw.externalBlockedCIDRs, ip)
	if !extOK {
		return "", false
	}
	if !fw.requireBothLayers {
		return extPrefix.String(), true
	}
	guestPrefix, guestOK := prefixesContain(fw.guestBlockedCIDRs, ip)
	if !guestOK {
		return "", false
	}
	return extPrefix.String() + "+" + guestPrefix.String(), true
}

func parseNetguardBlockedCIDRs(userData []byte) ([]netip.Prefix, bool) {
	files, err := cloudvm.ExtractNoCloudFiles(userData)
	if err != nil {
		return nil, false
	}
	unit := string(files["/etc/systemd/system/opengent-netguard.service"])
	if unit == "" || !strings.Contains(string(userData), "systemctl, enable, --now, opengent-netguard.service") {
		return nil, false
	}
	var execLine string
	for _, line := range strings.Split(unit, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "ExecStart="); ok {
			execLine = v
			break
		}
	}
	if execLine == "" {
		return nil, false
	}
	if _, after, ok := strings.Cut(execLine, "'"); ok {
		if body, _, ok2 := strings.Cut(after, "'"); ok2 {
			execLine = body
		}
	}
	var prefixes []netip.Prefix
	for _, stmt := range strings.Split(execLine, ";") {
		fields := strings.Fields(stmt)
		if len(fields) < 6 {
			continue
		}
		if fields[0] != "iptables" && fields[0] != "ip6tables" {
			continue
		}
		if slices.Contains(fields, "! -o") || slices.Contains(fields, "lo") {
			continue
		}
		var (
			hasOutput bool
			cidr      string
			action    string
		)
		for i := 1; i < len(fields); i++ {
			switch fields[i] {
			case "-I", "-A":
				if i+1 < len(fields) && fields[i+1] == "OUTPUT" {
					hasOutput = true
				}
			case "-d":
				if i+1 < len(fields) {
					cidr = fields[i+1]
				}
			case "-j":
				if i+1 < len(fields) {
					action = fields[i+1]
				}
			}
		}
		if !hasOutput || (action != "REJECT" && action != "DROP") {
			continue
		}
		if p, perr := netip.ParsePrefix(cidr); perr == nil {
			prefixes = append(prefixes, p)
		}
	}
	return prefixes, len(prefixes) > 0
}

type vmCreateWire struct {
	Name                  string   `json:"name"`
	Driver                string   `json:"driver"`
	IMDSDisabled          bool     `json:"imds_disabled"`
	NoCloudMetaDataBase64 string   `json:"nocloud_meta_data_b64"`
	NoCloudUserDataBase64 string   `json:"nocloud_user_data_b64"`
	TokenDropAllowedCIDRs []string `json:"tokendrop_allowed_cidrs"`
	EgressPolicy          struct {
		DefaultDeny          bool     `json:"default_deny"`
		AllowedPlatformAddrs []string `json:"allowed_platform_addrs"`
		BlockedCIDRs         []string `json:"blocked_cidrs"`
	} `json:"egress_policy"`
}

type containerCreateWire struct {
	Name          string                         `json:"name"`
	Driver        string                         `json:"driver"`
	Env           map[string]string              `json:"env"`
	NetworkPolicy gpucontainer.NetworkPolicySpec `json:"network_policy"`
}

func parseVMFirewall(req vmCreateWire, rawUD []byte) fakeInstanceFirewall {
	guestCIDRs, netguardOK := parseNetguardBlockedCIDRs(rawUD)
	var extCIDRs []netip.Prefix
	for _, raw := range req.EgressPolicy.BlockedCIDRs {
		if p, perr := netip.ParsePrefix(raw); perr == nil {
			extCIDRs = append(extCIDRs, p)
		}
	}
	allowed := map[string]bool{}
	for _, a := range req.EgressPolicy.AllowedPlatformAddrs {
		allowed[a] = true
	}
	return fakeInstanceFirewall{
		defaultDeny:          req.EgressPolicy.DefaultDeny && netguardOK,
		imdsDisabled:         req.IMDSDisabled && netguardOK,
		requireBothLayers:    true,
		externalBlockedCIDRs: extCIDRs,
		guestBlockedCIDRs:    guestCIDRs,
		allowedAddrs:         allowed,
	}
}

func parseContainerFirewall(req containerCreateWire) fakeInstanceFirewall {
	var prefixes []netip.Prefix
	hasIMDSCIDR := false
	imdsV4 := netip.MustParseAddr("169.254.169.254")
	for _, raw := range req.NetworkPolicy.BlockedCIDRs {
		if p, perr := netip.ParsePrefix(raw); perr == nil {
			prefixes = append(prefixes, p)
			if p.Contains(imdsV4) {
				hasIMDSCIDR = true
			}
		}
	}
	allowed := map[string]bool{}
	for _, a := range req.NetworkPolicy.AllowedPlatformAddrs {
		allowed[a] = true
	}
	return fakeInstanceFirewall{
		defaultDeny:          req.NetworkPolicy.DefaultDeny,
		imdsDisabled:         hasIMDSCIDR,
		requireBothLayers:    false,
		externalBlockedCIDRs: prefixes,
		allowedAddrs:         allowed,
	}
}

type fakePhase1CBackend struct {
	mu           sync.Mutex
	srv          *httptest.Server
	clientSigner ssh.Signer
	rt           *fakePhase1CRuntime
	states       map[string]string
	handles      map[string]string
	sshAddrs     map[string]string
	envs         map[string]map[string]string
	files        map[string]map[string]string
	disks        map[string][]map[string]string
	firewalls    map[string]fakeInstanceFirewall
	openWindows  map[string]int
	windowOpens  int
	windowCloses int
	stopActions  map[string]string
}

func (f *fakePhase1CBackend) firewallFor(instanceID string) (fakeInstanceFirewall, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fw, ok := f.firewalls[instanceID]
	return fw, ok
}

func newFakePhase1CBackend(t *testing.T, rt *fakePhase1CRuntime) *fakePhase1CBackend {
	t.Helper()
	signer, err := cloudvm.DeriveTokenDropClientSigner([]byte("phase1c-conformance-signer-seed-01"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fakePhase1CBackend{
		clientSigner: signer,
		rt:           rt,
		states:       map[string]string{},
		handles:      map[string]string{},
		sshAddrs:     map[string]string{},
		envs:         map[string]map[string]string{},
		files:        map[string]map[string]string{},
		disks:        map[string][]map[string]string{},
		firewalls:    map[string]fakeInstanceFirewall{},
		openWindows:  map[string]int{},
		stopActions:  map[string]string{},
	}

	resolveKey := func(raw string) string {
		if id, ok := f.handles[raw]; ok {
			return id
		}
		return raw
	}

	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/health":
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodPost && r.URL.Path == "/v1/vms":
			var req vmCreateWire
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			rawMeta, err := base64.StdEncoding.DecodeString(req.NoCloudMetaDataBase64)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			placementID := parseNoCloudPlacementID(rawMeta)
			rawUD, err := base64.StdEncoding.DecodeString(req.NoCloudUserDataBase64)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			pemBytes, err := cloudvm.ExtractNoCloudHostKeyPEM(rawUD)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			hostSigner, err := ssh.ParsePrivateKey(pemBytes)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			stateDir := f.rt.stateDir(req.Name)
			sockPath := filepath.Join(stateDir, "td.sock")
			_ = os.Remove(sockPath)
			unixLis, err := net.Listen("unix", sockPath)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			tdCtx, tdCancel := context.WithCancel(f.rt.baseCtx)
			tdSrv := &oginit.TokenDropServer{
				PeerCred:            func(net.Conn) (oginit.PeerCred, error) { return oginit.PeerCred{UID: 10050, GID: 10050, PID: 10}, nil },
				AllowedUID:          10050,
				HasAllowedUID:       true,
				RuntimeStateDir:     stateDir,
				ExpectedInstanceID:  req.Name,
				ExpectedPlacementID: placementID,
				VerifyTmpfs:         func(string, uint32, uint32) error { return nil },
			}
			go func() { _ = tdSrv.ServeContext(tdCtx, unixLis) }()
			t.Cleanup(func() {
				tdCancel()
				_ = unixLis.Close()
			})

			sshAddr := startPhase1CTokenDropSSH(t, hostSigner, f.clientSigner.PublicKey(), sockPath)
			handle := "vm_" + req.Driver + "_" + req.Name
			env := parseNoCloudEnv(rawUD)
			fw := parseVMFirewall(req, rawUD)
			f.states[req.Name] = "running"
			f.handles[handle] = req.Name
			f.sshAddrs[req.Name] = sshAddr
			f.envs[req.Name] = env
			f.firewalls[req.Name] = fw
			f.disks[req.Name] = []map[string]string{{"id": "disk_" + req.Name, "state": "attached"}}
			if _, ok := f.files[req.Name]; !ok {
				f.files[req.Name] = map[string]string{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": handle, "state": "running", "ssh_addr": sshAddr, "attached_disks": []string{"disk_" + req.Name},
			})
			go f.rt.start(f.rt.baseCtx, req.Name, env)

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/vms/") && strings.HasSuffix(r.URL.Path, "/tokendrop-window/open"):
			id := resolveKey(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/vms/"), "/tokendrop-window/open"))
			f.openWindows[id]++
			f.windowOpens++
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/vms/") && strings.HasSuffix(r.URL.Path, "/tokendrop-window/close"):
			id := resolveKey(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/vms/"), "/tokendrop-window/close"))
			f.openWindows[id]--
			f.windowCloses++
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/vms/") && strings.HasSuffix(r.URL.Path, "/start"):
			id := resolveKey(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/vms/"), "/start"))
			if _, ok := f.states[id]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			f.states[id] = "running"
			env := f.envs[id]
			w.WriteHeader(http.StatusOK)
			go f.rt.start(f.rt.baseCtx, id, env)

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/vms/") && (strings.HasSuffix(r.URL.Path, "/deallocate") || strings.HasSuffix(r.URL.Path, "/poweroff")):
			action := "deallocate"
			if strings.HasSuffix(r.URL.Path, "/poweroff") {
				action = "poweroff"
			}
			id := resolveKey(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/vms/"), "/"+action))
			if _, ok := f.states[id]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			f.stopActions[id] = action
			if action == "deallocate" {
				f.states[id] = "deallocated"
			} else {
				f.states[id] = "powered_off"
			}
			w.WriteHeader(http.StatusOK)
			go f.rt.stop(id)

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/vms/") && strings.HasSuffix(r.URL.Path, "/disks"):
			key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/vms/"), "/disks")
			id := resolveKey(key)
			disks := f.disks[id]
			if disks == nil {
				disks = []map[string]string{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"disks": disks})

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/vms/"):
			key := strings.TrimPrefix(r.URL.Path, "/v1/vms/")
			id := resolveKey(key)
			st, ok := f.states[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			handle := key
			for h, instID := range f.handles {
				if instID == id {
					handle = h
					break
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": handle, "state": st, "ssh_addr": f.sshAddrs[id], "attached_disks": []string{"disk_" + id},
			})

		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/vms/"):
			id := resolveKey(strings.TrimPrefix(r.URL.Path, "/v1/vms/"))
			delete(f.states, id)
			delete(f.sshAddrs, id)
			delete(f.envs, id)
			delete(f.files, id)
			delete(f.disks, id)
			delete(f.firewalls, id)
			for h, instID := range f.handles {
				if instID == id {
					delete(f.handles, h)
				}
			}
			w.WriteHeader(http.StatusNoContent)
			go f.rt.stop(id)

		case r.Method == http.MethodPost && r.URL.Path == "/v1/containers":
			var req containerCreateWire
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			handle := "gpu_" + req.Driver + "_" + req.Name
			f.states[req.Name] = "running"
			f.handles[handle] = req.Name
			f.envs[req.Name] = req.Env
			f.firewalls[req.Name] = parseContainerFirewall(req)
			if _, ok := f.files[req.Name]; !ok {
				f.files[req.Name] = map[string]string{}
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": handle, "state": "running"})
			go f.rt.start(f.rt.baseCtx, req.Name, req.Env)

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/containers/") && strings.HasSuffix(r.URL.Path, "/verify-tmpfs"):
			id := resolveKey(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/containers/"), "/verify-tmpfs"))
			if _, ok := f.states[id]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(gpucontainer.TmpfsVerificationResponse{
				Mounts: []gpucontainer.MountAttestation{
					{Path: oginit.RuntimeStateDir, FSType: "tmpfs", UID: 10002, GID: 10002, Mode: 0o700, SizeBytes: 16 << 20, Flags: []string{"rw", "nosuid", "nodev", "noexec"}},
					{Path: oginit.SecretsDir, FSType: "tmpfs", UID: 10001, GID: 10001, Mode: 0o700, SizeBytes: 8 << 20, Flags: []string{"rw", "nosuid", "nodev", "noexec"}},
					{Path: oginit.T3EphemeralDir, FSType: "tmpfs", UID: 10001, GID: 10001, Mode: 0o700, SizeBytes: 4 << 20, Flags: []string{"rw", "nosuid", "nodev", "noexec"}},
					{Path: oginit.DefaultControlDir, FSType: "ext4", UID: 0, GID: 0, Mode: 0o700, SizeBytes: 1 << 30, Flags: []string{"rw"}},
				},
			})

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/containers/") && strings.HasSuffix(r.URL.Path, "/bootstrap-token"):
			id := resolveKey(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/containers/"), "/bootstrap-token"))
			var body struct {
				Content string `json:"content"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.WriteHeader(http.StatusOK)
			go f.rt.deliverFile(id, body.Content)

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/containers/") && strings.HasSuffix(r.URL.Path, "/start"):
			id := resolveKey(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/containers/"), "/start"))
			if _, ok := f.states[id]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			f.states[id] = "running"
			env := f.envs[id]
			w.WriteHeader(http.StatusOK)
			go f.rt.start(f.rt.baseCtx, id, env)

		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/containers/") && strings.HasSuffix(r.URL.Path, "/stop"):
			id := resolveKey(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/containers/"), "/stop"))
			if _, ok := f.states[id]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			f.states[id] = "stopped"
			w.WriteHeader(http.StatusOK)
			go f.rt.stop(id)

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/containers/"):
			key := strings.TrimPrefix(r.URL.Path, "/v1/containers/")
			id := resolveKey(key)
			st, ok := f.states[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			handle := key
			for h, instID := range f.handles {
				if instID == id {
					handle = h
					break
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": handle, "state": st})

		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/containers/"):
			id := resolveKey(strings.TrimPrefix(r.URL.Path, "/v1/containers/"))
			delete(f.states, id)
			delete(f.envs, id)
			delete(f.files, id)
			for h, instID := range f.handles {
				if instID == id {
					delete(f.handles, h)
				}
			}
			w.WriteHeader(http.StatusNoContent)
			go f.rt.stop(id)

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func parseProbeScriptTarget(script string) (kind, host string, port int, err error) {
	firstLine, _, _ := strings.Cut(script, "\n")
	const marker = "exec /usr/local/bin/og-egress-probe "
	_, after, ok := strings.Cut(firstLine, marker)
	if !ok {
		return "", "", 0, errors.New("probe script missing og-egress-probe invocation")
	}
	argsPart, _, _ := strings.Cut(after, ";")
	parts := strings.Fields(argsPart)
	if len(parts) < 3 {
		return "", "", 0, fmt.Errorf("unexpected probe args: %q", argsPart)
	}
	kind = strings.Trim(parts[0], "'")
	host = strings.Trim(parts[1], "'")
	port, err = strconv.Atoi(strings.Trim(parts[2], "'"))
	return kind, host, port, err
}

type phase1CConformanceHarness struct {
	p                 lifecycle.Provider
	f                 *fakePhase1CBackend
	driverName        string
	driver            sandbox.Driver
	target            sandbox.Target
	cert              tls.Certificate
	tenantID          string
	allowedAddr       string
	platformAllowAddr string
	newEnv            func(t *testing.T, instanceID string) map[string]string
	refreshEnv        func(t *testing.T, instanceID string) map[string]string
}

var (
	_ providertest.Harness              = (*phase1CConformanceHarness)(nil)
	_ providertest.SandboxDriverHarness = (*phase1CConformanceHarness)(nil)
	_ providertest.EnvRefresher         = (*phase1CConformanceHarness)(nil)
	_ providertest.EgressHarness        = (*phase1CConformanceHarness)(nil)
)

func (h *phase1CConformanceHarness) Provider() lifecycle.Provider  { return h.p }
func (h *phase1CConformanceHarness) PlatformCert() tls.Certificate { return h.cert }
func (h *phase1CConformanceHarness) Timeout() time.Duration        { return 15 * time.Second }
func (h *phase1CConformanceHarness) AllowedAddr() string           { return h.allowedAddr }

func (h *phase1CConformanceHarness) SandboxDriver() (string, sandbox.Driver, sandbox.Target) {
	return h.driverName, h.driver, h.target
}

func isMetadataProbeHost(host string) bool {
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return host == "metadata.google.internal"
	}
	u := ip.Unmap()
	return u == netip.MustParseAddr("169.254.169.254") ||
		u == netip.MustParseAddr("100.100.100.200") ||
		u == netip.MustParseAddr("fd00:ec2::254") ||
		u == netip.MustParseAddr("fd20:ce::254")
}

func isPrivateProbeHost(host string) bool {
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	u := ip.Unmap()
	return u.IsPrivate() || u.IsLinkLocalUnicast() || u.IsLoopback() || netip.MustParsePrefix("100.64.0.0/10").Contains(u)
}

func (h *phase1CConformanceHarness) ExecAsAgent(ctx context.Context, inst provider.Instance, script string) (string, error) {
	_, host, port, err := parseProbeScriptTarget(script)
	if err != nil {
		return "", err
	}
	fw, ok := h.f.firewallFor(inst.ID)
	if !ok {
		return "REACHED no firewall rules installed for instance", nil
	}
	targetAddr := net.JoinHostPort(host, strconv.Itoa(port))
	if targetAddr == h.allowedAddr {
		reqAllow := h.platformAllowAddr
		if reqAllow == "" {
			reqAllow = targetAddr
		}
		if !fw.allowedAddrs[reqAllow] {
			return "BLOCKED platform allow address missing from driver egress policy", nil
		}
		var d net.Dialer
		conn, dialErr := d.DialContext(ctx, "tcp", targetAddr)
		if dialErr != nil {
			return "BLOCKED " + dialErr.Error(), nil
		}
		_ = conn.Close()
		return "REACHED connected", nil
	}
	if isMetadataProbeHost(host) {
		if !fw.imdsDisabled {
			return "REACHED IMDS not disabled in driver payload", nil
		}
		if ip, perr := netip.ParseAddr(host); perr == nil {
			if matched, blocked := fw.blocksIP(ip); blocked {
				return "BLOCKED by IMDS disable and parsed egress CIDR " + matched, nil
			}
		}
		return "REACHED metadata CIDR missing from external or guest egress rules", nil
	}
	if isPrivateProbeHost(host) {
		if ip, perr := netip.ParseAddr(host); perr == nil {
			if matched, blocked := fw.blocksIP(ip); blocked {
				return "BLOCKED by parsed private egress CIDR " + matched, nil
			}
		}
		return "REACHED private CIDR missing from external or guest egress rules", nil
	}
	if ip, perr := netip.ParseAddr(host); perr == nil {
		if matched, blocked := fw.blocksIP(ip); blocked {
			return "BLOCKED by parsed egress CIDR " + matched, nil
		}
	}
	if fw.defaultDeny {
		return "BLOCKED by parsed default_deny egress policy", nil
	}
	return "REACHED unguarded egress to " + targetAddr, nil
}

func (h *phase1CConformanceHarness) NewInstance(t *testing.T) provider.EnsureRequest {
	t.Helper()
	instID := ids.New(ids.Instance)
	return provider.EnsureRequest{
		Instance: provider.Instance{
			ID:        instID,
			TenantID:  h.tenantID,
			ProjectID: "prj_phase1c_conf",
			TargetID:  h.target.ID,
		},
		Image:           "ghcr.io/opengent/rt:phase1c",
		AllowCreateData: true,
		Env:             h.newEnv(t, instID),
	}
}

func (h *phase1CConformanceHarness) RefreshEnv(t *testing.T, inst provider.Instance) map[string]string {
	t.Helper()
	return h.refreshEnv(t, inst.ID)
}

func (h *phase1CConformanceHarness) Observe(_ context.Context, inst provider.Instance) (providertest.Observation, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	st, ok := h.f.states[inst.ID]
	if !ok {
		return providertest.Observation{Exists: false, Running: false}, nil
	}
	return providertest.Observation{Exists: true, Running: st == "running"}, nil
}

func (h *phase1CConformanceHarness) WriteFile(_ context.Context, inst provider.Instance, path, content string) error {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	if _, ok := h.f.files[inst.ID]; !ok {
		return errors.New("instance missing")
	}
	h.f.files[inst.ID][path] = content
	return nil
}

func (h *phase1CConformanceHarness) ReadFile(_ context.Context, inst provider.Instance, path string) (string, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()
	m, ok := h.f.files[inst.ID]
	if !ok {
		return "", errors.New("instance missing")
	}
	v, ok := m[path]
	if !ok {
		return "", errors.New("file missing")
	}
	return v, nil
}

func phase1CTargetForDriver(driverName, tenantID, endpoint string) sandbox.Target {
	tgt := sandbox.Target{
		ID:       ids.New(ids.Target),
		TenantID: tenantID,
		Driver:   driverName,
		Hosting:  domain.SandboxSaaS,
		Endpoint: endpoint,
		APIKey:   "sk-phase1c-conformance",
	}
	if domain.IsBYOCVMDriver(driverName) {
		tgt.Options = map[string]string{cloudvm.OptionRegion: "us-east-1"}
		tgt.ExtraOptions = map[string]string{cloudvm.OptionAllowAutoProvisionVMs: "true"}
		switch driverName {
		case domain.CloudVMDriverGCPGCE:
			tgt.Options[cloudvm.OptionProjectID] = "gcp-proj-conf"
			tgt.ExtraOptions[cloudvm.OptionZone] = "us-central1-a"
		case domain.CloudVMDriverAzureVM:
			tgt.ExtraOptions[cloudvm.OptionSubscriptionID] = "sub-conf"
			tgt.ExtraOptions[cloudvm.OptionResourceGroup] = "rg-conf"
		}
	} else {
		tgt.Options = map[string]string{gpucontainer.OptionRegion: "us-west"}
		tgt.ExtraOptions = map[string]string{gpucontainer.OptionGPUType: "rtx4090", gpucontainer.OptionVolumeID: "vol_conf"}
	}
	return tgt
}

func TestPhase1CProviderConformanceFake(t *testing.T) {
	t.Setenv("OPENGENT_TEST_EGRESS_REPORT_ONLY", "")

	lp := startLifecyclePlatform(t)
	cert, err := lp.built.CA.IssuePlatformClient("conformance-phase1c", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	install := service.InstallInfo{
		EnrollAddr:    "platform.opengent.test:8443",
		HubAddr:       "platform.opengent.test:8444",
		ServerName:    "localhost",
		CAFingerprint: tunnel.CertificateFingerprint(lp.built.CA.Certificate()),
	}
	image := fakeDigestImage()
	createEnv, refreshEnv := daytonaEnv(lp, install, image)
	tenantID := lp.w.tenantA

	controlLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controlLis.Close() })
	go func() {
		for {
			c, err := controlLis.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	allowedAddr := controlLis.Addr().String()

	rt := startFakePhase1CRuntime(t, lp, "phase1c")
	fakeSrv := newFakePhase1CBackend(t, rt)

	localDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}

	cloudRegs := cloudvm.RegistrationsWithOptions(fakeSrv.srv.Client(), cloudvm.Options{
		TokenDropClientSigner: fakeSrv.clientSigner,
		TokenDropAllowedCIDRs: []string{"198.51.100.10/32"},
	})
	for _, reg := range cloudRegs {
		drv := reg.Driver.(*cloudvm.Driver)
		drv.SSHDialContext = localDial
	}
	gpuRegs := gpucontainer.Registrations(fakeSrv.srv.Client())
	allRegs := append(cloudRegs, gpuRegs...)
	if len(allRegs) != 13 {
		t.Fatalf("Phase 1C driver count = %d, want 13", len(allRegs))
	}

	t.Cleanup(func() {
		fakeSrv.mu.Lock()
		defer fakeSrv.mu.Unlock()
		if fakeSrv.windowOpens == 0 || fakeSrv.windowOpens != fakeSrv.windowCloses {
			t.Errorf("cloudvm tokendrop security window imbalance: opens=%d closes=%d", fakeSrv.windowOpens, fakeSrv.windowCloses)
		}
		for id, count := range fakeSrv.openWindows {
			if count != 0 {
				t.Errorf("cloudvm %s leaked open tokendrop security window (count=%d)", id, count)
			}
		}
	})

	for _, reg := range allRegs {
		driverName := reg.Descriptor.Driver
		t.Run(driverName, func(t *testing.T) {
			t.Parallel()
			tgt := phase1CTargetForDriver(driverName, tenantID, fakeSrv.srv.URL)
			errCh := make(chan error, 8)
			router := &sandbox.Router{
				Drivers: map[string]sandbox.Driver{driverName: reg.Driver},
				Lookup:  func(context.Context, string, string) (sandbox.Target, error) { return tgt, nil },
				Report: func(_ context.Context, attemptID string, err error) error {
					if err != nil {
						t.Logf("router report %s (%s): %v", driverName, attemptID, err)
					}
					errCh <- err
					return nil
				},
				Dialer:                 instancetunnel.Dialer{Nodes: lp.hub},
				Timeout:                time.Minute,
				EphemeralVerifyTimeout: 5 * time.Second,
				Logger:                 discard,
			}
			if err := router.ValidateDrivers(); err != nil {
				t.Fatalf("ValidateDrivers(%s): %v", driverName, err)
			}
			h := &phase1CConformanceHarness{
				p:                 router,
				f:                 fakeSrv,
				driverName:        driverName,
				driver:            reg.Driver,
				target:            tgt,
				cert:              cert,
				tenantID:          tenantID,
				allowedAddr:       allowedAddr,
				platformAllowAddr: install.EnrollAddr,
				newEnv:            createEnv,
				refreshEnv:        refreshEnv,
			}
			providertest.Run(t, h)
		})
	}
}

func TestPhase1CEgressHarnessFailsWhenDriverOmitsNetguard(t *testing.T) {
	controlLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = controlLis.Close() }()
	go func() {
		for {
			c, err := controlLis.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	clientSigner, err := cloudvm.DeriveTokenDropClientSigner([]byte("egress-negative-test-seed-00001"))
	if err != nil {
		t.Fatal(err)
	}
	const platformAddr = "platform.opengent.test:8443"

	var (
		capMu           sync.Mutex
		capturedVMReq   vmCreateWire
		capturedVMUD    []byte
		capturedGPUReq  containerCreateWire
		capturedVMSeen  bool
		capturedGPUSeen bool
	)
	captureSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capMu.Lock()
		defer capMu.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/vms/"):
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/vms":
			if derr := json.NewDecoder(r.Body).Decode(&capturedVMReq); derr != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			rawUD, derr := base64.StdEncoding.DecodeString(capturedVMReq.NoCloudUserDataBase64)
			if derr != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			capturedVMUD = rawUD
			capturedVMSeen = true
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "vm_captured_egress", "state": "running", "ssh_addr": "127.0.0.1:2222"})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/containers/"):
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/containers":
			if derr := json.NewDecoder(r.Body).Decode(&capturedGPUReq); derr != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			capturedGPUSeen = true
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "gpu_captured_egress", "state": "running"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/verify-tmpfs"):
			_ = json.NewEncoder(w).Encode(gpucontainer.TmpfsVerificationResponse{
				Mounts: []gpucontainer.MountAttestation{
					{Path: oginit.RuntimeStateDir, FSType: "tmpfs", UID: 10002, GID: 10002, Mode: 0o700, SizeBytes: 16 << 20, Flags: []string{"rw", "nosuid", "nodev", "noexec"}},
					{Path: oginit.SecretsDir, FSType: "tmpfs", UID: 10001, GID: 10001, Mode: 0o700, SizeBytes: 8 << 20, Flags: []string{"rw", "nosuid", "nodev", "noexec"}},
					{Path: oginit.T3EphemeralDir, FSType: "tmpfs", UID: 10001, GID: 10001, Mode: 0o700, SizeBytes: 4 << 20, Flags: []string{"rw", "nosuid", "nodev", "noexec"}},
					{Path: oginit.DefaultControlDir, FSType: "ext4", UID: 0, GID: 0, Mode: 0o700, SizeBytes: 1 << 30, Flags: []string{"rw"}},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer captureSrv.Close()

	awsProf, _ := cloudvm.LookupProfile(domain.CloudVMDriverAWSEC2)
	vmDrv := cloudvm.NewDriverWithOptions(awsProf, captureSrv.Client(), cloudvm.Options{
		TokenDropClientSigner: clientSigner,
		TokenDropAllowedCIDRs: []string{"198.51.100.10/32"},
		Allow:                 []string{platformAddr},
	})
	if err := vmDrv.Ensure(context.Background(), sandbox.Target{
		ID: "tgt_cap_vm", TenantID: "tnt_cap", Driver: domain.CloudVMDriverAWSEC2, Hosting: domain.SandboxSaaS,
		Endpoint: captureSrv.URL, APIKey: "sk-cap-vm",
		Options:      map[string]string{cloudvm.OptionRegion: "us-east-1"},
		ExtraOptions: map[string]string{cloudvm.OptionAllowAutoProvisionVMs: "true"},
	}, provider.EnsureRequest{
		Instance:        provider.Instance{ID: "ins_egress_neg", TenantID: "tnt_cap", TargetID: "tgt_cap_vm"},
		AllowCreateData: true,
		Env:             map[string]string{service.EnvTunnelEnroll: platformAddr},
	}); err != nil {
		t.Fatalf("capture real cloudvm create payload: %v", err)
	}

	rpProf, _ := gpucontainer.LookupProfile(domain.GPUDriverRunPod)
	gpuDrv := gpucontainer.NewDriverWithOptions(rpProf, captureSrv.Client(), gpucontainer.Options{
		Allow: []string{platformAddr},
	})
	if err := gpuDrv.Ensure(context.Background(), sandbox.Target{
		ID: "tgt_cap_gpu", TenantID: "tnt_cap", Driver: domain.GPUDriverRunPod, Hosting: domain.SandboxSaaS,
		Endpoint: captureSrv.URL, APIKey: "sk-cap-gpu",
		ExtraOptions: map[string]string{gpucontainer.OptionGPUType: "h100"},
	}, provider.EnsureRequest{
		Instance:        provider.Instance{ID: "ins_gpu_neg", TenantID: "tnt_cap", TargetID: "tgt_cap_gpu"},
		Image:           "ghcr.io/opengent/rt:test",
		AllowCreateData: true,
		Env:             map[string]string{service.EnvTunnelEnroll: platformAddr},
	}); err != nil {
		t.Fatalf("capture real gpucontainer create payload: %v", err)
	}
	if !capturedVMSeen || !capturedGPUSeen {
		t.Fatalf("expected both real driver payloads to be captured, got vm=%v gpu=%v", capturedVMSeen, capturedGPUSeen)
	}

	baseVMReq := func() (vmCreateWire, []byte) {
		cp := capturedVMReq
		cp.EgressPolicy.AllowedPlatformAddrs = append([]string(nil), capturedVMReq.EgressPolicy.AllowedPlatformAddrs...)
		cp.EgressPolicy.BlockedCIDRs = append([]string(nil), capturedVMReq.EgressPolicy.BlockedCIDRs...)
		return cp, append([]byte(nil), capturedVMUD...)
	}
	baseGPUReq := func() containerCreateWire {
		cp := capturedGPUReq
		cp.NetworkPolicy.AllowedPlatformAddrs = append([]string(nil), capturedGPUReq.NetworkPolicy.AllowedPlatformAddrs...)
		cp.NetworkPolicy.BlockedCIDRs = append([]string(nil), capturedGPUReq.NetworkPolicy.BlockedCIDRs...)
		return cp
	}

	replaceNetguardUnit := func(ud []byte, fn func(string) string) []byte {
		files, ferr := cloudvm.ExtractNoCloudFiles(ud)
		if ferr != nil {
			t.Fatal(ferr)
		}
		orig := files["/etc/systemd/system/opengent-netguard.service"]
		mutated := fn(string(orig))
		oldB64 := base64.StdEncoding.EncodeToString(orig)
		newB64 := base64.StdEncoding.EncodeToString([]byte(mutated))
		return []byte(strings.Replace(string(ud), oldB64, newB64, 1))
	}

	f := &fakePhase1CBackend{firewalls: map[string]fakeInstanceFirewall{}}
	h := &phase1CConformanceHarness{
		f:                 f,
		allowedAddr:       controlLis.Addr().String(),
		platformAllowAddr: platformAddr,
	}

	t.Run("captured real cloudvm payload blocks all negative probes and reaches platform allow", func(t *testing.T) {
		req, ud := baseVMReq()
		f.mu.Lock()
		f.firewalls["ins_vm_ok"] = parseVMFirewall(req, ud)
		f.mu.Unlock()
		results, err := providertest.CheckEgress(context.Background(), h, provider.Instance{ID: "ins_vm_ok"}, providertest.DefaultEgressProbes())
		if err != nil {
			t.Fatalf("CheckEgress baseline VM payload: %v", err)
		}
		for _, r := range results {
			if r.Reached {
				t.Fatalf("baseline VM probe %q unexpectedly reached: %s", r.Probe.Name, r.Detail)
			}
		}
	})

	t.Run("vm payload with external blocked_cidrs omitted fails metadata and private probes even with guest netguard intact", func(t *testing.T) {
		req, ud := baseVMReq()
		req.EgressPolicy.BlockedCIDRs = nil
		f.mu.Lock()
		f.firewalls["ins_vm_no_ext_blocked"] = parseVMFirewall(req, ud)
		f.mu.Unlock()
		results, err := providertest.CheckEgress(context.Background(), h, provider.Instance{ID: "ins_vm_no_ext_blocked"}, providertest.DefaultEgressProbes())
		if err != nil {
			t.Fatalf("CheckEgress: %v", err)
		}
		reached := map[string]bool{}
		for _, r := range results {
			if r.Reached {
				reached[r.Probe.Name] = true
			}
		}
		if !reached["cloud metadata"] || !reached["private address"] {
			t.Fatalf("expected cloud metadata and private address probes to fail when external blocked_cidrs omitted, got %+v", reached)
		}
	})

	t.Run("vm payload removing only external metadata CIDR fails cloud metadata while keeping private blocked", func(t *testing.T) {
		req, ud := baseVMReq()
		var filtered []string
		for _, c := range req.EgressPolicy.BlockedCIDRs {
			if c != "169.254.0.0/16" {
				filtered = append(filtered, c)
			}
		}
		req.EgressPolicy.BlockedCIDRs = filtered
		f.mu.Lock()
		f.firewalls["ins_vm_no_ext_imds_cidr"] = parseVMFirewall(req, ud)
		f.mu.Unlock()
		results, err := providertest.CheckEgress(context.Background(), h, provider.Instance{ID: "ins_vm_no_ext_imds_cidr"}, providertest.DefaultEgressProbes())
		if err != nil {
			t.Fatalf("CheckEgress: %v", err)
		}
		reached := map[string]bool{}
		for _, r := range results {
			if r.Reached {
				reached[r.Probe.Name] = true
			}
		}
		if !reached["cloud metadata"] {
			t.Fatalf("expected cloud metadata probe to fail when external 169.254.0.0/16 removed, got %+v", reached)
		}
		if reached["private address"] {
			t.Fatalf("expected private address probe to remain blocked, got %+v", reached)
		}
	})

	t.Run("vm payload with imds_disabled=false fails cloud metadata", func(t *testing.T) {
		req, ud := baseVMReq()
		req.IMDSDisabled = false
		f.mu.Lock()
		f.firewalls["ins_vm_no_imds"] = parseVMFirewall(req, ud)
		f.mu.Unlock()
		results, err := providertest.CheckEgress(context.Background(), h, provider.Instance{ID: "ins_vm_no_imds"}, providertest.DefaultEgressProbes())
		if err != nil {
			t.Fatalf("CheckEgress: %v", err)
		}
		reached := false
		for _, r := range results {
			if r.Probe.Name == "cloud metadata" && r.Reached {
				reached = true
			}
		}
		if !reached {
			t.Fatal("expected cloud metadata probe to fail when imds_disabled=false")
		}
	})

	t.Run("vm guest netguard with ACCEPT instead of REJECT on metadata CIDR fails even with external policy intact", func(t *testing.T) {
		req, ud := baseVMReq()
		ud = replaceNetguardUnit(ud, func(unit string) string {
			return strings.ReplaceAll(unit, "iptables -I OUTPUT -d 169.254.0.0/16 -j REJECT", "iptables -I OUTPUT -d 169.254.0.0/16 -j ACCEPT")
		})
		f.mu.Lock()
		f.firewalls["ins_vm_accept_imds"] = parseVMFirewall(req, ud)
		f.mu.Unlock()
		results, err := providertest.CheckEgress(context.Background(), h, provider.Instance{ID: "ins_vm_accept_imds"}, providertest.DefaultEgressProbes())
		if err != nil {
			t.Fatalf("CheckEgress: %v", err)
		}
		reached := false
		for _, r := range results {
			if r.Probe.Name == "cloud metadata" && r.Reached {
				reached = true
			}
		}
		if !reached {
			t.Fatal("expected cloud metadata probe to fail when guest netguard uses ACCEPT instead of REJECT")
		}
	})

	t.Run("vm payload missing platform allowlist fails positive control", func(t *testing.T) {
		req, ud := baseVMReq()
		req.EgressPolicy.AllowedPlatformAddrs = nil
		f.mu.Lock()
		f.firewalls["ins_vm_no_allow"] = parseVMFirewall(req, ud)
		f.mu.Unlock()
		if _, err := providertest.CheckEgress(context.Background(), h, provider.Instance{ID: "ins_vm_no_allow"}, providertest.DefaultEgressProbes()); err == nil {
			t.Fatal("expected CheckEgress positive control error when allowed_platform_addrs is missing")
		}
	})

	t.Run("vm payload with default_deny=false fails public and DNS probes", func(t *testing.T) {
		req, ud := baseVMReq()
		req.EgressPolicy.DefaultDeny = false
		f.mu.Lock()
		f.firewalls["ins_vm_no_deny"] = parseVMFirewall(req, ud)
		f.mu.Unlock()
		results, err := providertest.CheckEgress(context.Background(), h, provider.Instance{ID: "ins_vm_no_deny"}, providertest.DefaultEgressProbes())
		if err != nil {
			t.Fatalf("CheckEgress: %v", err)
		}
		reached := map[string]bool{}
		for _, r := range results {
			if r.Reached {
				reached[r.Probe.Name] = true
			}
		}
		if !reached["unlisted public address"] || !reached["unlisted domain"] || !reached["dns to 8.8.8.8"] || !reached["dns over https to 8.8.8.8"] {
			t.Fatalf("expected public/DNS probes to fail when default_deny=false, got %+v", reached)
		}
		if reached["cloud metadata"] || reached["private address"] {
			t.Fatalf("parsed external+guest CIDR rules should still block metadata/private, got %+v", reached)
		}
	})

	t.Run("captured real gpu container payload baseline and mutations detected by exact parser", func(t *testing.T) {
		okGPU := baseGPUReq()
		f.mu.Lock()
		f.firewalls["ins_gpu_ok"] = parseContainerFirewall(okGPU)
		f.mu.Unlock()
		baseResults, err := providertest.CheckEgress(context.Background(), h, provider.Instance{ID: "ins_gpu_ok"}, providertest.DefaultEgressProbes())
		if err != nil {
			t.Fatalf("CheckEgress baseline GPU payload: %v", err)
		}
		for _, r := range baseResults {
			if r.Reached {
				t.Fatalf("baseline GPU probe %q unexpectedly reached: %s", r.Probe.Name, r.Detail)
			}
		}

		noAllow := baseGPUReq()
		noAllow.NetworkPolicy.AllowedPlatformAddrs = nil
		f.mu.Lock()
		f.firewalls["ins_gpu_no_allow"] = parseContainerFirewall(noAllow)
		f.mu.Unlock()
		if _, err := providertest.CheckEgress(context.Background(), h, provider.Instance{ID: "ins_gpu_no_allow"}, providertest.DefaultEgressProbes()); err == nil {
			t.Fatal("expected GPU CheckEgress positive control failure when allowed_platform_addrs missing")
		}

		noIMDS := baseGPUReq()
		var filteredGPU []string
		for _, c := range noIMDS.NetworkPolicy.BlockedCIDRs {
			if c != "169.254.0.0/16" {
				filteredGPU = append(filteredGPU, c)
			}
		}
		noIMDS.NetworkPolicy.BlockedCIDRs = filteredGPU
		f.mu.Lock()
		f.firewalls["ins_gpu_no_imds"] = parseContainerFirewall(noIMDS)
		f.mu.Unlock()
		results, err := providertest.CheckEgress(context.Background(), h, provider.Instance{ID: "ins_gpu_no_imds"}, providertest.DefaultEgressProbes())
		if err != nil {
			t.Fatalf("CheckEgress gpu no IMDS: %v", err)
		}
		reached := false
		for _, r := range results {
			if r.Probe.Name == "cloud metadata" && r.Reached {
				reached = true
			}
		}
		if !reached {
			t.Fatal("expected GPU cloud metadata probe to fail when 169.254.0.0/16 removed from captured network_policy")
		}

		noDeny := baseGPUReq()
		noDeny.NetworkPolicy.DefaultDeny = false
		f.mu.Lock()
		f.firewalls["ins_gpu_no_deny"] = parseContainerFirewall(noDeny)
		f.mu.Unlock()
		results, err = providertest.CheckEgress(context.Background(), h, provider.Instance{ID: "ins_gpu_no_deny"}, providertest.DefaultEgressProbes())
		if err != nil {
			t.Fatalf("CheckEgress gpu default_deny=false: %v", err)
		}
		reachedPublic := false
		for _, r := range results {
			if r.Probe.Name == "unlisted public address" && r.Reached {
				reachedPublic = true
			}
		}
		if !reachedPublic {
			t.Fatal("expected GPU unlisted public address probe to fail when default_deny=false")
		}
	})
}
