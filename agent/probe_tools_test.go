package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/artex/intercept"
	"github.com/Autumn-27/artex/traffic"
	actool "github.com/Autumn-27/norma/tool"
	_ "modernc.org/sqlite"
)

var probeSleepRe = regexp.MustCompile(`SLEEP\((\d+)\)`)

type probeRun struct {
	tr *traffic.Traffic
	ts *ToolSet
}

func newProbeRun(t *testing.T) *probeRun {
	t.Helper()
	tr, err := traffic.Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	prev := TrafficProvider()
	SetTrafficProvider(func() *traffic.Traffic { return tr })
	t.Cleanup(func() {
		SetTrafficProvider(prev)
		_ = tr.Close()
	})
	return &probeRun{tr: tr, ts: &ToolSet{}}
}

func (r *probeRun) recordExchange(t *testing.T, id, method, rawURL string, reqHeaders http.Header, reqBody []byte, status int, respHeaders http.Header, respBody []byte) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	var reqHead strings.Builder
	fmt.Fprintf(&reqHead, "%s %s HTTP/1.1\nHost: %s\n", method, u.RequestURI(), u.Host)
	for k, vals := range reqHeaders {
		for _, v := range vals {
			fmt.Fprintf(&reqHead, "%s: %s\n", k, v)
		}
	}
	var respHead strings.Builder
	fmt.Fprintf(&respHead, "HTTP %d\n", status)
	for k, vals := range respHeaders {
		for _, v := range vals {
			fmt.Fprintf(&respHead, "%s: %s\n", k, v)
		}
	}
	ct := respHeaders.Get("Content-Type")
	tx, err := r.tr.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(
		`INSERT INTO exchanges(id, ts, host, method, url_template, url, status, content_type, req_len, resp_len) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		id, time.Now().Unix(), u.Hostname(), method, u.EscapedPath(), rawURL, status, ct, len(reqBody), len(respBody),
	)
	if err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	_, err = tx.Exec(
		`INSERT INTO exchange_bodies(id, req_head, req_body, resp_head, resp_body) VALUES (?,?,?,?,?)`,
		id, reqHead.String(), reqBody, respHead.String(), respBody,
	)
	if err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return id
}

func callProbeTool[Out any](t *testing.T, ctx context.Context, tool actool.CoreTool, in any) (Out, string, error) {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	res, err := tool.Call(ctx, raw, nil)
	if err != nil {
		var zero Out
		return zero, "", err
	}
	var sb strings.Builder
	for _, b := range res.Content {
		sb.WriteString(b.Text)
	}
	text := sb.String()
	if res.IsError {
		var zero Out
		return zero, text, fmt.Errorf("tool error: %s", text)
	}
	// Extract JSON inside the data envelope fence.
	start := strings.Index(text, "\n{")
	if start >= 0 {
		start++
	}
	end := strings.LastIndex(text, "}")
	if start < 0 || end <= start {
		var zero Out
		return zero, text, fmt.Errorf("no JSON object in output: %s", text)
	}
	var out Out
	if err := json.Unmarshal([]byte(text[start:end+1]), &out); err != nil {
		var zero Out
		return zero, text, fmt.Errorf("decode output: %w (%s)", err, text)
	}
	return out, text, nil
}

type probeShop struct {
	*probeRun
	srv  *httptest.Server
	mu   sync.Mutex
	n    int
	last []string
}

func newProbeShop(t *testing.T) *probeShop {
	t.Helper()
	db, err := sql.Open("sqlite", "file::memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE items(id INTEGER, cat TEXT, name TEXT);
		INSERT INTO items VALUES (1,'Gifts','Blue lamp'),(2,'Gifts','Red vase'),(3,'Books','Go in Depth')`); err != nil {
		t.Fatal(err)
	}
	s := &probeShop{probeRun: newProbeRun(t)}
	query := func(q string, args ...any) (string, error) {
		rows, err := db.Query(q, args...)
		if err != nil {
			return "", err
		}
		defer rows.Close()
		out := "<ul>"
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return "", err
			}
			out += "<li>" + name + "</li>"
		}
		return out + "</ul>", rows.Err()
	}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		v := r.URL.Query().Get("v")
		switch {
		case strings.Contains(r.Header.Get("Content-Type"), "json"):
			var in map[string]any
			_ = json.Unmarshal(raw, &in)
			v = fmt.Sprint(in["v"])
		case len(raw) > 0:
			r.Body = io.NopCloser(strings.NewReader(string(raw)))
			v = r.PostFormValue("v")
		case strings.HasPrefix(r.URL.Path, "/item/"):
			v = strings.TrimPrefix(r.URL.Path, "/item/")
		}
		s.mu.Lock()
		s.n++
		n := s.n
		s.last = append(s.last, v)
		s.mu.Unlock()
		show := func(page string, err error, status int, message string) {
			if err != nil {
				http.Error(w, message, status)
				return
			}
			fmt.Fprint(w, "<h1>Shop</h1>"+page)
		}
		switch path := r.URL.Path; {
		case path == "/text":
			page, err := query("SELECT name FROM items WHERE cat='" + v + "'")
			show(page, err, 500, fmt.Sprintf("SQLITE_ERROR: %v", err))
		case path == "/quiet":
			page, err := query("SELECT name FROM items WHERE cat='" + v + "'")
			show(page, err, 500, "something went wrong")
		case path == "/silent":
			page, err := query("SELECT name FROM items WHERE cat='" + v + "'")
			if err != nil {
				page = ""
			}
			show(page, nil, 0, "")
		case path == "/number" || strings.HasPrefix(path, "/item/"):
			page, err := query("SELECT name FROM items WHERE id=" + v)
			show(page, err, 500, fmt.Sprintf("SQLITE_ERROR: %v", err))
		case path == "/quietnumber":
			page, err := query("SELECT name FROM items WHERE id=" + v)
			show(page, err, 500, "something went wrong")
		case path == "/double":
			page, err := query(`SELECT name FROM items WHERE cat="` + v + `"`)
			show(page, err, 500, fmt.Sprintf("SQLITE_ERROR: %v", err))
		case path == "/safe":
			page, err := query("SELECT name FROM items WHERE cat=?", v)
			show("<p>You searched for "+v+"</p>"+page, err, 500, "x")
		case path == "/waf":
			if strings.ContainsAny(v, `'"`) {
				http.Error(w, "Forbidden", http.StatusForbidden)
				return
			}
			fmt.Fprint(w, "<h1>Shop</h1><p>ok</p>")
		case path == "/broken500":
			http.Error(w, "internal error", 500)
		case path == "/400repair":
			page, err := query("SELECT name FROM items WHERE cat='" + v + "'")
			if err != nil {
				http.Error(w, fmt.Sprintf("SQLITE_ERROR: %v", err), 500)
				return
			}
			if v != "Gifts" {
				http.Error(w, "bad syntax", 400)
				return
			}
			show(page, nil, 0, "")
		case path == "/ratelimit-after-2":
			if n >= 3 {
				http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
				return
			}
			fmt.Fprint(w, "<h1>Shop</h1><p>ok</p>")
		case path == "/session":
			if r.Header.Get("Cookie") != "sid=secret-cookie-123" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			page, err := query("SELECT name FROM items WHERE cat='" + v + "'")
			show(page, err, 500, fmt.Sprintf("SQLITE_ERROR: %v", err))
		case path == "/batch":
			switch v {
			case "Gifts":
				fmt.Fprintf(w, "<h1>Shop</h1><p>request=%d</p><p>You searched for %s</p><ul><li>Blue lamp</li></ul>", n, v)
			case "<script>":
				fmt.Fprintf(w, "<h1>Shop</h1><p>You searched for %s</p>", v)
			case "admin":
				fmt.Fprint(w, "<h1>Shop</h1><p>Admin panel unlocked</p>")
			case "slow":
				time.Sleep(1100 * time.Millisecond)
				fmt.Fprint(w, "<h1>Shop</h1><p>Done slowly</p>")
			default:
				fmt.Fprintf(w, "<h1>Shop</h1><p>request=%d</p><p>You searched for %s</p><ul><li>Blue lamp</li></ul>", n, v)
			}
		case path == "/sleep":
			if m := probeSleepRe.FindStringSubmatch(v); len(m) == 2 {
				sec, _ := strconv.Atoi(m[1])
				time.Sleep(time.Duration(sec) * 200 * time.Millisecond)
			}
			fmt.Fprint(w, "<h1>Shop</h1><p>ok</p>")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func TestVerifySQLi(t *testing.T) {
	s := newProbeShop(t)
	tool := s.ts.verifySQLiTool()
	ctx := context.Background()

	cases := []struct {
		name, path, method, body, param, in, wantVerdict, wantTech string
	}{
		{"error_based", "/text?v=Gifts", "GET", "", "v", "", "confirmed", "error_based"},
		{"quiet_evaluated", "/quiet?v=Gifts", "GET", "", "v", "", "likely", "evaluated_expression"},
		{"silent_evaluated", "/silent?v=Gifts", "GET", "", "v", "", "likely", "evaluated_expression"},
		{"number_eval", "/number?v=1", "GET", "", "v", "", "confirmed", "error_based"},
		{"quiet_number", "/quietnumber?v=1", "GET", "", "v", "", "likely", "evaluated_expression"},
		{"double_quote", "/double?v=Gifts", "GET", "", "v", "", "confirmed", "error_based"},
		{"path_segment", "/item/1", "GET", "", "1", "path", "confirmed", "error_based"},
		{"json_body", "/text", "POST", `{"v":"Gifts"}`, "v", "json", "confirmed", "error_based"},
		{"safe_echo", "/safe?v=Gifts", "GET", "", "v", "", "not_detected", ""},
		{"waf_filtered", "/waf?v=Gifts", "GET", "", "v", "", "filtered", ""},
		{"broken_500", "/broken500?v=Gifts", "GET", "", "v", "", "inconclusive", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := map[string]any{
				"request": map[string]any{
					"method": tc.method,
					"url":    s.srv.URL + tc.path,
					"body":   tc.body,
				},
				"param":           tc.param,
				"in":              tc.in,
				"allow_mutations": tc.method != "GET",
			}
			if tc.in == "json" {
				in["request"].(map[string]any)["headers"] = []map[string]string{{"name": "Content-Type", "value": "application/json"}}
			}
			out, _, err := callProbeTool[probeVerdict](t, ctx, tool, in)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if out.Verdict != tc.wantVerdict || out.Technique != tc.wantTech {
				t.Fatalf("got (%q, %q), want (%q, %q); reason=%s", out.Verdict, out.Technique, tc.wantVerdict, tc.wantTech, out.Reason)
			}
		})
	}
}

