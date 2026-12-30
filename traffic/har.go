package traffic

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/artex/db"
	"golang.org/x/net/http/httpguts"
)

const (
	// MaxHARImportBytes bounds incoming HAR 1.2 payloads (32 MiB).
	MaxHARImportBytes = 32 * 1024 * 1024
	// MaxHARImportEntries bounds entries accepted in a single HAR import.
	MaxHARImportEntries = 2000
	// MaxHARExportEntries bounds entries serialized in a single HAR export.
	MaxHARExportEntries = 1000
	// MaxHARExportBodyBytes bounds total raw body bytes serialized in one export (20 MiB).
	MaxHARExportBodyBytes = 20 * 1024 * 1024
)

type harDocument struct {
	Log harLog `json:"log"`
}

type harLog struct {
	Version         string     `json:"version"`
	Creator         harCreator `json:"creator"`
	Entries         []harEntry `json:"entries"`
	Truncated       bool       `json:"_truncated,omitempty"`
	TruncatedReason string     `json:"_truncatedReason,omitempty"`
	TotalMatched    int        `json:"_totalMatched,omitempty"`
}

type harCreator struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type harEntry struct {
	ArtexExchangeID string       `json:"_artexExchangeId,omitempty"`
	StartedDateTime string       `json:"startedDateTime"`
	Time            float64      `json:"time"`
	Request         harRequest   `json:"request"`
	Response        harResponse  `json:"response"`
	Cache           struct{}     `json:"cache"`
	Timings         harTimings   `json:"timings"`
}

type harRequest struct {
	Method      string        `json:"method"`
	URL         string        `json:"url"`
	HTTPVersion string        `json:"httpVersion"`
	Cookies     []harNameVal  `json:"cookies"`
	Headers     []harNameVal  `json:"headers"`
	QueryString []harNameVal  `json:"queryString"`
	PostData    *harPostData  `json:"postData,omitempty"`
	HeadersSize int           `json:"headersSize"`
	BodySize    int           `json:"bodySize"`
}

type harPostData struct {
	MimeType string       `json:"mimeType"`
	Text     string       `json:"text"`
	Params   []harNameVal `json:"params,omitempty"`
}

type harResponse struct {
	Status      int          `json:"status"`
	StatusText  string       `json:"statusText"`
	HTTPVersion string       `json:"httpVersion"`
	Cookies     []harNameVal `json:"cookies"`
	Headers     []harNameVal `json:"headers"`
	Content     harContent   `json:"content"`
	RedirectURL string       `json:"redirectURL"`
	HeadersSize int          `json:"headersSize"`
	BodySize    int          `json:"bodySize"`
}

type harContent struct {
	Size     int    `json:"size"`
	MimeType string `json:"mimeType"`
	Text     string `json:"text,omitempty"`
	Encoding string `json:"encoding,omitempty"`
}

type harNameVal struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type harTimings struct {
	Send    float64 `json:"send"`
	Wait    float64 `json:"wait"`
	Receive float64 `json:"receive"`
}

// HARImportResult summarizes one POST /api/traffic/import/har call.
type HARImportResult struct {
	Imported int      `json:"imported"`
	Skipped  int      `json:"skipped"`
	Failed   int      `json:"failed"`
	Errors   []string `json:"errors,omitempty"`
}

// HARExportResult holds a serialized HAR 1.2 document and truncation metadata.
type HARExportResult struct {
	Data            []byte
	Exported        int
	TotalMatched    int
	Truncated       bool
	TruncatedReason string
}

// ImportHAR parses a HAR 1.2 JSON capture and records its HTTP exchanges into
// the traffic SQLite index, blob store, and full-text index so agents can
// search and inspect imported Burp/browser sessions immediately.
func (t *Traffic) ImportHAR(raw []byte) (HARImportResult, error) {
	var out HARImportResult
	if len(raw) == 0 {
		return out, errors.New("empty HAR payload")
	}
	if len(raw) > MaxHARImportBytes {
		return out, fmt.Errorf("HAR payload exceeds %d bytes limit", MaxHARImportBytes)
	}
	var doc harDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		return out, fmt.Errorf("invalid HAR JSON: %w", err)
	}
	if len(doc.Log.Entries) > MaxHARImportEntries {
		return out, fmt.Errorf("HAR contains %d entries (limit %d)", len(doc.Log.Entries), MaxHARImportEntries)
	}

	var totalDecoded int64
	for idx, entry := range doc.Log.Entries {
		if err := t.importOneHAREntry(entry, &totalDecoded); err != nil {
			if errors.Is(err, errHAREntryDuplicate) {
				out.Skipped++
				continue
			}
			out.Failed++
			if len(out.Errors) < 25 {
				out.Errors = append(out.Errors, fmt.Sprintf("entry %d: %v", idx, err))
			}
			continue
		}
		out.Imported++
	}
	return out, nil
}

