package traffic

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
)

// IdentityVerdict is the deterministic authorization outcome of comparing two
// already-recorded exchanges captured under different identities.
type IdentityVerdict string

const (
	// IdentityShared means both identities received the same normalized response.
	IdentityShared IdentityVerdict = "shared"
	// IdentityCandidateBOLA means the comparison identity received a different 200
	// response for the same endpoint, which is a BOLA/IDOR candidate.
	IdentityCandidateBOLA IdentityVerdict = "candidate_bola"
	// IdentityEnforced means the comparison identity was denied with 401 or 403.
	IdentityEnforced IdentityVerdict = "enforced"
	// IdentitySessionExpired means the comparison identity was redirected or shown
	// a login page instead of the resource.
	IdentitySessionExpired IdentityVerdict = "session_expired"
	// IdentityNotComparable means the two exchanges are not the same endpoint/method.
	IdentityNotComparable IdentityVerdict = "not_comparable"
	// IdentityInconclusive means the pair did not match any deterministic rule (for
	// example the baseline was not a 200, or a body was truncated).
	IdentityInconclusive IdentityVerdict = "inconclusive"
)

// IdentityExchange is one recorded HTTP exchange in the form returned by the
// traffic store. The request body is intentionally not kept: comparison uses
// the endpoint and the response, and never exposes credentials.
type IdentityExchange struct {
	TrafficID string
	Method    string
	Host      string
	Path      string
	RawQuery  string
	Status    int
	Headers   http.Header
	Body      []byte

	// BodyTruncated is true when the traffic store returned a @blob preview
	// instead of the complete body. A truncated comparison cannot be treated as
	// proof of identical or different content.
	BodyTruncated bool
}

// IdentitySide is the safe, secret-free description of one exchange in an
// IdentityDiffResult.
type IdentitySide struct {
	TrafficID   string `json:"traffic_id"`
	Method      string `json:"method"`
	Host        string `json:"host,omitempty"`
	Path        string `json:"path"`
	Status      int    `json:"status"`
	ContentType string `json:"content_type,omitempty"`
	BodyKind    string `json:"body_kind"`
	BodySHA256  string `json:"body_sha256"`
	BodyBytes   int    `json:"body_bytes"`
	BodyEmpty   bool   `json:"body_empty"`
	Truncated   bool   `json:"truncated,omitempty"`
}

// IdentityDiffResult is the deterministic comparison of a baseline exchange
// (identity A) and a comparison exchange (identity B).
type IdentityDiffResult struct {
	Verdict      IdentityVerdict `json:"verdict"`
	Reason       string          `json:"reason"`
	SameEndpoint bool            `json:"same_endpoint"`
	Baseline     IdentitySide    `json:"baseline"`
	Comparison   IdentitySide    `json:"comparison"`
	Notes        []string        `json:"notes,omitempty"`
}

// DiffIdentityDescription is the shared tool description for diff_identity.
const DiffIdentityDescription = "Compare two ALREADY-RECORDED exchanges for the same endpoint captured under different identities " +
	"(baseline vs comparison) and classify the authorization outcome deterministically: shared, candidate_bola, " +
	"enforced, session_expired, not_comparable or inconclusive. Read-only: it never sends a new request, so it " +
	"cannot mutate target state. Use traffic_search to find both IDs. Request credentials, cookies and response " +
	"headers are never included in the result."

// DiffIdentitySchema returns the JSON schema for diff_identity.
func DiffIdentitySchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"baseline_id":   map[string]any{"type": "string", "description": "traffic ID recorded under the baseline (original) identity"},
			"comparison_id": map[string]any{"type": "string", "description": "traffic ID recorded under the other identity"},
			"note":          map[string]any{"type": "string", "description": "optional analyst note describing the two identities or the suspected object"},
		},
		"required": []any{"baseline_id", "comparison_id"},
	}
}

