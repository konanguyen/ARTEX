package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httputil"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/traffic"
	"golang.org/x/net/html"
)

const (
	// accessSamePercent is the share of the owner's own values that an answer
	// has to hold to count as the same content.
	accessSamePercent = 80
	// A text is compared on its words that look like data once it has
	// accessMinDataWords of them. Below it, every word has to match.
	accessMinDataWords    = 3
	accessSameWordPercent = 90
	accessMaxFields       = 8
	accessMaxDiffDepth    = 8
	accessMaxBodyBytes    = 4 << 20
)

var (
	accessLoginWords  = []string{"login", "logon", "signin", "sign-in", "sign_in"}
	accessErrorWords  = []string{"error", "fail", "invalid", "incorrect", "denied", "wrong"}
	accessCommonFields = probeWordSet(
		"status", "type", "message", "msg", "success", "code", "error", "timestamp",
		"request_id", "requestid", "trace_id", "traceid", "version", "lang", "locale", "currency",
	)
	accessPrivateFieldRe  = regexp.MustCompile(`(?i)e-?mail|phone|mobile|address|birth|ssn|iban|passport|salary|balance|card|passw|secret|token|api_?key`)
	accessDeniedRe        = regexp.MustCompile(`(?i)access (?:is )?denied|forbidden|not authori[sz]ed|unauthori[sz]ed|permission denied|insufficient (?:permission|privilege|scope|right)|not allowed|(?:login|log in|sign in|authentication) (?:is )?required|please (?:log|sign) ?in|must (?:be logged|log|sign) in|not logged in|not authenticated|invalid (?:token|session)|(?:session|token) (?:has )?expired`)
	accessPasswordInputRe = regexp.MustCompile(`(?i)<input[^>]+type\s*=\s*["']?password`)
)

// accessExchangeReader is the part of the traffic store that AuthMatrix reads.
type accessExchangeReader interface {
	AccessExchange(ctx context.Context, id string) (probeExchange, error)
}

// loadAccessExchange reads a recorded exchange from the traffic store by ID.
func loadAccessExchange(ctx context.Context, tr *traffic.Traffic, id string) (probeExchange, error) {
	id = strings.TrimSpace(id)
	if tr == nil || id == "" {
		return probeExchange{}, errors.New("it has to be the id of a complete exchange of this task")
	}
	var x probeExchange
	err := tr.ReadEvidence(ctx, []string{id}, func(e traffic.EvidenceExchange) error {
		reqBody, err := io.ReadAll(io.LimitReader(e.Request, accessMaxBodyBytes+1))
		if err != nil {
			return err
		}
		if len(reqBody) > accessMaxBodyBytes {
			return errors.New("the recorded request body is too large to send again")
		}
		reqHeaders := parseProbeHeaders(splitHTTPLines(strings.ReplaceAll(e.ReqHead, "\r\n", "\n")))
		reqBody = accessDechunk(reqHeaders, reqBody)
		rawResp, err := io.ReadAll(io.LimitReader(e.Response, 2*accessMaxBodyBytes))
		if err != nil {
			return err
		}
		respHeaders := parseProbeHeaders(splitHTTPLines(strings.ReplaceAll(e.RespHead, "\r\n", "\n")))
		rawResp = accessDechunk(respHeaders, rawResp)
		x = probeExchange{
			ID:      id,
			Method:  strings.ToUpper(e.Method),
			URL:     e.URL,
			Headers: reqHeaders,
			Body:    reqBody,
			Answer:  newProbeAnswer(e.Status, respHeaders, rawResp, len(rawResp) < 2*accessMaxBodyBytes),
		}
		return nil
	})
	if err == nil {
		return x, nil
	}
	return loadProbeExchange(tr, id)
}

func accessDechunk(headers []probeHeader, body []byte) []byte {
	if !strings.Contains(strings.ToLower(findProbeHeaderValue(headers, "Transfer-Encoding")), "chunked") {
		return body
	}
	plain, err := io.ReadAll(io.LimitReader(httputil.NewChunkedReader(bytes.NewReader(body)), accessMaxBodyBytes+1))
	if err == nil && len(plain) <= accessMaxBodyBytes {
		return plain
	}
	return body
}

