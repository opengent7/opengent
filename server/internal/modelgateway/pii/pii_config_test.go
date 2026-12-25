package pii

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestDryRunConfigurableCategoriesAndTerms(t *testing.T) {
	cfg := Config{
		Emails:         true,
		Phones:         false,
		IPs:            true,
		Secrets:        true,
		CreditCards:    true,
		NationalIDs:    true,
		CustomTerms:    []string{"Project Apollo", "Apollo"},
		AllowlistTerms: []string{"support@acme.example", "127.0.0.1"},
	}
	in := "Email alice@example.com or support@acme.example, phone 13812345678, IP 10.20.30.40 and 127.0.0.1, secret Project Apollo!"
	res := DryRun(in, cfg)

	if strings.Contains(res.MaskedText, "alice@example.com") {
		t.Fatalf("alice@example.com should be masked: %s", res.MaskedText)
	}
	if !strings.Contains(res.MaskedText, "support@acme.example") {
		t.Fatalf("allowlisted email should stay intact: %s", res.MaskedText)
	}
	if !strings.Contains(res.MaskedText, "13812345678") {
		t.Fatalf("disabled phone category should stay intact: %s", res.MaskedText)
	}
	if strings.Contains(res.MaskedText, "10.20.30.40") {
		t.Fatalf("non-allowlisted IP should be masked: %s", res.MaskedText)
	}
	if !strings.Contains(res.MaskedText, "127.0.0.1") {
		t.Fatalf("allowlisted IP should stay intact: %s", res.MaskedText)
	}
	if strings.Contains(res.MaskedText, "Project Apollo") || strings.Contains(res.MaskedText, "Apollo") {
		t.Fatalf("custom term should be masked longest-first: %s", res.MaskedText)
	}
	if res.ReplacementCount != 3 {
		t.Fatalf("replacement_count = %d, want 3 (masked=%s)", res.ReplacementCount, res.MaskedText)
	}
}

func FuzzPIICustomTerms(f *testing.F) {
	f.Add("Contact alice@example.com about Project Apollo on 10.0.0.1", "Project Apollo", "alice@example.com")
	f.Add("__OG_PII_CUSTOM_0123456789ab__ foo bar", "CUSTOM", "bar")
	f.Add("regex metachars [a-z]+ (.*)* $$$ ^^^ \\1", "[a-z]+", "")
	f.Fuzz(func(t *testing.T, text, customTerm, allowTerm string) {
		if len(text) > 4096 || len(customTerm) > 128 || len(allowTerm) > 128 {
			return
		}
		cfg := Config{
			Emails:         true,
			Phones:         true,
			IPs:            true,
			Secrets:        true,
			CreditCards:    true,
			NationalIDs:    true,
			CustomTerms:    []string{customTerm},
			AllowlistTerms: []string{allowTerm},
		}
		res := DryRun(text, cfg)
		if res.ReplacementCount < 0 {
			t.Fatalf("negative replacement count: %d", res.ReplacementCount)
		}
	})
}

func TestCustomTermNotSkippedInsideUnissuedPlaceholder(t *testing.T) {
	reg := NewRegistry(4)
	sess := reg.NewSession("tnt_custom_unissued")
	defer sess.Clear()
	cfg := Config{CustomTerms: []string{"Project Apollo"}}

	in := "__OG_PII_Project Apollo__"
	masked, changed := MaskTextWithConfig(in, sess, cfg)
	if !changed || strings.Contains(masked, "Project Apollo") {
		t.Fatalf("unissued placeholder span bypassed custom term masking: changed=%v masked=%q", changed, masked)
	}
	if restored := RestoreText(masked, sess); restored != in {
		t.Fatalf("restore mismatch: got %q, want %q", restored, in)
	}

	issued := sess.placeholder("EMAIL", "alice@example.com")
	cfgIssued := Config{CustomTerms: []string{"EMAIL"}}
	if out, chg := MaskTextWithConfig(issued, sess, cfgIssued); chg || out != issued {
		t.Fatalf("issued placeholder must stay intact: changed=%v out=%q want=%q", chg, out, issued)
	}
}

func extractGeminiSSEText(t *testing.T, body string) string {
	t.Helper()
	var sb strings.Builder
	for _, line := range strings.Split(body, "\n") {
		raw, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		payload := strings.TrimSpace(raw)
		if payload == "" || payload[0] != '{' {
			continue
		}
		var m struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text string `json:"text"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if err := json.Unmarshal([]byte(payload), &m); err != nil {
			t.Fatalf("invalid gemini SSE JSON %q: %v", payload, err)
		}
		for _, c := range m.Candidates {
			for _, p := range c.Content.Parts {
				sb.WriteString(p.Text)
			}
		}
	}
	return sb.String()
}

func TestGeminiTerminalChunkPreservesTrailingUnderscoreOrder(t *testing.T) {
	t.Run("single terminal chunk", func(t *testing.T) {
		reg := NewRegistry(4)
		sess := reg.NewSession("tnt_gem_order")
		defer sess.Clear()
		_ = sess.placeholder("EMAIL", "alice@example.com")

		rec := httptest.NewRecorder()
		rw := NewResponseWriter(rec, wire.Gemini, sess)
		rw.Header().Set("Content-Type", "text/event-stream")
		_, _ = rw.Write([]byte("data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello _\"}]},\"finishReason\":\"STOP\"}]}\n\n"))
		rw.Flush()
		if got := extractGeminiSSEText(t, rec.Body.String()); got != "hello _" {
			t.Fatalf("terminal Gemini chunk scrambled order: got %q, want %q\nbody=%s", got, "hello _", rec.Body.String())
		}
	})

	t.Run("only trailing underscore on terminal chunk", func(t *testing.T) {
		reg := NewRegistry(4)
		sess := reg.NewSession("tnt_gem_only_u")
		defer sess.Clear()
		_ = sess.placeholder("EMAIL", "alice@example.com")

		rec := httptest.NewRecorder()
		rw := NewResponseWriter(rec, wire.Gemini, sess)
		rw.Header().Set("Content-Type", "text/event-stream")
		_, _ = rw.Write([]byte("data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"_\"}]},\"finishReason\":\"STOP\"}]}\n\n"))
		rw.Flush()
		if got := extractGeminiSSEText(t, rec.Body.String()); got != "_" {
			t.Fatalf("single underscore terminal chunk lost text: got %q, want %q\nbody=%s", got, "_", rec.Body.String())
		}
	})

	t.Run("placeholder split across two parts in terminal chunk", func(t *testing.T) {
		reg := NewRegistry(4)
		sess := reg.NewSession("tnt_gem_split")
		defer sess.Clear()
		tok := sess.placeholder("EMAIL", "alice@example.com")

		rec := httptest.NewRecorder()
		rw := NewResponseWriter(rec, wire.Gemini, sess)
		rw.Header().Set("Content-Type", "text/event-stream")
		chunk := `data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"hi ` + tok[:10] + `"},{"text":"` + tok[10:] + `_"}]},"finishReason":"STOP"}]}` + "\n\n"
		_, _ = rw.Write([]byte(chunk))
		rw.Flush()
		if got := extractGeminiSSEText(t, rec.Body.String()); got != "hi alice@example.com_" {
			t.Fatalf("split terminal Gemini chunk mismatch: got %q, want %q\nbody=%s", got, "hi alice@example.com_", rec.Body.String())
		}
	})
}
