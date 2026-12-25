package runtimeagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/opengent7/opengent/server/internal/oginit"
	"github.com/opengent7/opengent/server/internal/snapshot"
)

type VolumeStreamer interface {
	PackVolumes(ctx context.Context, w io.Writer, format int) error
	UnpackVolumes(ctx context.Context, r io.Reader, format int) error
}

type SnapshotRequest struct {
	SnapshotID  string         `json:"snapshot_id"`
	Key         []byte         `json:"key"`
	SegmentSize int            `json:"segment_size"`
	URLs        []string       `json:"urls"`
	Format      int            `json:"format,omitempty"`
	Packs       []PackSlot     `json:"packs,omitempty"`
	PackSize    int            `json:"pack_size,omitempty"`
	IndexURL    string         `json:"index_url,omitempty"`
	Previous    *PreviousIndex `json:"previous,omitempty"`
}

type PackSlot struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type PreviousIndex struct {
	SnapshotID string `json:"snapshot_id"`
	URL        string `json:"url"`
}

type RestoreRequest struct {
	SnapshotID    string            `json:"snapshot_id"`
	Key           []byte            `json:"key"`
	URLs          []string          `json:"urls"`
	Format        int               `json:"format,omitempty"`
	IndexURL      string            `json:"index_url,omitempty"`
	PackURLs      map[string]string `json:"pack_urls,omitempty"`
	CrossInstance bool              `json:"cross_instance,omitempty"`
}

const (
	JobRunning   = "running"
	JobSucceeded = "succeeded"
	JobFailed    = "failed"
)

const RestoreProtocolStagedV1 = oginit.RestoreProtocolStagedV1

type JobStatus struct {
	RestoreProtocol        string              `json:"restore_protocol,omitempty"`
	CrossInstanceSanitized bool                `json:"cross_instance_sanitized,omitempty"`
	SnapshotID             string              `json:"snapshot_id"`
	State                  string              `json:"state"`
	Segments               int                 `json:"segments,omitempty"`
	Bytes                  int64               `json:"bytes,omitempty"`
	Error                  string              `json:"error,omitempty"`
	Packs                  []string            `json:"packs,omitempty"`
	NewPacks               []snapshot.PackInfo `json:"new_packs,omitempty"`
	IndexBytes             int64               `json:"index_bytes,omitempty"`
	LogicalBytes           int64               `json:"logical_bytes,omitempty"`
}

type snapshotJobs struct {
	mu      sync.Mutex
	running bool
	last    map[string]*JobStatus
}

func (j *snapshotJobs) start(kind, id string) (*JobStatus, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.last == nil {
		j.last = map[string]*JobStatus{}
	}
	if cur := j.last[kind]; cur != nil && cur.SnapshotID == id && (cur.State == JobRunning || cur.State == JobSucceeded) {
		return nil, nil
	}
	if j.running {
		return nil, errors.New("another snapshot or restore is running")
	}
	j.running = true
	st := &JobStatus{SnapshotID: id, State: JobRunning}
	j.last[kind] = st
	return st, nil
}

func (j *snapshotJobs) finish(st *JobStatus, update func(*JobStatus)) {
	j.mu.Lock()
	defer j.mu.Unlock()
	update(st)
	j.running = false
}

func (j *snapshotJobs) status(kind string) (JobStatus, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if st := j.last[kind]; st != nil {
		return *st, true
	}
	return JobStatus{}, false
}

const SnapshotJobTimeout = 2 * time.Hour

func validKey(k []byte) bool { return len(k) == snapshot.KeySize }

func (a *Agent) startSnapshot(w http.ResponseWriter, r *http.Request) {
	var req SnapshotRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&req); err != nil || req.SnapshotID == "" || !validKey(req.Key) || !validSnapshotTarget(req) {
		http.Error(w, "invalid snapshot request", http.StatusBadRequest)
		return
	}
	vs, ok := a.cfg.Init.(VolumeStreamer)
	if !ok {
		http.Error(w, "snapshots are not supported", http.StatusNotImplemented)
		return
	}
	st, err := a.jobs.start("snapshot", req.SnapshotID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if st != nil {
		if req.Format == snapshot.FormatV2 {
			go a.runSnapshotV2(vs, req, st)
		} else {
			go a.runSnapshot(vs, req, st)
		}
	}
	w.WriteHeader(http.StatusAccepted)
}

