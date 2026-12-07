package handler

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/pkg/clientinfo"
	"github.com/opengent7/opengent/server/internal/provider/k8s"
	"github.com/opengent7/opengent/server/internal/service"
)

func TestK8sCredentialWarnings(t *testing.T) {
	a := &API{}
	view := &service.K8sCredentialView{Kind: "token", Check: k8s.CheckResult{
		Reachable: true, CheckedAt: time.Now(),
		Warnings: []k8s.CheckWarning{
			{Code: k8s.WarningCustomImagePullSecret, Message: "the in-cluster tunnel component may not create og-registry"},
			{Code: "future_warning", Message: "something else"},
		},
	}}
	for _, tc := range []struct {
		lang, want string
	}{
		{"en-US,en;q=0.9", "Re-apply"},
		{"zh-CN", "重新获取并执行"},
		{"", "重新获取并执行"},
	} {
		ctx := clientinfo.With(context.Background(), clientinfo.Info{AcceptLanguage: tc.lang})
		got := a.k8sCredentialDTO(ctx, view).Check.Warnings
		if len(got) != 2 {
			t.Fatalf("%q: warnings %+v", tc.lang, got)
		}
		w := got[0]
		if w.Code != k8s.WarningCustomImagePullSecret || !strings.Contains(strings.ToLower(w.Message), strings.ToLower(tc.want)) ||
			w.Detail == nil || *w.Detail != "the in-cluster tunnel component may not create og-registry" {
			t.Fatalf("%q: %+v", tc.lang, w)
		}
		if got[1].Code != "future_warning" || got[1].Message != "something else" || got[1].Detail != nil {
			t.Fatalf("unknown code: %+v", got[1])
		}
	}
	empty := a.k8sCredentialDTO(context.Background(), &service.K8sCredentialView{Check: k8s.CheckResult{Reachable: true}})
	if empty.Check.Warnings == nil || len(empty.Check.Warnings) != 0 || !empty.Check.Ok {
		t.Fatalf("no warnings: %+v", empty.Check)
	}
}
