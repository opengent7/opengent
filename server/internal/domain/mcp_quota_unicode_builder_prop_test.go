package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/opengent7/opengent/server/internal/pkg/proptest"
)

func TestPropMCPConfigValidation(t *testing.T) {
	proptest.Check(t, 250, func(t *testing.T, g *proptest.Gen) {
		transport := proptest.OneOf(g, "streamable_http", "sse")
		delivery := proptest.OneOf(g, "", MCPDeliveryDirect, MCPDeliveryGateway)
		pubHost := fmt.Sprintf("mcp-%s.example.com", strings.ToLower(g.AlphaNum(3, 8)))
		pubPath := "/" + strings.ToLower(g.AlphaNum(2, 10))
		pubURL := "https://" + pubHost + pubPath

		// Valid public HTTPS remote MCP spec MUST be accepted.
		validHdrs := []MCPValue{
			{Name: "Authorization", SecretID: "sec_" + g.AlphaNum(8, 12), Prefix: "Bearer "},
			{Name: "X-Custom-" + g.AlphaNum(2, 6), Value: g.AlphaNum(4, 16)},
		}
		validRemote := MCPConfig{
			Remote: &MCPRemote{
				URL:          pubURL,
				Transport:    transport,
				DeliveryMode: delivery,
				Headers:      validHdrs,
			},
		}
		if err := validRemote.Validate("remote"); err != nil {
			t.Fatalf("valid remote MCP config rejected (%+v): %v", validRemote.Remote, err)
		}

		// Gateway wire-format JSON round-trip preserves proxied mode.
		raw, err := json.Marshal(validRemote)
		if err != nil {
			t.Fatalf("marshal MCPConfig: %v", err)
		}
		var roundTripped MCPConfig
		if err := json.Unmarshal(raw, &roundTripped); err != nil {
			t.Fatalf("unmarshal MCPConfig: %v", err)
		}
		if roundTripped.Remote == nil || roundTripped.Remote.IsGatewayProxied() != validRemote.Remote.IsGatewayProxied() ||
			roundTripped.Remote.URL != pubURL {
			t.Fatalf("MCPConfig JSON round-trip mismatch: got %+v", roundTripped.Remote)
		}

		// Adversarial remote URLs: red-line/private/loopback/transition hosts, fragments, userinfo, non-https, control chars.
		badURLs := []string{
			// Non-HTTPS schemes
			"http://" + pubHost + pubPath,
			"ws://" + pubHost + pubPath,
			"wss://" + pubHost + pubPath,
			"ftp://" + pubHost + pubPath,
			"file:///etc/passwd",
			// Userinfo & fragments
			"https://user:pass@" + pubHost + pubPath,
			"https://user@" + pubHost + pubPath,
			pubURL + "#frag",
			pubURL + "#",
			// Control chars
			pubURL + "\r\nX-Inject: 1",
			pubURL + "\x00",
			// Red-line metadata & link-local
			"https://169.254.169.254/latest/meta-data",
			"https://169.254.170.2/v2/credentials",
			"https://100.100.100.200/latest/meta-data",
			"https://metadata.google.internal/computeMetadata/v1/",
			"https://[fe80::1]/mcp",
			"https://[fd00:ec2::254]/mcp",
			// Loopback & RFC1918 & CGNAT & ULA
			"https://127.0.0.1/mcp",
			"https://127.0.0.2/mcp",
			"https://localhost/mcp",
			"https://[::1]/mcp",
			"https://10.0.0.1/mcp",
			"https://172.16.0.1/mcp",
			"https://192.168.1.1/mcp",
			"https://100.64.0.1/mcp",
			"https://[fc00::1]/mcp",
			"https://[fd12:3456::1]/mcp",
			"https://0.0.0.0/mcp",
			// Transition & legacy IP encodings
			"https://[::ffff:127.0.0.1]/mcp",
			"https://[::ffff:169.254.169.254]/mcp",
			"https://[::ffff:10.0.0.1]/mcp",
			"https://[64:ff9b::10.0.0.1]/mcp",
			"https://[64:ff9b::169.254.169.254]/mcp",
			"https://[2002:0a00:0001::1]/mcp",
			"https://[2001:0000:4136:e378:8000:63bf:f5ff:fffe]/mcp",
			"https://2130706433/mcp",    // decimal 127.0.0.1
			"https://2852039166/mcp",    // decimal 169.254.169.254
			"https://0x7f000001/mcp",    // hex 127.0.0.1
			"https://0x0a000001/mcp",    // hex 10.0.0.1
			"https://0177.0.0.1/mcp",    // octal 127.0.0.1
			"https://127.1/mcp",         // shorthand loopback
			"https://169.254.43518/mcp", // shorthand metadata
		}
		badURL := proptest.OneOf(g, badURLs...)
		badCfg := MCPConfig{Remote: &MCPRemote{URL: badURL, Transport: transport, DeliveryMode: delivery}}
		if err := badCfg.Validate("remote"); err == nil || !errors.Is(err, ErrInvalidCapability) {
			t.Fatalf("adversarial MCP remote URL %q accepted or wrong error: %v", badURL, err)
		}

		// Forbidden hop-by-hop / framing headers MUST be rejected.
		forbiddenHdr := proptest.OneOf(g,
			"Connection", "Upgrade", "Proxy-Connection", "Keep-Alive",
			"Transfer-Encoding", "TE", "Trailer", "Host", "Content-Length", "Proxy-Authorization",
		)
		if g.Bool() {
			forbiddenHdr = strings.ToLower(forbiddenHdr)
		}
		badHdrCfg := MCPConfig{
			Remote: &MCPRemote{
				URL: pubURL, Transport: transport,
				Headers: []MCPValue{{Name: forbiddenHdr, Value: "v"}},
			},
		}
		if err := badHdrCfg.Validate("remote"); err == nil {
			t.Fatalf("forbidden MCP header %q accepted", forbiddenHdr)
		}

		// Control characters in header values/prefixes or stdio command/args MUST be rejected.
		ctrl := proptest.OneOf(g, "\x00", "\n", "\r", "\x1f", "\x7f")
		badCtrlRemote := MCPConfig{
			Remote: &MCPRemote{
				URL: pubURL, Transport: transport,
				Headers: []MCPValue{{Name: "X-Test", Value: "ok" + ctrl + "bad"}},
			},
		}
		if err := badCtrlRemote.Validate("remote"); err == nil {
			t.Fatalf("control char in remote MCP header value accepted")
		}
		badCtrlStdio := MCPConfig{
			Stdio: &MCPStdio{Command: "npx", Args: []string{"-y", "pkg" + ctrl}},
		}
		if err := badCtrlStdio.Validate("stdio"); err == nil {
			t.Fatalf("control char in stdio MCP arg accepted")
		}
	})
}

