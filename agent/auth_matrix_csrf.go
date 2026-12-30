package agent

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	authMatrixMinCSRFCookieLen  = 8
	authMatrixMinCSRFDecodedLen = 6
	authMatrixCSRFBodyLimit     = 2 << 20
)

var (
	authMatrixCredentialParamRe = regexp.MustCompile(`(?i)token|secret|passw|passphrase|passcode|pwd|csrf|xsrf|jwt|session|credential|signature|api[_-]?key|access[_-]?key|oauth|authoriz|auth(?:$|[^o])|verification[_-]?code|pin[_-]?code|kennwort|senha|contrase|(?:^|[_-])(?:pass|pin|otp|totp)(?:$|[_-])|^(?:sig|sid|key)$`)
	authMatrixCSRFParamRe       = regexp.MustCompile(`(?i)csrf|xsrf|authenticity[_-]?token|requestverificationtoken`)
	authMatrixCSRFCookieRe      = regexp.MustCompile(`(?i)csrf|xsrf|requestverificationtoken`)
	authMatrixCSRFGenericRe     = regexp.MustCompile(`(?i)^_?token$`)
	authMatrixSessionCookieRe   = regexp.MustCompile(`(?i)sess|sid|auth|jwt|login|sso|remember|access|refresh|id[_-]?token|api|passw|secret|bearer|credential|(?:^|[_.-])pwd(?:$|[_.-])|^_?token$`)
	authMatrixNonCSRFHeaderRe   = regexp.MustCompile(`(?i)^(?:cookie|authorization|proxy-authorization|x-api-key|api-key)$`)
	authMatrixPartNameRe        = regexp.MustCompile(`(?i)content-disposition:[^\r\n]*[; ]name="?([^";\r\n]+)`)

	authMatrixProtocolMetadataHeaders = map[string]bool{
		"content-type":              true,
		"accept":                    true,
		"accept-language":           true,
		"accept-charset":            true,
		"user-agent":                true,
		"origin":                    true,
		"referer":                   true,
		"cache-control":             true,
		"pragma":                    true,
		"dnt":                       true,
		"upgrade-insecure-requests": true,
	}
)

type authMatrixCSRFForm uint8

const (
	authMatrixCSRFRaw authMatrixCSRFForm = 1 << iota
	authMatrixCSRFPathDecoded
	authMatrixCSRFQueryDecoded
	authMatrixCSRFQueryEncoded
	authMatrixCSRFPercentEncoded
)

type authMatrixCSRFBodyEncoding uint8

const (
	authMatrixCSRFBodyJSONString authMatrixCSRFBodyEncoding = iota + 1
	authMatrixCSRFBodyFormValue
	authMatrixCSRFBodyMultipartRaw
	authMatrixCSRFBodyMultipartQuotedPrintable
)

type authMatrixCookieCSRFHeader struct {
	HeaderName string
	CookieName string
	OwnerValue string
	form       authMatrixCSRFForm
}

type authMatrixCookieCSRFBody struct {
	CookieName string
	OwnerValue string
}

type authMatrixCookieCSRFBodySpan struct {
	start      int
	end        int
	cookieName string
	ownerValue string
	rawValue   string
	form       authMatrixCSRFForm
	encoding   authMatrixCSRFBodyEncoding
}

// authMatrixCookieCSRF describes double-submit CSRF cookies echoed in a
// recorded request's headers or body.
type authMatrixCookieCSRF struct {
	Headers           []authMatrixCookieCSRFHeader
	Bodies            []authMatrixCookieCSRFBody
	MultipartBoundary string

	bodySpans []authMatrixCookieCSRFBodySpan
}

func (c authMatrixCookieCSRF) HasCSRF() bool {
	return len(c.Headers) > 0 || len(c.Bodies) > 0
}

func (c authMatrixCookieCSRF) HasBody() bool {
	return len(c.Bodies) > 0
}

func (c authMatrixCookieCSRF) StripCarried(carried []probeHeader) []probeHeader {
	if len(c.Headers) == 0 || len(carried) == 0 {
		return carried
	}
	drop := make(map[string]bool, len(c.Headers))
	for _, h := range c.Headers {
		drop[strings.ToLower(strings.TrimSpace(h.HeaderName))] = true
	}
	out := make([]probeHeader, 0, len(carried))
	for _, h := range carried {
		if drop[strings.ToLower(strings.TrimSpace(h.Name))] {
			continue
		}
		out = append(out, h)
	}
	return out
}

func parseAuthMatrixCookies(headers []probeHeader) []probeHeader {
	var cookies []probeHeader
	for _, h := range headers {
		if !strings.EqualFold(strings.TrimSpace(h.Name), "cookie") {
			continue
		}
		for _, part := range strings.Split(h.Value, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			name, value, ok := strings.Cut(part, "=")
			if !ok {
				continue
			}
			name, value = strings.TrimSpace(name), strings.TrimSpace(value)
			if name == "" {
				continue
			}
			if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
				value = value[1 : len(value)-1]
			}
			cookies = append(cookies, probeHeader{Name: name, Value: value})
		}
	}
	return cookies
}

func authMatrixCookieMap(cookies []probeHeader) map[string]string {
	m := make(map[string]string, len(cookies))
	for _, c := range cookies {
		if c.Value == "" {
			continue
		}
		m[c.Name] = c.Value
	}
	return m
}

