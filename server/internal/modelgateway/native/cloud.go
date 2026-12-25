package native

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/sync/singleflight"

	"github.com/opengent7/opengent/server/internal/domain"
	"github.com/opengent7/opengent/server/internal/modelgateway"
	"github.com/opengent7/opengent/server/internal/modelgateway/wire"
)

const (
	bedrockAnthropicVersion = "bedrock-2023-05-31"
	vertexAnthropicVersion  = "vertex-2023-10-16"
	vertexDefaultTokenURI   = "https://oauth2.googleapis.com/token" //nolint:gosec // G101: Google OAuth2 public token endpoint
	vertexCloudScope        = "https://www.googleapis.com/auth/cloud-platform"
)

var (
	bedrockAnthropicVersionJSON = []byte(`"` + bedrockAnthropicVersion + `"`)
	vertexAnthropicVersionJSON  = []byte(`"` + vertexAnthropicVersion + `"`)
	jsonTrueLiteral             = []byte("true")
)

type vertexTokenEntry struct {
	token  string
	expiry time.Time
}

type vertexTokenCache struct {
	mu      sync.Mutex
	entries map[string]vertexTokenEntry
	sf      singleflight.Group
}

func (c *vertexTokenCache) get(key string, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		return "", false
	}
	e, ok := c.entries[key]
	if !ok || now.Add(5*time.Minute).After(e.expiry) {
		return "", false
	}
	return e.token, true
}

func (c *vertexTokenCache) set(key, token string, expiry, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]vertexTokenEntry)
	}
	if len(c.entries) >= 256 {
		for k, v := range c.entries {
			if now.Add(5 * time.Minute).After(v.expiry) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= 256 {
			var oldestKey string
			var oldestExp time.Time
			for k, v := range c.entries {
				if oldestKey == "" || v.expiry.Before(oldestExp) {
					oldestKey, oldestExp = k, v.expiry
				}
			}
			if oldestKey != "" {
				delete(c.entries, oldestKey)
			}
		}
	}
	c.entries[key] = vertexTokenEntry{token: token, expiry: expiry}
}

func (p *Plugin) sendCloud(ctx context.Context, method string, up modelgateway.Upstream, rest, query string,
	in, extra http.Header, body []byte, stream bool,
) (*http.Response, error) {
	switch up.UpstreamProvider {
	case domain.UpstreamAzure:
		return p.sendAzure(ctx, method, up, rest, query, in, extra, body, stream)
	case domain.UpstreamBedrock:
		return p.sendBedrock(ctx, method, up, rest, query, in, extra, body, stream)
	case domain.UpstreamVertex:
		return p.sendVertex(ctx, method, up, rest, query, in, extra, body, stream)
	default:
		return nil, modelgateway.ErrUnsupported
	}
}

