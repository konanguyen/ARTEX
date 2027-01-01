package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
)

// SearxngBackend is the web_search_backend value that sends searches to a
// SearXNG instance the operator runs, in place of DuckDuckGo or a paid API.
const SearxngBackend = "searxng"

const (
	searxngTimeout      = 30 * time.Second
	searxngMaxBody      = 4 << 20
	searxngDefaultLimit = 5
	searxngMaxLimit     = 20
	searxngTitleRunes   = 300
	searxngSnippetRunes = 500
	searxngMaxOutput    = 50000
)

// NormalizeSearxngURL checks the base URL of a SearXNG instance and returns it
// without a trailing slash. An empty value stays empty. The URL may name a
// loopback or private address: a local instance is the point of this backend.
// It must not carry credentials, because the value is a plain setting that the
// console reads back, and it must not carry a query. A pasted search endpoint
// (".../search") is reduced to the base it belongs to.
func NormalizeSearxngURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("SearXNG URL must look like http://host:port")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("SearXNG URL must start with http:// or https://")
	}
	if u.User != nil {
		return "", fmt.Errorf("SearXNG URL must not contain a user name or password")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", fmt.Errorf("SearXNG URL must not contain a query or a fragment")
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	path = strings.TrimSuffix(path, "/search")
	return scheme + "://" + u.Host + path, nil
}