var errHAREntryDuplicate = errors.New("duplicate HAR entry")

func (t *Traffic) importOneHAREntry(entry harEntry, totalDecoded *int64) error {
	method := strings.ToUpper(strings.TrimSpace(entry.Request.Method))
	if !isHTTPToken(method) {
		return fmt.Errorf("invalid HTTP method %q", entry.Request.Method)
	}
	u, err := url.Parse(strings.TrimSpace(entry.Request.URL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("invalid HTTP URL %q", entry.Request.URL)
	}
	// Strip URL userinfo so embedded credentials do not pollute host/index text.
	u.User = nil
	cleanURL := u.String()

	reqHdr, err := buildHARHeaders(entry.Request.Headers)
	if err != nil {
		return fmt.Errorf("request headers: %w", err)
	}
	if reqHdr.Get("Cookie") == "" && len(entry.Request.Cookies) > 0 {
		parts := make([]string, 0, len(entry.Request.Cookies))
		for _, ck := range entry.Request.Cookies {
			if strings.ContainsAny(ck.Name+ck.Value, "\r\n\x00") {
				return errors.New("invalid request cookie characters")
			}
			if ck.Name != "" {
				parts = append(parts, ck.Name+"="+ck.Value)
			}
		}
		if len(parts) > 0 {
			reqHdr.Set("Cookie", strings.Join(parts, "; "))
		}
	}

	respHdr, err := buildHARHeaders(entry.Response.Headers)
	if err != nil {
		return fmt.Errorf("response headers: %w", err)
	}

	reqBody := decodeHARRequestBody(entry.Request.PostData)
	respBody, err := decodeHARResponseBody(entry.Response.Content)
	if err != nil {
		return fmt.Errorf("response body: %w", err)
	}
	*totalDecoded += int64(len(reqBody) + len(respBody))
	if *totalDecoded > MaxHARImportBytes {
		return fmt.Errorf("decoded HAR bodies exceed %d bytes limit", MaxHARImportBytes)
	}

	reqCT := reqHdr.Get("Content-Type")
	if reqCT == "" && entry.Request.PostData != nil {
		reqCT = entry.Request.PostData.MimeType
	}
	respCT := respHdr.Get("Content-Type")
	if respCT == "" {
		respCT = entry.Response.Content.MimeType
	}

	proto := strings.TrimSpace(entry.Request.HTTPVersion)
	if proto == "" || strings.ContainsAny(proto, "\r\n\x00") {
		proto = "HTTP/1.1"
	}
	reqHead := fmt.Sprintf("%s %s %s\n%s", method, u.RequestURI(), proto, headerLines(reqHdr))
	respHead := fmt.Sprintf("HTTP %d\n%s", entry.Response.Status, headerLines(respHdr))

	ts := time.Now().Unix()
	if entry.StartedDateTime != "" {
		if parsed, perr := time.Parse(time.RFC3339Nano, entry.StartedDateTime); perr == nil {
			ts = parsed.Unix()
		} else if parsed, perr := time.Parse(time.RFC3339, entry.StartedDateTime); perr == nil {
			ts = parsed.Unix()
		}
	}

	id := deterministicHARID(entry, ts, method, cleanURL, reqBody, respBody)

	t.wmu.Lock()
	defer t.wmu.Unlock()

	var exists int
	if err := t.db.QueryRow(`SELECT 1 FROM exchanges WHERE id=?`, id).Scan(&exists); err == nil {
		return errHAREntryDuplicate
	}

	reqB := t.spill(reqBody, reqCT)
	respB := t.spill(respBody, respCT)

	tx, err := t.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck

	host := u.Hostname()
	tmpl := db.TemplatePath(u.EscapedPath())
	res, err := tx.Exec(`INSERT INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path)
VALUES(?,?,?,?,?,?,?,?,?,?,'')`,
		id, ts, host, method, tmpl, cleanURL, entry.Response.Status, respCT, len(reqBody), len(respBody))
	if err != nil {
		return err
	}
	rowid, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO exchange_bodies(id,req_head,req_body,req_blob,resp_head,resp_body,resp_blob)
VALUES(?,?,?,?,?,?,?)`,
		id, reqHead, reqB.inline, nullIfEmpty(reqB.hash), respHead, respB.inline, nullIfEmpty(respB.hash)); err != nil {
		return err
	}
	for _, h := range []string{reqB.hash, respB.hash} {
		if h == "" {
			continue
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO blob_refs(hash,exchange_id) VALUES(?,?)`, h, id); err != nil {
			return err
		}
	}
	if t.fts {
		idxText := strings.Join([]string{cleanURL, reqHead, reqB.index, respHead, respB.index}, "\n")
		if _, err := tx.Exec(`INSERT INTO ex_fts(rowid,content) VALUES(?,?)`, rowid, idxText); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ExportHAR exports exchanges matching q as a HAR 1.2 document capped at
// MaxHARExportEntries entries and MaxHARExportBodyBytes raw body bytes.
// Callers not filtering by response length should set q.RespMin = -1 and q.RespMax = -1.
func (t *Traffic) ExportHAR(q PageQuery) (HARExportResult, error) {
	q.Sort = "ts"
	q.Order = "asc"
	const pageChunk = 500
	var metas []ExchangeMeta
	var total int
	for page := 0; len(metas) < MaxHARExportEntries; page++ {
		chunk, matched, err := t.Page(q, page, pageChunk)
		if err != nil {
			return HARExportResult{}, err
		}
		if page == 0 {
			total = matched
		}
		if len(chunk) == 0 {
			break
		}
		remain := MaxHARExportEntries - len(metas)
		if len(chunk) > remain {
			chunk = chunk[:remain]
		}
		metas = append(metas, chunk...)
		if len(chunk) < pageChunk {
			break
		}
	}
	out := HARExportResult{TotalMatched: total}
	doc := harDocument{
		Log: harLog{
			Version:      "1.2",
			Creator:      harCreator{Name: "ARTEX", Version: "v0.3.32"},
			Entries:      make([]harEntry, 0, len(metas)),
			TotalMatched: total,
		},
	}
	if total > MaxHARExportEntries {
		out.Truncated = true
		out.TruncatedReason = fmt.Sprintf("matched %d exchanges; capped at %d entries", total, MaxHARExportEntries)
	}

	var rawBodyTotal int64
	for _, m := range metas {
		reqHead, reqBody, respHead, respBody, err := t.loadFullExchange(m.ID)
		if err != nil {
			continue
		}
		if rawBodyTotal+int64(len(reqBody)+len(respBody)) > MaxHARExportBodyBytes && len(doc.Log.Entries) > 0 {
			out.Truncated = true
			out.TruncatedReason = fmt.Sprintf("body cap (%d bytes) reached after %d entries", MaxHARExportBodyBytes, len(doc.Log.Entries))
			break
		}
		rawBodyTotal += int64(len(reqBody) + len(respBody))
		doc.Log.Entries = append(doc.Log.Entries, buildExportHAREntry(m, reqHead, reqBody, respHead, respBody))
	}
	doc.Log.Truncated = out.Truncated
	doc.Log.TruncatedReason = out.TruncatedReason

	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return HARExportResult{}, err
	}
	out.Data = data
	out.Exported = len(doc.Log.Entries)
	return out, nil
}

