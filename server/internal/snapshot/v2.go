package snapshot

import (
	"bytes"
	"cmp"
	"context"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"math"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/klauspost/compress/zstd"
)

const (
	FormatV1                    = 1
	FormatV2                    = 2
	DefaultPackSize             = 64 << 20
	MaxPackSize                 = 128 << 20
	idSize                      = 32
	nonceSize                   = 12
	indexMagic                  = "OGIDX2\n"
	maxPipelineWorkers          = 4
	maxRestoreFetchWorkers      = 8
	maxBackupSealInFlight       = 32 << 20
	maxBackupPackInFlight       = 128 << 20
	maxRestoreInFlightBytes     = 48 << 20
	restoreWindowChunks         = 256
	maxRestoreCoalesceGap       = 512 << 10
	maxRestoreCoalesceSpanBytes = MaxPackSize
	maxRestoreCacheBytes        = 32 << 20
	maxRestoreCacheEntryBytes   = ChunkMax + ChunkMax/8 + 1024
)

var (
	ErrChunkCorrupt           = errors.New("snapshot: chunk is corrupt or was tampered with")
	ErrIndexCorrupt           = errors.New("snapshot: index is corrupt or was tampered with")
	ErrPackExhausted          = errors.New("snapshot: more packs than upload slots")
	ErrPackSizeTooLarge       = errors.New("snapshot: pack size exceeds maximum")
	backupPackBudgetBytes     = int64(maxBackupPackInFlight)
	restoreCacheBudgetBytes   = int64(maxRestoreCacheBytes)
	restoreCacheMaxEntryBytes = int64(maxRestoreCacheEntryBytes)
)

type Keys struct {
	id, chunk, index []byte
	chunkAEAD        cipher.AEAD
	indexAEAD        cipher.AEAD
}

func DeriveKeys(instanceKey []byte) (*Keys, error) {
	if len(instanceKey) != KeySize {
		return nil, fmt.Errorf("snapshot: key must be %d bytes", KeySize)
	}
	derive := func(info string) ([]byte, error) {
		return hkdf.Key(sha256.New, instanceKey, nil, "opengent-snapshot-v2/"+info, KeySize)
	}
	k := &Keys{}
	var err error
	if k.id, err = derive("chunk-id"); err != nil {
		return nil, err
	}
	if k.chunk, err = derive("chunk"); err != nil {
		return nil, err
	}
	if k.index, err = derive("index"); err != nil {
		return nil, err
	}
	if k.chunkAEAD, err = newAEAD(k.chunk); err != nil {
		return nil, err
	}
	if k.indexAEAD, err = newAEAD(k.index); err != nil {
		return nil, err
	}
	return k, nil
}

func chunkIDWith(h hash.Hash, plain []byte) [idSize]byte {
	h.Reset()
	_, _ = h.Write(plain)
	var id [idSize]byte
	h.Sum(id[:0])
	return id
}

func (k *Keys) ChunkID(plain []byte) [idSize]byte {
	return chunkIDWith(hmac.New(sha256.New, k.id), plain)
}

var (
	chunkEncoder, _ = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(min(maxPipelineWorkers, max(1, runtime.GOMAXPROCS(0)))))
	chunkDecoder, _ = zstd.NewReader(nil, zstd.WithDecoderMaxWindow(maxDecoderWindow), zstd.WithDecoderConcurrency(min(maxPipelineWorkers, max(1, runtime.GOMAXPROCS(0)))))
	v2EncoderPool   sync.Pool
	v2DecoderPool   sync.Pool
)

func acquireV2Encoder() (*zstd.Encoder, error) {
	if v := v2EncoderPool.Get(); v != nil {
		return v.(*zstd.Encoder), nil
	}
	return zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
}

func releaseV2Encoder(enc *zstd.Encoder) {
	if enc != nil {
		v2EncoderPool.Put(enc)
	}
}

func acquireV2Decoder() (*zstd.Decoder, error) {
	if v := v2DecoderPool.Get(); v != nil {
		return v.(*zstd.Decoder), nil
	}
	return zstd.NewReader(nil, zstd.WithDecoderMaxWindow(maxDecoderWindow), zstd.WithDecoderConcurrency(1))
}

func releaseV2Decoder(dec *zstd.Decoder) {
	if dec != nil {
		v2DecoderPool.Put(dec)
	}
}

func (k *Keys) sealChunkWith(enc *zstd.Encoder, compBuf []byte, id [idSize]byte, plain []byte) ([]byte, []byte, error) {
	comp := enc.EncodeAll(plain, compBuf[:0])
	nonce := make([]byte, nonceSize, nonceSize+len(comp)+tagSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, comp, err
	}
	blob := k.chunkAEAD.Seal(nonce, nonce, comp, id[:])
	return blob, comp, nil
}

func (k *Keys) SealChunk(id [idSize]byte, plain []byte) ([]byte, error) {
	blob, _, err := k.sealChunkWith(chunkEncoder, nil, id, plain)
	return blob, err
}

func (k *Keys) openChunkWith(dec *zstd.Decoder, h hash.Hash, decBuf []byte, id [idSize]byte, blob []byte, plainLen int, plainDst []byte) ([]byte, []byte, error) {
	if len(blob) < nonceSize+tagSize {
		return nil, decBuf, ErrChunkCorrupt
	}
	compressed, err := k.chunkAEAD.Open(decBuf[:0], blob[:nonceSize], blob[nonceSize:], id[:])
	if err != nil {
		return nil, decBuf, ErrChunkCorrupt
	}
	if cap(plainDst) < plainLen {
		plainDst = make([]byte, 0, plainLen)
	}
	plain, err := dec.DecodeAll(compressed, plainDst[:0])
	if err != nil || len(plain) != plainLen {
		return nil, compressed, ErrChunkCorrupt
	}
	if chunkIDWith(h, plain) != id {
		return nil, compressed, ErrChunkCorrupt
	}
	return plain, compressed, nil
}

func (k *Keys) OpenChunk(id [idSize]byte, blob []byte, plainLen int) ([]byte, error) {
	plain, _, err := k.openChunkWith(chunkDecoder, hmac.New(sha256.New, k.id), nil, id, blob, plainLen, make([]byte, 0, plainLen))
	return plain, err
}