func (p *Plugin) sendAzure(ctx context.Context, method string, up modelgateway.Upstream, rest, query string,
	in, extra http.Header, body []byte, stream bool,
) (*http.Response, error) {
	if up.BaseURL == nil {
		return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	apiVersion := strings.TrimSpace(up.CloudConfig.AzureAPIVersion)
	if apiVersion == "" {
		apiVersion = domain.DefaultAzureAPIVersion
	}
	deployment := strings.TrimSpace(up.CloudConfig.AzureDeployment)
	if deployment == "" {
		deployment = strings.TrimSpace(up.Model)
	}

	target := *up.BaseURL
	target.RawPath, target.Fragment, target.User = "", "", nil
	prefix := strings.TrimRight(target.Path, "/")
	cleanRest := strings.Trim(rest, "/")

	switch {
	case strings.HasSuffix(cleanRest, "chat/completions"):
		if strings.HasSuffix(prefix, "/openai/v1") {
			target.Path = prefix + "/chat/completions"
		} else if deployment != "" {
			target.Path = prefix + "/openai/deployments/" + url.PathEscape(deployment) + "/chat/completions"
		} else {
			target.Path = prefix + "/openai/v1/chat/completions"
		}
	case strings.HasSuffix(cleanRest, "responses"):
		if strings.HasSuffix(prefix, "/openai/v1") {
			target.Path = prefix + "/responses"
		} else {
			target.Path = prefix + "/openai/v1/responses"
		}
	case strings.HasSuffix(cleanRest, "models"):
		if strings.HasSuffix(prefix, "/openai/v1") {
			target.Path = prefix + "/models"
		} else {
			target.Path = prefix + "/openai/models"
		}
	default:
		target.Path = prefix + "/" + cleanRest
	}

	q, _ := url.ParseQuery(query)
	if q == nil {
		q = url.Values{}
	}
	if q.Get("api-version") == "" {
		q.Set("api-version", apiVersion)
	}
	target.RawQuery = q.Encode()

	azUp := up
	if strings.TrimSpace(azUp.Credential.Header) == "" {
		azUp.Credential.Header = HeaderAPIKey
	}
	return p.sendDirect(ctx, method, azUp, &target, in, extra, body, stream)
}

type awsSigV4Creds struct {
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	SessionToken    string `json:"session_token"`
}

func (p *Plugin) sendBedrock(ctx context.Context, method string, up modelgateway.Upstream, rest, query string,
	in, extra http.Header, body []byte, stream bool,
) (*http.Response, error) {
	if isBedrockMantle(up) {
		return p.sendBedrockMantle(ctx, method, up, rest, query, in, extra, body, stream)
	}
	region := strings.TrimSpace(up.CloudConfig.AWSRegion)
	if region == "" {
		region = "us-east-1"
	}
	cleanRest := strings.Trim(rest, "/")

	if method == http.MethodGet && strings.HasSuffix(cleanRest, "models") {
		target := &url.URL{
			Scheme:   "https",
			Host:     "bedrock." + region + ".amazonaws.com",
			Path:     "/foundation-models",
			RawQuery: "byInferenceType=ON_DEMAND",
		}
		if up.BaseURL != nil && !strings.HasPrefix(strings.ToLower(up.BaseURL.Hostname()), "bedrock-runtime.") {
			u := *up.BaseURL
			u.Path = strings.TrimRight(u.Path, "/") + "/foundation-models"
			u.RawQuery = "byInferenceType=ON_DEMAND"
			target = &u
		}
		res, err := p.doBedrockHTTP(ctx, http.MethodGet, target, region, "bedrock", up, in, extra, nil, "application/json")
		if err != nil {
			return nil, err
		}
		if res.StatusCode == http.StatusOK {
			raw, _ := io.ReadAll(io.LimitReader(res.Body, maxModelsBody))
			_ = res.Body.Close()
			var bf struct {
				ModelSummaries []struct {
					ModelID   string `json:"modelId"`
					ModelName string `json:"modelName"`
				} `json:"modelSummaries"`
			}
			if json.Unmarshal(raw, &bf) == nil && bf.ModelSummaries != nil {
				type item struct {
					ID          string `json:"id"`
					DisplayName string `json:"display_name,omitempty"`
				}
				items := make([]item, 0, len(bf.ModelSummaries))
				for _, s := range bf.ModelSummaries {
					items = append(items, item{ID: s.ModelID, DisplayName: s.ModelName})
				}
				adapted, _ := json.Marshal(map[string]any{"data": items})
				res.Body = io.NopCloser(bytes.NewReader(adapted))
				res.ContentLength = int64(len(adapted))
			} else {
				res.Body = io.NopCloser(bytes.NewReader(raw))
			}
		}
		return res, nil
	}

	if up.Protocol == wire.Chat {
		return p.sendBedrockConverse(ctx, up, query, extra, body, stream)
	}
	if up.Protocol != wire.Anthropic {
		return nil, modelgateway.ErrUnsupported
	}
	modelID := strings.TrimSpace(up.Model)
	if modelID == "" {
		return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}
	bedrockBody, err := transformAnthropicToBedrock(body, in)
	if err != nil {
		return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}

	var base url.URL
	if up.BaseURL != nil {
		base = *up.BaseURL
	} else {
		base = url.URL{Scheme: "https", Host: "bedrock-runtime." + region + ".amazonaws.com"}
	}
	action := "invoke"
	accept := "application/json"
	if stream {
		action = "invoke-with-response-stream"
		accept = "application/vnd.amazon.eventstream"
	}
	prefixPath := strings.TrimRight(base.Path, "/")
	prefixEscaped := strings.TrimRight(base.EscapedPath(), "/")
	base.Path = prefixPath + "/model/" + modelID + "/" + action
	base.RawPath = prefixEscaped + "/model/" + url.PathEscape(modelID) + "/" + action
	base.RawQuery = query
	base.Fragment, base.User = "", nil

	res, err := p.doBedrockHTTP(ctx, http.MethodPost, &base, region, "bedrock", up, in, extra, bedrockBody, accept)
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= http.StatusBadRequest || !stream {
		return res, nil
	}
	res.Body = newBedrockEventStreamSSEReader(res.Body)
	res.Header.Set("Content-Type", "text/event-stream")
	return res, nil
}

func (p *Plugin) doBedrockHTTP(ctx context.Context, method string, target *url.URL, region, service string,
	up modelgateway.Upstream, in, extra http.Header, body []byte, accept string,
) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), rd)
	if err != nil {
		return nil, modelgateway.NewError(modelgateway.ErrorInternal, 0, nil)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	} else {
		req.Header.Set("Accept", "application/json")
	}
	for k, v := range extra {
		req.Header[http.CanonicalHeaderKey(k)] = append([]string(nil), v...)
	}
	req.Header.Set("User-Agent", p.agent)
	if service == "bedrock-mantle" && up.Protocol == wire.Anthropic {
		v := ""
		if in != nil {
			v = in.Get("anthropic-version")
			if beta := in.Values("anthropic-beta"); len(beta) > 0 {
				req.Header["Anthropic-Beta"] = append([]string(nil), beta...)
			}
		}
		if v == "" {
			v = defaultAnthropicVersion
		}
		req.Header.Set("anthropic-version", v)
	}

	credVal := strings.TrimSpace(up.Credential.Value)
	if credVal == "" {
		return nil, modelgateway.NewError(modelgateway.ErrorAuth, 0, nil)
	}
	if up.CloudConfig.AWSAuthMode == domain.AWSAuthModeBearer || !strings.HasPrefix(credVal, "{") {
		if service == "bedrock-mantle" && up.Protocol == wire.Anthropic {
			hdr := strings.ToLower(strings.TrimSpace(up.Credential.Header))
			if hdr == HeaderAuthorization || hdr == "bearer" {
				req.Header.Set("Authorization", "Bearer "+credVal)
			} else {
				req.Header.Set("x-api-key", credVal)
			}
		} else {
			req.Header.Set("Authorization", "Bearer "+credVal)
		}
	} else {
		var creds awsSigV4Creds
		if err := json.Unmarshal([]byte(credVal), &creds); err != nil || creds.AccessKeyID == "" || creds.SecretAccessKey == "" {
			return nil, modelgateway.NewError(modelgateway.ErrorAuth, 0, nil)
		}
		signAWSV4(req, body, creds, region, service, p.clock.Now().UTC())
	}

	res, err := p.client.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, modelgateway.NewError(modelgateway.ErrorClientAborted, 0, context.Canceled)
		}
		return nil, modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, 0, unreachable(err))
	}
	return res, nil
}