func stripAuthMatrixCookiePrefix(name string) string {
	name = strings.TrimSpace(name)
	lower := strings.ToLower(name)
	switch {
	case strings.HasPrefix(lower, "__host-"):
		return name[len("__host-"):]
	case strings.HasPrefix(lower, "__secure-"):
		return name[len("__secure-"):]
	default:
		return name
	}
}

func authMatrixValueHasJWT(s string) bool {
	return len(probeJWTs(strings.NewReplacer("/", " ", "?", " ", "{", " ", "}", " ", "[", " ", "]", " ", "<", " ", ">", " ", "\r", " ", "\n", " ").Replace(s))) > 0
}

func isAuthMatrixSessionCookie(name, value string) bool {
	return authMatrixSessionCookieRe.MatchString(stripAuthMatrixCookiePrefix(name)) || authMatrixValueHasJWT(value)
}

func isAuthMatrixCSRFCookieCandidate(name, value string) bool {
	return len(value) >= authMatrixMinCSRFCookieLen && !isAuthMatrixSessionCookie(name, value)
}

func isAuthMatrixCSRFField(fieldName, cookieName string) bool {
	return authMatrixCSRFParamRe.MatchString(fieldName) ||
		authMatrixCSRFGenericRe.MatchString(fieldName) && authMatrixCSRFCookieRe.MatchString(stripAuthMatrixCookiePrefix(cookieName))
}

func matchAuthMatrixCookieValue(val, cookieVal string) (authMatrixCSRFForm, bool) {
	if val == "" || cookieVal == "" {
		return 0, false
	}
	var mask authMatrixCSRFForm
	if val == cookieVal {
		mask |= authMatrixCSRFRaw
	}
	if dec, err := url.PathUnescape(cookieVal); err == nil && len(strings.TrimSpace(dec)) >= authMatrixMinCSRFDecodedLen && val == dec {
		mask |= authMatrixCSRFPathDecoded
	}
	if dec, err := url.QueryUnescape(cookieVal); err == nil && len(strings.TrimSpace(dec)) >= authMatrixMinCSRFDecodedLen && val == dec {
		mask |= authMatrixCSRFQueryDecoded
	}
	enc := url.QueryEscape(cookieVal)
	if val == enc {
		mask |= authMatrixCSRFQueryEncoded
	}
	if val == strings.ReplaceAll(enc, "+", "%20") {
		mask |= authMatrixCSRFPercentEncoded
	}
	return mask, mask != 0
}

func formatAuthMatrixCookieValue(targetVal string, forms authMatrixCSRFForm) (string, bool) {
	if targetVal == "" || forms == 0 {
		return "", false
	}
	var (
		out string
		set bool
	)
	record := func(candidate string) bool {
		if candidate == "" {
			return false
		}
		if !set {
			out = candidate
			set = true
			return true
		}
		return out == candidate
	}
	if forms&authMatrixCSRFRaw != 0 && !record(targetVal) {
		return "", false
	}
	if forms&authMatrixCSRFPathDecoded != 0 {
		dec, err := url.PathUnescape(targetVal)
		if err != nil || !record(dec) {
			return "", false
		}
	}
	if forms&authMatrixCSRFQueryDecoded != 0 {
		dec, err := url.QueryUnescape(targetVal)
		if err != nil || !record(dec) {
			return "", false
		}
	}
	if forms&authMatrixCSRFQueryEncoded != 0 && !record(url.QueryEscape(targetVal)) {
		return "", false
	}
	if forms&authMatrixCSRFPercentEncoded != 0 && !record(strings.ReplaceAll(url.QueryEscape(targetVal), "+", "%20")) {
		return "", false
	}
	return out, set
}

func lowerPercentHex(s string) string {
	if !strings.ContainsRune(s, '%') {
		return s
	}
	var b strings.Builder
	changed := false
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHexByte(s[i+1]) && isHexByte(s[i+2]) {
			l1, l2 := lowerASCIIByte(s[i+1]), lowerASCIIByte(s[i+2])
			if l1 != s[i+1] || l2 != s[i+2] {
				if !changed {
					b.Grow(len(s))
					b.WriteString(s[:i])
					changed = true
				}
				b.WriteByte('%')
				b.WriteByte(l1)
				b.WriteByte(l2)
				i += 2
				continue
			}
		}
		if changed {
			b.WriteByte(s[i])
		}
	}
	if !changed {
		return s
	}
	return b.String()
}

func isHexByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func lowerASCIIByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

func matchAuthMatrixCSRFCookie(val string, ownerCookies []probeHeader) (probeHeader, authMatrixCSRFForm, bool) {
	for _, c := range ownerCookies {
		if isAuthMatrixSessionCookie(c.Name, c.Value) {
			if _, ok := matchAuthMatrixCookieValue(val, c.Value); ok {
				return probeHeader{}, 0, false
			}
			if strings.ContainsRune(val, '%') {
				lVal := lowerPercentHex(val)
				qEnc := url.QueryEscape(c.Value)
				if lVal == lowerPercentHex(c.Value) ||
					lVal == lowerPercentHex(qEnc) ||
					lVal == lowerPercentHex(strings.ReplaceAll(qEnc, "+", "%20")) ||
					lVal == lowerPercentHex(url.PathEscape(c.Value)) {
					return probeHeader{}, 0, false
				}
			}
		}
	}
	for _, preferCSRF := range []bool{true, false} {
		for _, c := range ownerCookies {
			if !isAuthMatrixCSRFCookieCandidate(c.Name, c.Value) {
				continue
			}
			if authMatrixCSRFCookieRe.MatchString(stripAuthMatrixCookiePrefix(c.Name)) != preferCSRF {
				continue
			}
			if form, ok := matchAuthMatrixCookieValue(val, c.Value); ok {
				return c, form, true
			}
		}
	}
	return probeHeader{}, 0, false
}

