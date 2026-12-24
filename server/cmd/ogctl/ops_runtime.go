package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
)

func runPlatformRuntime(c *client, env config.OGCTLEntrypoint, cat *opsCatalog, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, _ = fmt.Fprintln(stdout, `usage: ogctl platform runtime <subcommand> [flags]

Subcommands:
  register  --from-image <ref@sha256:...> [--manifest-file FILE] [--version VER]
            [--no-auto-verify] [--idempotency-key KEY] [--dry-run]
            [--token-file FILE] [--compact]
            Idempotently register a Runtime version from OCI image labels or a local runtime.json manifest`)
		return nil
	}
	switch args[0] {
	case "register":
		return runPlatformRuntimeRegister(c, env, cat, args[1:], stdin, stdout)
	default:
		return fmt.Errorf("unknown runtime subcommand %q (supported: register)", args[0])
	}
}

func runPlatformRuntimeRegister(c *client, env config.OGCTLEntrypoint, cat *opsCatalog, args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("runtime register", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fromImage := fs.String("from-image", "", "digest-pinned OCI image reference (ref@sha256:...)")
	manifestFile := fs.String("manifest-file", "", "optional local runtime.json manifest file (or '-' for stdin)")
	versionOverride := fs.String("version", "", "optional runtime version override")
	noAutoVerify := fs.Bool("no-auto-verify", false, "skip automatic verification on register")
	idemKey := fs.String("idempotency-key", "", "explicit Idempotency-Key header")
	dryRun := fs.Bool("dry-run", false, "print the request without sending it")
	tokenFile := fs.String("token-file", "", "read platform token from file")
	compact := fs.Bool("compact", false, "compact JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	imageRef := strings.TrimSpace(*fromImage)
	if imageRef == "" && fs.NArg() > 0 {
		imageRef = strings.TrimSpace(fs.Arg(0))
	}
	if imageRef == "" {
		return errors.New("--from-image <ref@sha256:...> is required")
	}
	if err := domain.ValidateImageRef(imageRef); err != nil {
		return fmt.Errorf("invalid --from-image: %w", err)
	}

	payload := map[string]any{
		"image": imageRef,
	}
	if v := strings.TrimSpace(*versionOverride); v != "" {
		if err := domain.ValidateVersion(v); err != nil {
			return fmt.Errorf("invalid --version: %w", err)
		}
		payload["version"] = v
	}
	if *noAutoVerify {
		payload["auto_verify"] = false
	}
	if path := strings.TrimSpace(*manifestFile); path != "" {
		const maxManifestBytes = 64 << 10
		var raw []byte
		var err error
		if path == "-" {
			raw, err = io.ReadAll(io.LimitReader(stdin, maxManifestBytes+1))
		} else {
			info, statErr := os.Stat(path)
			if statErr != nil {
				return fmt.Errorf("stat --manifest-file %s: %w", path, statErr)
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("--manifest-file %s must be a regular file", path)
			}
			if info.Size() > maxManifestBytes {
				return fmt.Errorf("--manifest-file %s exceeds %d bytes", path, maxManifestBytes)
			}
			raw, err = os.ReadFile(path) //nolint:gosec // CLI 显式读取用户指定的 runtime.json 清单
		}
		if err != nil {
			return fmt.Errorf("read --manifest-file %s: %w", path, err)
		}
		if len(raw) > maxManifestBytes {
			return fmt.Errorf("--manifest-file %s exceeds %d bytes", path, maxManifestBytes)
		}
		m, err := domain.DecodeRuntimeManifestBase(raw)
		if err != nil {
			return fmt.Errorf("parse --manifest-file %s: %w", path, err)
		}
		var frags []domain.RuntimeCLIFragment
		if path != "-" {
			fragDir := filepath.Join(filepath.Dir(path), "runtime.d", "cli")
			if entries, rerr := os.ReadDir(fragDir); rerr == nil {
				for _, e := range entries {
					if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
						continue
					}
					fp := filepath.Join(fragDir, e.Name())
					finfo, serr := os.Stat(fp)
					if serr != nil {
						return fmt.Errorf("stat cli fragment %s: %w", fp, serr)
					}
					if !finfo.Mode().IsRegular() {
						continue
					}
					if finfo.Size() > domain.MaxRuntimeCLIFragmentBytes {
						return fmt.Errorf("cli fragment %s exceeds %d bytes", fp, domain.MaxRuntimeCLIFragmentBytes)
					}
					fraw, rdErr := os.ReadFile(fp) //nolint:gosec // 同目录离线清单片段
					if rdErr != nil {
						return fmt.Errorf("read cli fragment %s: %w", fp, rdErr)
					}
					frag, pErr := domain.ParseRuntimeCLIFragmentJSON(fraw)
					if pErr != nil {
						return fmt.Errorf("parse cli fragment %s: %w", fp, pErr)
					}
					frags = append(frags, frag)
				}
			} else if !os.IsNotExist(rerr) {
				return fmt.Errorf("read cli fragments for %s: %w", path, rerr)
			}
		}
		m, err = domain.MergeRuntimeCLIFragments(m, frags)
		if err != nil {
			return fmt.Errorf("merge cli fragments for %s: %w", path, err)
		}
		payload["manifest"] = m
	}

	bodyRaw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	op, ok := cat.platform["registerRuntimeFromImage"]
	if !ok {
		return errors.New("registerRuntimeFromImage is missing from embedded OpenAPI catalog")
	}
	ac, err := resolvePlatformAuth(env, *tokenFile)
	if err != nil {
		return err
	}
	return executeCall(c, ac, op, callOptions{
		TokenFile:      *tokenFile,
		Data:           string(bodyRaw),
		IdempotencyKey: *idemKey,
		DryRun:         *dryRun,
		Compact:        *compact,
	}, stdin, stdout)
}