func (a *Agent) runSnapshot(vs VolumeStreamer, req SnapshotRequest, st *JobStatus) {
	ctx, cancel := context.WithTimeout(context.Background(), SnapshotJobTimeout)
	defer cancel()
	segSize := req.SegmentSize
	if segSize <= 0 || segSize > 256<<20 {
		segSize = snapshot.DefaultSegmentSize
	}
	sw := &snapshot.SegmentWriter{Size: segSize, Max: len(req.URLs), Put: func(i int, data []byte) error {
		return a.putSegment(ctx, req.URLs[i], data)
	}}
	err := func() error {
		if _, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpStopRuntime}); err != nil {
			return fmt.Errorf("stop runtime: %w", err)
		}
		enc, err := snapshot.NewEncrypter(sw, req.Key, req.SnapshotID)
		if err != nil {
			return err
		}
		if err := vs.PackVolumes(ctx, enc, snapshot.FormatV1); err != nil {
			return err
		}
		if err := enc.Close(); err != nil {
			return err
		}
		return sw.Close()
	}()
	a.jobs.finish(st, func(s *JobStatus) {
		s.Segments, s.Bytes = sw.Count(), sw.Bytes()
		if err != nil {
			s.State, s.Error = JobFailed, err.Error()
			a.cfg.Logger.Warn("snapshot failed", "snapshot_id", req.SnapshotID, "error", err)
			return
		}
		s.State = JobSucceeded
		a.cfg.Logger.Info("snapshot uploaded", "snapshot_id", req.SnapshotID, "segments", s.Segments, "bytes", s.Bytes)
	})
}

func (a *Agent) startRestore(w http.ResponseWriter, r *http.Request) {
	var req RestoreRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&req); err != nil || req.SnapshotID == "" || !validKey(req.Key) ||
		!validRestoreSource(req) {
		http.Error(w, "invalid restore request", http.StatusBadRequest)
		return
	}
	vs, ok := a.cfg.Init.(VolumeStreamer)
	if !ok {
		http.Error(w, "snapshots are not supported", http.StatusNotImplemented)
		return
	}
	resp, err := a.cfg.Init.Do(r.Context(), oginit.Request{Op: oginit.OpStatus})
	if err != nil || resp == nil || !resp.OK {
		http.Error(w, "could not verify og-init restore support", http.StatusServiceUnavailable)
		return
	}
	if resp.Status == nil || resp.Status.RestoreProtocol != RestoreProtocolStagedV1 {
		http.Error(w, "og-init does not support safe staged restore; upgrade the runtime image", http.StatusNotImplemented)
		return
	}
	if req.CrossInstance && !resp.Status.CrossInstanceSanitize {
		http.Error(w, "og-init does not support cross-instance secret sanitization; upgrade the runtime image", http.StatusNotImplemented)
		return
	}
	st, err := a.jobs.start("restore", req.SnapshotID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if st != nil {
		if req.Format == snapshot.FormatV2 {
			go a.runRestoreV2(vs, req, st) //nolint:gosec // G118: accepted jobs outlive the HTTP request and enforce SnapshotJobTimeout.
		} else {
			go a.runRestore(vs, req, st) //nolint:gosec // G118: accepted jobs outlive the HTTP request and enforce SnapshotJobTimeout.
		}
	}
	w.WriteHeader(http.StatusAccepted)
}