func transformAnthropicToBedrock(body []byte, in http.Header) ([]byte, error) {
	var fieldBuf [16]wire.TopLevelField
	fn, overflow, ok := wire.ScanTopLevelFields(body, fieldBuf[:])
	if !ok {
		return nil, errors.New("invalid anthropic request body")
	}
	fields := fieldBuf[:fn]
	if overflow {
		obj, ok := wire.ParseTopLevelObject(body)
		if !ok {
			return nil, errors.New("invalid anthropic request body")
		}
		fields = obj.Fields
	}
	var ops [4]wire.SpliceOp
	ops[0] = wire.SpliceOp{Kind: wire.SpliceDeleteExact, Key: "model"}
	ops[1] = wire.SpliceOp{Kind: wire.SpliceDeleteExact, Key: "stream"}
	ops[2] = wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "anthropic_version", RawValue: bedrockAnthropicVersionJSON}
	nOps := 3
	if in != nil {
		if betas := in.Values("anthropic-beta"); len(betas) > 0 {
			var betaBuf [256]byte
			betaJSON := append(betaBuf[:0], '[')
			count := 0
			for _, raw := range betas {
				for part := range strings.SplitSeq(raw, ",") {
					if p := strings.TrimSpace(part); p != "" {
						if count > 0 {
							betaJSON = append(betaJSON, ',')
						}
						betaJSON = wire.AppendJSONString(betaJSON, p)
						count++
					}
				}
			}
			if count > 0 {
				betaJSON = append(betaJSON, ']')
				ops[nOps] = wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "anthropic_beta", RawValue: betaJSON}
				nOps++
			}
		}
	}
	obj := wire.TopLevelObject{Src: body, Fields: fields}
	return obj.Splice(ops[:nOps]...), nil
}