func genEdgeOrRandomInt64(g *proptest.Gen) int64 {
	if g.Int(0, 2) == 0 {
		return proptest.OneOf(g,
			int64(0),
			int64(1),
			int64(-1),
			int64(2),
			int64(-2),
			int64(1<<30),
			int64(math.MaxInt64),
			int64(math.MaxInt64-1),
			int64(math.MinInt64),
			int64(math.MinInt64+1),
			int64(math.MaxInt64>>30),
			int64((math.MaxInt64>>30)+1),
			int64((math.MaxInt64>>30)-1),
			int64(math.MinInt64>>30),
			int64((math.MinInt64>>30)-1),
			int64((math.MinInt64>>30)+1),
			int64(math.MaxInt64/60),
			int64(math.MaxInt64/60+1),
			int64(math.MaxInt64/1000),
			int64(math.MaxInt64/1000+1),
		)
	}
	return int64(g.Uint64()) //nolint:gosec // full int64 space including negatives
}

func TestPropQuotaAndImageStorageBigIntOracle(t *testing.T) {
	bigMaxInt64 := big.NewInt(math.MaxInt64)
	bigMinInt64 := big.NewInt(math.MinInt64)
	bigZero := big.NewInt(0)
	bigGiB := big.NewInt(1 << 30)

	clampInt64 := func(x *big.Int) *big.Int {
		if x.Cmp(bigMaxInt64) > 0 {
			return new(big.Int).Set(bigMaxInt64)
		}
		if x.Cmp(bigMinInt64) < 0 {
			return new(big.Int).Set(bigMinInt64)
		}
		return x
	}

	proptest.Check(t, 1000, func(t *testing.T, g *proptest.Gen) {
		used := genEdgeOrRandomInt64(g)
		add := genEdgeOrRandomInt64(g)
		limitGiB := genEdgeOrRandomInt64(g)

		// 1. Differential oracle for ImageStorageExceeded.
		limitSat := clampInt64(new(big.Int).Mul(big.NewInt(limitGiB), bigGiB))
		effAdd := add
		if effAdd < 0 {
			effAdd = 0
		}
		total := new(big.Int).Add(big.NewInt(used), big.NewInt(effAdd))
		wantExceeded := total.Cmp(limitSat) > 0
		gotExceeded := ImageStorageExceeded(used, add, &limitGiB)
		if gotExceeded != wantExceeded {
			t.Fatalf("ImageStorageExceeded(used=%d, add=%d, limitGiB=%d) = %v, big.Int oracle = %v",
				used, add, limitGiB, gotExceeded, wantExceeded)
		}
		if ImageStorageExceeded(used, add, nil) {
			t.Fatalf("ImageStorageExceeded with nil limit must be false")
		}

		// 2. Differential oracle for ImageStorageHeadroom.
		diff := new(big.Int).Sub(limitSat, big.NewInt(used))
		var wantHeadroom int64
		switch {
		case diff.Cmp(bigZero) <= 0:
			wantHeadroom = 0
		case diff.Cmp(bigMaxInt64) > 0:
			wantHeadroom = math.MaxInt64
		default:
			wantHeadroom = diff.Int64()
		}
		gotHeadroom := ImageStorageHeadroom(used, limitGiB)
		if gotHeadroom != wantHeadroom {
			t.Fatalf("ImageStorageHeadroom(used=%d, limitGiB=%d) = %d, big.Int oracle = %d",
				used, limitGiB, gotHeadroom, wantHeadroom)
		}

		// 3. Differential oracle for domain/quota.go exceedsLimit (exact 128-bit math vs big.Int).
		limit := genEdgeOrRandomInt64(g)
		current := genEdgeOrRandomInt64(g)
		increment := genEdgeOrRandomInt64(g)
		factor := proptest.OneOf(g, int64(1), int64(1000), int64(1<<30), genEdgeOrRandomInt64(g))

		var wantQuotaExceeded bool
		if limit < 0 || current < 0 || increment < 0 || factor < 0 {
			wantQuotaExceeded = true
		} else {
			lhs := new(big.Int).Add(big.NewInt(current), big.NewInt(increment))
			rhs := new(big.Int).Mul(big.NewInt(limit), big.NewInt(factor))
			wantQuotaExceeded = lhs.Cmp(rhs) > 0
		}
		gotQuotaExceeded := exceedsLimit(limit, current, increment, factor)
		if gotQuotaExceeded != wantQuotaExceeded {
			t.Fatalf("exceedsLimit(limit=%d, current=%d, inc=%d, factor=%d) = %v, big.Int oracle = %v",
				limit, current, increment, factor, gotQuotaExceeded, wantQuotaExceeded)
		}

		// 4. Differential oracle for BuildMinutesExceeded (non-negative limits).
		if limit >= 0 {
			wantBuildExceeded := big.NewInt(used).Cmp(new(big.Int).Mul(big.NewInt(limit), big.NewInt(60))) >= 0
			gotBuildExceeded := BuildMinutesExceeded(used, &limit)
			if gotBuildExceeded != wantBuildExceeded {
				t.Fatalf("BuildMinutesExceeded(used=%d, limitMin=%d) = %v, big.Int oracle = %v",
					used, limit, gotBuildExceeded, wantBuildExceeded)
			}
		}
	})
}