func (a *Agent) runRestore(vs VolumeStreamer, req RestoreRequest, st *JobStatus) {
	ctx, cancel := context.WithTimeout(context.Background(), SnapshotJobTimeout)
	defer cancel()
	sr := &snapshot.SegmentReader{Count: len(req.URLs), Get: func(i int) (io.ReadCloser, error) {
		return a.getSegment(ctx, req.URLs[i])
	}}
	err := func() error {
		defer func() { _ = sr.Close() }()
		if _, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpStopRuntime}); err != nil {
			return fmt.Errorf("stop runtime: %w", err)
		}
		dec, err := snapshot.NewDecrypter(sr, req.Key, req.SnapshotID)
		if err != nil {
			return err
		}
		if err := vs.UnpackVolumes(ctx, dec, snapshot.FormatV1); err != nil {
			return err
		}
		if req.CrossInstance {
			if _, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpSanitizeCrossInstanceSecrets}); err != nil {
				return fmt.Errorf("sanitize cross-instance secrets: %w", err)
			}
		}
		return nil
	}()
	a.jobs.finish(st, func(s *JobStatus) {
		if err != nil {
			s.State, s.Error = JobFailed, err.Error()
			a.cfg.Logger.Warn("restore failed", "snapshot_id", req.SnapshotID, "error", err)
			return
		}
		s.State, s.RestoreProtocol = JobSucceeded, RestoreProtocolStagedV1
		s.CrossInstanceSanitized = req.CrossInstance
		a.cfg.Logger.Info("snapshot restored", "snapshot_id", req.SnapshotID)
	})
}

func (a *Agent) jobStatus(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		st, ok := a.jobs.status(kind)
		if !ok {
			http.Error(w, "no "+kind+" job", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(st)
	}
}

func (a *Agent) objectClient() *http.Client {
	a.objOnce.Do(func() {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = nil
		tr.MaxIdleConnsPerHost = 8
		proxy := a.cfg.ObjectProxy
		if proxy == "" {
			proxy = a.cfg.EgressProxy
		}
		if proxy != "" {
			if u, err := url.Parse(proxy); err == nil && u.Host != "" {
				tr.DialContext = connectDialer(u.Host)
			}
		}
		a.objHTTP = &http.Client{Transport: tr, Timeout: 30 * time.Minute}
	})
	return a.objHTTP
}

func connectDialer(proxy string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, _, addr string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		conn, err := dialViaProxy(ctx, proxy, addr)
		if err != nil {
			return nil, fmt.Errorf("egress proxy: %w", err)
		}
		return conn, nil
	}
}

var (
	egressRetryWindow       = 30 * time.Second
	egressRetryInitialDelay = 500 * time.Millisecond
)

func retryEgress(ctx context.Context, fn func() error) error {
	deadline := time.Now().Add(egressRetryWindow)
	delay := egressRetryInitialDelay
	for {
		err := fn()
		if err == nil || !errors.Is(err, errEgressRefused) || time.Now().Add(delay).After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(delay):
		}
		delay = min(delay*2, 4*time.Second)
	}
}

func (a *Agent) putSegment(ctx context.Context, rawURL string, data []byte) error {
	return retryEgress(ctx, func() error { return a.putSegmentOnce(ctx, rawURL, data) })
}

func (a *Agent) putSegmentOnce(ctx context.Context, rawURL string, data []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, rawURL, bytes.NewReader(data))
	if err != nil {
		return errors.New("invalid upload url")
	}
	req.ContentLength = int64(len(data))
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := a.objectClient().Do(req)
	if err != nil {
		return fmt.Errorf("upload: %w", stripURL(err))
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("upload: object storage returned %s", resp.Status)
	}
	return nil
}

func (a *Agent) getSegment(ctx context.Context, rawURL string) (io.ReadCloser, error) {
	var rc io.ReadCloser
	err := retryEgress(ctx, func() error {
		var err error
		rc, err = a.getSegmentOnce(ctx, rawURL)
		return err
	})
	return rc, err
}

func (a *Agent) getSegmentOnce(ctx context.Context, rawURL string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errors.New("invalid download url")
	}
	resp, err := a.objectClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("download: %w", stripURL(err))
	}
	if resp.StatusCode/100 != 2 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("download: object storage returned %s", resp.Status)
	}
	return resp.Body, nil
}

func stripURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func (s *SocketInit) PackVolumes(ctx context.Context, w io.Writer, format int) error {
	conn, br, err := s.stream(ctx, oginit.OpPackVolumes, format)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	buf := make([]byte, oginit.StreamBufferSize)
	if _, err := io.CopyBuffer(w, oginit.NewFrameReader(br), buf); err != nil {
		return err
	}
	return readResponse(br)
}

func (s *SocketInit) UnpackVolumes(ctx context.Context, r io.Reader, format int) error {
	conn, br, err := s.stream(ctx, oginit.OpUnpackVolumes, format)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	fw := oginit.NewFrameWriter(conn)
	buf := make([]byte, oginit.StreamBufferSize)
	if _, err := io.CopyBuffer(fw, r, buf); err != nil {
		return err
	}
	if err := fw.Close(); err != nil {
		return err
	}
	return readResponse(br)
}

