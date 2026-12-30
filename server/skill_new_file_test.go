package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func skillReq(method, name, file string, body any) *http.Request {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, "/api/skills/"+name, &buf)
	req.SetPathValue("name", name)
	if file != "" {
		req.SetPathValue("file", file)
	}
	return req
}

// "New file" sends create=true. A name that is already taken must be refused and
// must not empty the existing file; saving in the editor still overwrites.
func TestFSWriteFileCreateKeepsExistingFile(t *testing.T) {
	root := t.TempDir()
	skillMD := filepath.Join(root, "demo", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skillMD), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillMD, []byte("ORIGINAL"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &Server{skillDir: root}
	for _, tc := range []struct {
		name, file, content string
		create              bool
		status              int
		want                string
	}{
		{"create on an existing file", "SKILL.md", "", true, http.StatusConflict, "ORIGINAL"},
		{"create a new file", "scripts/run.sh", "", true, http.StatusOK, ""},
		{"save the new file", "scripts/run.sh", "echo ok", false, http.StatusOK, "echo ok"},
		{"create again after saving", "scripts/run.sh", "", true, http.StatusConflict, "echo ok"},
		{"create with content", "SKILL.md", "CONTENT", true, http.StatusBadRequest, "ORIGINAL"},
		{"save an existing file", "SKILL.md", "EDITED", false, http.StatusOK, "EDITED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			s.fsWriteFile(rr, skillReq(http.MethodPut, "demo", tc.file, map[string]any{"content": tc.content, "create": tc.create}))
			if rr.Code != tc.status {
				t.Fatalf("status = %d (%s), want %d", rr.Code, rr.Body, tc.status)
			}
			got, err := os.ReadFile(filepath.Join(root, "demo", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("content = %q, want %q", got, tc.want)
			}
		})
	}
}

// A regular file cannot hold other files. That is a conflict with what exists, not
// a server failure.
func TestFSCreateUnderFileConflicts(t *testing.T) {
	root := t.TempDir()
	skillMD := filepath.Join(root, "demo", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skillMD), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillMD, []byte("ORIGINAL"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &Server{skillDir: root}
	check := func(name string, h http.HandlerFunc, req *http.Request) {
		t.Run(name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			h(rr, req)
			if rr.Code != http.StatusConflict {
				t.Errorf("status = %d (%s), want 409", rr.Code, rr.Body)
			}
			if got, err := os.ReadFile(skillMD); err != nil || string(got) != "ORIGINAL" {
				t.Errorf("SKILL.md = %q, %v, want it unchanged", got, err)
			}
		})
	}
	for _, file := range []string{"SKILL.md/note.txt", "SKILL.md/a/b.txt"} {
		check("create "+file, s.fsWriteFile, skillReq(http.MethodPut, "demo", file, map[string]any{"create": true}))
		check("save "+file, s.fsWriteFile, skillReq(http.MethodPut, "demo", file, map[string]any{"content": "x"}))
	}
	for _, dir := range []string{"SKILL.md", "SKILL.md/a", "SKILL.md/a/b"} {
		check("folder "+dir, s.fsCreateDir, skillReq(http.MethodPost, "demo", "", map[string]any{"path": dir}))
	}
}

func TestFSCreateKeepsServerErrorForIOFailure(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder this user cannot write to")
	}
	root := t.TempDir()
	locked := filepath.Join(root, "demo", "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	s := &Server{skillDir: root}
	for _, file := range []string{"locked/note.txt", "locked/a/b.txt"} {
		for _, create := range []bool{true, false} {
			rr := httptest.NewRecorder()
			s.fsWriteFile(rr, skillReq(http.MethodPut, "demo", file, map[string]any{"create": create}))
			if rr.Code != http.StatusInternalServerError {
				t.Errorf("%s create=%v: status = %d (%s), want 500", file, create, rr.Code, rr.Body)
			}
		}
	}
}
