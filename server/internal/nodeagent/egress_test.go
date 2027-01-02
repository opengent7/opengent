package nodeagent

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/egress"
	"github.com/opengent7/opengent/server/internal/provider/docker"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

type fakeAddrs map[string]netip.Addr

func (f fakeAddrs) InstanceAddr(_ context.Context, id, _ string) (netip.Addr, error) {
	if a, ok := f[id]; ok {
		return a, nil
	}
	return netip.Addr{}, docker.ErrNotFound
}

func TestEgressWriterRender(t *testing.T) {
	dir := t.TempDir()
	w := &EgressWriter{Dir: dir, Addr: fakeAddrs{"ins_1": netip.MustParseAddr("10.213.4.2")}}
	policy := &tunnelv1.EgressPolicy{
		Version: "v1",
		Instances: []*tunnelv1.EgressInstance{
			{InstanceId: "ins_1", TenantId: "tnt_1", ProjectId: "prj_1", Policy: "tnt_1/prj_1"},
			{InstanceId: "ins_2", TenantId: "tnt_1", ProjectId: "prj_1", Policy: "tnt_1/prj_1"},
		},
		Policies: map[string]*tunnelv1.EgressRules{"tnt_1/prj_1": {Rules: []*tunnelv1.EgressRule{
			{Domain: "github.com", Action: "allow", Ports: []uint32{443}},
			{Cidr: "10.20.0.0/16", Action: "allow", Ports: []uint32{5432}, ExpiresAtUnix: 4102444800},
		}}},
	}
	n, err := w.Render(context.Background(), policy)
	if err != nil || n != 1 {
		t.Fatalf("render: %d %v", n, err)
	}
	tbl, err := egress.LoadFile(filepath.Join(dir, "policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	c, pol, ok := tbl.Lookup(netip.MustParseAddr("10.213.4.2"))
	if !ok || c.InstanceID != "ins_1" || len(pol.Rules) != 2 {
		t.Fatalf("lookup: %+v %+v %v", c, pol, ok)
	}
	info, _ := os.Stat(filepath.Join(dir, "policy.json"))
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("policy file must be readable by the non-root proxy: %v", info.Mode())
	}
	bad := &tunnelv1.EgressPolicy{Policies: map[string]*tunnelv1.EgressRules{"p": {Rules: []*tunnelv1.EgressRule{
		{Cidr: "169.254.169.254/32", Action: "allow"},
	}}}}
	if _, err := w.Render(context.Background(), bad); err == nil {
		t.Fatal("an invalid policy must not be written")
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "policy.json")) //nolint:gosec // 测试临时目录
	var f egress.PolicyFile
	if json.Unmarshal(raw, &f) != nil || len(f.Instances) != 1 {
		t.Fatal("the previous policy file must be kept")
	}
}