// accessRoute returns the path template of a URL and whether it names one object.
func accessRoute(rawURL string) (route string, object bool) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "/", false
	}
	tmpl := db.TemplatePath(u.EscapedPath())
	for _, marker := range []string{"{id}", "{uuid}", "{hex}", "{token}"} {
		if strings.Contains(tmpl, marker) {
			object = true
			break
		}
	}
	return clipRunes(tmpl, 120), object
}

// authMatrixPrincipalOf labels credentials deterministically without exposing them.
func authMatrixPrincipalOf(credentials []probeHeader) string {
	parts := make([]string, 0, len(credentials))
	for _, h := range credentials {
		name := strings.ToLower(strings.TrimSpace(h.Name))
		val := strings.TrimSpace(h.Value)
		if name == "cookie" {
			var cookies []string
			for _, p := range strings.Split(val, ";") {
				if p = strings.TrimSpace(p); p != "" {
					cookies = append(cookies, p)
				}
			}
			slices.Sort(cookies)
			val = strings.Join(cookies, "; ")
		}
		for _, token := range probeJWTs(val) {
			if sub := accessJWTSubject(token); sub != "" {
				val = "jwt:" + sub
				break
			}
		}
		parts = append(parts, name+"="+val)
	}
	slices.Sort(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return "auth:" + hex.EncodeToString(sum[:4])
}

func accessJWTSubject(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Sub any `json:"sub"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	switch sub := claims.Sub.(type) {
	case string:
		return strings.TrimSpace(sub)
	case float64:
		return strconv.FormatFloat(sub, 'f', -1, 64)
	}
	return ""
}

// sameAccessAccount reports whether two sets of credentials name one account.
func sameAccessAccount(a, b []probeHeader) bool {
	read := func(headers []probeHeader) (values, subjects []string) {
		for _, h := range headers {
			name, parts := strings.ToLower(strings.TrimSpace(h.Name)), []string{h.Value}
			if name == "cookie" {
				parts = strings.Split(h.Value, ";")
			}
			for _, p := range parts {
				if p = strings.TrimSpace(p); p != "" {
					values = append(values, name+"="+p)
				}
			}
			for _, token := range probeJWTs(h.Value) {
				if sub := accessJWTSubject(token); sub != "" {
					subjects = append(subjects, sub)
				}
			}
		}
		slices.Sort(values)
		return values, subjects
	}
	av, as := read(a)
	bv, bs := read(b)
	return slices.Equal(av, bv) || slices.ContainsFunc(as, func(s string) bool { return slices.Contains(bs, s) })
}

// authMatrixReplayRefusal checks replay safety including owner credential leaks in URL or body.
func authMatrixReplayRefusal(x probeExchange, owner []probeHeader) (refusal string, mutates bool) {
	refusal, mutates = accessReplayRefusal(x)
	if refusal != "" {
		return refusal, mutates
	}
	if u, err := url.Parse(x.URL); err == nil && accessCredentialText(u.RequestURI(), owner) {
		return "credential_in_url", mutates
	}
	if accessCredentialText(string(x.Body), owner) {
		return "credential_in_body", mutates
	}
	return "", mutates
}

func accessCredentialText(text string, owner []probeHeader) bool {
	if text == "" {
		return false
	}
	if len(probeJWTs(strings.NewReplacer("/", " ", "?", " ", "{", " ", "}", " ").Replace(text))) > 0 {
		return true
	}
	for _, h := range owner {
		for _, f := range strings.FieldsFunc(h.Value, func(r rune) bool { return strings.ContainsRune(" ;", r) }) {
			if _, v, ok := strings.Cut(f, "="); ok && len(v) >= 12 {
				f = v
			}
			if len(f) >= 12 && (strings.Contains(text, f) || strings.Contains(text, url.QueryEscape(f))) {
				return true
			}
		}
	}
	return false
}

// accessDelta is how one answer compares with what the owner of a request gets.
type accessDelta struct {
	Outcome       string // same, accepted, denied or unclear
	Reason        string
	SamePercent   int
	PrivateFields bool
	ChangedFields []string
}

func accessBaselineProblem(a probeAnswer) string {
	switch {
	case a.Status < 200 || a.Status > 299:
		return "owner_status_" + strconv.Itoa(a.Status)
	case !a.Whole:
		return "owner_body_incomplete"
	case accessPasswordInputRe.Match(a.Body):
		return "owner_got_a_login_page"
	}
	return ""
}

func compareAccess(method string, object bool, recorded, owner, got probeAnswer) accessDelta {
	if d, done := accessStatusDelta(got); done {
		return d
	}
	if method == http.MethodHead || method == http.MethodOptions {
		return accessDelta{Outcome: "unclear", Reason: "method_without_content"}
	}
	if !got.Whole {
		return accessDelta{Outcome: "unclear", Reason: "body_incomplete"}
	}
	d := compareAccessContent(object, recorded.Body, owner.Body, got.Body)
	if d.Outcome != "same" && accessSoftDenial(owner.Body, got.Body) {
		return accessDelta{Outcome: "denied", Reason: "denial_in_body"}
	}
	return d
}

func compareMutation(requestURL string, recorded, got probeAnswer) accessDelta {
	if !got.Whole {
		return accessDelta{Outcome: "unclear", Reason: "body_incomplete"}
	}
	redirect := func(a probeAnswer) bool { return a.Status >= 300 && a.Status < 400 }
	if redirect(recorded) && redirect(got) && !hasProbeWord(accessLocationPath(got), accessLoginWords) {
		mine, theirs := accessLocation(requestURL, recorded), accessLocation(requestURL, got)
		switch {
		case theirs != nil && mine != nil && theirs.String() == mine.String():
			return accessDelta{Outcome: "accepted", Reason: "same_redirect_as_owner"}
		case theirs != nil && hasProbeWord(strings.ToLower(theirs.RawQuery), accessErrorWords):
			return accessDelta{Outcome: "denied", Reason: "redirect_with_error"}
		}
		return accessDelta{Outcome: "unclear", Reason: "other_redirect"}
	}
	if d, done := accessStatusDelta(got); done {
		return d
	}
	if accessSoftDenial(recorded.Body, got.Body) {
		return accessDelta{Outcome: "denied", Reason: "denial_in_body"}
	}
	return accessDelta{Outcome: "accepted", Reason: "mutation_accepted"}
}

func accessStatusDelta(a probeAnswer) (accessDelta, bool) {
	status := "status_" + strconv.Itoa(a.Status)
	switch {
	case a.Status >= 200 && a.Status < 300:
		return accessDelta{}, false
	case a.Status >= 300 && a.Status < 400 && a.Status != http.StatusNotModified:
		if hasProbeWord(accessLocationPath(a), accessLoginWords) {
			status = "redirect_to_login"
		}
		return accessDelta{Outcome: "denied", Reason: status}, true
	case a.Status == 401 || a.Status == 403 || a.Status == 404 || a.Status == 407 || a.Status == 410:
		return accessDelta{Outcome: "denied", Reason: status}, true
	}
	return accessDelta{Outcome: "unclear", Reason: status}, true
}

func accessLocation(requestURL string, a probeAnswer) *url.URL {
	location := findProbeHeaderValue(a.Headers, "Location")
	base, err := url.Parse(requestURL)
	if err != nil || location == "" {
		return nil
	}
	target, err := base.Parse(location)
	if err != nil {
		return nil
	}
	return target
}

func accessLocationPath(a probeAnswer) string {
	u, err := url.Parse(findProbeHeaderValue(a.Headers, "Location"))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Path)
}

func accessSoftDenial(owner, got []byte) bool {
	return accessDeniedRe.Match(got) && !accessDeniedRe.Match(owner) ||
		accessPasswordInputRe.Match(got) && !accessPasswordInputRe.Match(owner)
}

func compareAccessContent(object bool, recorded, owner, got []byte) accessDelta {
	if len(bytes.TrimSpace(owner)) == 0 {
		return accessDelta{Outcome: "unclear", Reason: "owner_body_empty"}
	}
	ownerJSON, isJSON := decodeProbeJSON(owner)
	if !isJSON {
		return compareAccessText(recorded, owner, got)
	}
	gotJSON, ok := decodeProbeJSON(got)
	if !ok {
		return accessDelta{Outcome: "unclear", Reason: "other_content"}
	}
	fields := accessDiffJSONPaths(ownerJSON, gotJSON)
	for i, f := range fields {
		fields[i] = clipRunes(f, 60)
	}
	d := accessDelta{ChangedFields: fields[:min(len(fields), accessMaxFields)]}
	mine, count := accessValues(ownerJSON)
	if len(mine) == 0 {
		d.Outcome, d.Reason = "unclear", "no_distinctive_value"
		if object && count > 1 && len(fields) == 0 {
			d.Outcome, d.Reason, d.SamePercent = "same", "same_content", 100
		}
		return d
	}
	if old, ok := decodeProbeJSON(recorded); ok {
		before, _ := accessValues(old)
		mine = accessStable(mine, before)
	}
	theirs, _ := accessValues(gotJSON)
	var shared int
	for v := range mine {
		if theirs[v] {
			shared++
			key, _, _ := strings.Cut(v, "\x00")
			d.PrivateFields = d.PrivateFields || accessPrivateFieldRe.MatchString(key)
		}
	}
	d.SamePercent = 100 * shared / len(mine)
	switch {
	case d.SamePercent >= accessSamePercent:
		d.Outcome, d.Reason = "same", "same_content"
	case slices.Equal(accessShape(ownerJSON), accessShape(gotJSON)):
		d.Outcome, d.Reason = "unclear", "same_fields_other_values"
	default:
		d.Outcome, d.Reason = "unclear", "other_content"
	}
	return d
}

func accessDiffJSONPaths(left, right any) []string {
	var paths []string
	var walk func(prefix string, l, r any, depth int)
	walk = func(prefix string, l, r any, depth int) {
		if reflect.DeepEqual(l, r) {
			return
		}
		if depth >= accessMaxDiffDepth {
			if prefix != "" {
				paths = append(paths, prefix)
			}
			return
		}
		lm, lok := l.(map[string]any)
		rm, rok := r.(map[string]any)
		if lok && rok {
			keys := make([]string, 0, len(lm)+len(rm))
			seen := make(map[string]bool, len(lm)+len(rm))
			for k := range lm {
				if !seen[k] {
					seen[k] = true
					keys = append(keys, k)
				}
			}
			for k := range rm {
				if !seen[k] {
					seen[k] = true
					keys = append(keys, k)
				}
			}
			slices.Sort(keys)
			for _, k := range keys {
				next := k
				if prefix != "" {
					next = prefix + "." + k
				}
				lv, lp := lm[k]
				rv, rp := rm[k]
				if lp != rp {
					paths = append(paths, next)
					continue
				}
				if !reflect.DeepEqual(lv, rv) {
					walk(next, lv, rv, depth+1)
				}
			}
			return
		}
		la, laok := l.([]any)
		ra, raok := r.([]any)
		if laok && raok {
			if len(la) != len(ra) {
				paths = append(paths, prefix+"#len")
			}
			for i := 0; i < min(len(la), len(ra)); i++ {
				if !reflect.DeepEqual(la[i], ra[i]) {
					walk(prefix+"["+strconv.Itoa(i)+"]", la[i], ra[i], depth+1)
				}
			}
			return
		}
		if prefix != "" {
			paths = append(paths, prefix)
		}
	}
	walk("", left, right, 0)
	return paths
}

func compareAccessText(recorded, owner, got []byte) accessDelta {
	if bytes.Equal(owner, got) {
		return accessDelta{Outcome: "same", Reason: "same_content", SamePercent: 100}
	}
	if !utf8.Valid(owner) || !utf8.Valid(got) {
		return accessDelta{Outcome: "unclear", Reason: "other_content"}
	}
	words, data := accessText(owner)
	oldWords, oldData := accessText(recorded)
	words, data = accessStable(words, oldWords), accessStable(data, oldData)
	theirWords, theirData := accessText(got)
	d := accessDelta{Outcome: "unclear", Reason: "other_content", SamePercent: accessShare(words, theirWords)}
	switch {
	case len(words) == 0:
	case len(data) < accessMinDataWords:
		if d.SamePercent == 100 && len(theirWords) == len(words) {
			d.Outcome, d.Reason = "same", "same_content"
		}
	case d.SamePercent >= accessSameWordPercent && accessShare(data, theirData) >= accessSamePercent:
		d.Outcome, d.Reason = "same", "same_content"
	}
	return d
}

func accessStable(fresh, old map[string]bool) map[string]bool {
	stable := map[string]bool{}
	for v := range fresh {
		if old[v] {
			stable[v] = true
		}
	}
	if len(stable) == 0 {
		return fresh
	}
	return stable
}

func accessShare(mine, theirs map[string]bool) int {
	if len(mine) == 0 {
		return 0
	}
	n := 0
	for v := range mine {
		if theirs[v] {
			n++
		}
	}
	return 100 * n / len(mine)
}

func walkAccessJSON(v any, key string, visit func(key, value string)) {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			walkAccessJSON(e, k, visit)
		}
	case []any:
		for _, e := range x {
			walkAccessJSON(e, key, visit)
		}
	case string:
		visit(key, x)
	case json.Number:
		visit(key, x.String())
	default:
		visit(key, "")
	}
}

func accessValues(v any) (distinctive map[string]bool, count int) {
	distinctive = map[string]bool{}
	walkAccessJSON(v, "", func(key, value string) {
		if accessCommonFields[strings.ToLower(key)] {
			return
		}
		count++
		if len(value) >= 4 || len(value) == 3 && strings.Trim(value, "0123456789") == "" {
			distinctive[strings.ToLower(key)+"\x00"+value] = true
		}
	})
	return distinctive, count
}

func accessShape(v any) []string {
	names := map[string]bool{}
	walkAccessJSON(v, "", func(key, _ string) { names[key] = true })
	return slices.Sorted(maps.Keys(names))
}

func accessText(body []byte) (words, data map[string]bool) {
	words, data = map[string]bool{}, map[string]bool{}
	z, hidden := html.NewTokenizer(bytes.NewReader(body)), false
	for {
		kind := z.Next()
		switch kind {
		case html.ErrorToken:
			return words, data
		case html.StartTagToken, html.EndTagToken:
			name, _ := z.TagName()
			if tag := string(name); tag == "script" || tag == "style" {
				hidden = kind == html.StartTagToken
			}
		case html.TextToken:
			if hidden {
				continue
			}
			for _, w := range strings.Fields(strings.ToLower(string(z.Text()))) {
				words[w] = true
				if len(w) >= 3 && strings.ContainsAny(w, "0123456789@") {
					data[w] = true
				}
			}
		}
	}
}

func classifyAccess(d accessDelta, anon *accessDelta, object bool) (class string, reasons []string) {
	reasons = []string{d.Reason}
	if d.Outcome == "denied" {
		return "denied", reasons
	}
	if d.Outcome == "unclear" {
		return "inconclusive", reasons
	}
	if object {
		reasons = append(reasons, "object_route")
	}
	if d.PrivateFields {
		reasons = append(reasons, "private_fields")
	}
	switch {
	case d.Outcome == "accepted", anon == nil && d.PrivateFields:
		return "access_gap", reasons
	case anon == nil:
		return "public_identical", reasons
	case anon.Outcome == "same":
		return "public_identical", append(reasons, "anonymous_gets_it_too")
	case anon.Outcome == "denied":
		return "access_gap", append(reasons, "anonymous_is_denied")
	}
	return "inconclusive", append(reasons, "anonymous_answer_unclear")
}

func accessRedirect(requestURL string, a probeAnswer) string {
	target := accessLocation(requestURL, a)
	if target == nil {
		return ""
	}
	route, _ := accessRoute(target.String())
	if accessOrigin(target.String()) != accessOrigin(requestURL) {
		return "another origin: " + route
	}
	return route
}
