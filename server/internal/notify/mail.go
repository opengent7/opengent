package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strings"
	"sync"
	"time"
)

type Message struct {
	To      string
	Subject string
	Body    string
}

type Mailer interface {
	Send(ctx context.Context, msg Message) error
}

type BatchMailer interface {
	SendMany(ctx context.Context, recipients []string, subject, body string) (sent, failed int, err error)
}

type SMTPConfig struct {
	Addr       string
	From       string
	Username   string
	Password   string
	RequireTLS bool
	Timeout    time.Duration
}

type SMTPMailer struct {
	cfg       SMTPConfig
	host      string
	from      *mail.Address
	tlsConfig *tls.Config
}

func NewSMTPMailer(cfg SMTPConfig) (*SMTPMailer, error) {
	host, _, err := net.SplitHostPort(cfg.Addr)
	if err != nil {
		return nil, fmt.Errorf("mail.smtp_addr: %w", err)
	}
	from, err := mail.ParseAddress(cfg.From)
	if err != nil {
		return nil, fmt.Errorf("mail.from: %w", err)
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 15 * time.Second
	}
	return &SMTPMailer{cfg: cfg, host: host, from: from}, nil
}

var errHeaderInjection = errors.New("header value contains a line break")

type smtpSession struct {
	conn       net.Conn
	client     *smtp.Client
	stopCancel chan struct{}
	closeOnce  sync.Once
}

func (s *smtpSession) close() {
	s.closeOnce.Do(func() {
		close(s.stopCancel)
		if s.client != nil {
			_ = s.client.Close()
		}
		if s.conn != nil {
			_ = s.conn.Close()
		}
	})
}

func (s *smtpSession) setDeadline(ctx context.Context, timeout time.Duration) {
	dl := time.Now().Add(timeout)
	if ctxDL, ok := ctx.Deadline(); ok && ctxDL.Before(dl) {
		dl = ctxDL
	}
	_ = s.conn.SetDeadline(dl)
}

func (m *SMTPMailer) effectiveTLSConfig() *tls.Config {
	if m.tlsConfig != nil {
		cfg := m.tlsConfig.Clone()
		if cfg.ServerName == "" {
			cfg.ServerName = m.host
		}
		if cfg.MinVersion < tls.VersionTLS12 {
			cfg.MinVersion = tls.VersionTLS12
		}
		return cfg
	}
	return &tls.Config{ServerName: m.host, MinVersion: tls.VersionTLS12}
}

func (m *SMTPMailer) openSession(ctx context.Context) (*smtpSession, error) {
	opCtx, cancel := context.WithTimeout(ctx, m.cfg.Timeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(opCtx, "tcp", m.cfg.Addr)
	if err != nil {
		return nil, fmt.Errorf("dial smtp: %w", err)
	}
	sess := &smtpSession{
		conn:       conn,
		stopCancel: make(chan struct{}),
	}
	sess.setDeadline(ctx, m.cfg.Timeout)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-sess.stopCancel:
		}
	}()
	c, err := smtp.NewClient(conn, m.host)
	if err != nil {
		sess.close()
		return nil, fmt.Errorf("smtp handshake: %w", err)
	}
	sess.client = c
	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(m.effectiveTLSConfig()); err != nil {
			sess.close()
			return nil, fmt.Errorf("starttls: %w", err)
		}
	} else if m.cfg.RequireTLS {
		sess.close()
		return nil, errors.New("smtp server does not support STARTTLS")
	}
	if m.cfg.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", m.cfg.Username, m.cfg.Password, m.host)); err != nil {
			sess.close()
			return nil, fmt.Errorf("smtp auth: %w", err)
		}
	}
	return sess, nil
}

func (m *SMTPMailer) Send(ctx context.Context, msg Message) error {
	to, err := mail.ParseAddress(msg.To)
	if err != nil {
		return fmt.Errorf("recipient: %w", err)
	}
	if strings.ContainsAny(msg.Subject, "\r\n") {
		return errHeaderInjection
	}
	ctx, cancel := context.WithTimeout(ctx, m.cfg.Timeout)
	defer cancel()
	sess, err := m.openSession(ctx)
	if err != nil {
		return err
	}
	defer sess.close()
	c := sess.client
	if err := c.Mail(m.from.Address); err != nil {
		return fmt.Errorf("smtp MAIL: %w", err)
	}
	if err := c.Rcpt(to.Address); err != nil {
		return fmt.Errorf("smtp RCPT: %w", err)
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("smtp DATA: %w", err)
	}
	if _, err := w.Write(m.compose(to, msg)); err != nil {
		return fmt.Errorf("write message: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp end of data: %w", err)
	}
	return c.Quit()
}

func shouldRetryReusedMailErr(err error) bool {
	var tpErr *textproto.Error
	if errors.As(err, &tpErr) {
		return tpErr.Code == 421
	}
	return true
}

