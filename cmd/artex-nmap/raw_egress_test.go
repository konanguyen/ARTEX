package main

import (
	"context"
	"io"
	"strings"
	"testing"
)

func TestRawModeRequested(t *testing.T) {
	cases := []struct {
		args []string
		want string
		ok   bool
	}{
		{[]string{"-sT", "-Pn", "192.168.56.20"}, "", false},
		{[]string{"-sU", "-sV", "192.168.56.20"}, "-sU", true},
		{[]string{"-Pn", "-sС"}, "", false}, // non-raw-ish noise, not matched
		{[]string{"-p", "80", "-sX"}, "-sX", true},
		{[]string{"--traceroute", "host"}, "--traceroute", true},
	}
	for _, c := range cases {
		got, ok := rawModeRequested(c.args)
		if ok != c.ok || got != c.want {
			t.Fatalf("rawModeRequested(%v) = (%q,%v), want (%q,%v)", c.args, got, ok, c.want, c.ok)
		}
	}
}

func TestRawEgressPassthrough(t *testing.T) {
	orig := execStockNmap
	t.Cleanup(func() { execStockNmap = orig })

	var gotArgs []string
	execStockNmap = func(args []string, stdout, stderr io.Writer) int {
		gotArgs = args
		io.WriteString(stdout, "stock nmap ran\n")
		return 0
	}

	// With the opt-in env set, -sU is handed to the stock nmap, not refused.
	var out strings.Builder
	rc := run(context.Background(), []string{"-sU", "-sV", "192.168.56.20"}, func(k string) string {
		if k == envRawEgress {
			return "1"
		}
		return ""
	}, &out, io.Discard)
	if rc != 0 {
		t.Fatalf("passthrough rc = %d, want 0", rc)
	}
	if !strings.Contains(out.String(), "stock nmap ran") {
		t.Fatalf("stock nmap was not invoked: %q", out.String())
	}
	if len(gotArgs) == 0 || gotArgs[0] != "-sU" {
		t.Fatalf("stock nmap got args %v, want to start with -sU", gotArgs)
	}
}

func TestRawEgressDisabledStillRefusesUDP(t *testing.T) {
	orig := execStockNmap
	t.Cleanup(func() { execStockNmap = orig })
	called := false
	execStockNmap = func(args []string, stdout, stderr io.Writer) int { called = true; return 0 }

	// No opt-in env: -sU must NOT reach the stock nmap; the shim refuses it.
	var out, errOut strings.Builder
	rc := run(context.Background(), []string{"-sU", "192.168.56.20"}, func(string) string { return "" }, &out, &errOut)
	if called {
		t.Fatal("stock nmap must not run without the raw-egress opt-in")
	}
	if rc == 0 {
		t.Fatalf("UDP scan without raw egress should fail, got rc=0 (out=%q err=%q)", out.String(), errOut.String())
	}
}
