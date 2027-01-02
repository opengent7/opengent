package native

import (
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
	"sync/atomic"
	"time"
	"unicode/utf8"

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
	jsonNullLiteral             = []byte("null")
)

type vertexTokenEntry struct {
	token  string
	expiry time.Time
}

type vertexTokenCache struct {
	mu      sync.RWMutex
	entries map[[sha256.Size]byte]vertexTokenEntry
	sf      singleflight.Group
}

func (c *vertexTokenCache) get(key [sha256.Size]byte, now time.Time) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.entries == nil {
		return "", false
	}
	e, ok := c.entries[key]
	if !ok || now.Add(5*time.Minute).After(e.expiry) {
		return "", false
	}
	return e.token, true
}

func (c *vertexTokenCache) set(key [sha256.Size]byte, token string, expiry, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[[sha256.Size]byte]vertexTokenEntry)
	}
	if len(c.entries) >= 256 {
		for k, v := range c.entries {
			if now.Add(5 * time.Minute).After(v.expiry) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= 256 {
			var oldestKey [sha256.Size]byte
			hasOldest := false
			var oldestExp time.Time
			for k, v := range c.entries {
				if !hasOldest || v.expiry.Before(oldestExp) {
					oldestKey, oldestExp, hasOldest = k, v.expiry, true
				}
			}
			if hasOldest {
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

const (
	eventStreamMinFrameLen     = 16
	eventStreamMaxFrameLen     = 16 << 20
	eventStreamMaxOutBufAlloc  = 6*eventStreamMaxFrameLen + (1 << 20)
	eventStreamReadBufSize     = 4096
	eventStreamMaxPooledBufCap = 64 << 10
	eventStreamMaxEmptyReads   = 100
)

var (
	eventStreamHdrMessageType   = []byte(":message-type")
	eventStreamHdrEventType     = []byte(":event-type")
	eventStreamHdrExceptionType = []byte(":exception-type")

	eventStreamMsgTypeEvent     = []byte("event")
	eventStreamMsgTypeException = []byte("exception")
	eventStreamMsgTypeError     = []byte("error")

	eventStreamEventChunk = []byte("chunk")

	eventStreamReadBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, eventStreamReadBufSize)
			return &b
		},
	}
	eventStreamScratchBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, 0, 1024)
			return &b
		},
	}
)

type eventStreamHeaders struct {
	messageType   []byte
	eventType     []byte
	exceptionType []byte
}

func getEventStreamBuf() *[]byte {
	p := eventStreamScratchBufPool.Get().(*[]byte)
	*p = (*p)[:0]
	return p
}

func putEventStreamBuf(p *[]byte) {
	if p == nil {
		return
	}
	clear((*p)[:cap(*p)])
	if cap(*p) <= eventStreamMaxPooledBufCap {
		*p = (*p)[:0]
		eventStreamScratchBufPool.Put(p)
	}
}

func putEventStreamReadBuf(p *[]byte) {
	if p == nil {
		return
	}
	clear((*p)[:cap(*p)])
	if cap(*p) == eventStreamReadBufSize {
		*p = (*p)[:eventStreamReadBufSize]
		eventStreamReadBufPool.Put(p)
	}
}

type eventStreamFrameReader struct {
	src       io.ReadCloser
	errPrefix string

	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error

	stateMu     sync.Mutex
	reading     bool
	closedState bool
	closeCalled bool
	released    bool

	mu            sync.Mutex
	prelude       [12]byte
	rbufPtr       *[]byte
	rpos          int
	rend          int
	srcErr        error
	frameBufPtr   *[]byte
	largeFrame    []byte
	outBufPtr     *[]byte
	outOff        int
	decodeBufPtr  *[]byte
	scratchBufPtr *[]byte
	largeScratch  []byte
	eof           bool
	err           error
}

func (r *eventStreamFrameReader) closeSrc() {
	r.closeOnce.Do(func() {
		if r.src != nil {
			r.closeErr = r.src.Close()
		}
	})
}

func (r *eventStreamFrameReader) beginReadLocked() bool {
	r.stateMu.Lock()
	if r.closedState {
		r.stateMu.Unlock()
		return false
	}
	r.reading = true
	r.stateMu.Unlock()
	return true
}

func (r *eventStreamFrameReader) endReadLocked(panicked bool) {
	r.stateMu.Lock()
	r.reading = false
	if panicked {
		r.closedState = true
		r.closed.Store(true)
	}
	needRelease := (r.closedState || panicked) && !r.released
	if needRelease {
		r.released = true
	}
	r.stateMu.Unlock()
	if needRelease {
		r.releaseLocked()
	}
}

