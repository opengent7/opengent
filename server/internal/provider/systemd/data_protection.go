package systemd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/opengent7/opengent/server/internal/provider"
	"github.com/opengent7/opengent/server/internal/provider/docker"
)

const dataOwnerFile = ".opengent-data-owner.json"

var safeID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

type dataGrant struct {
	generation int32
	owner      string
	create     bool
}

type dataOwnership struct {
	Instance   string `json:"instance"`
	Tenant     string `json:"tenant"`
	Slot       int    `json:"slot"`
	Generation int32  `json:"generation"`
	Owner      string `json:"owner"`
	Root       string `json:"root"`
	Home       string `json:"home"`
	Workspace  string `json:"workspace"`
}

func (p *Provider) EnsureWithDataProtection(ctx context.Context, spec docker.Spec, generation int32, ownerOpID string, allowCreate bool) (string, bool, error) {
	if generation < 0 || !safeID.MatchString(ownerOpID) || (allowCreate && spec.InPlaceIdentityRepair) {
		return "", false, provider.ErrDataAuthorization
	}
	err := p.ensure(ctx, spec, &dataGrant{generation, ownerOpID, allowCreate})
	return "", err == nil, err
}

func dataError(reason string) error {
	return fmt.Errorf("%w: %s; verify or restore the original SSH instance data before retrying", provider.ErrDataAuthorization, reason)
}

