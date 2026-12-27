package wire

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

const (
	maxShapeBody   = 64 << 10 // bytes of a body the canonicalizer reads
	maxShapeTokens = 2048     // structural tokens kept for one response
	maxShapeDepth  = 12       // nesting depth kept in a structural path
	maxShapeStack  = 64       // open HTML elements followed at once
	maxVisibleText = 8 << 10  // bytes of visible text read for error markers
	maxLabelWords  = 8        // masked words kept of a title or a heading
	maxTextWords   = 64       // masked words kept of a text body
)

const (
	shapeBodyEmpty  = "empty"
	shapeBodyJSON   = "json"
	shapeBodyHTML   = "html"
	shapeBodyText   = "text"
	shapeBodyBinary = "binary"
)

type shapeHeader struct {
	Name, Value string
}

type responseShape struct {
	Kind     string
	Skeleton string
	HeaderFP string
}

var shapeErrorMarkers = []string{
	"sql syntax", "sqlstate", "ora-0", "odbc", "sqlite", "pg_query", "mysql_",
	"traceback (most recent call last)", "stack trace", "exception", "fatal error",
	"syntax error", "internal server error", "access denied", "forbidden",
	"unauthorized", "not found", "bad request", "too many requests", "csrf",
}

var shapeHTMLVoid = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true, "img": true,
	"input": true, "link": true, "meta": true, "source": true, "track": true, "wbr": true,
}

var shapeHTMLLabel = map[string]bool{"title": true, "h1": true, "h2": true, "h3": true}

type shapeTokenSet map[string]struct{}

func (t shapeTokenSet) add(s string) {
	if len(t) < maxShapeTokens {
		t[s] = struct{}{}
	}
}

func (t shapeTokenSet) sorted() []string {
	return slices.Sorted(maps.Keys(t))
}

func shapeOf(_ int, mime string, headers []shapeHeader, body []byte, echo []string) responseShape {
	if len(body) > maxShapeBody {
		body = body[:maxShapeBody]
	}
	sh := responseShape{Kind: shapeBodyKind(mime, body)}
	echo = lowerEcho(echo)
	tokens := shapeTokenSet{}
	switch sh.Kind {
	case shapeBodyJSON:
		walkJSON(newJSONDecoder(body), "$", 0, tokens)
		if len(tokens) == 0 {
			sh.Kind = shapeBodyText
			textTokens(body, echo, tokens)
		}
	case shapeBodyHTML:
		htmlTokens(body, echo, tokens)
	case shapeBodyText:
		textTokens(body, echo, tokens)
	}
	sh.Skeleton = hashTokens(tokens.sorted())

	head := shapeTokenSet{}
	for _, h := range headers {
		name := strings.ToLower(strings.TrimSpace(h.Name))
		if name == "" || len(name) > 64 {
			continue
		}
		head.add("h:" + name)
		if name == "set-cookie" {
			cookie, _, _ := strings.Cut(h.Value, "=")
			head.add("c:" + structuralName(strings.TrimSpace(cookie)))
		}
	}
	sh.HeaderFP = hashTokens(head.sorted())
	return sh
}

func shapeBodyKind(mime string, body []byte) string {
	trimmed := bytes.TrimLeft(body, " \t\r\n")
	if len(trimmed) == 0 {
		return shapeBodyEmpty
	}
	m := strings.ToLower(mime)
	switch {
	case strings.Contains(m, "json"):
		return shapeBodyJSON
	case strings.Contains(m, "html"), strings.Contains(m, "xml"):
		return shapeBodyHTML
	case strings.HasPrefix(m, "text/"), strings.Contains(m, "javascript"), strings.Contains(m, "x-www-form-urlencoded"):
		return shapeBodyText
	case strings.HasPrefix(m, "image/"), strings.HasPrefix(m, "audio/"), strings.HasPrefix(m, "video/"),
		strings.HasPrefix(m, "font/"), strings.Contains(m, "octet-stream"), strings.Contains(m, "zip"),
		strings.Contains(m, "pdf"):
		return shapeBodyBinary
	}
	switch trimmed[0] {
	case '{', '[':
		return shapeBodyJSON
	case '<':
		return shapeBodyHTML
	}
	sample := trimmed
	if len(sample) > 1024 {
		sample = sample[:1024]
	}
	control := 0
	for _, c := range sample {
		if c < 0x09 || (c > 0x0d && c < 0x20) {
			control++
		}
	}
	if control*20 > len(sample) {
		return shapeBodyBinary
	}
	return shapeBodyText
}