func (t *Traffic) loadFullExchange(id string) (reqHead string, reqBody []byte, respHead string, respBody []byte, err error) {
	var reqBlob, respBlob sql.NullString
	err = t.db.QueryRow(`SELECT req_head, req_body, req_blob, resp_head, resp_body, resp_blob FROM exchange_bodies WHERE id=?`, id).
		Scan(&reqHead, &reqBody, &reqBlob, &respHead, &respBody, &respBlob)
	if err != nil {
		return "", nil, "", nil, err
	}
	if reqBlob.Valid && reqBlob.String != "" {
		if b, berr := t.readBlobAll(reqBlob.String); berr == nil {
			reqBody = b
		}
	}
	if respBlob.Valid && respBlob.String != "" {
		if b, berr := t.readBlobAll(respBlob.String); berr == nil {
			respBody = b
		}
	}
	return reqHead, reqBody, respHead, respBody, nil
}

func (t *Traffic) readBlobAll(hash string) ([]byte, error) {
	p, err := t.blobPath(hash)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(p)
}

func buildExportHAREntry(m ExchangeMeta, reqHead string, reqBody []byte, respHead string, respBody []byte) harEntry {
	reqHdrs := parseHeadLines(reqHead)
	respHdrs := parseHeadLines(respHead)
	var queryParams []harNameVal
	if u, err := url.Parse(m.URL); err == nil {
		for k, vals := range u.Query() {
			for _, v := range vals {
				queryParams = append(queryParams, harNameVal{Name: k, Value: v})
			}
		}
	}
	if queryParams == nil {
		queryParams = []harNameVal{}
	}
	var postData *harPostData
	if len(reqBody) > 0 {
		reqCT := findHeaderValue(reqHdrs, "Content-Type")
		postData = &harPostData{
			MimeType: reqCT,
			Text:     string(reqBody),
		}
	}
	content := harContent{
		Size:     len(respBody),
		MimeType: m.ContentType,
	}
	if len(respBody) > 0 {
		if utf8.Valid(respBody) && !isBinaryBody(m.ContentType, respBody) {
			content.Text = string(respBody)
		} else {
			content.Text = base64.StdEncoding.EncodeToString(respBody)
			content.Encoding = "base64"
		}
	}
	return harEntry{
		ArtexExchangeID: m.ID,
		StartedDateTime: time.Unix(m.TS, 0).UTC().Format(time.RFC3339),
		Time:            0,
		Request: harRequest{
			Method:      m.Method,
			URL:         m.URL,
			HTTPVersion: "HTTP/1.1",
			Cookies:     []harNameVal{},
			Headers:     reqHdrs,
			QueryString: queryParams,
			PostData:    postData,
			HeadersSize: -1,
			BodySize:    len(reqBody),
		},
		Response: harResponse{
			Status:      m.Status,
			StatusText:  http.StatusText(m.Status),
			HTTPVersion: "HTTP/1.1",
			Cookies:     []harNameVal{},
			Headers:     respHdrs,
			Content:     content,
			RedirectURL: findHeaderValue(respHdrs, "Location"),
			HeadersSize: -1,
			BodySize:    len(respBody),
		},
		Timings: harTimings{Send: -1, Wait: -1, Receive: -1},
	}
}

