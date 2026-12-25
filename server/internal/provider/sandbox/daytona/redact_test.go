package daytona_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/daytona"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/sandboxtest"
)

func TestCheckDoesNotEchoTheAPIKey(t *testing.T) {
	sandboxtest.AssertCheckDoesNotEchoAPIKey(
		t,
		nil,
		func(status int, quotedMsg string) string {
			return fmt.Sprintf(`{"statusCode":%d,"error":"Bad","message":%s}`, status, quotedMsg)
		},
		func(client *http.Client) sandbox.Driver { return &daytona.Driver{HTTP: client} },
	)
}
