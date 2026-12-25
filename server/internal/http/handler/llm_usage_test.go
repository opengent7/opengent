package handler

import (
	"testing"

	"github.com/opengent7/opengent/server/internal/http/gen"
	"github.com/opengent7/opengent/server/internal/pkg/errs"
	"github.com/opengent7/opengent/server/internal/service"
)

func TestLLMUsageHandlersHandleNilClock(t *testing.T) {
	api := &API{LLMUsage: service.NewLLMUsageService(nil, nil)}
	badTZ := "Invalid/Timezone"
	ctx := t.Context()

	cases := []struct {
		name string
		call func() error
	}{
		{"overview", func() error {
			_, err := api.GetLlmUsageOverview(ctx, gen.GetLlmUsageOverviewRequestObject{
				Params: gen.GetLlmUsageOverviewParams{Tz: &badTZ},
			})
			return err
		}},
		{"my_usage", func() error {
			_, err := api.GetMyLlmUsage(ctx, gen.GetMyLlmUsageRequestObject{
				Params: gen.GetMyLlmUsageParams{Tz: &badTZ},
			})
			return err
		}},
		{"report", func() error {
			_, err := api.GetLlmUsageReport(ctx, gen.GetLlmUsageReportRequestObject{
				Params: gen.GetLlmUsageReportParams{GroupBy: gen.GetLlmUsageReportParamsGroupByDay, Tz: &badTZ},
			})
			return err
		}},
		{"export", func() error {
			_, err := api.ExportLlmUsageReport(ctx, gen.ExportLlmUsageReportRequestObject{
				Params: gen.ExportLlmUsageReportParams{GroupBy: gen.ExportLlmUsageReportParamsGroupByDay, Tz: &badTZ},
			})
			return err
		}},
		{"requests", func() error {
			_, err := api.ListLlmUsageRequests(ctx, gen.ListLlmUsageRequestsRequestObject{
				Params: gen.ListLlmUsageRequestsParams{Tz: &badTZ},
			})
			return err
		}},
		{"my_requests", func() error {
			_, err := api.ListMyLlmUsageRequests(ctx, gen.ListMyLlmUsageRequestsRequestObject{
				Params: gen.ListMyLlmUsageRequestsParams{Tz: &badTZ},
			})
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if err == nil {
				t.Fatal("expected invalid timezone error, got nil")
			}
			if got := errs.From(err).Code; got != errs.CodeInvalidArgument {
				t.Fatalf("error code = %s, want %s (%v)", got, errs.CodeInvalidArgument, err)
			}
		})
	}
}