var multibyteNonSpaceRunes = []rune{
	'中', '文', '境', '界', '测', '试', '配', '额', '网', '关',
	'🚀', '🔒', '🧪', '🎯', '🛡', '⚡',
}

func genMultibyteString(g *proptest.Gen, runeCount int) string {
	var sb strings.Builder
	sb.Grow(runeCount * 4)
	for range runeCount {
		sb.WriteRune(multibyteNonSpaceRunes[g.Int(0, len(multibyteNonSpaceRunes)-1)])
	}
	return sb.String()
}

func TestPropDomainUTF8RuneBoundaries(t *testing.T) {
	proptest.Check(t, 80, func(t *testing.T, g *proptest.Gen) {
		checkMax := func(label string, maxRunes int, validate func(string) error) {
			t.Helper()
			for _, n := range []int{maxRunes - 1, maxRunes, maxRunes + 1} {
				s := genMultibyteString(g, n)
				if utf8.RuneCountInString(s) != n {
					t.Fatalf("%s: generated wrong rune count %d != %d", label, utf8.RuneCountInString(s), n)
				}
				if len(s) <= maxRunes {
					t.Fatalf("%s: expected byte length %d > %d", label, len(s), maxRunes)
				}
				err := validate(s)
				if n <= maxRunes && err != nil {
					t.Fatalf("%s rejected %d multi-byte runes (%d bytes): %v", label, n, len(s), err)
				}
				if n > maxRunes && err == nil {
					t.Fatalf("%s accepted %d multi-byte runes (max=%d)", label, n, maxRunes)
				}
			}
		}

		checkMin := func(label string, minRunes int, validate func(string) error) {
			t.Helper()
			tooShort := genMultibyteString(g, minRunes-1)
			// Multi-byte string has byte length >= 3*(minRunes-1) > minRunes, yet rune count == minRunes-1!
			if len(tooShort) <= minRunes {
				t.Fatalf("%s: expected byte len %d > minRunes %d", label, len(tooShort), minRunes)
			}
			if err := validate(tooShort); err == nil {
				t.Fatalf("%s accepted %d multi-byte runes (%d bytes) below min %d", label, minRunes-1, len(tooShort), minRunes)
			}
			exactMin := genMultibyteString(g, minRunes)
			if err := validate(exactMin); err != nil {
				t.Fatalf("%s rejected exact min %d multi-byte runes (%d bytes): %v", label, minRunes, len(exactMin), err)
			}
		}

		checkMax("NormalizeName", MaxNameLength, func(s string) error {
			_, err := NormalizeName(s)
			return err
		})
		checkMax("ValidateDescription", MaxDescriptionLength, ValidateDescription)
		checkMax("ValidateEgressRuleDescription", MaxEgressRuleDescriptionLength, ValidateEgressRuleDescription)
		checkMax("Branding.DisplayName", MaxNameLength, func(s string) error {
			_, err := (Branding{DisplayName: s}).Normalize()
			return err
		})
		checkMin("BreakGlassRequest.Reason", 10, func(s string) error {
			_, err := (BreakGlassRequest{Reason: s, DurationMinutes: 60}).Normalize()
			return err
		})
		checkMax("BreakGlassRequest.Reason", 500, func(s string) error {
			_, err := (BreakGlassRequest{Reason: s, DurationMinutes: 60}).Normalize()
			return err
		})
		checkMax("ShareRequest.Note", 500, func(s string) error {
			_, err := (ShareRequest{GranteeID: "usr_1", Note: s, DurationMinutes: 60}).Normalize()
			return err
		})
		checkMin("ValidateNewPassword", MinPasswordLength, func(s string) error {
			return ValidateNewPassword(s, "")
		})
		checkMax("ValidateNewPassword", MaxPasswordLength, func(s string) error {
			return ValidateNewPassword(s, "")
		})
		checkMax("ModelGatewayPolicy.Name", MaxPolicyNameLen, func(s string) error {
			_, err := (ModelGatewayPolicySpec{
				Name: s, Mode: PolicyModeEnforce, Actions: ModelGatewayPolicyActions{Deny: true},
			}).NormalizeAndValidate()
			return err
		})
		checkMax("ModelGatewayPolicy.Description", MaxPolicyDescriptionLen, func(s string) error {
			_, err := (ModelGatewayPolicySpec{
				Name: "valid", Description: s, Mode: PolicyModeEnforce, Actions: ModelGatewayPolicyActions{Deny: true},
			}).NormalizeAndValidate()
			return err
		})
	})
}

