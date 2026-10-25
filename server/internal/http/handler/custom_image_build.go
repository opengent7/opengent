package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

// buildLogPollInterval 是跟随日志时查询新分块的间隔（构建机约每秒上报一次）。
const buildLogPollInterval = time.Second

func intPtr(v int) *int { return &v }

// CancelCustomImageBuild 取消构建。
func (a *API) CancelCustomImageBuild(ctx context.Context, req gen.CancelCustomImageBuildRequestObject) (gen.CancelCustomImageBuildResponseObject, error) {
	v, err := a.CustomImages.CancelBuild(ctx, req.Build)
	if err != nil {
		return nil, err
	}
	return gen.CancelCustomImageBuild202JSONResponse(customImageBuildDTO(v)), nil
}

func logPageDTO(p service.BuildLogPage) gen.CustomImageBuildLogPage {
	out := gen.CustomImageBuildLogPage{
		Items: make([]gen.CustomImageBuildLogChunk, 0, len(p.Items)), NextSeq: int(p.NextSeq),
		Complete: p.Complete, Truncated: p.Truncated, Status: p.Status,
	}
	for _, c := range p.Items {
		out.Items = append(out.Items, gen.CustomImageBuildLogChunk{Seq: int(c.Seq), Text: strings.ToValidUTF8(string(c.Data), "�")})
	}
	return out
}

// GetCustomImageBuildLogs 返回构建日志：默认 JSON 分页，follow=true 时为 SSE（续传位置取 Last-Event-ID 或 after_seq）。
func (a *API) GetCustomImageBuildLogs(ctx context.Context, req gen.GetCustomImageBuildLogsRequestObject) (gen.GetCustomImageBuildLogsResponseObject, error) {
	after := -1
	if req.Params.AfterSeq != nil {
		after = *req.Params.AfterSeq
	}
	if id := deref(req.Params.LastEventID); id != "" {
		n, err := strconv.Atoi(id)
		if err != nil || n < -1 {
			return nil, errs.New(errs.CodeInvalidArgument, "invalid Last-Event-ID").WithDetails(map[string]any{"field": "Last-Event-ID"})
		}
		after = n
	}
	if after < -1 || after > 1<<30 {
		return nil, errs.New(errs.CodeInvalidArgument, "invalid after_seq").WithDetails(map[string]any{"field": "after_seq"})
	}
	limit := 64
	if req.Params.Limit != nil {
		limit = *req.Params.Limit
	}
	follow := deref(req.Params.Follow)
	r, err := a.CustomImages.OpenBuildLogs(ctx, req.Build, follow)
	if err != nil {
		return nil, err
	}
	noCache := "no-cache"
	if !follow {
		page, err := r.Read(ctx, int32(after), limit) //nolint:gosec // 已限制范围
		if err != nil {
			return nil, err
		}
		return gen.GetCustomImageBuildLogs200JSONResponse{Body: logPageDTO(page), Headers: gen.GetCustomImageBuildLogs200ResponseHeaders{CacheControl: &noCache}}, nil
	}
	pr, pw, closeStream := newStreamPipe(ctx)
	go func() {
		defer closeStream()
		if _, err := io.WriteString(pw, ": connected\n\n"); err != nil {
			return
		}
		seq := int32(after) //nolint:gosec // 已限制范围
		poll := time.NewTicker(buildLogPollInterval)
		defer poll.Stop()
		lastWrite := time.Now()
		for {
			page, err := r.Read(ctx, seq, 64)
			if err != nil {
				return
			}
			for _, c := range page.Items {
				data, _ := json.Marshal(map[string]any{"seq": c.Seq, "text": strings.ToValidUTF8(string(c.Data), "�")})
				if _, err := fmt.Fprintf(pw, "id: %d\nevent: log\ndata: %s\n\n", c.Seq, data); err != nil {
					return
				}
				seq, lastWrite = c.Seq, time.Now()
			}
			if page.Complete {
				data, _ := json.Marshal(map[string]any{"status": page.Status, "truncated": page.Truncated})
				_, _ = fmt.Fprintf(pw, "event: end\ndata: %s\n\n", data)
				return
			}
			if len(page.Items) > 0 {
				continue // 还有积压，立即读下一页
			}
			if time.Since(lastWrite) >= heartbeatInterval {
				if _, err := io.WriteString(pw, ": heartbeat\n\n"); err != nil {
					return
				}
				lastWrite = time.Now()
			}
			select {
			case <-ctx.Done():
				return
			case <-poll.C:
			}
		}
	}()
	noBuffer := "no"
	return gen.GetCustomImageBuildLogs200TexteventStreamResponse{
		Body: pr, Headers: gen.GetCustomImageBuildLogs200ResponseHeaders{CacheControl: &noCache, XAccelBuffering: &noBuffer},
	}, nil
}
