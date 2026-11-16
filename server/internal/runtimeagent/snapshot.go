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
	PackVolumes(ctx context.Context, w io.Writer, format int) error
	UnpackVolumes(ctx context.Context, r io.Reader, format int) error
}

// SnapshotRequest 让 Runtime Agent 打包、加密并上传快照（POST /v1/snapshot，M2 S3）。URLs 是控制面签发的短时效、单对象
// 预签名 PUT 地址，按段的顺序使用；数据只从实例直接到对象存储。Key 是本快照的数据密钥（只在这次 mTLS 请求中出现）。
type SnapshotRequest struct {
	SnapshotID  string   `json:"snapshot_id"`
	Key         []byte   `json:"key"`
	SegmentSize int      `json:"segment_size"`
	URLs        []string `json:"urls"`
	// Format 为 2 时使用格式 v2（D-058）：Key 是实例的快照密钥，数据切块后写入 Packs 中预先分配的 pack，索引上传到
	// IndexURL；Previous 是同一实例前一份 v2 快照的索引（其中已有的块不再上传）。
	Format   int            `json:"format,omitempty"`
	Packs    []PackSlot     `json:"packs,omitempty"`
	PackSize int            `json:"pack_size,omitempty"`
	IndexURL string         `json:"index_url,omitempty"`
	Previous *PreviousIndex `json:"previous,omitempty"`
}

// PackSlot 是一个预先分配的 pack：名称与预签名 PUT 地址。
type PackSlot struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// PreviousIndex 是前一份 v2 快照的索引：快照 ID（索引的附加数据）与预签名 GET 地址。
type PreviousIndex struct {
	SnapshotID string `json:"snapshot_id"`
	URL        string `json:"url"`
}

// RestoreRequest 让 Runtime Agent 下载、解密并恢复快照（POST /v1/restore）。URLs 是各段的预签名 GET 地址（按顺序）。
type RestoreRequest struct {
	SnapshotID string   `json:"snapshot_id"`
	Key        []byte   `json:"key"`
	URLs       []string `json:"urls"`
	// Format 为 2 时：IndexURL 是索引的预签名 GET 地址，PackURLs 是索引引用的各 pack 的预签名 GET 地址（按名称）。
	Format   int               `json:"format,omitempty"`
	IndexURL string            `json:"index_url,omitempty"`
	PackURLs map[string]string `json:"pack_urls,omitempty"`
}

// 任务状态。
const (
	// JobRunning 表示快照或恢复仍占有实例的任务槽位。
	JobRunning = "running"
	// JobSucceeded 表示快照或恢复已完整完成。
	JobSucceeded = "succeeded"
	// JobFailed 表示任务结束但未成功，原因见 JobStatus.Error。
	JobFailed = "failed"
)

// RestoreProtocolStagedV1 is the safe restore protocol shared with og-init and the control plane.
const RestoreProtocolStagedV1 = oginit.RestoreProtocolStagedV1