func (r *eventStreamFrameReader) Close() error {
	r.stateMu.Lock()
	first := !r.closeCalled
	r.closeCalled = true
	r.closedState = true
	r.closed.Store(true)
	r.stateMu.Unlock()

	defer func() {
		r.stateMu.Lock()
		canRelease := !r.reading && !r.released
		if canRelease {
			r.released = true
		}
		r.stateMu.Unlock()
		if canRelease {
			r.mu.Lock()
			r.releaseLocked()
			r.mu.Unlock()
		}
	}()

	r.closeSrc()
	if first {
		return r.closeErr
	}
	return nil
}

func (r *eventStreamFrameReader) releaseLocked() {
	r.prelude = [12]byte{}
	if r.rbufPtr != nil {
		putEventStreamReadBuf(r.rbufPtr)
		r.rbufPtr = nil
		r.rpos = 0
		r.rend = 0
	}
	if r.frameBufPtr != nil {
		putEventStreamBuf(r.frameBufPtr)
		r.frameBufPtr = nil
	}
	if r.largeFrame != nil {
		clear(r.largeFrame)
		r.largeFrame = nil
	}
	if r.outBufPtr != nil {
		putEventStreamBuf(r.outBufPtr)
		r.outBufPtr = nil
		r.outOff = 0
	}
	if r.decodeBufPtr != nil {
		putEventStreamBuf(r.decodeBufPtr)
		r.decodeBufPtr = nil
	}
	if r.scratchBufPtr != nil {
		putEventStreamBuf(r.scratchBufPtr)
		r.scratchBufPtr = nil
	}
	if r.largeScratch != nil {
		clear(r.largeScratch)
		r.largeScratch = nil
	}
}

func (r *eventStreamFrameReader) trimLargeFrameLocked() {
	if r.largeFrame != nil {
		clear(r.largeFrame)
		r.largeFrame = nil
	}
	if r.largeScratch != nil {
		clear(r.largeScratch)
		r.largeScratch = nil
	}
}

func commitBufZeroOld(ptr *[]byte, oldFull, next []byte) {
	if cap(oldFull) > 0 && (cap(next) == 0 || &oldFull[:1][0] != &next[:1][0]) {
		clear(oldFull)
	}
	*ptr = next
}

func (r *eventStreamFrameReader) resetOutBufLocked() {
	r.outOff = 0
	if r.outBufPtr == nil {
		return
	}
	if cap(*r.outBufPtr) > eventStreamMaxPooledBufCap {
		clear((*r.outBufPtr)[:cap(*r.outBufPtr)])
		r.outBufPtr = nil
		return
	}
	*r.outBufPtr = (*r.outBufPtr)[:0]
}

func (r *eventStreamFrameReader) ensureOutBufLocked(extra int) []byte {
	if r.outBufPtr == nil {
		r.outBufPtr = getEventStreamBuf()
		r.outOff = 0
	}
	out := *r.outBufPtr
	if extra <= 0 || cap(out)-len(out) >= extra {
		return out
	}
	if extra > eventStreamMaxOutBufAlloc || len(out) > eventStreamMaxOutBufAlloc-extra {
		return out
	}
	need := len(out) + extra
	newCap := need
	if cap(out) <= eventStreamMaxOutBufAlloc/2 && cap(out)*2 > newCap {
		newCap = cap(out) * 2
	}
	grown := make([]byte, len(out), newCap)
	copy(grown, out)
	clear(out[:cap(out)])
	*r.outBufPtr = grown
	return grown
}

func (r *eventStreamFrameReader) appendOutStringLocked(s string) {
	out := r.ensureOutBufLocked(len(s))
	out = append(out, s...)
	*r.outBufPtr = out
}

func (r *eventStreamFrameReader) drainOutLocked(p []byte) (int, bool) {
	if r.outBufPtr == nil || r.outOff >= len(*r.outBufPtr) {
		return 0, false
	}
	if len(p) == 0 {
		return 0, true
	}
	out := *r.outBufPtr
	n := copy(p, out[r.outOff:])
	r.outOff += n
	if r.outOff >= len(out) {
		r.resetOutBufLocked()
	}
	return n, true
}

