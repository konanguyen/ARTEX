package server

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/intercept"
)

func TestInterceptExportHTTP(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("ARTEX_PG_DSN"))
	if dsn == "" {
		t.Skip("ARTEX_PG_DSN not set")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	s := &Server{m: &Manager{pg: d, interceptor: intercept.New(d)}, jwtKey: []byte("approval-export-test-key")}
	h := s.Handler()
	token, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}
	const scope = "approval-http-export"
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM intercept_pending WHERE task_id=$1`, scope) })
	// More rows than any list page: an audit export must not be capped.
	for i := range 130 {
		status := "allowed"
		if i%2 == 0 {
			status = "denied"
		}
		if _, err := d.CreateDecidedIntercept(0, 0, scope, "test", "Bash", []byte(`{"command":"id"}`), status, "fixture",
			&db.InterceptAudit{ExecutionStatus: "not_executed", InputDigest: "digest",
				UserMessage: "private-message", Output: "private-output",
				Context: []db.InterceptContextEntry{{Text: "private-nested"}}}); err != nil {
			t.Fatal(err)
		}
	}
	do := func(query string, auth bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/intercept/export?task_id="+scope+query, nil)
		if auth {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := do("", false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("export without a session: %d", rec.Code)
	}
	for _, query := range []string{"&view=typo", "&view=summary&view=full", "&view=full&view=summary", "&view=", "&format=xml", "&status=nope", "&from=yesterday", "&to=2026-01-01", "&q=%00", "&q=" + strings.Repeat("a", 201)} {
		if rec := do(query, true); rec.Code != http.StatusBadRequest || rec.Header().Get("Content-Disposition") != "" {
			t.Fatalf("%s: %d %v", query, rec.Code, rec.Header())
		}
	}
	rec := do("", true)
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(rec.Body.String(), "\xEF\xBB\xBF"))).ReadAll()
	if err != nil || rec.Code != 200 || len(rows) != 131 || !strings.Contains(rec.Header().Get("Content-Disposition"), ".csv") {
		t.Fatalf("csv: code=%d rows=%d err=%v headers=%v", rec.Code, len(rows), err, rec.Header())
	}
	for _, format := range []string{"csv", "json"} {
		summary := do("&view=summary&format="+format+"&status=denied", true)
		if summary.Code != 200 || summary.Header().Get("X-Artex-Export") != "summary" || !strings.Contains(summary.Header().Get("Content-Disposition"), "approvals-summary-") {
			t.Fatalf("summary header mismatch: %d %v", summary.Code, summary.Header())
		}
		for _, private := range []string{"private-", "command", "Bash", "fixture", "digest", scope, "audit"} {
			if strings.Contains(summary.Body.String(), private) {
				t.Fatalf("%s exposed %q", format, private)
			}
		}
		if format == "json" {
			var summaries []map[string]any
			if err := json.Unmarshal(summary.Body.Bytes(), &summaries); err != nil || len(summaries) != 65 {
				t.Fatalf("bad summary JSON %v", err)
			}
			for _, row := range summaries {
				if len(row) != 6 || row["status"] != "denied" || row["decided_by"] != "unknown" {
					t.Fatalf("unexpected summary %v", row)
				}
				for _, key := range []string{"id", "created_at", "decided_at", "decision_source"} {
					if _, ok := row[key]; !ok {
						t.Fatalf("missing %s", key)
					}
				}
			}
		} else {
			records, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(summary.Body.String(), "\xEF\xBB\xBF"))).ReadAll()
			if err != nil || len(records) != 66 || len(records[0]) != 6 || records[1][5] != "unknown" {
				t.Fatalf("bad CSV summary rows=%d err=%v", len(records), err)
			}
		}
	}
	if got := do("&format=json&view=summary&q=no-such-match", true); got.Code != 200 || strings.TrimSpace(got.Body.String()) != "[]" {
		t.Fatal("invalid empty summary")
	}
	if full := do("&format=json&view=full", true); full.Code != 200 || !strings.Contains(full.Body.String(), "private-nested") {
		t.Fatal("explicit full view lost detail")
	}
	var details []db.InterceptDetail
	rec = do("&format=json&status=denied&q="+url.QueryEscape(`"command": "id"`), true)
	if err := json.Unmarshal(rec.Body.Bytes(), &details); err != nil || len(details) != 0 {
		t.Fatalf("JSON syntax is not searchable text: %d %v", len(details), err)
	}
	rec = do("&format=json&status=denied", true)
	if err := json.Unmarshal(rec.Body.Bytes(), &details); err != nil || len(details) != 65 || details[0].Audit == nil || details[0].Audit.InputDigest != "digest" {
		t.Fatalf("json: %d records, %v", len(details), err)
	}

	// Malformed private fields should never be parsed for a summary export.
	if _, err := d.Exec(`UPDATE intercept_pending SET audit='{"captured_at":"private-invalid-date"}'::jsonb WHERE task_id=$1`, scope); err != nil {
		t.Fatal(err)
	}
	if got := do("&view=summary&format=json", true); got.Code != 200 || strings.Contains(got.Body.String(), "private-invalid-date") {
		t.Fatalf("raw audit reached summary export, status %d", got.Code)
	}
	// A timestamp outside the driver's finite range fails before the first row.
	if _, err := d.Exec(`UPDATE intercept_pending SET created_at='infinity' WHERE task_id=$1`, scope); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"csv", "json"} {
		got := do("&view=summary&format="+format, true)
		if got.Code != 500 || got.Header().Get("Content-Disposition") != "" || got.Header().Get("X-Artex-Export") != "" || !strings.Contains(got.Body.String(), "Could not export the approval summary.") || strings.Contains(got.Body.String(), "infinity") {
			t.Fatalf("incorrect error contract %d headers=%v", got.Code, got.Header())
		}
	}
}
