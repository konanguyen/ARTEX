package server

import "testing"

func TestSeedTargetURLStripsProsePunctuation(t *testing.T) {
	cases := []struct {
		text string
		host string
	}{
		{`In scope: https://example.com, https://app.example.com`, "example.com"},
		{`https://example.com.`, "example.com"},
		{`(see https://app.example.com/login)`, "app.example.com"},
		{`target: https://example.com;`, "example.com"},
		{`"https://example.com"`, "example.com"},
		{`https://example.com/path,`, "example.com"},
		{`https://example.com!`, "example.com"},
		{`https://example.com?`, "example.com"},
		{`[https://example.com]`, "example.com"},
		{`{https://example.com}`, "example.com"},
		{`'https://example.com'`, "example.com"},
	}
	for _, tc := range cases {
		_, host, _, ok := parseTarget(tc.text)
		if !ok {
			t.Fatalf("parseTarget(%q) failed", tc.text)
		}
		if host != tc.host {
			t.Errorf("parseTarget(%q) host = %q, want %q", tc.text, host, tc.host)
		}
	}
}

func TestSeedTargetURLRejectsNonTargets(t *testing.T) {
	if _, _, _, ok := parseTarget("no target here"); ok {
		t.Fatal("parseTarget accepted text without a host")
	}
}
