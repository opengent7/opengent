package opengent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/opengent7/opengent/sdk/go/gen"
)

// WaitOptions 是 WaitForOperation 的参数；零值表示默认（每秒轮询，最长 10 分钟）。
type WaitOptions struct {
	// Interval 是轮询间隔，非正数取 1 秒。
	Interval time.Duration
	// Timeout 是整个等待过程的时限，非正数取 10 分钟。
	Timeout time.Duration
}

// WaitForOperation 轮询异步操作直到完成：成功返回操作；失败返回 *OperationError；超时或 ctx 取消返回对应错误。
// 只做轮询，不在 SDK 中复制状态机等业务规则。
func (c *Client) WaitForOperation(ctx context.Context, operationID string, o WaitOptions) (*gen.Operation, error) {
	if o.Interval <= 0 {
		o.Interval = time.Second
	}
	if o.Timeout <= 0 {
		o.Timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	for {
		op, err := c.Instances.GetOperation(ctx, operationID)
		if err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("opengent: waiting for operation %s: %w", operationID, ctx.Err())
			}
			return nil, err
		}
		if op == nil {
			return nil, errors.New("opengent: operation response is missing a json body")
		}
		switch op.Status {
		case "succeeded":
			return op, nil
		case "failed":
			e := &OperationError{OperationID: operationID, Code: "OPERATION_FAILED", Message: "operation failed"}
			if op.ErrorCode != "" {
				e.Code = op.ErrorCode
			}
			if op.ErrorMessage != "" {
				e.Message = op.ErrorMessage
			}
			return op, e
		}
		if err := sleep(ctx, o.Interval); err != nil {
			return nil, fmt.Errorf("opengent: waiting for operation %s: %w", operationID, err)
		}
	}
}

// EnvironmentIDApplied 报告实例是否已由运行环境确认采用平台分配的 environment_id（要求显式返回 status == applied 且 pending == false，兼容省略新字段的旧服务端响应）。
func EnvironmentIDApplied(inst gen.Instance) bool {
	return inst.EnvironmentId != nil && *inst.EnvironmentId != "" &&
		inst.EnvironmentIdStatus != nil && *inst.EnvironmentIdStatus == gen.InstanceEnvironmentIdStatusApplied &&
		inst.EnvironmentIdPending != nil && !*inst.EnvironmentIdPending
}
