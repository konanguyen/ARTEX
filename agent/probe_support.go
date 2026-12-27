package agent

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Autumn-27/artex/intercept"
	"github.com/Autumn-27/artex/traffic"
	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
	nethtml "golang.org/x/net/html"
	"golang.org/x/net/http/httpguts"
)

const (
	probeTimeoutMS        = 10_000
	probeMaxRun           = 4 * time.Minute
	probeMaxFailures      = 2
	probeMaxBodyBytes     = 4 << 20 // 4 MiB body read cap
	probeJSONMaxBytes     = 4 << 20 // cumulative path/token budget per JSON page
	probeMaxCheckpointLen = 64 << 10
)

// Places of a request that withProbeValue can fill.
const (
	probeInQuery  = "query"
	probeInForm   = "form"
	probeInJSON   = "json"
	probeInPath   = "path"
	probeInCookie = "cookie"
	probeInHeader = "header"
)

// probePlaces lists probe locations in the order searched when "in" is omitted.
var probePlaces = []string{probeInQuery, probeInForm, probeInJSON, probeInPath, probeInCookie, probeInHeader}

var probeFixedHeaders = probeWordSet("host", "content-length", "transfer-encoding", "connection", "te", "trailer", "upgrade", "expect")

var probeJSONPathReplacer = strings.NewReplacer("~", "~0", "/", "~1", "#", "~2", "=", "~3")

// probeHeader is a single HTTP header name/value pair.
type probeHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// probeAnswer is one decoded HTTP response used for deterministic comparison.
type probeAnswer struct {
	Status  int
	Headers []probeHeader
	Body    []byte
	Whole   bool
}

// probeAnswerSummary is the compact response metadata returned in tool outputs.
type probeAnswerSummary struct {
	Status     int    `json:"status,omitempty"`
	Bytes      int    `json:"bytes"`
	ExchangeID string `json:"exchange_id,omitempty"`
	Error      string `json:"error,omitempty"`

	ms int64
}

// probeExchange is a recorded or user-supplied HTTP exchange that can be probed.
type probeExchange struct {
	ID      string
	Method  string
	URL     string
	Headers []probeHeader
	Body    []byte
	Answer  probeAnswer
}

// probeHTTPRequest is a single outbound HTTP request constructed by a prober.
type probeHTTPRequest struct {
	Method    string
	URL       string
	Headers   []probeHeader
	Body      []byte
	TimeoutMS int
}

// probeSender sends one request at a time through the intercept gate and traffic
// proxy (when active), stopping on policy blocks, rate limits, or repeated errors.
type probeSender struct {
	ctx            context.Context
	tool           string
	tr             *traffic.Traffic
	client         *http.Client
	sent, failures int
	stopped        string
}

func newProbeSender(ctx context.Context, tool string, tr *traffic.Traffic) *probeSender {
	return &probeSender{
		ctx:  ctx,
		tool: tool,
		tr:   tr,
	}
}

func (s *probeSender) httpClient(timeoutMS int) *http.Client {
	timeout := time.Duration(timeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = probeTimeoutMS * time.Millisecond
	}
	if s.client != nil && s.client.Timeout == timeout {
		return s.client
	}
	tr := &http.Transport{
		DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
	}
	if s.tr != nil {
		if proxyAddr := s.tr.ProxyAddr(); proxyAddr != "" && !strings.HasSuffix(proxyAddr, ":0") {
			if u, err := url.Parse(proxyAddr); err == nil {
				// Probe whether the MITM proxy listener is actually accepting connections.
				if conn, derr := net.DialTimeout("tcp", u.Host, 200*time.Millisecond); derr == nil {
					_ = conn.Close()
					tr.Proxy = http.ProxyURL(u)
					if caPath := s.tr.CACertPath(); caPath != "" {
						if pemData, rerr := os.ReadFile(caPath); rerr == nil {
							pool, _ := x509.SystemCertPool()
							if pool == nil {
								pool = x509.NewCertPool()
							}
							if pool.AppendCertsFromPEM(pemData) {
								tr.TLSClientConfig = &tls.Config{RootCAs: pool}
							}
						}
					}
				}
			}
		}
	}
	s.client = &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return s.client
}

// validateProbeRequests checks every request URL against the intercept target gate.
func validateProbeRequests(ctx context.Context, tool string, reqs []probeHTTPRequest) error {
	for _, req := range reqs {
		res := intercept.GateRenderedURL(ctx, tool, req.URL)
		if res.Code != "" {
			if res.Reason != "" {
				return errors.New(res.Reason)
			}
			return errors.New("blocked by target gate (" + res.Code + ")")
		}
	}
	return nil
}

