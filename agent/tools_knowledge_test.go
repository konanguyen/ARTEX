package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/intercept"
)

func TestKnowledgeLookupRunExactID(t *testing.T) {
	res, err := knowledgeLookupRun(t.Context(), json.RawMessage(`{"source":"attack","query":"T1190"}`))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", res.Flatten())
	}
	out := res.Flatten()
	for _, want := range []string{`"T1190"`, "Exploit Public-Facing Application", "attack.mitre.org"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q: %s", want, out)
		}
	}
}

func TestKnowledgeLookupRunKeyword(t *testing.T) {
	res, err := knowledgeLookupRun(t.Context(), json.RawMessage(`{"source":"wstg","query":"default credentials","limit":3}`))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", res.Flatten())
	}
	if !strings.Contains(res.Flatten(), "WSTG-ATHN-01") {
		t.Errorf("output does not contain WSTG-ATHN-01: %s", res.Flatten())
	}
}

func TestKnowledgeLookupRunLimitIsClamped(t *testing.T) {
	res, err := knowledgeLookupRun(t.Context(), json.RawMessage(`{"source":"cwe","query":"data","limit":100}`))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", res.Flatten())
	}
	var out struct {
		Matches []map[string]any `json:"matches"`
		Total   int              `json:"total"`
	}
	if err := json.Unmarshal([]byte(res.Flatten()), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.Matches) > 20 {
		t.Fatalf("matches = %d, want at most 20", len(out.Matches))
	}
	if out.Total <= len(out.Matches) {
		t.Fatalf("total = %d, matches = %d", out.Total, len(out.Matches))
	}
}

func TestKnowledgeLookupRunErrors(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"unknown source", `{"source":"nope","query":"x"}`, "unknown knowledge source"},
		{"empty query", `{"source":"attack","query":"  "}`, "query is required"},
		{"invalid json", `{`, "invalid input"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := knowledgeLookupRun(t.Context(), json.RawMessage(c.in))
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if !res.IsError || !strings.Contains(res.Flatten(), c.want) {
				t.Fatalf("result = %q (isError=%v), want error containing %q", res.Flatten(), res.IsError, c.want)
			}
		})
	}
}

func TestKnowledgeLookupToolIsReadOnly(t *testing.T) {
	tool := (&ToolSet{}).knowledgeLookup()
	if tool.Name() != "knowledge_lookup" {
		t.Fatalf("name = %q", tool.Name())
	}
	if !tool.IsReadOnly(nil) {
		t.Fatal("tool is not read-only")
	}
}

const lookupRecord = `{"dataType":"CVE_RECORD","cveMetadata":{"cveId":"CVE-2025-23296","state":"PUBLISHED"},"containers":{"adp":[{"title":"CISA ADP Vulnrichment"}]}}`

func TestNormalizeCVELookupID(t *testing.T) {
	for _, tc := range []struct {
		input, id, path string
	}{
		{" cve-2025-23296 ", "CVE-2025-23296", "2025/23xxx/CVE-2025-23296.json"},
		{"CVE-2025-0938", "CVE-2025-0938", "2025/0xxx/CVE-2025-0938.json"},
	} {
		id, path, err := normalizeCVELookupID(tc.input)
		if err != nil || id != tc.id || path != tc.path {
			t.Fatalf("normalizeCVELookupID(%q) = %q, %q, %v", tc.input, id, path, err)
		}
	}
	for _, input := range []string{"", "CVE-2025-12", "CVE-2025-0000", "CVE-2025-00023296", "CVE-1998-1234", "https://example.test/CVE-2025-1234"} {
		if _, _, err := normalizeCVELookupID(input); err == nil {
			t.Errorf("normalizeCVELookupID(%q) unexpectedly succeeded", input)
		}
	}
}

func TestCVELookupDoesNotFollowRedirects(t *testing.T) {
	var redirected atomic.Bool
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirected.Store(true)
		_, _ = w.Write([]byte(lookupRecord))
	}))
	defer destination.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", destination.URL)
		w.WriteHeader(http.StatusFound)
	}))
	defer origin.Close()

	client := newCVELookupClient(nil, origin.URL, 1024, time.Minute)
	if _, err := client.lookup(context.Background(), "CVE-2025-23296"); err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("lookup() error = %v, want rejected redirect", err)
	}
	if redirected.Load() {
		t.Fatal("CVE lookup followed a redirect to another destination")
	}
}

func TestCVELookupFetchesOnlyRequestedRecordAndCaches(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/2025/23xxx/CVE-2025-23296.json" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(lookupRecord))
	}))
	defer server.Close()
	client := newCVELookupClient(server.Client(), server.URL, 1024, time.Minute)

	for i := 0; i < 2; i++ {
		got, err := client.lookup(context.Background(), "cve-2025-23296")
		if err != nil || got != lookupRecord {
			t.Fatalf("lookup() = %q, %v", got, err)
		}
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("upstream requests = %d, want cached second lookup", got)
	}
}