func isAuthMatrixAlwaysSkippedHeader(name string) bool {
	return authMatrixNonCSRFHeaderRe.MatchString(strings.ToLower(strings.TrimSpace(name)))
}

func isAuthMatrixProtocolMetadataHeader(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return authMatrixProtocolMetadataHeaders[lower] ||
		strings.HasPrefix(lower, "sec-fetch-") ||
		strings.HasPrefix(lower, "sec-ch-")
}

func authMatrixValueContainsCSRFCookieVariants(texts []string, cookieVal string) bool {
	check := func(needle string, minLen int) bool {
		if len(needle) < minLen {
			return false
		}
		for _, t := range texts {
			if strings.Contains(t, needle) {
				return true
			}
		}
		return false
	}
	if check(cookieVal, authMatrixMinCSRFCookieLen) {
		return true
	}
	qEnc := url.QueryEscape(cookieVal)
	if check(qEnc, authMatrixMinCSRFCookieLen) {
		return true
	}
	if pEnc := strings.ReplaceAll(qEnc, "+", "%20"); pEnc != qEnc && check(pEnc, authMatrixMinCSRFCookieLen) {
		return true
	}
	if pathEnc := url.PathEscape(cookieVal); pathEnc != qEnc && check(pathEnc, authMatrixMinCSRFCookieLen) {
		return true
	}
	if dec, err := url.PathUnescape(cookieVal); err == nil && len(strings.TrimSpace(dec)) >= authMatrixMinCSRFDecodedLen && check(dec, authMatrixMinCSRFDecodedLen) {
		return true
	}
	if dec, err := url.QueryUnescape(cookieVal); err == nil && len(strings.TrimSpace(dec)) >= authMatrixMinCSRFDecodedLen && check(dec, authMatrixMinCSRFDecodedLen) {
		return true
	}
	return false
}

func authMatrixHeaderContainsCSRFCookie(val string, ownerCookies []probeHeader, csrfNamedOnly bool) bool {
	if len(val) < authMatrixMinCSRFDecodedLen {
		return false
	}
	texts := []string{val}
	if strings.ContainsAny(val, "%+") {
		if dec, err := url.PathUnescape(val); err == nil && dec != val {
			texts = append(texts, dec)
		}
		if dec, err := url.QueryUnescape(val); err == nil && dec != val && !slices.Contains(texts, dec) {
			texts = append(texts, dec)
		}
	}
	for _, c := range ownerCookies {
		if !isAuthMatrixCSRFCookieCandidate(c.Name, c.Value) {
			continue
		}
		if csrfNamedOnly && !authMatrixCSRFCookieRe.MatchString(stripAuthMatrixCookiePrefix(c.Name)) {
			continue
		}
		if authMatrixValueContainsCSRFCookieVariants(texts, c.Value) {
			return true
		}
	}
	return false
}

func authMatrixMetaHeadersContainMatchedCSRF(metaHeaderVals []string, csrf authMatrixCookieCSRF) bool {
	if len(metaHeaderVals) == 0 || len(csrf.Headers) == 0 {
		return false
	}
	for _, val := range metaHeaderVals {
		texts := []string{val}
		if strings.ContainsAny(val, "%+") {
			if dec, err := url.PathUnescape(val); err == nil && dec != val {
				texts = append(texts, dec)
			}
			if dec, err := url.QueryUnescape(val); err == nil && dec != val && !slices.Contains(texts, dec) {
				texts = append(texts, dec)
			}
		}
		for _, h := range csrf.Headers {
			if authMatrixValueContainsCSRFCookieVariants(texts, h.OwnerValue) {
				return true
			}
		}
	}
	return false
}

