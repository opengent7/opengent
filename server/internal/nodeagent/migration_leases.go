package nodeagent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/opengent7/opengent/server/internal/migrationlease"
	tunnelv1 "github.com/opengent7/opengent/server/proto/gen/tunnel/v1"
)

var hex32RE = regexp.MustCompile(`^[0-9a-f]{32}$`)

func NormalizeLinuxMachineID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "-", "")
	if !hex32RE.MatchString(s) {
		return ""
	}
	return s
}

func ReadLocalLinuxMachineID() string {
	for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		b, err := os.ReadFile(p) //nolint:gosec // fixed system machine-id path
		if err == nil {
			if id := NormalizeLinuxMachineID(string(b)); id != "" {
				return id
			}
		}
	}
	return ""
}

type (
	MigrationLeaseRecord      = migrationlease.Record
	MigrationLeaseWALSnapshot = migrationlease.WALSnapshot
	StorageSealProber         = migrationlease.StorageSealProber
)

type walFileFingerprint struct {
	info    os.FileInfo
	size    int64
	modTime time.Time
}

type FileMigrationLeaseWALStore struct {
	dir        string
	dirCreated atomic.Bool
	lastStat   atomic.Pointer[walFileFingerprint]
}

func (*FileMigrationLeaseWALStore) BorrowedSnapshotWAL() {}

func (f *FileMigrationLeaseWALStore) VerifyNoOpPersisted(ctx context.Context) (bool, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return false, err
		}
	}
	if f == nil || f.dir == "" {
		return true, nil
	}
	cur, err := os.Stat(filepath.Join(f.dir, migrationlease.WALFileName))
	if err != nil {
		f.lastStat.Store(nil)
		if errors.Is(err, os.ErrNotExist) {
			f.dirCreated.Store(false)
			return false, nil
		}
		return false, err
	}
	if !cur.Mode().IsRegular() {
		f.lastStat.Store(nil)
		return false, errors.New("migration lease wal path is not a regular file")
	}
	cached := f.lastStat.Load()
	if cached == nil ||
		cur.Size() <= 0 ||
		!os.SameFile(cached.info, cur) ||
		cur.Size() != cached.size ||
		!cur.ModTime().Equal(cached.modTime) {
		f.lastStat.Store(nil)
		return false, nil
	}
	return true, nil
}

func NewFileMigrationLeaseWALStore(dir string) *FileMigrationLeaseWALStore {
	return &FileMigrationLeaseWALStore{dir: dir}
}

func (f *FileMigrationLeaseWALStore) Load(_ context.Context) (MigrationLeaseWALSnapshot, error) {
	if f == nil || f.dir == "" {
		return MigrationLeaseWALSnapshot{}, nil
	}
	f.dirCreated.Store(false)
	f.lastStat.Store(nil)
	file, err := os.Open(filepath.Join(f.dir, migrationlease.WALFileName)) //nolint:gosec // state dir configured by operator
	if errors.Is(err, os.ErrNotExist) {
		return MigrationLeaseWALSnapshot{}, nil
	}
	if err != nil {
		return MigrationLeaseWALSnapshot{}, err
	}
	defer func() { _ = file.Close() }()
	st, err := file.Stat()
	if err != nil {
		return MigrationLeaseWALSnapshot{}, err
	}
	raw, err := io.ReadAll(file)
	if err != nil {
		return MigrationLeaseWALSnapshot{}, err
	}
	var snap MigrationLeaseWALSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return MigrationLeaseWALSnapshot{}, err
	}
	if err := migrationlease.ValidateWALSnapshot(snap); err != nil {
		return MigrationLeaseWALSnapshot{}, err
	}
	if st.Mode().IsRegular() && st.Size() > 0 && int64(len(raw)) == st.Size() {
		f.lastStat.Store(&walFileFingerprint{
			info:    st,
			size:    st.Size(),
			modTime: st.ModTime(),
		})
	}
	return snap, nil
}

func (f *FileMigrationLeaseWALStore) Save(_ context.Context, snap MigrationLeaseWALSnapshot) error {
	if f == nil || f.dir == "" {
		return nil
	}
	f.lastStat.Store(nil)
	if !f.dirCreated.Load() {
		if err := os.MkdirAll(f.dir, 0o700); err != nil {
			return err
		}
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	target := filepath.Join(f.dir, migrationlease.WALFileName)
	tmp := target + ".tmp"
	file, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // state dir path
	if err != nil && f.dirCreated.Load() && errors.Is(err, os.ErrNotExist) {
		f.dirCreated.Store(false)
		if mkErr := os.MkdirAll(f.dir, 0o700); mkErr != nil {
			return mkErr
		}
		file, err = os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // state dir path
	}
	if err != nil {
		f.dirCreated.Store(false)
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(tmp)
		return err
	}
	st, statErr := file.Stat()
	if err := file.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		f.dirCreated.Store(false)
		_ = os.Remove(tmp)
		return err
	}
	f.dirCreated.Store(true)
	if statErr == nil && st.Mode().IsRegular() && st.Size() == int64(len(data)) && st.Size() > 0 {
		f.lastStat.Store(&walFileFingerprint{
			info:    st,
			size:    st.Size(),
			modTime: st.ModTime(),
		})
	} else {
		f.lastStat.Store(nil)
	}
	return nil
}