func TestEgressWriterSkipsUnchangedAndHealsTamperedDisk(t *testing.T) {
	dir := t.TempDir()
	policyPath := filepath.Join(dir, "policy.json")
	var fwHealthChecks int
	fw := &HostFirewall{
		Pool:  netip.MustParsePrefix("10.213.0.0/16"),
		Run:   func(context.Context, string) error { return nil },
		Check: func(context.Context) error { fwHealthChecks++; return nil },
	}
	w := &EgressWriter{
		Dir:      dir,
		Addr:     fakeAddrs{"ins_1": netip.MustParseAddr("10.213.4.2")},
		Firewall: fw,
	}
	policy := &tunnelv1.EgressPolicy{
		Version: "v1",
		Instances: []*tunnelv1.EgressInstance{
			{InstanceId: "ins_1", TenantId: "tnt_1", ProjectId: "prj_1", Policy: "tnt_1/prj_1"},
		},
		Policies: map[string]*tunnelv1.EgressRules{"tnt_1/prj_1": {Rules: []*tunnelv1.EgressRule{
			{Domain: "github.com", Action: "allow", Ports: []uint32{443}},
		}}},
	}
	ctx := context.Background()
	if n, err := w.Render(ctx, policy); err != nil || n != 1 {
		t.Fatalf("initial render: %d %v", n, err)
	}
	origInfo, err := os.Lstat(policyPath)
	if err != nil {
		t.Fatal(err)
	}
	origBytes, err := os.ReadFile(policyPath) //nolint:gosec // test temp dir
	if err != nil {
		t.Fatal(err)
	}

	if n, err := w.Render(ctx, policy); err != nil || n != 1 {
		t.Fatalf("unchanged render: %d %v", n, err)
	}
	sameInfo, err := os.Lstat(policyPath)
	if err != nil || !os.SameFile(origInfo, sameInfo) {
		t.Fatalf("unchanged policy must not rewrite policy.json: err=%v", err)
	}
	if fwHealthChecks != 1 {
		t.Fatalf("unchanged render must still check firewall health, got %d", fwHealthChecks)
	}

	if err := os.Remove(policyPath); err != nil {
		t.Fatal(err)
	}
	if n, err := w.Render(ctx, policy); err != nil || n != 1 {
		t.Fatalf("render after delete: %d %v", n, err)
	}
	afterDelete, err := os.ReadFile(policyPath) //nolint:gosec // test temp dir
	if err != nil || string(afterDelete) != string(origBytes) {
		t.Fatalf("deleted policy.json was not restored: err=%v", err)
	}

	if err := os.WriteFile(policyPath, []byte("{corrupted"), 0o644); err != nil { //nolint:gosec // test temp dir
		t.Fatal(err)
	}
	if _, err := w.Render(ctx, policy); err != nil {
		t.Fatalf("render after corruption: %v", err)
	}
	afterCorrupt, err := os.ReadFile(policyPath) //nolint:gosec // test temp dir
	if err != nil || string(afterCorrupt) != string(origBytes) {
		t.Fatalf("corrupted policy.json was not restored: err=%v", err)
	}

	infoBeforeSwap, err := os.Lstat(policyPath)
	if err != nil {
		t.Fatal(err)
	}
	tampered := make([]byte, len(origBytes))
	for i := range tampered {
		tampered[i] = ' '
	}
	swapTmp := filepath.Join(dir, "swap.tmp")
	if err := os.WriteFile(swapTmp, tampered, 0o644); err != nil { //nolint:gosec // test temp dir
		t.Fatal(err)
	}
	mtime := infoBeforeSwap.ModTime()
	if err := os.Chtimes(swapTmp, time.Now(), mtime); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(swapTmp, policyPath); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Render(ctx, policy); err != nil {
		t.Fatalf("render after same-size same-mtime inode swap: %v", err)
	}
	afterSwap, err := os.ReadFile(policyPath) //nolint:gosec // test temp dir
	if err != nil || string(afterSwap) != string(origBytes) {
		t.Fatalf("inode-swapped policy.json was not restored: err=%v", err)
	}

	infoBeforeInPlace, err := os.Lstat(policyPath)
	if err != nil {
		t.Fatal(err)
	}
	inPlaceBytes := append([]byte(nil), origBytes...)
	if inPlaceBytes[0] == '{' {
		inPlaceBytes[0] = '['
	} else {
		inPlaceBytes[0] = '{'
	}
	fInPlace, err := os.OpenFile(policyPath, os.O_WRONLY, 0) //nolint:gosec // test temp dir
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fInPlace.WriteAt(inPlaceBytes, 0); err != nil {
		_ = fInPlace.Close()
		t.Fatal(err)
	}
	if err := fInPlace.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(policyPath, time.Now(), infoBeforeInPlace.ModTime()); err != nil {
		t.Fatal(err)
	}
	tamperedInfo, err := os.Lstat(policyPath)
	if err != nil || !os.SameFile(infoBeforeInPlace, tamperedInfo) || tamperedInfo.Size() != infoBeforeInPlace.Size() || !tamperedInfo.ModTime().Equal(infoBeforeInPlace.ModTime()) {
		t.Fatalf("same-inode in-place tamper setup failed: info=%v orig=%v err=%v", tamperedInfo, infoBeforeInPlace, err)
	}
	if _, err := w.Render(ctx, policy); err != nil {
		t.Fatalf("render after same-inode same-size same-mtime tamper: %v", err)
	}
	afterInPlace, err := os.ReadFile(policyPath) //nolint:gosec // test temp dir
	if err != nil || string(afterInPlace) != string(origBytes) {
		t.Fatalf("in-place tampered policy.json was not repaired: err=%v", err)
	}

	if err := os.Chmod(policyPath, os.ModeSetgid|0o644); err != nil { //nolint:gosec // test temp dir
		t.Fatal(err)
	}
	specialInfo, err := os.Lstat(policyPath)
	if err != nil || specialInfo.Mode() == 0o644 {
		t.Fatalf("expected special mode bit to be applied before repair: mode=%v err=%v", specialInfo, err)
	}
	if _, err := w.Render(ctx, policy); err != nil {
		t.Fatalf("render after special mode bit: %v", err)
	}
	repairedSpecialInfo, err := os.Lstat(policyPath)
	if err != nil || repairedSpecialInfo.Mode() != 0o644 {
		t.Fatalf("special mode bit was not cleared: mode=%v err=%v", repairedSpecialInfo, err)
	}

	hardlink := filepath.Join(dir, "policy.hardlink")
	if err := os.Link(policyPath, hardlink); err != nil {
		t.Fatal(err)
	}
	infoBeforeHardlink, err := os.Lstat(policyPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Render(ctx, policy); err != nil {
		t.Fatalf("render after hardlink: %v", err)
	}
	infoAfterHardlink, err := os.Lstat(policyPath)
	if err != nil || os.SameFile(infoBeforeHardlink, infoAfterHardlink) {
		t.Fatalf("hard-linked policy.json was not atomically replaced: err=%v", err)
	}

	if err := os.Chmod(policyPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Render(ctx, policy); err != nil {
		t.Fatalf("render after chmod: %v", err)
	}
	infoAfterChmod, err := os.Lstat(policyPath)
	if err != nil || infoAfterChmod.Mode().Perm() != 0o644 {
		t.Fatalf("chmodded policy.json mode = %v, want 0644", infoAfterChmod)
	}

	decoy := filepath.Join(dir, "decoy.json")
	if err := os.WriteFile(decoy, origBytes, 0o644); err != nil { //nolint:gosec // test temp dir
		t.Fatal(err)
	}
	if err := os.Remove(policyPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(decoy, policyPath); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Render(ctx, policy); err != nil {
		t.Fatalf("render after symlink replacement: %v", err)
	}
	infoAfterSymlink, err := os.Lstat(policyPath)
	if err != nil || !infoAfterSymlink.Mode().IsRegular() || infoAfterSymlink.Mode().Perm() != 0o644 {
		t.Fatalf("symlinked policy.json was not replaced with regular file: %v %v", infoAfterSymlink, err)
	}

	policy.Policies["tnt_1/prj_1"].Rules = append(policy.Policies["tnt_1/prj_1"].Rules, &tunnelv1.EgressRule{
		Domain: "api.github.com", Action: "allow", Ports: []uint32{443},
	})
	infoBeforeChange, err := os.Lstat(policyPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Render(ctx, policy); err != nil {
		t.Fatalf("render after rule change: %v", err)
	}
	infoAfterChange, err := os.Lstat(policyPath)
	if err != nil || os.SameFile(infoBeforeChange, infoAfterChange) {
		t.Fatalf("changed policy must rewrite policy.json: err=%v", err)
	}
	afterRuleChange, err := os.ReadFile(policyPath) //nolint:gosec // test temp dir
	if err != nil || !json.Valid(afterRuleChange) {
		t.Fatalf("rewritten policy.json invalid: err=%v", err)
	}
	var updatedFile egress.PolicyFile
	if err := json.Unmarshal(afterRuleChange, &updatedFile); err != nil || len(updatedFile.Policies["tnt_1/prj_1"].Rules) != 2 {
		t.Fatalf("updated policy rules mismatch: %+v %v", updatedFile, err)
	}
}