func analyzeAuthMatrixCookieCSRF(x probeExchange, owner []probeHeader) (authMatrixCookieCSRF, bool) {
	ownerCookies := parseAuthMatrixCookies(owner)
	var csrf authMatrixCookieCSRF
	reqCreds, reqCarried := splitAccessHeaders(x.Headers)
	seenHdr := map[string]bool{}
	var metaHeaderVals []string
	for _, h := range slices.Concat(reqCreds, reqCarried) {
		name, val := strings.TrimSpace(h.Name), strings.TrimSpace(h.Value)
		if name == "" || val == "" || isAuthMatrixAlwaysSkippedHeader(name) || authMatrixValueHasJWT(val) {
			continue
		}
		if isAuthMatrixProtocolMetadataHeader(name) {
			if authMatrixHeaderContainsCSRFCookie(val, ownerCookies, true) {
				return csrf, true
			}
			metaHeaderVals = append(metaHeaderVals, val)
			continue
		}
		if cookie, form, ok := matchAuthMatrixCSRFCookie(val, ownerCookies); ok {
			lower := strings.ToLower(name)
			if !seenHdr[lower] {
				seenHdr[lower] = true
				csrf.Headers = append(csrf.Headers, authMatrixCookieCSRFHeader{
					HeaderName: name,
					CookieName: cookie.Name,
					OwnerValue: cookie.Value,
					form:       form,
				})
			}
			continue
		}
		if authMatrixHeaderContainsCSRFCookie(val, ownerCookies, false) {
			return csrf, true
		}
	}
	if len(x.Body) == 0 {
		if authMatrixMetaHeadersContainMatchedCSRF(metaHeaderVals, csrf) {
			return csrf, true
		}
		return csrf, false
	}
	if authMatrixValueHasJWT(string(x.Body)) {
		return csrf, true
	}
	contentType := findProbeHeaderValue(x.Headers, "Content-Type")
	bodies, spans, unsafe := analyzeAuthMatrixBodyCSRFCookies(x.Body, contentType, ownerCookies, owner)
	if unsafe {
		return csrf, true
	}
	matchedCookies := make(map[string]bool, len(bodies))
	for _, b := range bodies {
		matchedCookies[b.CookieName+"\x00"+b.OwnerValue] = true
	}
	if authMatrixCredentialTextExcluding(string(x.Body), owner, matchedCookies, csrf.Headers) {
		return csrf, true
	}
	if len(bodies) > 0 {
		var boundary string
		for _, sp := range spans {
			if sp.encoding == authMatrixCSRFBodyMultipartRaw || sp.encoding == authMatrixCSRFBodyMultipartQuotedPrintable {
				boundary = authMatrixMultipartBoundary(contentType)
				break
			}
		}
		csrf.Bodies = bodies
		csrf.bodySpans = spans
		csrf.MultipartBoundary = boundary
	}
	if authMatrixMetaHeadersContainMatchedCSRF(metaHeaderVals, csrf) {
		return csrf, true
	}
	return csrf, false
}

type authMatrixBodyField struct {
	name     string
	value    string
	rawValue string
	start    int
	end      int
	isStr    bool
	encoding authMatrixCSRFBodyEncoding
}

func skipJSONColonAndSpace(body []byte, pos int) (int, bool) {
	isSpace := func(b byte) bool {
		return b == ' ' || b == '\t' || b == '\r' || b == '\n'
	}
	for pos < len(body) && isSpace(body[pos]) {
		pos++
	}
	if pos >= len(body) || body[pos] != ':' {
		return 0, false
	}
	pos++
	for pos < len(body) && isSpace(body[pos]) {
		pos++
	}
	if pos >= len(body) {
		return 0, false
	}
	return pos, true
}

func hasObfuscatedJSONUnicodeEscape(rawInner string) bool {
	for i := 0; i < len(rawInner); i++ {
		if rawInner[i] != '\\' {
			continue
		}
		if i+1 >= len(rawInner) {
			return true
		}
		switch rawInner[i+1] {
		case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			i++
		case 'u':
			if i+6 > len(rawInner) {
				return true
			}
			code, err := strconv.ParseUint(rawInner[i+2:i+6], 16, 16)
			if err != nil {
				return true
			}
			if code >= 0x20 && code < 0x80 && code != '<' && code != '>' && code != '&' {
				return true
			}
			i += 5
		default:
			return true
		}
	}
	return false
}

func hasObfuscatedFormEscape(raw string) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '%' {
			continue
		}
		if i+2 >= len(raw) {
			return true
		}
		b, err := strconv.ParseUint(raw[i+1:i+3], 16, 8)
		if err != nil {
			return true
		}
		c := byte(b)
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			return true
		}
		i += 2
	}
	return false
}

func visitAuthMatrixJSONCredentials(body []byte, visit func(authMatrixBodyField) bool, visitNonCSRF func(string) bool) (isJSON, ok bool) {
	if !json.Valid(body) {
		return false, false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()

	const maxDepth = 128
	var walkValue func(tok json.Token, depth int) bool
	walkObject := func(depth int) bool {
		if depth > maxDepth {
			return false
		}
		seen := map[string]bool{}
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return false
			}
			key, isKeyStr := keyTok.(string)
			if !isKeyStr || seen[key] {
				return false
			}
			seen[key] = true
			if visitNonCSRF != nil && !visitNonCSRF(key) {
				return false
			}
			afterKey := int(dec.InputOffset())
			valStart, foundStart := skipJSONColonAndSpace(body, afterKey)
			if !foundStart {
				return false
			}
			valTok, err := dec.Token()
			if err != nil {
				return false
			}
			if authMatrixCredentialParamRe.MatchString(key) {
				s, isStr := valTok.(string)
				if !isStr {
					if !visit(authMatrixBodyField{name: key, isStr: false}) {
						return false
					}
					if d, isDelim := valTok.(json.Delim); isDelim && (d == '{' || d == '[') {
						if !walkValue(valTok, depth+1) {
							return false
						}
					}
					continue
				}
				valEnd := int(dec.InputOffset())
				if valStart < 0 || valEnd > len(body) || valEnd-valStart < 2 || body[valStart] != '"' || body[valEnd-1] != '"' {
					return false
				}
				var check string
				if json.Unmarshal(body[valStart:valEnd], &check) != nil || check != s {
					return false
				}
				rawInner := string(body[valStart+1 : valEnd-1])
				if hasObfuscatedJSONUnicodeEscape(rawInner) {
					return false
				}
				if !visit(authMatrixBodyField{
					name:     key,
					value:    s,
					rawValue: rawInner,
					start:    valStart + 1,
					end:      valEnd - 1,
					isStr:    true,
					encoding: authMatrixCSRFBodyJSONString,
				}) {
					return false
				}
				continue
			}
			if !walkValue(valTok, depth+1) {
				return false
			}
		}
		endTok, err := dec.Token()
		return err == nil && endTok == json.Delim('}')
	}
	walkArray := func(depth int) bool {
		if depth > maxDepth {
			return false
		}
		for dec.More() {
			elemTok, err := dec.Token()
			if err != nil {
				return false
			}
			if !walkValue(elemTok, depth+1) {
				return false
			}
		}
		endTok, err := dec.Token()
		return err == nil && endTok == json.Delim(']')
	}
	walkValue = func(tok json.Token, depth int) bool {
		switch x := tok.(type) {
		case json.Delim:
			switch x {
			case '{':
				return walkObject(depth)
			case '[':
				return walkArray(depth)
			default:
				return false
			}
		case string:
			if visitNonCSRF != nil && !visitNonCSRF(x) {
				return false
			}
		}
		return true
	}

	topTok, err := dec.Token()
	if err != nil || !walkValue(topTok, 0) {
		return true, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return true, false
	}
	return true, true
}