func TestCVELookupNotFoundOfflineAndByteCap(t *testing.T) {
	for _, tc := range []struct {
		name       string
		handler    http.HandlerFunc
		maxBytes   int64
		wantSubstr string
	}{
		{"not found", func(w http.ResponseWriter, _ *http.Request) { http.NotFound(w, nil) }, 1024, "was not found in CISA Vulnrichment"},
		{"oversized", func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, lookupRecord) }, 12, "exceeded the 12 byte limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(tc.handler)
			defer server.Close()
			client := newCVELookupClient(server.Client(), server.URL, tc.maxBytes, time.Minute)
			if _, err := client.lookup(context.Background(), "CVE-2025-23296"); err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("lookup() error = %v, want %q", err, tc.wantSubstr)
			}
		})
	}

	offline := newCVELookupClient(&http.Client{Timeout: 100 * time.Millisecond}, "http://127.0.0.1:1", 1024, time.Minute)
	if _, err := offline.lookup(context.Background(), "CVE-2025-23296"); err == nil || !strings.Contains(err.Error(), "offline or upstream error") {
		t.Fatalf("offline lookup() error = %v", err)
	}
}

func TestCVELookupHonorsTaskTargetPolicyBeforeFetching(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(lookupRecord))
	}))
	defer server.Close()
	client := newCVELookupClient(server.Client(), server.URL, 1024, time.Minute)
	ctx := intercept.WithTargetScope(context.Background(), intercept.TargetScope{Enabled: func() bool { return true }})
	if _, err := client.lookup(ctx, "CVE-2025-23296"); err == nil || !strings.Contains(err.Error(), "task target policy") {
		t.Fatalf("lookup() error = %v, want task target policy refusal", err)
	}
	if requests.Load() != 0 {
		t.Fatal("CVE record was fetched before the task target policy allowed the origin")
	}
}

func TestCVELookupRechecksTargetPolicyBeforeReturningWarmCache(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(lookupRecord))
	}))
	defer server.Close()
	client := newCVELookupClient(server.Client(), server.URL, 1024, time.Minute)
	if _, err := client.lookup(context.Background(), "CVE-2025-23296"); err != nil {
		t.Fatalf("initial lookup() error = %v", err)
	}
	ctx := intercept.WithTargetScope(context.Background(), intercept.TargetScope{Enabled: func() bool { return true }})
	if _, err := client.lookup(ctx, "CVE-2025-23296"); err == nil || !strings.Contains(err.Error(), "task target policy") {
		t.Fatalf("warm-cache lookup() error = %v, want task target policy refusal", err)
	}
	if requests.Load() != 1 {
		t.Fatalf("upstream requests = %d, want only initial allowed fetch", requests.Load())
	}
}

func TestCVELookupUsesConfiguredEgressProxy(t *testing.T) {
	var proxyRequests atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyRequests.Add(1)
		if r.Method != http.MethodConnect || r.Host != "raw.githubusercontent.com:443" {
			t.Errorf("proxy request = %s %s, want CONNECT to fixed CVE origin", r.Method, r.Host)
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	client := newCVELookupClient(nil, cveLookupBaseURL, 1024, time.Minute)
	if _, err := client.lookupVia(context.Background(), "CVE-2025-23296", proxy.URL, ""); err == nil {
		t.Fatal("lookupVia() unexpectedly succeeded through a proxy that returned 502")
	}
	if proxyRequests.Load() != 1 {
		t.Fatalf("configured proxy requests = %d, want 1", proxyRequests.Load())
	}
}

func TestCVELookupToolFramesUntrustedRecord(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(lookupRecord)) }))
	defer server.Close()
	client := newCVELookupClient(server.Client(), server.URL, 1024, time.Minute)
	tool := cveLookupTool(client)
	result, err := tool.Call(context.Background(), json.RawMessage(`{"cve_id":"CVE-2025-23296"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	text := result.Flatten()
	if !strings.Contains(text, "field=cve_lookup") || !strings.Contains(text, lookupRecord) || !strings.Contains(text, "[[END_ARTEX_DATA nonce=") {
		t.Fatalf("CVE data is not fully framed: %q", text)
	}
}

func TestCVELookupToolKeepsEnvelopeWhenRecordIsLarge(t *testing.T) {
	largeRecord := `{"cveMetadata":{"cveId":"CVE-2025-23296"},"description":"` + strings.Repeat("x", cveLookupMaxToolRecordBytes+1) + `"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(largeRecord)) }))
	defer server.Close()
	client := newCVELookupClient(server.Client(), server.URL, int64(len(largeRecord)+1), time.Minute)
	result, err := cveLookupTool(client).Call(context.Background(), json.RawMessage(`{"cve_id":"CVE-2025-23296"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	text := result.Flatten()
	if !strings.Contains(text, `"record_included":false`) || !strings.Contains(text, "[[END_ARTEX_DATA nonce=") {
		t.Fatalf("large-result envelope was lost: %q", text)
	}
}

func TestCVELookupToolCapsRenderedEnvelopeAfterNeutralization(t *testing.T) {
	record := `{"cveMetadata":{"cveId":"CVE-2025-23296"},"description":"` + strings.Repeat("ARTEX_DATA ", 1300) + `"}`
	if len(record) >= cveLookupMaxToolRecordBytes {
		t.Fatalf("fixture raw record is too large: %d bytes", len(record))
	}
	text := cveLookupResult(dataEnvelope{nonce: "fixed"}, "CVE-2025-23296", record).Flatten()
	if !strings.Contains(text, `"record_included":false`) || !strings.Contains(text, "[[END_ARTEX_DATA nonce=fixed]]") {
		t.Fatalf("rendered-result cap lost the complete envelope: %q", text)
	}
}

func TestCVELookupToolIsReadOnly(t *testing.T) {
	tool := (&ToolSet{}).cveLookup()
	if tool.Name() != "cve_lookup" {
		t.Fatalf("name = %q", tool.Name())
	}
	if !tool.IsReadOnly(nil) {
		t.Fatal("tool is not read-only")
	}
}
