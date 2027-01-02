package notify

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"net/mail"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/opengent7/opengent/server/internal/domain"
)

func mustSelfSignedLocalTLS(t *testing.T) (*tls.Config, *tls.Config) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	serverTLS := &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: priv}},
		MinVersion:   tls.VersionTLS12,
	}
	clientTLS := &tls.Config{
		RootCAs:    pool,
		ServerName: "127.0.0.1",
		MinVersion: tls.VersionTLS12,
	}
	return serverTLS, clientTLS
}

type smtpReceivedMsg struct {
	rcptTo []string
	raw    string
}

type mockStartTLSSMTPServer struct {
	ln            net.Listener
	serverTLS     *tls.Config
	advertiseTLS  bool
	rejectRcpt    map[string]bool
	dropAfterMsgs int
	dropOnRcpt    string
	greetingDelay time.Duration
	cmdDelay      time.Duration

	tcpConns      atomic.Int64
	tlsHandshakes atomic.Int64
	authCalls     atomic.Int64
	rsetCalls     atomic.Int64
	totalMsgs     atomic.Int64

	mu       sync.Mutex
	received []smtpReceivedMsg
	wg       sync.WaitGroup
}

type mockStartTLSOpts struct {
	serverTLS     *tls.Config
	advertiseTLS  bool
	rejectRcpt    map[string]bool
	dropAfterMsgs int
	dropOnRcpt    string
	greetingDelay time.Duration
	cmdDelay      time.Duration
}

func startMockStartTLSSMTPServer(t *testing.T, opts mockStartTLSOpts) *mockStartTLSSMTPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	reject := opts.rejectRcpt
	if reject == nil {
		reject = map[string]bool{}
	}
	s := &mockStartTLSSMTPServer{
		ln:            ln,
		serverTLS:     opts.serverTLS,
		advertiseTLS:  opts.advertiseTLS,
		rejectRcpt:    reject,
		dropAfterMsgs: opts.dropAfterMsgs,
		dropOnRcpt:    opts.dropOnRcpt,
		greetingDelay: opts.greetingDelay,
		cmdDelay:      opts.cmdDelay,
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			s.wg.Add(1)
			go s.serveConn(conn)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		s.wg.Wait()
	})
	return s
}

