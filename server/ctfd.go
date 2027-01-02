package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	ctfdSessionTTL      = 12 * time.Hour
	ctfdHTTPTimeout     = 30 * time.Second
	ctfdMaxJSONBytes    = 8 << 20   // 8 MiB
	ctfdMaxFileBytes    = 100 << 20 // 100 MiB per challenge attachment
	ctfdMaxFilesPerCall = 32
)

var (
	reCTFdNonceInput1 = regexp.MustCompile(`(?is)<input[^>]*name=["']nonce["'][^>]*value=["']([^"']+)["']`)
	reCTFdNonceInput2 = regexp.MustCompile(`(?is)<input[^>]*value=["']([^"']+)["'][^>]*name=["']nonce["']`)
	reCTFdCSRFJS      = regexp.MustCompile(`(?s)['"]csrfNonce['"]\s*:\s*['"]([^'"]+)['"]`)
)

type ctfdSession struct {
	id        string
	baseURL   string
	parsedURL *url.URL
	authMode  string // "credentials" | "token"
	token     string
	csrfNonce string
	username  string
	client    *http.Client
	createdAt time.Time
	mu        sync.Mutex
}

type ctfdManager struct {
	mu       sync.Mutex
	sessions map[string]*ctfdSession
}

func newCTFdManager() *ctfdManager {
	return &ctfdManager{sessions: map[string]*ctfdSession{}}
}

func (m *ctfdManager) pruneLocked(now time.Time) {
	for id, s := range m.sessions {
		if now.Sub(s.createdAt) > ctfdSessionTTL {
			delete(m.sessions, id)
		}
	}
}

func (m *ctfdManager) put(s *ctfdSession) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(time.Now())
	m.sessions[s.id] = s
}

func (m *ctfdManager) get(id string) (*ctfdSession, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(time.Now())
	s, ok := m.sessions[id]
	return s, ok
}

func (m *ctfdManager) delete(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, strings.TrimSpace(id))
}

func normalizeCTFdBaseURL(raw string) (*url.URL, string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, "", errors.New("CTFd URL is required")
	}
	if strings.ContainsAny(trimmed, "\r\n\x00") {
		return nil, "", errors.New("CTFd URL contains invalid control characters")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, "", fmt.Errorf("invalid CTFd URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, "", errors.New("CTFd URL must use http or https")
	}
	if u.Host == "" {
		return nil, "", errors.New("CTFd URL must include a host")
	}
	if u.User != nil {
		return nil, "", errors.New("CTFd URL must not contain embedded credentials")
	}
	u.RawQuery = ""
	u.Fragment = ""
	u.Path = strings.TrimRight(u.Path, "/")
	return u, u.String(), nil
}

func newCTFdHTTPClient(base *url.URL) (*http.Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Jar:     jar,
		Timeout: ctfdHTTPTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if !strings.EqualFold(req.URL.Host, base.Host) {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}, nil
}

func extractCTFdNonce(body []byte) string {
	for _, re := range []*regexp.Regexp{reCTFdNonceInput1, reCTFdNonceInput2, reCTFdCSRFJS} {
		if m := re.FindSubmatch(body); len(m) == 2 {
			return strings.TrimSpace(string(m[1]))
		}
	}
	return ""
}

func (s *ctfdSession) doRequest(ctx context.Context, method, fullURL string, body io.Reader, contentType string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, fullURL, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if s.authMode == "token" {
		req.Header.Set("Authorization", "Token "+s.token)
	} else {
		s.mu.Lock()
		nonce := s.csrfNonce
		s.mu.Unlock()
		if nonce != "" && method != http.MethodGet && method != http.MethodHead {
			req.Header.Set("CSRF-Token", nonce)
		}
	}
	return s.client.Do(req)
}

func (s *ctfdSession) refreshNonce(ctx context.Context) string {
	resp, err := s.doRequest(ctx, http.MethodGet, s.baseURL+"/challenges", nil, "")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, ctfdMaxJSONBytes))
	if nonce := extractCTFdNonce(raw); nonce != "" {
		s.mu.Lock()
		s.csrfNonce = nonce
		s.mu.Unlock()
		return nonce
	}
	return ""
}