type IndexEntry struct {
	ID          [idSize]byte
	Pack        string
	Offset      uint64
	Length      uint32
	PlainLength uint32
}

type Index struct {
	Entries []IndexEntry
}

func (x *Index) Packs() []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range x.Entries {
		if !seen[e.Pack] {
			seen[e.Pack] = true
			out = append(out, e.Pack)
		}
	}
	return out
}

func indexAAD(snapshotID string) []byte { return []byte("opengent-snapshot-v2-index/" + snapshotID) }

func (k *Keys) SealIndex(x *Index, snapshotID string) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(indexMagic)
	packs := x.Packs()
	pos := make(map[string]uint32, len(packs))
	_ = binary.Write(&b, binary.BigEndian, uint32(len(packs))) //nolint:gosec // pack 数量有上限
	for i, p := range packs {
		pos[p] = uint32(i)                                     //nolint:gosec // 同上
		_ = binary.Write(&b, binary.BigEndian, uint16(len(p))) //nolint:gosec // pack 名很短
		b.WriteString(p)
	}
	_ = binary.Write(&b, binary.BigEndian, uint64(len(x.Entries)))
	for _, e := range x.Entries {
		b.Write(e.ID[:])
		_ = binary.Write(&b, binary.BigEndian, pos[e.Pack])
		_ = binary.Write(&b, binary.BigEndian, e.Offset)
		_ = binary.Write(&b, binary.BigEndian, e.Length)
		_ = binary.Write(&b, binary.BigEndian, e.PlainLength)
	}
	nonce := make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return k.indexAEAD.Seal(nonce, nonce, chunkEncoder.EncodeAll(b.Bytes(), nil), indexAAD(snapshotID)), nil
}

func (k *Keys) OpenIndex(data []byte, snapshotID string) (*Index, error) {
	if len(data) < nonceSize+tagSize {
		return nil, ErrIndexCorrupt
	}
	compressed, err := k.indexAEAD.Open(nil, data[:nonceSize], data[nonceSize:], indexAAD(snapshotID))
	if err != nil {
		return nil, ErrIndexCorrupt
	}
	raw, err := chunkDecoder.DecodeAll(compressed, nil)
	if err != nil || !bytes.HasPrefix(raw, []byte(indexMagic)) {
		return nil, ErrIndexCorrupt
	}
	r := bytes.NewReader(raw[len(indexMagic):])
	var nPacks uint32
	if err := binary.Read(r, binary.BigEndian, &nPacks); err != nil || int(nPacks) > r.Len() {
		return nil, ErrIndexCorrupt
	}
	packs := make([]string, nPacks)
	for i := range packs {
		var l uint16
		if err := binary.Read(r, binary.BigEndian, &l); err != nil || int(l) > r.Len() {
			return nil, ErrIndexCorrupt
		}
		name := make([]byte, l)
		if _, err := io.ReadFull(r, name); err != nil {
			return nil, ErrIndexCorrupt
		}
		packs[i] = string(name)
	}
	var n uint64
	if err := binary.Read(r, binary.BigEndian, &n); err != nil || n > uint64(r.Len())/(idSize+20) { //nolint:gosec // Len 非负
		return nil, ErrIndexCorrupt
	}
	x := &Index{Entries: make([]IndexEntry, n)}
	for i := range x.Entries {
		e := &x.Entries[i]
		var p uint32
		if _, err := io.ReadFull(r, e.ID[:]); err != nil {
			return nil, ErrIndexCorrupt
		}
		for _, v := range []any{&p, &e.Offset, &e.Length, &e.PlainLength} {
			if err := binary.Read(r, binary.BigEndian, v); err != nil {
				return nil, ErrIndexCorrupt
			}
		}
		if int(p) >= len(packs) || e.PlainLength > ChunkMax || e.Length > ChunkMax+ChunkMax/8+1024 {
			return nil, ErrIndexCorrupt
		}
		e.Pack = packs[p]
	}
	if r.Len() != 0 {
		return nil, ErrIndexCorrupt
	}
	return x, nil
}

type PackInfo struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

type BackupOptions struct {
	Keys           *Keys
	SnapshotID     string
	Previous       *Index
	Packs          []string
	PutPack        func(i int, data []byte) error
	PutPackContext func(ctx context.Context, i int, data []byte) error
	OnAbort        func(err error)
	PackSize       int
	Chunker        func(io.Reader) *Chunker
}

type BackupResult struct {
	Index        *Index
	NewPacks     []PackInfo
	NewBytes     int64
	LogicalBytes int64
}

type byteBudget struct {
	mu     sync.Mutex
	cond   *sync.Cond
	used   int64
	limit  int64
	closed bool
}

func newByteBudget(limit int64) *byteBudget {
	b := &byteBudget{limit: limit}
	b.cond = sync.NewCond(&b.mu)
	return b
}