func (s *mockStartTLSSMTPServer) serveConn(conn net.Conn) {
	defer s.wg.Done()
	defer func() { _ = conn.Close() }()
	s.tcpConns.Add(1)
	if s.greetingDelay > 0 {
		time.Sleep(s.greetingDelay)
	}
	r := bufio.NewReader(conn)
	w := bufio.NewWriter(conn)
	writeLine := func(line string) bool {
		if _, err := w.WriteString(line + "\r\n"); err != nil {
			return false
		}
		return w.Flush() == nil
	}
	if !writeLine("220 starttls.smtp.local ESMTP") {
		return
	}
	tlsActive := false
	msgsOnConn := 0
	var curRcpts []string
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		if s.cmdDelay > 0 {
			time.Sleep(s.cmdDelay)
		}
		trimmed := strings.TrimSpace(line)
		upper := strings.ToUpper(trimmed)
		switch {
		case strings.HasPrefix(upper, "EHLO"):
			if !writeLine("250-starttls.smtp.local") {
				return
			}
			if s.advertiseTLS && !tlsActive {
				if !writeLine("250-STARTTLS") {
					return
				}
			}
			if !writeLine("250 AUTH PLAIN") {
				return
			}
		case upper == "STARTTLS":
			if !s.advertiseTLS || s.serverTLS == nil {
				if !writeLine("454 TLS not available") {
					return
				}
				continue
			}
			if !writeLine("220 Ready to start TLS") {
				return
			}
			tconn := tls.Server(conn, s.serverTLS)
			if err := tconn.Handshake(); err != nil {
				return
			}
			s.tlsHandshakes.Add(1)
			conn = tconn
			r = bufio.NewReader(conn)
			w = bufio.NewWriter(conn)
			tlsActive = true
		case strings.HasPrefix(upper, "AUTH "):
			s.authCalls.Add(1)
			if !writeLine("235 2.7.0 OK") {
				return
			}
		case strings.HasPrefix(upper, "MAIL FROM:"):
			if s.dropAfterMsgs > 0 && msgsOnConn >= s.dropAfterMsgs {
				return
			}
			curRcpts = nil
			if !writeLine("250 2.1.0 OK") {
				return
			}
		case strings.HasPrefix(upper, "RCPT TO:"):
			addr := strings.Trim(strings.TrimSpace(trimmed[len("RCPT TO:"):]), "<>")
			if s.dropOnRcpt != "" && addr == s.dropOnRcpt {
				_ = writeLine("550 5.1.1 User unknown")
				return
			}
			if s.rejectRcpt[addr] {
				if !writeLine("550 5.1.1 User unknown") {
					return
				}
				continue
			}
			curRcpts = append(curRcpts, addr)
			if !writeLine("250 2.1.5 OK") {
				return
			}
		case upper == "RSET":
			s.rsetCalls.Add(1)
			curRcpts = nil
			if !writeLine("250 2.0.0 Reset OK") {
				return
			}
		case upper == "DATA":
			if !writeLine("354 Start mail input") {
				return
			}
			var body strings.Builder
			for {
				dl, derr := r.ReadString('\n')
				if derr != nil {
					return
				}
				if dl == ".\r\n" || dl == ".\n" {
					break
				}
				body.WriteString(dl)
			}
			msgsOnConn++
			s.totalMsgs.Add(1)
			s.mu.Lock()
			s.received = append(s.received, smtpReceivedMsg{
				rcptTo: append([]string(nil), curRcpts...),
				raw:    body.String(),
			})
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

func TestSMTPMailerSendManyStartTLSPrivacyAndReuse(t *testing.T) {
	t.Parallel()
	serverTLS, clientTLS := mustSelfSignedLocalTLS(t)
	srv := startMockStartTLSSMTPServer(t, mockStartTLSOpts{serverTLS: serverTLS, advertiseTLS: true})
	mailer, err := NewSMTPMailer(SMTPConfig{
		Addr:       srv.ln.Addr().String(),
		From:       "OpenGent <noreply@example.com>",
		Username:   "alerts",
		Password:   "secret-pw",
		RequireTLS: true,
		Timeout:    5 * time.Second,
	})
	require.NoError(t, err)
	mailer.tlsConfig = clientTLS

	recipients := makeBenchRecipients(25)
	code, errClass, err := SendAlertChannel(t.Context(), nil, mailer, domain.AlertChannelEmail, domain.AlertChannelConfig{
		Recipients: recipients,
	}, AlertPayload{
		ID:         "ald_tls",
		TenantID:   "tnt_tls",
		EventType:  domain.AlertEventBudgetExceeded,
		Severity:   "critical",
		Title:      "Budget threshold exceeded",
		Summary:    "Tenant exceeded 100% budget",
		OccurredAt: time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC),
	})
	require.NoError(t, err)
	require.Equal(t, 200, code)
	require.Empty(t, errClass)

	require.Equal(t, int64(1), srv.tcpConns.Load(), "must reuse 1 TCP connection for all 25 recipients")
	require.Equal(t, int64(1), srv.tlsHandshakes.Load(), "must perform 1 STARTTLS handshake")
	require.Equal(t, int64(1), srv.authCalls.Load(), "must perform 1 AUTH handshake")
	require.Equal(t, int64(24), srv.rsetCalls.Load(), "must RSET between recipients")
	require.Equal(t, int64(25), srv.totalMsgs.Load())

	msgIDs := make(map[string]struct{}, len(recipients))
	for i, rec := range srv.received {
		require.Equal(t, []string{recipients[i]}, rec.rcptTo, "each envelope must have exactly 1 RCPT TO")
		parsed, perr := mail.ReadMessage(strings.NewReader(rec.raw))
		require.NoError(t, perr)
		require.Equal(t, "<"+recipients[i]+">", parsed.Header.Get("To"))
		for j, other := range recipients {
			if j != i {
				require.NotContains(t, rec.raw, other, "recipient %d must not see recipient %d address", i, j)
			}
		}
		mid := parsed.Header.Get("Message-ID")
		require.NotEmpty(t, mid)
		msgIDs[mid] = struct{}{}
	}
	require.Len(t, msgIDs, 25, "each message must have a unique Message-ID")
}

func TestSMTPMailerSendManyEdgeCasesMatrix(t *testing.T) {
	t.Parallel()
	serverTLS, clientTLS := mustSelfSignedLocalTLS(t)

	t.Run("header_injection_rejects_all_without_dialing", func(t *testing.T) {
		srv := startMockStartTLSSMTPServer(t, mockStartTLSOpts{serverTLS: serverTLS, advertiseTLS: true})
		mailer, err := NewSMTPMailer(SMTPConfig{Addr: srv.ln.Addr().String(), From: "noreply@example.com"})
		require.NoError(t, err)
		mailer.tlsConfig = clientTLS

		sent, failed, serr := mailer.SendMany(t.Context(), []string{"a@example.com", "b@example.com"}, "bad\r\nBcc: x@y.z", "body")
		require.ErrorIs(t, serr, errHeaderInjection)
		require.Equal(t, 0, sent)
		require.Equal(t, 2, failed)
		require.Equal(t, int64(0), srv.tcpConns.Load())
	})

	t.Run("require_tls_fails_when_server_omits_starttls", func(t *testing.T) {
		srv := startMockStartTLSSMTPServer(t, mockStartTLSOpts{serverTLS: serverTLS, advertiseTLS: false})
		mailer, err := NewSMTPMailer(SMTPConfig{Addr: srv.ln.Addr().String(), From: "noreply@example.com", RequireTLS: true})
		require.NoError(t, err)

		sent, failed, serr := mailer.SendMany(t.Context(), []string{"a@example.com", "b@example.com"}, "ok", "body")
		require.Error(t, serr)
		require.Equal(t, 0, sent)
		require.Equal(t, 2, failed)
		require.Equal(t, int64(1), srv.tcpConns.Load())
	})

	t.Run("mixed_invalid_and_rejected_recipients_reuse_session", func(t *testing.T) {
		srv := startMockStartTLSSMTPServer(t, mockStartTLSOpts{
			serverTLS:    serverTLS,
			advertiseTLS: true,
			rejectRcpt:   map[string]bool{"rejected@example.com": true},
		})
		mailer, err := NewSMTPMailer(SMTPConfig{Addr: srv.ln.Addr().String(), From: "noreply@example.com", RequireTLS: true})
		require.NoError(t, err)
		mailer.tlsConfig = clientTLS

		code, errClass, serr := SendAlertChannel(t.Context(), nil, mailer, domain.AlertChannelEmail, domain.AlertChannelConfig{
			Recipients: []string{"ok1@example.com", "bad\r\n@example.com", "rejected@example.com", "ok2@example.com"},
		}, AlertPayload{EventType: domain.AlertEventTest, Severity: "warning", Title: "Check"})
		require.Equal(t, 200, code)
		require.Equal(t, "partial_mail_delivery_failed", errClass)
		require.True(t, errors.Is(serr, ErrAlertPermanent))
		require.Equal(t, int64(1), srv.tcpConns.Load())
		require.Equal(t, int64(2), srv.totalMsgs.Load())
	})

	t.Run("mid_batch_drop_after_recipient_error_reconnects_cleanly", func(t *testing.T) {
		srv := startMockStartTLSSMTPServer(t, mockStartTLSOpts{
			serverTLS:    serverTLS,
			advertiseTLS: true,
			dropOnRcpt:   "drop@example.com",
		})
		mailer, err := NewSMTPMailer(SMTPConfig{Addr: srv.ln.Addr().String(), From: "noreply@example.com", RequireTLS: true})
		require.NoError(t, err)
		mailer.tlsConfig = clientTLS

		sent, failed, serr := mailer.SendMany(t.Context(), []string{
			"u1@example.com", "u2@example.com", "drop@example.com", "u3@example.com", "u4@example.com",
		}, "Drop test", "body")
		require.Error(t, serr)
		require.Equal(t, 4, sent)
		require.Equal(t, 1, failed)
		require.Equal(t, int64(2), srv.tcpConns.Load(), "must reconnect once after mid-batch drop")
		require.Equal(t, int64(4), srv.totalMsgs.Load())
	})

	t.Run("mid_batch_server_max_msgs_drop_recovers_with_zero_failures", func(t *testing.T) {
		srv := startMockStartTLSSMTPServer(t, mockStartTLSOpts{
			serverTLS:     serverTLS,
			advertiseTLS:  true,
			dropAfterMsgs: 3,
		})
		mailer, err := NewSMTPMailer(SMTPConfig{Addr: srv.ln.Addr().String(), From: "noreply@example.com", RequireTLS: true})
		require.NoError(t, err)
		mailer.tlsConfig = clientTLS

		sent, failed, serr := mailer.SendMany(t.Context(), makeBenchRecipients(7), "Max msgs", "body")
		require.NoError(t, serr)
		require.Equal(t, 7, sent)
		require.Equal(t, 0, failed)
		require.Equal(t, int64(3), srv.tcpConns.Load())
		require.Equal(t, int64(7), srv.totalMsgs.Load())
	})

	t.Run("context_cancel_mid_batch_stops_and_counts_remaining_failed", func(t *testing.T) {
		srv := startMockStartTLSSMTPServer(t, mockStartTLSOpts{
			serverTLS:    serverTLS,
			advertiseTLS: true,
			cmdDelay:     40 * time.Millisecond,
		})
		mailer, err := NewSMTPMailer(SMTPConfig{Addr: srv.ln.Addr().String(), From: "noreply@example.com", RequireTLS: true, Timeout: 5 * time.Second})
		require.NoError(t, err)
		mailer.tlsConfig = clientTLS

		ctx, cancel := context.WithTimeout(t.Context(), 350*time.Millisecond)
		defer cancel()
		sent, failed, serr := mailer.SendMany(ctx, makeBenchRecipients(20), "Cancel test", "body")
		require.Error(t, serr)
		require.Equal(t, 20, sent+failed)
		require.Greater(t, failed, 0)
	})

	t.Run("survives_30s_alert_timeout_with_slow_greeting_and_50_recipients", func(t *testing.T) {
		srv := startMockStartTLSSMTPServer(t, mockStartTLSOpts{
			serverTLS:     serverTLS,
			advertiseTLS:  true,
			greetingDelay: 600 * time.Millisecond,
			cmdDelay:      10 * time.Millisecond,
		})
		mailer, err := NewSMTPMailer(SMTPConfig{Addr: srv.ln.Addr().String(), From: "noreply@example.com", Username: "u", Password: "p", RequireTLS: true, Timeout: 10 * time.Second})
		require.NoError(t, err)
		mailer.tlsConfig = clientTLS

		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		code, errClass, serr := SendAlertChannel(ctx, nil, mailer, domain.AlertChannelEmail, domain.AlertChannelConfig{
			Recipients: makeBenchRecipients(50),
		}, AlertPayload{EventType: domain.AlertEventBudgetExceeded, Severity: "critical", Title: "Slow greeting"})
		elapsed := time.Since(start)
		require.NoError(t, serr)
		require.Equal(t, 200, code)
		require.Empty(t, errClass)
		require.Equal(t, int64(1), srv.tcpConns.Load())
		require.Equal(t, int64(50), srv.totalMsgs.Load())
		require.Less(t, elapsed, 8*time.Second)
	})
}
