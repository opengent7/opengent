package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"

	"github.com/opengent7/opengent/server/internal/config"
)

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func runPlaneCommand(c *client, env config.OGCTLEntrypoint, plane opsPlane, args []string) error {
	return runPlaneCommandIO(c, env, plane, args, os.Stdin, os.Stdout)
}

func runPlaneCommandIO(c *client, env config.OGCTLEntrypoint, plane opsPlane, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printPlaneUsage(stdout, plane)
		return nil
	}
	switch args[0] {
	case "doctor":
		return runDoctor(c, env, plane, args[1:], stdout)
	case "health":
		if plane != planePlatform {
			return errors.New("`health` is a platform command; use `ogctl tenant summary` for tenant triage")
		}
		return runPlatformHealth(c, env, args[1:], stdout)
	case "summary":
		if plane != planeTenant {
			return errors.New("`summary` is a tenant command; use `ogctl platform health` for platform triage")
		}
		return runTenantSummary(c, env, args[1:], stdout)
	case "domains":
		cat, err := loadOpsCatalog()
		if err != nil {
			return err
		}
		return runDomains(cat, plane, args[1:], stdout)
	case "ops":
		cat, err := loadOpsCatalog()
		if err != nil {
			return err
		}
		return runListOps(cat, plane, args[1:], stdout)
	case "describe":
		cat, err := loadOpsCatalog()
		if err != nil {
			return err
		}
		return runDescribe(cat, plane, args[1:], stdout)
	case "call":
		cat, err := loadOpsCatalog()
		if err != nil {
			return err
		}
		return runCall(c, env, cat, plane, args[1:], stdin, stdout)
	case "runtime":
		if plane != planePlatform {
			return errors.New("`runtime` is a platform command; use `ogctl platform runtime register --from-image ...`")
		}
		cat, err := loadOpsCatalog()
		if err != nil {
			return err
		}
		return runPlatformRuntime(c, env, cat, args[1:], stdin, stdout)
	case "multi-cloud":
		if plane != planePlatform {
			return errors.New("`multi-cloud` is a platform command; use `ogctl platform multi-cloud status|update`")
		}
		cat, err := loadOpsCatalog()
		if err != nil {
			return err
		}
		return runPlatformMultiCloud(c, env, cat, args[1:], stdin, stdout)
	case "reclaimable":
		if plane != planeTenant {
			return errors.New("`reclaimable` is a tenant command; use `ogctl tenant reclaimable --target <tgt_...>`")
		}
		cat, err := loadOpsCatalog()
		if err != nil {
			return err
		}
		return runTenantReclaimable(c, env, cat, args[1:], stdin, stdout)
	case "wait":
		if plane != planeTenant {
			return errors.New("`wait` polls tenant-scoped async operations (`op_...`); use `ogctl tenant wait <op_id>`")
		}
		return runWait(c, env, args[1:], stdout)
	default:
		printPlaneUsage(os.Stderr, plane)
		return fmt.Errorf("unknown %s subcommand %q", plane, args[0])
	}
}