func (b *byteBudget) acquire(n int64) bool {
	if n > b.limit {
		n = b.limit
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for !b.closed && b.used > 0 && b.used+n > b.limit {
		b.cond.Wait()
	}
	if b.closed {
		return false
	}
	b.used += n
	return true
}

func (b *byteBudget) release(n int64) {
	if n > b.limit {
		n = b.limit
	}
	b.mu.Lock()
	b.used -= n
	b.cond.Broadcast()
	b.mu.Unlock()
}

func (b *byteBudget) acquireHeld(held, delta int64) bool {
	if delta <= 0 {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for !b.closed && b.used > held && b.used+delta > b.limit {
		b.cond.Wait()
	}
	if b.closed {
		return false
	}
	b.used += delta
	return true
}

func (b *byteBudget) adjust(delta int64) {
	if delta == 0 {
		return
	}
	b.mu.Lock()
	b.used += delta
	if delta < 0 {
		b.cond.Broadcast()
	}
	b.mu.Unlock()
}

func (b *byteBudget) releaseExact(n int64) {
	if n <= 0 {
		return
	}
	b.mu.Lock()
	b.used -= n
	b.cond.Broadcast()
	b.mu.Unlock()
}

func (b *byteBudget) close() {
	b.mu.Lock()
	b.closed = true
	b.cond.Broadcast()
	b.mu.Unlock()
}

func nextExactPackCap(curCap, needed, packSize int) int {
	if needed <= curCap {
		return curCap
	}
	if needed > packSize {
		return needed
	}
	target := max(curCap*2, min(packSize, 4<<20))
	if target > packSize {
		target = packSize
	}
	if target < needed {
		target = needed
	}
	return target
}

func getPooledBytes(pool *sync.Pool, n int) []byte {
	if v := pool.Get(); v != nil {
		bp := v.(*[]byte)
		if cap(*bp) >= n {
			return (*bp)[:n]
		}
	}
	return make([]byte, n)
}

func putPooledBytes(pool *sync.Pool, b []byte, maxKeep int) {
	if b == nil || cap(b) > maxKeep {
		return
	}
	b = b[:0]
	pool.Put(&b)
}

type sealResult struct {
	blob []byte
	err  error
}

type sealJob struct {
	id    [idSize]byte
	plain []byte
	done  chan sealResult
}

type backupTicket struct {
	id       [idSize]byte
	plainLen int
	cost     int64
	dup      bool
	done     chan sealResult
}

type uploadJob struct {
	idx      int
	data     []byte
	reserved int64
}

func BackupContext(ctx context.Context, r io.Reader, o BackupOptions) (*BackupResult, error) {
	if o.PackSize < 0 || o.PackSize > MaxPackSize {
		return nil, ErrPackSizeTooLarge
	}
	if o.PackSize == 0 {
		o.PackSize = DefaultPackSize
	}
	newChunker := o.Chunker
	if newChunker == nil {
		newChunker = NewChunker
	}
	putPack := o.PutPackContext
	if putPack == nil {
		putPack = func(_ context.Context, i int, data []byte) error {
			return o.PutPack(i, data)
		}
	}
	var abortOnce sync.Once
	triggerAbort := func(err error) {
		abortOnce.Do(func() {
			if o.OnAbort != nil {
				o.OnAbort(err)
			}
			if pr, ok := r.(*io.PipeReader); ok {
				_ = pr.CloseWithError(err)
			}
		})
	}
	stopOuterAbort := context.AfterFunc(ctx, func() {
		triggerAbort(ctx.Err())
	})
	defer stopOuterAbort()

	known := map[[idSize]byte]IndexEntry{}
	seen := map[[idSize]byte]bool{}
	if o.Previous != nil {
		for _, e := range o.Previous.Entries {
			known[e.ID] = e
			seen[e.ID] = true
		}
	}
	res := &BackupResult{Index: &Index{}}
	idHash := hmac.New(sha256.New, o.Keys.id)
	c := newChunker(r)

	var firstPlain []byte
	var firstID [idSize]byte
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		plain, err := c.Next()
		if errors.Is(err, io.EOF) {
			return res, nil
		}
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, err
		}
		id := chunkIDWith(idHash, plain)
		if e, ok := known[id]; ok {
			res.LogicalBytes += int64(len(plain))
			res.Index.Entries = append(res.Index.Entries, e)
			continue
		}
		firstPlain = plain
		firstID = id
		break
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		errMu    sync.Mutex
		firstErr error
	)
	fail := func(err error) {
		if err == nil {
			return
		}
		isFirst := false
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
			isFirst = true
			cancel()
		}
		errMu.Unlock()
		if isFirst {
			triggerAbort(err)
		}
	}
	getErr := func() error {
		errMu.Lock()
		err := firstErr
		errMu.Unlock()
		return err
	}

	sealWorkers := min(maxPipelineWorkers, max(1, runtime.GOMAXPROCS(0)))
	packBudgetLimit := max(backupPackBudgetBytes, int64(o.PackSize))
	maxConcurrentPacks := max(1, int(packBudgetLimit/int64(o.PackSize)))
	uploadWorkers := min(maxPipelineWorkers, maxConcurrentPacks)
	if len(o.Packs) > 0 && uploadWorkers > len(o.Packs) {
		uploadWorkers = len(o.Packs)
	}
	sealWindow := sealWorkers * 2

	sealMem := newByteBudget(maxBackupSealInFlight)
	packMem := newByteBudget(packBudgetLimit)
	stopBudgets := context.AfterFunc(runCtx, func() {
		fail(runCtx.Err())
		sealMem.close()
		packMem.close()
		triggerAbort(runCtx.Err())
	})
	defer stopBudgets()

	var plainPool sync.Pool
	var packPool sync.Pool
	const maxKeepPlain = ChunkMax
	maxKeepPack := o.PackSize

	jobCh := make(chan sealJob, sealWindow)
	orderCh := make(chan backupTicket, sealWindow)
	uploadCh := make(chan uploadJob)

	var sealWG sync.WaitGroup
	for range sealWorkers {
		sealWG.Add(1)
		go func() {
			defer sealWG.Done()
			enc, err := acquireV2Encoder()
			if err != nil {
				fail(err)
				return
			}
			defer releaseV2Encoder(enc)
			var compBuf []byte
			for job := range jobCh {
				if runCtx.Err() != nil {
					putPooledBytes(&plainPool, job.plain, maxKeepPlain)
					job.done <- sealResult{err: runCtx.Err()}
					continue
				}
				var blob []byte
				blob, compBuf, err = o.Keys.sealChunkWith(enc, compBuf, job.id, job.plain)
				putPooledBytes(&plainPool, job.plain, maxKeepPlain)
				job.done <- sealResult{blob: blob, err: err}
			}
		}()
	}

	var uploadWG sync.WaitGroup
	for range uploadWorkers {
		uploadWG.Add(1)
		go func() {
			defer uploadWG.Done()
			for job := range uploadCh {
				if runCtx.Err() != nil {
					putPooledBytes(&packPool, job.data, maxKeepPack)
					packMem.releaseExact(job.reserved)
					continue
				}
				err := putPack(runCtx, job.idx, job.data)
				putPooledBytes(&packPool, job.data, maxKeepPack)
				packMem.releaseExact(job.reserved)
				if err != nil {
					fail(fmt.Errorf("upload pack %s: %w", o.Packs[job.idx], err))
				}
			}
		}()
	}

	var assemblerWG sync.WaitGroup
	assemblerWG.Add(1)
	go func() {
		defer assemblerWG.Done()
		defer close(uploadCh)
		var (
			pack         []byte
			packIdx      = -1
			packReserved int64
		)
		releaseActivePack := func() {
			if pack != nil {
				putPooledBytes(&packPool, pack, maxKeepPack)
				pack = nil
			}
			if packReserved > 0 {
				packMem.releaseExact(packReserved)
				packReserved = 0
			}
		}
		dispatchPack := func() bool {
			if packIdx < 0 || len(pack) == 0 {
				releaseActivePack()
				return true
			}
			res.NewPacks = append(res.NewPacks, PackInfo{Name: o.Packs[packIdx], Size: int64(len(pack))})
			res.NewBytes += int64(len(pack))
			select {
			case uploadCh <- uploadJob{idx: packIdx, data: pack, reserved: packReserved}:
				pack = nil
				packReserved = 0
				return true
			case <-runCtx.Done():
				releaseActivePack()
				return false
			}
		}
		ensurePackCap := func(needed int) bool {
			if pack == nil {
				if v := packPool.Get(); v != nil {
					bp := v.(*[]byte)
					buf := (*bp)[:0]
					if cap(buf) >= needed && cap(buf) <= maxKeepPack {
						reserve := int64(cap(buf))
						if !packMem.acquireHeld(0, reserve) {
							putPooledBytes(&packPool, buf, maxKeepPack)
							return false
						}
						pack = buf
						packReserved = reserve
						return true
					}
				}
				const maxPackAllocCap = MaxPackSize + (16 << 20)
				targetCap := nextExactPackCap(0, needed, o.PackSize)
				if targetCap <= 0 || targetCap > maxPackAllocCap {
					fail(ErrPackSizeTooLarge)
					return false
				}
				if !packMem.acquireHeld(0, int64(targetCap)) {
					return false
				}
				pack = make([]byte, 0, targetCap)
				actualCap := int64(cap(pack))
				packMem.adjust(actualCap - int64(targetCap))
				packReserved = actualCap
				return true
			}
			if cap(pack) >= needed {
				return true
			}
			const maxPackAllocCap = MaxPackSize + (16 << 20)
			targetCap := nextExactPackCap(cap(pack), needed, o.PackSize)
			if targetCap <= 0 || targetCap > maxPackAllocCap {
				fail(ErrPackSizeTooLarge)
				return false
			}
			oldReserved := packReserved
			if !packMem.acquireHeld(oldReserved, int64(targetCap)) {
				return false
			}
			next := make([]byte, len(pack), targetCap)
			copy(next, pack)
			pack = next
			actualCap := int64(cap(pack))
			packMem.adjust(actualCap - int64(targetCap) - oldReserved)
			packReserved = actualCap
			return true
		}
	assemble:
		for t := range orderCh {
			if runCtx.Err() != nil {
				if !t.dup {
					sealMem.release(t.cost)
				}
				break assemble
			}
			res.LogicalBytes += int64(t.plainLen)
			if t.dup {
				res.Index.Entries = append(res.Index.Entries, known[t.id])
				continue
			}
			var out sealResult
			select {
			case out = <-t.done:
			case <-runCtx.Done():
				sealMem.release(t.cost)
				break assemble
			}
			sealMem.release(t.cost)
			if out.err != nil {
				fail(out.err)
				break assemble
			}
			if packIdx < 0 || len(pack)+len(out.blob) > o.PackSize && len(pack) > 0 {
				if !dispatchPack() {
					break assemble
				}
				packIdx++
				if packIdx >= len(o.Packs) {
					fail(ErrPackExhausted)
					break assemble
				}
			}
			if !ensurePackCap(len(pack) + len(out.blob)) {
				break assemble
			}
			e := IndexEntry{
				ID: t.id, Pack: o.Packs[packIdx], Offset: uint64(len(pack)),
				Length: uint32(len(out.blob)), PlainLength: uint32(t.plainLen), //nolint:gosec // 不超过 ChunkMax 加开销
			}
			pack = append(pack, out.blob...)
			known[t.id] = e
			res.Index.Entries = append(res.Index.Entries, e)
		}
		if getErr() == nil && runCtx.Err() == nil {
			dispatchPack()
		} else {
			releaseActivePack()
		}
	}()

	enqueueChunk := func(id [idSize]byte, plain []byte) bool {
		if runCtx.Err() != nil {
			return false
		}
		if seen[id] {
			select {
			case orderCh <- backupTicket{id: id, plainLen: len(plain), dup: true}:
				return true
			case <-runCtx.Done():
				return false
			}
		}
		seen[id] = true
		cost := int64(max(len(plain), 1))
		if !sealMem.acquire(cost) {
			return false
		}
		cp := getPooledBytes(&plainPool, len(plain))
		copy(cp, plain)
		done := make(chan sealResult, 1)
		select {
		case orderCh <- backupTicket{id: id, plainLen: len(plain), cost: cost, done: done}:
		case <-runCtx.Done():
			putPooledBytes(&plainPool, cp, maxKeepPlain)
			sealMem.release(cost)
			return false
		}
		select {
		case jobCh <- sealJob{id: id, plain: cp, done: done}:
			return true
		case <-runCtx.Done():
			putPooledBytes(&plainPool, cp, maxKeepPlain)
			return false
		}
	}

	if enqueueChunk(firstID, firstPlain) {
		for runCtx.Err() == nil {
			plain, err := c.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					fail(ctxErr)
				} else if ctxErr := runCtx.Err(); ctxErr != nil {
					fail(ctxErr)
				} else {
					fail(err)
				}
				break
			}
			if !enqueueChunk(chunkIDWith(idHash, plain), plain) {
				break
			}
		}
	}

	close(jobCh)
	close(orderCh)
	sealWG.Wait()
	assemblerWG.Wait()
	uploadWG.Wait()

	if err := getErr(); err != nil {
		return nil, err
	}
	if err := runCtx.Err(); err != nil {
		return nil, err
	}
	return res, nil
}

