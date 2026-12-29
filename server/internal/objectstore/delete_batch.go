package objectstore

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/s3utils"
	"golang.org/x/sync/errgroup"
)

var ErrUnconfirmedDelete = errors.New("delete batch response omitted confirmation")

const (
	maxDeleteBatchSize        = 1000
	deleteFallbackConcurrency = 16
)

type DeleteBatchError struct {
	Failed map[string]error
}

func (e *DeleteBatchError) Error() string {
	if e == nil || len(e.Failed) == 0 {
		return "delete batch failed"
	}
	var firstKey string
	for k := range e.Failed {
		if firstKey == "" || k < firstKey {
			firstKey = k
		}
	}
	if len(e.Failed) == 1 {
		return fmt.Sprintf("delete batch: 1 key failed (%v)", e.Failed[firstKey])
	}
	return fmt.Sprintf("delete batch: %d keys failed (first: %v)", len(e.Failed), e.Failed[firstKey])
}

func (e *DeleteBatchError) Unwrap() []error {
	if e == nil || len(e.Failed) == 0 {
		return nil
	}
	keys := make([]string, 0, len(e.Failed))
	for k := range e.Failed {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]error, 0, len(keys))
	for _, k := range keys {
		if err := e.Failed[k]; err != nil {
			out = append(out, err)
		}
	}
	return out
}

func (s *Store) DeleteBatch(ctx context.Context, scope Scope, keys []string) error {
	if scope.prefix == "" {
		return fmt.Errorf("%w: empty scope", ErrOutOfScope)
	}
	if len(keys) == 0 {
		return nil
	}

	unique := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		if err := scope.check(k); err != nil {
			return err
		}
		if _, dup := seen[k]; !dup {
			seen[k] = struct{}{}
			unique = append(unique, k)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(unique) == 1 {
		if err := s.removeObjectIdempotent(ctx, unique[0]); err != nil {
			return &DeleteBatchError{Failed: map[string]error{unique[0]: err}}
		}
		return nil
	}

	if endpointURL := s.cli.EndpointURL(); endpointURL != nil && s3utils.IsGoogleEndpoint(*endpointURL) {
		failed := make(map[string]error)
		s.deleteKeysIndividually(ctx, unique, failed)
		if len(failed) > 0 {
			return &DeleteBatchError{Failed: failed}
		}
		return nil
	}

	var failed map[string]error
	recordFailed := func(k string, err error) {
		if failed == nil {
			failed = make(map[string]error)
		}
		failed[k] = err
	}

	for start := 0; start < len(unique); start += maxDeleteBatchSize {
		if err := ctx.Err(); err != nil {
			for _, k := range unique[start:] {
				recordFailed(k, mapDeleteBatchErr(k, err))
			}
			break
		}
		end := min(start+maxDeleteBatchSize, len(unique))
		chunk := unique[start:end]

		chunkFailed, unsupported, abortErr := s.deleteChunk(ctx, chunk)
		if unsupported {
			if failed == nil {
				failed = make(map[string]error)
			}
			s.deleteKeysIndividually(ctx, unique[start:], failed)
			break
		}
		for k, err := range chunkFailed {
			recordFailed(k, err)
		}
		if abortErr != nil {
			for _, k := range unique[end:] {
				recordFailed(k, mapDeleteBatchErr(k, abortErr))
			}
			break
		}
	}

	if len(failed) > 0 {
		return &DeleteBatchError{Failed: failed}
	}
	return nil
}

func (s *Store) deleteChunk(ctx context.Context, chunk []string) (chunkFailed map[string]error, unsupported bool, abortErr error) {
	requested := make(map[string]struct{}, len(chunk))
	objCh := make(chan minio.ObjectInfo, len(chunk))
	for _, k := range chunk {
		requested[k] = struct{}{}
		objCh <- minio.ObjectInfo{Key: k}
	}
	close(objCh)

	confirmed := make(map[string]struct{}, len(chunk))
	var (
		genericErr error
		otherErr   bool
	)

	for res := range s.cli.RemoveObjectsWithResult(ctx, s.bucket, objCh, minio.RemoveObjectsOptions{}) {
		_, inChunk := requested[res.ObjectName]
		if res.Err == nil {
			if inChunk {
				if _, alreadyFailed := chunkFailed[res.ObjectName]; !alreadyFailed {
					confirmed[res.ObjectName] = struct{}{}
				}
			}
			continue
		}
		if isNoSuchKeyErr(res.Err) {
			if inChunk {
				if _, alreadyFailed := chunkFailed[res.ObjectName]; !alreadyFailed {
					confirmed[res.ObjectName] = struct{}{}
				}
			}
			continue
		}
		if isBatchDeleteUnsupported(res.Err) {
			unsupported = true
			if inChunk {
				delete(confirmed, res.ObjectName)
				if chunkFailed == nil {
					chunkFailed = make(map[string]error)
				}
				chunkFailed[res.ObjectName] = mapDeleteBatchErr(res.ObjectName, res.Err)
			} else if genericErr == nil {
				genericErr = res.Err
			}
			continue
		}
		otherErr = true
		if !inChunk {
			if genericErr == nil {
				genericErr = res.Err
			}
			if !isPerKeyDeleteError(res.Err) && abortErr == nil {
				abortErr = res.Err
			}
			continue
		}
		delete(confirmed, res.ObjectName)
		if chunkFailed == nil {
			chunkFailed = make(map[string]error)
		}
		chunkFailed[res.ObjectName] = mapDeleteBatchErr(res.ObjectName, res.Err)
		if !isPerKeyDeleteError(res.Err) && abortErr == nil {
			abortErr = res.Err
		}
	}

	if unsupported && !otherErr && len(confirmed) == 0 {
		return nil, true, nil
	}

	if genericErr != nil {
		if chunkFailed == nil {
			chunkFailed = make(map[string]error, len(chunk))
		}
		for _, k := range chunk {
			if _, ok := confirmed[k]; ok {
				continue
			}
			if _, already := chunkFailed[k]; !already {
				chunkFailed[k] = mapDeleteBatchErr(k, genericErr)
			}
		}
		if abortErr == nil {
			abortErr = genericErr
		}
	}

	if cerr := ctx.Err(); cerr != nil {
		if chunkFailed == nil {
			chunkFailed = make(map[string]error)
		}
		for _, k := range chunk {
			if _, ok := confirmed[k]; ok {
				continue
			}
			if _, already := chunkFailed[k]; !already {
				chunkFailed[k] = mapDeleteBatchErr(k, cerr)
			}
		}
		abortErr = cerr
	}

	var omittedCount int
	for _, k := range chunk {
		if _, ok := confirmed[k]; ok {
			continue
		}
		if _, already := chunkFailed[k]; already {
			continue
		}
		if chunkFailed == nil {
			chunkFailed = make(map[string]error)
		}
		chunkFailed[k] = fmt.Errorf("%w: %q", ErrUnconfirmedDelete, k)
		omittedCount++
	}
	if omittedCount > 0 && len(confirmed) == 0 && abortErr == nil {
		abortErr = ErrUnconfirmedDelete
	}

	return chunkFailed, false, abortErr
}

func (s *Store) deleteKeysIndividually(ctx context.Context, keys []string, failed map[string]error) {
	if len(keys) == 0 {
		return
	}
	if len(keys) == 1 {
		if err := ctx.Err(); err != nil {
			failed[keys[0]] = mapDeleteBatchErr(keys[0], err)
			return
		}
		if err := s.removeObjectIdempotent(ctx, keys[0]); err != nil {
			failed[keys[0]] = err
		}
		return
	}

	var (
		mu sync.Mutex
		eg errgroup.Group
	)
	eg.SetLimit(deleteFallbackConcurrency)
	for _, k := range keys {
		key := k
		if err := ctx.Err(); err != nil {
			mu.Lock()
			failed[key] = mapDeleteBatchErr(key, err)
			mu.Unlock()
			continue
		}
		eg.Go(func() error {
			if err := ctx.Err(); err != nil {
				mu.Lock()
				failed[key] = mapDeleteBatchErr(key, err)
				mu.Unlock()
				return nil
			}
			if err := s.removeObjectIdempotent(ctx, key); err != nil {
				mu.Lock()
				failed[key] = err
				mu.Unlock()
			}
			return nil
		})
	}
	_ = eg.Wait()
}

func (s *Store) removeObjectIdempotent(ctx context.Context, key string) error {
	err := s.cli.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{})
	if err == nil || isNoSuchKeyErr(err) {
		return nil
	}
	return mapDeleteBatchErr(key, err)
}