// deliver sends one request and records/classifies the answer.
func (s *probeSender) deliver(req probeHTTPRequest, _ bool) (probeAnswer, probeAnswerSummary) {
	if s.stopped != "" {
		return probeAnswer{}, probeAnswerSummary{Error: "not_sent"}
	}
	if err := validateProbeRequests(s.ctx, s.tool, []probeHTTPRequest{req}); err != nil {
		s.stopped = "blocked_by_policy"
		return probeAnswer{}, probeAnswerSummary{Error: "blocked_by_policy"}
	}
	if s.ctx != nil && s.ctx.Err() != nil {
		s.stopped = "time_or_cancel"
		return probeAnswer{}, probeAnswerSummary{Error: "time_or_cancel"}
	}

	var beforeRowID int64
	if s.tr != nil && s.tr.DB() != nil {
		_ = s.tr.DB().QueryRow(`SELECT COALESCE(MAX(rowid), 0) FROM exchanges`).Scan(&beforeRowID)
	}

	var bodyReader io.Reader
	if len(req.Body) > 0 {
		bodyReader = bytes.NewReader(req.Body)
	}
	httpReq, err := http.NewRequestWithContext(s.ctx, req.Method, req.URL, bodyReader)
	if err != nil {
		return probeAnswer{}, probeAnswerSummary{Error: "invalid_request"}
	}
	for _, h := range req.Headers {
		if strings.EqualFold(h.Name, "Content-Length") {
			continue
		}
		httpReq.Header.Add(h.Name, h.Value)
	}

	s.sent++
	start := time.Now()
	resp, err := s.httpClient(req.TimeoutMS).Do(httpReq)
	elapsedMS := time.Since(start).Milliseconds()

	if err != nil || resp == nil {
		shown := probeAnswerSummary{Error: "transport_error", ms: elapsedMS}
		if s.failures++; s.failures >= probeMaxFailures {
			s.stopped = "transport_failures"
		}
		if s.ctx != nil && s.ctx.Err() != nil {
			s.stopped = "time_or_cancel"
		}
		return probeAnswer{}, shown
	}
	defer resp.Body.Close()

	rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, probeMaxBodyBytes+1))
	whole := readErr == nil && len(rawBody) <= probeMaxBodyBytes
	if len(rawBody) > probeMaxBodyBytes {
		rawBody = rawBody[:probeMaxBodyBytes]
	}

	s.failures = 0
	var headers []probeHeader
	for k, vals := range resp.Header {
		for _, v := range vals {
			headers = append(headers, probeHeader{Name: k, Value: v})
		}
	}
	answer := newProbeAnswer(resp.StatusCode, headers, rawBody, whole)
	shown := probeAnswerSummary{
		Status: resp.StatusCode,
		Bytes:  len(rawBody),
		ms:     elapsedMS,
	}
	if s.tr != nil && s.tr.DB() != nil {
		var exID string
		err := s.tr.DB().QueryRow(
			`SELECT id FROM exchanges WHERE rowid > ? AND method = ? AND url = ? ORDER BY rowid ASC LIMIT 1`,
			beforeRowID, req.Method, req.URL,
		).Scan(&exID)
		if err == nil {
			shown.ExchangeID = exID
		}
	}
	if probeRateLimited(resp.StatusCode, resp.Header, answer.Body) {
		s.stopped = "rate_limit_or_bot_check"
		shown.Error = "rate_limit_or_bot_check"
	}
	return answer, shown
}

// loadProbeExchange reads a recorded exchange from the traffic store by ID.
func loadProbeExchange(tr *traffic.Traffic, id string) (probeExchange, error) {
	id = strings.TrimSpace(id)
	if tr == nil || id == "" {
		return probeExchange{}, errors.New("exchange_id cannot be read: it has to be the id of a complete exchange of this task")
	}
	rawReq, rawResp, err := tr.Get(id)
	if err != nil {
		return probeExchange{}, errors.New("exchange_id cannot be read: it has to be the id of a complete exchange of this task")
	}
	var fullURL string
	if tr.DB() != nil {
		_ = tr.DB().QueryRow(`SELECT url FROM exchanges WHERE id = ?`, id).Scan(&fullURL)
	}

	reqHead, reqBodyStr := splitHTTPMessage(rawReq)
	reqLines := splitHTTPLines(reqHead)
	if len(reqLines) == 0 {
		return probeExchange{}, errors.New("exchange_id cannot be read: empty request")
	}
	reqParts := strings.SplitN(strings.TrimSpace(reqLines[0]), " ", 3)
	if len(reqParts) < 2 {
		return probeExchange{}, errors.New("exchange_id cannot be read: malformed request line")
	}
	method := strings.ToUpper(reqParts[0])
	reqHeaders := parseProbeHeaders(reqLines[1:])
	if fullURL == "" {
		target := reqParts[1]
		if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
			fullURL = target
		} else if host := findProbeHeaderValue(reqHeaders, "Host"); host != "" {
			fullURL = "http://" + host + target
		}
	}
	if strings.Contains(reqBodyStr, "\n…[truncated] @blob sha256:") {
		return probeExchange{}, errors.New("the recorded request body is too large to send again")
	}

	respHead, respBodyStr := splitHTTPMessage(rawResp)
	respLines := splitHTTPLines(respHead)
	status := 0
	var respHeaders []probeHeader
	if len(respLines) > 0 {
		status = parseProbeStatusLine(respLines[0])
		respHeaders = parseProbeHeaders(respLines[1:])
	}
	respWhole := !strings.Contains(respBodyStr, "\n…[truncated] @blob sha256:")
	if !respWhole {
		if idx := strings.Index(respBodyStr, "\n…[truncated] @blob sha256:"); idx >= 0 {
			respBodyStr = respBodyStr[:idx]
		}
	}
	return probeExchange{
		ID:      id,
		Method:  method,
		URL:     fullURL,
		Headers: reqHeaders,
		Body:    []byte(reqBodyStr),
		Answer:  newProbeAnswer(status, respHeaders, []byte(respBodyStr), respWhole),
	}, nil
}

func splitHTTPMessage(raw string) (head, body string) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	if h, b, ok := strings.Cut(raw, "\n\n"); ok {
		return h, b
	}
	return raw, ""
}

func splitHTTPLines(head string) []string {
	lines := strings.Split(head, "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func parseProbeHeaders(lines []string) []probeHeader {
	var out []probeHeader
	for _, line := range lines {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		out = append(out, probeHeader{Name: k, Value: strings.TrimSpace(v)})
	}
	return out
}

func parseProbeStatusLine(line string) int {
	fields := strings.Fields(line)
	for _, f := range fields {
		if code, err := strconv.Atoi(f); err == nil && code >= 100 && code <= 999 {
			return code
		}
	}
	return 0
}

func newProbeAnswer(status int, headers []probeHeader, body []byte, complete bool) probeAnswer {
	a := probeAnswer{Status: status, Headers: headers}
	plain, err := decodeProbeBody(body, findProbeHeaderValue(headers, "Content-Encoding"))
	a.Body, a.Whole = plain, complete && err == nil
	return a
}

func decodeProbeBody(body []byte, encoding string) ([]byte, error) {
	enc := strings.ToLower(strings.TrimSpace(encoding))
	if enc == "" || enc == "identity" || len(body) == 0 {
		return body, nil
	}
	switch enc {
	case "gzip":
		r, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return body, err
		}
		defer r.Close()
		return io.ReadAll(io.LimitReader(r, probeMaxBodyBytes))
	case "deflate":
		r := flate.NewReader(bytes.NewReader(body))
		defer r.Close()
		return io.ReadAll(io.LimitReader(r, probeMaxBodyBytes))
	case "br":
		return io.ReadAll(io.LimitReader(brotli.NewReader(bytes.NewReader(body)), probeMaxBodyBytes))
	case "zstd":
		dec, err := zstd.NewReader(bytes.NewReader(body))
		if err != nil {
			return body, err
		}
		defer dec.Close()
		return io.ReadAll(io.LimitReader(dec, probeMaxBodyBytes))
	default:
		return body, nil
	}
}

