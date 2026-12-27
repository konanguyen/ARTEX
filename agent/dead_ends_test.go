package agent

import (
	"encoding/json"
	"testing"

	"github.com/Autumn-27/artex/db"
)

func TestExtractDeadEnds(t *testing.T) {
	t.Parallel()
	done := []*db.Node{
		{ID: 3, State: "exhausted", Payload: json.RawMessage(`{"summary":"tried SQLi on /login"}`)},
		{ID: 2, State: "done", Payload: json.RawMessage(`{"summary":"found XSS on /search"}`)},
		{ID: 1, State: "blocked", Payload: json.RawMessage(`{"summary":"SSH brute force"}`)},
	}
	yields := map[int64][]int64{
		2: {101},
	}
	got := extractDeadEnds(done, yields, 8)
	if len(got) != 2 {
		t.Fatalf("len(dead_ends) = %d, want 2", len(got))
	}
	if got[0]["id"] != int64(3) || got[1]["id"] != int64(1) {
		t.Fatalf("unexpected dead_ends: %#v", got)
	}
}