// DiffIdentity reads two recorded exchanges from t and deterministically compares
// them without sending any network request or leaking credentials/headers.
func (t *Traffic) DiffIdentity(baselineID, comparisonID, note string) (IdentityDiffResult, error) {
	if t == nil || t.db == nil {
		return IdentityDiffResult{}, errors.New("traffic recording storage is unavailable")
	}
	baselineID = strings.TrimSpace(baselineID)
	comparisonID = strings.TrimSpace(comparisonID)
	if baselineID == "" || comparisonID == "" {
		return IdentityDiffResult{}, errors.New("baseline_id and comparison_id are required")
	}
	if baselineID == comparisonID {
		return IdentityDiffResult{}, errors.New("baseline_id and comparison_id must be different exchanges")
	}
	baselineReq, baselineResp, err := t.Get(baselineID)
	if err != nil {
		return IdentityDiffResult{}, fmt.Errorf("read baseline exchange: %w", err)
	}
	comparisonReq, comparisonResp, err := t.Get(comparisonID)
	if err != nil {
		return IdentityDiffResult{}, fmt.Errorf("read comparison exchange: %w", err)
	}
	baseline, err := ParseRawExchange(baselineID, baselineReq, baselineResp)
	if err != nil {
		return IdentityDiffResult{}, fmt.Errorf("parse baseline exchange: %w", err)
	}
	comparison, err := ParseRawExchange(comparisonID, comparisonReq, comparisonResp)
	if err != nil {
		return IdentityDiffResult{}, fmt.Errorf("parse comparison exchange: %w", err)
	}
	result := CompareIdentityExchanges(baseline, comparison)
	if note = strings.TrimSpace(note); note != "" {
		result.Notes = append(result.Notes, "analyst note: "+note)
	}
	return result, nil
}