// JobStatus 是快照或恢复任务的状态（GET /v1/snapshot、GET /v1/restore）。错误信息不含地址与密钥。
type JobStatus struct {
	// RestoreProtocol is set only after a staged restore finishes successfully; legacy success is insufficient.
	RestoreProtocol string `json:"restore_protocol,omitempty"`
	SnapshotID      string `json:"snapshot_id"`
	State           string `json:"state"`
	Segments        int    `json:"segments,omitempty"`
	Bytes           int64  `json:"bytes,omitempty"`
	Error           string `json:"error,omitempty"`
	// 格式 v2：本快照引用的全部 pack（不含块 ID）、新写入的 pack 与大小、索引大小与明文总大小。
	Packs        []string            `json:"packs,omitempty"`
	NewPacks     []snapshot.PackInfo `json:"new_packs,omitempty"`
	IndexBytes   int64               `json:"index_bytes,omitempty"`
	LogicalBytes int64               `json:"logical_bytes,omitempty"`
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

// SnapshotJobTimeout 是一次快照或恢复的上限（数十 GB 的工作区也应在此之内完成）。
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

// runSnapshot 停止 T3（控制面已排空）后打包、加密并按段上传。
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

// runRestore 下载、解密并恢复到（新建的）持久卷；T3 尚未启动（控制面在恢复完成后才下发配置）。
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
		return vs.UnpackVolumes(ctx, dec, snapshot.FormatV1)
	}()
	a.jobs.finish(st, func(s *JobStatus) {
		if err != nil {
			s.State, s.Error = JobFailed, err.Error()
			a.cfg.Logger.Warn("restore failed", "snapshot_id", req.SnapshotID, "error", err)
			return
		}
		s.State, s.RestoreProtocol = JobSucceeded, RestoreProtocolStagedV1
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
// 没有代理时直连。出站代理只接受 HTTP CONNECT，而 Go 对 http:// 目标默认按转发代理发送绝对 URI，因此一律自己建立
// CONNECT 隧道（https 与 http 的对象存储都经隧道）。
func (a *Agent) objectClient() *http.Client {
	a.objOnce.Do(func() {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = nil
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

// connectDialer 返回经 HTTP CONNECT 代理连接目标的拨号函数（建立隧道最多 30 秒）。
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

// egressRetryWindow 是出站代理拒绝时重试对象存储请求的总时长。经实例主动隧道出站的实例（沙箱目标，D-061）在隧道连上后
// 才收到出站策略；这之前发起的快照上传会被拒绝，重试几秒即可（策略随后由队列下发）。
var egressRetryWindow = 30 * time.Second

// retryEgress 在出站代理拒绝时按退避重试 fn，总时长不超过 egressRetryWindow；其他错误立即返回。
func retryEgress(ctx context.Context, fn func() error) error {
	deadline := time.Now().Add(egressRetryWindow)
	delay := 500 * time.Millisecond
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

// putSegment 上传一段（单对象预签名 PUT，长度已知），出站代理暂时拒绝时重试。错误中不含 URL（含签名）。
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

// getSegment 下载一段，出站代理暂时拒绝时重试。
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

// stripURL 去掉 *url.Error 中的地址（预签名 URL 带签名，不能进入日志与状态）。
func stripURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// PackVolumes 实现 VolumeStreamer：请求 og-init 打包并把分帧的流写入 w。
func (s *SocketInit) PackVolumes(ctx context.Context, w io.Writer, format int) error {
	conn, br, err := s.stream(ctx, oginit.OpPackVolumes, format)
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
func (s *SocketInit) UnpackVolumes(ctx context.Context, r io.Reader, format int) error {
	conn, br, err := s.stream(ctx, oginit.OpUnpackVolumes, format)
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

func (s *SocketInit) stream(ctx context.Context, op string, format int) (net.Conn, *bufio.Reader, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", s.Path)
	if err != nil {
		return nil, nil, fmt.Errorf("connect og-init: %w", err)
	}
	conn = closeOnCancel(ctx, conn)
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	if err := json.NewEncoder(conn).Encode(oginit.Request{Op: op, Format: format}); err != nil {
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

// validRestoreSource 校验恢复的来源：v1 要有分段地址，v2 要有索引地址。
func validRestoreSource(req RestoreRequest) bool {
	if req.Format == snapshot.FormatV2 {
		return req.IndexURL != ""
	}
	return len(req.URLs) > 0
}

// validSnapshotTarget 校验快照的上传目标：v1 要有分段地址，v2 要有 pack 与索引地址。
func validSnapshotTarget(req SnapshotRequest) bool {
	if req.Format == snapshot.FormatV2 {
		return len(req.Packs) > 0 && req.IndexURL != ""
	}
	return len(req.URLs) > 0
}

// runSnapshotV2 停止 T3 后在未压缩的 tar 流上切块、去重、加密，写入 pack 并上传索引（格式 v2，D-058）。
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
			// 前一份索引读不出来时退回全量（只影响去重，不影响正确性）。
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
		pr, pw := io.Pipe()
		packErr := make(chan error, 1)
		go func() {
			err := vs.PackVolumes(ctx, pw, snapshot.FormatV2)
			_ = pw.CloseWithError(err)
			packErr <- err
		}()
		res, err = snapshot.Backup(pr, snapshot.BackupOptions{
			Keys: keys, SnapshotID: req.SnapshotID, Previous: prev, Packs: names, PackSize: req.PackSize,
			PutPack: func(i int, data []byte) error { return a.putSegment(ctx, req.Packs[i].URL, data) },
		})
		if err != nil {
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

// fetchIndex 下载并解密一份 v2 索引。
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

// runRestoreV2 按索引顺序以范围读取各 pack、解密校验后交给 og-init 解包到（新建的）持久卷。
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
		pr, pw := io.Pipe()
		unpackErr := make(chan error, 1)
		go func() {
			err := vs.UnpackVolumes(ctx, pr, snapshot.FormatV2)
			_ = pr.CloseWithError(err)
			unpackErr <- err
		}()
		err = snapshot.Restore(pw, idx, keys, func(pack string, off, n int64) (io.ReadCloser, error) {
			u, ok := req.PackURLs[pack]
			if !ok {
				return nil, fmt.Errorf("no download address for pack %s", pack)
			}
			return a.getRange(ctx, u, off, n)
		})
		_ = pw.CloseWithError(err)
		if uerr := <-unpackErr; err == nil {
			err = uerr
		}
		return err
	}()
	a.jobs.finish(st, func(s *JobStatus) {
		if err != nil {
			s.State, s.Error = JobFailed, err.Error()
			a.cfg.Logger.Warn("restore failed", "snapshot_id", req.SnapshotID, "error", err)
			return
		}
		s.State, s.RestoreProtocol = JobSucceeded, RestoreProtocolStagedV1
		a.cfg.Logger.Info("snapshot restored", "snapshot_id", req.SnapshotID, "format", 2)
	})
}

// getRange 以 Range 读取对象的一部分（预签名 GET）。
func (a *Agent) getRange(ctx context.Context, rawURL string, off, n int64) (io.ReadCloser, error) {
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
		// 不支持 Range 的服务返回整个对象：跳过前面的部分。
		if _, err := io.CopyN(io.Discard, resp.Body, off); err != nil {
			_ = resp.Body.Close()
			return nil, err
		}
	}
	return resp.Body, nil
}
