package lifecycle

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

func TestIssueBreakGlassPairingRequiresVerifiedScopes(t *testing.T) {
	const credential = "test-pairing-credential" //nolint:gosec // 固定测试凭据，不含真实密钥。
	tests := []struct {
		name     string
		response string
		wantErr  bool
	}{
		{name: "missing id", response: `{"credential":"` + credential + `","scopes":["orchestration:read"]}`, wantErr: true},
		{name: "missing scopes", response: `{"id":"pair","credential":"` + credential + `"}`, wantErr: true},
		{name: "null scopes", response: `{"id":"pair","credential":"` + credential + `","scopes":null}`, wantErr: true},
		{name: "empty scopes", response: `{"id":"pair","credential":"` + credential + `","scopes":[]}`, wantErr: true},
		{
			name:     "member permissions",
			response: `{"id":"pair","credential":"` + credential + `","scopes":["orchestration:read","orchestration:operate"]}`,
			wantErr:  true,
		},
		{name: "requested scopes", response: `{"id":"pair","credential":"` + credential + `","scopes":["orchestration:read","filesystem:read"]}`},
		{name: "narrower scopes", response: `{"id":"pair","credential":"` + credential + `","scopes":["orchestration:read"]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _, logs := drainController(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/pairing" {
					t.Errorf("unexpected pairing request: %s %s", r.Method, r.URL.Path)
					http.Error(w, "not found", http.StatusNotFound)
					return
				}
				if err := json.NewEncoder(w).Encode(json.RawMessage(tt.response)); err != nil {
					t.Errorf("encode pairing response: %v", err)
				}
			})
			inst := sqlc.AgentInstance{ID: "ins_test", TenantID: "tnt_test", NodeID: pgtype.Text{String: "nod_test", Valid: true}}
			pairing, err := c.IssueBreakGlassPairing(
				context.Background(),
				inst,
				[]string{"orchestration:read", "filesystem:read"},
				"opengent-break-glass-bkg_01234567890123456789012345",
			)
			if (err != nil) != tt.wantErr {
				t.Fatalf("pairing error = %v, want error %t", err, tt.wantErr)
			}
			if tt.wantErr {
				if pairing.Credential != "" || pairing.ID != "" || len(pairing.Scopes) != 0 {
					t.Fatal("unverified pairing must not be returned")
				}
				if strings.Contains(err.Error(), credential) {
					t.Fatal("pairing error exposed the credential")
				}
			} else if pairing.Credential != credential || len(pairing.Scopes) == 0 {
				t.Fatal("verified pairing changed")
			}
			if strings.Contains(logs.String(), credential) {
				t.Fatal("pairing logs exposed the credential")
			}
		})
	}
}
