package domain

import (
	"errors"
	"strings"
	"testing"

	egress "github.com/opengent7/opengent/server/internal/egress/policy"
)

func TestNormalizeBaseURL(t *testing.T) {
	for in, want := range map[string]string{
		"":                                 "",
		"https://llm.example.com/v1/":      "https://llm.example.com/v1",
		" http://10.0.0.1:8000/anthropic ": "http://10.0.0.1:8000/anthropic",
	} {
		if got, err := NormalizeBaseURL(in); err != nil || got != want {
			t.Errorf("%q: got %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"llm.example.com", "ftp://x", "https://", "https://a/?k=v", "https://user:pw@a/", "https://a/#x"} {
		if _, err := NormalizeBaseURL(bad); !errors.Is(err, ErrInvalidBaseURL) {
			t.Errorf("%q must be rejected", bad)
		}
	}
}

// 红线地址（AGENTS.md §3.6）：云元数据与链路本地地址的各种写法都拒绝，错误可判定为 egress.ErrForbiddenDestination；回环与内网照常允许。
func TestNormalizeBaseURLForbidden(t *testing.T) {
	for _, bad := range []string{
		"http://169.254.169.254/latest/meta-data",
		"http://169.254.169.254.:80/",
		"http://[::ffff:169.254.169.254]/",
		"http://[fd00:ec2::254]/",
		"http://100.100.100.200/",
		"http://metadata.google.internal/computeMetadata/v1",
		"http://Metadata.Google.Internal./",
		"http://2852039166/",
		"http://0251.0376.0251.0376/",
		"http://0xa9fea9fe/",
		"http://169.254.43518/",
		"http://[fe80::1%25en0]/",
		"http://0.0.0.0:8080/",
	} {
		_, err := NormalizeBaseURL(bad)
		if !errors.Is(err, ErrForbiddenBaseURL) || !errors.Is(err, egress.ErrForbiddenDestination) {
			t.Errorf("%q: got %v, want ErrForbiddenBaseURL", bad, err)
		}
	}
	for _, ok := range []string{"http://127.0.0.1:3000/v1", "http://localhost:8080", "http://10.0.0.1/v1", "https://169-254-169-254.example.com"} {
		if _, err := NormalizeBaseURL(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
}

func TestNormalizeProviderModels(t *testing.T) {
	got, err := NormalizeProviderModels([]ProviderModel{{Slug: " glm-5 ", Name: " GLM "}, {Slug: "b"}})
	if err != nil || got[0].Slug != "glm-5" || got[0].Name != "GLM" || len(got) != 2 {
		t.Fatalf("got %v %v", got, err)
	}
	many := make([]ProviderModel, MaxProviderModels+1)
	for i := range many {
		many[i].Slug = strings.Repeat("m", i+1)
	}
	for name, models := range map[string][]ProviderModel{
		"empty":     nil,
		"too many":  many,
		"blank":     {{Slug: " "}},
		"spaces":    {{Slug: "a b"}},
		"quote":     {{Slug: `a"b`}},
		"duplicate": {{Slug: "a"}, {Slug: "a "}},
		"long name": {{Slug: "a", Name: strings.Repeat("n", 129)}},
	} {
		if _, err := NormalizeProviderModels(models); !errors.Is(err, ErrInvalidProviderModel) {
			t.Errorf("%s must be rejected: %v", name, err)
		}
	}
}

func TestValidateAPIKeyAndType(t *testing.T) {
	if ValidateAPIKey("sk-abc") != nil || ValidateAPIKey("") == nil || ValidateAPIKey("a b") == nil || ValidateAPIKey("a\nb") == nil {
		t.Fatal("api key validation")
	}
	if ValidateModelProviderType("openai") != nil || ValidateModelProviderType("anthropic") != nil || ValidateModelProviderType("gemini") == nil {
		t.Fatal("type validation")
	}
}
