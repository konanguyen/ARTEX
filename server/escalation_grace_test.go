package server

import (
	"context"
	"errors"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/norma/llm"
)

type stubLLMProvider struct {
	completeFn func(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error)
	streamFn   func(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error]
}

func (p *stubLLMProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return p.completeFn(ctx, req)
}

func (p *stubLLMProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return p.streamFn(ctx, req)
}

func TestEscalationAfterStallsEnv(t *testing.T) {
	cases := []struct {
		val  string
		want int
	}{
		{"", defaultEscalationAfterStalls},
		{"   ", defaultEscalationAfterStalls},
		{"0", defaultEscalationAfterStalls},
		{"-3", defaultEscalationAfterStalls},
		{"21", defaultEscalationAfterStalls},
		{"not-a-number", defaultEscalationAfterStalls},
		{"1", 1},
		{" 5 ", 5},
		{"20", 20},
	}
	for _, tc := range cases {
		t.Setenv(EscalationAfterStallsEnv, tc.val)
		if got := escalationAfterStalls(); got != tc.want {
			t.Fatalf("%s=%q: got %d, want %d", EscalationAfterStallsEnv, tc.val, got, tc.want)
		}
	}
}

func TestEscalationSetting(t *testing.T) {
	zero := int64(0)
	seven := int64(7)

	t.Setenv(EscalationLLMProfileEnv, "strong-model")
	if s, byName := escalationSetting(nil); s != "strong-model" || !byName {
		t.Fatalf("nil task: got (%q, %v), want (%q, true)", s, byName, "strong-model")
	}
	if s, byName := escalationSetting(&Task{}); s != "strong-model" || !byName {
		t.Fatalf("task nil override: got (%q, %v), want (%q, true)", s, byName, "strong-model")
	}
	if s, byName := escalationSetting(&Task{EscalationLLMProfileID: &zero}); s != "" || byName {
		t.Fatalf("task 0 override: got (%q, %v), want (\"\", false)", s, byName)
	}
	if s, byName := escalationSetting(&Task{EscalationLLMProfileID: &seven}); s != "7" || byName {
		t.Fatalf("task 7 override: got (%q, %v), want (\"7\", false)", s, byName)
	}

	t.Setenv(EscalationLLMProfileEnv, "0")
	if s, byName := escalationSetting(&Task{}); s != "" || !byName {
		t.Fatalf("env 0: got (%q, %v), want (\"\", true)", s, byName)
	}
}

func TestEscalationRequestMaxTokens(t *testing.T) {
	var nilEsc *stallEscalation
	req := llm.CompletionRequest{MaxTokens: 16384}
	if got := nilEsc.request(req); got.MaxTokens != 16384 {
		t.Fatalf("nil escalation altered MaxTokens: got %d, want 16384", got.MaxTokens)
	}

	esc := &stallEscalation{sessionCap: 32768, ownCap: 8192}
	if got := esc.request(llm.CompletionRequest{MaxTokens: 32768}); got.MaxTokens != 8192 {
		t.Fatalf("sessionCap match: got %d, want 8192", got.MaxTokens)
	}
	if got := esc.request(llm.CompletionRequest{MaxTokens: 65536}); got.MaxTokens != 8192 {
		t.Fatalf("above ownCap: got %d, want 8192", got.MaxTokens)
	}
	if got := esc.request(llm.CompletionRequest{MaxTokens: 2048}); got.MaxTokens != 2048 {
		t.Fatalf("smaller cap: got %d, want 2048", got.MaxTokens)
	}
}

