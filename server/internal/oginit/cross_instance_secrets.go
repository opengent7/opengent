package oginit

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

var sensitiveMcpHeaderNameRE = regexp.MustCompile(
	`(?i)^(authorization|proxy-authorization|cookie|dpop|expo-session|x-api-key|api-key|.*api[-_]?key.*|.*token.*|.*secret.*|.*password.*|.*credential.*)$`,
)

var sensitiveMcpEnvVarNameRE = regexp.MustCompile(
	`(?i)^(authorization|proxy[-_]?authorization|cookie|dpop|expo[-_]?session|.*api[-_]?key.*|.*token.*|.*secret.*|.*password.*|.*passwd.*|.*credential.*|.*private[-_]?key.*)$`,
)

var envVarReferencePlaceholderRE = regexp.MustCompile(`^\$\{[A-Za-z_][A-Za-z0-9_]*\}$`)

type secretVarRowKind int

const (
	secretVarRowKindProviderEnv secretVarRowKind = iota
	secretVarRowKindMcpHeader
	secretVarRowKindMcpEnv
)

var sensitiveMcpQueryParamRE = regexp.MustCompile(
	`(?i)(?:token|key|secret|auth|password|passwd|sig|bearer|credential)`,
)

func SanitizeCrossInstanceT3Secrets(home string) error {
	if strings.TrimSpace(home) == "" {
		return errors.New("agent home directory is required")
	}
	userDataDir, exists, err := resolveSafeT3UserDataDir(home)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}

	secretsDir := filepath.Join(userDataDir, "secrets")
	if err := removeCrossInstanceSecretFiles(secretsDir); err != nil {
		return fmt.Errorf("clean cross-instance t3 secrets: %w", err)
	}
	migrationSentinel := filepath.Join(userDataDir, ".opengent-mcp-migration-v1")
	if info, statErr := os.Lstat(migrationSentinel); statErr == nil && info.Mode()&os.ModeSymlink == 0 && !info.IsDir() {
		if err := os.Remove(migrationSentinel); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("clean cross-instance t3 migration sentinel: %w", err)
		}
	}

	settingsPath := filepath.Join(userDataDir, "settings.json")
	if err := scrubCrossInstanceSettingsFile(settingsPath); err != nil {
		return fmt.Errorf("scrub cross-instance t3 settings: %w", err)
	}
	return nil
}

func resolveSafeT3UserDataDir(home string) (string, bool, error) {
	homeInfo, err := os.Lstat(home)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("stat agent home: %w", err)
	}
	if !homeInfo.IsDir() {
		return "", false, errors.New("agent home is not a directory")
	}

	cur := home
	for _, seg := range []string{".t3", "userdata"} {
		cur = filepath.Join(cur, seg)
		info, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "", false, nil
			}
			return "", false, fmt.Errorf("stat %s: %w", seg, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", false, fmt.Errorf("refusing symlinked %s directory during cross-instance restore", seg)
		}
		if !info.IsDir() {
			return "", false, fmt.Errorf("%s is not a directory", seg)
		}
	}
	return cur, true, nil
}

func isT3SecretStoreFile(name string) bool {
	if strings.HasSuffix(name, ".bin") || strings.HasSuffix(name, ".bin.tmp") {
		return true
	}
	return strings.Contains(name, ".bin.") && strings.HasSuffix(name, ".tmp")
}

