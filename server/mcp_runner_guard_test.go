package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// The guard is called from concurrent MCP starts (start-up discovery, discover requests, agent
// sessions). It shares only read-only tables and must never write the row's map: the result is a
// copy, the input stays as it was. Run with -race.
func TestGuardPackageRunnerConcurrentAndCopies(t *testing.T) {
	in := map[string]string{"FOO": "1"}
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := guardPackageRunner("npx", []string{"-y", "@playwright/mcp", "--headless"}, in)
			if err != nil {
				t.Error(err)
				return
			}
			if out["npm_config_offline"] != "true" || out["FOO"] != "1" {
				t.Errorf("out %v", out)
			}
			out["FOO"] = "changed" // must not reach the shared input
			if _, err := guardPackageRunner("bunx", nil, in); err == nil {
				t.Error("bunx accepted")
			}
		}()
	}
	wg.Wait()
	if len(in) != 1 || in["FOO"] != "1" {
		t.Fatalf("the input map was written: %v", in)
	}
	if npmOfflineEnv["npm_config_offline"] != "true" || len(npmOfflineEnv) != 4 {
		t.Fatalf("the offline table was written: %v", npmOfflineEnv)
	}
}

// A command that is not a runner gets its own map back, untouched.
func TestGuardPackageRunnerLeavesOtherCommands(t *testing.T) {
	for _, cmd := range []string{browserMCPCommand, "node", "python3", "/opt/npx-like/server", "npxx", "pnpm"} {
		in := map[string]string{"npm_config_registry": "x"} // only a runner's npm configuration is refused
		out, err := guardPackageRunner(cmd, []string{"exec", "s"}, in)
		if err != nil || len(out) != 1 || out["npm_config_registry"] != "x" {
			t.Errorf("%s: %v %v", cmd, out, err)
		}
	}
}

// The mapping never writes the caller's slice (rows are shared between concurrent starts).
func TestMapLegacyBrowserMCPCopies(t *testing.T) {
	in := []string{"@playwright/mcp", "--headless", "--proxy-server", "http://127.0.0.1:8081"}
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd, out, ok := mapLegacyBrowserMCP("npx", in, nil)
			if !ok || cmd != browserMCPCommand || len(out) != 3 {
				t.Errorf("%v %s %v", ok, cmd, out)
				return
			}
			out[0] = "changed"
		}()
	}
	wg.Wait()
	if in[0] != "@playwright/mcp" || in[1] != "--headless" {
		t.Fatalf("input written: %v", in)
	}
}

// The env of a row is bounded (maxMCPEnvEntries, maxMCPEnvKeyLen, maxMCPEnvValueLen): exactly at a limit the
// row starts, one over it is refused with the fixed error, and nothing is truncated.
func TestGuardPackageRunnerEnvLimits(t *testing.T) {
	args := []string{"-y", "@playwright/mcp"}
	fill := func(n int) map[string]string {
		m := make(map[string]string, n)
		for i := 0; i < n; i++ {
			m[fmt.Sprintf("VAR_%d", i)] = "v"
		}
		return m
	}
	// empty and nil input
	for _, in := range []map[string]string{nil, {}} {
		out, err := guardPackageRunner("npx", args, in)
		if err != nil || len(out) != len(npmOfflineEnv) {
			t.Fatalf("empty env: %v %v", out, err)
		}
	}
	// exactly at the entry limit: accepted, the whole env comes back
	at := fill(maxMCPEnvEntries)
	out, err := guardPackageRunner("npx", args, at)
	if err != nil || len(out) != maxMCPEnvEntries+len(npmOfflineEnv) {
		t.Fatalf("at the limit: len %d err %v", len(out), err)
	}
	// one over: refused, for a runner and for any other command
	over := fill(maxMCPEnvEntries + 1)
	for _, cmd := range []string{"npx", "/usr/bin/playwright-mcp"} {
		if out, err := guardPackageRunner(cmd, args, over); err != errMCPEnvTooMany || out != nil {
			t.Fatalf("%s at limit+1: %v %v", cmd, out, err)
		}
	}
	// the 5000-entry case is over the limit
	if _, err := guardPackageRunner("npx", args, fill(5000)); err != errMCPEnvTooMany {
		t.Fatalf("5000 entries: %v", err)
	}
	// value and name length
	if _, err := guardPackageRunner("npx", args, map[string]string{"K": strings.Repeat("a", maxMCPEnvValueLen)}); err != nil {
		t.Fatalf("value at the limit: %v", err)
	}
	if _, err := guardPackageRunner("npx", args, map[string]string{"K": strings.Repeat("a", maxMCPEnvValueLen+1)}); err != errMCPEnvValLong {
		t.Fatalf("value over the limit: %v", err)
	}
	if _, err := guardPackageRunner("npx", args, map[string]string{strings.Repeat("K", maxMCPEnvKeyLen): "v"}); err != nil {
		t.Fatalf("name at the limit: %v", err)
	}
	if _, err := guardPackageRunner("npx", args, map[string]string{strings.Repeat("K", maxMCPEnvKeyLen+1): "v"}); err != errMCPEnvKeyLong {
		t.Fatalf("name over the limit: %v", err)
	}
	if _, err := guardPackageRunner("npx", args, map[string]string{"npm_config_offline": "x"}); err == nil {
		t.Fatal("npm_config_ override accepted")
	}
}

// The same limits hold where a row is saved, for every transport.
func TestCheckMCPEnvLimitsAtSave(t *testing.T) {
	build := func(n int, val string) json.RawMessage {
		m := make(map[string]string, n)
		for i := 0; i < n; i++ {
			m[fmt.Sprintf("H_%d", i)] = val
		}
		b, _ := json.Marshal(m)
		return b
	}
	for _, in := range []json.RawMessage{nil, json.RawMessage(""), json.RawMessage("null"), json.RawMessage("{}"), json.RawMessage("[1]")} {
		if err := checkMCPEnvLimits(in); err != nil {
			t.Fatalf("%q: %v", in, err)
		}
	}
	if err := checkMCPEnvLimits(build(maxMCPEnvEntries, "v")); err != nil {
		t.Fatalf("at the limit: %v", err)
	}
	if err := checkMCPEnvLimits(build(maxMCPEnvEntries+1, "v")); err != errMCPEnvTooMany {
		t.Fatalf("limit+1: %v", err)
	}
	if err := checkMCPEnvLimits(build(5000, "v")); err != errMCPEnvTooMany {
		t.Fatalf("5000: %v", err)
	}
	if err := checkMCPEnvLimits(build(1, strings.Repeat("a", maxMCPEnvValueLen))); err != nil {
		t.Fatalf("value at the limit: %v", err)
	}
	if err := checkMCPEnvLimits(build(1, strings.Repeat("a", maxMCPEnvValueLen+1))); err != errMCPEnvValLong {
		t.Fatalf("value limit+1: %v", err)
	}
}
