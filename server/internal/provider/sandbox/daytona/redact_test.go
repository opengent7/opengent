package daytona_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona"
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
			_, _ = fmt.Fprintf(w, `{"statusCode":%d,"error":"Bad","message":%s}`, status, msg)
		}))
		d := &daytona.Driver{HTTP: srv.Client()}
		res := d.Check(context.Background(), sandbox.Target{ID: "tgt_1", Endpoint: srv.URL, APIKey: key, Options: nil})
		srv.Close()
		if res.OK() || strings.Contains(fmt.Sprint(res), key) {
			t.Fatalf("HTTP %d: %+v", status, res)
		}
	}
}
