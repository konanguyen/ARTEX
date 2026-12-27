package server

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// A child process spawned after startup must not see the startup secrets, while
// other variables still pass through.
func TestScrubSecretEnvHidesSecretsFromChildren(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh in PATH")
	}
	for _, k := range secretEnv {
		t.Setenv(k, "leak-"+k)
	}
	t.Setenv("ARTEX_SCRUB_KEEP", "kept")

	ScrubSecretEnv()

	out, err := exec.Command(sh, "-c", "env").Output()
	if err != nil {
		t.Fatal(err)
	}
	env := "\n" + string(out)
	for _, k := range secretEnv {
		if strings.Contains(env, "\n"+k+"=") {
			t.Errorf("%s still reaches child processes", k)
		}
	}
	if !strings.Contains(env, "\nARTEX_SCRUB_KEEP=kept\n") {
		t.Errorf("non-secret variable did not reach the child process")
	}
}

// New must apply the options it receives. An earlier version accepted
// ...Option and never called them, so the binary kept the secrets in the
// environment while the unit test above still passed.
func TestNewAppliesSecretScrubOption(t *testing.T) {
	// t.Setenv restores existing values after the test: the scrub unsets them
	// for the rest of this process, and later tests still need the DSN/key.
	for _, k := range []string{"ARTEX_PG_DSN", "ARTEX_SECRET_KEY", "ARTEX_LLM_PROXY"} {
		if v, ok := os.LookupEnv(k); ok {
			t.Setenv(k, v)
		}
	}
	t.Setenv("ANTHROPIC_API_KEY", "scrub-probe")
	t.Setenv("OPENAI_API_KEY", "scrub-probe")
	t.Setenv("OPENCODE_API_KEY", "scrub-probe")

	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("no manager: %v", err)
	}
	t.Cleanup(func() { m.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = New(ctx, m, t.TempDir(), t.TempDir(), t.TempDir(), WithSecretScrub())

	if os.Getenv("ANTHROPIC_API_KEY") != "" || os.Getenv("OPENAI_API_KEY") != "" || os.Getenv("OPENCODE_API_KEY") != "" {
		t.Fatal("New did not apply WithSecretScrub: the secrets are still in the environment")
	}
}

func TestSavedKeyAllowedForEndpoint(t *testing.T) {
	t.Parallel()
	if !savedKeyAllowedForEndpoint("openai", "https://api.openai.com/v1", "http://127.0.0.1:8080", "openai", "https://api.openai.com/v1/chat/completions", "http://127.0.0.1:8080/") {
		t.Fatal("matching endpoint and proxy should allow saved key")
	}
	if savedKeyAllowedForEndpoint("openai", "https://api.openai.com/v1", "", "openai", "https://evil.example/v1", "") {
		t.Fatal("changed base_url should reject saved key reuse")
	}
	if savedKeyAllowedForEndpoint("openai", "https://api.openai.com/v1", "http://proxy.internal:8080", "openai", "https://api.openai.com/v1", "http://attacker.example:8080") {
		t.Fatal("changed proxy should reject saved key reuse")
	}
	if savedKeyAllowedForEndpoint("openai", "https://api.openai.com/v1", "", "anthropic", "https://api.openai.com/v1", "") {
		t.Fatal("changed provider should reject saved key reuse")
	}
}