type ContextRangeFetcher func(ctx context.Context, pack string, offset, length int64) (io.ReadCloser, error)

type RestoreOptions struct {
	OnAbort func(err error)
}

type restoreSpan struct {
	start  int
	end    int
	pack   string
	offset uint64
	length uint64
}

func buildRestoreSpans(entries []IndexEntry) []restoreSpan {
	var spans []restoreSpan
	for i := 0; i < len(entries); {
		j := i + 1
		end := entries[i].Offset + uint64(entries[i].Length)
		for j < len(entries) && entries[j].Pack == entries[i].Pack && entries[j].Offset == end {
			end += uint64(entries[j].Length)
			j++
		}
		spans = append(spans, restoreSpan{
			start:  i,
			end:    j,
			pack:   entries[i].Pack,
			offset: entries[i].Offset,
			length: end - entries[i].Offset,
		})
		i = j
	}
	return spans
}

type restoreSlot struct {
	plain []byte
	cost  int64
	ready bool
}

type decodeJob struct {
	idx   int
	entry IndexEntry
	blob  []byte
	cache *restoreCacheEntry
}

type restoreChunkKey struct {
	pack   string
	offset uint64
	length uint32
}

type restoreCache struct {
	entries   map[restoreChunkKey]*restoreCacheEntry
	liveBytes atomic.Int64
	peakBytes atomic.Int64
}

