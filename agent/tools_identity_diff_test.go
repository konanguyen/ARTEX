package agent

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/traffic"
)

func TestToolSetDiffIdentityWithoutTrafficProvider(t *testing.T) {
	prev := TrafficProvider()
	SetTrafficProvider(nil)
	t.Cleanup(func() { SetTrafficProvider(prev) })

	tool := NewToolSet(nil, "").DiffIdentityTool()
	if tool.Name() != "diff_identity" {
		t.Fatalf("unexpected name: %q", tool.Name())
	}
	if !tool.IsReadOnly(nil) || !tool.IsConcurrencySafe(nil) {
		t.Fatal("diff_identity must be read-only and concurrency-safe")
	}

	res, err := tool.Call(context.Background(), json.RawMessage(`{"baseline_id":"1-0001","comparison_id":"1-0002"}`), nil)
	if err != nil {
		t.Fatalf("unexpected transport error: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected tool error when traffic provider is unset")
	}
}

func TestToolSetDiffIdentityWithTrafficProvider(t *testing.T) {
	tr, err := traffic.Open(t.TempDir(), "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()

	seed := func(id string, status int, body string) {
		reqHead := "GET /api/users/7 HTTP/1.1\nHost: app.example\nAuthorization: Bearer secret-" + id + "\n"
		respHead := "HTTP/1.1 " + strconv.Itoa(status) + " Status\nContent-Type: application/json\n"
		if _, err := tr.DB().Exec(`INSERT INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path)
VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			id, 1, "app.example", "GET", "/api/users/7", "http://app.example/api/users/7", status, "application/json", len(reqHead), len(body), ""); err != nil {
			t.Fatal(err)
		}
		if _, err := tr.DB().Exec(`INSERT INTO exchange_bodies(id,req_head,req_body,resp_head,resp_body)
VALUES(?,?,?,?,?)`,
			id, reqHead, []byte(nil), respHead, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	seed("1-0001", 200, `{"id":7,"email":"alice@example.test"}`)
	seed("1-0002", 200, `{"id":7,"email":"bob@example.test"}`)

	prev := TrafficProvider()
	SetTrafficProvider(func() *traffic.Traffic { return tr })
	t.Cleanup(func() { SetTrafficProvider(prev) })

	tool := NewToolSet(nil, "").DiffIdentityTool()
	res, err := tool.Call(context.Background(), json.RawMessage(`{"baseline_id":"1-0001","comparison_id":"1-0002"}`), nil)
	if err != nil {
		t.Fatalf("unexpected transport error: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", res.Flatten())
	}
	if !strings.Contains(res.Flatten(), `"verdict":"candidate_bola"`) {
		t.Fatalf("unexpected result: %s", res.Flatten())
	}
}