func (r *eventStreamFrameReader) readFromSrcLocked(dst []byte) (int, error) {
	if r.srcErr != nil {
		err := r.srcErr
		r.srcErr = nil
		return 0, err
	}
	if r.src == nil {
		return 0, io.EOF
	}
	for range eventStreamMaxEmptyReads {
		if r.closed.Load() {
			return 0, io.ErrClosedPipe
		}
		n, err := r.src.Read(dst)
		if n > 0 || err != nil {
			return n, err
		}
	}
	return 0, io.ErrNoProgress
}

func (r *eventStreamFrameReader) fillReadBufLocked() error {
	if r.rbufPtr == nil {
		r.rbufPtr = eventStreamReadBufPool.Get().(*[]byte)
	}
	rbuf := *r.rbufPtr
	n, err := r.readFromSrcLocked(rbuf)
	r.rpos = 0
	r.rend = n
	if n > 0 {
		r.srcErr = err
		return nil
	}
	return err
}

func (r *eventStreamFrameReader) nextFrameLocked() (eventStreamHeaders, []byte, error) {
	if r.closed.Load() {
		return eventStreamHeaders{}, nil, io.ErrClosedPipe
	}
	if r.rend-r.rpos >= 12 {
		rbuf := *r.rbufPtr
		start := r.rpos
		totalLen := binary.BigEndian.Uint32(rbuf[start : start+4])
		headersLen := binary.BigEndian.Uint32(rbuf[start+4 : start+8])
		preludeCRC := binary.BigEndian.Uint32(rbuf[start+8 : start+12])
		if totalLen < eventStreamMinFrameLen || totalLen > eventStreamMaxFrameLen || headersLen > totalLen-eventStreamMinFrameLen {
			return eventStreamHeaders{}, nil, errors.New("invalid " + r.errPrefix + " frame length")
		}
		if crc32.ChecksumIEEE(rbuf[start:start+8]) != preludeCRC {
			return eventStreamHeaders{}, nil, errors.New(r.errPrefix + " prelude crc mismatch")
		}
		if r.rend-start >= int(totalLen) {
			frameEnd := start + int(totalLen)
			r.rpos = frameEnd
			if crc32.ChecksumIEEE(rbuf[start:frameEnd-4]) != binary.BigEndian.Uint32(rbuf[frameEnd-4:frameEnd]) {
				return eventStreamHeaders{}, nil, errors.New(r.errPrefix + " message crc mismatch")
			}
			hdrStart := start + 12
			hdrEnd := hdrStart + int(headersLen)
			return scanEventStreamHeaders(rbuf[hdrStart:hdrEnd]), rbuf[hdrEnd : frameEnd-4], nil
		}
	}

	prelude := &r.prelude
	got := 0
	if r.rpos < r.rend {
		n := copy(prelude[:], (*r.rbufPtr)[r.rpos:r.rend])
		got += n
		r.rpos += n
	}
	for got < 12 {
		if err := r.fillReadBufLocked(); err != nil {
			if errors.Is(err, io.EOF) {
				if got == 0 {
					return eventStreamHeaders{}, nil, io.EOF
				}
				return eventStreamHeaders{}, nil, io.ErrUnexpectedEOF
			}
			return eventStreamHeaders{}, nil, err
		}
		n := copy(prelude[got:], (*r.rbufPtr)[r.rpos:r.rend])
		got += n
		r.rpos += n
	}

	totalLen := binary.BigEndian.Uint32(prelude[0:4])
	headersLen := binary.BigEndian.Uint32(prelude[4:8])
	preludeCRC := binary.BigEndian.Uint32(prelude[8:12])
	if totalLen < eventStreamMinFrameLen || totalLen > eventStreamMaxFrameLen || headersLen > totalLen-eventStreamMinFrameLen {
		return eventStreamHeaders{}, nil, errors.New("invalid " + r.errPrefix + " frame length")
	}
	if crc32.ChecksumIEEE(prelude[0:8]) != preludeCRC {
		return eventStreamHeaders{}, nil, errors.New(r.errPrefix + " prelude crc mismatch")
	}

	restLen := int(totalLen) - 12
	if restLen < 4 || restLen > eventStreamMaxFrameLen-12 {
		return eventStreamHeaders{}, nil, errors.New("invalid " + r.errPrefix + " frame length")
	}
	var frame []byte
	if r.rend-r.rpos >= restLen {
		frame = (*r.rbufPtr)[r.rpos : r.rpos+restLen]
		r.rpos += restLen
	} else {
		var fb []byte
		if restLen > eventStreamMaxPooledBufCap {
			fb = make([]byte, restLen)
			r.largeFrame = fb
		} else {
			if r.frameBufPtr == nil {
				r.frameBufPtr = getEventStreamBuf()
			}
			fb = *r.frameBufPtr
			if cap(fb) < restLen {
				clear(fb[:cap(fb)])
				fb = make([]byte, restLen)
				*r.frameBufPtr = fb
			} else {
				fb = fb[:restLen]
				*r.frameBufPtr = fb
			}
		}
		have := 0
		if r.rpos < r.rend {
			n := copy(fb, (*r.rbufPtr)[r.rpos:r.rend])
			have += n
			r.rpos += n
		}
		for have < restLen {
			rem := restLen - have
			if rem >= eventStreamReadBufSize {
				n, err := r.readFromSrcLocked(fb[have:restLen])
				have += n
				if err != nil {
					if have == restLen {
						r.srcErr = err
						break
					}
					if errors.Is(err, io.EOF) {
						return eventStreamHeaders{}, nil, io.ErrUnexpectedEOF
					}
					return eventStreamHeaders{}, nil, err
				}
				continue
			}
			if err := r.fillReadBufLocked(); err != nil {
				if errors.Is(err, io.EOF) {
					return eventStreamHeaders{}, nil, io.ErrUnexpectedEOF
				}
				return eventStreamHeaders{}, nil, err
			}
			n := copy(fb[have:restLen], (*r.rbufPtr)[r.rpos:r.rend])
			have += n
			r.rpos += n
		}
		frame = fb
	}

	crc := crc32.ChecksumIEEE(prelude[:])
	crc = crc32.Update(crc, crc32.IEEETable, frame[:restLen-4])
	if crc != binary.BigEndian.Uint32(frame[restLen-4:]) {
		return eventStreamHeaders{}, nil, errors.New(r.errPrefix + " message crc mismatch")
	}
	return scanEventStreamHeaders(frame[:headersLen]), frame[headersLen : restLen-4], nil
}