func (p *Provider) lock(ctx context.Context, name string) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if name != "allocations" && !safeID.MatchString(strings.TrimPrefix(name, "unit-")) {
		return nil, provider.ErrDataAuthorization
	}
	dir := filepath.Join(p.o.DataDir, ".systemd-locks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	lockDir, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !lockDir.IsDir() || lockDir.Mode().Perm() != 0o700 || int(lockDir.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return nil, errors.New("systemd lock directory is not node-owned")
	}
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // validated instance ID under the node-owned lock directory
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		_ = f.Close()
		return nil, errors.New("systemd operation lock is not a private regular file")
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			if err != nil {
				_ = f.Close()
				return nil, err
			}
			return f, nil
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (p *Provider) withRecords(ctx context.Context, fn func() error) error {
	lock, err := p.lock(ctx, "allocations")
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.loadRecords(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn()
}

func (p *Provider) loadRecords() error {
	b, err := readOwnedFile(p.stateFile, 16<<20)
	if errors.Is(err, fs.ErrNotExist) && len(p.recs) == 0 {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read systemd allocation state: %w", err)
	}
	var records map[string]record
	if err := json.Unmarshal(b, &records); err != nil || records == nil {
		return fmt.Errorf("invalid systemd allocation state in %s", p.stateFile)
	}
	p.recs = records
	return nil
}

func syncDir(path string) error {
	dir, err := os.Open(path) //nolint:gosec // node-owned data directory
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Sync()
}

func (p *Provider) saveLocked() error {
	b, err := json.MarshalIndent(p.recs, "", "  ")
	if err != nil {
		return err
	}
	if err := replaceFile(p.stateFile, b, 0o600); err != nil {
		return err
	}
	return syncDir(p.o.DataDir)
}

func writeOwnerExclusive(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".owner-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := publishNoReplace(tmp, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func openPrivateFile(root *os.Root, name string, flags int, maxBytes int64, uid int) (*os.File, fs.FileInfo, error) {
	entry, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !entry.Mode().IsRegular() {
		return nil, nil, errors.New("expected a private regular file")
	}
	f, err := root.OpenFile(name, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil || !os.SameFile(entry, info) || info.Mode() != 0o600 || info.Size() > maxBytes {
		_ = f.Close()
		return nil, nil, errors.New("unsafe file identity, permissions or size")
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Nlink != 1 || int(st.Uid) != uid {
		_ = f.Close()
		return nil, nil, errors.New("unsafe file ownership or link count")
	}
	return f, info, nil
}

func readOwnedFile(path string, maxBytes int64) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, _, err := openPrivateFile(root, filepath.Base(path), os.O_RDONLY, maxBytes, os.Geteuid())
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if int64(len(b)) > maxBytes {
		return nil, errors.New("oversized systemd ownership record")
	}
	return b, err
}

const maxReplaceCheckBytes = 16 << 20

func fileMatches(dst string, data []byte, mode fs.FileMode) bool {
	if len(data) > maxReplaceCheckBytes {
		return false
	}
	root, err := os.OpenRoot(filepath.Dir(dst))
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	name := filepath.Base(dst)
	entry, err := root.Lstat(name)
	if err != nil || !entry.Mode().IsRegular() || entry.Mode() != mode || entry.Size() != int64(len(data)) {
		return false
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !os.SameFile(entry, info) || info.Mode() != mode || info.Size() != int64(len(data)) {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Nlink != 1 || int(st.Uid) != os.Geteuid() {
		return false
	}
	readSize := len(data) + 1
	buf := make([]byte, readSize)
	n, err := io.ReadFull(f, buf)
	if err != io.EOF && err != io.ErrUnexpectedEOF {
		return false
	}
	return n == len(data) && bytes.Equal(buf[:n], data)
}

func replaceFileIfChanged(dst string, data []byte, mode fs.FileMode) error {
	if fileMatches(dst, data, mode) {
		return nil
	}
	return replaceFile(dst, data, mode)
}

func replaceFile(dst string, data []byte, mode fs.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(dst), ".systemd-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), dst)
}

func inspectData(dir string, owner dataOwnership) (dataOwnership, error) {
	for path, key := range map[string]*string{
		dir: &owner.Root, filepath.Join(dir, "home"): &owner.Home, filepath.Join(dir, "workspace"): &owner.Workspace,
	} {
		id, err := directoryID(path)
		if err != nil {
			return owner, dataError("missing or unsafe " + filepath.Base(path) + " directory")
		}
		*key = id
	}
	return owner, nil
}

func verifyData(dir string, owner dataOwnership) error {
	if err := checkDir(filepath.Dir(dir)); err != nil {
		return dataError("instance data parent missing or unsafe")
	}
	got, err := inspectData(dir, owner)
	if err != nil {
		return err
	}
	if got != owner {
		return dataError("instance, home or workspace directory was replaced")
	}
	expected, err := json.Marshal(owner)
	if err != nil {
		return err
	}
	b, err := readOwnedFile(filepath.Join(dir, dataOwnerFile), int64(len(expected)))
	if err != nil || !bytes.Equal(b, expected) {
		return dataError("ownership marker does not match node allocation")
	}
	return nil
}

func checkDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode().Perm()&0o022 != 0 || !ok || int(st.Uid) != os.Geteuid() {
		return dataError("untrusted directory " + filepath.Base(path))
	}
	return nil
}

func (p *Provider) verifyAllocation(spec docker.Spec, grant *dataGrant, r record) error {
	if r.TenantID != spec.TenantID {
		return dataError("tenant mismatch")
	}
	if r.Data == nil {
		if grant != nil {
			return dataError("legacy allocation lacks a verified data generation")
		}
	} else {
		d := r.Data
		if d.Tenant != r.TenantID || d.Instance != spec.InstanceID || d.Slot != r.Slot || d.Owner == "" ||
			(grant == nil && !spec.InPlaceIdentityRepair) ||
			(grant != nil && (d.Owner != grant.owner || d.Generation != grant.generation)) {
			return dataError("allocation, owner operation or generation mismatch")
		}
	}
	return nil
}

func (p *Provider) adoptLegacyData(spec docker.Spec, grant *dataGrant, r *record) error {
	if r.Rootfs == "" || grant.owner == "" || grant.generation < 0 || !safeID.MatchString(grant.owner) {
		return dataError("legacy allocation lacks identity evidence for adoption")
	}
	dir := p.instanceDir(spec.InstanceID)
	if err := checkDir(filepath.Dir(dir)); err != nil {
		return dataError("legacy data parent is missing or unsafe")
	}
	if err := checkDir(dir); err != nil {
		return dataError("legacy instance directory is missing or unsafe")
	}
	for _, name := range []string{"home", "workspace"} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || info.Mode() != os.ModeDir|0o700 || int(info.Sys().(*syscall.Stat_t).Uid) != p.identity(*r).AgentUID {
			return dataError("legacy data does not belong to the assigned agent UID")
		}
	}
	markerPath := filepath.Join(dir, dataOwnerFile)
	owner, err := inspectData(dir, dataOwnership{Instance: spec.InstanceID, Tenant: spec.TenantID, Slot: r.Slot, Generation: grant.generation, Owner: grant.owner})
	if err != nil {
		return dataError("legacy data home/workspace is incomplete or unsafe")
	}
	data, err := json.Marshal(owner)
	if err != nil {
		return err
	}
	actual, err := readOwnedFile(markerPath, int64(len(data)))
	if errors.Is(err, fs.ErrNotExist) {
		if err := writeOwnerExclusive(markerPath, data); err != nil {
			return dataError("legacy ownership marker could not be established")
		}
	} else if err != nil || !bytes.Equal(actual, data) {
		return dataError("existing legacy ownership marker is unsafe or belongs to a different operation")
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	r.Data = &owner
	p.recs[spec.InstanceID] = *r
	if err := p.saveLocked(); err != nil {
		return err
	}
	return nil
}

func (p *Provider) prepareData(ctx context.Context, spec docker.Spec, grant *dataGrant) (record, error) {
	dir := p.instanceDir(spec.InstanceID)
	parent := filepath.Dir(dir)
	r, tracked := p.recs[spec.InstanceID]
	if spec.InPlaceIdentityRepair && (!tracked || r.Data == nil || r.Data.Owner == "" || r.Rootfs == "") {
		return r, dataError("identity repair requires existing protected data ownership")
	}
	if tracked {
		if r.Slot < 0 || r.Slot >= p.o.MaxInstances {
			return r, dataError("instance slot is outside the configured range")
		}
		if r.TenantID != spec.TenantID {
			return r, dataError("tenant mismatch")
		}
		if r.Data == nil && grant != nil && !grant.create {
			if err := p.adoptLegacyData(spec, grant, &r); err != nil {
				return r, err
			}
		}
		if err := p.verifyAllocation(spec, grant, r); err != nil {
			return r, err
		}
		if err := checkDir(parent); err != nil {
			return r, dataError("instance data parent missing or unsafe")
		}
		if r.Staged != "" {
			if spec.InPlaceIdentityRepair || grant == nil {
				return r, dataError("initial publication is incomplete")
			}
			if err := p.publishData(ctx, dir, &r); err != nil {
				return r, err
			}
		}
		if err := checkDir(dir); err != nil {
			return r, dataError("instance directory missing or unsafe")
		}
		if r.Data != nil {
			return r, verifyData(dir, *r.Data)
		}
		if _, err := os.Lstat(filepath.Join(dir, dataOwnerFile)); !errors.Is(err, fs.ErrNotExist) {
			return r, dataError("unexpected ownership marker on legacy allocation")
		}
		_, err := inspectData(dir, dataOwnership{})
		return r, err
	}
	if spec.InPlaceIdentityRepair || (grant != nil && !grant.create) {
		return r, dataError("creation requires a first-use authorization")
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return r, err
	}
	if err := checkDir(parent); err != nil {
		return r, err
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		return r, dataError("untracked instance directory")
	}
	if _, err := os.Lstat(filepath.Join(p.o.UnitDir, UnitName(spec.InstanceID))); !errors.Is(err, fs.ErrNotExist) {
		return r, dataError("untracked instance unit")
	}
	var err error
	if r, err = p.allocate(spec); err != nil {
		return r, err
	}
	stage, err := os.MkdirTemp(parent, ".new-"+spec.InstanceID+"-")
	if err != nil {
		return r, err
	}
	reserved := false
	defer func() {
		if !reserved {
			_ = os.RemoveAll(stage)
		}
	}()
	for _, name := range []string{"home", "workspace"} {
		if err := ctx.Err(); err != nil {
			return r, err
		}
		child := filepath.Join(stage, name)
		if err := os.Mkdir(child, 0o700); err != nil {
			return r, err
		}
		uid := p.identity(r).AgentUID
		if err := p.o.Chown(child, uid, uid); err != nil {
			return r, err
		}
		if err := syncDir(child); err != nil {
			return r, err
		}
	}
	if grant == nil {
		if err := errors.Join(syncDir(stage), ctx.Err()); err != nil {
			return r, err
		}
		if err := publishNoReplace(stage, dir); err != nil {
			return r, err
		}
		if err := syncDir(parent); err != nil {
			return r, err
		}
		p.recs[spec.InstanceID] = r
		return r, p.saveLocked()
	}
	owner, err := inspectData(stage, dataOwnership{
		Instance: spec.InstanceID, Tenant: spec.TenantID, Slot: r.Slot, Generation: grant.generation, Owner: grant.owner,
	})
	if err != nil {
		return r, err
	}
	b, err := json.Marshal(owner)
	if err != nil {
		return r, err
	}
	if err := replaceFile(filepath.Join(stage, dataOwnerFile), b, 0o600); err != nil {
		return r, err
	}
	if err := errors.Join(syncDir(stage), syncDir(parent), ctx.Err()); err != nil {
		return r, err
	}
	r.Data, r.Staged = &owner, filepath.Base(stage)
	p.recs[spec.InstanceID] = r
	if err := p.saveLocked(); err != nil {
		delete(p.recs, spec.InstanceID)
		return r, err
	}
	reserved = true
	err = p.publishData(ctx, dir, &r)
	return r, err
}

func (p *Provider) publishData(ctx context.Context, dir string, r *record) error {
	if r.Data == nil || !strings.HasPrefix(r.Staged, ".new-"+filepath.Base(dir)+"-") || filepath.Base(r.Staged) != r.Staged {
		return dataError("invalid staged allocation")
	}
	stage := filepath.Join(filepath.Dir(dir), r.Staged)
	if _, err := os.Lstat(stage); !errors.Is(err, fs.ErrNotExist) {
		if err := verifyData(stage, *r.Data); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := publishNoReplace(stage, dir); err != nil {
			return fmt.Errorf("publish SSH instance data without replacement: %w", err)
		}
	}
	if err := verifyData(dir, *r.Data); err != nil {
		return err
	}
	if err := syncDir(filepath.Dir(dir)); err != nil {
		return err
	}
	r.Staged = ""
	p.recs[r.Data.Instance] = *r
	return p.saveLocked()
}