type restoreCacheEntry struct {
	done      chan struct{}
	data      []byte
	size      int64
	remaining atomic.Int64
	cache     *restoreCache
}

func (e *restoreCacheEntry) publish(data []byte) {
	e.data = data
	if e.cache != nil {
		cur := e.cache.liveBytes.Add(e.size)
		for {
			prev := e.cache.peakBytes.Load()
			if cur <= prev || e.cache.peakBytes.CompareAndSwap(prev, cur) {
				break
			}
		}
	}
	close(e.done)
}

func (e *restoreCacheEntry) release(pool *sync.Pool, maxKeep int) {
	if e.remaining.Add(-1) == 0 {
		data := e.data
		e.data = nil
		if e.cache != nil {
			e.cache.liveBytes.Add(-e.size)
		}
		if pool != nil && data != nil {
			putPooledBytes(pool, data, maxKeep)
		}
	}
}

type restoreFetchItem struct {
	idx    int
	offset uint64
	length uint32
}

type restoreFetchBatch struct {
	windowStart int
	minIdx      int
	pack        string
	offset      uint64
	length      uint64
	items       []restoreFetchItem
}

type restorePlan struct {
	fetchSpans   []restoreSpan
	cacheSpans   []restoreSpan
	fetchBatches []restoreFetchBatch
	entryCache   []*restoreCacheEntry
	cache        *restoreCache
	cacheBytes   int64
}

func restoreEntryCost(e IndexEntry) int64 {
	return max(int64(e.Length)+int64(e.PlainLength), 1)
}

func buildCoalescedFetchBatches(entries []IndexEntry, fetchSpans []restoreSpan, hasCacheSpans bool, maxGap, maxSpanBytes uint64) []restoreFetchBatch {
	if len(entries) == 0 {
		return nil
	}
	isFetched := make([]bool, len(entries))
	spanEndAt := make([]int, len(entries))
	for _, sp := range fetchSpans {
		if sp.start < len(entries) {
			spanEndAt[sp.start] = sp.end
		}
		for i := sp.start; i < sp.end; i++ {
			isFetched[i] = true
		}
	}

	windowByteLimit := int64(maxRestoreInFlightBytes)
	if hasCacheSpans {
		windowByteLimit = maxRestoreInFlightBytes / 2
	}

	var batches []restoreFetchBatch

	for wStart := 0; wStart < len(entries); {
		if end := spanEndAt[wStart]; end > wStart {
			var spanCost int64
			for i := wStart; i < end; i++ {
				spanCost += restoreEntryCost(entries[i])
			}
			if spanCost > windowByteLimit {
				items := make([]restoreFetchItem, 0, end-wStart)
				var totalLen uint64
				for i := wStart; i < end; i++ {
					items = append(items, restoreFetchItem{
						idx:    i,
						offset: entries[i].Offset,
						length: entries[i].Length,
					})
					totalLen += uint64(entries[i].Length)
				}
				batches = append(batches, restoreFetchBatch{
					windowStart: wStart,
					minIdx:      wStart,
					pack:        entries[wStart].Pack,
					offset:      entries[wStart].Offset,
					length:      totalLen,
					items:       items,
				})
				wStart = end
				continue
			}
		}

		wEnd := wStart
		var winCost int64
		for wEnd < len(entries) && wEnd-wStart < restoreWindowChunks {
			var c int64
			if isFetched[wEnd] {
				c = restoreEntryCost(entries[wEnd])
			}
			if wEnd > wStart && c > 0 && winCost+c > windowByteLimit {
				break
			}
			winCost += c
			wEnd++
		}

		byPack := map[string][]restoreFetchItem{}
		var packOrder []string
		for i := wStart; i < wEnd; i++ {
			if !isFetched[i] {
				continue
			}
			e := entries[i]
			if _, ok := byPack[e.Pack]; !ok {
				packOrder = append(packOrder, e.Pack)
			}
			byPack[e.Pack] = append(byPack[e.Pack], restoreFetchItem{
				idx:    i,
				offset: e.Offset,
				length: e.Length,
			})
		}

		var winBatches []restoreFetchBatch
		for _, pack := range packOrder {
			items := byPack[pack]
			slices.SortFunc(items, func(a, b restoreFetchItem) int {
				if c := cmp.Compare(a.offset, b.offset); c != 0 {
					return c
				}
				return cmp.Compare(a.idx, b.idx)
			})
			for i := 0; i < len(items); {
				first := items[i]
				startOff := first.offset
				endOff := first.offset + uint64(first.length)
				useful := uint64(first.length)
				minIdx := first.idx
				j := i + 1
				if endOff >= first.offset {
					for j < len(items) {
						next := items[j]
						if next.offset < endOff {
							break
						}
						gap := next.offset - endOff
						if gap > maxGap {
							break
						}
						nextEnd := next.offset + uint64(next.length)
						if nextEnd < next.offset || nextEnd < startOff {
							break
						}
						newTotal := nextEnd - startOff
						if newTotal > maxSpanBytes {
							break
						}
						newUseful := useful + uint64(next.length)
						if newUseful*2 < newTotal {
							break
						}
						endOff = nextEnd
						useful = newUseful
						if next.idx < minIdx {
							minIdx = next.idx
						}
						j++
					}
				}
				winBatches = append(winBatches, restoreFetchBatch{
					windowStart: wStart,
					minIdx:      minIdx,
					pack:        pack,
					offset:      startOff,
					length:      endOff - startOff,
					items:       items[i:j],
				})
				i = j
			}
		}
		slices.SortFunc(winBatches, func(a, b restoreFetchBatch) int {
			return cmp.Compare(a.minIdx, b.minIdx)
		})
		batches = append(batches, winBatches...)
		wStart = wEnd
	}
	return batches
}