type bedrockEventStreamSSEReader struct {
	eventStreamFrameReader
}

func newBedrockEventStreamSSEReader(src io.ReadCloser) io.ReadCloser {
	return &bedrockEventStreamSSEReader{
		eventStreamFrameReader: eventStreamFrameReader{
			src:       src,
			errPrefix: "bedrock eventstream",
		},
	}
}

func (r *bedrockEventStreamSSEReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	if !r.beginReadLocked() {
		r.mu.Unlock()
		return 0, io.ErrClosedPipe
	}
	defer func() {
		rec := recover()
		r.endReadLocked(rec != nil)
		r.mu.Unlock()
		if rec != nil {
			panic(rec)
		}
	}()

	for {
		if n, ok := r.drainOutLocked(p); ok {
			return n, nil
		}
		if r.eof {
			r.closeSrc()
			r.releaseLocked()
			return 0, io.EOF
		}
		if r.err != nil {
			r.closeSrc()
			r.releaseLocked()
			return 0, r.err
		}
		if len(p) == 0 {
			return 0, nil
		}

		hdr, payload, err := r.nextFrameLocked()
		if errors.Is(err, io.EOF) {
			if r.closed.Load() {
				return 0, io.ErrClosedPipe
			}
			r.eof = true
			r.closeSrc()
			r.releaseLocked()
			return 0, io.EOF
		}
		if err != nil {
			r.trimLargeFrameLocked()
			if r.closed.Load() {
				r.releaseLocked()
				return 0, io.ErrClosedPipe
			}
			r.err = err
			r.closeSrc()
			r.releaseLocked()
			return 0, err
		}
		if r.closed.Load() {
			r.trimLargeFrameLocked()
			r.releaseLocked()
			return 0, io.ErrClosedPipe
		}
		stop := r.handleFrameLocked(hdr, payload)
		r.trimLargeFrameLocked()
		if stop {
			r.eof = true
			r.closeSrc()
		}
	}
}

