package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

// DefaultFailLoopThreshold is the number of consecutive identical failing tool
// calls (same tool, canonical input, and error fingerprint) before the guard
// blocks the next identical retry and nudges the worker to pivot.
const DefaultFailLoopThreshold = 3

// FailLoopGuard tracks repeated identical deterministic tool failures within a
// single worker run so an agent cannot burn its turn budget retrying the exact
// same failing call over and over.
type FailLoopGuard struct {
	mu        sync.Mutex
	threshold int
	lastTool  string
	lastInput string
	lastErr   string
	streak    int
}

// NewFailLoopGuard creates a guard with the given threshold (<=0 uses DefaultFailLoopThreshold).
func NewFailLoopGuard(threshold int) *FailLoopGuard {
	if threshold <= 0 {
		threshold = DefaultFailLoopThreshold
	}
	return &FailLoopGuard{threshold: threshold}
}

// Check inspects an upcoming tool call before execution. When the exact same
// (tool, canonicalInput) has already failed threshold times in a row with the
// same error, Check returns block=true and a pivot instruction for the model.
func (g *FailLoopGuard) Check(name string, input []byte) (bool, string) {
	if g == nil {
		return false, ""
	}
	canonIn := canonicalToolJSON(input)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.streak >= g.threshold && g.lastTool == name && g.lastInput == canonIn {
		return true, fmt.Sprintf(
			"[Repeated failure loop detected] %s already returned the same error %d times in a row for identical input. "+
				"This duplicate call was NOT executed. Change your parameters or approach, try a different technique, or write back what you observed.",
			name, g.streak,
		)
	}
	return false, ""
}

// Record observes the outcome of a tool call. Any success resets the streak;
// a failure increments the streak when (tool, canonicalInput, errHash) matches
// the previous failure, otherwise starts a new streak at 1.
func (g *FailLoopGuard) Record(name string, input, result []byte, isErr bool) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !isErr {
		g.lastTool, g.lastInput, g.lastErr, g.streak = "", "", "", 0
		return
	}
	canonIn := canonicalToolJSON(input)
	errHash := hashNormalizedError(result)
	if g.lastTool == name && g.lastInput == canonIn && g.lastErr == errHash {
		g.streak++
		return
	}
	g.lastTool = name
	g.lastInput = canonIn
	g.lastErr = errHash
	g.streak = 1
}

func canonicalToolJSON(raw []byte) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return ""
	}
	var v any
	if err := json.Unmarshal([]byte(trimmed), &v); err != nil {
		return trimmed
	}
	// encoding/json sorts map keys deterministically.
	b, err := json.Marshal(v)
	if err != nil {
		return trimmed
	}
	return string(b)
}

func hashNormalizedError(raw []byte) string {
	norm := strings.Join(strings.Fields(strings.TrimSpace(string(raw))), " ")
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:12])
}