// newSearxngHTTPClient returns the client for requests to the instance. It
// goes direct: neither the web-search egress proxy nor a proxy from the
// environment is used, since the instance is the operator's own server and is
// normally only reachable on the local network. The instance makes the
// outbound requests to the search engines itself. Redirects are not followed,
// so the configured server cannot send the request anywhere else.
func newSearxngHTTPClient() *http.Client {
	return &http.Client{
		Timeout:   searxngTimeout,
		Transport: &http.Transport{MaxIdleConns: 4, IdleConnTimeout: 60 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// searxngTools returns the web_search tool backed by SearXNG when that backend
// is selected and has a usable URL. The tool has the name, input and output of
// the SDK's web_search, which it replaces, so prompts, the per-agent switch and
// the approval rules for web_search apply to it unchanged.
func searxngTools(opts WebSearchOpts) []actool.CoreTool {
	if !opts.Enabled || opts.Backend != SearxngBackend {
		return nil
	}
	base, err := NormalizeSearxngURL(opts.SearxngURL)
	if err != nil || base == "" {
		return nil
	}
	return []actool.CoreTool{searxngSearchTool(base, newSearxngHTTPClient())}
}

func searxngSearchTool(base string, client *http.Client) actool.CoreTool {
	return actool.Build(actool.Spec{
		Name:        "web_search",
		Description: "Search the web through the operator's SearXNG instance and return a ranked list of results (title, URL, description) — metadata only, up to 5 by default. Use WebFetch to read the full content of a specific URL. This makes an external network request.",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{"type": "string", "description": "The search query."},
				"limit": map[string]any{"type": "integer", "description": "Maximum number of results to return (1-20). Default 5.", "minimum": 1, "maximum": 20},
			},
			"required": []any{"query"},
		},
		ReadOnly:   func(json.RawMessage) bool { return true },
		Concurrent: func(json.RawMessage) bool { return true },
		Permissions: func(_ context.Context, input json.RawMessage, _ permission.Context) permission.Decision {
			var in struct {
				Query string `json:"query"`
			}
			_ = json.Unmarshal(input, &in)
			return permission.AskUser("web search: " + in.Query)
		},
		Run: func(ctx context.Context, input json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var in struct {
				Query string `json:"query"`
				Limit int    `json:"limit"`
			}
			if err := json.Unmarshal(input, &in); err != nil {
				return actool.Errorf("Error: invalid input"), nil
			}
			query := strings.TrimSpace(in.Query)
			if query == "" {
				return actool.Errorf("Error: query must not be empty"), nil
			}
			limit := in.Limit
			if limit <= 0 {
				limit = searxngDefaultLimit
			}
			if limit > searxngMaxLimit {
				limit = searxngMaxLimit
			}
			cctx, cancel := context.WithTimeout(ctx, searxngTimeout)
			defer cancel()
			results, err := searxngSearch(cctx, client, base, query, limit)
			if err != nil {
				return actool.Errorf("Error searching web via " + SearxngBackend + ": " + err.Error()), nil
			}
			out, _ := json.MarshalIndent(map[string]any{
				"backend": SearxngBackend,
				"query":   query,
				"results": results,
			}, "", "  ")
			text := string(out)
			if len(text) > searxngMaxOutput {
				text = strings.ToValidUTF8(text[:searxngMaxOutput], "") + "\n... (truncated)"
			}
			return actool.Text(text), nil
		},
	})
}

// SearxngSearchProbe runs one search against the instance at rawURL and
// returns the number of results. It backs the "test" button of the settings
// page and uses the same client and parsing as the tool.
func SearxngSearchProbe(ctx context.Context, rawURL, query string, limit int) (int, error) {
	base, err := NormalizeSearxngURL(rawURL)
	if err != nil {
		return 0, err
	}
	if base == "" {
		return 0, fmt.Errorf("SearXNG URL is required")
	}
	if limit <= 0 {
		limit = 3
	}
	results, err := searxngSearch(ctx, newSearxngHTTPClient(), base, query, limit)
	if err != nil {
		return 0, err
	}
	return len(results), nil
}

// searxngSearch asks the instance for one page of results in its JSON format
// and maps them to the result shape of the SDK's web_search.
func searxngSearch(ctx context.Context, client *http.Client, base, query string, limit int) ([]actool.SearchResult, error) {
	endpoint := base + "/search?" + url.Values{"q": {query}, "format": {"json"}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", KeenableSearchTitle)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, searxngMaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > searxngMaxBody {
		return nil, fmt.Errorf("SearXNG response is larger than %d MiB", searxngMaxBody>>20)
	}
	switch {
	case resp.StatusCode == http.StatusForbidden:
		return nil, fmt.Errorf("SearXNG returned HTTP 403. The JSON output format is probably disabled: add \"json\" to search.formats in the instance's settings.yml and restart it")
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, fmt.Errorf("SearXNG returned HTTP 429: the instance's rate limiter refused the request")
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return nil, fmt.Errorf("SearXNG answered with a redirect (HTTP %d to %q); set the URL the instance is served from", resp.StatusCode, resp.Header.Get("Location"))
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return nil, fmt.Errorf("SearXNG returned HTTP %d: %s", resp.StatusCode, truncateRunes(strings.Join(strings.Fields(string(body)), " "), 200))
	}
	var doc struct {
		Results []struct {
			URL     string `json:"url"`
			Title   string `json:"title"`
			Content string `json:"content"`
		} `json:"results"`
		Unresponsive []json.RawMessage `json:"unresponsive_engines"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("SearXNG did not return JSON; check that the URL is the base URL of the instance")
	}
	results := make([]actool.SearchResult, 0, limit)
	seen := make(map[string]bool, limit)
	for _, r := range doc.Results {
		if len(results) >= limit {
			break
		}
		link := strings.TrimSpace(r.URL)
		lower := strings.ToLower(link)
		if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
			continue
		}
		if seen[link] {
			continue
		}
		seen[link] = true
		results = append(results, actool.SearchResult{
			Title:       truncateRunes(strings.Join(strings.Fields(r.Title), " "), searxngTitleRunes),
			URL:         link,
			Description: truncateRunes(strings.Join(strings.Fields(r.Content), " "), searxngSnippetRunes),
			Position:    len(results) + 1,
		})
	}
	if len(results) == 0 && len(doc.Unresponsive) > 0 {
		return nil, fmt.Errorf("SearXNG returned no results and reported engines that did not answer: %s", searxngUnresponsive(doc.Unresponsive))
	}
	return results, nil
}

// searxngUnresponsive renders the instance's unresponsive_engines list, whose
// entries are [engine, reason] pairs, as "engine (reason), ...".
func searxngUnresponsive(entries []json.RawMessage) string {
	const maxListed = 8
	var parts []string
	for _, raw := range entries {
		if len(parts) == maxListed {
			parts = append(parts, fmt.Sprintf("and %d more", len(entries)-maxListed))
			break
		}
		var pair []any
		if json.Unmarshal(raw, &pair) != nil || len(pair) == 0 {
			continue
		}
		name := truncateRunes(fmt.Sprint(pair[0]), 40)
		if len(pair) > 1 {
			name += " (" + truncateRunes(fmt.Sprint(pair[1]), 80) + ")"
		}
		parts = append(parts, name)
	}
	return strings.Join(parts, ", ")
}

// searchBackendTools returns the search tools ARTEX provides itself, for the
// backends the SDK's web_search does not cover.
func searchBackendTools(opts WebSearchOpts) []actool.CoreTool {
	return searxngTools(opts)
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// sdkWebSearch reports whether the SDK's own web_search tool serves the
// selected backend. It must be off when ARTEX provides the tool, or a session
// would hold two tools with the same name.
func sdkWebSearch(opts WebSearchOpts) bool {
	return opts.Enabled && opts.Backend != "deepseek" && opts.Backend != SearxngBackend
}