func (r *bedrockEventStreamSSEReader) handleFrameLocked(hdr eventStreamHeaders, payload []byte) bool {
	if bytes.Equal(hdr.messageType, eventStreamMsgTypeException) || bytes.Equal(hdr.messageType, eventStreamMsgTypeError) {
		r.appendOutStringLocked("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"upstream stream error\"}}\n\n")
		return true
	}
	if !bytes.Equal(hdr.messageType, eventStreamMsgTypeEvent) || !bytes.Equal(hdr.eventType, eventStreamEventChunk) {
		return false
	}
	b64, ok := r.extractChunkBytesLocked(payload)
	if !ok || len(b64) == 0 || len(b64) > 3*eventStreamMaxFrameLen {
		return false
	}
	maxDecLen := base64.StdEncoding.DecodedLen(len(b64))
	if maxDecLen <= 0 || maxDecLen > 3*eventStreamMaxFrameLen {
		return false
	}
	var decodeDst []byte
	if maxDecLen <= eventStreamMaxPooledBufCap {
		if r.decodeBufPtr == nil {
			r.decodeBufPtr = getEventStreamBuf()
		}
		buf := *r.decodeBufPtr
		if cap(buf) < maxDecLen {
			clear(buf[:cap(buf)])
			buf = make([]byte, maxDecLen)
		} else {
			buf = buf[:maxDecLen]
		}
		*r.decodeBufPtr = buf
		decodeDst = buf
	} else {
		decodeDst = make([]byte, maxDecLen)
		defer clear(decodeDst)
	}
	nDec, err := base64.StdEncoding.Decode(decodeDst, b64)
	if err != nil || nDec == 0 {
		return false
	}
	decoded := decodeDst[:nDec]
	evType := r.extractEventTypeLocked(decoded)
	trimmed := bytes.TrimSpace(decoded)
	if len(evType) > 0 {
		out := r.ensureOutBufLocked(len("event: ") + len(evType) + len("\ndata: ") + len(trimmed) + 2)
		out = append(out, "event: "...)
		out = append(out, evType...)
		out = append(out, "\ndata: "...)
		out = append(out, trimmed...)
		out = append(out, '\n', '\n')
		*r.outBufPtr = out
	} else {
		out := r.ensureOutBufLocked(len("data: ") + len(trimmed) + 2)
		out = append(out, "data: "...)
		out = append(out, trimmed...)
		out = append(out, '\n', '\n')
		*r.outBufPtr = out
	}
	return false
}

func (r *bedrockEventStreamSSEReader) unescapeIntoScratchLocked(raw []byte) ([]byte, bool) {
	if len(raw) > eventStreamMaxFrameLen {
		return nil, false
	}
	maxNeed := len(raw)
	if !utf8.Valid(raw) {
		maxNeed = 3 * len(raw)
	}
	if maxNeed > 3*eventStreamMaxFrameLen {
		return nil, false
	}
	if maxNeed <= eventStreamMaxPooledBufCap {
		if r.scratchBufPtr == nil {
			r.scratchBufPtr = getEventStreamBuf()
		}
		buf := *r.scratchBufPtr
		if cap(buf) < maxNeed {
			clear(buf[:cap(buf)])
			buf = make([]byte, 0, maxNeed)
			*r.scratchBufPtr = buf
		} else {
			buf = buf[:0]
		}
		oldFull := buf[:cap(buf)]
		out, ok := wire.AppendUnescapedJSONString(buf, raw, 0)
		commitBufZeroOld(r.scratchBufPtr, oldFull, out)
		if !ok {
			*r.scratchBufPtr = (*r.scratchBufPtr)[:0]
			return nil, false
		}
		return out, true
	}
	if r.largeScratch != nil {
		clear(r.largeScratch)
		r.largeScratch = nil
	}
	buf := make([]byte, 0, maxNeed)
	oldFull := buf[:cap(buf)]
	out, ok := wire.AppendUnescapedJSONString(buf, raw, 0)
	if cap(oldFull) > 0 && (cap(out) == 0 || &oldFull[:1][0] != &out[:1][0]) {
		clear(oldFull)
	}
	r.largeScratch = out[:cap(out)]
	if !ok {
		return nil, false
	}
	return out, true
}

