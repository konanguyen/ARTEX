package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"net/http"
	"strings"

	"github.com/Autumn-27/artex/openaiauth"
	"github.com/Autumn-27/norma/llm"
)

const defaultOpenAICodexModel = "gpt-5-codex"

// openAICodexProvider wraps an OpenAI Responses provider to speak the ChatGPT
// subscription backend (chatgpt.com/backend-api/codex), which requires OAuth
// authentication and only supports streaming responses.
type openAICodexProvider struct {
	inner llm.Provider
}

func newOpenAICodexProvider(c Config, baseClient *http.Client, lc llm.Config) (llm.Provider, error) {
	if strings.TrimSpace(c.APIKey) == "" {
		return nil, fmt.Errorf("openai-codex: ChatGPT sign-in required (missing credential)")
	}
	// Use a clean HTTP client without codexTransport for token refreshes against
	// auth.openai.com, while sharing the configured transport/proxy settings.
	refreshClient := &http.Client{
		Transport:     baseClient.Transport,
		Timeout:       baseClient.Timeout,
		CheckRedirect: baseClient.CheckRedirect,
	}
	src, err := openaiauth.SourceFor(c.APIKey, refreshClient)
	if err != nil {
		return nil, fmt.Errorf("openai-codex: invalid credential: %w", err)
	}
	baseRT := baseClient.Transport
	if baseRT == nil {
		baseRT = http.DefaultTransport
	}
	baseClient.Transport = &codexTransport{
		base:         baseRT,
		src:          src,
		thinkingType: c.ThinkingType,
	}
	lc.Format = llm.FormatOpenAIResponses
	if strings.TrimSpace(lc.BaseURL) == "" {
		lc.BaseURL = openaiauth.CodexBaseURL
	}
	lc.APIKey = "codex-oauth"
	lc.HTTPClient = baseClient
	inner, err := llm.NewProvider(lc)
	if err != nil {
		return nil, err
	}
	return &openAICodexProvider{inner: inner}, nil
}

func (p *openAICodexProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return p.inner.Stream(ctx, req)
}

// Complete implements Complete for the streaming-only ChatGPT Codex backend by
// consuming Stream and assembling the final message.
func (p *openAICodexProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	acc := llm.NewAccumulator()
	for ev, err := range p.Stream(ctx, req) {
		if err != nil {
			return llm.Message{}, "", llm.Usage{}, err
		}
		acc.Add(ev)
	}
	msg := acc.Message()
	stop := acc.StopReason
	if stop == "" || stop == "end_turn" {
		stop = "end_turn"
		for _, b := range msg.Content {
			if b.Type == llm.BlockToolUse {
				stop = "tool_use"
				break
			}
		}
	}
	return msg, stop, acc.Usage, nil
}

type codexTransport struct {
	base         http.RoundTripper
	src          *openaiauth.Source
	thinkingType string
}

func (t *codexTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var bodyBytes []byte
	if req.Body != nil {
		var err error
		bodyBytes, err = io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		if req.Method == http.MethodPost && len(bodyBytes) > 0 {
			bodyBytes = rewriteCodexBody(bodyBytes, t.thinkingType)
		}
	}

	for attempt := 0; ; attempt++ {
		tok, acct, err := t.src.Token(req.Context(), attempt > 0)
		if err != nil {
			return nil, fmt.Errorf("openai-codex: status 401: ChatGPT token refresh failed — sign in again: %w", err)
		}
		r2 := req.Clone(req.Context())
		if bodyBytes != nil {
			r2.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			r2.ContentLength = int64(len(bodyBytes))
		}
		r2.Header.Set("content-type", "application/json")
		r2.Header.Set("authorization", "Bearer "+tok)
		r2.Header.Set("chatgpt-account-id", acct)
		r2.Header.Set("openai-beta", "responses=experimental")
		r2.Header.Set("originator", "codex_cli_rs")
		r2.Header.Set("accept", "text/event-stream")

		resp, err := t.base.RoundTrip(r2)
		if err == nil && resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			_ = resp.Body.Close()
			continue
		}
		return resp, err
	}
}

func rewriteCodexBody(raw []byte, thinkingType string) []byte {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return raw
	}
	m["stream"] = true
	m["store"] = false
	delete(m, "max_output_tokens")
	delete(m, "temperature")
	if instr, _ := m["instructions"].(string); strings.TrimSpace(instr) == "" {
		m["instructions"] = "You are a helpful assistant."
	}
	if _, hasReasoning := m["reasoning"]; !hasReasoning && thinkingType != "disabled" {
		m["reasoning"] = map[string]any{"effort": "low"}
	}
	if r, ok := m["reasoning"].(map[string]any); ok {
		if r["effort"] == "max" {
			r["effort"] = "high"
		}
		r["summary"] = "auto"
	}
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}
