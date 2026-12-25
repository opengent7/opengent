package vercel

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
		map[string]string{OptionTeamID: "team_1", OptionProjectID: "prj_1"},
		func(status int, quotedMsg string) string {
			return fmt.Sprintf(`{"error":{"code":"e%d","message":%s}}`, status, quotedMsg)
		},
		func(client *http.Client) sandbox.Driver { return &Driver{HTTP: client} },
	)
}