func signAWSV4(req *http.Request, body []byte, creds awsSigV4Creds, region, service string, now time.Time) {
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	payloadHash := sha256Hex(body)

	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	if creds.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", creds.SessionToken)
	}
	host := req.Host
	if host == "" {
		host = req.URL.Host
	}

	canonicalURI := awsCanonicalURI(req.URL)
	canonicalQuery := awsCanonicalQuery(req.URL.RawQuery)

	hdrMap := map[string]string{
		"host":                 host,
		"x-amz-content-sha256": payloadHash,
		"x-amz-date":           amzDate,
	}
	if service != "bedrock-mantle" {
		if ct := req.Header.Get("Content-Type"); ct != "" {
			hdrMap["content-type"] = strings.TrimSpace(ct)
		}
	}
	if creds.SessionToken != "" {
		hdrMap["x-amz-security-token"] = creds.SessionToken
	}
	keys := make([]string, 0, len(hdrMap))
	for k := range hdrMap {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	var canonHdrs strings.Builder
	for _, k := range keys {
		canonHdrs.WriteString(k)
		canonHdrs.WriteByte(':')
		canonHdrs.WriteString(hdrMap[k])
		canonHdrs.WriteByte('\n')
	}
	signedHeaders := strings.Join(keys, ";")

	canonicalRequest := strings.Join([]string{
		req.Method,
		canonicalURI,
		canonicalQuery,
		canonHdrs.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	credentialScope := dateStamp + "/" + region + "/" + service + "/aws4_request"
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credentialScope,
		sha256Hex([]byte(canonicalRequest)),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+creds.SecretAccessKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	kSigning := hmacSHA256(kService, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	auth := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		creds.AccessKeyID, credentialScope, signedHeaders, signature)
	req.Header.Set("Authorization", auth)
}

func awsCanonicalURI(u *url.URL) string {
	// external: AWS SigV4 for non-S3 services (including Bedrock) double-URI-encodes each path segment.
	escaped := u.EscapedPath()
	if escaped == "" {
		return "/"
	}
	segs := strings.Split(escaped, "/")
	for i, seg := range segs {
		segs[i] = awsURIEncode(seg)
	}
	return strings.Join(segs, "/")
}

func awsCanonicalQuery(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return ""
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var parts []string
	for _, k := range keys {
		vals := slices.Clone(q[k])
		slices.Sort(vals)
		ek := awsURIEncode(k)
		for _, v := range vals {
			parts = append(parts, ek+"="+awsURIEncode(v))
		}
	}
	return strings.Join(parts, "&")
}

func awsURIEncode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			_, _ = fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	_, _ = m.Write([]byte(data))
	return m.Sum(nil)
}

func readEventStreamFrame(br *bufio.Reader, errPrefix string) (map[string]string, []byte, error) {
	var prelude [12]byte
	if _, err := io.ReadFull(br, prelude[:]); err != nil {
		return nil, nil, err
	}
	totalLen := binary.BigEndian.Uint32(prelude[0:4])
	headersLen := binary.BigEndian.Uint32(prelude[4:8])
	preludeCRC := binary.BigEndian.Uint32(prelude[8:12])
	if totalLen < 16 || totalLen > 16<<20 || headersLen > totalLen-16 {
		return nil, nil, errors.New("invalid " + errPrefix + " frame length")
	}
	if crc32.ChecksumIEEE(prelude[0:8]) != preludeCRC {
		return nil, nil, errors.New(errPrefix + " prelude crc mismatch")
	}
	restLen := int(totalLen) - 12
	frame := make([]byte, restLen)
	if _, err := io.ReadFull(br, frame); err != nil {
		return nil, nil, err
	}
	msgCRCHash := crc32.NewIEEE()
	_, _ = msgCRCHash.Write(prelude[:])
	_, _ = msgCRCHash.Write(frame[:restLen-4])
	if msgCRCHash.Sum32() != binary.BigEndian.Uint32(frame[restLen-4:]) {
		return nil, nil, errors.New(errPrefix + " message crc mismatch")
	}
	return parseEventStreamHeaders(frame[:headersLen]), frame[headersLen : restLen-4], nil
}

func newBedrockEventStreamSSEReader(src io.ReadCloser) io.ReadCloser {
	pr, pw := io.Pipe()
	go func() {
		defer func() { _ = src.Close() }()
		br := bufio.NewReader(src)
		for {
			headers, payloadBytes, err := readEventStreamFrame(br, "bedrock eventstream")
			if errors.Is(err, io.EOF) {
				_ = pw.Close()
				return
			}
			if err != nil {
				_ = pw.CloseWithError(err)
				return
			}
			msgType := headers[":message-type"]
			if msgType == "exception" {
				_, _ = io.WriteString(pw, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"upstream stream error\"}}\n\n")
				_ = pw.Close()
				return
			}
			if msgType != "event" || headers[":event-type"] != "chunk" {
				continue
			}
			var chunk struct {
				Bytes string `json:"bytes"`
			}
			if json.Unmarshal(payloadBytes, &chunk) != nil || chunk.Bytes == "" {
				continue
			}
			decoded, err := base64.StdEncoding.DecodeString(chunk.Bytes)
			if err != nil || len(decoded) == 0 {
				continue
			}
			var ev struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal(decoded, &ev)
			if ev.Type != "" {
				_, _ = fmt.Fprintf(pw, "event: %s\ndata: %s\n\n", ev.Type, bytes.TrimSpace(decoded))
			} else {
				_, _ = fmt.Fprintf(pw, "data: %s\n\n", bytes.TrimSpace(decoded))
			}
		}
	}()
	return &closeBothReadCloser{ReadCloser: pr, extra: src}
}

type closeBothReadCloser struct {
	io.ReadCloser
	extra io.Closer
}

func (c *closeBothReadCloser) Close() error {
	err1 := c.ReadCloser.Close()
	err2 := c.extra.Close()
	if err1 != nil {
		return err1
	}
	return err2
}

func parseEventStreamHeaders(b []byte) map[string]string {
	out := make(map[string]string)
	for len(b) > 0 {
		nameLen := int(b[0])
		b = b[1:]
		if len(b) < nameLen+1 {
			break
		}
		name := string(b[:nameLen])
		b = b[nameLen:]
		valType := b[0]
		b = b[1:]
		switch valType {
		case 0, 1:
		case 2:
			if len(b) < 1 {
				return out
			}
			b = b[1:]
		case 3:
			if len(b) < 2 {
				return out
			}
			b = b[2:]
		case 4:
			if len(b) < 4 {
				return out
			}
			b = b[4:]
		case 5, 8:
			if len(b) < 8 {
				return out
			}
			b = b[8:]
		case 6, 7:
			if len(b) < 2 {
				return out
			}
			n := int(binary.BigEndian.Uint16(b[:2]))
			b = b[2:]
			if len(b) < n {
				return out
			}
			if valType == 7 {
				out[name] = string(b[:n])
			}
			b = b[n:]
		case 9:
			if len(b) < 16 {
				return out
			}
			b = b[16:]
		default:
			return out
		}
	}
	return out
}

type gcpServiceAccount struct {
	ClientEmail  string `json:"client_email"`
	PrivateKey   string `json:"private_key"`
	PrivateKeyID string `json:"private_key_id"`
	TokenURI     string `json:"token_uri"`
}

func (p *Plugin) sendVertex(ctx context.Context, method string, up modelgateway.Upstream, rest, query string,
	in, extra http.Header, body []byte, stream bool,
) (*http.Response, error) {
	projectID := strings.TrimSpace(up.CloudConfig.GCPProjectID)
	location := strings.ToLower(strings.TrimSpace(up.CloudConfig.GCPLocation))
	publisher := strings.TrimSpace(up.CloudConfig.GCPPublisher)
	if location == "" {
		location = "global"
	}
	credTrimmed := strings.TrimSpace(up.Credential.Value)
	if credTrimmed == "" {
		return nil, modelgateway.NewError(modelgateway.ErrorAuth, 0, nil)
	}
	useAPIKey := up.CloudConfig.GCPAuthMode == domain.GCPAuthModeAPIKey || !strings.HasPrefix(credTrimmed, "{")
	if publisher == "" {
		if useAPIKey || up.Protocol == wire.Gemini {
			publisher = domain.GCPPublisherGoogle
		} else {
			publisher = domain.GCPPublisherAnthropic
		}
	}
	if !useAPIKey && projectID == "" {
		return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}

	var cred modelgateway.Credential
	if useAPIKey {
		hdr := strings.ToLower(strings.TrimSpace(up.Credential.Header))
		if hdr == HeaderAuthorization || hdr == "bearer" {
			cred = modelgateway.Credential{Header: HeaderAuthorization, Value: credTrimmed}
		} else {
			cred = modelgateway.Credential{Header: HeaderXGoogAPIKey, Value: credTrimmed}
		}
	} else {
		accessToken, err := p.vertexAccessToken(ctx, up.TenantID, credTrimmed)
		if err != nil {
			return nil, err
		}
		cred = modelgateway.Credential{Header: HeaderAuthorization, Value: accessToken}
	}

	var base url.URL
	if up.BaseURL != nil {
		base = *up.BaseURL
	} else {
		base = url.URL{Scheme: "https", Host: domain.VertexHost(location)}
	}
	base.RawPath, base.Fragment, base.User = "", "", nil
	prefix := strings.TrimRight(base.Path, "/")
	for _, suf := range []string{"/v1beta1", "/v1"} {
		if strings.HasSuffix(prefix, suf) {
			prefix = strings.TrimSuffix(prefix, suf)
			break
		}
	}
	cleanRest := strings.Trim(rest, "/")

	if method == http.MethodGet && strings.HasSuffix(cleanRest, "models") {
		if projectID == "" {
			base.Path = prefix + "/v1/publishers/google/models"
		} else {
			base.Path = fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/%s/models",
				prefix, url.PathEscape(projectID), url.PathEscape(location), url.PathEscape(publisher))
		}
		base.RawQuery = query
		vxUp := up
		vxUp.Credential = cred
		if cred.Header == HeaderXGoogAPIKey {
			vxUp.Protocol = wire.Gemini
		}
		return p.sendDirect(ctx, http.MethodGet, vxUp, &base, in, extra, nil, false)
	}

	if useAPIKey && cred.Header == HeaderXGoogAPIKey && up.Protocol != wire.Gemini {
		return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
	}

	var sendBody []byte
	rawQuery := query
	switch up.Protocol {
	case wire.Gemini:
		pathModel, pathAction, hasAction := wire.ParseGeminiAction(cleanRest)
		modelID := strings.TrimSpace(up.Model)
		if modelID == "" {
			modelID = pathModel
		}
		if modelID == "" {
			return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
		}
		action := pathAction
		if !hasAction || action == "" {
			if stream {
				action = "streamGenerateContent"
			} else {
				action = "generateContent"
			}
		}
		sendBody = stripVertexGeminiFields(body)
		if projectID == "" {
			// external: Vertex Express Mode (API key without project_id) uses /v1/publishers/google/models/{model}:{action}.
			base.Path = fmt.Sprintf("%s/v1/publishers/google/models/%s:%s", prefix, url.PathEscape(modelID), action)
		} else {
			base.Path = fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/google/models/%s:%s",
				prefix, url.PathEscape(projectID), url.PathEscape(location), url.PathEscape(modelID), action)
		}
		if action == "streamGenerateContent" {
			q, _ := url.ParseQuery(rawQuery)
			if q == nil {
				q = url.Values{}
			}
			if q.Get("alt") == "" {
				q.Set("alt", "sse")
			}
			rawQuery = q.Encode()
		}
	case wire.Anthropic:
		if projectID == "" {
			return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
		}
		isCountTokens := strings.HasSuffix(cleanRest, "count_tokens")
		adapted, modelID, err := transformVertexAnthropicBody(body, up.Model, isCountTokens, stream)
		if err != nil {
			return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
		}
		sendBody = adapted
		if isCountTokens {
			// external: Vertex Anthropic count-tokens requires keeping "model" in the body and posting to count-tokens:rawPredict.
			base.Path = fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/anthropic/models/count-tokens:rawPredict",
				prefix, url.PathEscape(projectID), url.PathEscape(location))
		} else {
			suffix := ":rawPredict"
			if stream {
				suffix = ":streamRawPredict"
			}
			base.Path = fmt.Sprintf("%s/v1/projects/%s/locations/%s/publishers/anthropic/models/%s%s",
				prefix, url.PathEscape(projectID), url.PathEscape(location), url.PathEscape(modelID), suffix)
		}
	case wire.Chat:
		if projectID == "" {
			return nil, modelgateway.NewError(modelgateway.ErrorBadRequest, 0, nil)
		}
		sendBody = body
		base.Path = fmt.Sprintf("%s/v1beta1/projects/%s/locations/%s/endpoints/openapi/chat/completions",
			prefix, url.PathEscape(projectID), url.PathEscape(location))
	default:
		return nil, modelgateway.ErrUnsupported
	}
	base.RawQuery = rawQuery
	vxUp := up
	vxUp.Credential = cred
	return p.sendDirect(ctx, http.MethodPost, vxUp, &base, in, extra, sendBody, stream)
}

