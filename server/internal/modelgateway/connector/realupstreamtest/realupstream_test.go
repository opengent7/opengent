package realupstreamtest

import (
	"bufio"
	"errors"
	"strings"
	"testing"

	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

func TestAnswerStreamScannerFailure(t *testing.T) {
	reply := "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\ndata: [DONE]\n\n"
	for _, tc := range []struct {
		name    string
		body    string
		wantErr error
	}{
		{name: "normal stream", body: reply},
		{name: "oversized line after terminal", body: reply + "data: " + strings.Repeat("x", 4*1024*1024), wantErr: bufio.ErrTooLong},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer, err := Answer(wire.Chat, true, tc.body)
			if answer != "hello" || !errors.Is(err, tc.wantErr) {
				t.Fatalf("answer=%q, error=%v; want hello and %v", answer, err, tc.wantErr)
			}
			if err != nil && strings.Contains(err.Error(), strings.Repeat("x", 32)) {
				t.Fatal("scanner error contains reply content")
			}
		})
	}
}