func hashTokens(tokens []string) string {
	if len(tokens) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(tokens, "\n")))
	return hex.EncodeToString(sum[:8])
}

func structuralName(name string) string {
	if dynamicToken(name) {
		return "#"
	}
	name = strings.ToLower(name)
	if len(name) > 48 {
		name = name[:48]
	}
	return name
}

func dynamicToken(s string) bool {
	n, digits, hexes, letters := 0, 0, 0, 0
	for _, r := range s {
		n++
		switch {
		case r >= '0' && r <= '9':
			digits++
			hexes++
		case (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F'):
			hexes++
			letters++
		case unicode.IsLetter(r):
			letters++
		case r == '-':
			hexes++
		case unicode.IsSpace(r):
			return false
		}
	}
	switch {
	case n == 0:
		return false
	case digits == n:
		return true
	case n >= 16 && hexes == n:
		return true
	case n >= 20 && digits > 0 && letters > 0:
		return true
	}
	return false
}

func newJSONDecoder(body []byte) *json.Decoder {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	return dec
}

func walkJSON(dec *json.Decoder, path string, depth int, set shapeTokenSet) bool {
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	switch v := tok.(type) {
	case json.Delim:
		if depth >= maxShapeDepth {
			set.add(path + ":deep")
			return skipJSON(dec)
		}
		if v == '[' {
			empty := true
			for dec.More() {
				empty = false
				if !walkJSON(dec, path+"[]", depth+1, set) {
					return false
				}
			}
			if empty {
				set.add(path + "[]:none")
			}
		} else {
			set.add(path + ":o")
			for dec.More() {
				key, err := dec.Token()
				if err != nil {
					return false
				}
				name, _ := key.(string)
				if !walkJSON(dec, path+"."+structuralName(name), depth+1, set) {
					return false
				}
			}
		}
		_, err := dec.Token()
		return err == nil
	case string:
		set.add(path + ":s")
	case json.Number:
		set.add(path + ":n")
	case bool:
		set.add(path + ":b")
	case nil:
		set.add(path + ":z")
	}
	return true
}

func skipJSON(dec *json.Decoder) bool {
	for open := 1; open > 0; {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		if d, ok := tok.(json.Delim); ok {
			if d == '[' || d == '{' {
				open++
			} else {
				open--
			}
		}
	}
	return true
}

func htmlTokens(body []byte, echo []string, set shapeTokenSet) {
	var (
		stack      []string
		visible    strings.Builder
		label      strings.Builder
		labelName  string
		labelDepth = -1
	)
	flush := func() {
		if labelDepth < 0 {
			return
		}
		if words := maskWords(label.String(), echo, maxLabelWords); len(words) > 0 {
			set.add("l:" + labelName + ":" + strings.Join(words, " "))
		}
		labelDepth = -1
		label.Reset()
	}
	for i := 0; i < len(body); {
		if body[i] != '<' {
			if labelDepth >= 0 && label.Len() < 512 {
				label.WriteByte(body[i])
			}
			if visible.Len() < maxVisibleText {
				visible.WriteByte(body[i])
			}
			i++
			continue
		}
		rest := body[i:]
		if bytes.HasPrefix(rest, []byte("<!--")) {
			end := bytes.Index(rest, []byte("-->"))
			if end < 0 {
				break
			}
			i += end + 3
			continue
		}
		if len(rest) > 1 && (rest[1] == '!' || rest[1] == '?') {
			i += tagEnd(rest)
			continue
		}
		closing := len(rest) > 1 && rest[1] == '/'
		from := 1
		if closing {
			from = 2
		}
		name := tagName(rest[from:])
		if name == "" {
			i++
			continue
		}
		end := tagEnd(rest)
		tag := rest[:end]
		i += end
		if visible.Len() < maxVisibleText {
			visible.WriteByte(' ')
		}
		if closing {
			for k := len(stack) - 1; k >= 0; k-- {
				if stack[k] == name {
					if labelDepth >= k {
						flush()
					}
					stack = stack[:k]
					break
				}
			}
			continue
		}
		path := name
		if n := len(stack); n > 0 {
			path = strings.Join(stack[max(0, n-maxShapeDepth):], ">") + ">" + name
		}
		if name == "input" {
			path += "[" + attrWord(tag, "type") + "]"
		}
		set.add("t:" + path)
		if shapeHTMLVoid[name] || bytes.HasSuffix(tag, []byte("/>")) {
			continue
		}
		if name == "script" || name == "style" {
			end := indexFold(body[i:], "</"+name)
			if end < 0 {
				break
			}
			i += end
			continue
		}
		if len(stack) >= maxShapeStack {
			continue
		}
		stack = append(stack, name)
		if shapeHTMLLabel[name] && labelDepth < 0 {
			labelName, labelDepth = name, len(stack)-1
		}
	}
	flush()
	errorTokens(visible.String(), set)
}

func tagEnd(b []byte) int {
	var quote byte
	for i := 1; i < len(b); i++ {
		switch c := b[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '>':
			return i + 1
		}
	}
	return len(b)
}

func tagName(b []byte) string {
	n := 0
	for n < len(b) && n < 32 {
		c := b[n]
		letter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if !letter && (n == 0 || !((c >= '0' && c <= '9') || c == '-' || c == ':')) {
			break
		}
		n++
	}
	return strings.ToLower(string(b[:n]))
}

func attrWord(tag []byte, attr string) string {
	at := indexFold(tag, " "+attr+"=")
	if at < 0 {
		return ""
	}
	v := tag[at+len(attr)+2:]
	if len(v) > 0 && (v[0] == '"' || v[0] == '\'') {
		v = v[1:]
	}
	n := 0
	for n < len(v) && n < 16 {
		c := v[n]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-') {
			break
		}
		n++
	}
	return strings.ToLower(string(v[:n]))
}