func clipRunes(s string, limit int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit])
}

func clipUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit], "")
}

func probeWordSet(words ...string) map[string]bool {
	set := make(map[string]bool, len(words))
	for _, w := range words {
		set[w] = true
	}
	return set
}

func findProbeHeaderValue(headers []probeHeader, name string) string {
	for _, h := range headers {
		if strings.EqualFold(strings.TrimSpace(h.Name), name) {
			return h.Value
		}
	}
	return ""
}

func decodeProbeJSON(body []byte) (any, bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	if dec.More() {
		return nil, false
	}
	return v, true
}

// ---- Access replay safety and credential splitting ----

var (
	probeCredentialHeaderRe = regexp.MustCompile(`(?i)auth|token|session|cookie|key|secret|credential|jwt|csrf|xsrf|signature|user|account|principal|identity|role`)
	probeCredentialParamRe  = regexp.MustCompile(`(?i)token|secret|passw|passphrase|passcode|pwd|csrf|xsrf|jwt|session|credential|signature|api[_-]?key|access[_-]?key|oauth|authoriz|auth(?:$|[^o])|verification[_-]?code|pin[_-]?code|kennwort|senha|contrase|(?:^|[_-])(?:pass|pin|otp|totp)(?:$|[_-])|^(?:sig|sid|key)$`)
	probeWordRe             = regexp.MustCompile(`[A-Z]?[a-z]+|[A-Z]+`)
	probeActionParamRe      = regexp.MustCompile(`(?i)^(?:_?method|action|act|do|op|operation|cmd|command|task)$`)

	probeDropHeaders = probeWordSet("host", "content-length", "transfer-encoding", "connection", "keep-alive",
		"te", "trailer", "upgrade", "expect", "proxy-connection", "accept-encoding",
		"range", "if-range", "if-match", "if-none-match", "if-modified-since", "if-unmodified-since",
		"x-http-method-override", "x-http-method", "x-method-override",
		"forwarded", "x-forwarded-host", "x-original-url", "x-rewrite-url")
	probeActionWords = probeWordSet("delete", "remove", "destroy", "reset", "revoke", "disable", "enable", "activate",
		"deactivate", "cancel", "approve", "reject", "transfer", "pay", "purchase", "checkout", "send", "create", "update",
		"unsubscribe", "ban", "unban", "promote", "demote", "purge", "clear", "drop", "execute", "run", "start", "stop",
		"restart", "shutdown", "reboot", "install", "uninstall", "put", "patch", "post")
	probeBareActions = probeWordSet("delete", "remove", "destroy", "drop", "cancel", "revoke", "approve", "reset")
	probeLogoutWords = []string{"logout", "logoff", "signout", "sign-out", "sign_out"}
)

func hasProbeWord(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

func accessOrigin(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	scheme, port := strings.ToLower(u.Scheme), u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[scheme]
	}
	if port == "" {
		return ""
	}
	return scheme + "://" + strings.TrimSuffix(strings.ToLower(u.Hostname()), ".") + ":" + port
}

func splitAccessHeaders(headers []probeHeader) (credentials, carried []probeHeader) {
	for _, h := range headers {
		name := strings.ToLower(strings.TrimSpace(h.Name))
		switch {
		case probeDropHeaders[name] || strings.HasPrefix(name, ":") || strings.TrimSpace(h.Value) == "",
			name == "referer" && strings.Contains(h.Value, "?"):
		case name != "user-agent" && !strings.HasPrefix(name, "sec-") && probeCredentialHeaderRe.MatchString(name),
			len(probeJWTs(h.Value)) > 0:
			credentials = append(credentials, h)
		default:
			carried = append(carried, h)
		}
	}
	return credentials, carried
}

func probeJWTs(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(" \t;,=:\"'&", r) }) {
		if looksLikeProbeJWT(f) {
			out = append(out, f)
		}
	}
	return out
}

func looksLikeProbeJWT(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 3 || len(parts[0]) < 8 || len(parts[1]) < 8 || len(parts[2]) < 8 {
		return false
	}
	for _, p := range parts {
		for i := 0; i < len(p); i++ {
			c := p[i]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
				return false
			}
		}
	}
	return strings.HasPrefix(parts[0], "eyJ")
}

func accessReplayRefusal(x probeExchange) (refusal string, mutates bool) {
	u, err := url.Parse(x.URL)
	if err != nil {
		return "invalid_url", false
	}
	if host := findProbeHeaderValue(x.Headers, "Host"); host != "" && accessOrigin(u.Scheme+"://"+host) != accessOrigin(x.URL) {
		return "other_host_header", false
	}
	for _, name := range []string{"X-HTTP-Method-Override", "X-HTTP-Method", "X-Method-Override"} {
		if findProbeHeaderValue(x.Headers, name) != "" {
			return "method_override", false
		}
	}
	path := strings.ToLower(u.Path)
	if hasProbeWord(path, probeLogoutWords) {
		return "logout_route", false
	}
	switch x.Method {
	case "GET", "HEAD", "OPTIONS":
	case "POST", "PUT", "PATCH", "DELETE":
		mutates = true
	default:
		return "unsupported_method", false
	}
	for _, w := range probeWordRe.FindAllString(u.Path, -1) {
		mutates = mutates || probeActionWords[strings.ToLower(w)]
	}
	query := u.Query()
	for name, values := range query {
		if hasProbeWord(strings.ToLower(name), probeLogoutWords) {
			return "logout_route", false
		}
		for _, v := range values {
			if probeActionParamRe.MatchString(name) && hasProbeWord(strings.ToLower(v), probeLogoutWords) {
				return "logout_route", false
			}
			for _, w := range probeWordRe.FindAllString(v, -1) {
				mutates = mutates || probeActionParamRe.MatchString(name) && probeActionWords[strings.ToLower(w)]
			}
		}
		mutates = mutates || probeBareActions[strings.ToLower(name)]
	}
	if u.User != nil || len(probeJWTs(u.RequestURI())) > 0 || probeCredentialParams(query) {
		return "credential_in_url", mutates
	}
	if len(probeJWTs(string(x.Body))) > 0 || probeCredentialBody(x.Body, findProbeHeaderValue(x.Headers, "Content-Type")) {
		return "credential_in_body", mutates
	}
	return "", mutates
}