func printPlaneUsage(w io.Writer, plane opsPlane) {
	if plane == planePlatform {
		_, _ = fmt.Fprintln(w, `usage: ogctl platform <subcommand> [flags]

Platform super-admin operations (strictly uses OPENGENT_PLATFORM_TOKEN, never OPENGENT_TENANT_TOKEN):
  doctor    [--token-file FILE] [--compact]
            Verify connectivity, token kind, and super_admin identity
  health    [--days 7|30] [--tz TZ] [--token-file FILE] [--compact]
            Composite read-only platform triage snapshot (overview, pending signups/relay renewals, builds, rollouts)
  domains   [--json]
            List platform ops domains and operation counts
  ops       [DOMAIN] [--query TEXT] [--read-only] [--write-only] [--json]
            List available platform operations with risk levels
  describe  <operationId> [--json]
            Inspect exact OpenAPI parameters, schema, and example for an operation
  call      <operationId> [-p k=v]... [-d JSON|@FILE] [--file PATH] [-o FILE]
            [--all-pages] [--max-pages N] [--idempotency-key KEY]
            [--dry-run] [--yes] [--token-file FILE] [--compact]
  runtime   register --from-image <ref@sha256:...> [--manifest-file FILE]
            [--version VER] [--no-auto-verify] [--idempotency-key KEY]
            [--dry-run] [--token-file FILE] [--compact]
            Register a Runtime version from OCI image labels or runtime.json
  multi-cloud <status|update> [flags]
            Inspect multi-cloud rollout blockers or perform a guarded rollout/quarantine update`)
		return
	}
	_, _ = fmt.Fprintln(w, `usage: ogctl tenant <subcommand> [flags]

Tenant management operations (strictly uses OPENGENT_TENANT_TOKEN + OPENGENT_TENANT/--tenant, never OPENGENT_PLATFORM_TOKEN):
  doctor    [--tenant SLUG|ID] [--token-file FILE] [--compact]
            Verify connectivity, tenant access, token kind (recommends ogsa_ service account), and warn if super_admin
  summary   [--tenant SLUG|ID] [--token-file FILE] [--compact]
            Composite read-only tenant triage snapshot (tenant, system status, instance stats, quotas, pending egress, ops)
  domains   [--json]
            List tenant ops domains and operation counts
  ops       [DOMAIN] [--query TEXT] [--read-only] [--write-only] [--json]
            List available tenant operations with risk levels
  describe  <operationId> [--json]
            Inspect exact OpenAPI parameters, schema, and example for an operation
  call      <operationId> [--tenant SLUG|ID] [-p k=v]... [-d JSON|@FILE] [-o FILE]
            [--all-pages] [--max-pages N] [--wait] [--wait-timeout 5m]
            [--idempotency-key KEY] [--dry-run] [--yes] [--token-file FILE] [--compact]
  reclaimable [list] (--target TARGET_ID | --all-targets) [--tenant SLUG|ID] [--token-file FILE] [--compact]
            List leftover reclaimable resources on a tenant target or across all tenant-owned targets
  wait      <op_id> [--tenant SLUG|ID] [--timeout 5m] [--token-file FILE] [--compact]
            Poll an async operation until terminal state`)
}

func runDoctor(c *client, env config.OGCTLEntrypoint, plane opsPlane, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	tenantFlag := fs.String("tenant", "", "target tenant slug or ID")
	tokenFile := fs.String("token-file", "", "path to token file")
	compact := fs.Bool("compact", false, "compact JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var ac authContext
	var err error
	if plane == planePlatform {
		ac, err = resolvePlatformAuth(env, *tokenFile)
	} else {
		ac, err = resolveTenantAuth(env, *tenantFlag, *tokenFile)
	}
	if err != nil {
		return err
	}

	report := map[string]any{
		"plane":      plane,
		"base_url":   c.base,
		"token_kind": ac.TokenKind,
		"token_hint": redactToken(ac.Token),
	}
	var warnings []string

	health := c.call(http.MethodGet, "/healthz", nil)
	if health.err != nil {
		return fmt.Errorf("reach platform /healthz: %w", health.err)
	}
	report["health_status"] = health.status

	me := c.call(http.MethodGet, "/me", nil, as(ac.Token, ""))
	if me.err != nil {
		return fmt.Errorf("call /me: %w", me.err)
	}
	if me.status >= 400 {
		return formatAPIError("getMe", me)
	}
	user, _ := me.body["user"].(map[string]any)
	isSuperAdmin, _ := user["is_super_admin"].(bool)
	report["user"] = map[string]any{
		"id":             user["id"],
		"email":          user["email"],
		"name":           user["name"],
		"is_super_admin": isSuperAdmin,
	}

	if plane == planePlatform {
		if !isSuperAdmin {
			return errors.New("OPENGENT_PLATFORM_TOKEN does not belong to a super_admin user")
		}
		ov := c.call(http.MethodGet, "/platform/overview?days=7", nil, as(ac.Token, ""))
		if ov.err != nil {
			return fmt.Errorf("call /platform/overview: %w", ov.err)
		}
		if ov.status >= 400 {
			return formatAPIError("getPlatformOverview", ov)
		}
		report["platform_access"] = "ok"
	} else {
		report["tenant"] = ac.Tenant
		if isSuperAdmin {
			warnings = append(warnings, "OPENGENT_TENANT_TOKEN belongs to a super_admin user; for strict least-privilege isolation, issue a tenant-scoped service account key (ogsa_...) or a non-super-admin tenant admin token")
		}
		tResp := c.call(http.MethodGet, "/tenants/"+url.PathEscape(ac.Tenant), nil, as(ac.Token, ""))
		if tResp.err != nil {
			return fmt.Errorf("call /tenants/%s: %w", ac.Tenant, tResp.err)
		}
		if tResp.status >= 400 {
			return formatAPIError("getTenant", tResp)
		}
		report["tenant_info"] = map[string]any{
			"id":     tResp.body["id"],
			"slug":   tResp.body["slug"],
			"name":   tResp.body["name"],
			"status": tResp.body["status"],
		}
		if memberships, ok := me.body["tenants"].([]any); ok {
			tid, _ := tResp.body["id"].(string)
			tslug, _ := tResp.body["slug"].(string)
			for _, item := range memberships {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if m["id"] == tid || m["slug"] == tslug {
					report["tenant_role"] = m["role"]
					break
				}
			}
		}
		report["tenant_access"] = "ok"
	}

	if len(warnings) > 0 {
		report["warnings"] = warnings
	}
	report["ok"] = true
	return writeJSON(stdout, report, *compact)
}

const maxCompositeFetchConcurrency = 9

type compositeFetchSpec struct {
	key        string
	path       string
	withHeader bool
}

func fetchCompositeBatch(targets []compositeFetchSpec, fn func(compositeFetchSpec) any) []any {
	results := make([]any, len(targets))
	if len(targets) == 0 {
		return results
	}
	workers := min(len(targets), maxCompositeFetchConcurrency)
	jobs := make(chan int, len(targets))
	for i := range targets {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for idx := range jobs {
				results[idx] = fn(targets[idx])
			}
		}()
	}
	wg.Wait()
	return results
}

