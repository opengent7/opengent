package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/opengent7/opengent/server/internal/config"
	"github.com/opengent7/opengent/server/internal/domain"
)

func runPlatformMultiCloud(c *client, env config.OGCTLEntrypoint, cat *opsCatalog, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, _ = fmt.Fprintln(stdout, `usage: ogctl platform multi-cloud <subcommand> [flags]

Subcommands:
  status  [--token-file FILE] [--compact]
          Read current multi-cloud rollout state, quarantined drivers, and blocker counters
  update  [--rollout disabled|upgrading|enabled|draining]
          [--quarantine-drivers d1,d2 | --clear-quarantine]
          --reason TEXT [--idempotency-key KEY]
          [--dry-run] [--yes] [--token-file FILE] [--compact]
          Controlled rollout transition or driver quarantine update (high risk: preview with --dry-run first, then pass --yes with an interactive session token from ogctl login or perform in admin-web)`)
		return nil
	}
	switch args[0] {
	case "status":
		return runPlatformMultiCloudStatus(c, env, cat, args[1:], stdin, stdout)
	case "update":
		return runPlatformMultiCloudUpdate(c, env, cat, args[1:], stdin, stdout)
	default:
		return fmt.Errorf("unknown multi-cloud subcommand %q (supported: status, update)", args[0])
	}
}

func runPlatformMultiCloudStatus(c *client, env config.OGCTLEntrypoint, cat *opsCatalog, args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("multi-cloud status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	tokenFile := fs.String("token-file", "", "read platform token from file")
	compact := fs.Bool("compact", false, "compact JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional arguments (%d extra argument(s))", fs.NArg())
	}
	op, ok := cat.platform["getMultiCloudRollout"]
	if !ok {
		return errors.New("getMultiCloudRollout is missing from embedded OpenAPI catalog")
	}
	ac, err := resolvePlatformAuth(env, *tokenFile)
	if err != nil {
		return err
	}
	return executeCall(c, ac, op, callOptions{
		TokenFile: *tokenFile,
		Compact:   *compact,
	}, stdin, stdout)
}

func runPlatformMultiCloudUpdate(c *client, env config.OGCTLEntrypoint, cat *opsCatalog, args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("multi-cloud update", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rolloutFlag := fs.String("rollout", "", "target rollout state: disabled|upgrading|enabled|draining")
	quarantineDrivers := fs.String("quarantine-drivers", "", "comma-separated sandbox driver keys to quarantine")
	clearQuarantine := fs.Bool("clear-quarantine", false, "clear all quarantined sandbox drivers")
	reason := fs.String("reason", "", "required audit reason for rollout or quarantine change")
	idemKey := fs.String("idempotency-key", "", "explicit Idempotency-Key header")
	dryRun := fs.Bool("dry-run", false, "preview resolved HTTP request without executing")
	yes := fs.Bool("yes", false, "confirm execution of this high-risk operation")
	tokenFile := fs.String("token-file", "", "read platform token from file")
	compact := fs.Bool("compact", false, "compact JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional arguments (%d extra argument(s); quote multi-word flag values such as --reason \"...\")", fs.NArg())
	}
	if err := validateDryRunFlagIntegrity(args, *dryRun); err != nil {
		return err
	}

	nextRollout := strings.TrimSpace(*rolloutFlag)
	rawDrivers := strings.TrimSpace(*quarantineDrivers)
	if rawDrivers != "" && *clearQuarantine {
		return errors.New("cannot specify both --quarantine-drivers and --clear-quarantine")
	}
	if nextRollout == "" && rawDrivers == "" && !*clearQuarantine {
		return errors.New("at least one of --rollout, --quarantine-drivers, or --clear-quarantine is required")
	}
	trimmedReason := strings.TrimSpace(*reason)
	if trimmedReason == "" {
		return errors.New("--reason is required for multi-cloud rollout and quarantine changes")
	}

	payload := map[string]any{
		"reason": trimmedReason,
	}
	if nextRollout != "" {
		r := domain.MultiCloudRollout(nextRollout)
		if !domain.ValidMultiCloudRollout(r) {
			return fmt.Errorf("invalid --rollout %q (supported: disabled, upgrading, enabled, draining)", nextRollout)
		}
		payload["rollout"] = string(r)
	}
	if *clearQuarantine {
		payload["quarantined_drivers"] = []string{}
	} else if rawDrivers != "" {
		var drivers []string
		for _, part := range strings.Split(rawDrivers, ",") {
			k := strings.TrimSpace(part)
			if k == "" {
				continue
			}
			if !domain.ValidSandboxDriverKey(k) {
				return fmt.Errorf("invalid driver key %q in --quarantine-drivers", k)
			}
			if !slices.Contains(drivers, k) {
				drivers = append(drivers, k)
			}
		}
		if len(drivers) == 0 {
			return errors.New("--quarantine-drivers must contain at least one driver key (or use --clear-quarantine)")
		}
		slices.Sort(drivers)
		payload["quarantined_drivers"] = drivers
	}

	op, ok := cat.platform["updateMultiCloudRollout"]
	if !ok {
		return errors.New("updateMultiCloudRollout is missing from embedded OpenAPI catalog")
	}
	ac, err := resolvePlatformAuth(env, *tokenFile)
	if err != nil {
		return err
	}

	if *dryRun {
		key := strings.TrimSpace(*idemKey)
		if key == "" && op.Idempotent {
			key = "ogctl-" + randHex(16)
		}
		hdrs := map[string]string{
			"Authorization": "Bearer " + redactToken(ac.Token),
			"Content-Type":  "application/json",
		}
		if key != "" {
			hdrs["Idempotency-Key"] = key
		}
		out := map[string]any{
			"dry_run":      true,
			"plane":        ac.Plane,
			"domain":       op.Domain,
			"operation":    op.ID,
			"risk":         op.Risk,
			"session_only": op.SessionOnly,
			"method":       op.Method,
			"url":          c.base + "/api/v1" + op.Path,
			"headers":      hdrs,
			"idempotent":   op.Idempotent,
			"body":         payload,
		}
		if op.SessionOnly && ac.TokenKind != "bearer_token" {
			out["warning"] = "updateMultiCloudRollout requires an interactive login session (cannot be executed with an API token); run with a session token from `ogctl login` or perform it in admin-web"
		}
		return writeJSON(stdout, out, *compact)
	}

	if !*yes {
		return fmt.Errorf("high-risk operation %s requires --yes (preview the resolved request first with --dry-run)", op.ID)
	}

	bodyRaw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return executeCall(c, ac, op, callOptions{
		TokenFile:      *tokenFile,
		Data:           string(bodyRaw),
		IdempotencyKey: *idemKey,
		Yes:            *yes,
		Compact:        *compact,
	}, stdin, stdout)
}

