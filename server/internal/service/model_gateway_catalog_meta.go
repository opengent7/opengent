package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway/modelmeta"
	"github.com/opengent7/opengent/server/internal/store/sqlc"
)

type CatalogMetadataView struct {
	Found         bool
	ProviderID    string
	ModelID       string
	DisplayName   string
	ContextTokens *int64
	OutputTokens  *int64
	Reasoning     *bool
	ToolCall      *bool
	Vision        *bool
	Family        string
	Price         *domain.ModelPrice
}

func (s *ModelGatewayService) LookupCatalogMetadata(ctx context.Context, backendModel, providerHint string) (CatalogMetadataView, error) {
	backendModel = strings.TrimSpace(backendModel)
	if backendModel == "" {
		return CatalogMetadataView{}, invalidArgument("backend_model", fmt.Errorf("backend_model is required"))
	}
	hint := strings.TrimSpace(providerHint)
	if strings.HasPrefix(hint, "http://") || strings.HasPrefix(hint, "https://") {
		hint = providerMetaHint("", hint, "", "", "", "")
	}
	var out CatalogMetadataView
	err := s.manage(ctx, func(_ *sqlc.Queries, _, _ string) error {
		meta, ok := modelmeta.Lookup(hint, backendModel)
		if !ok {
			return nil
		}
		reasoning, toolCall, vision := meta.Reasoning, meta.ToolCall, meta.Vision
		out = CatalogMetadataView{
			Found:       true,
			ProviderID:  meta.Provider,
			ModelID:     meta.ID,
			DisplayName: meta.Name,
			Reasoning:   &reasoning,
			ToolCall:    &toolCall,
			Vision:      &vision,
			Family:      meta.Family,
		}
		if meta.ContextTokens > 0 {
			ct := int64(meta.ContextTokens)
			if ct > domain.MaxContextTokens {
				ct = domain.MaxContextTokens
			}
			out.ContextTokens = &ct
		}
		if meta.OutputTokens > 0 {
			ot := int64(meta.OutputTokens)
			out.OutputTokens = &ot
		}
		if p, ok := modelMetaToPrice(meta); ok {
			out.Price = &p
		}
		return nil
	})
	return out, err
}

func modelMetaToPrice(meta modelmeta.Meta) (domain.ModelPrice, bool) {
	if !meta.HasPrice || meta.InputPerMTok == "" || meta.OutputPerMTok == "" {
		return domain.ModelPrice{}, false
	}
	p, err := (domain.ModelPrice{
		Currency:          domain.DefaultCostCurrency,
		InputPerMTok:      meta.InputPerMTok,
		OutputPerMTok:     meta.OutputPerMTok,
		CacheReadPerMTok:  meta.CacheReadPerMTok,
		CacheWritePerMTok: meta.CacheWritePerMTok,
	}).Normalize()
	if err != nil {
		return domain.ModelPrice{}, false
	}
	return p, true
}

func providerMetaHint(upstreamProvider, upstreamBaseURL, chatURL, respURL, anthURL, geminiURL string) string {
	for _, raw := range []string{chatURL, respURL, anthURL, geminiURL, upstreamBaseURL} {
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			continue
		}
		host := strings.ToLower(u.Hostname())
		switch {
		case strings.Contains(host, "anthropic.com"):
			return "anthropic"
		case strings.Contains(host, "openai.com"):
			return "openai"
		case strings.Contains(host, "googleapis.com"):
			return "google"
		case strings.Contains(host, "deepseek.com"):
			return "deepseek"
		case strings.Contains(host, "openrouter.ai"):
			return "openrouter"
		case strings.Contains(host, "siliconflow."):
			return "siliconflow"
		case strings.Contains(host, "dashscope"):
			return "alibaba"
		case strings.Contains(host, "volces.com"):
			return "volcengine"
		case strings.Contains(host, "bigmodel.cn"):
			return "zhipu"
		case strings.Contains(host, "z.ai"):
			return "zai"
		case strings.Contains(host, "moonshot.") || strings.Contains(host, "kimi.com"):
			return "moonshot"
		case strings.Contains(host, "minimax.") || strings.Contains(host, "minimaxi.com"):
			return "minimax"
		case strings.Contains(host, "x.ai"):
			return "xai"
		case strings.Contains(host, "groq.com"):
			return "groq"
		case strings.Contains(host, "mistral.ai"):
			return "mistral"
		case strings.Contains(host, "together.xyz"):
			return "together"
		case strings.Contains(host, "fireworks.ai"):
			return "fireworks"
		case strings.Contains(host, "nvidia.com"):
			return "nvidia"
		case strings.Contains(host, "modelscope.cn"):
			return "modelscope"
		case strings.Contains(host, "nebius.com"):
			return "nebius"
		case strings.Contains(host, "aihubmix.com"):
			return "aihubmix"
		case strings.Contains(host, "302.ai"):
			return "302ai"
		}
	}
	if upstreamProvider != "" && upstreamProvider != domain.UpstreamOpenAICompatible {
		return upstreamProvider
	}
	return ""
}

// enrichCatalogFromModelsDev fills omitted display_name, context_tokens, and price
// from the offline models.dev catalog without overriding admin-provided values.
func enrichCatalogFromModelsDev(
	spec domain.CatalogEntrySpec,
	providerHint string,
	manualPrice *domain.ModelPrice,
	manualPriceRaw []byte,
	clearPrice bool,
) (domain.CatalogEntrySpec, *domain.ModelPrice, []byte, string) {
	priceSource := domain.PriceSourceManual
	meta, ok := modelmeta.Lookup(providerHint, spec.BackendModel)
	if !ok {
		return spec, manualPrice, manualPriceRaw, priceSource
	}
	if strings.TrimSpace(spec.DisplayName) == "" || spec.DisplayName == spec.ModelSlug {
		if strings.TrimSpace(meta.Name) != "" {
			spec.DisplayName = strings.TrimSpace(meta.Name)
		}
	}
	if spec.ContextTokens == 0 && meta.ContextTokens > 0 {
		ct := int64(meta.ContextTokens)
		if ct > domain.MaxContextTokens {
			ct = domain.MaxContextTokens
		}
		spec.ContextTokens = ct
	}
	if manualPrice == nil && !clearPrice {
		if p, ok := modelMetaToPrice(meta); ok {
			if raw, err := json.Marshal(p); err == nil {
				return spec, &p, raw, domain.PriceSourceCatalog
			}
		}
	}
	return spec, manualPrice, manualPriceRaw, priceSource
}

func numericToPriceRate(n pgtype.Numeric) float64 {
	if !n.Valid {
		return domain.DefaultProviderPriceRate
	}
	f, err := n.Float64Value()
	if err != nil || !f.Valid || f.Float64 < 0 {
		return domain.DefaultProviderPriceRate
	}
	return f.Float64
}

func priceRateToNumeric(rate float64) (pgtype.Numeric, error) {
	if err := domain.ValidateProviderPriceRate(rate); err != nil {
		return pgtype.Numeric{}, gatewayFieldErr(err)
	}
	var out pgtype.Numeric
	if err := out.Scan(strconv.FormatFloat(rate, 'f', 4, 64)); err != nil {
		return pgtype.Numeric{}, invalidArgument("price_rate", err)
	}
	return out, nil
}