func transformVertexAnthropicBody(body []byte, modelOverride string, countTokens, stream bool) ([]byte, string, error) {
	var fieldBuf [16]wire.TopLevelField
	fn, overflow, ok := wire.ScanTopLevelFields(body, fieldBuf[:])
	if !ok {
		return nil, "", errors.New("invalid anthropic request body")
	}
	fields := fieldBuf[:fn]
	if overflow {
		obj, ok := wire.ParseTopLevelObject(body)
		if !ok {
			return nil, "", errors.New("invalid anthropic request body")
		}
		fields = obj.Fields
	}
	var (
		hasVer       bool
		hasModel     bool
		modelRaw     []byte
		streamCount  int
		streamIsTrue bool
	)
	for i := range fields {
		f := &fields[i]
		if f.KeyEquals(body, "anthropic_version") {
			hasVer = true
		} else if f.KeyEquals(body, "model") {
			hasModel = true
			modelRaw = f.ValRaw(body)
		} else if stream && f.KeyEquals(body, "stream") {
			streamCount++
			streamIsTrue = streamCount == 1 && bytes.Equal(f.ValRaw(body), jsonTrueLiteral)
		}
	}
	if countTokens {
		if hasVer {
			return body, "", nil
		}
		obj := wire.TopLevelObject{Src: body, Fields: fields}
		return obj.Splice(wire.SpliceOp{
			Kind:     wire.SpliceSetExact,
			Key:      "anthropic_version",
			RawValue: vertexAnthropicVersionJSON,
		}), "", nil
	}
	modelID := strings.TrimSpace(modelOverride)
	if modelID == "" {
		modelID = decodeTrimmedJSONString(modelRaw)
	}
	if modelID == "" {
		return nil, "", errors.New("missing model")
	}
	var ops [3]wire.SpliceOp
	nOps := 0
	if !hasVer {
		ops[nOps] = wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "anthropic_version", RawValue: vertexAnthropicVersionJSON}
		nOps++
	}
	if hasModel {
		ops[nOps] = wire.SpliceOp{Kind: wire.SpliceDeleteExact, Key: "model"}
		nOps++
	}
	if stream && !streamIsTrue {
		ops[nOps] = wire.SpliceOp{Kind: wire.SpliceSetExact, Key: "stream", RawValue: jsonTrueLiteral}
		nOps++
	}
	if nOps == 0 {
		return body, modelID, nil
	}
	obj := wire.TopLevelObject{Src: body, Fields: fields}
	return obj.Splice(ops[:nOps]...), modelID, nil
}

