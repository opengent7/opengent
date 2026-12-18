package opengent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/opengent7/opengent/sdk/go/gen"
)

type WaitOptions struct {
	Interval time.Duration
	Timeout  time.Duration
}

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

func EnvironmentIDApplied(inst gen.Instance) bool {
	return inst.EnvironmentId != nil && *inst.EnvironmentId != "" &&
		inst.EnvironmentIdStatus != nil && *inst.EnvironmentIdStatus == gen.InstanceEnvironmentIdStatusApplied &&
		inst.EnvironmentIdPending != nil && !*inst.EnvironmentIdPending
}