func (s *ctfdSession) verifyUser(ctx context.Context) (string, error) {
	resp, err := s.doRequest(ctx, http.MethodGet, s.baseURL+"/api/v1/users/me", nil, "")
	if err != nil {
		return "", err
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, ctfdMaxJSONBytes))
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		var env struct {
			Success bool `json:"success"`
			Data    struct {
				Name string `json:"name"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &env) == nil && env.Success {
			return env.Data.Name, nil
		}
		return "", errors.New("CTFd authentication failed")
	}
	if resp.StatusCode == http.StatusNotFound {
		// Fallback for CTFd instances where /api/v1/users/me is unavailable.
		cResp, cErr := s.doRequest(ctx, http.MethodGet, s.baseURL+"/api/v1/challenges", nil, "")
		if cErr != nil {
			return "", cErr
		}
		cRaw, _ := io.ReadAll(io.LimitReader(cResp.Body, ctfdMaxJSONBytes))
		_ = cResp.Body.Close()
		var env struct {
			Success bool `json:"success"`
		}
		if cResp.StatusCode == http.StatusOK && json.Unmarshal(cRaw, &env) == nil && env.Success {
			return "", nil
		}
	}
	return "", fmt.Errorf("CTFd authentication failed (HTTP %d)", resp.StatusCode)
}

func randomCTFdSessionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// POST /api/ctf/ctfd/login
func (s *Server) ctfdLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL      string `json:"url"`
		Mode     string `json:"mode"` // "credentials" | "token"
		Username string `json:"username"`
		Password string `json:"password"`
		Token    string `json:"token"`
	}
	if err := decode(w, r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	parsed, baseURL, err := normalizeCTFdBaseURL(req.URL)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		if strings.TrimSpace(req.Token) != "" {
			mode = "token"
		} else {
			mode = "credentials"
		}
	}
	client, err := newCTFdHTTPClient(parsed)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	id, err := randomCTFdSessionID()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	sess := &ctfdSession{
		id:        id,
		baseURL:   baseURL,
		parsedURL: parsed,
		authMode:  mode,
		client:    client,
		createdAt: time.Now(),
	}

	ctx := r.Context()
	switch mode {
	case "token":
		tok := strings.TrimSpace(req.Token)
		if tok == "" {
			writeErr(w, 400, "CTFd access token is required")
			return
		}
		sess.token = tok
		name, err := sess.verifyUser(ctx)
		if err != nil {
			writeErr(w, 401, err.Error())
			return
		}
		sess.username = name
	case "credentials":
		user := strings.TrimSpace(req.Username)
		if user == "" || req.Password == "" {
			writeErr(w, 400, "username and password are required")
			return
		}
		loginResp, err := sess.doRequest(ctx, http.MethodGet, baseURL+"/login", nil, "")
		if err != nil {
			writeErr(w, 502, "failed to reach CTFd login page: "+err.Error())
			return
		}
		loginHTML, _ := io.ReadAll(io.LimitReader(loginResp.Body, ctfdMaxJSONBytes))
		_ = loginResp.Body.Close()
		nonce := extractCTFdNonce(loginHTML)

		form := url.Values{}
		form.Set("name", user)
		form.Set("password", req.Password)
		if nonce != "" {
			form.Set("nonce", nonce)
		}
		postResp, err := sess.doRequest(ctx, http.MethodPost, baseURL+"/login", strings.NewReader(form.Encode()), "application/x-www-form-urlencoded")
		if err != nil {
			writeErr(w, 502, "CTFd login request failed: "+err.Error())
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(postResp.Body, 1<<20))
		_ = postResp.Body.Close()

		name, err := sess.verifyUser(ctx)
		if err != nil {
			writeErr(w, 401, "invalid CTFd username or password")
			return
		}
		if name != "" {
			sess.username = name
		} else {
			sess.username = user
		}
		sess.refreshNonce(ctx)
	default:
		writeErr(w, 400, "invalid auth mode (use credentials or token)")
		return
	}

	s.ctfd.put(sess)
	writeJSON(w, 200, map[string]any{
		"session_id": sess.id,
		"url":        sess.baseURL,
		"username":   sess.username,
		"auth_mode":  sess.authMode,
	})
}

// POST /api/ctf/ctfd/logout
func (s *Server) ctfdLogout(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SessionID string `json:"session_id"`
	}
	if err := decode(w, r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.ctfd.delete(req.SessionID)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) requireCTFdSession(w http.ResponseWriter, r *http.Request, sessionID string) (*ctfdSession, bool) {
	if sessionID == "" {
		sessionID = r.URL.Query().Get("session_id")
	}
	sess, ok := s.ctfd.get(sessionID)
	if !ok {
		writeErr(w, 401, "CTFd session expired or not found; sign in again")
		return nil, false
	}
	return sess, true
}

// GET /api/ctf/ctfd/challenges?session_id=...
func (s *Server) ctfdChallenges(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireCTFdSession(w, r, "")
	if !ok {
		return
	}
	resp, err := sess.doRequest(r.Context(), http.MethodGet, sess.baseURL+"/api/v1/challenges", nil, "")
	if err != nil {
		writeErr(w, 502, "failed to fetch CTFd challenges: "+err.Error())
		return
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, ctfdMaxJSONBytes))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		writeErr(w, 401, "CTFd session unauthorized; sign in again")
		return
	}
	if resp.StatusCode != http.StatusOK {
		writeErr(w, 502, fmt.Sprintf("CTFd returned HTTP %d", resp.StatusCode))
		return
	}
	var env struct {
		Success bool              `json:"success"`
		Data    []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || !env.Success {
		writeErr(w, 502, "unexpected CTFd challenges response")
		return
	}
	writeJSON(w, 200, map[string]any{"challenges": env.Data})
}

// GET /api/ctf/ctfd/challenges/{id}?session_id=...
func (s *Server) ctfdChallengeDetail(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.requireCTFdSession(w, r, "")
	if !ok {
		return
	}
	cid, err := strconv.Atoi(strings.TrimSpace(r.PathValue("id")))
	if err != nil || cid <= 0 {
		writeErr(w, 400, "invalid challenge id")
		return
	}
	resp, err := sess.doRequest(r.Context(), http.MethodGet, fmt.Sprintf("%s/api/v1/challenges/%d", sess.baseURL, cid), nil, "")
	if err != nil {
		writeErr(w, 502, "failed to fetch challenge detail: "+err.Error())
		return
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, ctfdMaxJSONBytes))
	if resp.StatusCode != http.StatusOK {
		writeErr(w, 502, fmt.Sprintf("CTFd returned HTTP %d", resp.StatusCode))
		return
	}
	var env struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || !env.Success {
		writeErr(w, 502, "unexpected CTFd challenge detail response")
		return
	}
	writeJSON(w, 200, map[string]any{"challenge": env.Data})
}

func sanitizeCTFdSlug(id int, name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		case r == '-' || r == '_' || r == ' ':
			if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
				b.WriteByte('-')
			}
		}
		if b.Len() >= 48 {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		slug = "challenge"
	}
	if id > 0 {
		return fmt.Sprintf("%d-%s", id, slug)
	}
	return slug
}

// POST /api/ctf/ctfd/download
func (s *Server) ctfdDownloadFiles(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SessionID     string   `json:"session_id"`
		ChallengeID   int      `json:"challenge_id"`
		ChallengeName string   `json:"challenge_name"`
		Files         []string `json:"files"`
	}
	if err := decode(w, r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	sess, ok := s.requireCTFdSession(w, r, req.SessionID)
	if !ok {
		return
	}
	if len(req.Files) == 0 {
		writeJSON(w, 200, map[string]any{"dir": "", "files": []any{}})
		return
	}
	if len(req.Files) > ctfdMaxFilesPerCall {
		writeErr(w, 400, "too many challenge files")
		return
	}
	if s.m == nil || strings.TrimSpace(s.m.dir) == "" {
		writeErr(w, 500, "workspace directory unavailable")
		return
	}
	slug := sanitizeCTFdSlug(req.ChallengeID, req.ChallengeName)
	relDir := filepath.ToSlash(filepath.Join("ctf", slug))
	targetDir := filepath.Join(s.m.dir, "ctf", slug)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		writeErr(w, 500, "failed to create challenge directory: "+err.Error())
		return
	}

	type downloadedFile struct {
		Name string `json:"name"`
		Path string `json:"path"`
		Size int64  `json:"size"`
	}
	var out []downloadedFile
	usedNames := map[string]int{}

	for i, rawFile := range req.Files {
		ref, err := url.Parse(strings.TrimSpace(rawFile))
		if err != nil {
			writeErr(w, 400, "invalid file URL")
			return
		}
		resolved := sess.parsedURL.ResolveReference(ref)
		if !strings.EqualFold(resolved.Scheme, sess.parsedURL.Scheme) || !strings.EqualFold(resolved.Host, sess.parsedURL.Host) {
			writeErr(w, 400, "refusing cross-origin challenge file URL")
			return
		}
		base := path.Base(resolved.Path)
		base = filepath.Base(base)
		if base == "" || base == "." || base == ".." || base == "/" {
			base = fmt.Sprintf("attachment_%d", i+1)
		}
		if count := usedNames[base]; count > 0 {
			ext := filepath.Ext(base)
			stem := strings.TrimSuffix(base, ext)
			base = fmt.Sprintf("%s_%d%s", stem, count, ext)
		}
		usedNames[base]++

		resp, err := sess.doRequest(r.Context(), http.MethodGet, resolved.String(), nil, "")
		if err != nil {
			writeErr(w, 502, fmt.Sprintf("failed to download %s: %v", base, err))
			return
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			writeErr(w, 502, fmt.Sprintf("failed to download %s: HTTP %d", base, resp.StatusCode))
			return
		}

		destPath := filepath.Join(targetDir, base)
		f, err := os.Create(destPath)
		if err != nil {
			_ = resp.Body.Close()
			writeErr(w, 500, "failed to save attachment: "+err.Error())
			return
		}
		n, copyErr := io.Copy(f, io.LimitReader(resp.Body, ctfdMaxFileBytes+1))
		closeErr := f.Close()
		_ = resp.Body.Close()
		if copyErr != nil || closeErr != nil {
			_ = os.Remove(destPath)
			writeErr(w, 500, "failed while writing attachment")
			return
		}
		if n > ctfdMaxFileBytes {
			_ = os.Remove(destPath)
			writeErr(w, 413, fmt.Sprintf("attachment %s exceeds 100 MiB limit", base))
			return
		}
		out = append(out, downloadedFile{
			Name: base,
			Path: filepath.ToSlash(filepath.Join(relDir, base)),
			Size: n,
		})
	}

	writeJSON(w, 200, map[string]any{
		"dir":   relDir,
		"files": out,
	})
}

// POST /api/ctf/ctfd/submit
func (s *Server) ctfdSubmitFlag(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SessionID   string `json:"session_id"`
		ChallengeID int    `json:"challenge_id"`
		Submission  string `json:"submission"`
	}
	if err := decode(w, r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	sess, ok := s.requireCTFdSession(w, r, req.SessionID)
	if !ok {
		return
	}
	if req.ChallengeID <= 0 || strings.TrimSpace(req.Submission) == "" {
		writeErr(w, 400, "challenge_id and submission are required")
		return
	}
	if sess.authMode == "credentials" {
		sess.mu.Lock()
		hasNonce := sess.csrfNonce != ""
		sess.mu.Unlock()
		if !hasNonce {
			sess.refreshNonce(r.Context())
		}
	}
	payload, _ := json.Marshal(map[string]any{
		"challenge_id": req.ChallengeID,
		"submission":   strings.TrimSpace(req.Submission),
	})
	resp, err := sess.doRequest(r.Context(), http.MethodPost, sess.baseURL+"/api/v1/challenges/attempt", bytes.NewReader(payload), "application/json")
	if err != nil {
		writeErr(w, 502, "failed to submit flag to CTFd: "+err.Error())
		return
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, ctfdMaxJSONBytes))
	if resp.StatusCode != http.StatusOK {
		writeErr(w, 502, fmt.Sprintf("CTFd returned HTTP %d", resp.StatusCode))
		return
	}
	var env struct {
		Success bool `json:"success"`
		Data    struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || !env.Success {
		writeErr(w, 502, "unexpected CTFd attempt response")
		return
	}
	writeJSON(w, 200, map[string]any{
		"status":  env.Data.Status,
		"message": env.Data.Message,
	})
}