func TestVerifySQLiReusesRecordedSession(t *testing.T) {
	s := newProbeShop(t)
	exID := s.recordExchange(t, "ex-sess-1", "GET", s.srv.URL+"/session?v=Gifts",
		http.Header{"Cookie": {"sid=secret-cookie-123"}}, nil, 200, http.Header{}, []byte("<h1>Shop</h1>"))
	out, rawText, err := callProbeTool[probeVerdict](t, context.Background(), s.ts.verifySQLiTool(), map[string]any{
		"exchange_id": exID,
		"param":       "v",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Verdict != "confirmed" {
		t.Fatalf("got %q (%s), want confirmed", out.Verdict, out.Reason)
	}
	if strings.Contains(rawText, "secret-cookie-123") {
		t.Fatalf("output leaked cookie secret: %s", rawText)
	}
}

func TestVerifySQLiRejectsStatus400AsRepair(t *testing.T) {
	s := newProbeShop(t)
	out, _, err := callProbeTool[probeVerdict](t, context.Background(), s.ts.verifySQLiTool(), map[string]any{
		"request": map[string]any{"url": s.srv.URL + "/400repair?v=Gifts"},
		"param":   "v",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Verdict == "confirmed" {
		t.Fatalf("400 should not count as repair: %+v", out)
	}
}

func TestVerifySQLiStopsOnLazyBaselineRateLimit(t *testing.T) {
	s := newProbeShop(t)
	out, _, err := callProbeTool[probeVerdict](t, context.Background(), s.ts.verifySQLiTool(), map[string]any{
		"request": map[string]any{"url": s.srv.URL + "/ratelimit-after-2?v=Gifts"},
		"param":   "v",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Stopped != "rate_limit_or_bot_check" {
		t.Fatalf("got stopped=%q, want rate_limit_or_bot_check", out.Stopped)
	}
}

func TestVerifyTimingUnit(t *testing.T) {
	t.Run("confirmed", func(t *testing.T) {
		res := verifyTiming(2000, func(step string, delayMS int64) (int64, string) {
			return 50 + delayMS, ""
		})
		if res.verdict != "confirmed" {
			t.Fatalf("got %q (%s), want confirmed", res.verdict, res.reason)
		}
	})
	t.Run("not_delayed", func(t *testing.T) {
		res := verifyTiming(2000, func(step string, delayMS int64) (int64, string) {
			return 40, ""
		})
		if res.verdict != "not_delayed" {
			t.Fatalf("got %q (%s), want not_delayed", res.verdict, res.reason)
		}
	})
	t.Run("noisy_uneven_controls", func(t *testing.T) {
		var ctrl int
		res := verifyTiming(1000, func(step string, delayMS int64) (int64, string) {
			if delayMS > 0 {
				return 1200 + delayMS, ""
			}
			ctrl++
			if ctrl >= 3 && ctrl <= 10 {
				return 1500, ""
			}
			return 100, ""
		})
		if res.verdict != "noisy" {
			t.Fatalf("got %q (%s), want noisy", res.verdict, res.reason)
		}
	})
}

func TestVerifyTimingGainUsesControlsAround(t *testing.T) {
	controls := []int64{100, 100, 100, 900, 900}
	delayed := []int64{1100, 1100, 1100}
	if got := timingGain(controls, delayed, 0); got != 1000 {
		t.Fatalf("got %d, want 1000", got)
	}
}

func TestVerifyTimingDetectable(t *testing.T) {
	if got := timingDetectable([]int64{100, 100}); got != 0 {
		t.Fatalf("too few controls: got %d, want 0", got)
	}
	if got := timingDetectable([]int64{100, 105, 102, 104}); got != timingMinDetectable {
		t.Fatalf("quiet controls: got %d, want %d", got, timingMinDetectable)
	}
	if got := timingDetectable([]int64{100, 400, 100}); got != 600 {
		t.Fatalf("noisy controls: got %d, want 600", got)
	}
}

func TestBatchProbe(t *testing.T) {
	s := newProbeShop(t)
	out, _, err := callProbeTool[batchProbeOutput](t, context.Background(), s.ts.batchProbeTool(), map[string]any{
		"request": map[string]any{"url": s.srv.URL + "/batch?v=Gifts"},
		"param":   "v",
		"probes": []map[string]any{
			{"value": "Books"},
			{"value": "<script>"},
			{"value": "admin"},
			{"value": "slow"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(out.Same, 0) {
		t.Fatalf("expected probe 0 (echoed Books) in Same, got %+v", out)
	}
	var sawRaw, sawAdmin, sawSlow bool
	for _, row := range out.Different {
		if row.Probe == 1 && row.Reflected == "raw" {
			sawRaw = true
		}
		if row.Probe == 2 && strings.Contains(row.NewText, "Admin") {
			sawAdmin = true
		}
		if row.Probe == 3 && row.Slow {
			sawSlow = true
		}
	}
	if !sawRaw || !sawAdmin || !sawSlow {
		t.Fatalf("missing expected different rows: raw=%v admin=%v slow=%v rows=%+v", sawRaw, sawAdmin, sawSlow, out.Different)
	}
}

func TestBatchProbeRedactsLoginSecretFields(t *testing.T) {
	s := newProbeShop(t)
	out, rawText, err := callProbeTool[batchProbeOutput](t, context.Background(), s.ts.batchProbeTool(), map[string]any{
		"request": map[string]any{"url": s.srv.URL + "/batch?password=my-secret-pass"},
		"param":   "password",
		"probes": []map[string]any{
			{"value": "other-pass"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rawText, "my-secret-pass") || strings.Contains(rawText, "other-pass") {
		t.Fatalf("secret leaked in batch_probe output: %s", rawText)
	}
	_ = out
}

func TestProbeToolsRefuseBeforeSending(t *testing.T) {
	r := newProbeRun(t)
	tool := r.ts.verifySQLiTool()
	ctx := context.Background()

	// Mutation without allow_mutations
	if _, _, err := callProbeTool[probeVerdict](t, ctx, tool, map[string]any{
		"request": map[string]any{"method": "POST", "url": "http://127.0.0.1:1/login", "body": "v=1"},
		"param":   "v",
	}); err == nil {
		t.Fatal("expected refusal for POST without allow_mutations")
	}

	// Logout route
	if _, _, err := callProbeTool[probeVerdict](t, ctx, tool, map[string]any{
		"request": map[string]any{"url": "http://127.0.0.1:1/logout?v=1"},
		"param":   "v",
	}); err == nil {
		t.Fatal("expected refusal for logout route")
	}

	// Target gate block
	_ = intercept.GateRenderedURL(ctx, verifySQLiTool, "http://127.0.0.1:1/test")
}
