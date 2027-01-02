package notify

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opengent7/opengent/server/internal/domain"
)

type mockDelaySMTPServer struct {
	ln            net.Listener
	greetingDelay time.Duration
	cmdDelay      time.Duration

	handshakes atomic.Int64
	delivered  atomic.Int64

	mu       sync.Mutex
	messages []string
	wg       sync.WaitGroup
}

func startMockDelaySMTPServer(tb testing.TB, greetingDelay, cmdDelay time.Duration) *mockDelaySMTPServer {
	tb.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	s := &mockDelaySMTPServer{
		ln:            ln,
		greetingDelay: greetingDelay,
		cmdDelay:      cmdDelay,
	}
	s.wg.Add(1)
	go s.acceptLoop()
	tb.Cleanup(func() {
		_ = ln.Close()
		s.wg.Wait()
	})
	return s
}

func (s *mockDelaySMTPServer) addr() string { return s.ln.Addr().String() }

func (s *mockDelaySMTPServer) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go s.handleConn(conn)
	}
}

func (s *mockDelaySMTPServer) handleConn(conn net.Conn) {
	defer s.wg.Done()
	defer func() { _ = conn.Close() }()
	s.handshakes.Add(1)
	if s.greetingDelay > 0 {
		time.Sleep(s.greetingDelay)
	}
	w := bufio.NewWriter(conn)
	r := bufio.NewReader(conn)
	writeLine := func(line string) bool {
		if _, err := w.WriteString(line + "\r\n"); err != nil {
			return false
		}
		return w.Flush() == nil
	}
	if !writeLine("220 mock.smtp.local ESMTP") {
		return
	}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		if s.cmdDelay > 0 {
			time.Sleep(s.cmdDelay)
		}
		upper := strings.ToUpper(strings.TrimSpace(line))
		switch {
		case strings.HasPrefix(upper, "EHLO"):
			if !writeLine("250-mock.smtp.local") || !writeLine("250 AUTH PLAIN") {
				return
			}
		case strings.HasPrefix(upper, "HELO"):
			if !writeLine("250 mock.smtp.local") {
				return
			}
		case strings.HasPrefix(upper, "AUTH "):
			if !writeLine("235 2.7.0 Authentication successful") {
				return
			}
		case strings.HasPrefix(upper, "MAIL FROM:"):
			if !writeLine("250 2.1.0 OK") {
				return
			}
		case strings.HasPrefix(upper, "RCPT TO:"):
			if !writeLine("250 2.1.5 OK") {
				return
			}
		case upper == "RSET":
			if !writeLine("250 2.0.0 Reset OK") {
				return
			}
		case upper == "DATA":
			if !writeLine("354 Start mail input") {
				return
			}
			var msg strings.Builder
			for {
				dl, derr := r.ReadString('\n')
				if derr != nil {
					return
				}
				if dl == ".\r\n" || dl == ".\n" {
					break
				}
				msg.WriteString(dl)
			}
			if s.cmdDelay > 0 {
				time.Sleep(s.cmdDelay)
			}
			s.delivered.Add(1)
			s.mu.Lock()
			s.messages = append(s.messages, msg.String())
			s.mu.Unlock()
			if !writeLine("250 2.0.0 Queued") {
				return
			}
		case upper == "QUIT":
			_ = writeLine("221 2.0.0 Bye")
			return
		default:
			if !writeLine("502 Command not implemented") {
				return
			}
		}
	}
}

func makeBenchRecipients(n int) []string {
	out := make([]string, n)
	for i := range n {
		out[i] = fmt.Sprintf("ops-%02d@example.com", i)
	}
	return out
}

func BenchmarkSendAlertChannel_B5EmailBatch(b *testing.B) {
	payload := AlertPayload{
		ID:         "ald_b5",
		TenantID:   "tnt_b5",
		EventType:  domain.AlertEventBudgetExceeded,
		Severity:   "critical",
		Title:      "Monthly budget exceeded",
		Summary:    "Tenant reached 100% monthly token budget.",
		OccurredAt: time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC),
	}

	cases := []struct {
		name          string
		recipients    int
		greetingDelay time.Duration
		cmdDelay      time.Duration
		timeout       time.Duration
	}{
		{name: "N25_25ms_RTT", recipients: 25, greetingDelay: 25 * time.Millisecond, cmdDelay: 25 * time.Millisecond, timeout: 30 * time.Second},
		{name: "N50_25ms_RTT", recipients: 50, greetingDelay: 25 * time.Millisecond, cmdDelay: 25 * time.Millisecond, timeout: 30 * time.Second},
		{name: "N50_bad_100ms_greeting_30s_limit", recipients: 50, greetingDelay: 100 * time.Millisecond, cmdDelay: 25 * time.Millisecond, timeout: 30 * time.Second},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			srv := startMockDelaySMTPServer(b, tc.greetingDelay, tc.cmdDelay)
			mailer, err := NewSMTPMailer(SMTPConfig{
				Addr:     srv.addr(),
				From:     "OpenGent <noreply@example.com>",
				Username: "alerts",
				Password: "test-password",
				Timeout:  15 * time.Second,
			})
			if err != nil {
				b.Fatal(err)
			}
			cfg := domain.AlertChannelConfig{Recipients: makeBenchRecipients(tc.recipients)}

			var totalHandshakes, totalDelivered int64
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				srv.handshakes.Store(0)
				srv.delivered.Store(0)
				ctx, cancel := context.WithTimeout(b.Context(), tc.timeout)
				code, errClass, sendErr := SendAlertChannel(ctx, nil, mailer, domain.AlertChannelEmail, cfg, payload)
				cancel()
				if sendErr != nil || code != 200 || errClass != "" {
					b.Fatalf("SendAlertChannel failed: code=%d errClass=%q err=%v delivered=%d/%d",
						code, errClass, sendErr, srv.delivered.Load(), tc.recipients)
				}
				totalHandshakes += srv.handshakes.Load()
				totalDelivered += srv.delivered.Load()
			}
			b.StopTimer()
			b.ReportMetric(float64(totalHandshakes)/float64(b.N), "handshakes/op")
			b.ReportMetric(float64(totalDelivered)/float64(b.N), "delivered/op")
		})
	}
}