func (s *SocketInit) stream(ctx context.Context, op string, format int) (net.Conn, *bufio.Reader, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", s.Path)
	if err != nil {
		return nil, nil, fmt.Errorf("connect og-init: %w", err)
	}
	if err := verifyInitSocketPeer(conn); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	conn = closeOnCancel(ctx, conn)
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	if err := json.NewEncoder(conn).Encode(oginit.Request{Op: op, Format: format}); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return conn, bufio.NewReaderSize(conn, oginit.StreamBufferSize), nil
}

func readResponse(br *bufio.Reader) error {
	var resp oginit.Response
	if err := json.NewDecoder(br).Decode(&resp); err != nil {
		return fmt.Errorf("read og-init response: %w", err)
	}
	if !resp.OK {
		return errors.New("og-init: " + resp.Error)
	}
	return nil
}

func validRestoreSource(req RestoreRequest) bool {
	if req.Format == snapshot.FormatV2 {
		return req.IndexURL != ""
	}
	return len(req.URLs) > 0
}

func validSnapshotTarget(req SnapshotRequest) bool {
	if req.Format == snapshot.FormatV2 {
		return len(req.Packs) > 0 && req.IndexURL != "" && req.PackSize >= 0 && req.PackSize <= snapshot.MaxPackSize
	}
	return len(req.URLs) > 0
}

func (a *Agent) runSnapshotV2(vs VolumeStreamer, req SnapshotRequest, st *JobStatus) {
	ctx, cancel := context.WithTimeout(context.Background(), SnapshotJobTimeout)
	defer cancel()
	var res *snapshot.BackupResult
	var indexBytes int64
	err := func() error {
		keys, err := snapshot.DeriveKeys(req.Key)
		if err != nil {
			return err
		}
		var prev *snapshot.Index
		if req.Previous != nil {
			if prev, err = a.fetchIndex(ctx, keys, req.Previous.URL, req.Previous.SnapshotID); err != nil {
				a.cfg.Logger.Warn("previous snapshot index unusable; taking a full snapshot", "snapshot_id", req.SnapshotID, "error", err)
				prev = nil
			}
		}
		if _, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpStopRuntime}); err != nil {
			return fmt.Errorf("stop runtime: %w", err)
		}
		names := make([]string, len(req.Packs))
		for i, p := range req.Packs {
			names[i] = p.Name
		}
		packCtx, cancelPack := context.WithCancel(ctx)
		defer cancelPack()
		pr, pw := io.Pipe()
		packErr := make(chan error, 1)
		go func() {
			err := vs.PackVolumes(packCtx, pw, snapshot.FormatV2)
			_ = pw.CloseWithError(err)
			packErr <- err
		}()
		res, err = snapshot.BackupContext(ctx, pr, snapshot.BackupOptions{
			Keys: keys, SnapshotID: req.SnapshotID, Previous: prev, Packs: names, PackSize: req.PackSize,
			PutPackContext: func(uCtx context.Context, i int, data []byte) error {
				return a.putSegment(uCtx, req.Packs[i].URL, data)
			},
			OnAbort: func(abortErr error) {
				cancelPack()
				_ = pr.CloseWithError(abortErr)
			},
		})
		if err != nil {
			cancelPack()
			_ = pr.CloseWithError(err)
			<-packErr
			return err
		}
		if err := <-packErr; err != nil {
			return err
		}
		sealed, err := keys.SealIndex(res.Index, req.SnapshotID)
		if err != nil {
			return err
		}
		indexBytes = int64(len(sealed))
		if err := a.putSegment(ctx, req.IndexURL, sealed); err != nil {
			return fmt.Errorf("upload index: %w", err)
		}
		return nil
	}()
	a.jobs.finish(st, func(s *JobStatus) {
		if err != nil {
			s.State, s.Error = JobFailed, err.Error()
			a.cfg.Logger.Warn("snapshot failed", "snapshot_id", req.SnapshotID, "error", err)
			return
		}
		s.State = JobSucceeded
		s.Packs, s.NewPacks, s.IndexBytes = res.Index.Packs(), res.NewPacks, indexBytes
		s.Bytes, s.LogicalBytes, s.Segments = res.NewBytes, res.LogicalBytes, len(res.NewPacks)
		a.cfg.Logger.Info("snapshot uploaded", "snapshot_id", req.SnapshotID, "format", 2, "new_packs", len(res.NewPacks),
			"new_bytes", res.NewBytes, "logical_bytes", res.LogicalBytes)
	})
}

