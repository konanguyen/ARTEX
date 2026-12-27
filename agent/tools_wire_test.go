package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/artex/wire"
	actool "github.com/Autumn-27/norma/tool"
)

func resultText(res actool.Result) string {
	var b strings.Builder
	for _, c := range res.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}

type stubWireRecorder struct {
	mu        sync.Mutex
	exchanges []WireExchange
	errors    []string
}

func (s *stubWireRecorder) RecordWireExchange(ex WireExchange) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.exchanges = append(s.exchanges, ex)
	return fmt.Sprintf("ex-%d", len(s.exchanges)), nil
}

func (s *stubWireRecorder) ObserveTransportError(taskID, method, rawURL string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.errors = append(s.errors, fmt.Sprintf("%s %s %s", taskID, method, rawURL))
}

func TestWithWireToolsRequiresRecorder(t *testing.T) {
	ts := &ToolSet{}
	if got := WithWireTools(context.Background(), ts, nil); len(got) != 0 {
		t.Fatalf("WithWireTools without recorder = %d, want 0", len(got))
	}
	rec := &stubWireRecorder{}
	ctx := WithWireRecorder(context.Background(), rec)
	got := WithWireTools(ctx, ts, nil)
	if len(got) != 3 {
		t.Fatalf("WithWireTools with recorder = %d, want 3", len(got))
	}
	if got[0].Name() != "RawHTTP" || got[1].Name() != "RaceHTTP" || got[2].Name() != "AuthMatrix" {
		t.Fatalf("unexpected tool names: %q, %q, %q", got[0].Name(), got[1].Name(), got[2].Name())
	}
}

func TestRawHTTPToolSingleAndSequence(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Path", r.URL.Path)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok:" + r.URL.Path))
	}))
	defer srv.Close()

	rec := &stubWireRecorder{}
	ctx := WithRunInfo(WithWireRecorder(context.Background(), rec), RunInfo{TaskID: 42, IntentID: 7})
	tool := (&ToolSet{}).rawHTTPTool()

	// Single request
	in, _ := json.Marshal(map[string]any{
		"method": "GET",
		"url":    srv.URL + "/one",
	})
	res, err := tool.Call(ctx, in, nil)
	if err != nil {
		t.Fatalf("RawHTTP single error: %v", err)
	}
	if res.IsError {
		t.Fatalf("RawHTTP single returned error result: %s", resultText(res))
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(resultText(res)), &out); err != nil {
		t.Fatalf("unmarshal single output: %v", err)
	}
	if int(out["status"].(float64)) != 200 || out["body"] != "ok:/one" || out["exchange_id"] != "ex-1" {
		t.Fatalf("unexpected single output: %v", out)
	}

	// Sequence of 2 requests
	seqIn, _ := json.Marshal(map[string]any{
		"requests": []map[string]any{
			{"method": "GET", "url": srv.URL + "/a"},
			{"method": "GET", "url": srv.URL + "/b"},
		},
	})
	res2, err := tool.Call(ctx, seqIn, nil)
	if err != nil {
		t.Fatalf("RawHTTP sequence error: %v", err)
	}
	if res2.IsError {
		t.Fatalf("RawHTTP sequence returned error result: %s", resultText(res2))
	}
	var out2 map[string]any
	if err := json.Unmarshal([]byte(resultText(res2)), &out2); err != nil {
		t.Fatalf("unmarshal sequence output: %v", err)
	}
	if int(out2["count"].(float64)) != 2 {
		t.Fatalf("unexpected sequence count: %v", out2)
	}
	if len(rec.exchanges) != 3 || rec.exchanges[0].TaskID != "42" || rec.exchanges[0].IntentID != 7 {
		t.Fatalf("unexpected recorded exchanges: %+v", rec.exchanges)
	}
}

func TestRawHTTPToolRawWireAndHostMismatchHint(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				r := bufio.NewReader(conn)
				req, err := http.ReadRequest(r)
				if err != nil {
					return
				}
				_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(req.Host), req.Host)
			}(c)
		}
	}()

	rec := &stubWireRecorder{}
	ctx := WithWireRecorder(context.Background(), rec)
	tool := (&ToolSet{}).rawHTTPTool()

	// Structured Host mismatch gives hint
	mismatchIn, _ := json.Marshal(map[string]any{
		"method":  "GET",
		"url":     "http://" + ln.Addr().String() + "/",
		"headers": []wire.Header{{Name: "Host", Value: "internal.vhost"}},
	})
	res, err := tool.Call(ctx, mismatchIn, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(resultText(res), "smuggled_host") {
		t.Fatalf("expected host mismatch hint, got IsError=%v Content=%q", res.IsError, resultText(res))
	}

	// raw_wire allows arbitrary Host
	rawIn, _ := json.Marshal(map[string]any{
		"url":      "http://" + ln.Addr().String() + "/",
		"raw_wire": "GET /admin HTTP/1.1\r\nHost: internal.vhost\r\nConnection: close\r\n\r\n",
	})
	res2, err := tool.Call(ctx, rawIn, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res2.IsError {
		t.Fatalf("raw_wire failed: %s", resultText(res2))
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(resultText(res2)), &out); err != nil {
		t.Fatal(err)
	}
	if out["body"] != "internal.vhost" {
		t.Fatalf("unexpected raw_wire body: %v", out["body"])
	}
}

func TestRaceHTTPToolLastByte(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("won"))
			return
		}
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte("lost"))
	}))
	defer srv.Close()

	rec := &stubWireRecorder{}
	ctx := WithWireRecorder(context.Background(), rec)
	tool := (&ToolSet{}).raceHTTPTool()

	in, _ := json.Marshal(map[string]any{
		"single": map[string]any{
			"method": "POST",
			"url":    srv.URL + "/redeem",
			"body":   "code=1",
		},
		"count": 3,
		"mode":  wire.ModeLastByteH1,
	})
	res, err := tool.Call(ctx, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("RaceHTTP failed: %s", resultText(res))
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(resultText(res)), &out); err != nil {
		t.Fatal(err)
	}
	if int(out["count"].(float64)) != 3 || len(rec.exchanges) != 3 {
		t.Fatalf("unexpected race output: %v (exchanges=%d)", out, len(rec.exchanges))
	}
}
