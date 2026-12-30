package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

func TestIngestOpenAPISurface(t *testing.T) {
	rawDB := testDB(t)
	defer rawDB.Close()
	store := rawDB.Assets()

	const taskID int64 = 999
	if _, err := store.AddAgentScope(taskID, "root_domain", "api.example.test", "test", "test"); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	specPath := filepath.Join(dir, "openapi.json")
	spec := `{
  "openapi": "3.0.3",
  "info": {"title": "Shop API", "version": "1.0"},
  "servers": [{"url": "https://api.example.test/v1"}],
  "components": {
    "securitySchemes": {
      "bearerAuth": {"type": "http", "scheme": "bearer"}
    }
  },
  "security": [{"bearerAuth": []}],
  "paths": {
    "/users": {
      "get": {
        "operationId": "listUsers",
        "responses": {
          "200": {
            "description": "ok",
            "content": {
              "application/json": {
                "schema": {
                  "type": "object",
                  "properties": {
                    "id": {"type": "integer", "readOnly": true},
                    "role": {"type": "string"}
                  }
                }
              }
            }
          }
        }
      },
      "post": {
        "operationId": "createUser",
        "requestBody": {
          "content": {
            "application/json": {
              "schema": {
                "type": "object",
                "properties": {
                  "email": {"type": "string"}
                }
              }
            }
          }
        },
        "responses": {"201": {"description": "created"}}
      }
    },
    "/health": {
      "get": {
        "security": [],
        "responses": {"200": {"description": "ok"}}
      }
    }
  }
}`
	if err := os.WriteFile(specPath, []byte(spec), 0o600); err != nil {
		t.Fatal(err)
	}

	ts := &ToolSet{as: store, taskID: taskID}
	tool := ts.ingestOpenAPISurface()

	in, _ := json.Marshal(map[string]any{
		"path":       "openapi.json",
		"target_url": "https://api.example.test",
	})
	res, err := tool.Call(context.Background(), in, &actool.ToolContext{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	text := resultText(res)
	if res.IsError {
		t.Fatalf("unexpected error: %s", text)
	}
	_, body, framed := strings.Cut(text, "field="+ingestOpenAPITool+"]]\n")
	body, _, closed := strings.Cut(body, "\n"+dataClosePrefix)
	if !framed || !closed {
		t.Fatalf("unframed result: %s", text)
	}
	var out struct {
		TargetHost       string        `json:"target_host"`
		BaseURL          string        `json:"base_url"`
		Title            string        `json:"title"`
		OperationsTotal  int           `json:"operations_total"`
		OperationsPublic int           `json:"operations_without_auth"`
		OperationsWrite  int           `json:"operations_write"`
		Hints            []openAPIHint `json:"hints"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	if out.TargetHost != "api.example.test" || out.BaseURL != "https://api.example.test/v1" || out.Title != "Shop API" {
		t.Errorf("unexpected meta: %+v", out)
	}
	if out.OperationsTotal != 3 || out.OperationsPublic != 1 || out.OperationsWrite != 1 {
		t.Errorf("unexpected counts: %+v", out)
	}
	if len(out.Hints) != 1 || out.Hints[0].URL != "https://api.example.test/v1/users" || !strings.Contains(strings.Join(out.Hints[0].Candidates, ","), "role") {
		t.Errorf("unexpected hints: %+v", out.Hints)
	}

	// Out-of-scope target_url must be refused.
	badIn, _ := json.Marshal(map[string]any{
		"path":       "openapi.json",
		"target_url": "https://other.example.test",
	})
	badRes, err := tool.Call(context.Background(), badIn, &actool.ToolContext{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if !badRes.IsError || !strings.Contains(resultText(badRes), "not in the task's declared scope") {
		t.Errorf("expected out-of-scope error, got: %s", resultText(badRes))
	}

	// Path traversal must be refused.
	travIn, _ := json.Marshal(map[string]any{
		"path":       "../secret.json",
		"target_url": "https://api.example.test",
	})
	travRes, err := tool.Call(context.Background(), travIn, &actool.ToolContext{WorkingDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if !travRes.IsError || !strings.Contains(resultText(travRes), "working directory") {
		t.Errorf("expected path traversal error, got: %s", resultText(travRes))
	}
}