func indexFold(b []byte, needle string) int {
	for i := 0; i+len(needle) <= len(b); i++ {
		match := true
		for j := 0; j < len(needle); j++ {
			c := b[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != needle[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func textTokens(body []byte, echo []string, set shapeTokenSet) {
	if len(body) > maxVisibleText {
		body = body[:maxVisibleText]
	}
	text := string(body)
	words := maskWords(text, echo, maxTextWords)
	for i := range words {
		set.add("w:" + strings.Join(words[i:min(i+3, len(words))], " "))
		if i+3 >= len(words) {
			break
		}
	}
	errorTokens(text, set)
}

func errorTokens(text string, set shapeTokenSet) {
	text = strings.ToLower(text)
	for _, m := range shapeErrorMarkers {
		if strings.Contains(text, m) {
			set.add("e:" + m)
		}
	}
}

func lowerEcho(echo []string) []string {
	var out []string
	for _, e := range echo {
		e = strings.ToLower(strings.TrimSpace(e))
		if len(e) >= 4 && len(e) <= 256 && len(out) < 32 {
			out = append(out, e)
		}
	}
	slices.SortStableFunc(out, func(a, b string) int { return len(b) - len(a) })
	return out
}

func maskWords(text string, echo []string, limit int) []string {
	text = strings.ToLower(text)
	for _, e := range echo {
		text = strings.ReplaceAll(text, e, " ")
	}
	var words []string
	for word := range strings.FieldsFuncSeq(text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		switch {
		case strings.ContainsFunc(word, unicode.IsDigit):
			word = "0"
		case len(word) > 24:
			word = "#"
		}
		if n := len(words); n > 0 && words[n-1] == word && (word == "0" || word == "#") {
			continue
		}
		if words = append(words, word); len(words) == limit {
			break
		}
	}
	return words
}

// Keep unused imports from causing issues if needed.
var (
	_ = math.Sqrt
	_ = strconv.Itoa
)