func runPlatformHealth(c *client, env config.OGCTLEntrypoint, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("health", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	days := fs.Int("days", 7, "overview trend window (7 or 30)")
	tz := fs.String("tz", "UTC", "IANA timezone for overview trend")
	tokenFile := fs.String("token-file", "", "path to token file")
	compact := fs.Bool("compact", false, "compact JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ac, err := resolvePlatformAuth(env, *tokenFile)
	if err != nil {
		return err
	}

	q := url.Values{}
	q.Set("days", fmt.Sprintf("%d", *days))
	if *tz != "" {
		q.Set("tz", *tz)
	}

	targets := []compositeFetchSpec{
		{key: "healthz", path: "/healthz"},
		{key: "overview", path: "/platform/overview?" + q.Encode()},
		{key: "pending_signups", path: "/signup-requests?status=pending&page_size=20"},
		{key: "pending_relay_certs", path: "/platform/relay-cert-renewals?status=pending&page_size=20"},
		{key: "recent_image_builds", path: "/platform/image-builds?page_size=10"},
		{key: "runtime_rollouts", path: "/runtime-rollouts?page_size=20"},
		{key: "runtimes", path: "/runtimes"},
		{key: "multi_cloud_rollout", path: "/platform/multi-cloud-rollout"},
		{key: "suspended_tenants", path: "/tenants?status=suspended&page_size=20&include_total=true"},
	}

	results := fetchCompositeBatch(targets, func(t compositeFetchSpec) any {
		r := c.call(http.MethodGet, t.path, nil, as(ac.Token, ""))
		if r.err != nil {
			return map[string]any{"error": r.err.Error()}
		}
		if r.status >= 400 {
			return map[string]any{"error": formatAPIError(t.path, r).Error()}
		}
		return r.body
	})

	out := make(map[string]any, 11)
	out["plane"] = planePlatform
	out["base_url"] = c.base
	for i, t := range targets {
		out[t.key] = results[i]
	}
	return writeJSON(stdout, out, *compact)
}

func runTenantSummary(c *client, env config.OGCTLEntrypoint, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("summary", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	tenantFlag := fs.String("tenant", "", "target tenant slug or ID")
	tokenFile := fs.String("token-file", "", "path to token file")
	compact := fs.Bool("compact", false, "compact JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ac, err := resolveTenantAuth(env, *tenantFlag, *tokenFile)
	if err != nil {
		return err
	}

	targets := []compositeFetchSpec{
		{key: "tenant", path: "/tenants/" + url.PathEscape(ac.Tenant), withHeader: false},
		{key: "system_status", path: "/system-status", withHeader: true},
		{key: "instance_stats", path: "/instance-stats", withHeader: true},
		{key: "quotas", path: "/quotas", withHeader: true},
		{key: "pending_egress_requests", path: "/egress-rule-requests?status=pending&page_size=20", withHeader: true},
		{key: "recent_operations", path: "/operations?page_size=10", withHeader: true},
	}

	results := fetchCompositeBatch(targets, func(t compositeFetchSpec) any {
		hdrTenant := ""
		if t.withHeader {
			hdrTenant = ac.Tenant
		}
		r := c.call(http.MethodGet, t.path, nil, as(ac.Token, hdrTenant))
		if r.err != nil {
			return map[string]any{"error": r.err.Error()}
		}
		if r.status >= 400 {
			return map[string]any{"error": formatAPIError(t.path, r).Error()}
		}
		return r.body
	})

	out := make(map[string]any, 9)
	out["plane"] = planeTenant
	out["base_url"] = c.base
	out["tenant_ref"] = ac.Tenant
	for i, t := range targets {
		out[t.key] = results[i]
	}
	return writeJSON(stdout, out, *compact)
}

func runDomains(cat *opsCatalog, plane opsPlane, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("domains", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}

	counts := map[string]int{}
	readCounts := map[string]int{}
	writeCounts := map[string]int{}
	for _, op := range cat.byPlane(plane) {
		counts[op.Domain]++
		if op.Risk == riskRead {
			readCounts[op.Domain]++
		} else {
			writeCounts[op.Domain]++
		}
	}
	names := make([]string, 0, len(counts))
	for d := range counts {
		names = append(names, d)
	}
	sort.Strings(names)

	if *asJSON {
		rows := make([]map[string]any, 0, len(names))
		for _, d := range names {
			rows = append(rows, map[string]any{
				"domain":      d,
				"total":       counts[d],
				"read":        readCounts[d],
				"write":       writeCounts[d],
				"description": domainDescriptions[plane][d],
			})
		}
		return writeJSON(stdout, map[string]any{"plane": plane, "domains": rows}, false)
	}

	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "DOMAIN\tTOTAL\tREAD\tWRITE\tDESCRIPTION")
	for _, d := range names {
		_, _ = fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%s\n", d, counts[d], readCounts[d], writeCounts[d], domainDescriptions[plane][d])
	}
	return tw.Flush()
}

func runListOps(cat *opsCatalog, plane opsPlane, args []string, stdout io.Writer) error {
	domainFilter := ""
	flagArgs := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		domainFilter = args[0]
		flagArgs = args[1:]
	}

	fs := flag.NewFlagSet("ops", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	query := fs.String("query", "", "substring match on operationId, path, or summary")
	readOnly := fs.Bool("read-only", false, "only list read operations")
	writeOnly := fs.Bool("write-only", false, "only list write/high-risk operations")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	if domainFilter == "" && fs.NArg() > 0 {
		domainFilter = fs.Arg(0)
	}

	q := strings.ToLower(strings.TrimSpace(*query))
	var list []opSpec
	for _, op := range cat.byPlane(plane) {
		if domainFilter != "" && op.Domain != domainFilter {
			continue
		}
		if *readOnly && op.Risk != riskRead {
			continue
		}
		if *writeOnly && op.Risk == riskRead {
			continue
		}
		if q != "" {
			hay := strings.ToLower(op.ID + " " + op.Domain + " " + op.Path + " " + op.Summary)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		list = append(list, op)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Domain != list[j].Domain {
			return list[i].Domain < list[j].Domain
		}
		return list[i].ID < list[j].ID
	})

	if *asJSON {
		rows := make([]map[string]any, 0, len(list))
		for _, op := range list {
			rows = append(rows, map[string]any{
				"operation":    op.ID,
				"domain":       op.Domain,
				"risk":         op.Risk,
				"session_only": op.SessionOnly,
				"method":       op.Method,
				"path":         op.Path,
				"idempotent":   op.Idempotent,
				"paginated":    op.HasPagination,
				"summary":      op.Summary,
			})
		}
		return writeJSON(stdout, map[string]any{"plane": plane, "count": len(rows), "operations": rows}, false)
	}

	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "DOMAIN\tOPERATION\tRISK\tMETHOD\tPATH\tSUMMARY")
	for _, op := range list {
		riskTag := string(op.Risk)
		if op.SessionOnly {
			riskTag = "session-only"
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", op.Domain, op.ID, riskTag, op.Method, op.Path, op.Summary)
	}
	return tw.Flush()
}

func runDescribe(cat *opsCatalog, plane opsPlane, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: ogctl %s describe <operationId> [--json]", plane)
	}
	opID := ""
	flagArgs := args
	if !strings.HasPrefix(args[0], "-") {
		opID = args[0]
		flagArgs = args[1:]
	}
	fs := flag.NewFlagSet("describe", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	_ = fs.Bool("json", false, "JSON output")
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	if opID == "" && fs.NArg() > 0 {
		opID = fs.Arg(0)
	}
	op, ok := cat.byPlane(plane)[opID]
	if !ok {
		return fmt.Errorf("unknown %s operation %q (run `ogctl %s ops --query %s`)", plane, opID, plane, opID)
	}

	bindName := "none"
	switch op.TenantBind {
	case tenantBindHeader:
		bindName = "X-OpenGent-Tenant"
	case tenantBindPath:
		bindName = "path:{tenant}"
	case tenantBindPool:
		bindName = "X-OpenGent-Tenant:platform-pool"
	}

	doc := map[string]any{
		"plane":                 op.Plane,
		"domain":                op.Domain,
		"operation":             op.ID,
		"method":                op.Method,
		"path":                  "/api/v1" + op.Path,
		"risk":                  op.Risk,
		"requires_yes":          op.Risk == riskHigh,
		"session_only":          op.SessionOnly,
		"idempotent":            op.Idempotent,
		"paginated":             op.HasPagination,
		"tenant_binding":        bindName,
		"request_content_type":  op.RequestContentType,
		"response_content_type": op.ResponseContentType,
		"summary":               op.Summary,
		"description":           op.Description,
		"path_params":           op.PathParams,
		"query_params":          op.QueryParams,
	}
	reqSchema, reqExample, err := describeOpRequest(op)
	if err != nil {
		return err
	}
	if reqSchema != nil {
		doc["request_schema"] = reqSchema
	}
	if reqExample != nil {
		doc["request_example"] = reqExample
	}
	return writeJSON(stdout, doc, false)
}

func isDryRunPreviewToken(arg string) bool {
	if arg == "--dry-run" || arg == "-dry-run" {
		return true
	}
	for _, prefix := range []string{"--dry-run=", "-dry-run="} {
		if val, ok := strings.CutPrefix(arg, prefix); ok {
			b, err := strconv.ParseBool(val)
			return err == nil && b
		}
	}
	return false
}

func validateDryRunFlagIntegrity(flagArgs []string, dryRun bool) error {
	if dryRun {
		return nil
	}
	for _, arg := range flagArgs {
		if isDryRunPreviewToken(arg) {
			return errors.New("standalone --dry-run flag was consumed as another flag's value; pass an explicit value or use --flag=value syntax")
		}
	}
	return nil
}

func runCall(c *client, env config.OGCTLEntrypoint, cat *opsCatalog, plane opsPlane, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: ogctl %s call <operationId> [flags]", plane)
	}
	opID := ""
	flagArgs := args
	if !strings.HasPrefix(args[0], "-") {
		opID = args[0]
		flagArgs = args[1:]
	}

	var opts callOptions
	var params stringSliceFlag
	fs := flag.NewFlagSet("call", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.Tenant, "tenant", "", "target tenant slug or ID (tenant plane only)")
	fs.StringVar(&opts.TokenFile, "token-file", "", "read plane token from file")
	fs.Var(&params, "param", "path or query parameter key=value (repeatable)")
	fs.Var(&params, "p", "shorthand for --param")
	fs.StringVar(&opts.Data, "data", "", "JSON request body or @file / @-")
	fs.StringVar(&opts.Data, "d", "", "shorthand for --data")
	fs.StringVar(&opts.UploadFile, "file", "", "binary file to upload (for non-JSON endpoints)")
	fs.StringVar(&opts.OutFile, "out", "", "write response body to file")
	fs.StringVar(&opts.OutFile, "o", "", "shorthand for --out")
	fs.StringVar(&opts.IdempotencyKey, "idempotency-key", "", "explicit Idempotency-Key header")
	fs.BoolVar(&opts.AllPages, "all-pages", false, "follow next_page_token and merge items")
	fs.IntVar(&opts.MaxPages, "max-pages", defaultMaxPages, "maximum pages when --all-pages is set")
	fs.BoolVar(&opts.Wait, "wait", false, "wait for returned async operation (op_...) to finish")
	fs.DurationVar(&opts.WaitTimeout, "wait-timeout", defaultWaitTimeout, "timeout for --wait")
	fs.BoolVar(&opts.DryRun, "dry-run", false, "preview resolved HTTP request without executing")
	fs.BoolVar(&opts.Yes, "yes", false, "confirm execution of high-risk write operations")
	fs.BoolVar(&opts.Compact, "compact", false, "compact single-line JSON output")
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	extraStart := 0
	if opID == "" && fs.NArg() > 0 {
		opID = fs.Arg(0)
		extraStart = 1
	}
	if fs.NArg() > extraStart {
		return fmt.Errorf("unexpected positional arguments (%d extra argument(s); place flags after operationId and quote multi-word flag values)", fs.NArg()-extraStart)
	}
	if err := validateDryRunFlagIntegrity(flagArgs, opts.DryRun); err != nil {
		return err
	}
	if opID == "" {
		return fmt.Errorf("usage: ogctl %s call <operationId> [flags]", plane)
	}
	if plane == planePlatform && strings.TrimSpace(opts.Tenant) != "" {
		return errors.New("--tenant cannot be used with `ogctl platform`; for platform tenant endpoints pass -p tenant=<slug|id>, or use `ogctl tenant` with OPENGENT_TENANT_TOKEN")
	}

	op, ok := cat.byPlane(plane)[opID]
	if !ok {
		otherPlane := planeTenant
		if plane == planeTenant {
			otherPlane = planePlatform
		}
		if _, inOther := cat.byPlane(otherPlane)[opID]; inOther {
			return fmt.Errorf("operation %s belongs to `ogctl %s`, not `ogctl %s` (strict plane/token isolation)", opID, otherPlane, plane)
		}
		return fmt.Errorf("unknown %s operation %q (run `ogctl %s ops --query %s`)", plane, opID, plane, opID)
	}

	var ac authContext
	var err error
	if plane == planePlatform {
		ac, err = resolvePlatformAuth(env, opts.TokenFile)
	} else {
		ac, err = resolveTenantAuth(env, opts.Tenant, opts.TokenFile)
	}
	if err != nil {
		return err
	}
	opts.Params = params
	return executeCall(c, ac, op, opts, stdin, stdout)
}

func runWait(c *client, env config.OGCTLEntrypoint, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: ogctl tenant wait <op_id> [--tenant SLUG|ID] [--timeout 5m]")
	}
	opID := ""
	flagArgs := args
	if !strings.HasPrefix(args[0], "-") {
		opID = args[0]
		flagArgs = args[1:]
	}
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	tenantFlag := fs.String("tenant", "", "target tenant slug or ID")
	tokenFile := fs.String("token-file", "", "path to token file")
	timeout := fs.Duration("timeout", defaultWaitTimeout, "maximum wait time")
	compact := fs.Bool("compact", false, "compact JSON")
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	extraStart := 0
	if opID == "" && fs.NArg() > 0 {
		opID = fs.Arg(0)
		extraStart = 1
	}
	if fs.NArg() > extraStart {
		return fmt.Errorf("unexpected positional arguments (%d extra argument(s))", fs.NArg()-extraStart)
	}
	if opID == "" {
		return errors.New("usage: ogctl tenant wait <op_id> [--tenant SLUG|ID] [--timeout 5m]")
	}
	ac, err := resolveTenantAuth(env, *tenantFlag, *tokenFile)
	if err != nil {
		return err
	}
	res, waitErr := waitForOperation(c, ac, ac.Tenant, opID, *timeout, defaultWaitInterval)
	if res != nil {
		if err := writeJSON(stdout, res, *compact); err != nil {
			return err
		}
	}
	return waitErr
}