func TestEscalationFallbackCompleteAndStream(t *testing.T) {
	resetLLMFailStreaksForTest()

	escProv := &stubLLMProvider{
		completeFn: func(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			return llm.Message{}, "", llm.Usage{}, errors.New("status 400 bad request")
		},
		streamFn: func(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
			return func(yield func(llm.StreamEvent, error) bool) {
				yield(llm.StreamEvent{}, errors.New("status 400 bad request"))
			}
		},
	}
	normalProv := &stubLLMProvider{
		completeFn: func(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
			return llm.Message{Role: llm.RoleAssistant}, "stop", llm.Usage{OutputTokens: 5}, nil
		},
		streamFn: func(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
			return func(yield func(llm.StreamEvent, error) bool) {
				yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "ok"}, nil)
			}
		},
	}

	makeHooks := func() taskLLMStreamHooks {
		return taskLLMStreamHooks{
			current: func(ctx context.Context) (taskLLMSelection, error) {
				if esc := stallEscalationFrom(ctx); esc != nil {
					return taskLLMSelection{task: &Task{ID: "1"}, provider: escProv, escalation: esc}, nil
				}
				return taskLLMSelection{task: &Task{ID: "1"}, provider: normalProv}, nil
			},
		}
	}

	// Complete: escalated failure falls back to normal provider.
	esc1 := &stallEscalation{profileID: 99, normalID: 11, sessionCap: 32768, ownCap: 8192}
	ctx1 := context.WithValue(context.Background(), stallEscalationKey{}, esc1)
	_, sr, _, err := completeTaskLLM(ctx1, "1", llm.CompletionRequest{MaxTokens: 32768}, makeHooks())
	if err != nil || sr != "stop" {
		t.Fatalf("completeTaskLLM fallback: sr=%q err=%v", sr, err)
	}
	if stallEscalationFrom(ctx1) != nil {
		t.Fatal("expected escalation to be disabled after fallback")
	}

	// Stream: uncommitted failure falls back to normal provider.
	esc2 := &stallEscalation{profileID: 99, normalID: 11}
	ctx2 := context.WithValue(context.Background(), stallEscalationKey{}, esc2)
	var text string
	for ev, err := range streamTaskLLM(ctx2, "1", llm.CompletionRequest{}, makeHooks()) {
		if err != nil {
			t.Fatalf("streamTaskLLM uncommitted fallback unexpected err: %v", err)
		}
		text += ev.Text
	}
	if text != "ok" || stallEscalationFrom(ctx2) != nil {
		t.Fatalf("streamTaskLLM fallback: text=%q esc=%v", text, stallEscalationFrom(ctx2))
	}

	// Stream: committed quota failure does not replay and wraps as taskLLMError.
	committedProv := &stubLLMProvider{
		streamFn: func(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
			return func(yield func(llm.StreamEvent, error) bool) {
				if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "partial"}, nil) {
					return
				}
				yield(llm.StreamEvent{}, errors.New("insufficient_quota"))
			}
		},
	}
	esc3 := &stallEscalation{profileID: 99, normalID: 11}
	ctx3 := context.WithValue(context.Background(), stallEscalationKey{}, esc3)
	var gotErr error
	for _, err := range streamTaskLLM(ctx3, "1", llm.CompletionRequest{}, taskLLMStreamHooks{
		current: func(ctx context.Context) (taskLLMSelection, error) {
			if esc := stallEscalationFrom(ctx); esc != nil {
				return taskLLMSelection{task: &Task{ID: "1"}, provider: committedProv, escalation: esc}, nil
			}
			t.Fatal("committed stream error must not replay on normal provider")
			return taskLLMSelection{}, nil
		},
	}) {
		if err != nil {
			gotErr = err
		}
	}
	if !isTaskLLMRuntimeError(gotErr) {
		t.Fatalf("expected taskLLMError for committed quota failure, got %v", gotErr)
	}
}