func visitAuthMatrixFormCredentials(body []byte, visit func(authMatrixBodyField) bool, visitNonCSRF func(string) bool) bool {
	s := string(body)
	for pos := 0; pos <= len(s); {
		rel := strings.IndexByte(s[pos:], '&')
		end := len(s)
		if rel >= 0 {
			end = pos + rel
		}
		seg := s[pos:end]
		if seg != "" {
			if strings.ContainsRune(seg, ';') {
				return false
			}
			eq := strings.IndexByte(seg, '=')
			var rawKey, rawVal string
			var valStart, valEnd int
			if eq < 0 {
				rawKey = seg
				valStart, valEnd = end, end
			} else {
				rawKey = seg[:eq]
				rawVal = seg[eq+1:]
				valStart, valEnd = pos+eq+1, end
			}
			key, err := url.QueryUnescape(rawKey)
			if err != nil {
				return false
			}
			val, err := url.QueryUnescape(rawVal)
			if err != nil {
				return false
			}
			if visitNonCSRF != nil && !visitNonCSRF(key) {
				return false
			}
			if authMatrixCredentialParamRe.MatchString(key) {
				if eq < 0 || hasObfuscatedFormEscape(rawVal) {
					return false
				}
				if !visit(authMatrixBodyField{
					name:     key,
					value:    val,
					rawValue: rawVal,
					start:    valStart,
					end:      valEnd,
					isStr:    true,
					encoding: authMatrixCSRFBodyFormValue,
				}) {
					return false
				}
			} else if visitNonCSRF != nil && !visitNonCSRF(val) {
				return false
			}
		}
		if end == len(s) {
			break
		}
		pos = end + 1
	}
	return true
}

type rawMultipartSpan struct {
	bodyStart int
	bodyEnd   int
}

func matchMultipartBoundaryLine(body []byte, lineStart int, dashBoundary []byte) (kind int, afterLine int) {
	if !bytes.HasPrefix(body[lineStart:], dashBoundary) {
		return 0, 0
	}
	rest := body[lineStart+len(dashBoundary):]
	nl := bytes.IndexByte(rest, '\n')
	var lineRest []byte
	hasNL := nl >= 0
	if hasNL {
		lineRest = rest[:nl]
		afterLine = lineStart + len(dashBoundary) + nl + 1
		if len(lineRest) > 0 && lineRest[len(lineRest)-1] == '\r' {
			lineRest = lineRest[:len(lineRest)-1]
		}
	} else {
		lineRest = rest
		afterLine = len(body)
	}
	if bytes.HasPrefix(lineRest, []byte("--")) {
		if len(bytes.TrimRight(lineRest[2:], " \t")) == 0 {
			return 2, afterLine
		}
		return 0, 0
	}
	if hasNL && len(bytes.TrimRight(lineRest, " \t")) == 0 {
		return 1, afterLine
	}
	return 0, 0
}

func scanMultipartParts(body []byte, boundary string) ([]rawMultipartSpan, bool) {
	if boundary == "" {
		return nil, false
	}
	dashBoundary := []byte("--" + boundary)
	findNextBoundary := func(from int) (kind, lineStart, afterLine int, found bool) {
		for pos := from; pos < len(body); {
			if k, next := matchMultipartBoundaryLine(body, pos, dashBoundary); k != 0 {
				return k, pos, next, true
			}
			nl := bytes.IndexByte(body[pos:], '\n')
			if nl < 0 {
				return 0, 0, 0, false
			}
			pos += nl + 1
		}
		return 0, 0, 0, false
	}
	kind, _, partStart, found := findNextBoundary(0)
	if !found {
		return nil, false
	}
	if kind == 2 {
		return nil, true
	}
	var spans []rawMultipartSpan
	for {
		nextKind, nextLineStart, nextAfterLine, nextFound := findNextBoundary(partStart)
		if !nextFound || nextLineStart <= partStart || body[nextLineStart-1] != '\n' {
			return nil, false
		}
		partEnd := nextLineStart - 1
		if partEnd > partStart && body[partEnd-1] == '\r' {
			partEnd--
		}
		partBytes := body[partStart:partEnd]
		bodyRel := -1
		for off := 0; off < len(partBytes); {
			nl := bytes.IndexByte(partBytes[off:], '\n')
			if nl < 0 {
				return nil, false
			}
			line := partBytes[off : off+nl]
			if len(line) > 0 && line[len(line)-1] == '\r' {
				line = line[:len(line)-1]
			}
			if len(line) == 0 {
				bodyRel = off + nl + 1
				break
			}
			off += nl + 1
		}
		if bodyRel < 0 {
			return nil, false
		}
		spans = append(spans, rawMultipartSpan{
			bodyStart: partStart + bodyRel,
			bodyEnd:   partEnd,
		})
		if nextKind == 2 {
			return spans, true
		}
		partStart = nextAfterLine
	}
}