func parseHeadLines(head string) []harNameVal {
	lines := strings.Split(head, "\n")
	out := make([]harNameVal, 0, len(lines))
	for i, line := range lines {
		if i == 0 {
			continue // skip request/status line
		}
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		out = append(out, harNameVal{Name: strings.TrimSpace(k), Value: strings.TrimSpace(v)})
	}
	return out
}

func findHeaderValue(hdrs []harNameVal, name string) string {
	for _, h := range hdrs {
		if strings.EqualFold(h.Name, name) {
			return h.Value
		}
	}
	return ""
}

func buildHARHeaders(items []harNameVal) (http.Header, error) {
	hdr := make(http.Header, len(items))
	for _, item := range items {
		k := strings.TrimSpace(item.Name)
		if k == "" || strings.HasPrefix(k, ":") {
			continue // skip HTTP/2 pseudo-headers
		}
		if strings.ContainsAny(k+item.Value, "\r\n\x00") {
			return nil, fmt.Errorf("invalid header %q contains control characters", k)
		}
		hdr.Add(k, item.Value)
	}
	return hdr, nil
}

func decodeHARRequestBody(pd *harPostData) []byte {
	if pd == nil {
		return nil
	}
	if pd.Text != "" {
		return []byte(pd.Text)
	}
	if len(pd.Params) == 0 {
		return nil
	}
	vals := url.Values{}
	for _, p := range pd.Params {
		vals.Add(p.Name, p.Value)
	}
	return []byte(vals.Encode())
}

