package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRelayCommandUsage(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := relayCommand([]string{"renew"}, strings.NewReader(""), &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "relay sign") {
		t.Fatalf("unknown subcommand: %d %q", code, errOut.String())
	}
	errOut.Reset()
	if code := relayCommand([]string{"sign", "--name", "hk-1", "--ttl", "1h"}, strings.NewReader(""), &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "--ttl") {
		t.Fatalf("short ttl: %d %q", code, errOut.String())
	}
	if out.Len() != 0 {
		t.Fatal("nothing must be written to stdout on failure")
	}
}