func decodeAuthMatrixMultipartBase64(raw []byte) ([]byte, bool) {
	var cleaned strings.Builder
	cleaned.Grow(len(raw))
	for _, b := range raw {
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
			continue
		}
		cleaned.WriteByte(b)
	}
	s := cleaned.String()
	if s == "" {
		return nil, true
	}
	enc := base64.StdEncoding
	if !strings.ContainsRune(s, '=') {
		enc = base64.RawStdEncoding
	}
	dec, err := enc.DecodeString(s)
	if err != nil {
		return nil, false
	}
	return dec, true
}

func visitAuthMatrixMultipartCredentials(body []byte, boundary string, visit func(authMatrixBodyField) bool, visitNonCSRF func(string) bool) bool {
	rawSpans, ok := scanMultipartParts(body, boundary)
	if !ok {
		return false
	}
	mr := multipart.NewReader(bytes.NewReader(body), boundary)
	idx := 0
	for {
		part, err := mr.NextRawPart()
		if errors.Is(err, io.EOF) {
			return idx == len(rawSpans)
		}
		if err != nil || idx >= len(rawSpans) {
			return false
		}
		sp := rawSpans[idx]
		idx++
		cteValues := part.Header.Values("Content-Transfer-Encoding")
		if len(cteValues) > 1 {
			_ = part.Close()
			return false
		}
		cte := ""
		if len(cteValues) == 1 {
			cte = strings.ToLower(strings.TrimSpace(cteValues[0]))
		}
		name := part.FormName()
		if visitNonCSRF != nil && (!visitNonCSRF(name) || !visitNonCSRF(part.FileName())) {
			_ = part.Close()
			return false
		}
		isCredField := authMatrixCredentialParamRe.MatchString(name)
		if isCredField && part.FileName() != "" {
			_ = part.Close()
			return false
		}
		rawData, readErr := io.ReadAll(io.LimitReader(part, authMatrixCSRFBodyLimit+1))
		_ = part.Close()
		if readErr != nil || len(rawData) > authMatrixCSRFBodyLimit {
			return false
		}
		if isCredField && !bytes.Equal(rawData, body[sp.bodyStart:sp.bodyEnd]) {
			return false
		}
		var val string
		var encoding authMatrixCSRFBodyEncoding
		switch cte {
		case "", "7bit", "8bit", "binary":
			val = string(rawData)
			encoding = authMatrixCSRFBodyMultipartRaw
		case "quoted-printable":
			dec, decErr := io.ReadAll(io.LimitReader(quotedprintable.NewReader(bytes.NewReader(rawData)), authMatrixCSRFBodyLimit+1))
			if decErr != nil || len(dec) > authMatrixCSRFBodyLimit {
				return false
			}
			val = string(dec)
			encoding = authMatrixCSRFBodyMultipartQuotedPrintable
		case "base64":
			if isCredField {
				return false
			}
			dec, decOK := decodeAuthMatrixMultipartBase64(rawData)
			if !decOK || len(dec) > authMatrixCSRFBodyLimit {
				return false
			}
			val = string(dec)
		default:
			return false
		}
		if !isCredField {
			if visitNonCSRF != nil && !visitNonCSRF(val) {
				return false
			}
			continue
		}
		if !visit(authMatrixBodyField{
			name:     name,
			value:    val,
			rawValue: string(rawData),
			start:    sp.bodyStart,
			end:      sp.bodyEnd,
			isStr:    true,
			encoding: encoding,
		}) {
			return false
		}
	}
}

func authMatrixMultipartBoundary(contentType string) string {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || !strings.HasPrefix(strings.ToLower(mediaType), "multipart/") {
		return ""
	}
	return params["boundary"]
}

func visitAuthMatrixBodyCredentials(body []byte, contentType string, visit func(authMatrixBodyField) bool, visitNonCSRF func(string) bool) bool {
	if isJSON, ok := visitAuthMatrixJSONCredentials(body, visit, visitNonCSRF); isJSON {
		return ok
	}
	if strings.Contains(strings.ToLower(contentType), "form-urlencoded") {
		return visitAuthMatrixFormCredentials(body, visit, visitNonCSRF)
	}
	if boundary := authMatrixMultipartBoundary(contentType); boundary != "" {
		return visitAuthMatrixMultipartCredentials(body, boundary, visit, visitNonCSRF)
	}
	for _, m := range authMatrixPartNameRe.FindAllSubmatch(body, -1) {
		if authMatrixCredentialParamRe.Match(m[1]) {
			return false
		}
	}
	return true
}

