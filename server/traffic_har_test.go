package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/traffic"
)

func TestTrafficHARHandlersImportAndExport(t *testing.T) {
	t.Parallel()
	tr, err := traffic.Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })

	s := &Server{m: &Manager{traffic: tr}}
	har := `{"log":{"version":"1.2","entries":[{"startedDateTime":"2026-12-09T11:00:00Z","request":{"method":"GET","url":"https://api.example.com/v1/profile","httpVersion":"HTTP/1.1","headers":[{"name":"Authorization","value":"Bearer tok"}]},"response":{"status":200,"headers":[{"name":"Content-Type","value":"application/json"}],"content":{"size":15,"mimeType":"application/json","text":"{\"user\":\"bob\"}"}}}]}}`

	w := httptest.NewRecorder()
	s.importTrafficHAR(w, httptest.NewRequest(http.MethodPost, "/api/traffic/import/har", strings.NewReader(har)))
	if w.Code != http.StatusOK {
		t.Fatalf("import status=%d body=%s", w.Code, w.Body.String())
	}
	var imp traffic.HARImportResult
	if err := json.Unmarshal(w.Body.Bytes(), &imp); err != nil || imp.Imported != 1 {
		t.Fatalf("unexpected import response: %s (%v)", w.Body.String(), err)
	}

	w2 := httptest.NewRecorder()
	s.exportTrafficHAR(w2, httptest.NewRequest(http.MethodGet, "/api/traffic/export/har?host=api.example.com", nil))
	if w2.Code != http.StatusOK {
		t.Fatalf("export status=%d body=%s", w2.Code, w2.Body.String())
	}
	if w2.Header().Get("X-ARTEX-HAR-Exported") != "1" {
		t.Fatalf("X-ARTEX-HAR-Exported=%q, want 1", w2.Header().Get("X-ARTEX-HAR-Exported"))
	}
	if !strings.Contains(w2.Body.String(), "https://api.example.com/v1/profile") {
		t.Fatalf("exported HAR missing imported URL: %s", w2.Body.String())
	}

	// Alert 4 regression: task_id with nil asset store fails closed (503) instead of exporting global traffic.
	w3 := httptest.NewRecorder()
	s.exportTrafficHAR(w3, httptest.NewRequest(http.MethodGet, "/api/traffic/export/har?task_id=42", nil))
	if w3.Code != http.StatusServiceUnavailable {
		t.Fatalf("task_id without asset store expected 503, got %d body=%s", w3.Code, w3.Body.String())
	}
	if strings.Contains(w3.Body.String(), "api.example.com") {
		t.Fatalf("task_id query leaked global traffic: %s", w3.Body.String())
	}
}
