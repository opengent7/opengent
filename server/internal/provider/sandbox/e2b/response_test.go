package e2b

import (
	"context"
	"net/http"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/sandboxtest"
)

type responseTransport = sandboxtest.RoundTripFunc

func TestResponseReadFailure(t *testing.T) {
	sandboxtest.AssertResponseReadFailure(t, func(client *http.Client, target sandbox.Target, out any) error {
		d := &Driver{HTTP: client}
		return d.wire().Do(context.Background(), target, http.MethodPost, "/sandboxes", nil, out)
	})
}

func TestRecordFailureRedactsAPIKey(t *testing.T) {
	sandboxtest.AssertRecordFailureRedactsAPIKey(t, func(ctx context.Context, recorder sandbox.TemplateRecorder, target sandbox.Target, cause error) error {
		d := &Driver{Templates: recorder}
		return d.wire().RecordFailure(ctx, target, sandbox.Template{Name: "tpl-test"}, cause)
	})
}
