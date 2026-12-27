package db

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestInterceptSanitizationNULAndSurrogates(t *testing.T) {
	t.Parallel()
	if got := interceptText("evil\x00.example"); got != "evil\ufffd.example" {
		t.Fatalf("interceptText = %q, want U+FFFD replacement", got)
	}
	in := []byte(`{"command":"curl 'http://target/get?file=passwd\u0000.png'","bad":"\ud800"}`)
	clean := interceptInput(in)
	if !json.Valid(clean) {
		t.Fatalf("cleaned JSON invalid: %s", clean)
	}
	if strings.Contains(string(clean), `\u0000`) {
		t.Fatalf("interceptInput left \\u0000 in %s", clean)
	}
	if strings.Contains(string(clean), `\ud800`) {
		t.Fatalf("interceptInput left lone surrogate in %s", clean)
	}
	if string(interceptInput(nil)) != "{}" {
		t.Fatalf("empty input = %q, want {}", interceptInput(nil))
	}
}
