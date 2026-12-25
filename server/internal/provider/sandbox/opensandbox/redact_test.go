package opensandbox

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/opengent7/opengent/server/internal/provider/sandbox"
	"github.com/opengent7/opengent/server/internal/provider/sandbox/sandboxtest"
)

func TestCheckDoesNotEchoTheAPIKey(t *testing.T) {
	sandboxtest.AssertCheckDoesNotEchoAPIKey(
		t,
		nil,
		func(status int, quotedMsg string) string {
			return fmt.Sprintf(`{"code":"E%d","message":%s}`, status, quotedMsg)
		},
		func(client *http.Client) sandbox.Driver { return &Driver{HTTP: client} },
	)
}
