package gateway

import (
	"crypto/x509"
	"encoding/json"
	"net/http"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/pii"
)

// PIITestPath is the control-plane mTLS endpoint that dry-runs PII masking strictly inside Gateway memory.
const PIITestPath = "/internal/model-gateway/pii-test"

const (
	maxPIITestBodyBytes  = 32 << 10
	piiTestClientTimeout = 5 * time.Second
)

type PIITestRequest struct {
	Text   string                   `json:"text"`
	Config *domain.PIIMaskingConfig `json:"config,omitempty"`
}

type PIITestResponse struct {
	MaskedText       string   `json:"masked_text"`
	ReplacementCount int32    `json:"replacement_count"`
	CategoriesHit    []string `json:"categories_hit"`
}

// servePIITest executes a stateless in-memory PII masking dry run without logging or persisting text.
func (p *CredentialProxy) servePIITest(w http.ResponseWriter, r *http.Request, leaf *x509.Certificate) {
	if p.ModelGateway == nil {
		http.NotFound(w, r)
		return
	}
	if !isControlPlane(leaf) {
		http.Error(w, "control plane certificate required", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req PIITestRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPIITestBodyBytes)).Decode(&req); err != nil {
		http.Error(w, "invalid pii test request", http.StatusBadRequest)
		return
	}
	if len(req.Text) > domain.MaxPIITestTextBytes {
		http.Error(w, "pii test text too large", http.StatusRequestEntityTooLarge)
		return
	}
	cfg, err := req.Config.NormalizeAndValidate()
	if err != nil {
		http.Error(w, "invalid pii config", http.StatusBadRequest)
		return
	}
	res := pii.DryRun(req.Text, pii.ConfigFromDomain(cfg))
	out := PIITestResponse{
		MaskedText:       res.MaskedText,
		ReplacementCount: res.ReplacementCount,
		CategoriesHit:    res.CategoriesHit,
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(out)
}
