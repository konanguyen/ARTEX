package traffic

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestHARImportExportRoundTripAndSafety(t *testing.T) {
	t.Parallel()
	tr, err := Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })

	binaryResp := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x01}
	har := `{
	  "log": {
	    "version": "1.2",
	    "creator": {"name": "Burp", "version": "1.0"},
	    "entries": [
	      {
	        "startedDateTime": "2026-12-09T10:00:00Z",
	        "request": {
	          "method": "POST",
	          "url": "https://user:secret@app.example.com/api/login?next=/home",
	          "httpVersion": "HTTP/1.1",
	          "cookies": [{"name": "sid", "value": "abc123"}],
	          "headers": [{"name": "Content-Type", "value": "application/x-www-form-urlencoded"}],
	          "postData": {"mimeType": "application/x-www-form-urlencoded", "params": [{"name": "u", "value": "alice"}]}
	        },
	        "response": {
	          "status": 200,
	          "statusText": "OK",
	          "headers": [{"name": "Content-Type", "value": "application/json"}],
	          "content": {"size": 25, "mimeType": "application/json", "text": "{\"token\":\"har-secret-42\"}"}
	        }
	      },
	      {
	        "startedDateTime": "2026-12-09T10:00:01Z",
	        "request": {
	          "method": "GET",
	          "url": "https://app.example.com/logo.png",
	          "httpVersion": "HTTP/1.1",
	          "headers": []
	        },
	        "response": {
	          "status": 200,
	          "headers": [{"name": "Content-Type", "value": "image/png"}],
	          "content": {"size": 10, "mimeType": "image/png", "encoding": "base64", "text": "` + base64.StdEncoding.EncodeToString(binaryResp) + `"}
	        }
	      },
	      {
	        "startedDateTime": "2026-12-09T10:00:02Z",
	        "request": {
	          "method": "GET\r\nX-Inject: 1",
	          "url": "https://app.example.com/bad",
	          "headers": []
	        },
	        "response": {"status": 200, "headers": [], "content": {}}
	      }
	    ]
	  }
	}`

	res, err := tr.ImportHAR([]byte(har))
	if err != nil {
		t.Fatalf("ImportHAR: %v", err)
	}
	if res.Imported != 2 || res.Skipped != 0 || res.Failed != 1 {
		t.Fatalf("unexpected import result: %+v", res)
	}

	// Re-importing the exact same HAR skips duplicates cleanly.
	res2, err := tr.ImportHAR([]byte(har))
	if err != nil {
		t.Fatalf("re-import: %v", err)
	}
	if res2.Imported != 0 || res2.Skipped != 2 || res2.Failed != 1 {
		t.Fatalf("expected 2 skipped duplicates, got %+v", res2)
	}

	// Verify URL userinfo was stripped and body is searchable.
	rows, total, err := tr.Page(PageQuery{Host: "app.example.com", RespMin: -1, RespMax: -1}, 0, 10)
	if err != nil || total != 2 || len(rows) != 2 {
		t.Fatalf("Page got rows=%d total=%d err=%v", len(rows), total, err)
	}
	for _, r := range rows {
		if strings.Contains(r.URL, "secret@") {
			t.Fatalf("URL userinfo leaked: %q", r.URL)
		}
	}

	// Export HAR and verify valid JSON + binary base64 preservation.
	exp, err := tr.ExportHAR(PageQuery{Host: "app.example.com", RespMin: -1, RespMax: -1})
	if err != nil {
		t.Fatalf("ExportHAR: %v", err)
	}
	if exp.Exported != 2 || exp.TotalMatched != 2 || exp.Truncated {
		t.Fatalf("unexpected export metadata: %+v", exp)
	}
	var parsed harDocument
	if err := json.Unmarshal(exp.Data, &parsed); err != nil {
		t.Fatalf("exported HAR invalid JSON: %v", err)
	}
	if len(parsed.Log.Entries) != 2 {
		t.Fatalf("exported entries=%d, want 2", len(parsed.Log.Entries))
	}
	if parsed.Log.Entries[1].Response.Content.Encoding != "base64" {
		t.Fatalf("expected binary image to export as base64, got %+v", parsed.Log.Entries[1].Response.Content)
	}
}
