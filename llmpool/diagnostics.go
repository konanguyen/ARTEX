package llmpool

import (
	"context"
	"errors"
	"iter"
	"strings"
	"time"

	"github.com/Autumn-27/norma/llm"
)

// Timeout sentinels matching agent.ErrLLMResponseHeaderTimeout and
// agent.ErrLLMStreamIdleTimeout without creating a package import cycle.
var (
	ErrHeaderTimeout = errors.New("llm response header timeout")
	ErrIdleTimeout   = errors.New("llm stream idle timeout")
)

// Interruption contains only bounded, structured diagnostic data. Do not keep
// an error message, model name, endpoint or request in the in-memory history.
type Interruption struct {
	At              time.Time `json:"at"`
	ProfileID       int64     `json:"profile_id,string"`
	Reason          string    `json:"reason"`
	ElapsedMS       int64     `json:"elapsed_ms"`
	BackupAttempted bool      `json:"backup_attempted"`
}

const recentLimit = 8

func (r *Registry) RecentInterruptions() []Interruption {
	if r == nil {
		return []Interruption{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Interruption{}, r.recent...)
}

func interruptionReason(ctx context.Context, err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(ctx.Err(), context.Canceled):
		return "cancelled"
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, ErrHeaderTimeout) || strings.Contains(err.Error(), ErrHeaderTimeout.Error()):
		return "headers"
	case errors.Is(err, ErrIdleTimeout) || strings.Contains(err.Error(), ErrIdleTimeout.Error()):
		return "idle"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	default:
		return ""
	}
}

func (r *Registry) observe(ctx context.Context, id int64, start time.Time, err error, fallback bool) {
	reason := interruptionReason(ctx, err)
	if reason == "" || r == nil {
		return
	}
	now := time.Now()
	event := Interruption{At: now.UTC(), ProfileID: id, Reason: reason, ElapsedMS: now.Sub(start).Milliseconds(), BackupAttempted: fallback}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.recent) < recentLimit {
		r.recent = append(r.recent, Interruption{})
	}
	copy(r.recent[1:], r.recent)
	r.recent[0] = event
}

// A cached provider is used both directly and in a pool. Only the pool can
// observe the failover decision, so it owns the record when this marker is set.
type poolAttempt struct{}
type directObserver struct {
	llm.Provider
	registry *Registry
	id       int64
}

func (r *Registry) ObserveDirect(id int64, provider llm.Provider) llm.Provider {
	if r == nil || provider == nil {
		return provider
	}
	return &directObserver{provider, r, id}
}

func (p *directObserver) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if ctx.Value(poolAttempt{}) != nil {
		return p.Provider.Complete(ctx, req)
	}
	start := time.Now()
	msg, reason, usage, err := p.Provider.Complete(ctx, req)
	p.registry.observe(ctx, p.id, start, err, false)
	return msg, reason, usage, err
}

func (p *directObserver) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	if ctx.Value(poolAttempt{}) != nil {
		return p.Provider.Stream(ctx, req)
	}
	return func(yield func(llm.StreamEvent, error) bool) {
		start := time.Now()
		for ev, err := range p.Provider.Stream(ctx, req) {
			if err != nil {
				p.registry.observe(ctx, p.id, start, err, false)
			}
			if !yield(ev, err) {
				return
			}
		}
	}
}