func probeCredentialParams(values url.Values) bool {
	for name := range values {
		if probeCredentialParamRe.MatchString(name) {
			return true
		}
	}
	return false
}

func probeCredentialBody(body []byte, contentType string) bool {
	if len(bytes.TrimSpace(body)) == 0 {
		return false
	}
	if v, ok := decodeProbeJSON(body); ok {
		var hasSecret func(any) bool
		hasSecret = func(node any) bool {
			switch x := node.(type) {
			case map[string]any:
				for k, child := range x {
					if probeCredentialParamRe.MatchString(k) || hasSecret(child) {
						return true
					}
				}
			case []any:
				for _, child := range x {
					if hasSecret(child) {
						return true
					}
				}
			}
			return false
		}
		return hasSecret(v)
	}
	if contentType == "" || strings.Contains(strings.ToLower(contentType), "form-urlencoded") {
		if q, err := url.ParseQuery(string(body)); err == nil && probeCredentialParams(q) {
			return true
		}
	}
	return false
}

var (
	probeRateLimitTextRe = regexp.MustCompile(`(?i)too many requests|rate limit|slow down|quota exceeded|retry later`)
	probeBotCheckRe      = regexp.MustCompile(`(?i)attention required! \| cloudflare|cf-browser-verification|captcha|verify you are human|checking your browser`)
)

func probeRateLimited(status int, header http.Header, body []byte) bool {
	if status == http.StatusTooManyRequests {
		return true
	}
	if status != http.StatusForbidden && status != http.StatusServiceUnavailable {
		return false
	}
	if status == http.StatusServiceUnavailable && strings.TrimSpace(header.Get("Retry-After")) != "" {
		return true
	}
	if len(body) > probeMaxCheckpointLen {
		body = body[:probeMaxCheckpointLen]
	}
	return probeRateLimitTextRe.Match(body) || probeBotCheckRe.Match(body)
}

// ---- Probe parameter placement and page comparison ----

func findProbeValue(x probeExchange, in, name string) (place, value string, err error) {
	if name == "" {
		return "", "", errors.New("param is empty")
	}
	places := []string{in}
	if in == "" {
		places = probePlaces[:3]
	}
	for _, place := range places {
		if _, old, found, err := probeSet(x, place, name, ""); err == nil && found {
			return place, old, nil
		} else if in != "" && err != nil {
			return "", "", err
		}
	}
	if in != "" {
		return "", "", fmt.Errorf("the request has no parameter %q in its %s", name, in)
	}
	return "", "", fmt.Errorf("the request has no parameter %q in its query, form or JSON body: give the name as it is in the request, or set in", name)
}

func withProbeValue(x probeExchange, in, name, value string) (probeExchange, error) {
	out, _, _, err := probeSet(x, in, name, value)
	return out, err
}

