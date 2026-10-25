package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestShortArtifactErrorPreservesValidUTF8(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{name: "nil", want: "unknown error"},
		{name: "short", err: errors.New("build failed"), want: "build failed"},
		{name: "ascii limit", err: errors.New(strings.Repeat("x", 501)), want: strings.Repeat("x", 500)},
		{name: "multibyte boundary", err: errors.New(strings.Repeat("失", 167)), want: strings.Repeat("失", 166)},
		{name: "mixed boundary", err: errors.New(strings.Repeat("x", 499) + "失败"), want: strings.Repeat("x", 499)},
		{name: "invalid input", err: errors.New("failed: \xff"), want: "failed: �"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := shortArtifactError(tt.err)
			if got != tt.want || !utf8.ValidString(got) || len(got) > 500 {
				t.Fatalf("shortArtifactError() = %q, want %q (valid UTF-8, at most 500 bytes)", got, tt.want)
			}
		})
	}
}

func TestShortArtifactErrorRedactsDownloadCredentials(t *testing.T) {
	const downloadURL = "https://registry.example/package.tgz?token=secret-download-token"
	for _, tt := range []struct {
		name  string
		cause error
		want  string
	}{
		{name: "transport failure", cause: errors.New("connection refused"), want: "artifact HTTP request failed"},
		{name: "nested url", cause: fmt.Errorf("redirect failed: %s", downloadURL), want: "artifact HTTP request failed"},
		{name: "canceled", cause: context.Canceled, want: "artifact HTTP request canceled"},
		{name: "deadline", cause: context.DeadlineExceeded, want: "artifact HTTP request deadline exceeded"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := fmt.Errorf("download agent@1.0: %w", &url.Error{Op: "Get", URL: downloadURL, Err: tt.cause})
			if got := shortArtifactError(err); got != tt.want {
				t.Fatalf("shortArtifactError() = %q, want %q", got, tt.want)
			}
		})
	}
}