func (a *Agent) fetchIndex(ctx context.Context, keys *snapshot.Keys, rawURL, snapshotID string) (*snapshot.Index, error) {
	rc, err := a.getSegment(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(io.LimitReader(rc, 256<<20))
	if err != nil {
		return nil, err
	}
	return keys.OpenIndex(data, snapshotID)
}

func (a *Agent) runRestoreV2(vs VolumeStreamer, req RestoreRequest, st *JobStatus) {
	ctx, cancel := context.WithTimeout(context.Background(), SnapshotJobTimeout)
	defer cancel()
	err := func() error {
		keys, err := snapshot.DeriveKeys(req.Key)
		if err != nil {
			return err
		}
		idx, err := a.fetchIndex(ctx, keys, req.IndexURL, req.SnapshotID)
		if err != nil {
			return fmt.Errorf("snapshot index: %w", err)
		}
		if _, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpStopRuntime}); err != nil {
			return fmt.Errorf("stop runtime: %w", err)
		}
		unpackCtx, cancelUnpack := context.WithCancel(ctx)
		defer cancelUnpack()
		pr, pw := io.Pipe()
		unpackErr := make(chan error, 1)
		go func() {
			err := vs.UnpackVolumes(unpackCtx, pr, snapshot.FormatV2)
			_ = pr.CloseWithError(err)
			unpackErr <- err
		}()
		err = snapshot.RestoreContextWithOptions(ctx, pw, idx, keys, func(fCtx context.Context, pack string, off, n int64) (io.ReadCloser, error) {
			u, ok := req.PackURLs[pack]
			if !ok {
				return nil, fmt.Errorf("no download address for pack %s", pack)
			}
			return a.getRange(fCtx, u, off, n)
		}, snapshot.RestoreOptions{
			OnAbort: func(abortErr error) {
				cancelUnpack()
				_ = pw.CloseWithError(abortErr)
			},
		})
		_ = pw.CloseWithError(err)
		if uerr := <-unpackErr; err == nil {
			err = uerr
		}
		if err != nil {
			return err
		}
		if req.CrossInstance {
			if _, err := a.cfg.Init.Do(ctx, oginit.Request{Op: oginit.OpSanitizeCrossInstanceSecrets}); err != nil {
				return fmt.Errorf("sanitize cross-instance secrets: %w", err)
			}
		}
		return nil
	}()
	a.jobs.finish(st, func(s *JobStatus) {
		if err != nil {
			s.State, s.Error = JobFailed, err.Error()
			a.cfg.Logger.Warn("restore failed", "snapshot_id", req.SnapshotID, "error", err)
			return
		}
		s.State, s.RestoreProtocol = JobSucceeded, RestoreProtocolStagedV1
		s.CrossInstanceSanitized = req.CrossInstance
		a.cfg.Logger.Info("snapshot restored", "snapshot_id", req.SnapshotID, "format", 2)
	})
}

func (a *Agent) getRange(ctx context.Context, rawURL string, off, n int64) (io.ReadCloser, error) {
	var rc io.ReadCloser
	err := retryEgress(ctx, func() error {
		var err error
		rc, err = a.getRangeOnce(ctx, rawURL, off, n)
		return err
	})
	return rc, err
}

func (a *Agent) getRangeOnce(ctx context.Context, rawURL string, off, n int64) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errors.New("invalid download url")
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+n-1))
	resp, err := a.objectClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("download: %w", stripURL(err))
	}
	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("download: object storage returned %s", resp.Status)
	}
	if resp.StatusCode == http.StatusOK {
		if _, err := io.CopyN(io.Discard, resp.Body, off); err != nil {
			_ = resp.Body.Close()
			return nil, err
		}
	}
	return resp.Body, nil
}
