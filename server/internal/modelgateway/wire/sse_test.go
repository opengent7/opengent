package wire

import (
	"errors"
	"strings"
	"testing"
)

func TestReadSSEEventLimit(t *testing.T) {
	for _, tc := range []struct {
		name string
		size int
		end  string
		over bool
	}{
		{name: "large multiline", size: 2 << 20, end: "\n\n"},
		{name: "at limit", size: maxSSELine, end: "\n\n"},
		{name: "at limit EOF", size: maxSSELine},
		{name: "over limit", size: maxSSELine + 1, end: "\n\n", over: true},
		{name: "over limit EOF", size: maxSSELine + 1, over: true},
		{name: "empty data line exceeds limit", size: maxSSELine, end: "\ndata:\n\n", over: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Each data line fits the existing line limit. Only the joined event
			// (including the separating newline) can exceed it.
			first := "SECRET_EVENT_" + strings.Repeat("x", tc.size/2-len("SECRET_EVENT_"))
			second := strings.Repeat("y", tc.size-len(first)-1)
			stream := "event: answer\ndata: " + first + "\ndata: " + second + tc.end
			calls := 0
			err := ReadSSE(strings.NewReader(stream), func(event, data string) error {
				calls++
				if event != "answer" || len(data) != tc.size || data[len(first)] != '\n' {
					t.Errorf("unexpected event %q with %d bytes", event, len(data))
				} else if data[:len(first)] != first || data[len(first)+1:] != second {
					t.Error("event data changed")
				}
				return nil
			})
			if tc.over {
				if !errors.Is(err, ErrSSEEventTooLarge) || err.Error() != "SSE event exceeds gateway limit" {
					t.Fatalf("expected fixed oversized event error, got %v", err)
				}
				if calls != 0 {
					t.Fatalf("oversized event was delivered %d times", calls)
				}
			} else if err != nil || calls != 1 {
				t.Fatalf("normal event: calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestReadSSELargeSingleLine(t *testing.T) {
	// Keep accepting a line just below the scanner limit, including its
	// "data: " prefix and terminating newline.
	part := strings.Repeat("x", maxSSELine-len("data: \n")-1)
	calls := 0
	err := ReadSSE(strings.NewReader("data: "+part+"\n\n"), func(_, data string) error {
		calls++
		if data != part {
			t.Error("large single-line event changed")
		}
		return nil
	})
	if err != nil || calls != 1 {
		t.Fatalf("large single-line event: calls=%d err=%v", calls, err)
	}
}

func TestReadSSEEventLimitResets(t *testing.T) {
	part := strings.Repeat("x", maxSSELine/2)
	stream := "event: first\ndata: " + part + "\n\nevent: second\ndata: " + part + "\ndata:\n\n"
	calls := 0
	err := ReadSSE(strings.NewReader(stream), func(event, data string) error {
		calls++
		if calls == 1 && (event != "first" || data != part) {
			t.Error("first event changed")
		}
		if calls == 2 && (event != "second" || data != part+"\n") {
			t.Error("second event changed")
		}
		return nil
	})
	if err != nil || calls != 2 {
		t.Fatalf("independent events: calls=%d err=%v", calls, err)
	}
}

func TestReadSSEEmptyDataLines(t *testing.T) {
	var got []string
	err := ReadSSE(strings.NewReader("data:\ndata:\ndata: x\ndata:\n\ndata:\n\n"), func(_, data string) error {
		got = append(got, data)
		return nil
	})
	if err != nil || len(got) != 2 || got[0] != "\n\nx\n" || got[1] != "" {
		t.Fatalf("empty data lines: events=%q err=%v", got, err)
	}
}
