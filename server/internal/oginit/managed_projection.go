package oginit

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
)

func ManagedProjectionRequiresRestart(next, previous *domain.ManagedProjection) bool {
	if next == nil || previous == nil {
		return next != previous
	}
	if next.RunOpID != previous.RunOpID || next.PolicyGeneration != previous.PolicyGeneration ||
		next.CapabilityRevision != previous.CapabilityRevision || !reflect.DeepEqual(next.MCP, previous.MCP) ||
		!slices.Equal(next.MCPLimitations, previous.MCPLimitations) {
		return true
	}
	want := make(map[domain.ProviderBinding]domain.ProjectedProvider, len(next.Providers))
	for _, provider := range next.Providers {
		want[provider.ProviderBinding] = provider
	}
	for _, provider := range previous.Providers {
		updated, ok := want[provider.ProviderBinding]
		if !ok {
			return true
		}
		for _, model := range provider.Models {
			if !slices.ContainsFunc(updated.Models, func(m domain.ProjectedModel) bool { return m.Slug == model.Slug }) {
				return true
			}
		}
		for _, env := range provider.Environment {
			if !strings.HasSuffix(env.Name, "_MODEL") && !slices.Contains(updated.Environment, env) {
				return true
			}
		}
	}
	return false
}

func managedProjectionPath(path string) string {
	if path == "" {
		return domain.ManagedProjectionPath
	}
	return path
}

func validateManagedProjectionDirectory(path string) error {
	dir := filepath.Dir(path)
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("stat managed projection directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("managed projection directory must not be a symlink")
	}
	if !info.IsDir() {
		return errors.New("managed projection parent is not a directory")
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Geteuid() {
		return errors.New("managed projection directory has an unexpected owner")
	}
	if info.Mode().Perm()&0o022 != 0 {
		return errors.New("managed projection directory is writable by group or other users")
	}
	return nil
}

func writeManagedProjectionFile(path string, projection *domain.ManagedProjection) error {
	path = managedProjectionPath(path)
	if err := domain.ValidateManagedProjection(projection); err != nil {
		return err
	}
	digest, err := domain.ManagedProjectionDigest(projection)
	if err != nil {
		return err
	}
	if projection.NormalizedDigest != digest {
		return errors.New("managed projection digest does not match its contents")
	}
	return writeProjectionRecord(path, projection)
}

func writeProjectionRecord(path string, value any) error {
	if err := validateManagedProjectionDirectory(path); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("managed projection target must not be a symlink")
		}
		if !info.Mode().IsRegular() {
			return errors.New("managed projection target must be a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat managed projection target: %w", err)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("marshal managed projection: %w", err)
	}
	if len(raw) >= maxProjectionBytes {
		return errors.New("managed projection exceeds size limit")
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".t3code-projection-*.tmp")
	if err != nil {
		return fmt.Errorf("create managed projection temporary file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if err := tmp.Chmod(0o644); err != nil { //nolint:gosec // T3 reads non-secret projection data owned by the supervisor.
		cleanup()
		return fmt.Errorf("chmod managed projection temporary file: %w", err)
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		cleanup()
		return fmt.Errorf("write managed projection temporary file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync managed projection temporary file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close managed projection temporary file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("install managed projection: %w", err)
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Sync()
}

func readProjectionRecord(path string) ([]byte, error) {
	path = managedProjectionPath(path)
	if err := validateManagedProjectionDirectory(path); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || info.Size() > maxProjectionBytes {
		return nil, errors.New("unsafe managed projection file")
	}
	raw, err := os.ReadFile(path) //nolint:gosec // Supervisor-owned file in a protected directory.
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func loadManagedProjectionFile(path string) (*domain.ManagedProjection, error) {
	raw, err := readProjectionRecord(path)
	if err != nil {
		return nil, err
	}
	var projection domain.ManagedProjection
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&projection) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid managed projection file")
	}
	if err := domain.ValidateManagedProjection(&projection); err != nil {
		return nil, err
	}
	digest, err := domain.ManagedProjectionDigest(&projection)
	if err != nil {
		return nil, err
	}
	if projection.NormalizedDigest != digest {
		return nil, errors.New("managed projection digest does not match its contents")
	}
	return &projection, nil
}

func stageManagedPolicy(path string, raw []byte) (func(), error) {
	previous, previousErr := os.ReadFile(path) //nolint:gosec // path is supervisor-owned configuration
	if err := writeManagedPolicyFile(path, raw); err != nil {
		return nil, err
	}
	return func() {
		if previousErr == nil {
			_ = writeManagedPolicyFile(path, previous)
		} else {
			_ = os.Remove(path)
		}
	}, nil
}

const (
	maxProjectionBytes        = 1 << 20
	managedProjectionEndpoint = "/api/opengent/managed-projection"
)

var errProjectionUnconfirmed = errors.New("managed projection load not confirmed by T3")

type projectionReader interface {
	readManagedProjection(context.Context, *domain.ManagedProjection) (*domain.PolicyReceipt, error)
}

func (a *AgentExec) readManagedProjection(ctx context.Context, expected *domain.ManagedProjection) (*domain.PolicyReceipt, error) {
	port := cmp.Or(a.Port, 3773)
	client := a.projectionHTTPClient()
	for attempt := 0; attempt < 2; attempt++ {
		boot, token, err := a.projectionSessionToken(ctx, attempt > 0)
		if err != nil || token == "" {
			return nil, errProjectionUnconfirmed
		}
		receipt, statusCode, err := fetchManagedProjectionWithClient(ctx, client, port, token, expected)
		if err == nil {
			return receipt, nil
		}
		if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
			a.invalidateProjectionSessionToken(boot, token)
			if attempt == 0 {
				continue
			}
		}
		return nil, errProjectionUnconfirmed
	}
	return nil, errProjectionUnconfirmed
}

func fetchManagedProjection(ctx context.Context, port int, token string, expected *domain.ManagedProjection) (*domain.PolicyReceipt, error) {
	receipt, _, err := fetchManagedProjectionWithClient(ctx, NewT3LoopbackClient(10*time.Second), port, token, expected)
	return receipt, err
}

func fetchManagedProjectionWithClient(ctx context.Context, client *http.Client, port int, token string, expected *domain.ManagedProjection) (*domain.PolicyReceipt, int, error) {
	endpoint := fmt.Sprintf("http://127.0.0.1:%d%s", port, managedProjectionEndpoint)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, errProjectionUnconfirmed
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, errProjectionUnconfirmed
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return nil, resp.StatusCode, errProjectionUnconfirmed
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2*maxProjectionBytes+1))
	if err != nil || len(raw) > 2*maxProjectionBytes {
		return nil, resp.StatusCode, errProjectionUnconfirmed
	}
	var ack struct {
		Projection *domain.ManagedProjection
		Receipt    *domain.PolicyReceipt
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&ack) != nil || dec.Decode(new(any)) != io.EOF || ack.Projection == nil || ack.Receipt == nil || ack.Receipt.BootEpoch != "" {
		return nil, resp.StatusCode, errProjectionUnconfirmed
	}
	got, err := json.Marshal(ack.Projection)
	want, _ := json.Marshal(expected)
	if err != nil || !bytes.Equal(got, want) || !projectionMatches(ack.Receipt, expected) {
		return nil, resp.StatusCode, errProjectionUnconfirmed
	}
	return ack.Receipt, resp.StatusCode, nil
}

