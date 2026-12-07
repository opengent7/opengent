package vercel

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider/sandbox"
)

func TestCheckDoesNotEchoTheAPIKey(t *testing.T) {
	const key = "sk-REDLINE-sandbox-api-key-0001"
	for _, status := range []int{http.StatusUnauthorized, http.StatusBadRequest} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var seen []string
			for _, v := range r.Header {
				seen = append(seen, v...)
			}
			msg, _ := json.Marshal("rejected credential " + strings.Join(seen, " "))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"error":{"code":"e%d","message":%s}}`, status, msg)
		}))
		d := &Driver{HTTP: srv.Client()}
		res := d.Check(context.Background(), sandbox.Target{ID: "tgt_1", Endpoint: srv.URL, APIKey: key, Options: map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"}})
		srv.Close()
		if res.OK() || strings.Contains(fmt.Sprint(res), key) {
			t.Fatalf("HTTP %d: %+v", status, res)
		}
	}
}
