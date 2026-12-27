package server

import (
	"net/url"
	"os"
	"strings"
)

// secretEnv lists the credentials read from the environment only at startup:
// ARTEX_PG_DSN and ARTEX_SECRET_KEY by NewManager, the LLM keys and proxy by
// agent.FromEnv inside New.
var secretEnv = []string{
	"ARTEX_PG_DSN",
	"ARTEX_SECRET_KEY",
	"ANTHROPIC_API_KEY",
	"OPENAI_API_KEY",
	"GEMINI_API_KEY",
	"GOOGLE_API_KEY",
	"OPENCODE_API_KEY",
	"ARTEX_LLM_PROXY",
}

// ScrubSecretEnv removes secretEnv from the process environment once startup has
// read it. Child processes (agent shells, custom tools, MCP stdio servers) copy
// os.Environ() when they are spawned, so they no longer inherit these values.
//
// It runs inside New, after both readers and before the MCP discovery goroutine
// and the task resume loop: both can spawn children, and resuming a task starts
// workers that run shells. Scrubbing in main after New returned left that window
// open.
func ScrubSecretEnv() {
	for _, k := range secretEnv {
		_ = os.Unsetenv(k)
	}
}

// Option configures New. Options keep the test call sites unchanged: only the
// binary opts into scrubbing, because tests create several servers in one
// process and still need ARTEX_PG_DSN on later calls.
type Option func(*Server)

// WithSecretScrub makes New drop the startup secrets after reading them, before
// the MCP discovery goroutine and the task resume loop can spawn children.
func WithSecretScrub() Option { return func(s *Server) { s.scrubSecrets = true } }

// savedKeyAllowedForEndpoint reports whether a stored LLM API key saved for
// (savedProvider, savedBaseURL, savedProxy) may be reused when testing or
// listing models against (reqProvider, reqBaseURL, reqProxy). Empty request
// fields mean "keep saved".
func savedKeyAllowedForEndpoint(savedProvider, savedBaseURL, savedProxy, reqProvider, reqBaseURL, reqProxy string) bool {
	if rp := normalizeLLMProviderKey(reqProvider); rp != "" && rp != normalizeLLMProviderKey(savedProvider) {
		return false
	}
	if rb := normalizeLLMBaseURLKey(reqBaseURL); rb != "" && rb != normalizeLLMBaseURLKey(savedBaseURL) {
		return false
	}
	if rpx := normalizeLLMProxyKey(reqProxy); rpx != "" && rpx != normalizeLLMProxyKey(savedProxy) {
		return false
	}
	return true
}

func normalizeLLMProxyKey(raw string) string {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return ""
	}
	if u, err := url.Parse(s); err == nil && u.Scheme != "" && u.Host != "" {
		u.Scheme = strings.ToLower(u.Scheme)
		u.Host = strings.ToLower(u.Host)
		return strings.TrimRight(u.String(), "/")
	}
	return s
}

func normalizeLLMProviderKey(p string) string {
	return strings.ToLower(strings.TrimSpace(p))
}

func normalizeLLMBaseURLKey(raw string) string {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return ""
	}
	for _, suffix := range []string{"/v1/messages", "/chat/completions", "/responses"} {
		s = strings.TrimRight(strings.TrimSuffix(s, suffix), "/")
	}
	if u, err := url.Parse(s); err == nil && u.Scheme != "" && u.Host != "" {
		u.Scheme = strings.ToLower(u.Scheme)
		u.Host = strings.ToLower(u.Host)
		return strings.TrimRight(u.String(), "/")
	}
	return s
}