func removeCrossInstanceSecretFiles(secretsDir string) error {
	info, err := os.Lstat(secretsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("refusing symlinked t3 secrets directory")
	}
	if !info.IsDir() {
		return errors.New("t3 secrets path is not a directory")
	}
	entries, err := os.ReadDir(secretsDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !isT3SecretStoreFile(name) {
			continue
		}
		target := filepath.Join(secretsDir, name)
		fi, err := os.Lstat(target)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		if fi.IsDir() {
			return fmt.Errorf("unexpected directory %q in t3 secrets", name)
		}
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func isSecretReferenceMap(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	provider, okP := m["provider"].(string)
	reference, okR := m["reference"].(string)
	return okP && okR && strings.TrimSpace(provider) != "" && strings.TrimSpace(reference) != ""
}

func isNonEmptySecretString(v any) bool {
	s, ok := v.(string)
	return ok && s != ""
}

func scrubCrossInstanceSettingsFile(settingsPath string) error {
	info, err := os.Lstat(settingsPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("refusing symlinked t3 settings.json")
	}
	if !info.Mode().IsRegular() {
		return errors.New("t3 settings.json is not a regular file")
	}
	raw, err := os.ReadFile(settingsPath) //nolint:gosec // 已校验位于 agentHome/.t3/userdata/settings.json 且非符号链接
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	var doc map[string]any
	if err := unmarshalLenientJSON(raw, &doc); err != nil {
		return fmt.Errorf("parse settings.json: %w", err)
	}
	if doc == nil {
		return errors.New("parse settings.json: top-level value must be a JSON object")
	}
	if !scrubCrossInstanceSettingsDocument(doc) {
		return nil
	}
	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(settingsPath), ".settings-cross-instance-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, settingsPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func scrubCrossInstanceSettingsDocument(doc map[string]any) bool {
	changed := false

	if hosts, ok := doc["sourceControlHosts"].(map[string]any); ok {
		for _, rawHost := range hosts {
			hostMap, ok := rawHost.(map[string]any)
			if !ok {
				continue
			}
			if scrubSourceControlHostEntry(hostMap) {
				changed = true
			}
		}
	}
	for _, legacyKey := range []string{"github", "bitbucket"} {
		if legacyHost, ok := doc[legacyKey].(map[string]any); ok {
			if scrubSourceControlHostEntry(legacyHost) {
				changed = true
			}
		}
	}

	if providers, ok := doc["providerInstances"].(map[string]any); ok {
		for _, rawInst := range providers {
			instMap, ok := rawInst.(map[string]any)
			if !ok {
				continue
			}
			if cfg, ok := instMap["config"].(map[string]any); ok {
				for _, field := range []string{"apiKey", "serverPassword"} {
					if isNonEmptySecretString(cfg[field]) {
						cfg[field] = ""
						changed = true
					}
				}
			}
			if envRows, ok := instMap["environment"].([]any); ok {
				if scrubSecretVarRows(envRows, secretVarRowKindProviderEnv) {
					changed = true
				}
			}
		}
	}
	if legacyProviders, ok := doc["providers"].(map[string]any); ok {
		for _, rawDrv := range legacyProviders {
			drvMap, ok := rawDrv.(map[string]any)
			if !ok {
				continue
			}
			for _, field := range []string{"apiKey", "serverPassword"} {
				if isNonEmptySecretString(drvMap[field]) {
					drvMap[field] = ""
					changed = true
				}
			}
		}
	}

	if servers, ok := doc["mcpServers"].(map[string]any); ok {
		if scrubMcpServersMap(servers) {
			changed = true
		}
	}
	if overrides, ok := doc["projectSettingsOverrides"].(map[string]any); ok {
		for _, rawOverride := range overrides {
			overrideMap, ok := rawOverride.(map[string]any)
			if !ok {
				continue
			}
			if servers, ok := overrideMap["mcpServers"].(map[string]any); ok {
				if scrubMcpServersMap(servers) {
					changed = true
				}
			}
		}
	}

	if sources, ok := doc["usageLimitSources"].(map[string]any); ok {
		for _, rawSrc := range sources {
			srcMap, ok := rawSrc.(map[string]any)
			if !ok {
				continue
			}
			if isNonEmptySecretString(srcMap["managementKey"]) {
				srcMap["managementKey"] = ""
				changed = true
			}
		}
	}

	if gens, ok := doc["textGenerators"].(map[string]any); ok {
		for _, rawGen := range gens {
			genMap, ok := rawGen.(map[string]any)
			if !ok {
				continue
			}
			if isNonEmptySecretString(genMap["apiKey"]) {
				genMap["apiKey"] = ""
				changed = true
			}
		}
	}

	if speech, ok := doc["cloudSpeechCredentials"].(map[string]any); ok {
		for provider, val := range speech {
			if isNonEmptySecretString(val) {
				speech[provider] = ""
				changed = true
			}
		}
	}

	if easHosts, ok := doc["easDeviceHosts"].([]any); ok {
		if scrubNamedSecretFieldInSlice(easHosts, "accessToken") {
			changed = true
		}
	}
	if simHosts, ok := doc["simlockDeviceHosts"].([]any); ok {
		if scrubNamedSecretFieldInSlice(simHosts, "agentToken") {
			changed = true
		}
	}

	if obs, ok := doc["observability"].(map[string]any); ok {
		for _, field := range []string{"otlpTracesUrl", "otlpMetricsUrl", "otlpLogsUrl"} {
			if rawURL, ok := obs[field].(string); ok && strings.TrimSpace(rawURL) != "" {
				if otlpURLContainsCredentialsOrInvalid(rawURL) {
					obs[field] = ""
					changed = true
				}
			}
		}
	}

	return changed
}

func otlpURLContainsCredentialsOrInvalid(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return true
	}
	return u.User != nil || u.RawQuery != "" || u.Fragment != ""
}

func fromHexChar(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	default:
		return 0, false
	}
}

