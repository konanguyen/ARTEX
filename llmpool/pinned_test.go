package llmpool

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

// pinnedErr is how a provider marks a failure that must stay on its profile.
type pinnedErr struct{ error }

func (pinnedErr) PinnedToProfile() bool { return true }
func (e pinnedErr) Unwrap() error       { return e.error }

// A pinned failure is never handed to the next member and leaves the breaker
// alone, whatever its status says (a used-up subscription reads as 402, a
// local bridge fault has no status at all), streaming and atomic alike.
func TestPinnedFailureStaysOnItsProfile(t *testing.T) {
	for _, cause := range []error{
		fmt.Errorf("claude-oauth: status 402: Claude subscription usage limit reached (quota exhausted)"),
		errors.New("claude-oauth: desync: the model started a turn the host did not ask for"),
		fmt.Errorf("claude-oauth: status 529: overloaded"),
	} {
		pinned := pinnedErr{cause}
		if !Pinned(pinned) || !Pinned(fmt.Errorf("wrapped: %w", pinned)) || Pinned(cause) || Pinned(nil) {
			t.Fatalf("Pinned misreads %v", cause)
		}
		a := &fakeProv{name: "a", errs: []error{pinned}}
		b := okProv("b", "paid")
		reg := NewRegistry(nil, nil)
		p := New([]*Member{member(1, "a", 10, a), member(2, "b", 5, b)}, reg)
		if _, err := drain(p.Stream(context.Background(), llm.CompletionRequest{})); !errors.Is(err, cause) || errors.Is(err, ErrExhausted) {
			t.Fatalf("stream err %v", err)
		}
		if _, _, _, err := p.Complete(context.Background(), llm.CompletionRequest{}); !errors.Is(err, cause) {
			t.Fatalf("complete err %v", err)
		}
		if b.calls != 0 {
			t.Fatalf("%v: the next member was called %d times", cause, b.calls)
		}
		if st := reg.Get(1); st.Fails != 0 || st.Trips != 0 || st.Open() {
			t.Fatalf("%v: breaker moved: %+v", cause, st)
		}
		// The task router's own health reporting is neutral too.
		if tripped, _ := reg.RecordCall(context.Background(), 1, false, false, pinned); tripped || reg.Get(1).Fails != 0 {
			t.Fatalf("RecordCall tripped on a pinned failure")
		}
	}
}

// A 413 lets the chain move on after any later failure; a pinned one still ends it.
func TestPinnedFailureEndsTheChainAfterRequestTooLarge(t *testing.T) {
	cause := errors.New("claude-oauth: status 402: Claude subscription usage limit reached (quota exhausted)")
	tooLarge := errors.New("status 413: request too large")
	for _, stream := range []bool{true, false} {
		a := &fakeProv{name: "a", errs: []error{tooLarge}}
		b := &fakeProv{name: "b", errs: []error{pinnedErr{cause}}}
		c := okProv("c", "paid")
		p := New([]*Member{member(1, "a", 10, a), member(2, "b", 5, b), member(3, "c", 1, c)}, NewRegistry(nil, nil))
		var err error
		if stream {
			_, err = drain(p.Stream(context.Background(), llm.CompletionRequest{}))
		} else {
			_, _, _, err = p.Complete(context.Background(), llm.CompletionRequest{})
		}
		if !Pinned(err) || !errors.Is(err, cause) || a.calls != 1 || b.calls != 1 || c.calls != 0 {
			t.Fatalf("stream=%v: err %v, calls %d/%d/%d; want the pinned error and no third call", stream, err, a.calls, b.calls, c.calls)
		}
	}
}