func TestBootstrapGraceWindow(t *testing.T) {
	// Zero duration: closed immediately, notify wakes at once.
	var wakes atomic.Int32
	g := newSeedGrace(0, func() { wakes.Add(1) })
	g.notify()
	if wakes.Load() != 1 {
		t.Fatalf("zero duration notify wakes=%d, want 1", wakes.Load())
	}

	// Open window: holds wake until close, delivers once.
	wakes.Store(0)
	g = newSeedGrace(time.Hour, func() { wakes.Add(1) })
	g.notify()
	g.notify()
	if wakes.Load() != 0 {
		t.Fatalf("open window woke early (%d)", wakes.Load())
	}
	g.close()
	g.close()
	if wakes.Load() != 1 {
		t.Fatalf("after close wakes=%d, want 1", wakes.Load())
	}

	// Close without held wake: does not wake on close, wakes on later notify.
	wakes.Store(0)
	g = newSeedGrace(time.Hour, func() { wakes.Add(1) })
	g.close()
	if wakes.Load() != 0 {
		t.Fatalf("close without notify woke (%d)", wakes.Load())
	}
	g.notify()
	if wakes.Load() != 1 {
		t.Fatalf("notify after close wakes=%d, want 1", wakes.Load())
	}

	// Timer expiration delivers held wake.
	wakes.Store(0)
	g = newSeedGrace(20*time.Millisecond, func() { wakes.Add(1) })
	g.notify()
	deadline := time.Now().Add(500 * time.Millisecond)
	for wakes.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if wakes.Load() != 1 {
		t.Fatalf("timer expiration wakes=%d, want 1", wakes.Load())
	}

	// Human hint ends seed grace on Task.
	wakes.Store(0)
	task := &Task{notify: make(chan struct{}, 1)}
	g = newSeedGrace(time.Hour, func() { wakes.Add(1) })
	task.seedGrace.Store(g)
	g.notify()
	task.NotifyHint("human", []string{"try /admin"})
	if wakes.Load() != 1 {
		t.Fatalf("human hint endSeedGrace wakes=%d, want 1", wakes.Load())
	}
}

func TestBootstrapGraceLeftAndDTO(t *testing.T) {
	if db.MaxBootstrapGraceSeconds != 600 {
		t.Fatalf("MaxBootstrapGraceSeconds=%d, want 600", db.MaxBootstrapGraceSeconds)
	}
	if d := seedGraceLeft(nil, time.Now()); d != 0 {
		t.Fatalf("nil task seedGraceLeft=%v, want 0", d)
	}
	if d := seedGraceLeft(&Task{BootstrapGraceSeconds: 0}, time.Now()); d != 0 {
		t.Fatalf("0s task seedGraceLeft=%v, want 0", d)
	}
	if d := seedGraceLeft(&Task{BootstrapGraceSeconds: 120}, time.Now()); d <= 0 || d > 120*time.Second {
		t.Fatalf("120s task seedGraceLeft=%v, want in (0, 120s]", d)
	}

	escID := int64(42)
	task := &Task{
		ID:                     "1",
		EscalationLLMProfileID: &escID,
		BootstrapGraceSeconds:  90,
		notify:                 make(chan struct{}, 1),
	}
	dto := taskDTO(task, "created")
	if dto.EscalationLLMProfileID == nil || *dto.EscalationLLMProfileID != 42 {
		t.Fatalf("dto.EscalationLLMProfileID=%v, want 42", dto.EscalationLLMProfileID)
	}
	if dto.BootstrapGraceSeconds != 90 {
		t.Fatalf("dto.BootstrapGraceSeconds=%d, want 90", dto.BootstrapGraceSeconds)
	}
}

func TestBootstrapGraceCreateTaskValidation(t *testing.T) {
	s := &Server{}
	for _, body := range []string{
		`{"description":"t","goal":"g","bootstrap_grace_seconds":-1}`,
		`{"description":"t","goal":"g","bootstrap_grace_seconds":601}`,
		`{"description":"t","goal":"g","escalation_llm_profile_id":-1}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/tasks", strings.NewReader(body))
		rec := httptest.NewRecorder()
		s.createTask(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s: status=%d body=%s, want 400", body, rec.Code, rec.Body.String())
		}
	}
}