func decodePercentStrict(raw string, plusAsSpace bool) (string, bool) {
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if plusAsSpace && c == '+' {
			out = append(out, ' ')
			continue
		}
		if c == '%' {
			if i+2 >= len(raw) {
				return "", false
			}
			hi, ok1 := fromHexChar(raw[i+1])
			lo, ok2 := fromHexChar(raw[i+2])
			if !ok1 || !ok2 {
				return "", false
			}
			out = append(out, (hi<<4)|lo)
			i += 2
			continue
		}
		out = append(out, c)
	}
	if !utf8.Valid(out) {
		return "", false
	}
	return string(out), true
}

func containsASCIIControlChar(raw string) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] <= 0x1f || raw[i] == 0x7f {
			return true
		}
	}
	return false
}

func mcpURLContainsCredentialsOrInvalid(raw string) bool {
	if containsASCIIControlChar(raw) {
		return true
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return true
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return true
	}
	if u.User != nil {
		return true
	}
	schemeSep := strings.Index(trimmed, "://")
	if schemeSep < 0 {
		return true
	}
	afterScheme := trimmed[schemeSep+3:]
	authEnd := len(afterScheme)
	for _, delim := range []byte{'/', '?', '#'} {
		if idx := strings.IndexByte(afterScheme, delim); idx >= 0 && idx < authEnd {
			authEnd = idx
		}
	}
	if strings.ContainsRune(afterScheme[:authEnd], '@') {
		return true
	}

	beforeHash := trimmed
	rawFragment := ""
	if hashIdx := strings.IndexByte(trimmed, '#'); hashIdx >= 0 {
		beforeHash = trimmed[:hashIdx]
		rawFragment = trimmed[hashIdx+1:]
	}
	rawQuery := ""
	if queryIdx := strings.IndexByte(beforeHash, '?'); queryIdx >= 0 {
		rawQuery = beforeHash[queryIdx+1:]
	}

	if rawQuery != "" {
		if strings.ContainsRune(rawQuery, ';') {
			return true
		}
		for _, pair := range strings.Split(rawQuery, "&") {
			if pair == "" {
				continue
			}
			rawKey := pair
			rawVal := ""
			if eqIdx := strings.IndexByte(pair, '='); eqIdx >= 0 {
				rawKey = pair[:eqIdx]
				rawVal = pair[eqIdx+1:]
			}
			decodedKey, okKey := decodePercentStrict(rawKey, true)
			if !okKey {
				return true
			}
			if _, okVal := decodePercentStrict(rawVal, true); !okVal {
				return true
			}
			if sensitiveMcpQueryParamRE.MatchString(rawKey) || sensitiveMcpQueryParamRE.MatchString(decodedKey) {
				return true
			}
		}
	}

	if rawFragment != "" {
		decodedFragment, okFrag := decodePercentStrict(rawFragment, false)
		if !okFrag {
			return true
		}
		if sensitiveMcpQueryParamRE.MatchString(rawFragment) || sensitiveMcpQueryParamRE.MatchString(decodedFragment) {
			return true
		}
	}

	return false
}

func scrubSourceControlHostEntry(hostMap map[string]any) bool {
	changed := false
	for _, mapField := range []string{"tokens", "signIns"} {
		if m, ok := hostMap[mapField].(map[string]any); ok {
			for host, entry := range m {
				if isSecretReferenceMap(entry) {
					continue
				}
				if _, ok := entry.(string); ok {
					delete(m, host)
					changed = true
				}
			}
		}
	}
	for _, field := range []string{"token", "apiToken", "accessToken"} {
		if isNonEmptySecretString(hostMap[field]) {
			hostMap[field] = ""
			changed = true
		}
	}
	return changed
}

func scrubMcpServersMap(servers map[string]any) bool {
	changed := false
	for serverName, rawSrv := range servers {
		srvMap, ok := rawSrv.(map[string]any)
		if !ok {
			continue
		}
		transport, hasTransport := srvMap["transport"].(map[string]any)
		if hasTransport {
			if rawURL, ok := transport["url"].(string); ok && strings.TrimSpace(rawURL) != "" {
				if mcpURLContainsCredentialsOrInvalid(rawURL) {
					delete(servers, serverName)
					changed = true
					continue
				}
			}
			if scrubMcpHeaderAndEnvFields(transport) {
				changed = true
			}
			if oauth, ok := transport["oauth"].(map[string]any); ok {
				if scrubMcpOAuth(oauth) {
					changed = true
				}
			}
		}

		_, hasCommand := srvMap["command"].(string)
		urlVal, hasURL := srvMap["url"].(string)
		serverURLVal, hasServerURL := srvMap["serverUrl"].(string)
		badURL := hasURL && strings.TrimSpace(urlVal) != "" && mcpURLContainsCredentialsOrInvalid(urlVal)
		badServerURL := hasServerURL && strings.TrimSpace(serverURLVal) != "" && mcpURLContainsCredentialsOrInvalid(serverURLVal)
		if !hasTransport && !hasCommand && (badURL || badServerURL) {
			delete(servers, serverName)
			changed = true
			continue
		}
		if hasTransport || hasCommand {
			if badURL {
				delete(srvMap, "url")
				changed = true
			}
			if badServerURL {
				delete(srvMap, "serverUrl")
				changed = true
			}
		}
		if scrubMcpHeaderAndEnvFields(srvMap) {
			changed = true
		}
		if oauth, ok := srvMap["oauth"].(map[string]any); ok {
			if scrubMcpOAuth(oauth) {
				changed = true
			}
		}
	}
	return changed
}

