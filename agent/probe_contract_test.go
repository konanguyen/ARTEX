package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func newContractShop(t *testing.T) *probeShop {
	t.Helper()
	s := &probeShop{probeRun: newProbeRun(t)}
	fail := func(w http.ResponseWriter, status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	detail := func(field, message string) map[string]any {
		return map[string]any{"detail": []any{map[string]any{"loc": []any{"body", field}, "msg": message}}, "trace": contractWord() + "9"}
	}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.n++
		n := s.n
		s.last = append(s.last, string(raw))
		s.mu.Unlock()
		var in map[string]any
		_ = json.Unmarshal(raw, &in)
		email, isText := in["email"].(string)
		switch r.URL.Path {
		case "/signup", "/once", "/strict", "/tired":
			if _, has := in["email"]; !has {
				fail(w, 422, detail("email", "field required"))
				return
			}
			if !isText {
				fail(w, 422, detail("email", "str type expected"))
				return
			}
			if _, isObject := in["age"].(map[string]any); isObject {
				http.Error(w, "boom", 500)
				return
			}
			if role, has := in["role"]; has && role != "user" && role != "admin" {
				fail(w, 422, detail("role", fmt.Sprintf("%v is not one of user, admin", role)))
				return
			}
			if owner, has := in["owner"]; has {
				if _, isObject := owner.(map[string]any); isObject {
					fail(w, 422, detail("owner", "str type expected"))
					return
				}
			}
			for name := range in {
				if r.URL.Path == "/strict" && !slices.Contains([]string{"email", "age", "note", "role", "password"}, name) {
					fail(w, 400, map[string]any{"error": `json: unknown field "` + name + `"`})
					return
				}
			}
			if r.URL.Path == "/once" && n > 1 {
				fail(w, 409, map[string]any{"error": email + " is taken"})
				return
			}
			if r.URL.Path == "/tired" && n > 6 {
				fail(w, 402, map[string]any{"error": "quota used up"})
				return
			}
			fail(w, 201, map[string]any{"id": n * 7919, "created": "2026-01-02T03:04:05Z", "received": in})
		case "/nested":
			user, _ := in["user"].(map[string]any)
			if _, has := user["name"]; !has {
				fail(w, 422, detail("name", "field required"))
				return
			}
			fail(w, 200, map[string]any{"ok": true})
		case "/graphqlish":
			if !isText {
				fail(w, 200, map[string]any{"errors": []any{r.URL.Query().Get("as") + " is required"}})
				return
			}
			fail(w, 200, map[string]any{"data": map[string]any{"ok": true}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func TestProbeBodyContract(t *testing.T) {
	s := newContractShop(t)
	out, _, err := callProbeTool[contractOutput](t, context.Background(), s.ts.probeBodyContractTool(), map[string]any{
		"request": map[string]any{
			"method":  "POST",
			"url":     s.srv.URL + "/signup",
			"headers": []map[string]string{{"name": "Content-Type", "value": "application/json"}},
			"body":    `{"email":"a@b.c","age":20,"note":"hi"}`,
		},
		"candidates":      []string{"role", "owner", "bogus"},
		"allow_mutations": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	byField := map[string]*contractRow{}
	for _, row := range out.Fields {
		byField[row.Field] = row
	}
	if !slices.Contains(byField["email"].Labels, "REQUIRED") || !slices.Contains(byField["email"].Labels, "TYPE_VALIDATED") {
		t.Fatalf("email labels = %v, want REQUIRED and TYPE_VALIDATED", byField["email"].Labels)
	}
	if !slices.Contains(byField["note"].Labels, "NOT_REQUIRED") {
		t.Fatalf("note labels = %v, want NOT_REQUIRED", byField["note"].Labels)
	}
	byCand := map[string]*contractRow{}
	for _, row := range out.Candidates {
		byCand[row.Field] = row
	}
	if !slices.Contains(byCand["role"].Labels, "RECOGNIZED") {
		t.Fatalf("role labels = %v, want RECOGNIZED", byCand["role"].Labels)
	}
	if !slices.Contains(byCand["owner"].Labels, "RECOGNIZED") {
		t.Fatalf("owner labels = %v, want RECOGNIZED", byCand["owner"].Labels)
	}
	if !slices.Contains(byCand["bogus"].Labels, "IGNORED") {
		t.Fatalf("bogus labels = %v, want IGNORED", byCand["bogus"].Labels)
	}
}

func TestProbeBodyContractStrictAndOnce(t *testing.T) {
	s := newContractShop(t)
	out, _, err := callProbeTool[contractOutput](t, context.Background(), s.ts.probeBodyContractTool(), map[string]any{
		"request": map[string]any{
			"method":  "POST",
			"url":     s.srv.URL + "/strict",
			"headers": []map[string]string{{"name": "Content-Type", "value": "application/json"}},
			"body":    `{"email":"a@b.c"}`,
		},
		"candidates":      []string{"bogus"},
		"allow_mutations": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Candidates) != 1 || !slices.Contains(out.Candidates[0].Labels, "REJECTED") {
		t.Fatalf("strict candidate labels = %+v, want REJECTED", out.Candidates)
	}
}

func TestProbeBodyContractNested(t *testing.T) {
	s := newContractShop(t)
	out, _, err := callProbeTool[contractOutput](t, context.Background(), s.ts.probeBodyContractTool(), map[string]any{
		"request": map[string]any{
			"method":  "POST",
			"url":     s.srv.URL + "/nested",
			"headers": []map[string]string{{"name": "Content-Type", "value": "application/json"}},
			"body":    `{"user":{"name":"alice"}}`,
		},
		"object":          "user",
		"allow_mutations": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Fields) != 1 || !slices.Contains(out.Fields[0].Labels, "REQUIRED") {
		t.Fatalf("nested field labels = %+v, want REQUIRED", out.Fields)
	}
}

func TestProbeBodyContractHidesSecrets(t *testing.T) {
	s := newContractShop(t)
	_, rawText, err := callProbeTool[contractOutput](t, context.Background(), s.ts.probeBodyContractTool(), map[string]any{
		"request": map[string]any{
			"method":  "POST",
			"url":     s.srv.URL + "/signup",
			"headers": []map[string]string{{"name": "Content-Type", "value": "application/json"}},
			"body":    `{"email":"a@b.c","password":"super-secret-password-999"}`,
		},
		"allow_mutations": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rawText, "super-secret-password-999") {
		t.Fatalf("password leaked in probe_body_contract output: %s", rawText)
	}
}

func TestProbeBodyContractEdgeCases(t *testing.T) {
	s := newContractShop(t)
	tool := s.ts.probeBodyContractTool()
	ctx := context.Background()

	// DELETE refused
	if _, _, err := callProbeTool[contractOutput](t, ctx, tool, map[string]any{
		"request": map[string]any{
			"method": "DELETE",
			"url":    s.srv.URL + "/signup",
			"body":   `{"email":"a@b.c"}`,
		},
		"allow_mutations": true,
	}); err == nil {
		t.Fatal("expected refusal for DELETE")
	}

	// Base changed on /tired
	out, _, err := callProbeTool[contractOutput](t, ctx, tool, map[string]any{
		"request": map[string]any{
			"method":  "POST",
			"url":     s.srv.URL + "/tired",
			"headers": []map[string]string{{"name": "Content-Type", "value": "application/json"}},
			"body":    `{"email":"a@b.c","age":20,"note":"hi"}`,
		},
		"allow_mutations": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !out.BaseChanged {
		t.Fatalf("expected BaseChanged=true when endpoint started returning 402")
	}
}