func finishRestorePlan(entries []IndexEntry, plan *restorePlan) *restorePlan {
	plan.fetchBatches = buildCoalescedFetchBatches(
		entries,
		plan.fetchSpans,
		len(plan.cacheSpans) > 0,
		maxRestoreCoalesceGap,
		maxRestoreCoalesceSpanBytes,
	)
	return plan
}

func planRestore(entries []IndexEntry, maxBytes, maxEntryBytes int64) *restorePlan {
	if len(entries) < 2 || maxBytes <= 0 || maxEntryBytes <= 0 {
		return finishRestorePlan(entries, &restorePlan{fetchSpans: buildRestoreSpans(entries)})
	}

	counts := make(map[restoreChunkKey]int, len(entries))
	hasDup := false
	for _, e := range entries {
		if e.Length == 0 {
			continue
		}
		k := restoreChunkKey{pack: e.Pack, offset: e.Offset, length: e.Length}
		counts[k]++
		if counts[k] == 2 {
			hasDup = true
		}
	}
	if !hasDup {
		return finishRestorePlan(entries, &restorePlan{fetchSpans: buildRestoreSpans(entries)})
	}

	type chunkCandidate struct {
		key      restoreChunkKey
		count    int
		firstIdx int
		savings  int64
	}
	firstSeen := make(map[restoreChunkKey]int, len(counts))
	candidates := make([]chunkCandidate, 0, len(counts))
	for i, e := range entries {
		if e.Length == 0 || int64(e.Length) > maxEntryBytes {
			continue
		}
		k := restoreChunkKey{pack: e.Pack, offset: e.Offset, length: e.Length}
		c := counts[k]
		if c < 2 {
			continue
		}
		if _, ok := firstSeen[k]; ok {
			continue
		}
		firstSeen[k] = i
		candidates = append(candidates, chunkCandidate{
			key:      k,
			count:    c,
			firstIdx: i,
			savings:  int64(c-1) * int64(e.Length),
		})
	}
	if len(candidates) == 0 {
		return finishRestorePlan(entries, &restorePlan{fetchSpans: buildRestoreSpans(entries)})
	}

	slices.SortFunc(candidates, func(a, b chunkCandidate) int {
		if c := cmp.Compare(b.savings, a.savings); c != 0 {
			return c
		}
		if c := cmp.Compare(b.count, a.count); c != 0 {
			return c
		}
		return cmp.Compare(a.firstIdx, b.firstIdx)
	})

	admitted := make(map[restoreChunkKey]int, len(candidates))
	var admittedBytes int64
	for _, cand := range candidates {
		sz := int64(cand.key.length)
		if admittedBytes+sz > maxBytes {
			continue
		}
		admitted[cand.key] = cand.firstIdx
		admittedBytes += sz
	}
	if len(admitted) == 0 {
		return finishRestorePlan(entries, &restorePlan{fetchSpans: buildRestoreSpans(entries)})
	}

	isHit := func(idx int) (restoreChunkKey, bool) {
		e := entries[idx]
		if e.Length == 0 {
			return restoreChunkKey{}, false
		}
		k := restoreChunkKey{pack: e.Pack, offset: e.Offset, length: e.Length}
		first, ok := admitted[k]
		return k, ok && idx > first
	}

	rawSpans := buildRestoreSpans(entries)
	fetchSpans := make([]restoreSpan, 0, len(rawSpans))
	var cacheSpans []restoreSpan
	hitCounts := make(map[restoreChunkKey]int, len(admitted))

	appendCacheSpan := func(start, end int) {
		if start >= end {
			return
		}
		if n := len(cacheSpans); n > 0 && cacheSpans[n-1].end == start {
			cacheSpans[n-1].end = end
			return
		}
		cacheSpans = append(cacheSpans, restoreSpan{start: start, end: end})
	}

	for _, sp := range rawSpans {
		leadEnd := sp.start
		for leadEnd < sp.end {
			k, ok := isHit(leadEnd)
			if !ok {
				break
			}
			hitCounts[k]++
			leadEnd++
		}
		appendCacheSpan(sp.start, leadEnd)
		if leadEnd == sp.end {
			continue
		}

		trailStart := sp.end
		for trailStart > leadEnd {
			k, ok := isHit(trailStart - 1)
			if !ok {
				break
			}
			hitCounts[k]++
			trailStart--
		}

		var spanLen uint64
		for k := leadEnd; k < trailStart; k++ {
			spanLen += uint64(entries[k].Length)
		}
		fetchSpans = append(fetchSpans, restoreSpan{
			start:  leadEnd,
			end:    trailStart,
			pack:   entries[leadEnd].Pack,
			offset: entries[leadEnd].Offset,
			length: spanLen,
		})
		appendCacheSpan(trailStart, sp.end)
	}

	if len(cacheSpans) == 0 {
		return finishRestorePlan(entries, &restorePlan{fetchSpans: rawSpans})
	}

	cache := &restoreCache{
		entries: make(map[restoreChunkKey]*restoreCacheEntry, len(hitCounts)),
	}
	entryCache := make([]*restoreCacheEntry, len(entries))
	var plannedBytes int64
	for k, hits := range hitCounts {
		if hits <= 0 {
			continue
		}
		firstIdx := admitted[k]
		ce := &restoreCacheEntry{
			done:  make(chan struct{}),
			size:  int64(k.length),
			cache: cache,
		}
		ce.remaining.Store(int64(1 + hits))
		cache.entries[k] = ce
		entryCache[firstIdx] = ce
		plannedBytes += int64(k.length)
	}
	for _, sp := range cacheSpans {
		for i := sp.start; i < sp.end; i++ {
			e := entries[i]
			k := restoreChunkKey{pack: e.Pack, offset: e.Offset, length: e.Length}
			entryCache[i] = cache.entries[k]
		}
	}

	return finishRestorePlan(entries, &restorePlan{
		fetchSpans: fetchSpans,
		cacheSpans: cacheSpans,
		entryCache: entryCache,
		cache:      cache,
		cacheBytes: plannedBytes,
	})
}

