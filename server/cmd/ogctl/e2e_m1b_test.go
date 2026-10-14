package main

import (
	"strings"
	"testing"
)

func TestClientHello(t *testing.T) {
	b, err := clientHello("sni-test.e2e.example.org")
	if err != nil {
		t.Fatal(err)
	}
	if b[0] != 0x16 || !strings.Contains(string(b), "sni-test.e2e.example.org") {
		t.Fatalf("not a ClientHello with the SNI: % x", b[:8])
	}
}