func analyzeAuthMatrixBodyCSRFCookies(body []byte, contentType string, ownerCookies, owner []probeHeader) ([]authMatrixCookieCSRFBody, []authMatrixCookieCSRFBodySpan, bool) {
	var bodies []authMatrixCookieCSRFBody
	var spans []authMatrixCookieCSRFBodySpan
	seen := map[string]bool{}
	ok := visitAuthMatrixBodyCredentials(body, contentType, func(f authMatrixBodyField) bool {
		if !f.isStr || authMatrixValueHasJWT(f.value) || authMatrixValueHasJWT(f.rawValue) {
			return false
		}
		cookie, form, matched := matchAuthMatrixCSRFCookie(f.value, ownerCookies)
		if !matched || !isAuthMatrixCSRFField(f.name, cookie.Name) {
			return false
		}
		key := cookie.Name + "\x00" + cookie.Value
		if !seen[key] {
			seen[key] = true
			bodies = append(bodies, authMatrixCookieCSRFBody{CookieName: cookie.Name, OwnerValue: cookie.Value})
		}
		spans = append(spans, authMatrixCookieCSRFBodySpan{
			start:      f.start,
			end:        f.end,
			cookieName: cookie.Name,
			ownerValue: cookie.Value,
			rawValue:   f.rawValue,
			form:       form,
			encoding:   f.encoding,
		})
		return true
	}, func(s string) bool {
		return !accessCredentialText(s, owner)
	})
	if !ok {
		return nil, nil, true
	}
	return bodies, spans, false
}

func authMatrixCredentialTextExcluding(text string, owner []probeHeader, matchedCookies map[string]bool, csrfHeaders []authMatrixCookieCSRFHeader) bool {
	if text == "" {
		return false
	}
	if authMatrixValueHasJWT(text) {
		return true
	}
	matchedValues := make(map[string]bool, len(matchedCookies)+len(csrfHeaders))
	for k := range matchedCookies {
		if _, val, ok := strings.Cut(k, "\x00"); ok && val != "" {
			matchedValues[val] = true
		}
	}
	for _, h := range csrfHeaders {
		if h.OwnerValue != "" {
			matchedValues[h.OwnerValue] = true
		}
	}
	for _, h := range owner {
		for _, f := range strings.FieldsFunc(h.Value, func(r rune) bool { return strings.ContainsRune(" ;", r) }) {
			if _, v, ok := strings.Cut(f, "="); ok && len(v) >= 12 {
				f = v
			}
			if matchedValues[f] {
				continue
			}
			if len(f) >= 12 && (strings.Contains(text, f) || strings.Contains(text, url.QueryEscape(f))) {
				return true
			}
		}
	}
	return false
}

func encodeJSONStringInner(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	out := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	if len(out) >= 2 && out[0] == '"' && out[len(out)-1] == '"' {
		return string(out[1 : len(out)-1])
	}
	return ""
}

func encodeQuotedPrintableValue(s string) (string, bool) {
	if s == "" {
		return "", true
	}
	var buf bytes.Buffer
	w := quotedprintable.NewWriter(&buf)
	w.Binary = true
	if _, err := io.WriteString(w, s); err != nil {
		return "", false
	}
	if err := w.Close(); err != nil {
		return "", false
	}
	return buf.String(), true
}

func encodeAuthMatrixBodyCSRFValue(val string, enc authMatrixCSRFBodyEncoding) (string, bool) {
	switch enc {
	case authMatrixCSRFBodyJSONString:
		if !utf8.ValidString(val) {
			return "", false
		}
		return encodeJSONStringInner(val), true
	case authMatrixCSRFBodyFormValue:
		return url.QueryEscape(val), true
	case authMatrixCSRFBodyMultipartRaw:
		if strings.ContainsAny(val, "\r\n") {
			return "", false
		}
		return val, true
	case authMatrixCSRFBodyMultipartQuotedPrintable:
		return encodeQuotedPrintableValue(val)
	default:
		return "", false
	}
}

func multipartLineCollidesWithBoundary(line, dashBoundary []byte) bool {
	if !bytes.HasPrefix(line, dashBoundary) {
		return false
	}
	rest := line[len(dashBoundary):]
	if bytes.HasPrefix(rest, []byte("--")) {
		return true
	}
	return len(bytes.TrimRight(rest, " \t")) == 0
}

func multipartReplacementCollidesWithBoundary(body []byte, sp authMatrixCookieCSRFBodySpan, replacement, boundary string) bool {
	if boundary == "" {
		return true
	}
	lineStart := sp.start
	for lineStart > 0 && body[lineStart-1] != '\n' {
		lineStart--
	}
	lineEnd := sp.end
	for lineEnd < len(body) && body[lineEnd] != '\n' {
		lineEnd++
	}
	var segment bytes.Buffer
	segment.Grow((sp.start - lineStart) + len(replacement) + (lineEnd - sp.end))
	segment.Write(body[lineStart:sp.start])
	segment.WriteString(replacement)
	segment.Write(body[sp.end:lineEnd])
	dashBoundary := []byte("--" + boundary)
	data := segment.Bytes()
	for {
		nl := bytes.IndexByte(data, '\n')
		var line []byte
		if nl >= 0 {
			line = data[:nl]
		} else {
			line = data
		}
		line = bytes.TrimSuffix(line, []byte("\r"))
		if multipartLineCollidesWithBoundary(line, dashBoundary) {
			return true
		}
		if nl < 0 {
			break
		}
		data = data[nl+1:]
	}
	return false
}

