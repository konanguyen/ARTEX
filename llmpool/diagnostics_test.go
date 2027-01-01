package llmpool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
)

func TestInterruptedAttemptHistory(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct {
			cause  error
			reason string
			backup bool
		}{
			{ErrHeaderTimeout, "headers", true},
			{ErrIdleTimeout, "idle", true},
			{context.Canceled, "cancelled", true},
			{context.DeadlineExceeded, "deadline", true},
		} {
			t.Run(fmt.Sprintf("%s/stream-%v", tc.reason, stream), func(t *testing.T) {
				health := NewRegistry(nil, nil)
				fault := fmt.Errorf("private-url?token=hidden %w", tc.cause)
				model := &fakeProv{errs: []error{fault}}
				backup := okProv("backup", "ok")
				pool := New([]*Member{member(30, "one", 2, health.ObserveDirect(30, model)), member(31, "two", 1, health.ObserveDirect(31, backup))}, health)
				req := llm.CompletionRequest{Messages: []llm.Message{llm.UserText("private-prompt")}}
				if stream {
					_, _ = drain(pool.Stream(t.Context(), req))
				} else {
					_, _, _, _ = pool.Complete(t.Context(), req)
				}
				events := health.RecentInterruptions()
				if len(events) != 1 || events[0].Reason != tc.reason || events[0].ProfileID != 30 || events[0].BackupAttempted != tc.backup || events[0].BackupAttempted != (backup.calls != 0) || events[0].At.IsZero() {
					t.Fatalf("incorrect trace: %+v calls=%d", events, backup.calls)
				}
				data, err := json.Marshal(events)
				if err != nil || strings.Contains(string(data), "private") || strings.Contains(string(data), "hidden") || strings.Contains(health.Get(30).LastError, "private") {
					t.Fatal("private contents reached diagnostics")
				}
			})
		}
	}
}

func TestDirectAndPostOutputInterruptions(t *testing.T) {
	r := NewRegistry(nil, nil)
	first := &fakeProv{events: [][]llm.StreamEvent{{{Type: llm.SETextDelta, Text: "first"}}}, errs: []error{ErrIdleTimeout}}
	second := okProv("other", "ok")
	p := New([]*Member{member(1, "one", 2, r.ObserveDirect(1, first)), member(2, "two", 1, second)}, r)
	got, err := drain(p.Stream(t.Context(), llm.CompletionRequest{}))
	if !errors.Is(err, ErrIdleTimeout) || got != "first" || second.calls != 0 || len(r.RecentInterruptions()) != 1 || r.RecentInterruptions()[0].BackupAttempted {
		t.Fatal("partial stream incorrectly recorded as retried")
	}
	r.observe(t.Context(), 3, time.Now(), errors.New("unrelated"), false)
	if len(r.RecentInterruptions()) != 1 {
		t.Fatal("generic failure entered timeout diagnostics")
	}
	for id := int64(10); id < 21; id++ {
		direct := r.ObserveDirect(id, &fakeProv{errs: []error{context.Canceled}})
		_, _, _, _ = direct.Complete(t.Context(), llm.CompletionRequest{})
	}
	history := r.RecentInterruptions()
	if len(history) != 8 || history[0].ProfileID != 20 || history[7].ProfileID != 13 || history[0].BackupAttempted {
		t.Fatalf("unbounded history or wrong order: %+v", history)
	}
	history[0].Reason = "mutated"
	if r.RecentInterruptions()[0].Reason != "cancelled" {
		t.Fatal("history escaped by reference")
	}
}

func TestDirectIdleDiagnostic(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	client := &http.Client{
		Transport: idleErrTransport{base: http.DefaultTransport, err: ErrIdleTimeout, delay: 100 * time.Millisecond},
	}
	inner, err := llm.NewProvider(llm.Config{Format: llm.FormatAnthropic, Model: "local", BaseURL: srv.URL, APIKey: "fixture", HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	r := NewRegistry(nil, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_, err = drain(r.ObserveDirect(1, inner).Stream(ctx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("test")}}))
	history := r.RecentInterruptions()
	if !errors.Is(err, ErrIdleTimeout) || len(history) != 1 || history[0].Reason != "idle" || history[0].ElapsedMS < 90 || history[0].BackupAttempted {
		t.Fatalf("direct idle trace %+v, err %v", history, err)
	}
}

type idleErrTransport struct {
	base  http.RoundTripper
	err   error
	delay time.Duration
}

func (tr idleErrTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := tr.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = idleErrBody{ReadCloser: resp.Body, err: tr.err, delay: tr.delay}
	return resp, nil
}

type idleErrBody struct {
	io.ReadCloser
	err   error
	delay time.Duration
}

func (b idleErrBody) Read([]byte) (int, error) {
	time.Sleep(b.delay)
	return 0, b.err
}

func TestCallerCancellationDiagnostic(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()
	client := &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 5 * time.Second}}
	first, err := llm.NewProvider(llm.Config{Format: llm.FormatAnthropic, Model: "local", BaseURL: srv.URL, APIKey: "fixture-key", HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	r := NewRegistry(nil, nil)
	backup := okProv("second", "ok")
	pool := New([]*Member{member(1, "first", 2, r.ObserveDirect(1, first)), member(2, "second", 1, backup)}, r)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	go func() {
		select {
		case <-started:
			cancel()
		case <-ctx.Done():
		}
	}()
	_, err = drain(pool.Stream(ctx, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("fixture")}}))
	events := r.RecentInterruptions()
	if !errors.Is(err, context.Canceled) || backup.calls != 0 || len(events) != 1 || events[0].Reason != "cancelled" || events[0].BackupAttempted {
		t.Fatalf("cancellation result %+v backup=%d err=%v", events, backup.calls, err)
	}
}