func projectionMatches(r *domain.PolicyReceipt, p *domain.ManagedProjection) bool {
	return r != nil && p != nil && r.Loaded && !r.Retryable && len(r.Failures) == 0 &&
		r.ProjectionVersion == p.Version && r.RunOpID == p.RunOpID && r.ConfigSeq == p.ConfigSeq &&
		r.PolicyGeneration == p.PolicyGeneration && r.CapabilityRevision == p.CapabilityRevision &&
		r.NormalizedDigest == p.NormalizedDigest && slices.Equal(r.MCPLimitations, p.MCPLimitations)
}

type projectionObservation struct {
	receipt       *domain.PolicyReceipt
	processBootID int64
	restarts      int
}

func (s *Server) observeProjection(ctx context.Context, p *domain.ManagedProjection) (*projectionObservation, error) {
	if p == nil {
		return nil, nil
	}
	reader, ok := s.Agent.(projectionReader)
	if !ok {
		return nil, errProjectionUnconfirmed
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	pollDelay := 15 * time.Millisecond
	for !s.Runtime.Status().RuntimeRunning || !s.isRuntimeReady(ctx) {
		timer := time.NewTimer(pollDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, errProjectionUnconfirmed
		case <-timer.C:
		}
		pollDelay = min(pollDelay*2, 150*time.Millisecond)
	}
	before := s.Runtime.Status()
	receipt, err := reader.readManagedProjection(ctx, p)
	after := s.Runtime.Status()
	if err != nil || !projectionMatches(receipt, p) || receipt.BootEpoch != "" || !before.RuntimeRunning || !after.RuntimeRunning || before.CurrentProcessBootID != after.CurrentProcessBootID || before.Restarts != after.Restarts {
		return nil, errProjectionUnconfirmed
	}
	receipt.BootEpoch = s.bootEpoch()
	return &projectionObservation{receipt: receipt, processBootID: after.CurrentProcessBootID, restarts: after.Restarts}, nil
}

func pendingProjection(p *domain.ManagedProjection, bootEpoch, reason string) *domain.PolicyReceipt {
	return &domain.PolicyReceipt{
		ProjectionVersion: p.Version, RunOpID: p.RunOpID, BootEpoch: bootEpoch, ConfigSeq: p.ConfigSeq,
		PolicyGeneration: p.PolicyGeneration, CapabilityRevision: p.CapabilityRevision, NormalizedDigest: p.NormalizedDigest,
		MCPLimitations: slices.Clone(p.MCPLimitations), Failures: []string{reason}, Retryable: true,
	}
}