func replaceAuthMatrixBodySpans(body []byte, spans []authMatrixCookieCSRFBodySpan, replace func(authMatrixCookieCSRFBodySpan) (string, string)) ([]byte, string) {
	if len(spans) == 0 {
		return body, ""
	}
	ordered := slices.Clone(spans)
	slices.SortFunc(ordered, func(a, b authMatrixCookieCSRFBodySpan) int {
		if d := cmp.Compare(a.start, b.start); d != 0 {
			return d
		}
		return cmp.Compare(a.end, b.end)
	})
	prevEnd := 0
	for _, sp := range ordered {
		if sp.start < prevEnd || sp.end < sp.start || sp.end > len(body) {
			return nil, "csrf_encoding_ambiguous"
		}
		prevEnd = sp.end
	}
	var buf bytes.Buffer
	buf.Grow(len(body))
	pos := 0
	for _, sp := range ordered {
		buf.Write(body[pos:sp.start])
		replacement, reason := replace(sp)
		if reason != "" {
			return nil, reason
		}
		buf.WriteString(replacement)
		pos = sp.end
	}
	buf.Write(body[pos:])
	return buf.Bytes(), ""
}

func applyAuthMatrixBodySpans(body []byte, spans []authMatrixCookieCSRFBodySpan, targetCookies map[string]string, multipartBoundary string) ([]byte, string) {
	return replaceAuthMatrixBodySpans(body, spans, func(sp authMatrixCookieCSRFBodySpan) (string, string) {
		if targetCookies == nil {
			return "", ""
		}
		tv, ok := targetCookies[sp.cookieName]
		if !ok || tv == "" {
			return "", "missing_csrf_cookie"
		}
		if tv == sp.ownerValue {
			return string(body[sp.start:sp.end]), ""
		}
		formatted, fmtOK := formatAuthMatrixCookieValue(tv, sp.form)
		if !fmtOK {
			return "", "csrf_encoding_ambiguous"
		}
		replacement, encOK := encodeAuthMatrixBodyCSRFValue(formatted, sp.encoding)
		if !encOK {
			return "", "csrf_encoding_ambiguous"
		}
		if (sp.encoding == authMatrixCSRFBodyMultipartRaw || sp.encoding == authMatrixCSRFBodyMultipartQuotedPrintable) &&
			multipartReplacementCollidesWithBoundary(body, sp, replacement, multipartBoundary) {
			return "", "csrf_encoding_ambiguous"
		}
		return replacement, ""
	})
}

func hasAuthMatrixHeader(headers []probeHeader, name string) bool {
	for _, h := range headers {
		if strings.EqualFold(strings.TrimSpace(h.Name), name) {
			return true
		}
	}
	return false
}

func applyAuthMatrixCookieCSRFWithReason(csrf authMatrixCookieCSRF, carried, targetCreds []probeHeader, body []byte) (extraHeaders []probeHeader, newBody []byte, reason string) {
	if !csrf.HasCSRF() {
		return nil, body, ""
	}
	if len(targetCreds) == 0 {
		if len(csrf.Bodies) == 0 {
			return nil, body, ""
		}
		if len(csrf.bodySpans) == 0 {
			return nil, nil, "csrf_encoding_ambiguous"
		}
		stripped, spanReason := applyAuthMatrixBodySpans(body, csrf.bodySpans, nil, csrf.MultipartBoundary)
		if spanReason != "" {
			return nil, nil, spanReason
		}
		return nil, stripped, ""
	}
	targetCookies := authMatrixCookieMap(parseAuthMatrixCookies(targetCreds))
	for _, h := range csrf.Headers {
		if targetCookies[h.CookieName] == "" {
			return nil, nil, "missing_csrf_cookie"
		}
	}
	for _, b := range csrf.Bodies {
		if targetCookies[b.CookieName] == "" {
			return nil, nil, "missing_csrf_cookie"
		}
	}
	for _, h := range csrf.Headers {
		if hasAuthMatrixHeader(targetCreds, h.HeaderName) || hasAuthMatrixHeader(carried, h.HeaderName) {
			continue
		}
		formatted, fmtOK := formatAuthMatrixCookieValue(targetCookies[h.CookieName], h.form)
		if !fmtOK || strings.ContainsAny(formatted, "\r\n\x00") {
			return nil, nil, "csrf_encoding_ambiguous"
		}
		extraHeaders = append(extraHeaders, probeHeader{
			Name:  h.HeaderName,
			Value: formatted,
		})
	}
	if len(csrf.Bodies) == 0 {
		return extraHeaders, body, ""
	}
	if len(csrf.bodySpans) == 0 {
		return nil, nil, "csrf_encoding_ambiguous"
	}
	swapped, spanReason := applyAuthMatrixBodySpans(body, csrf.bodySpans, targetCookies, csrf.MultipartBoundary)
	if spanReason != "" {
		return nil, nil, spanReason
	}
	return extraHeaders, swapped, ""
}