func stripVertexGeminiFields(body []byte) []byte {
	var fieldBuf [16]wire.TopLevelField
	nFields := 0
	var overflowFields []wire.TopLevelField
	hasModel, hasStream := false, false
	ok := wire.VisitObjectFields(body, func(f wire.TopLevelField) bool {
		if nFields < len(fieldBuf) {
			fieldBuf[nFields] = f
			nFields++
		} else {
			if overflowFields == nil {
				overflowFields = make([]wire.TopLevelField, nFields, 32)
				copy(overflowFields, fieldBuf[:nFields])
			}
			overflowFields = append(overflowFields, f)
		}
		if !hasModel && f.KeyEquals(body, "model") {
			hasModel = true
		} else if !hasStream && f.KeyEquals(body, "stream") {
			hasStream = true
		}
		return true
	})
	if !ok || (!hasModel && !hasStream) {
		return body
	}
	fields := overflowFields
	if fields == nil {
		fields = make([]wire.TopLevelField, nFields)
		copy(fields, fieldBuf[:nFields])
	}
	var ops [2]wire.SpliceOp
	nOps := 0
	if hasModel {
		ops[nOps] = wire.SpliceOp{Kind: wire.SpliceDeleteExact, Key: "model"}
		nOps++
	}
	if hasStream {
		ops[nOps] = wire.SpliceOp{Kind: wire.SpliceDeleteExact, Key: "stream"}
		nOps++
	}
	obj := wire.TopLevelObject{Src: body, Fields: fields}
	return obj.Splice(ops[:nOps]...)
}

