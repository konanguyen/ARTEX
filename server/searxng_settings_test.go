package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/artex/agent"
)

// The SearXNG backend is configured with one plain setting, its base URL. The
// search tool must stay off until a usable URL is saved, a bad URL must be
// refused, and the test button must reach the instance the form names.
func TestSearxngSettingsRoundTrip(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	defer m.Close()
	for _, key := range []string{settingWebSearchOn, settingWebSearchBackend, settingSearxngURL} {
		old, set, _ := m.pg.GetSetting(key)
		defer func() {
			if set {
				_ = m.pg.SetSetting(key, old)
			} else {
				_, _ = m.pg.Exec("DELETE FROM settings WHERE key=$1", key)
			}
		}()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := New(ctx, m, t.TempDir(), t.TempDir(), t.TempDir())

	var hits atomic.Int32
	instance := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" || r.URL.Query().Get("format") != "json" || r.URL.Query().Get("q") == "" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"url":"https://example.com/1","title":"one","content":"a"},{"url":"https://example.org/2","title":"two","content":"b"}]}`))
	}))
	defer instance.Close()

	put := func(body string) (int, map[string]any) {
		t.Helper()
		rec := httptest.NewRecorder()
		s.putSettings(rec, httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(body)))
		var payload map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &payload)
		return rec.Code, payload
	}
	test := func(body string) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		s.testWebSearch(rec, httptest.NewRequest(http.MethodPost, "/api/settings/web-search/test", strings.NewReader(body)))
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("test endpoint status=%d body=%s", rec.Code, rec.Body.String())
		}
		return payload
	}

	// Selected with no URL: saved, but no agent gets the tool.
	if code, _ := put(`{"web_search_enabled":true,"web_search_backend":"searxng","searxng_url":""}`); code != http.StatusOK {
		t.Fatalf("PUT backend status=%d", code)
	}
	if o := m.WebSearchOpts(); o.Enabled || o.Backend != agent.SearxngBackend {
		t.Fatalf("with no URL the options are %+v, want the backend selected and the tool off", o)
	}
	if got := test(`{"web_search_backend":"searxng"}`); got["ok"] != false || !strings.Contains(got["error"].(string), "URL is required") {
		t.Fatalf("test with no URL = %v", got)
	}

	// A URL that is not a plain http(s) base URL is refused and nothing is stored.
	for _, bad := range []string{"127.0.0.1:8888", "ftp://search.example.com", "http://user:secret@search.example.com", "http://search.example.com/?q=x"} {
		body, _ := json.Marshal(map[string]string{"searxng_url": bad})
		if code, _ := put(string(body)); code != http.StatusBadRequest {
			t.Errorf("PUT searxng_url=%q status=%d, want 400", bad, code)
		}
		if got := m.SearxngURL(); got != "" {
			t.Fatalf("searxng_url=%q was stored as %q", bad, got)
		}
	}

	// A pasted search endpoint is stored as the base URL and returned as saved.
	body, _ := json.Marshal(map[string]string{"searxng_url": instance.URL + "/search/"})
	code, payload := put(string(body))
	if code != http.StatusOK || payload["searxng_url"] != instance.URL {
		t.Fatalf("PUT status=%d searxng_url=%v, want %q", code, payload["searxng_url"], instance.URL)
	}
	if o := m.WebSearchOpts(); !o.Enabled || o.Backend != agent.SearxngBackend || o.SearxngURL != instance.URL {
		t.Fatalf("options = %+v, want the tool on with the saved URL", o)
	}

	// Another backend does not carry the URL into its options.
	if code, _ := put(`{"web_search_backend":"ddgs"}`); code != http.StatusOK {
		t.Fatalf("PUT ddgs status=%d", code)
	}
	if o := m.WebSearchOpts(); !o.Enabled || o.Backend != "ddgs" || o.SearxngURL != "" {
		t.Fatalf("ddgs options = %+v", o)
	}
	if code, payload := put(`{"web_search_backend":"searxng"}`); code != http.StatusOK || payload["searxng_url"] != instance.URL {
		t.Fatalf("switching back lost the URL: status=%d payload url=%v", code, payload["searxng_url"])
	}

	// The test button uses the saved URL, or the one in the form when it holds one.
	if got := test(`{"web_search_backend":"searxng"}`); got["ok"] != true || got["count"] != float64(2) || got["backend"] != "searxng" {
		t.Fatalf("test with the saved URL = %v", got)
	}
	if hits.Load() != 1 {
		t.Fatalf("the instance saw %d searches, want 1", hits.Load())
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()
	form, _ := json.Marshal(map[string]string{"web_search_backend": "searxng", "searxng_url": closedURL})
	if got := test(string(form)); got["ok"] != false {
		t.Fatalf("test with an unreachable URL in the form = %v", got)
	}
	if hits.Load() != 1 {
		t.Fatalf("the form's URL was not the one tested: the saved instance saw %d searches", hits.Load())
	}

	// Clearing the URL turns the tool off again.
	if code, payload := put(`{"searxng_url":""}`); code != http.StatusOK || payload["searxng_url"] != "" {
		t.Fatalf("clear status=%d searxng_url=%v", code, payload["searxng_url"])
	}
	if o := m.WebSearchOpts(); o.Enabled {
		t.Fatalf("after clearing the URL the options are %+v", o)
	}
}
