package traffic

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func seedIdentityExchange(t *testing.T, tr *Traffic, id, method, host, target string, status int, responseHeaders, responseBody string) {
	t.Helper()
	requestHead := method + " " + target + " HTTP/1.1\nHost: " + host + "\nAuthorization: Bearer secret-" + id + "\n"
	responseHead := "HTTP/1.1 " + strconv.Itoa(status) + " Status\n" + responseHeaders
	if _, err := tr.DB().Exec(`INSERT INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path)
VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		id, 1, host, method, target, "http://"+host+target, status, "application/json", len(requestHead), len(responseBody), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.DB().Exec(`INSERT INTO exchange_bodies(id,req_head,req_body,resp_head,resp_body)
VALUES(?,?,?,?,?)`,
		id, requestHead, []byte(nil), responseHead, []byte(responseBody)); err != nil {
		t.Fatal(err)
	}
}

func TestIdentityDiffToolRegistered(t *testing.T) {
	tool := (&Traffic{}).DiffIdentityTool()
	if tool.Name() != "diff_identity" {
		t.Fatalf("unexpected tool name: %q", tool.Name())
	}
	if tool.Description() == "" {
		t.Fatal("diff_identity has no description")
	}
	if !tool.IsReadOnly(nil) {
		t.Fatal("diff_identity must be read-only")
	}
	schema := tool.InputSchema()
	required, _ := schema["required"].([]any)
	if len(required) != 2 {
		t.Fatalf("unexpected required fields: %#v", schema["required"])
	}
}

func TestIdentityDiffCandidateBOLA(t *testing.T) {
	tr, err := Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()

	seedIdentityExchange(t, tr, "1-0001", "GET", "app.example", "/api/users/7", 200,
		"Content-Type: application/json\n", `{"id":7,"email":"alice@example.test"}`)
	seedIdentityExchange(t, tr, "1-0002", "GET", "app.example", "/api/users/7", 200,
		"Content-Type: application/json\n", `{"id":7,"email":"bob@example.test"}`)

	tool := tr.DiffIdentityTool()
	result, err := tool.Call(context.Background(), json.RawMessage(`{"baseline_id":"1-0001","comparison_id":"1-0002","note":"user A vs user B"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("tool returned an error: %s", result.Flatten())
	}
	text := result.Flatten()
	if !strings.Contains(text, `"verdict":"candidate_bola"`) {
		t.Fatalf("unexpected result: %s", text)
	}
	if !strings.Contains(text, `"analyst note: user A vs user B"`) {
		t.Fatalf("expected analyst note in result: %s", text)
	}
	if strings.Contains(text, "secret-") || strings.Contains(text, "Authorization") {
		t.Fatalf("result leaked request credentials: %s", text)
	}
}

func TestIdentityDiffEnforced(t *testing.T) {
	tr, err := Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()

	seedIdentityExchange(t, tr, "1-0001", "GET", "app.example", "/api/users/7", 200,
		"Content-Type: application/json\n", `{"id":7}`)
	seedIdentityExchange(t, tr, "1-0002", "GET", "app.example", "/api/users/7", 403,
		"Content-Type: application/json\n", `{"error":"forbidden"}`)

	tool := tr.DiffIdentityTool()
	result, err := tool.Call(context.Background(), json.RawMessage(`{"baseline_id":"1-0001","comparison_id":"1-0002"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("tool returned an error: %s", result.Flatten())
	}
	if !strings.Contains(result.Flatten(), `"verdict":"enforced"`) {
		t.Fatalf("unexpected result: %s", result.Flatten())
	}
}

func TestIdentityDiffSharedDespiteDynamicFields(t *testing.T) {
	tr, err := Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()

	seedIdentityExchange(t, tr, "1-0001", "GET", "app.example", "/api/users?id=1&b=2&request_id=aaa", 200,
		"Content-Type: application/json\nETag: \"one\"\n", `{"id":1,"name":"A","ts":100}`)
	seedIdentityExchange(t, tr, "1-0002", "GET", "app.example", "/api/users?b=2&id=1&request_id=bbb", 200,
		"Content-Type: application/json\nETag: \"two\"\n", `{"name":"A","id":1,"ts":200}`)

	res, err := tr.DiffIdentity("1-0001", "1-0002", "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != IdentityShared || !res.SameEndpoint {
		t.Fatalf("got verdict=%s same_endpoint=%v reason=%s", res.Verdict, res.SameEndpoint, res.Reason)
	}
}

func TestIdentityDiffSessionExpired(t *testing.T) {
	tr, err := Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()

	seedIdentityExchange(t, tr, "1-0001", "GET", "app.example", "/account", 200,
		"Content-Type: text/html\n", `<h1>Account</h1>`)
	seedIdentityExchange(t, tr, "1-0002", "GET", "app.example", "/account", 302,
		"Location: /login?next=/account\n", ``)
	seedIdentityExchange(t, tr, "1-0003", "GET", "app.example", "/account", 200,
		"Content-Type: text/html\n", `<h1>Please log in</h1>`)

	r1, err := tr.DiffIdentity("1-0001", "1-0002", "")
	if err != nil {
		t.Fatal(err)
	}
	if r1.Verdict != IdentitySessionExpired {
		t.Fatalf("redirect verdict=%s reason=%s", r1.Verdict, r1.Reason)
	}

	r2, err := tr.DiffIdentity("1-0001", "1-0003", "")
	if err != nil {
		t.Fatal(err)
	}
	if r2.Verdict != IdentitySessionExpired {
		t.Fatalf("200 login page verdict=%s reason=%s", r2.Verdict, r2.Reason)
	}
}

func TestIdentityDiffNotComparableAndInconclusive(t *testing.T) {
	tr, err := Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()

	seedIdentityExchange(t, tr, "1-0001", "GET", "app.example", "/api/users/7", 200, "", `one`)
	seedIdentityExchange(t, tr, "1-0002", "GET", "app.example", "/api/users/8", 200, "", `two`)
	seedIdentityExchange(t, tr, "1-0003", "GET", "app.example", "/api/users/7", 500, "", `boom`)

	r1, err := tr.DiffIdentity("1-0001", "1-0002", "")
	if err != nil {
		t.Fatal(err)
	}
	if r1.Verdict != IdentityNotComparable {
		t.Fatalf("not_comparable verdict=%s reason=%s", r1.Verdict, r1.Reason)
	}

	r2, err := tr.DiffIdentity("1-0003", "1-0001", "")
	if err != nil {
		t.Fatal(err)
	}
	if r2.Verdict != IdentityInconclusive {
		t.Fatalf("inconclusive verdict=%s reason=%s", r2.Verdict, r2.Reason)
	}

	truncatedBody := strings.Repeat("x", 300) + "\n…[truncated] @blob sha256:abc (len=999999)"
	seedIdentityExchange(t, tr, "1-0004", "GET", "app.example", "/api/users/9", 200, "", truncatedBody)
	seedIdentityExchange(t, tr, "1-0005", "GET", "app.example", "/api/users/9", 200, "", truncatedBody)
	r3, err := tr.DiffIdentity("1-0004", "1-0005", "")
	if err != nil {
		t.Fatal(err)
	}
	if r3.Verdict != IdentityInconclusive {
		t.Fatalf("truncated verdict=%s reason=%s", r3.Verdict, r3.Reason)
	}
}

func TestIdentityDiffRejectsMissingOrSameIDs(t *testing.T) {
	tr, err := Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()

	tool := tr.DiffIdentityTool()
	for _, payload := range []string{
		`{"baseline_id":"1-0001"}`,
		`{"baseline_id":"1-0001","comparison_id":"1-0001"}`,
	} {
		result, err := tool.Call(context.Background(), json.RawMessage(payload), nil)
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError {
			t.Fatalf("expected error result for %s", payload)
		}
	}
}

func TestIdentityDiffNilTrafficSafe(t *testing.T) {
	for _, tr := range []*Traffic{nil, {}} {
		tool := tr.DiffIdentityTool()
		res, err := tool.Call(context.Background(), json.RawMessage(`{"baseline_id":"1-0001","comparison_id":"1-0002"}`), nil)
		if err != nil {
			t.Fatalf("unexpected transport error: %v", err)
		}
		if !res.IsError {
			t.Fatal("expected tool error on nil/uninitialized Traffic")
		}
	}
}