func allowedVertexTokenURI(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "oauth2.googleapis.com" || host == "www.googleapis.com"
}

func (p *Plugin) vertexAccessToken(ctx context.Context, tenantID, rawCred string) (string, error) {
	trimmed := strings.TrimSpace(rawCred)
	if trimmed == "" {
		return "", modelgateway.NewError(modelgateway.ErrorAuth, 0, nil)
	}
	if !strings.HasPrefix(trimmed, "{") {
		return trimmed, nil
	}
	var sa gcpServiceAccount
	if err := json.Unmarshal([]byte(trimmed), &sa); err != nil || sa.ClientEmail == "" || sa.PrivateKey == "" {
		return "", modelgateway.NewError(modelgateway.ErrorAuth, 0, nil)
	}
	tokenURI := strings.TrimSpace(sa.TokenURI)
	if tokenURI == "" {
		tokenURI = vertexDefaultTokenURI
	} else if !allowedVertexTokenURI(tokenURI) {
		return "", modelgateway.NewError(modelgateway.ErrorAuth, 0, nil)
	}
	cacheKey := sha256Hex([]byte(tenantID + "\x00" + trimmed))
	now := p.clock.Now().UTC()
	if tok, ok := p.vertexTokens.get(cacheKey, now); ok {
		return tok, nil
	}
	v, err, _ := p.vertexTokens.sf.Do(cacheKey, func() (any, error) {
		now := p.clock.Now().UTC()
		if tok, ok := p.vertexTokens.get(cacheKey, now); ok {
			return tok, nil
		}
		privKey, err := parseRSAPrivateKey(sa.PrivateKey)
		if err != nil {
			return "", modelgateway.NewError(modelgateway.ErrorAuth, 0, nil)
		}
		token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
			"iss":   sa.ClientEmail,
			"scope": vertexCloudScope,
			"aud":   tokenURI,
			"iat":   now.Unix(),
			"exp":   now.Add(time.Hour).Unix(),
		})
		if sa.PrivateKeyID != "" {
			token.Header["kid"] = sa.PrivateKeyID
		}
		assertion, err := token.SignedString(privKey)
		if err != nil {
			return "", modelgateway.NewError(modelgateway.ErrorInternal, 0, nil)
		}
		form := url.Values{
			"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
			"assertion":  {assertion},
		}
		reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, tokenURI, strings.NewReader(form.Encode()))
		if err != nil {
			return "", modelgateway.NewError(modelgateway.ErrorInternal, 0, nil)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("User-Agent", p.agent)
		res, err := p.client.Do(req)
		if err != nil {
			return "", modelgateway.NewError(modelgateway.ErrorUpstreamUnreachable, 0, unreachable(err))
		}
		defer func() { _ = res.Body.Close() }()
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		defer clear(raw)
		if res.StatusCode >= http.StatusBadRequest {
			return "", modelgateway.NewError(modelgateway.ErrorAuth, res.StatusCode, nil)
		}
		var tokResp struct {
			AccessToken string `json:"access_token"`
			ExpiresIn   int64  `json:"expires_in"`
		}
		if json.Unmarshal(raw, &tokResp) != nil || tokResp.AccessToken == "" {
			return "", modelgateway.NewError(modelgateway.ErrorAuth, res.StatusCode, nil)
		}
		ttl := time.Duration(tokResp.ExpiresIn) * time.Second
		if ttl <= 0 || ttl > time.Hour {
			ttl = 55 * time.Minute
		}
		p.vertexTokens.set(cacheKey, tokResp.AccessToken, now.Add(ttl), now)
		return tokResp.AccessToken, nil
	})
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) && modelgateway.Classify(err) == modelgateway.ErrorUpstreamUnreachable {
			return "", modelgateway.NewError(modelgateway.ErrorClientAborted, 0, context.Canceled)
		}
		return "", err
	}
	tok, _ := v.(string)
	return tok, nil
}

func parseRSAPrivateKey(pemStr string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemStr))
	if block == nil {
		return nil, errors.New("invalid PEM block")
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		if rsaKey, ok := key.(*rsa.PrivateKey); ok {
			return rsaKey, nil
		}
		return nil, errors.New("not an RSA private key")
	}
	return x509.ParsePKCS1PrivateKey(block.Bytes)
}