type MigrationLeaseStore struct {
	*migrationlease.Store
}

func NewMigrationLeaseStore() *MigrationLeaseStore {
	return &MigrationLeaseStore{Store: migrationlease.NewStore("node")}
}

func (s *MigrationLeaseStore) LoadFromDir(dir string) error {
	if dir == "" {
		return nil
	}
	return s.LoadFromStore(context.Background(), NewFileMigrationLeaseWALStore(dir))
}

type SourceVolumeSealReport struct {
	VolumeTreeDigest string
	ReadOnlySealed   bool
	AllVolumesUnmod  bool
	SealedBootEpoch  string
	IdentityMismatch bool
	PostCutoverMod   bool
	ErrorCode        string
	ErrorMessage     string
}

type SourceVolumeSealer interface {
	AcquireSeal(ctx context.Context, req *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error)
	VerifyDigest(ctx context.Context, req *tunnelv1.VerifySourceVolumeSeal) (SourceVolumeSealReport, error)
	ReleaseSeal(ctx context.Context, req *tunnelv1.VerifySourceVolumeSeal) error
}

func (a *Agent) SetMigrationHandlers(prober StorageSealProber, sealer SourceVolumeSealer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sealProber = prober
	a.volumeSealer = sealer
}

func (a *Agent) ensureMigrationLeases() *MigrationLeaseStore {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.migrationLeases == nil {
		a.migrationLeases = NewMigrationLeaseStore()
	}
	return a.migrationLeases
}

func (a *Agent) handleSyncMigrationLease(ctx context.Context, msg *tunnelv1.SyncMigrationLease) {
	if msg == nil {
		return
	}
	_ = a.sendWithErr(ctx, migrationlease.HandleSync(ctx, a.ensureMigrationLeases().Store, msg))
}

func (a *Agent) handleProbeInstanceStorageSeal(ctx context.Context, req *tunnelv1.ProbeInstanceStorageSealRequest) {
	if req == nil {
		return
	}
	a.mu.Lock()
	prober := a.sealProber
	a.mu.Unlock()
	_ = a.sendWithErr(ctx, migrationlease.HandleProbe(ctx, prober, "local_digest_readonly", req))
}

func (a *Agent) handleVerifySourceVolumeSeal(ctx context.Context, req *tunnelv1.VerifySourceVolumeSeal) {
	if req == nil {
		return
	}
	a.mu.Lock()
	sealer := a.volumeSealer
	a.mu.Unlock()
	msg := migrationlease.HandleVerifySeal(a.ensureMigrationLeases().Store, req, sealer != nil, func(_ MigrationLeaseRecord, out *tunnelv1.OperationResult) {
		switch req.GetAction() {
		case tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_ACQUIRE:
			rep, err := sealer.AcquireSeal(ctx, req)
			applySealReport(out, rep, err)
		case tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_VERIFY_DIGEST:
			rep, err := sealer.VerifyDigest(ctx, req)
			applySealReport(out, rep, err)
			if out.Ok && req.GetExpectedVolumeDigest() != "" && rep.VolumeTreeDigest != req.GetExpectedVolumeDigest() {
				out.Ok = false
				out.ErrorCode = "SOURCE_VOLUME_MODIFIED_POST_CUTOVER"
				out.Message = "source volume digest diverged from sealed baseline"
			}
		case tunnelv1.SourceSealAction_SOURCE_SEAL_ACTION_RELEASE:
			if err := sealer.ReleaseSeal(ctx, req); err != nil {
				out.Ok = false
				out.ErrorCode = "SOURCE_SEAL_RELEASE_FAILED"
				out.Message = err.Error()
			} else {
				out.Ok = true
			}
		default:
			out.Ok = false
			out.ErrorCode = "INVALID_SOURCE_SEAL_ACTION"
			out.Message = "unsupported source seal action"
		}
	})
	_ = a.sendWithErr(ctx, msg)
}

func applySealReport(out *tunnelv1.OperationResult, rep SourceVolumeSealReport, err error) {
	out.VolumeTreeDigest = rep.VolumeTreeDigest
	out.SourceVolumeReadOnlySealed = rep.ReadOnlySealed
	out.SealAllVolumesUnmodified = rep.AllVolumesUnmod
	out.SealedBootEpoch = rep.SealedBootEpoch
	migrationlease.ApplySealStatus(out, rep.IdentityMismatch, rep.PostCutoverMod, rep.ErrorCode, rep.ErrorMessage, err)
}