func validateFetchRange(pack string, offset, length uint64) (int64, int64, error) {
	if length == 0 || offset > math.MaxInt64 || length > math.MaxInt64 || length > uint64(math.MaxInt64)-offset {
		return 0, 0, fmt.Errorf("read pack %s: invalid byte range [%d, +%d)", pack, offset, length)
	}
	return int64(offset), int64(length), nil
}

func RestoreContextWithOptions(ctx context.Context, w io.Writer, x *Index, keys *Keys, fetch ContextRangeFetcher, o RestoreOptions) error {
	entries := x.Entries
	if len(entries) == 0 {
		return nil
	}
	if len(entries) == 1 {
		var abortOnce sync.Once
		triggerAbort := func(err error) {
			abortOnce.Do(func() {
				if o.OnAbort != nil {
					o.OnAbort(err)
				}
				if pw, ok := w.(*io.PipeWriter); ok {
					_ = pw.CloseWithError(err)
				}
			})
		}
		if err := ctx.Err(); err != nil {
			triggerAbort(err)
			return err
		}
		stopAbort := context.AfterFunc(ctx, func() {
			triggerAbort(ctx.Err())
		})
		defer stopAbort()
		e := entries[0]
		off, length, err := validateFetchRange(e.Pack, e.Offset, uint64(e.Length))
		if err != nil {
			triggerAbort(err)
			return err
		}
		rc, err := fetch(ctx, e.Pack, off, length)
		if err != nil {
			rerr := fmt.Errorf("read pack %s: %w", e.Pack, err)
			triggerAbort(rerr)
			return rerr
		}
		blob := make([]byte, e.Length)
		_, rerr := io.ReadFull(rc, blob)
		_ = rc.Close()
		if rerr != nil {
			rerr = fmt.Errorf("read pack %s: %w", e.Pack, rerr)
			triggerAbort(rerr)
			return rerr
		}
		plain, err := keys.OpenChunk(e.ID, blob, int(e.PlainLength))
		if err != nil {
			triggerAbort(err)
			return err
		}
		if _, err := w.Write(plain); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return err
		}
		return nil
	}

	plan := planRestore(entries, restoreCacheBudgetBytes, restoreCacheMaxEntryBytes)
	return restoreContextWithPlan(ctx, w, entries, keys, fetch, o, plan)
}