func probeSet(x probeExchange, in, name, value string) (out probeExchange, old string, found bool, err error) {
	out = x
	switch in {
	case probeInQuery:
		u, err := url.Parse(x.URL)
		if err != nil {
			return x, "", false, errors.New("the URL cannot be parsed")
		}
		u.RawQuery, old, found = setProbePair(u.RawQuery, name, value)
		out.URL = u.String()
		return out, old, found, nil
	case probeInForm:
		contentType := strings.ToLower(findProbeHeaderValue(x.Headers, "Content-Type"))
		if _, isJSON := decodeProbeJSON(x.Body); isJSON || contentType != "" && !strings.Contains(contentType, "form-urlencoded") {
			return x, "", false, errors.New("the request body is not a URL-encoded form")
		}
		var body string
		body, old, found = setProbePair(string(x.Body), name, value)
		out.Body = []byte(body)
		return out, old, found, nil
	case probeInJSON:
		root, ok := decodeProbeJSON(x.Body)
		if !ok {
			return x, "", false, errors.New("the request body is not JSON")
		}
		if old, found, err = setProbeJSON(root, name, value); err != nil {
			return x, "", false, err
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(root); err != nil {
			return x, "", false, err
		}
		out.Body = bytes.TrimSuffix(b.Bytes(), []byte("\n"))
		return out, old, found, nil
	case probeInPath:
		u, err := url.Parse(x.URL)
		if err != nil {
			return x, "", false, errors.New("the URL cannot be parsed")
		}
		segments := strings.Split(u.EscapedPath(), "/")
		for i := len(segments) - 1; i > 0; i-- {
			if plain, err := url.PathUnescape(segments[i]); err != nil || plain != name {
				continue
			}
			segments[i] = url.PathEscape(value)
			u.RawPath = strings.Join(segments, "/")
			if u.Path, err = url.PathUnescape(u.RawPath); err != nil {
				return x, "", false, err
			}
			out.URL = u.String()
			return out, name, true, nil
		}
		return x, "", false, fmt.Errorf("the path has no segment %q: for in=path, param is the segment as it is now", name)
	case probeInCookie:
		out.Headers = slices.Clone(x.Headers)
		for i, h := range out.Headers {
			if !strings.EqualFold(h.Name, "Cookie") {
				continue
			}
			parts := strings.Split(h.Value, ";")
			for j, part := range parts {
				if k, v, _ := strings.Cut(strings.TrimSpace(part), "="); k == name {
					parts[j] = " " + name + "=" + probeCookieValue(value)
					out.Headers[i].Value = strings.TrimSpace(strings.Join(parts, ";"))
					return out, v, true, nil
				}
			}
			out.Headers[i].Value = h.Value + "; " + name + "=" + probeCookieValue(value)
			return out, "", false, nil
		}
		out.Headers = append(out.Headers, probeHeader{Name: "Cookie", Value: name + "=" + probeCookieValue(value)})
		return out, "", false, nil
	case probeInHeader:
		name = strings.TrimSpace(name)
		if !httpguts.ValidHeaderFieldName(name) {
			return x, "", false, fmt.Errorf("invalid header name %q", name)
		}
		if probeFixedHeaders[strings.ToLower(name)] {
			return x, "", false, fmt.Errorf("the header %s frames or routes the request", name)
		}
		if strings.ContainsAny(value, "\r\n\x00") {
			return x, "", false, errors.New("a header value cannot hold CR, LF or NUL")
		}
		out.Headers = slices.Clone(x.Headers)
		for i, h := range out.Headers {
			if strings.EqualFold(strings.TrimSpace(h.Name), name) {
				out.Headers[i].Name = name
				out.Headers[i].Value = value
				return out, h.Value, true, nil
			}
		}
		out.Headers = append(out.Headers, probeHeader{Name: name, Value: value})
		return out, "", false, nil
	}
	return x, "", false, fmt.Errorf("in has to be one of %s", strings.Join(probePlaces, ", "))
}

func setProbePair(raw, name, value string) (out, old string, found bool) {
	encoded := probeQueryEscape(value)
	if raw == "" {
		return probeQueryEscape(name) + "=" + encoded, "", false
	}
	pairs := strings.Split(raw, "&")
	for i, pair := range pairs {
		k, v, _ := strings.Cut(pair, "=")
		if plain, err := url.QueryUnescape(k); err != nil || plain != name {
			continue
		}
		if plain, err := url.QueryUnescape(v); err == nil {
			v = plain
		}
		pairs[i] = k + "=" + encoded
		return strings.Join(pairs, "&"), v, true
	}
	return raw + "&" + probeQueryEscape(name) + "=" + encoded, "", false
}

func probeQueryEscape(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }

func probeCookieValue(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if c := s[i]; c <= ' ' || c == ';' || c == ',' || c == 0x7f {
			fmt.Fprintf(&b, "%%%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func setProbeJSON(root any, name, value string) (old string, found bool, err error) {
	path := strings.Split(name, ".")
	if m, ok := root.(map[string]any); ok {
		if _, literal := m[name]; literal {
			path = []string{name}
		}
	}
	for i, key := range path {
		last := i == len(path)-1
		var next any
		switch node := root.(type) {
		case map[string]any:
			next, found = node[key]
			if last {
				node[key] = value
			}
		case []any:
			at, err := strconv.Atoi(key)
			if err != nil || at < 0 || at >= len(node) {
				return "", false, fmt.Errorf("the JSON body has no field %q", name)
			}
			next, found = node[at], true
			if last {
				node[at] = value
			}
		default:
			return "", false, fmt.Errorf("the JSON body has no field %q", name)
		}
		if !last {
			if root = next; root == nil {
				return "", false, fmt.Errorf("the JSON body has no field %q", name)
			}
			continue
		}
		switch v := next.(type) {
		case nil:
		case string:
			old = v
		case json.Number:
			old = v.String()
		case bool:
			old = strconv.FormatBool(v)
		default:
			return "", false, fmt.Errorf("the JSON field %q holds an object or a list: name a field inside it", name)
		}
	}
	return old, found, nil
}

type probePage struct {
	Status   int
	Location string
	Unusable bool
	words    map[string]bool
	order    []string
}

func (p probePage) Redact(secret, mask string) probePage {
	if secret == "" || mask == "" {
		return p
	}
	out := probePage{
		Status:   p.Status,
		Location: redactProbeSecret(p.Location, secret, mask),
		Unusable: p.Unusable,
	}
	if p.words != nil {
		out.words = make(map[string]bool, len(p.words))
	}
	for _, w := range p.order {
		rw := redactProbeSecret(w, secret, mask)
		if rw != "" && !out.words[rw] {
			if out.words == nil {
				out.words = map[string]bool{}
			}
			out.words[rw] = true
			out.order = append(out.order, rw)
		}
	}
	return out
}

func newProbePage(a probeAnswer, sent, original string) probePage {
	p := probePage{
		Status:   a.Status,
		Location: restoreProbeValue(findProbeHeaderValue(a.Headers, "Location"), sent, original),
		words:    map[string]bool{},
	}
	add := func(w string) {
		if w != "" && !p.words[w] {
			p.words[w] = true
			p.order = append(p.order, w)
		}
	}
	body := restoreProbeValue(string(a.Body), sent, original)
	if v, ok := decodeProbeJSON([]byte(body)); ok {
		used := 0
		if !walkProbeJSON(v, "", &used, func(key, value string, _ bool) bool {
			need := len(key) + 1 + len(value)
			if need > probeJSONMaxBytes-used {
				return false
			}
			w := key + "=" + value
			if !p.words[w] {
				used += need
				p.words[w] = true
				p.order = append(p.order, w)
			}
			return true
		}) {
			p.Unusable = true
			p.words = nil
			p.order = nil
			return p
		}
		slices.Sort(p.order)
		return p
	}
	z := nethtml.NewTokenizer(strings.NewReader(body))
	for hidden := false; ; {
		switch kind := z.Next(); kind {
		case nethtml.ErrorToken:
			return p
		case nethtml.StartTagToken, nethtml.EndTagToken:
			if tag, _ := z.TagName(); string(tag) == "script" || string(tag) == "style" {
				hidden = kind == nethtml.StartTagToken
			}
		case nethtml.TextToken:
			if !hidden {
				for _, w := range strings.Fields(string(z.Text())) {
					add(w)
				}
			}
		}
	}
}

func walkProbeJSON(v any, key string, used *int, visit func(key, value string, container bool) bool) bool {
	switch x := v.(type) {
	case map[string]any:
		if !visit(key, "{}", true) {
			return false
		}
		for k, e := range x {
			if len(key)+1+len(k) > probeJSONMaxBytes-*used {
				return false
			}
			escaped := probeJSONPathReplacer.Replace(k)
			nextLen := len(key) + 1 + len(escaped)
			if nextLen > probeJSONMaxBytes-*used {
				return false
			}
			*used += nextLen
			if !walkProbeJSON(e, key+"/"+escaped, used, visit) {
				return false
			}
		}
		return true
	case []any:
		if !visit(key, "["+strconv.Itoa(len(x))+"]", true) {
			return false
		}
		if len(x) == 0 {
			return true
		}
		nextLen := len(key) + 2
		if nextLen > probeJSONMaxBytes-*used {
			return false
		}
		*used += nextLen
		elemKey := key + "/#"
		for _, e := range x {
			if !walkProbeJSON(e, elemKey, used, visit) {
				return false
			}
		}
		return true
	default:
		return visit(key, fmt.Sprint(x), false)
	}
}

type probeBaseline struct {
	Stable   bool
	Unusable bool
	first    probePage
	common   map[string]bool
	seen     map[string]bool
	volatile int
}

func newProbeBaseline(a, b probePage) probeBaseline {
	if a.Unusable || b.Unusable {
		return probeBaseline{Unusable: true, first: a}
	}
	base := probeBaseline{first: a, common: map[string]bool{}, seen: map[string]bool{}}
	for w := range a.words {
		base.seen[w] = true
		if b.words[w] {
			base.common[w] = true
		}
	}
	for w := range b.words {
		base.seen[w] = true
	}
	base.volatile = max(len(a.words), len(b.words)) - len(base.common)
	base.Stable = a.Status == b.Status && a.Location == b.Location && base.volatile <= len(base.common)/4
	return base
}

func (base probeBaseline) Same(p probePage) bool {
	if base.Unusable || p.Unusable {
		return false
	}
	if p.Status != base.first.Status || p.Location != base.first.Location {
		return false
	}
	missing, added, slack := 0, 0, len(base.common)/50
	for w := range base.common {
		if !p.words[w] {
			missing++
		}
	}
	for w := range p.words {
		if !base.seen[w] {
			added++
		}
	}
	return missing <= slack && added <= base.volatile+slack
}

func (base probeBaseline) Alike(a, b probePage) bool {
	if base.Unusable || a.Unusable || b.Unusable {
		return false
	}
	if a.Status != b.Status || a.Location != b.Location {
		return false
	}
	only := func(x, y probePage) (n int) {
		for w := range x.words {
			if !y.words[w] {
				n++
			}
		}
		return n
	}
	return only(a, b) <= base.volatile && only(b, a) <= base.volatile
}

func (base probeBaseline) NewText(p probePage, limit int) string {
	if base.Unusable || p.Unusable {
		return ""
	}
	var b strings.Builder
	for _, w := range p.order {
		if base.seen[w] {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(w)
		if b.Len() >= limit {
			break
		}
	}
	return clipUTF8(b.String(), limit)
}

func probeForms(s string) []string {
	asJSON := func(escapeHTML bool) string {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(escapeHTML)
		_ = enc.Encode(s)
		return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(b.String()), `"`), `"`)
	}
	escaped := nethtml.EscapeString(s)
	named := strings.NewReplacer("&#34;", "&quot;", "&#39;", "&#039;").Replace(escaped)
	query := url.QueryEscape(s)
	return []string{
		s, escaped, named, strings.ReplaceAll(named, "&#039;", "&#x27;"), strings.ReplaceAll(named, "&#039;", "'"),
		strings.NewReplacer(`\`, `\\`, `'`, `\'`, `"`, `\"`).Replace(s), asJSON(true), asJSON(false),
		query, strings.ReplaceAll(query, "+", "%20"), strings.ToLower(query),
	}
}

type probeReplacePair struct{ from, to string }

func restoreProbeValue(text, sent, original string) string {
	if sent == "" || sent == original || text == "" {
		return text
	}
	from, to := probeForms(sent), probeForms(original)
	order := make([]int, len(from))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return len(from[b]) - len(from[a]) })
	pairs := make([]probeReplacePair, 0, len(order))
	seen := make(map[string]bool, len(order))
	for _, i := range order {
		if from[i] == "" || seen[from[i]] {
			continue
		}
		seen[from[i]] = true
		pairs = append(pairs, probeReplacePair{from: from[i], to: to[i]})
	}
	return replaceProbePairs(text, pairs, true)
}

func replaceProbePairs(text string, pairs []probeReplacePair, wordBoundary bool) string {
	if len(pairs) == 0 || text == "" {
		return text
	}
	nextPos := make([]int, len(pairs))
	for k, p := range pairs {
		nextPos[k] = findNextProbeForm(text, 0, p.from, wordBoundary)
	}
	var b strings.Builder
	at := 0
	for {
		bestK, bestStart := -1, -1
		for k, pos := range nextPos {
			if pos >= 0 && (bestStart < 0 || pos < bestStart) {
				bestK, bestStart = k, pos
			}
		}
		if bestK < 0 {
			if at == 0 {
				return text
			}
			b.WriteString(text[at:])
			return b.String()
		}
		p := pairs[bestK]
		b.WriteString(text[at:bestStart])
		b.WriteString(p.to)
		at = bestStart + len(p.from)
		for k, pos := range nextPos {
			if pos >= 0 && pos < at {
				nextPos[k] = findNextProbeForm(text, at, pairs[k].from, wordBoundary)
			}
		}
	}
}

func findNextProbeForm(text string, at int, from string, wordBoundary bool) int {
	isWord := func(c byte) bool { return c < 0x80 && (unicode.IsLetter(rune(c)) || unicode.IsDigit(rune(c))) }
	for pos := at; pos <= len(text)-len(from); {
		i := strings.Index(text[pos:], from)
		if i < 0 {
			return -1
		}
		start := pos + i
		end := start + len(from)
		if !wordBoundary ||
			!((start > 0 && isWord(text[start-1]) && isWord(from[0])) ||
				(end < len(text) && isWord(text[end]) && isWord(from[len(from)-1]))) {
			return start
		}
		pos = start + 1
	}
	return -1
}

func isSensitiveProbeParam(in, name, value string) bool {
	switch in {
	case probeInCookie:
		return true
	case probeInHeader:
		checkVal := value
		if strings.TrimSpace(checkVal) == "" {
			checkVal = "x"
		}
		creds, _ := splitAccessHeaders([]probeHeader{{Name: name, Value: checkVal}})
		return len(creds) > 0
	default:
		leaf := name
		if dot := strings.LastIndexByte(name, '.'); dot >= 0 {
			leaf = name[dot+1:]
		}
		return probeCredentialParamRe.MatchString(name) ||
			probeCredentialParamRe.MatchString(leaf) ||
			len(probeJWTs(value)) > 0
	}
}

func redactProbeSecret(text, secret, placeholder string) string {
	if text == "" || secret == "" {
		return text
	}
	forms := probeForms(secret)
	slices.SortStableFunc(forms, func(a, b string) int { return len(b) - len(a) })
	pairs := make([]probeReplacePair, 0, len(forms))
	seen := make(map[string]bool, len(forms))
	for _, f := range forms {
		if f == "" || seen[f] {
			continue
		}
		seen[f] = true
		pairs = append(pairs, probeReplacePair{from: f, to: placeholder})
	}
	return replaceProbePairs(text, pairs, false)
}

func probeReflection(a probeAnswer, sent string) string {
	if len(sent) < 4 || !strings.ContainsAny(sent, `<>"'&\`) {
		return ""
	}
	body := string(a.Body)
	if strings.Contains(body, sent) {
		return "raw"
	}
	for _, form := range probeForms(sent)[1:] {
		if strings.Contains(body, form) {
			return "encoded"
		}
	}
	return ""
}

var probeSQLErrorPatterns = []struct {
	name string
	re   *regexp.Regexp
}{
	{"mysql_syntax", regexp.MustCompile(`(?i)you have an error in your sql syntax|warning:\s*mysqli?_`)},
	{"postgres_error", regexp.MustCompile(`(?i)pg_query\(\):|ERROR:\s+syntax error at or near|unterminated quoted string at or near|org\.postgresql\.util\.PSQLException`)},
	{"sqlite_error", regexp.MustCompile(`(?i)SQLite3::|SQLITE_ERROR:|unrecognized token:|near "[^"]{1,40}": syntax error`)},
	{"mssql_oracle_error", regexp.MustCompile(`(?i)Unclosed quotation mark after the character string|Microsoft OLE DB Provider for SQL Server|ORA-\d{5}:`)},
	{"sql_error", regexp.MustCompile(`(?i)SQLSTATE\[(?:42|22|HY000)|incorrect syntax near|quoted string not properly terminated|sqlite3?\.OperationalError|SQL logic error|syntax error in SQL statement|psycopg2?\.errors\.|supplied argument is not a valid (?:MySQL|PostgreSQL)|check the manual that corresponds to your (?:MySQL|MariaDB)|unterminated string literal \(SQLSTATE`)},
}

func sqlErrorIn(body []byte) string {
	text := nethtml.UnescapeString(string(body))
	for _, p := range probeSQLErrorPatterns {
		if p.re.MatchString(text) {
			return p.name
		}
	}
	return ""
}

var probeBlockPageRe = regexp.MustCompile(`(?i)request (?:was |has been |is )?(?:blocked|rejected)|web application firewall|mod_?security|you have been blocked|attack (?:was )?detected`)

func probeBlocked(baseline, a probeAnswer) bool {
	switch a.Status {
	case 403, 406, 418, 429, 451, 501, 999:
		return a.Status != baseline.Status
	}
	return probeBlockPageRe.Match(a.Body) && !probeBlockPageRe.Match(baseline.Body)
}

// ---- JSON body contract helpers ----

type probeField struct {
	Name string
	Type string
}

func probeFields(x probeExchange, object string) ([]probeField, error) {
	_, node, err := probeObject(x, object)
	if err != nil {
		return nil, err
	}
	out := make([]probeField, 0, len(node))
	for name, v := range node {
		out = append(out, probeField{Name: name, Type: probeJSONType(v)})
	}
	slices.SortFunc(out, func(a, b probeField) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func withProbeField(x probeExchange, object, name string, value any) (probeExchange, error) {
	return editProbeObject(x, object, func(node map[string]any) { node[name] = value })
}

func withoutProbeField(x probeExchange, object, name string) (probeExchange, error) {
	return editProbeObject(x, object, func(node map[string]any) { delete(node, name) })
}

func editProbeObject(x probeExchange, object string, edit func(map[string]any)) (probeExchange, error) {
	root, node, err := probeObject(x, object)
	if err != nil {
		return x, err
	}
	edit(node)
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(root); err != nil {
		return x, err
	}
	x.Body = bytes.TrimSuffix(b.Bytes(), []byte("\n"))
	return x, nil
}

func probeObject(x probeExchange, object string) (root any, node map[string]any, err error) {
	root, ok := decodeProbeJSON(x.Body)
	if !ok {
		return nil, nil, errors.New("the request body is not JSON")
	}
	at := root
	if object != "" {
		for _, key := range strings.Split(object, ".") {
			switch v := at.(type) {
			case map[string]any:
				at = v[key]
			case []any:
				i, err := strconv.Atoi(key)
				if err != nil || i < 0 || i >= len(v) {
					return nil, nil, fmt.Errorf("the JSON body has no object %q", object)
				}
				at = v[i]
			default:
				at = nil
			}
		}
	}
	if node, ok = at.(map[string]any); !ok {
		if object == "" {
			return nil, nil, errors.New("the JSON body is not an object: name one inside it with object, such as 0 for the first of a list")
		}
		return nil, nil, fmt.Errorf("the JSON body has no object %q", object)
	}
	return root, node, nil
}

func probeJSONType(v any) string {
	switch v.(type) {
	case string:
		return "string"
	case json.Number:
		return "number"
	case bool:
		return "boolean"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return "null"
}

func probeBodySecrets(body []byte) []string {
	var out []string
	var walk func(v any, name string, secret bool)
	walk = func(v any, name string, secret bool) {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				walk(e, k, secret || isSensitiveProbeParam(probeInJSON, k, ""))
			}
		case []any:
			for _, e := range x {
				walk(e, name, secret)
			}
		case string, json.Number:
			if s := fmt.Sprint(x); s != "" && (secret || isSensitiveProbeParam(probeInJSON, name, s)) {
				out = append(out, s)
			}
		}
	}
	if v, ok := decodeProbeJSON(body); ok {
		walk(v, "", false)
	}
	slices.SortFunc(out, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	return slices.Compact(out)
}

type probeSays struct {
	Status   int
	Unusable bool
	said     map[string]string
}

type probeMask struct{ Word, Mask string }

var (
	probeVaryingRe  = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|\b(?:[0-9]+[a-f]|[a-f]+[0-9])[0-9a-f]{6,}\b|[0-9]+(?:[-:.,TZ/+]+[0-9]+)*Z?`)
	probeSpaceRefRe = regexp.MustCompile(`(?i)&(?:nbsp|tab|newline|#0*(?:9|10|13|32|160)|#x0*(?:9|a|d|20|a0));`)
)

func oneSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

func newProbeSays(a probeAnswer, secrets []string, masks ...probeMask) probeSays {
	out := probeSays{Status: a.Status, said: map[string]string{}}
	redact := func(s string) string {
		for _, secret := range secrets {
			s = redactProbeSecret(s, secret, "<redacted>")
		}
		return s
	}
	clean := func(s string) string {
		for _, m := range masks {
			s = maskProbeWord(s, m)
		}
		return strings.Join(strings.Fields(probeVaryingRe.ReplaceAllString(s, "{n}")), " ")
	}
	add := func(path, text string) bool {
		path = redact(path)
		out.said[clean(path)+"="+clean(redact(text))] = path
		return true
	}
	if v, ok := decodeProbeJSON(a.Body); ok {
		used := 0
		say := func(path, value string) bool {
			used += len(path) + len(value)
			return used <= probeJSONMaxBytes && add(path, value)
		}
		open, empty := "", ""
		flush := func() bool {
			text := empty
			empty = ""
			return text == "" || say(open, text)
		}
		if walkProbeJSON(v, "", &used, func(path, value string, container bool) bool {
			if empty != "" && strings.HasPrefix(path, open+"/") {
				empty = ""
			}
			if !flush() {
				return false
			}
			if !container {
				return say(path, value)
			}
			if open, empty = path, "(empty object)"; value != "{}" {
				empty = "(empty array)"
			}
			return true
		}) && flush() {
			return out
		}
		out.Unusable = true
		out.said = nil
		return out
	}
	raw := a
	if len(secrets) > 0 && len(raw.Body) > 0 {
		body := string(raw.Body)
		for _, secret := range secrets {
			body = redactProbeSecret(body, secret, "&lt;redacted&gt;")
		}
		body = strings.Join(strings.Fields(probeSpaceRefRe.ReplaceAllString(body, " ")), " ")
		for _, secret := range secrets {
			body = redactProbeSecret(body, oneSpace(secret), "&lt;redacted&gt;")
		}
		raw.Body = []byte(body)
	}
	page := newProbePage(raw, "", "")
	if page.Unusable {
		out.Unusable = true
		out.said = nil
		return out
	}
	text := strings.Join(page.order, " ")
	for _, secret := range secrets {
		text = redactProbeSecret(text, oneSpace(secret), "<redacted>")
	}
	add("", clipUTF8(text, 4096))
	return out
}

func maskProbeWord(s string, m probeMask) string {
	if m.Word == "" || !strings.Contains(strings.ToLower(s), strings.ToLower(m.Word)) {
		return s
	}
	re := regexp.MustCompile(`(?i)(^|[^\pL\pN])` + regexp.QuoteMeta(m.Word) + `($|[^\pL\pN])`)
	to := "${1}" + strings.ReplaceAll(m.Mask, "$", "$$") + "${2}"
	return re.ReplaceAllString(re.ReplaceAllString(s, to), to)
}

func probeVolatile(a, b probeSays) map[string]bool {
	out := map[string]bool{}
	for said, path := range a.said {
		if _, same := b.said[said]; !same {
			out[path] = true
		}
	}
	for said, path := range b.said {
		if _, same := a.said[said]; !same {
			out[path] = true
		}
	}
	return out
}

func (p probeSays) New(other probeSays, volatile map[string]bool) []string {
	var out []string
	for said, path := range p.said {
		if _, same := other.said[said]; !same && !volatile[path] {
			out = append(out, said)
		}
	}
	slices.Sort(out)
	return out
}

func (p probeSays) Same(other probeSays, volatile map[string]bool) bool {
	if p.Unusable || other.Unusable {
		return false
	}
	return p.Status == other.Status && len(p.New(other, volatile)) == 0 && len(other.New(p, volatile)) == 0
}

var probeNameSepRe = regexp.MustCompile(`[_-]`)

func probeNames(text, field string) bool {
	plain := func(s string) string { return probeNameSepRe.ReplaceAllString(s, "") }
	return maskProbeWord(plain(text), probeMask{Word: plain(field), Mask: "\x00"}) != plain(text)
}

var probeUnknownFieldRe = regexp.MustCompile(`(?i)unknown|unrecogni[sz]ed|unexpected|unsupported|additional ?propert|extra (?:inputs?|fields?)|extra_forbidden|not (?:allowed|permitted)|should not exist|no such (?:field|property)`)

func probeUnknownField(text string) bool { return probeUnknownFieldRe.MatchString(text) }

var probeRefusesRe = regexp.MustCompile(`(?i)error|invalid|required|missing|must |should |expected|cannot|not a valid`)

func probeRefuses(text string) bool {
	if strings.HasPrefix(text, "/") || strings.HasPrefix(text, "=") {
		if _, val, ok := strings.Cut(text, "="); ok {
			text = val
		}
	}
	return probeRefusesRe.MatchString(text)
}
