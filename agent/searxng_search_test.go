package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

func TestNormalizeSearxngURL(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"", "", true},
		{"   ", "", true},
		{"http://127.0.0.1:8888", "http://127.0.0.1:8888", true},
		{" http://127.0.0.1:8888/ ", "http://127.0.0.1:8888", true},
		{"HTTP://searxng:8080", "http://searxng:8080", true},
		{"http://[::1]:8888/", "http://[::1]:8888", true},
		{"https://search.example.com/searxng/", "https://search.example.com/searxng", true},
		{"http://10.0.0.5:8888/search", "http://10.0.0.5:8888", true},
		{"https://search.example.com/searxng/search/", "https://search.example.com/searxng", true},
		{"http://search.example.com/research", "http://search.example.com/research", true},
		{"127.0.0.1:8888", "", false},
		{"searxng", "", false},
		{"ftp://search.example.com", "", false},
		{"file:///etc/passwd", "", false},
		{"http://", "", false},
		{"http://user:secret@search.example.com", "", false},
		{"http://user@search.example.com", "", false},
		{"http://search.example.com/?q=x", "", false},
		{"http://search.example.com/search?format=json", "", false},
		{"http://search.example.com/#top", "", false},
	} {
		got, err := NormalizeSearxngURL(tc.in)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("NormalizeSearxngURL(%q) = %q, %v; want %q, ok=%v", tc.in, got, err, tc.want, tc.ok)
		}
	}
}

// searxngStub serves body with status on every request and records the last one.
func searxngStub(t *testing.T, status int, body string, last **http.Request) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if last != nil {
			*last = r.Clone(context.Background())
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func searxngCall(t *testing.T, base, input string) actool.Result {
	t.Helper()
	res, err := searxngSearchTool(base, newSearxngHTTPClient()).Call(context.Background(), []byte(input), nil)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestSearxngToolRequestAndResultShape(t *testing.T) {
	long := strings.Repeat("word ", 300)
	body := `{"query":"apache struts","results":[
		{"url":"https://example.com/a","title":"  First   result ","content":"line one\n\tline two","engine":"duckduckgo"},
		{"url":"https://example.com/a","title":"Duplicate","content":"same link"},
		{"url":"magnet:?xt=urn:btih:abc","title":"Not a web link","content":""},
		{"url":"","title":"No link","content":""},
		{"url":"http://example.org/b","title":"Second","content":"` + long + `"},
		{"url":"https://example.com/c","title":"Third","content":"three"}
	],"unresponsive_engines":[["google","timeout"]]}`
	var last *http.Request
	srv := searxngStub(t, http.StatusOK, body, &last)

	res := searxngCall(t, srv.URL+"/searxng", `{"query":"  apache struts  ","limit":2}`)
	if res.IsError {
		t.Fatalf("tool error: %s", res.Flatten())
	}
	if last == nil || last.Method != http.MethodGet || last.URL.Path != "/searxng/search" {
		t.Fatalf("request = %+v", last)
	}
	if q := last.URL.Query(); q.Get("q") != "apache struts" || q.Get("format") != "json" || len(q) != 2 {
		t.Errorf("query = %v", last.URL.Query())
	}
	if ua := last.Header.Get("User-Agent"); ua == "" || strings.Contains(strings.ToLower(ua), "go-http-client") {
		t.Errorf("User-Agent = %q, want the unified request identity", ua)
	}
	if got := last.Header.Get("Accept"); got != "application/json" {
		t.Errorf("Accept = %q", got)
	}

	var out struct {
		Backend string                `json:"backend"`
		Query   string                `json:"query"`
		Results []actool.SearchResult `json:"results"`
	}
	if err := json.Unmarshal([]byte(res.Flatten()), &out); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, res.Flatten())
	}
	if out.Backend != "searxng" || out.Query != "apache struts" || len(out.Results) != 2 {
		t.Fatalf("output = %+v", out)
	}
	first, second := out.Results[0], out.Results[1]
	if first.URL != "https://example.com/a" || first.Title != "First result" || first.Description != "line one line two" || first.Position != 1 {
		t.Errorf("first = %+v", first)
	}
	if second.URL != "http://example.org/b" || second.Position != 2 {
		t.Errorf("second = %+v, want the next distinct web link", second)
	}
	if n := len([]rune(second.Description)); n > searxngSnippetRunes+3 {
		t.Errorf("description is %d runes, want at most %d", n, searxngSnippetRunes+3)
	}
}

func TestSearxngToolDefaultsAndBounds(t *testing.T) {
	var items []string
	for i := 0; i < 40; i++ {
		items = append(items, `{"url":"https://example.com/`+strings.Repeat("x", i+1)+`","title":"t","content":"c"}`)
	}
	srv := searxngStub(t, http.StatusOK, `{"results":[`+strings.Join(items, ",")+`]}`, nil)
	count := func(input string) int {
		t.Helper()
		res := searxngCall(t, srv.URL, input)
		if res.IsError {
			t.Fatalf("%s: %s", input, res.Flatten())
		}
		var out struct {
			Results []json.RawMessage `json:"results"`
		}
		if err := json.Unmarshal([]byte(res.Flatten()), &out); err != nil {
			t.Fatal(err)
		}
		return len(out.Results)
	}
	if got := count(`{"query":"x"}`); got != searxngDefaultLimit {
		t.Errorf("default limit gave %d results", got)
	}
	if got := count(`{"query":"x","limit":500}`); got != searxngMaxLimit {
		t.Errorf("limit 500 gave %d results, want %d", got, searxngMaxLimit)
	}
	if res := searxngCall(t, srv.URL, `{"query":"   "}`); !res.IsError {
		t.Error("an empty query was accepted")
	}
	if res := searxngCall(t, srv.URL, `not json`); !res.IsError {
		t.Error("invalid input was accepted")
	}
}