func isNoSuchKeyErr(err error) bool {
	var resp minio.ErrorResponse
	if !errors.As(err, &resp) || resp.Code != minio.NoSuchKey {
		return false
	}
	// Multi-object <DeleteResult> per-key errors have StatusCode == 0.
	// Single-object HTTP 404 responses must carry an explicit parsed S3 <Error> XML body
	// (XMLName.Local == "Error"); reject minio-go's synthetic 404 NoSuchKey fallback
	// produced when a reverse proxy or broken S3 endpoint returns an empty, HTML, or
	// malformed-XML 404 response.
	return resp.StatusCode == 0 || resp.XMLName.Local == "Error"
}

func isBatchDeleteUnsupported(err error) bool {
	var resp minio.ErrorResponse
	if !errors.As(err, &resp) {
		return false
	}
	return resp.StatusCode == http.StatusNotImplemented ||
		resp.StatusCode == http.StatusMethodNotAllowed ||
		resp.Code == minio.NotImplemented ||
		resp.Code == minio.MethodNotAllowed
}

func isPerKeyDeleteError(err error) bool {
	var resp minio.ErrorResponse
	return errors.As(err, &resp) && resp.StatusCode == 0 && resp.Code != ""
}

func mapDeleteBatchErr(key string, err error) error {
	var resp minio.ErrorResponse
	if errors.As(err, &resp) && (resp.Code == minio.NoSuchBucket || resp.StatusCode == http.StatusNotFound) {
		if resp.Code == minio.NoSuchKey && resp.XMLName.Local == "" {
			return fmt.Errorf("object %s: %w: ambiguous HTTP 404 without S3 Error XML: %w", key, ErrUnconfirmedDelete, err)
		}
		return fmt.Errorf("object %s: %w", key, err)
	}
	return mapErr(key, err)
}
