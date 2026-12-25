package verceltest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRegistryResponseIsDownloadOnly(t *testing.T) {
	s := New(t.TempDir())
	t.Cleanup(s.Close)
	const payload = "<html>fixture</html>"
	path := "/v2/" + s.TeamSlug + "/" + s.ProjectName + "/repo/manifests/latest"
	for _, srv := range []*httptest.Server{s.Source, s.VCR} {
		put := httptest.NewRequest(http.MethodPut, path, strings.NewReader(payload))
		put.SetBasicAuth(s.TeamID, s.Token)
		put.Header.Set("Content-Type", "text/html")
		created := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(created, put)
		if created.Code != http.StatusCreated {
			t.Fatalf("manifest upload: %d", created.Code)
		}
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.SetBasicAuth(s.TeamID, s.Token)
		rec := httptest.NewRecorder()
		srv.Config.Handler.ServeHTTP(rec, req)
		res := rec.Result()
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK || rec.Body.String() != payload ||
			res.Header.Get("Content-Disposition") != "attachment" || res.Header.Get("X-Content-Type-Options") != "nosniff" ||
			res.Header.Get("Content-Security-Policy") != "default-src 'none'; sandbox" {
			t.Fatalf("unsafe or altered registry response from %s", srv.URL)
		}
	}
}
