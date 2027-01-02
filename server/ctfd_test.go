package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newMockCTFdServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<form><input type="hidden" name="nonce" value="nonce-login-123"></form>`))
	})
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.FormValue("name") == "alice" && r.FormValue("password") == "secret" && r.FormValue("nonce") == "nonce-login-123" {
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "ctfd-sess-ok", Path: "/"})
			http.Redirect(w, r, "/challenges", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`invalid`))
	})
	mux.HandleFunc("GET /challenges", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<script>var init = {'csrfNonce': "csrf-abc-999"};</script>`))
	})
	isAuthed := func(r *http.Request) bool {
		if r.Header.Get("Authorization") == "Token ctfd_tok_ok" {
			return true
		}
		if c, err := r.Cookie("session"); err == nil && c.Value == "ctfd-sess-ok" {
			return true
		}
		return false
	}
	mux.HandleFunc("GET /api/v1/users/me", func(w http.ResponseWriter, r *http.Request) {
		if !isAuthed(r) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"id": 1, "name": "alice"}})
	})
	mux.HandleFunc("GET /api/v1/challenges", func(w http.ResponseWriter, r *http.Request) {
		if !isAuthed(r) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"data": []map[string]any{
				{"id": 7, "name": "Baby Web", "category": "web", "value": 100, "solved_by_me": false},
			},
		})
	})
	mux.HandleFunc("GET /api/v1/challenges/7", func(w http.ResponseWriter, r *http.Request) {
		if !isAuthed(r) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"data": map[string]any{
				"id":              7,
				"name":            "Baby Web",
				"category":        "web",
				"value":           100,
				"description":     "Find the flag",
				"connection_info": "http://10.0.0.5:8080",
				"files":           []string{"/files/abc/app.py?token=123"},
			},
		})
	})
	mux.HandleFunc("GET /files/abc/app.py", func(w http.ResponseWriter, r *http.Request) {
		if !isAuthed(r) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte("print('hello ctf')\n"))
	})
	mux.HandleFunc("POST /api/v1/challenges/attempt", func(w http.ResponseWriter, r *http.Request) {
		if !isAuthed(r) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Header.Get("Authorization") == "" && r.Header.Get("CSRF-Token") != "csrf-abc-999" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var body struct {
			ChallengeID int    `json:"challenge_id"`
			Submission  string `json:"submission"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		status, msg := "incorrect", "Incorrect"
		if body.Submission == "flag{ok}" {
			status, msg = "correct", "Correct"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"data":    map[string]any{"status": status, "message": msg},
		})
	})
	return httptest.NewServer(mux)
}

func TestCTFdWorkflow(t *testing.T) {
	mock := newMockCTFdServer(t)
	defer mock.Close()

	workDir := t.TempDir()
	srv := &Server{
		m:    &Manager{dir: workDir},
		ctfd: newCTFdManager(),
	}

	// 1. Bad credentials rejected
	badBody, _ := json.Marshal(map[string]any{"url": mock.URL, "mode": "credentials", "username": "alice", "password": "wrong"})
	rec := httptest.NewRecorder()
	srv.ctfdLogin(rec, httptest.NewRequest(http.MethodPost, "/api/ctf/ctfd/login", bytes.NewReader(badBody)))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad login code = %d, want 401", rec.Code)
	}

	// 2. Credential login succeeds
	okBody, _ := json.Marshal(map[string]any{"url": mock.URL, "mode": "credentials", "username": "alice", "password": "secret"})
	rec = httptest.NewRecorder()
	srv.ctfdLogin(rec, httptest.NewRequest(http.MethodPost, "/api/ctf/ctfd/login", bytes.NewReader(okBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("ok login code = %d body=%s", rec.Code, rec.Body.String())
	}
	var loginOut struct {
		SessionID string `json:"session_id"`
		Username  string `json:"username"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &loginOut); err != nil || loginOut.SessionID == "" || loginOut.Username != "alice" {
		t.Fatalf("unexpected login out: %s", rec.Body.String())
	}

	// 3. Challenges list
	rec = httptest.NewRecorder()
	srv.ctfdChallenges(rec, httptest.NewRequest(http.MethodGet, "/api/ctf/ctfd/challenges?session_id="+loginOut.SessionID, nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Baby Web") {
		t.Fatalf("challenges = %d %s", rec.Code, rec.Body.String())
	}

	// 4. Download attachment into workspace/ctf/<slug>
	dlBody, _ := json.Marshal(map[string]any{
		"session_id":     loginOut.SessionID,
		"challenge_id":   7,
		"challenge_name": "Baby Web",
		"files":          []string{"/files/abc/app.py?token=123"},
	})
	rec = httptest.NewRecorder()
	srv.ctfdDownloadFiles(rec, httptest.NewRequest(http.MethodPost, "/api/ctf/ctfd/download", bytes.NewReader(dlBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("download code = %d body=%s", rec.Code, rec.Body.String())
	}
	saved, err := os.ReadFile(filepath.Join(workDir, "ctf", "7-baby-web", "app.py"))
	if err != nil || string(saved) != "print('hello ctf')\n" {
		t.Fatalf("downloaded file mismatch: err=%v content=%q", err, string(saved))
	}

	// 5. Reject cross-origin file URL
	crossBody, _ := json.Marshal(map[string]any{
		"session_id":     loginOut.SessionID,
		"challenge_id":   7,
		"challenge_name": "Baby Web",
		"files":          []string{"https://evil.example.com/payload.bin"},
	})
	rec = httptest.NewRecorder()
	srv.ctfdDownloadFiles(rec, httptest.NewRequest(http.MethodPost, "/api/ctf/ctfd/download", bytes.NewReader(crossBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("cross-origin code = %d, want 400", rec.Code)
	}

	// 6. Submit flag (correct)
	subBody, _ := json.Marshal(map[string]any{
		"session_id":   loginOut.SessionID,
		"challenge_id": 7,
		"submission":   "flag{ok}",
	})
	rec = httptest.NewRecorder()
	srv.ctfdSubmitFlag(rec, httptest.NewRequest(http.MethodPost, "/api/ctf/ctfd/submit", bytes.NewReader(subBody)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"correct"`) {
		t.Fatalf("submit = %d %s", rec.Code, rec.Body.String())
	}

	// 7. Token login
	tokBody, _ := json.Marshal(map[string]any{"url": mock.URL, "mode": "token", "token": "ctfd_tok_ok"})
	rec = httptest.NewRecorder()
	srv.ctfdLogin(rec, httptest.NewRequest(http.MethodPost, "/api/ctf/ctfd/login", bytes.NewReader(tokBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("token login = %d %s", rec.Code, rec.Body.String())
	}
}