func runTenantReclaimable(c *client, env config.OGCTLEntrypoint, cat *opsCatalog, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		_, _ = fmt.Fprintln(stdout, `usage: ogctl tenant reclaimable [list] (--target TARGET_ID | --all-targets) [--tenant SLUG|ID] [--token-file FILE] [--compact]

List leftover reclaimable resources (retired BYOC VMs, manual recovery volumes, orphan cleanups, unreconciled transitions, and quarantined node leases) on a tenant target or across all tenant-owned targets.`)
		return nil
	}
	flagArgs := args
	if len(args) > 0 && args[0] == "list" {
		flagArgs = args[1:]
	}
	fs := flag.NewFlagSet("reclaimable", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	targetFlag := fs.String("target", "", "target ID (tgt_...)")
	allTargets := fs.Bool("all-targets", false, "aggregate reclaimable resources across all tenant-owned targets")
	tenantFlag := fs.String("tenant", "", "target tenant slug or ID")
	tokenFile := fs.String("token-file", "", "read tenant token from file")
	compact := fs.Bool("compact", false, "compact JSON output")
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}

	targetID := strings.TrimSpace(*targetFlag)
	extraStart := 0
	if targetID == "" && !*allTargets && fs.NArg() > 0 {
		targetID = strings.TrimSpace(fs.Arg(0))
		extraStart = 1
	}
	if fs.NArg() > extraStart {
		return fmt.Errorf("unexpected positional arguments (%d extra argument(s))", fs.NArg()-extraStart)
	}
	if targetID != "" && *allTargets {
		return errors.New("cannot specify both --target and --all-targets")
	}
	if targetID == "" && !*allTargets {
		return errors.New("--target <tgt_...> or --all-targets is required")
	}

	ac, err := resolveTenantAuth(env, *tenantFlag, *tokenFile)
	if err != nil {
		return err
	}

	if targetID != "" {
		op, ok := cat.tenant["listTargetReclaimablePlacements"]
		if !ok {
			return errors.New("listTargetReclaimablePlacements is missing from embedded OpenAPI catalog")
		}
		return executeCall(c, ac, op, callOptions{
			Tenant:    *tenantFlag,
			TokenFile: *tokenFile,
			Params:    []string{"target=" + targetID},
			Compact:   *compact,
		}, stdin, stdout)
	}

	listResp := c.call(http.MethodGet, "/targets", nil, as(ac.Token, ac.Tenant))
	if listResp.err != nil {
		return fmt.Errorf("list targets: %w", listResp.err)
	}
	if listResp.status >= 400 {
		return formatAPIError("listTargets", listResp)
	}
	rawTargets, ok := listResp.body["items"].([]any)
	if !ok {
		return errors.New("unexpected listTargets response: missing items array")
	}
	items := make([]any, 0)
	var targetErrors []map[string]any
	checked := 0
	for _, entry := range rawTargets {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if pool, _ := m["pool"].(bool); pool {
			continue
		}
		tid, _ := m["id"].(string)
		if strings.TrimSpace(tid) == "" {
			continue
		}
		checked++
		resp := c.call(http.MethodGet, "/targets/"+url.PathEscape(tid)+"/reclaimable-placements", nil, as(ac.Token, ac.Tenant))
		if resp.err != nil {
			targetErrors = append(targetErrors, map[string]any{"target_id": tid, "error": resp.err.Error()})
			continue
		}
		if resp.status >= 400 {
			targetErrors = append(targetErrors, map[string]any{"target_id": tid, "error": formatAPIError("listTargetReclaimablePlacements", resp).Error()})
			continue
		}
		arr, ok := resp.body["items"].([]any)
		if !ok {
			targetErrors = append(targetErrors, map[string]any{"target_id": tid, "error": "unexpected listTargetReclaimablePlacements response: missing items array"})
			continue
		}
		items = append(items, arr...)
	}
	out := map[string]any{
		"tenant":          ac.Tenant,
		"targets_checked": checked,
		"total":           len(items),
		"items":           items,
	}
	if len(targetErrors) > 0 {
		out["errors"] = targetErrors
	}
	if err := writeJSON(stdout, out, *compact); err != nil {
		return err
	}
	if len(targetErrors) > 0 {
		return fmt.Errorf("list reclaimable placements failed on %d of %d target(s)", len(targetErrors), checked)
	}
	return nil
}
