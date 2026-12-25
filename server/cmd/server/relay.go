package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/opengent7/opengent/server/internal/app/gatewayapp"
	"github.com/opengent7/opengent/server/internal/config"
)

func relayCommand(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "sign" {
		_, _ = fmt.Fprintln(stderr, "usage: opengent-server relay sign --name NAME [--csr-file FILE|-] [--out FILE|-] [--ca-out FILE] [--ttl 2160h] [--config FILE]")
		return 2
	}
	fs := flag.NewFlagSet("relay sign", flag.ContinueOnError)
	fs.SetOutput(stderr)
	name := fs.String("name", "", "relay name, the same as opengent-relay init --name (e.g. hk-1)")
	csrFile := fs.String("csr-file", "-", "CSR from opengent-relay init (PEM); - for stdin")
	out := fs.String("out", "-", "where to write the relay certificate (PEM); - for stdout")
	caOut := fs.String("ca-out", "", "optional: also write the platform CA certificate (PEM) for the relay's platform_ca_file")
	ttl := fs.Duration("ttl", 90*24*time.Hour, "certificate validity; the relay renews online with the same key")
	configFile := fs.String("config", "", "optional YAML config file; environment variables take precedence")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if err := relaySign(*name, *csrFile, *out, *caOut, *ttl, *configFile, stdin, stdout, stderr); err != nil {
		_, _ = fmt.Fprintln(stderr, "relay sign:", err)
		return 1
	}
	return 0
}

func relaySign(name, csrFile, out, caOut string, ttl time.Duration, configFile string, stdin io.Reader, stdout, stderr io.Writer) error {
	if ttl < 24*time.Hour || ttl > 366*24*time.Hour {
		return fmt.Errorf("--ttl must be between 24h and 8784h")
	}
	var csr []byte
	var err error
	if csrFile == "-" {
		csr, err = io.ReadAll(io.LimitReader(stdin, 64<<10))
	} else {
		csr, err = os.ReadFile(csrFile) //nolint:gosec // 路径来自命令行参数
	}
	if err != nil {
		return fmt.Errorf("read CSR: %w", err)
	}
	cfg, err := config.LoadServer(configFile)
	if err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	signed, err := gatewayapp.SignRelay(ctx, cfg, name, csr, ttl)
	if err != nil {
		return err
	}
	if out == "-" {
		if _, err := stdout.Write(signed.CertPEM); err != nil {
			return err
		}
	} else if err := os.WriteFile(out, signed.CertPEM, 0o644); err != nil { //nolint:gosec // 证书是公开内容
		return fmt.Errorf("write certificate: %w", err)
	}
	if caOut != "" {
		if err := os.WriteFile(caOut, signed.CAPEM, 0o644); err != nil { //nolint:gosec // CA 证书是公开内容
			return fmt.Errorf("write CA certificate: %w", err)
		}
	}
	_, err = fmt.Fprintf(stderr, "relay %s: certificate serial %s, expires %s\nspki_sha256=%s  (Gateway relay.peers[].spki_sha256)\nplatform_ca_fingerprint=%s  (relay platform_ca_fingerprint)\n",
		name, signed.Issued.Serial, signed.Issued.NotAfter.UTC().Format(time.RFC3339), signed.Issued.SPKISHA256, signed.CAFingerprint)
	return err
}