func TestSearxngToolEmptyResultIsNotAnError(t *testing.T) {
	srv := searxngStub(t, http.StatusOK, `{"results":[],"unresponsive_engines":[]}`, nil)
	res := searxngCall(t, srv.URL, `{"query":"nothing matches this"}`)
	if res.IsError || !strings.Contains(res.Flatten(), `"results": []`) {
		t.Fatalf("result = %s (error=%v), want an empty result list", res.Flatten(), res.IsError)
	}
}

func TestSearxngToolErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"json format disabled", http.StatusForbidden, "<html>403 Forbidden</html>", "search.formats"},
		{"rate limited", http.StatusTooManyRequests, "Too Many Requests", "rate limiter"},
		{"server error", http.StatusBadGateway, "<html>\n  bad   gateway\n</html>", "HTTP 502: <html> bad gateway </html>"},
		{"not json", http.StatusOK, "<html>a web page</html>", "did not return JSON"},
		{"engines down", http.StatusOK, `{"results":[],"unresponsive_engines":[["google","timeout"],["brave","HTTP error"],["bing"]]}`, "google (timeout), brave (HTTP error), bing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := searxngStub(t, tc.status, tc.body, nil)
			res := searxngCall(t, srv.URL, `{"query":"x"}`)
			if !res.IsError || !strings.Contains(res.Flatten(), tc.want) {
				t.Fatalf("result = %q (error=%v), want an error containing %q", res.Flatten(), res.IsError, tc.want)
			}
		})
	}
}

func TestSearxngToolDoesNotFollowRedirects(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		elsewhere.Add(1)
		_, _ = w.Write([]byte(`{"results":[{"url":"https://example.com/","title":"t","content":"c"}]}`))
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/search?format=json&q=x", http.StatusFound)
	}))
	defer srv.Close()

	res := searxngCall(t, srv.URL, `{"query":"x"}`)
	if !res.IsError || !strings.Contains(res.Flatten(), "redirect") {
		t.Fatalf("result = %q (error=%v), want a redirect error", res.Flatten(), res.IsError)
	}
	if n := elsewhere.Load(); n != 0 {
		t.Fatalf("the redirect target received %d requests", n)
	}
}

func TestSearxngClientGoesDirect(t *testing.T) {
	tr, ok := newSearxngHTTPClient().Transport.(*http.Transport)
	if !ok || tr.Proxy != nil {
		t.Fatalf("transport = %#v, want one with no proxy function", newSearxngHTTPClient().Transport)
	}
}

func TestSearxngToolsFollowTheBackendSetting(t *testing.T) {
	for _, opts := range []WebSearchOpts{
		{Enabled: false, Backend: SearxngBackend, SearxngURL: "http://127.0.0.1:8888"},
		{Enabled: true, Backend: "ddgs", SearxngURL: "http://127.0.0.1:8888"},
		{Enabled: true, Backend: SearxngBackend},
		{Enabled: true, Backend: SearxngBackend, SearxngURL: "127.0.0.1:8888"},
		{Enabled: true, Backend: SearxngBackend, SearxngURL: "http://user:secret@127.0.0.1:8888"},
	} {
		if got := searxngTools(opts); len(got) != 0 {
			t.Errorf("searxng tool present for %+v", opts)
		}
	}
	on := WebSearchOpts{Enabled: true, Backend: SearxngBackend, SearxngURL: "http://127.0.0.1:8888/"}
	tools := searchBackendTools(on)
	if len(tools) != 1 || tools[0].Name() != "web_search" {
		t.Fatalf("tools = %v, want one web_search tool", tools)
	}
	if sdkWebSearch(on) {
		t.Error("the SDK web_search is on next to the SearXNG one: two tools with one name")
	}
	if !tools[0].IsReadOnly(nil) || !tools[0].IsConcurrencySafe(nil) {
		t.Error("web_search via SearXNG is not marked read-only and concurrency-safe")
	}

	for backend, wantSDK := range map[string]bool{"ddgs": true, "brave-free": true, "tavily": true, "deepseek": false} {
		opts := WebSearchOpts{Enabled: true, Backend: backend, DeepSeekAPIKey: "key"}
		if got := sdkWebSearch(opts); got != wantSDK {
			t.Errorf("sdkWebSearch(%s) = %v", backend, got)
		}
		for _, tool := range searchBackendTools(opts) {
			if tool.Name() == "web_search" {
				t.Errorf("backend %s got the SearXNG web_search tool", backend)
			}
		}
	}
	if sdkWebSearch(WebSearchOpts{Enabled: false, Backend: "ddgs"}) {
		t.Error("the SDK web_search is on while web search is off")
	}
}

func TestSearxngSearchProbe(t *testing.T) {
	srv := searxngStub(t, http.StatusOK, `{"results":[{"url":"https://example.com/1","title":"a","content":"b"},{"url":"https://example.com/2","title":"c","content":"d"}]}`, nil)
	if n, err := SearxngSearchProbe(context.Background(), srv.URL+"/search", "test", 3); err != nil || n != 2 {
		t.Fatalf("probe = %d, %v", n, err)
	}
	if _, err := SearxngSearchProbe(context.Background(), "", "test", 3); err == nil {
		t.Error("probe with no URL succeeded")
	}
	if _, err := SearxngSearchProbe(context.Background(), "searxng:8080", "test", 3); err == nil {
		t.Error("probe with a URL that has no scheme succeeded")
	}
}
