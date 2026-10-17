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

// VolumeStreamer 经 og-init 停止 T3 并打包 / 恢复持久卷（*SocketInit 满足）。
type VolumeStreamer interface {
	PackVolumes(ctx context.Context, w io.Writer) error
	UnpackVolumes(ctx context.Context, r io.Reader) error
}

// SnapshotRequest 让 Runtime Agent 打包、加密并上传快照（POST /v1/snapshot，M2 S3）。URLs 是控制面签发的短时效、单对象
// 预签名 PUT 地址，按段的顺序使用；数据只从实例直接到对象存储。Key 是本快照的数据密钥（只在这次 mTLS 请求中出现）。
type SnapshotRequest struct {
	SnapshotID  string   `json:"snapshot_id"`
	Key         []byte   `json:"key"`
	SegmentSize int      `json:"segment_size"`
	URLs        []string `json:"urls"`
}

// RestoreRequest 让 Runtime Agent 下载、解密并恢复快照（POST /v1/restore）。URLs 是各段的预签名 GET 地址（按顺序）。
type RestoreRequest struct {
	SnapshotID string   `json:"snapshot_id"`
	Key        []byte   `json:"key"`
	URLs       []string `json:"urls"`
}

// 任务状态。
const (
	JobRunning   = "running"
	JobSucceeded = "succeeded"
	JobFailed    = "failed"
)

// JobStatus 是快照或恢复任务的状态（GET /v1/snapshot、GET /v1/restore）。错误信息不含地址与密钥。
type JobStatus struct {
	SnapshotID string `json:"snapshot_id"`
	State      string `json:"state"`
	Segments   int    `json:"segments,omitempty"`
	Bytes      int64  `json:"bytes,omitempty"`
	Error      string `json:"error,omitempty"`
}

// snapshotJobs 记录最近一次快照与恢复任务；同一时刻只运行一个任务。
type snapshotJobs struct {
	mu      sync.Mutex
	running bool
	last    map[string]*JobStatus // "snapshot" / "restore" → 状态
}

func (j *snapshotJobs) start(kind, id string) (*JobStatus, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.last == nil {
		j.last = map[string]*JobStatus{}
	}
	if cur := j.last[kind]; cur != nil && cur.SnapshotID == id && (cur.State == JobRunning || cur.State == JobSucceeded) {
		return nil, nil // 同一快照的重复请求：沿用已有任务（控制面重试）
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

// snapshotJobTimeout 是一次快照或恢复的上限（数十 GB 的工作区也应在此之内完成）。
const snapshotJobTimeout = 2 * time.Hour

func validKey(k []byte) bool { return len(k) == snapshot.KeySize }

func (a *Agent) startSnapshot(w http.ResponseWriter, r *http.Request) {
	var req SnapshotRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&req); err != nil || req.SnapshotID == "" || !validKey(req.Key) || len(req.URLs) == 0 {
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
		go a.runSnapshot(vs, req, st)
	}
	w.WriteHeader(http.StatusAccepted)
}

// runSnapshot 停止 T3（控制面已排空）后打包、加密并按段上传。
func (a *Agent) runSnapshot(vs VolumeStreamer, req SnapshotRequest, st *JobStatus) {
	ctx, cancel := context.WithTimeout(context.Background(), snapshotJobTimeout)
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
		if err := vs.PackVolumes(ctx, enc); err != nil {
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
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&req); err != nil || req.SnapshotID == "" || !validKey(req.Key) || len(req.URLs) == 0 {
		http.Error(w, "invalid restore request", http.StatusBadRequest)
		return
	}
	vs, ok := a.cfg.Init.(VolumeStreamer)
	if !ok {
		http.Error(w, "snapshots are not supported", http.StatusNotImplemented)
		return
	}
	st, err := a.jobs.start("restore", req.SnapshotID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if st != nil {
		go a.runRestore(vs, req, st)
	}
	w.WriteHeader(http.StatusAccepted)
}

// runRestore 下载、解密并恢复到（新建的）持久卷；T3 尚未启动（控制面在恢复完成后才下发配置）。
func (a *Agent) runRestore(vs VolumeStreamer, req RestoreRequest, st *JobStatus) {
	ctx, cancel := context.WithTimeout(context.Background(), snapshotJobTimeout)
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
		return vs.UnpackVolumes(ctx, dec)
	}()
	a.jobs.finish(st, func(s *JobStatus) {
		if err != nil {
			s.State, s.Error = JobFailed, err.Error()
			a.cfg.Logger.Warn("restore failed", "snapshot_id", req.SnapshotID, "error", err)
			return
		}
		s.State = JobSucceeded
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

// objectClient 访问对象存储的预签名地址：实例出站经出站代理（OPENGENT_EGRESS_PROXY，Docker 与 K8s 目标都会注入），
// 没有代理时直连。
func (a *Agent) objectClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	if a.cfg.EgressProxy != "" {
		if u, err := url.Parse(a.cfg.EgressProxy); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	return &http.Client{Transport: tr, Timeout: 30 * time.Minute}
}

// putSegment 上传一段（单对象预签名 PUT，长度已知）。错误中不含 URL（含签名）。
func (a *Agent) putSegment(ctx context.Context, rawURL string, data []byte) error {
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

// stripURL 去掉 *url.Error 中的地址（预签名 URL 带签名，不能进入日志与状态）。
func stripURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// PackVolumes 实现 VolumeStreamer：请求 og-init 打包并把分帧的流写入 w。
func (s *SocketInit) PackVolumes(ctx context.Context, w io.Writer) error {
	conn, br, err := s.stream(ctx, oginit.OpPackVolumes)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.Copy(w, &oginit.FrameReader{R: br}); err != nil {
		return err
	}
	return readResponse(br)
}

// UnpackVolumes 实现 VolumeStreamer：把 r 以分帧的流交给 og-init 解包。
func (s *SocketInit) UnpackVolumes(ctx context.Context, r io.Reader) error {
	conn, br, err := s.stream(ctx, oginit.OpUnpackVolumes)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	fw := oginit.FrameWriter{W: conn}
	if _, err := io.Copy(fw, r); err != nil {
		return err
	}
	if err := fw.Close(); err != nil {
		return err
	}
	return readResponse(br)
}

func (s *SocketInit) stream(ctx context.Context, op string) (net.Conn, *bufio.Reader, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", s.Path)
	if err != nil {
		return nil, nil, fmt.Errorf("connect og-init: %w", err)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	if err := json.NewEncoder(conn).Encode(oginit.Request{Op: op}); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return conn, bufio.NewReader(conn), nil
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