func (m *SMTPMailer) SendMany(ctx context.Context, recipients []string, subject, body string) (sent, failed int, err error) {
	if len(recipients) == 0 {
		return 0, 0, nil
	}
	if strings.ContainsAny(subject, "\r\n") {
		return 0, len(recipients), errHeaderInjection
	}
	var firstErr error
	valid := make([]*mail.Address, 0, len(recipients))
	for _, r := range recipients {
		to, perr := mail.ParseAddress(r)
		if perr != nil {
			failed++
			if firstErr == nil {
				firstErr = fmt.Errorf("recipient: %w", perr)
			}
			continue
		}
		valid = append(valid, to)
	}
	if len(valid) == 0 {
		return 0, failed, firstErr
	}

	encodedSubject := mime.QEncoding.Encode("utf-8", subject)
	encodedBody := encodeBase64Body(body)

	var (
		sess       *smtpSession
		sentOnSess int
	)
	dropSession := func() {
		if sess != nil {
			sess.close()
			sess = nil
		}
		sentOnSess = 0
	}
	defer dropSession()

	for i, to := range valid {
		if cerr := ctx.Err(); cerr != nil {
			failed += len(valid) - i
			if firstErr == nil {
				firstErr = cerr
			}
			break
		}
		if sess == nil {
			s, oerr := m.openSession(ctx)
			if oerr != nil {
				failed += len(valid) - i
				if firstErr == nil {
					firstErr = oerr
				}
				break
			}
			sess = s
			sentOnSess = 0
		}
		sess.setDeadline(ctx, m.cfg.Timeout)

		mailErr := sess.client.Mail(m.from.Address)
		if mailErr != nil && sentOnSess > 0 && ctx.Err() == nil && shouldRetryReusedMailErr(mailErr) {
			dropSession()
			s, oerr := m.openSession(ctx)
			if oerr != nil {
				failed += len(valid) - i
				if firstErr == nil {
					firstErr = oerr
				}
				break
			}
			sess = s
			sentOnSess = 0
			sess.setDeadline(ctx, m.cfg.Timeout)
			mailErr = sess.client.Mail(m.from.Address)
		}
		if mailErr != nil {
			failed++
			if firstErr == nil {
				firstErr = fmt.Errorf("smtp MAIL: %w", mailErr)
			}
			if ctx.Err() != nil || sess.client.Reset() != nil {
				dropSession()
			}
			continue
		}
		if rerr := sess.client.Rcpt(to.Address); rerr != nil {
			failed++
			if firstErr == nil {
				firstErr = fmt.Errorf("smtp RCPT: %w", rerr)
			}
			if ctx.Err() != nil || sess.client.Reset() != nil {
				dropSession()
			}
			continue
		}
		w, derr := sess.client.Data()
		if derr != nil {
			failed++
			if firstErr == nil {
				firstErr = fmt.Errorf("smtp DATA: %w", derr)
			}
			if ctx.Err() != nil || sess.client.Reset() != nil {
				dropSession()
			}
			continue
		}
		if _, werr := w.Write(m.composeEncoded(to, encodedSubject, encodedBody)); werr != nil {
			failed++
			if firstErr == nil {
				firstErr = fmt.Errorf("write message: %w", werr)
			}
			dropSession()
			continue
		}
		if cerr := w.Close(); cerr != nil {
			failed++
			if firstErr == nil {
				firstErr = fmt.Errorf("smtp end of data: %w", cerr)
			}
			if ctx.Err() != nil || sess.client.Reset() != nil {
				dropSession()
			}
			continue
		}
		sent++
		sentOnSess++
		if i < len(valid)-1 {
			if ctx.Err() != nil || sess.client.Reset() != nil {
				dropSession()
			}
		}
	}
	if sess != nil {
		sess.setDeadline(ctx, m.cfg.Timeout)
		_ = sess.client.Quit()
		dropSession()
	}
	return sent, failed, firstErr
}

func encodeBase64Body(body string) string {
	var b strings.Builder
	enc := base64.StdEncoding.EncodeToString([]byte(body))
	for len(enc) > 76 {
		b.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc + "\r\n")
	return b.String()
}

func (m *SMTPMailer) compose(to *mail.Address, msg Message) []byte {
	return m.composeEncoded(to, mime.QEncoding.Encode("utf-8", msg.Subject), encodeBase64Body(msg.Body))
}

func (m *SMTPMailer) composeEncoded(to *mail.Address, encodedSubject, encodedBody string) []byte {
	var b bytes.Buffer
	var id [12]byte
	_, _ = rand.Read(id[:])
	headers := [][2]string{
		{"From", m.from.String()},
		{"To", to.String()},
		{"Subject", encodedSubject},
		{"Date", time.Now().UTC().Format(time.RFC1123Z)},
		{"Message-ID", "<" + hex.EncodeToString(id[:]) + "@" + m.host + ">"},
		{"MIME-Version", "1.0"},
		{"Content-Type", "text/plain; charset=utf-8"},
		{"Content-Transfer-Encoding", "base64"},
	}
	for _, h := range headers {
		b.WriteString(h[0] + ": " + h[1] + "\r\n")
	}
	b.WriteString("\r\n")
	b.WriteString(encodedBody)
	return b.Bytes()
}