func decodeHARResponseBody(c harContent) ([]byte, error) {
	if c.Text == "" {
		return nil, nil
	}
	if strings.EqualFold(strings.TrimSpace(c.Encoding), "base64") {
		cleaned := strings.Join(strings.Fields(c.Text), "")
		b, err := base64.StdEncoding.DecodeString(cleaned)
		if err != nil {
			b, err = base64.RawStdEncoding.DecodeString(cleaned)
		}
		return b, err
	}
	return []byte(c.Text), nil
}

func deterministicHARID(entry harEntry, ts int64, method, cleanURL string, reqBody, respBody []byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%d|%s|%s|%d|", strings.TrimSpace(entry.ArtexExchangeID), ts, method, cleanURL, entry.Response.Status)
	h.Write(reqBody)
	h.Write([]byte{'|'})
	h.Write(respBody)
	return "har-" + hex.EncodeToString(h.Sum(nil)[:12])
}

func isHTTPToken(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || bytes.IndexByte([]byte("!#$%&'*+-.^_`|~"), c) >= 0) {
			return false
		}
	}
	return true
}

// HARHeader is one HTTP header name/value pair in HAR format.
type HARHeader = harNameVal

func parseStoredResponseHead(raw string) (httpVersion, statusText string, headers []HARHeader) {
	headers = []HARHeader{}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	if len(lines) == 0 {
		return "", "", headers
	}
	first := strings.TrimSpace(lines[0])
	if parts := strings.SplitN(first, " ", 3); len(parts) >= 2 && strings.HasPrefix(strings.ToUpper(parts[0]), "HTTP") {
		if strings.HasPrefix(strings.ToUpper(parts[0]), "HTTP/") {
			httpVersion = strings.TrimSpace(parts[0])
		}
		if len(parts) == 3 {
			statusText = strings.TrimSpace(parts[2])
		}
	}
	headers = appendParsedHeaders(headers, lines[1:])
	return httpVersion, statusText, headers
}

func appendParsedHeaders(dst []HARHeader, lines []string) []HARHeader {
	for _, line := range lines {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		name := strings.TrimSpace(line[:colon])
		if name == "" || !httpguts.ValidHeaderFieldName(name) {
			continue
		}
		val := strings.TrimSpace(line[colon+1:])
		dst = append(dst, HARHeader{Name: name, Value: val})
	}
	return dst
}

func contentEncodingHeader(headers []HARHeader) string {
	var values []string
	for _, h := range headers {
		if strings.EqualFold(strings.TrimSpace(h.Name), "Content-Encoding") {
			values = append(values, h.Value)
		}
	}
	return strings.Join(values, ", ")
}

func redactURLUserinfo(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if u, err := url.Parse(s); err == nil {
		if u.User == nil {
			return s
		}
		u.User = nil
		return u.String()
	}
	schemeEnd := strings.Index(s, "://")
	if schemeEnd < 0 {
		return s
	}
	rest := s[schemeEnd+3:]
	authEnd := strings.IndexAny(rest, "/?#")
	auth := rest
	tail := ""
	if authEnd >= 0 {
		auth = rest[:authEnd]
		tail = rest[authEnd:]
	}
	if at := strings.LastIndexByte(auth, '@'); at >= 0 {
		return s[:schemeEnd+3] + auth[at+1:] + tail
	}
	if at := strings.IndexByte(rest, '@'); at >= 0 {
		prefix := rest[:at]
		if colon := strings.IndexByte(prefix, ':'); colon >= 0 &&
			!strings.ContainsAny(prefix[:colon], "/?#[") &&
			!isPortColon(prefix[colon+1:]) {
			return s[:schemeEnd+3] + stripUserinfo(rest[at+1:])
		}
	}
	return s
}

func stripUserinfo(rest string) string {
	for {
		end := strings.IndexAny(rest, "/?#")
		auth := rest
		tail := ""
		if end >= 0 {
			auth, tail = rest[:end], rest[end:]
		}
		at := strings.LastIndexByte(auth, '@')
		if at < 0 {
			return rest
		}
		rest = auth[at+1:] + tail
	}
}

func isPortColon(rest string) bool {
	end := strings.IndexAny(rest, "/?#@")
	if end >= 0 {
		rest = rest[:end]
	}
	if rest == "" {
		return false
	}
	for i := 0; i < len(rest); i++ {
		if rest[i] < '0' || rest[i] > '9' {
			return false
		}
	}
	return true
}