func (r *bedrockEventStreamSSEReader) extractChunkBytesLocked(payload []byte) ([]byte, bool) {
	var fields [8]wire.TopLevelField
	n, overflow, valid := wire.ScanTopLevelFields(payload, fields[:])
	if !valid {
		return nil, false
	}
	if !overflow {
		var (
			seenBytes bool
			rawVal    []byte
			fallback  bool
		)
		for i := range n {
			f := fields[i]
			if f.HasEscape || f.HasNonASCII {
				fallback = true
				break
			}
			if f.KeyEqualFold(payload, "bytes") {
				if seenBytes {
					fallback = true
					break
				}
				seenBytes = true
				rawVal = f.ValRaw(payload)
			}
		}
		if !fallback {
			if !seenBytes || bytes.Equal(rawVal, jsonNullLiteral) {
				return nil, false
			}
			if len(rawVal) < 2 || rawVal[0] != '"' || rawVal[len(rawVal)-1] != '"' {
				return nil, false
			}
			if len(rawVal) == 2 {
				return nil, false
			}
			inner := rawVal[1 : len(rawVal)-1]
			if bytes.IndexByte(inner, '\\') < 0 {
				if utf8.Valid(inner) {
					return inner, true
				}
			} else if unesc, ok := r.unescapeIntoScratchLocked(rawVal); ok {
				return unesc, len(unesc) > 0
			}
		}
	}
	var chunk struct {
		Bytes string `json:"bytes"`
	}
	if json.Unmarshal(payload, &chunk) != nil || chunk.Bytes == "" {
		return nil, false
	}
	return []byte(chunk.Bytes), true
}

func (r *bedrockEventStreamSSEReader) extractEventTypeLocked(decoded []byte) []byte {
	var fields [8]wire.TopLevelField
	n, overflow, valid := wire.ScanTopLevelFields(decoded, fields[:])
	if !valid {
		return nil
	}
	if !overflow {
		var (
			seenType bool
			rawVal   []byte
			fallback bool
		)
		for i := range n {
			f := fields[i]
			if f.HasEscape || f.HasNonASCII {
				fallback = true
				break
			}
			if f.KeyEqualFold(decoded, "type") {
				if seenType {
					fallback = true
					break
				}
				seenType = true
				rawVal = f.ValRaw(decoded)
			}
		}
		if !fallback {
			if !seenType || bytes.Equal(rawVal, jsonNullLiteral) {
				return nil
			}
			if len(rawVal) < 2 || rawVal[0] != '"' || rawVal[len(rawVal)-1] != '"' {
				return nil
			}
			if len(rawVal) == 2 {
				return nil
			}
			inner := rawVal[1 : len(rawVal)-1]
			if bytes.IndexByte(inner, '\\') < 0 {
				if utf8.Valid(inner) {
					return inner
				}
			} else if unesc, ok := r.unescapeIntoScratchLocked(rawVal); ok {
				return unesc
			}
		}
	}
	var ev struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(decoded, &ev)
	if ev.Type == "" {
		return nil
	}
	return []byte(ev.Type)
}

func scanEventStreamHeaders(b []byte) eventStreamHeaders {
	var out eventStreamHeaders
	for len(b) > 0 {
		nameLen := int(b[0])
		b = b[1:]
		if len(b) < nameLen+1 {
			break
		}
		name := b[:nameLen]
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
				switch {
				case bytes.Equal(name, eventStreamHdrMessageType):
					out.messageType = b[:n]
				case bytes.Equal(name, eventStreamHdrEventType):
					out.eventType = b[:n]
				case bytes.Equal(name, eventStreamHdrExceptionType):
					out.exceptionType = b[:n]
				}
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

func vertexTokenCacheKey(tenantID, trimmed string) [sha256.Size]byte {
	h := sha256.New()
	var buf [256]byte
	for s := tenantID; len(s) > 0; {
		n := copy(buf[:], s)
		_, _ = h.Write(buf[:n])
		s = s[n:]
	}
	buf[0] = 0
	_, _ = h.Write(buf[:1])
	for s := trimmed; len(s) > 0; {
		n := copy(buf[:], s)
		_, _ = h.Write(buf[:n])
		s = s[n:]
	}
	clear(buf[:])
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
}

func (p *Plugin) vertexAccessToken(ctx context.Context, tenantID, rawCred string) (string, error) {
	trimmed := strings.TrimSpace(rawCred)
	if trimmed == "" {
		return "", modelgateway.NewError(modelgateway.ErrorAuth, 0, nil)
	}
	if !strings.HasPrefix(trimmed, "{") {
		return trimmed, nil
	}
	cacheKey := vertexTokenCacheKey(tenantID, trimmed)
	now := p.clock.Now().UTC()
	if tok, ok := p.vertexTokens.get(cacheKey, now); ok {
		return tok, nil
	}
	sfKey := hex.EncodeToString(cacheKey[:])
	v, err, _ := p.vertexTokens.sf.Do(sfKey, func() (any, error) {
		now := p.clock.Now().UTC()
		if tok, ok := p.vertexTokens.get(cacheKey, now); ok {
			return tok, nil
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