func scrubMcpHeaderAndEnvFields(container map[string]any) bool {
	changed := false
	if hdrMap, ok := container["headers"].(map[string]any); ok {
		for k, v := range hdrMap {
			if isNonEmptySecretString(v) {
				hdrMap[k] = ""
				changed = true
			}
		}
	} else if hdrRows, ok := container["headers"].([]any); ok {
		if scrubSecretVarRows(hdrRows, secretVarRowKindMcpHeader) {
			changed = true
		}
	}
	if envRows, ok := container["env"].([]any); ok {
		if scrubSecretVarRows(envRows, secretVarRowKindMcpEnv) {
			changed = true
		}
	} else if envMap, ok := container["env"].(map[string]any); ok {
		for k, v := range envMap {
			if !sensitiveMcpEnvVarNameRE.MatchString(strings.TrimSpace(k)) {
				continue
			}
			if s, ok := v.(string); ok && s != "" && !envVarReferencePlaceholderRE.MatchString(strings.TrimSpace(s)) {
				envMap[k] = ""
				changed = true
			}
		}
	}
	return changed
}

func scrubMcpOAuth(oauth map[string]any) bool {
	changed := scrubMcpOAuthClientSecret(oauth)
	for _, urlField := range []string{"issuer", "tokenEndpoint"} {
		if rawURL, ok := oauth[urlField].(string); ok && strings.TrimSpace(rawURL) != "" {
			if mcpURLContainsCredentialsOrInvalid(rawURL) {
				delete(oauth, urlField)
				changed = true
			}
		}
	}
	return changed
}

func scrubMcpOAuthClientSecret(oauth map[string]any) bool {
	rawCS, exists := oauth["clientSecret"]
	if !exists || isSecretReferenceMap(rawCS) {
		return false
	}
	if csMap, ok := rawCS.(map[string]any); ok {
		changed := false
		if _, hasVR := csMap["valueRedacted"]; hasVR {
			delete(csMap, "valueRedacted")
			changed = true
		}
		if _, hasSA := csMap["storedAs"]; hasSA {
			delete(csMap, "storedAs")
			changed = true
		}
		if isNonEmptySecretString(csMap["value"]) {
			csMap["value"] = ""
			changed = true
		}
		return changed
	}
	if isNonEmptySecretString(rawCS) {
		oauth["clientSecret"] = ""
		return true
	}
	return false
}

func scrubSecretVarRows(rows []any, kind secretVarRowKind) bool {
	changed := false
	for _, rawRow := range rows {
		row, ok := rawRow.(map[string]any)
		if !ok {
			continue
		}
		vr, _ := row["valueRedacted"].(bool)
		sensitive, _ := row["sensitive"].(bool)
		nameSensitive := false
		if name, ok := row["name"].(string); ok {
			trimmedName := strings.TrimSpace(name)
			switch kind {
			case secretVarRowKindMcpHeader:
				nameSensitive = sensitiveMcpHeaderNameRE.MatchString(trimmedName)
			case secretVarRowKindMcpEnv:
				if sensitiveMcpEnvVarNameRE.MatchString(trimmedName) {
					if s, okStr := row["value"].(string); !okStr || !envVarReferencePlaceholderRE.MatchString(strings.TrimSpace(s)) {
						nameSensitive = true
					}
				}
			}
		}
		if !vr && !sensitive && !nameSensitive {
			continue
		}
		if isSecretReferenceMap(row["value"]) {
			continue
		}
		if _, hasVR := row["valueRedacted"]; hasVR {
			delete(row, "valueRedacted")
			changed = true
		}
		if _, hasSA := row["storedAs"]; hasSA {
			delete(row, "storedAs")
			changed = true
		}
		if isNonEmptySecretString(row["value"]) {
			row["value"] = ""
			changed = true
		}
	}
	return changed
}

func scrubNamedSecretFieldInSlice(items []any, field string) bool {
	changed := false
	for _, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		if isNonEmptySecretString(item[field]) {
			item[field] = ""
			changed = true
		}
	}
	return changed
}