func TestPropBuilderSelectionAndSandboxInvariants(t *testing.T) {
	allRuntimes := append([]string{"runsc", "runc", "crun"}, kataRuntimes...)

	proptest.Check(t, 400, func(t *testing.T, g *proptest.Gen) {
		const (
			poolTenant   = "tnt_pool"
			callerTenant = "tnt_caller"
			otherTenant  = "tnt_other"
		)

		// 1. Direct BuilderSandboxRuntime invariant: Docker NEVER uses Kata.
		rtPool := make([]string, 0, 4)
		for range g.Int(0, 4) {
			rtPool = append(rtPool, proptest.OneOf(g, allRuntimes...))
		}
		targetType := proptest.OneOf(g, "docker", "ssh", "kubernetes")
		reqSandbox := g.Bool()
		rt, ok := BuilderSandboxRuntime(targetType, rtPool, reqSandbox)
		if targetType == "docker" && slices.Contains(kataRuntimes, rt) {
			t.Fatalf("Docker builder selected Kata runtime %q from %v", rt, rtPool)
		}
		if reqSandbox && ok && rt == "" {
			t.Fatalf("BuilderSandboxRuntime returned empty runtime with require=true (type=%s runtimes=%v)", targetType, rtPool)
		}
		if targetType == "docker" && !slices.Contains(rtPool, "runsc") && reqSandbox && ok {
			t.Fatalf("Docker without runsc passed require=true: rt=%q runtimes=%v", rt, rtPool)
		}

		// 2. Random BuilderNode pool over SelectBuilder and BuilderPlatformHasSlot.
		nNodes := g.Int(0, 12)
		nodes := make([]BuilderNode, nNodes)
		for i := range nNodes {
			tt := proptest.OneOf(g, "docker", "ssh", "kubernetes")
			var runtimes []string
			for range g.Int(0, 3) {
				runtimes = append(runtimes, proptest.OneOf(g, allRuntimes...))
			}
			cpu := int64(proptest.OneOf(g, 0, 1000, 2000, 4000, 8000))
			mem := int64(proptest.OneOf(g, 0, 1, 2, 4, 8)) << 30
			var members []BuilderMember
			if tt == "kubernetes" && g.Bool() {
				for range g.Int(1, 3) {
					members = append(members, BuilderMember{
						Arch:        proptest.OneOf(g, "amd64", "arm64", "amd64,arm64"),
						CPUMillis:   int64(proptest.OneOf(g, 1000, 2000, 4000)),
						MemoryBytes: int64(proptest.OneOf(g, 1, 2, 4)) << 30,
					})
				}
			}
			var activeByPlat map[string]int
			if g.Bool() {
				activeByPlat = map[string]int{
					"linux/amd64": g.Int(0, 4),
					"linux/arm64": g.Int(0, 4),
				}
			}
			nodes[i] = BuilderNode{
				ID:               fmt.Sprintf("nod_%d", i),
				TenantID:         proptest.OneOf(g, poolTenant, callerTenant, otherTenant),
				TargetType:       tt,
				Arch:             proptest.OneOf(g, "amd64", "arm64", "amd64,arm64"),
				SandboxRuntimes:  runtimes,
				CPUMillis:        cpu,
				MemoryBytes:      mem,
				Members:          members,
				Role:             proptest.OneOf(g, "builder", "worker"),
				BuildEnabled:     g.Bool(),
				ActiveBuilds:     g.Int(0, 5),
				ActiveByPlatform: activeByPlat,
			}
		}

		req := BuilderRequirements{
			TenantID:            callerTenant,
			PoolTenantID:        poolTenant,
			Platform:            proptest.OneOf(g, "linux/amd64", "linux/arm64"),
			CPUMillis:           int64(proptest.OneOf(g, 1000, 2000, 4000)),
			MemoryBytes:         int64(proptest.OneOf(g, 1, 2, 4)) << 30,
			RequireSandbox:      g.Bool(),
			AllowTenantBuilders: g.Bool(),
		}

		chosen, chosenRT, found := SelectBuilder(nodes, req)
		if !found {
			return
		}

		// Invariant A: Platform pool builder NEVER runs unsandboxed (even if req.RequireSandbox == false!).
		isPoolBuilder := chosen.Role == "builder" && chosen.TenantID == req.PoolTenantID
		if isPoolBuilder && chosenRT == "" {
			t.Fatalf("platform pool builder %+v selected WITHOUT sandbox runtime (req=%+v)", chosen, req)
		}

		// Invariant B: Docker NEVER uses Kata.
		if chosen.TargetType == "docker" && slices.Contains(kataRuntimes, chosenRT) {
			t.Fatalf("Docker builder %+v selected Kata runtime %q", chosen, chosenRT)
		}

		// Invariant C: If req.RequireSandbox, chosenRT must be non-empty.
		if req.RequireSandbox && chosenRT == "" {
			t.Fatalf("SelectBuilder returned unsandboxed node %+v despite RequireSandbox=true", chosen)
		}

		// Invariant D: Tenant isolation — never pick another tenant's node, and never pick caller node unless BuildEnabled && AllowTenantBuilders.
		if !isPoolBuilder {
			if chosen.TenantID != req.TenantID || !chosen.BuildEnabled || !req.AllowTenantBuilders {
				t.Fatalf("unauthorized builder selected: node=%+v req=%+v", chosen, req)
			}
		}

		// Invariant E: Arch support & slot bounds.
		wantArch := archOf(req.Platform)
		if !slices.Contains(SplitArches(chosen.Arch), wantArch) {
			t.Fatalf("selected builder %+v does not support arch %q", chosen, wantArch)
		}
		if chosen.ActiveBuilds >= BuilderSlots(chosen, req.CPUMillis, req.MemoryBytes) {
			t.Fatalf("selected saturated builder %+v", chosen)
		}

		// Invariant F: BuilderPlatformHasSlot must agree that a slot exists when SelectBuilder succeeded.
		if !BuilderPlatformHasSlot(nodes, req.Platform, req.PoolTenantID, req.CPUMillis, req.MemoryBytes, req.RequireSandbox, req.AllowTenantBuilders) {
			t.Fatalf("SelectBuilder found %+v but BuilderPlatformHasSlot returned false", chosen)
		}
	})
}