func restoreContextWithPlan(ctx context.Context, w io.Writer, entries []IndexEntry, keys *Keys, fetch ContextRangeFetcher, o RestoreOptions, plan *restorePlan) error {
	var abortOnce sync.Once
	triggerAbort := func(err error) {
		abortOnce.Do(func() {
			if o.OnAbort != nil {
				o.OnAbort(err)
			}
			if pw, ok := w.(*io.PipeWriter); ok {
				_ = pw.CloseWithError(err)
			}
		})
	}

	batches := plan.fetchBatches
	if len(batches) == 0 && len(plan.fetchSpans) > 0 {
		batches = buildCoalescedFetchBatches(entries, plan.fetchSpans, len(plan.cacheSpans) > 0, maxRestoreCoalesceGap, maxRestoreCoalesceSpanBytes)
	}
	workers := min(maxPipelineWorkers, max(1, runtime.GOMAXPROCS(0)))
	fetchWorkers := min(maxRestoreFetchWorkers, len(batches))
	decodeWorkers := min(workers, len(entries))

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		mu            sync.Mutex
		cond          = sync.NewCond(&mu)
		ring          [restoreWindowChunks]restoreSlot
		nextToEmit    int
		inFlightBytes int64
		firstErr      error
	)
	fail := func(err error) {
		if err == nil {
			return
		}
		isFirst := false
		mu.Lock()
		if firstErr == nil {
			firstErr = err
			isFirst = true
			cancel()
			cond.Broadcast()
		}
		mu.Unlock()
		if isFirst {
			triggerAbort(err)
		}
	}
	stopAfter := context.AfterFunc(runCtx, func() {
		fail(runCtx.Err())
	})
	defer stopAfter()

	var (
		blobPool  sync.Pool
		plainPool sync.Pool
	)
	const maxKeepBlob = ChunkMax + ChunkMax/8 + 1024
	const maxKeepPlain = ChunkMax

	var (
		batchMu   sync.Mutex
		nextBatch int
	)
	takeBatch := func() (restoreFetchBatch, bool) {
		batchMu.Lock()
		defer batchMu.Unlock()
		if nextBatch >= len(batches) {
			return restoreFetchBatch{}, false
		}
		b := batches[nextBatch]
		nextBatch++
		return b, true
	}

	decodeCh := make(chan decodeJob, decodeWorkers*2)

	var fetchWG sync.WaitGroup
	for range fetchWorkers {
		fetchWG.Add(1)
		go func() {
			defer fetchWG.Done()
			for runCtx.Err() == nil {
				b, ok := takeBatch()
				if !ok {
					return
				}
				if b.windowStart > 0 {
					mu.Lock()
					for firstErr == nil && nextToEmit < b.windowStart {
						cond.Wait()
					}
					if firstErr != nil {
						mu.Unlock()
						return
					}
					mu.Unlock()
				}
				off, length, err := validateFetchRange(b.pack, b.offset, b.length)
				if err != nil {
					fail(err)
					return
				}
				rc, err := fetch(runCtx, b.pack, off, length)
				if err != nil {
					fail(fmt.Errorf("read pack %s: %w", b.pack, err))
					return
				}
				curOff := b.offset
				for _, item := range b.items {
					gap := item.offset - curOff
					if gap > 0 {
						if gap > math.MaxInt64 {
							_ = rc.Close()
							fail(fmt.Errorf("read pack %s: gap exceeds int64", b.pack))
							return
						}
						if _, err := io.CopyN(io.Discard, rc, int64(gap)); err != nil {
							_ = rc.Close()
							if errors.Is(err, io.EOF) {
								err = io.ErrUnexpectedEOF
							}
							fail(fmt.Errorf("read pack %s: %w", b.pack, err))
							return
						}
						curOff += gap
					}
					k := item.idx
					e := entries[k]
					cost := restoreEntryCost(e)
					mu.Lock()
					for firstErr == nil {
						if k-nextToEmit < restoreWindowChunks && (k == nextToEmit || inFlightBytes+cost <= maxRestoreInFlightBytes) {
							break
						}
						cond.Wait()
					}
					if firstErr != nil {
						mu.Unlock()
						_ = rc.Close()
						return
					}
					inFlightBytes += cost
					ring[k%restoreWindowChunks].cost = cost
					mu.Unlock()

					var ce *restoreCacheEntry
					if plan.entryCache != nil {
						ce = plan.entryCache[k]
					}
					blob := getPooledBytes(&blobPool, int(e.Length))
					if _, err := io.ReadFull(rc, blob); err != nil {
						putPooledBytes(&blobPool, blob, maxKeepBlob)
						_ = rc.Close()
						fail(fmt.Errorf("read pack %s: %w", e.Pack, err))
						return
					}
					curOff += uint64(e.Length)
					if ce != nil {
						ce.publish(blob)
					}
					select {
					case decodeCh <- decodeJob{idx: k, entry: e, blob: blob, cache: ce}:
					case <-runCtx.Done():
						if ce != nil {
							ce.release(&blobPool, maxKeepBlob)
						} else {
							putPooledBytes(&blobPool, blob, maxKeepBlob)
						}
						_ = rc.Close()
						return
					}
				}
				_ = rc.Close()
			}
		}()
	}

	if len(plan.cacheSpans) > 0 {
		fetchWG.Add(1)
		go func() {
			defer fetchWG.Done()
			for _, sp := range plan.cacheSpans {
				for k := sp.start; k < sp.end; k++ {
					ce := plan.entryCache[k]
					select {
					case <-ce.done:
					case <-runCtx.Done():
						return
					}
					if runCtx.Err() != nil {
						return
					}
					blob := ce.data
					e := entries[k]
					cost := restoreEntryCost(e)
					mu.Lock()
					for firstErr == nil && (k-nextToEmit >= restoreWindowChunks || (k != nextToEmit && inFlightBytes+cost > maxRestoreInFlightBytes/2)) {
						cond.Wait()
					}
					if firstErr != nil {
						mu.Unlock()
						return
					}
					inFlightBytes += cost
					ring[k%restoreWindowChunks].cost = cost
					mu.Unlock()

					select {
					case decodeCh <- decodeJob{idx: k, entry: e, blob: blob, cache: ce}:
					case <-runCtx.Done():
						ce.release(&blobPool, maxKeepBlob)
						return
					}
				}
			}
		}()
	}

	go func() {
		fetchWG.Wait()
		close(decodeCh)
	}()

	releaseJobBlob := func(job decodeJob) {
		if job.cache != nil {
			job.cache.release(&blobPool, maxKeepBlob)
		} else {
			putPooledBytes(&blobPool, job.blob, maxKeepBlob)
		}
	}

	var decodeWG sync.WaitGroup
	for range decodeWorkers {
		decodeWG.Add(1)
		go func() {
			defer decodeWG.Done()
			dec, err := acquireV2Decoder()
			if err != nil {
				fail(err)
				return
			}
			defer releaseV2Decoder(dec)
			h := hmac.New(sha256.New, keys.id)
			var decBuf []byte
			for job := range decodeCh {
				if runCtx.Err() != nil {
					releaseJobBlob(job)
					continue
				}
				plainBuf := getPooledBytes(&plainPool, int(job.entry.PlainLength))
				var plain []byte
				plain, decBuf, err = keys.openChunkWith(dec, h, decBuf, job.entry.ID, job.blob, int(job.entry.PlainLength), plainBuf[:0])
				releaseJobBlob(job)
				if err != nil {
					putPooledBytes(&plainPool, plainBuf, maxKeepPlain)
					fail(err)
					continue
				}
				mu.Lock()
				slot := &ring[job.idx%restoreWindowChunks]
				slot.plain = plain
				slot.ready = true
				cond.Broadcast()
				mu.Unlock()
			}
		}()
	}

	for k := range entries {
		mu.Lock()
		for !ring[k%restoreWindowChunks].ready && firstErr == nil {
			cond.Wait()
		}
		if firstErr != nil {
			mu.Unlock()
			break
		}
		slot := &ring[k%restoreWindowChunks]
		plain := slot.plain
		cost := slot.cost
		mu.Unlock()

		_, werr := w.Write(plain)
		putPooledBytes(&plainPool, plain, maxKeepPlain)
		if werr != nil {
			if ctxErr := runCtx.Err(); ctxErr != nil {
				fail(ctxErr)
			} else {
				fail(werr)
			}
			break
		}

		mu.Lock()
		slot = &ring[k%restoreWindowChunks]
		slot.plain = nil
		slot.cost = 0
		slot.ready = false
		inFlightBytes -= cost
		nextToEmit++
		cond.Broadcast()
		mu.Unlock()
	}

	fetchWG.Wait()
	decodeWG.Wait()

	mu.Lock()
	err := firstErr
	mu.Unlock()
	return err
}