// DiffIdentityTool builds the read-only diff_identity CoreTool backed by t.
// Safe to call on a nil or zero-value *Traffic for metadata/catalog inspection.
func (t *Traffic) DiffIdentityTool() actool.CoreTool {
	allow := func(context.Context, json.RawMessage, permission.Context) permission.Decision {
		return permission.Allowed()
	}
	ro := func(json.RawMessage) bool { return true }

	return actool.Build(actool.Spec{
		Name:        "diff_identity",
		Description: DiffIdentityDescription,
		Schema:      DiffIdentitySchema(),
		ReadOnly:    ro,
		Concurrent:  ro,
		Permissions: allow,
		Run: func(_ context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var a struct {
				BaselineID   string `json:"baseline_id"`
				ComparisonID string `json:"comparison_id"`
				Note         string `json:"note"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(fmt.Sprintf("decode arguments: %v", err)), nil
			}
			result, err := t.DiffIdentity(a.BaselineID, a.ComparisonID, a.Note)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			b, err := json.Marshal(result)
			if err != nil {
				return actool.Errorf(fmt.Sprintf("encode result: %v", err)), nil
			}
			return actool.Text(string(b)), nil
		},
	})
}

// ParseRawExchange parses the raw request and response text produced by the
// traffic store (head, blank line, body). Both CRLF and LF are accepted; body
// bytes are left untouched.
func ParseRawExchange(id, rawRequest, rawResponse string) (IdentityExchange, error) {
	reqHead, _ := splitRawExchange(rawRequest)
	reqLines := splitExchangeHead(reqHead)
	if len(reqLines) == 0 || strings.TrimSpace(reqLines[0]) == "" {
		return IdentityExchange{}, fmt.Errorf("exchange %s: empty request", id)
	}
	reqParts := strings.SplitN(strings.TrimSpace(reqLines[0]), " ", 3)
	if len(reqParts) < 2 {
		return IdentityExchange{}, fmt.Errorf("exchange %s: malformed request line %q", id, reqLines[0])
	}
	method := strings.ToUpper(reqParts[0])
	target := reqParts[1]
	reqHeaders := parseExchangeHeaders(reqLines[1:])
	host, path, rawQuery, err := parseExchangeTarget(target, reqHeaders.Get("Host"))
	if err != nil {
		return IdentityExchange{}, fmt.Errorf("exchange %s: %w", id, err)
	}

	respHead, respBody := splitRawExchange(rawResponse)
	respLines := splitExchangeHead(respHead)
	if len(respLines) == 0 || strings.TrimSpace(respLines[0]) == "" {
		return IdentityExchange{}, fmt.Errorf("exchange %s: empty response", id)
	}
	status, err := parseExchangeStatusLine(respLines[0])
	if err != nil {
		return IdentityExchange{}, fmt.Errorf("exchange %s: %w", id, err)
	}
	respHeaders := parseExchangeHeaders(respLines[1:])

	return IdentityExchange{
		TrafficID:     id,
		Method:        method,
		Host:          host,
		Path:          path,
		RawQuery:      rawQuery,
		Status:        status,
		Headers:       respHeaders,
		Body:          []byte(respBody),
		BodyTruncated: looksTruncatedExchangeBody(respBody),
	}, nil
}

// CompareIdentityExchanges classifies two recorded exchanges. The baseline is
// the response the original identity received; the comparison is the response
// recorded under the other identity.
func CompareIdentityExchanges(baseline, comparison IdentityExchange) IdentityDiffResult {
	a := normalizeIdentityExchange(baseline)
	b := normalizeIdentityExchange(comparison)

	result := IdentityDiffResult{
		SameEndpoint: a.endpointKey() == b.endpointKey(),
		Baseline:     a.side(),
		Comparison:   b.side(),
		Notes: []string{
			"Bodies are compared after JSON canonicalization; volatile response headers and dynamic query/JSON fields are ignored.",
			"Request credentials, cookies and response headers are not included in this result.",
		},
	}
	if !result.SameEndpoint {
		result.Verdict = IdentityNotComparable
		result.Reason = "the two exchanges have different methods, hosts, paths or normalized query parameters"
		return result
	}
	if a.truncated || b.truncated {
		if b.status == http.StatusUnauthorized || b.status == http.StatusForbidden {
			result.Verdict = IdentityEnforced
			result.Reason = "the comparison identity was denied, although one body was truncated; the status code is conclusive"
			return result
		}
		result.Verdict = IdentityInconclusive
		result.Reason = "at least one response body is truncated; fetch the full body with traffic_blob before judging equality"
		return result
	}
	if a.status != http.StatusOK {
		result.Verdict = IdentityInconclusive
		result.Reason = fmt.Sprintf("baseline status is %d, not 200; the baseline is not a successful authorization reference", a.status)
		return result
	}
	switch {
	case b.status == http.StatusUnauthorized || b.status == http.StatusForbidden:
		result.Verdict = IdentityEnforced
		result.Reason = fmt.Sprintf("comparison identity was denied with HTTP %d", b.status)
	case b.status >= 300 && b.status < 400 && b.loginHint:
		result.Verdict = IdentitySessionExpired
		result.Reason = "comparison identity was redirected to a login page"
	case b.status != http.StatusOK:
		result.Verdict = IdentityInconclusive
		result.Reason = fmt.Sprintf("comparison status is %d; expected 200, 401, 403 or a login redirect", b.status)
	case b.loginHint && a.bodyHash != b.bodyHash:
		result.Verdict = IdentitySessionExpired
		result.Reason = "comparison identity received a login/unauthorized page instead of the resource"
	case a.bodyHash == b.bodyHash:
		result.Verdict = IdentityShared
		result.Reason = "both identities received the same normalized response"
	case b.bodyEmpty && a.bodyEmpty:
		result.Verdict = IdentityShared
		result.Reason = "both identities received an empty 200 response"
	default:
		result.Verdict = IdentityCandidateBOLA
		result.Reason = fmt.Sprintf(
			"comparison identity received HTTP 200 with a different %s body (%d bytes) for the same endpoint; baseline had %d bytes",
			b.bodyKind, b.bodyLen, a.bodyLen,
		)
	}
	return result
}

type normalizedIdentityExchange struct {
	method      string
	host        string
	path        string
	query       string
	status      int
	contentType string
	bodyKind    string
	bodyHash    string
	bodyLen     int
	bodyEmpty   bool
	loginHint   bool
	truncated   bool
	trafficID   string
}

func (n normalizedIdentityExchange) endpointKey() string {
	return n.method + " " + strings.ToLower(n.host) + " " + n.path + "?" + n.query
}

func (n normalizedIdentityExchange) side() IdentitySide {
	return IdentitySide{
		TrafficID:   n.trafficID,
		Method:      n.method,
		Host:        n.host,
		Path:        n.path,
		Status:      n.status,
		ContentType: n.contentType,
		BodyKind:    n.bodyKind,
		BodySHA256:  n.bodyHash,
		BodyBytes:   n.bodyLen,
		BodyEmpty:   n.bodyEmpty,
		Truncated:   n.truncated,
	}
}

func normalizeIdentityExchange(e IdentityExchange) normalizedIdentityExchange {
	kind, canonical := canonicalIdentityBody(e.Headers.Get("Content-Type"), e.Body)
	sum := sha256.Sum256(canonical)
	return normalizedIdentityExchange{
		method:      strings.ToUpper(e.Method),
		host:        strings.ToLower(strings.TrimSpace(e.Host)),
		path:        e.Path,
		query:       normalizeIdentityQuery(e.RawQuery),
		status:      e.Status,
		contentType: e.Headers.Get("Content-Type"),
		bodyKind:    kind,
		bodyHash:    hex.EncodeToString(sum[:]),
		bodyLen:     len(e.Body),
		bodyEmpty:   len(bytes.TrimSpace(canonical)) == 0,
		loginHint:   looksLikeLoginResponse(e.Status, e.Headers.Get("Location"), canonical),
		truncated:   e.BodyTruncated,
		trafficID:   e.TrafficID,
	}
}

var dynamicIdentityQueryParams = map[string]bool{
	"_":              true,
	"_t":             true,
	"cache_bust":     true,
	"cachebuster":    true,
	"cb":             true,
	"correlation_id": true,
	"correlationid":  true,
	"nonce":          true,
	"req_id":         true,
	"request_id":     true,
	"requestid":      true,
	"timestamp":      true,
	"trace_id":       true,
	"traceid":        true,
	"ts":             true,
}

var dynamicIdentityJSONKeys = map[string]bool{
	"correlation_id": true,
	"correlationid":  true,
	"nonce":          true,
	"request_id":     true,
	"requestid":      true,
	"timestamp":      true,
	"trace_id":       true,
	"traceid":        true,
	"ts":             true,
}

func normalizeIdentityQuery(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return raw
	}
	for key := range values {
		if dynamicIdentityQueryParams[strings.ToLower(key)] {
			delete(values, key)
			continue
		}
		sort.Strings(values[key])
	}
	return values.Encode()
}

func canonicalIdentityBody(contentType string, body []byte) (kind string, canonical []byte) {
	if len(bytes.TrimSpace(body)) == 0 {
		return "empty", nil
	}
	if !looksLikeJSON(contentType, body) || len(body) > 2<<20 {
		return "opaque", body
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return "opaque", body
	}
	canonical, err := json.Marshal(stripDynamicIdentityJSON(value))
	if err != nil {
		return "opaque", body
	}
	return "json", canonical
}

func looksLikeJSON(contentType string, body []byte) bool {
	mediaType, _, _ := mime.ParseMediaType(contentType)
	mediaType = strings.ToLower(mediaType)
	if mediaType == "application/json" || strings.HasSuffix(mediaType, "+json") {
		return true
	}
	trimmed := bytes.TrimSpace(body)
	return len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[')
}

func stripDynamicIdentityJSON(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		for key := range typed {
			if dynamicIdentityJSONKeys[strings.ToLower(key)] {
				delete(typed, key)
				continue
			}
			typed[key] = stripDynamicIdentityJSON(typed[key])
		}
		return typed
	case []any:
		for i := range typed {
			typed[i] = stripDynamicIdentityJSON(typed[i])
		}
		return typed
	default:
		return value
	}
}

func looksLikeLoginResponse(status int, location string, body []byte) bool {
	location = strings.ToLower(location)
	if location != "" {
		for _, marker := range []string{"login", "signin", "sign-in", "auth", "session"} {
			if strings.Contains(location, marker) {
				return true
			}
		}
	}
	if status != http.StatusOK {
		return false
	}
	if len(body) > 64<<10 {
		body = body[:64<<10]
	}
	text := strings.ToLower(string(body))
	for _, marker := range []string{
		"please log in",
		"please login",
		"not logged in",
		"sign in to continue",
		"authentication required",
		"unauthorized",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func splitRawExchange(raw string) (head, body string) {
	crlf := strings.Index(raw, "\r\n\r\n")
	lf := strings.Index(raw, "\n\n")
	switch {
	case crlf >= 0 && (lf < 0 || crlf <= lf):
		return raw[:crlf], raw[crlf+4:]
	case lf >= 0:
		return raw[:lf], raw[lf+2:]
	default:
		return raw, ""
	}
}

func splitExchangeHead(head string) []string {
	head = strings.ReplaceAll(head, "\r\n", "\n")
	return strings.Split(head, "\n")
}

func parseExchangeHeaders(lines []string) http.Header {
	headers := make(http.Header)
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		headers.Add(strings.TrimSpace(name), strings.TrimSpace(value))
	}
	return headers
}

func parseExchangeTarget(target, hostHeader string) (host, path, rawQuery string, err error) {
	if target == "*" {
		return strings.ToLower(strings.TrimSpace(hostHeader)), "*", "", nil
	}
	var parsed *url.URL
	if strings.Contains(target, "://") {
		parsed, err = url.Parse(target)
	} else {
		parsed, err = url.ParseRequestURI(target)
	}
	if err != nil {
		return "", "", "", fmt.Errorf("parse request target: %w", err)
	}
	host = parsed.Host
	if host == "" {
		host = hostHeader
	}
	path = parsed.EscapedPath()
	if path == "" {
		path = "/"
	}
	return strings.ToLower(strings.TrimSpace(host)), path, parsed.RawQuery, nil
}

func parseExchangeStatusLine(line string) (int, error) {
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) < 2 {
		return 0, fmt.Errorf("malformed status line %q", line)
	}
	status, err := strconv.Atoi(fields[1])
	if err != nil || status < 100 || status > 599 {
		return 0, fmt.Errorf("malformed status code in %q", line)
	}
	return status, nil
}

func looksTruncatedExchangeBody(body string) bool {
	if len(body) < 64 {
		return false
	}
	return strings.Contains(body[max(0, len(body)-200):], "[truncated] @blob sha256:")
}
