package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	pgdb "github.com/Autumn-27/artex/db"
)

// Exercise the actual archive writer, read-only API and restore transaction.
// No worker or frontend fixtures participate in this round trip.
func TestArchivePreviewReadOnly(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("ARTEX_PG_DSN"))
	if dsn == "" {
		t.Skip("ARTEX_PG_DSN not set")
	}
	d, err := pgdb.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(d.EnsureLLMRecordsTable())
	must(d.EnsureLLMUsageTable())
	task, err := d.CreateTaskWithOptions("preview-private-value", "", pgdb.TaskCreateOptions{})
	must(err)
	defer d.DeleteTask(task.ID)
	other, err := d.CreateTaskWithOptions("other", "", pgdb.TaskCreateOptions{})
	must(err)
	defer d.DeleteTask(other.ID)
	must(d.SetPaused(task.ID, true))
	taskID := fmt.Sprint(task.ID)
	var key int64
	must(d.QueryRow(`INSERT INTO task_scope(task_id,kind,value) VALUES ($1,'keyword','fixture-private-text') RETURNING id`, task.ID).Scan(&key))
	must(d.InsertLLMRecord(&pgdb.LLMRecord{TaskID: taskID, Model: "fixture", SessionID: "fixture", Status: "ok", RawRequest: "private-request"}))
	defer d.Exec(`DELETE FROM llm_records WHERE task_id=$1`, taskID)
	job, err := d.QueueTaskArchive(task.ID)
	must(err)
	defer d.Exec(`DELETE FROM task_archives WHERE id=$1`, job.ID)
	root := t.TempDir()
	s := &Server{m: &Manager{pg: d, dir: root}, jwtKey: []byte("archive-preview-test")}
	token, err := signJWT(s.jwtKey)
	must(err)
	h := s.Handler()
	request := func(auth bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/task-archives/%d/preview", job.ID), nil)
		if auth {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		out := httptest.NewRecorder()
		h.ServeHTTP(out, r)
		return out
	}
	if r := request(false); r.Code != 401 {
		t.Fatalf("anonymous preview %d", r.Code)
	}
	if r := request(true); r.Code != 409 {
		t.Fatalf("queued preview %d", r.Code)
	}
	claimed, err := d.ClaimTaskArchiveJob(t.Context())
	must(err)
	if claimed == nil || claimed.ID != job.ID || claimed.State != pgdb.Archiving {
		t.Fatal("archive not claimed")
	}
	var records bytes.Buffer
	snap, err := d.SnapshotTaskArchiveWithLLMRecords(task.ID, &records)
	must(err)
	payload := t.TempDir()
	filename := filepath.Join(payload, filepath.FromSlash(pgdb.TaskArchiveLLMRecordsPath))
	must(os.MkdirAll(filepath.Dir(filename), 0700))
	must(os.WriteFile(filename, records.Bytes(), 0600))
	path := taskArchivePath(root, job.ID, taskID)
	original, compressed, sum, err := writeTaskArchivePackage(path, payload, snap)
	must(err)
	must(d.CompleteTaskArchive(job.ID, snap, path, sum, original, compressed))
	fingerprint := func() map[string]string {
		state := make(map[string]string)
		must(filepath.WalkDir(root, func(name string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				state[name] = "directory"
				return nil
			}
			contents, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			state[name] = fmt.Sprintf("%x:%d", sha256.Sum256(contents), info.ModTime().UnixNano())
			return nil
		}))
		var row, seq string
		must(d.QueryRow(`SELECT row_to_json(a)::text FROM task_archives a WHERE id=$1`, job.ID).Scan(&row))
		must(d.QueryRow(`SELECT string_agg(sequencename||':'||coalesce(last_value::text,'-'),',' ORDER BY sequencename) FROM pg_sequences WHERE schemaname=current_schema()`).Scan(&seq))
		state["archive"] = row
		state["sequences"] = seq
		return state
	}
	preview := func() pgdb.TaskArchivePreview {
		before := fingerprint()
		r := request(true)
		if r.Code != 200 || strings.Contains(r.Body.String(), "private-") || strings.Contains(r.Body.String(), root) {
			t.Fatalf("unexpected preview %d %s", r.Code, r.Body)
		}
		var result pgdb.TaskArchivePreview
		must(json.Unmarshal(r.Body.Bytes(), &result))
		if !reflect.DeepEqual(before, fingerprint()) {
			t.Fatal("preview changed files, archive state or sequences")
		}
		return result
	}
	clear := preview()
	if clear.Counts["task_scope"] != 1 || clear.Counts["llm_records"] != 1 || !slices.Contains(clear.WriteTables, "task_scope") || len(clear.Conflicts) != 0 {
		t.Fatalf("unexpected initial preview %+v", clear)
	}
	// A corrupt count, missing stream or duplicate ID must not create
	// an optimistic preview. Use the same read-only transaction as the API.
	item, err := d.GetTaskArchive(job.ID)
	must(err)
	for _, fault := range []string{"missing-stream", "duplicate-id", "bad-count", "wrong-stub", "bad-stream-row", "duplicate-stream", "missing-table"} {
		t.Run(fault, func(t *testing.T) {
			before := fingerprint()
			_, err := d.PreviewTaskArchive(t.Context(), item, func(feed func(io.Reader) error) (*pgdb.TaskArchiveSnapshot, error) {
				var invalid pgdb.TaskArchiveSnapshot
				raw, err := json.Marshal(snap)
				if err != nil {
					return nil, err
				}
				if err := json.Unmarshal(raw, &invalid); err != nil {
					return nil, err
				}
				switch fault {
				case "bad-count":
					invalid.DataCounts["task_scope"]++
				case "missing-table":
					delete(invalid.Tables, "tasks")
				case "wrong-stub":
					invalid.ExplorationID++
				case "missing-stream":
					return &invalid, nil
				case "duplicate-id":
					invalid.Tables["task_scope"] = json.RawMessage(`[{"id":7},{"id":7}]`)
					invalid.DataCounts["task_scope"] = 2
				case "bad-stream-row":
					return &invalid, feed(strings.NewReader(`{"id":0}`))
				case "duplicate-stream":
					if err := feed(bytes.NewReader(records.Bytes())); err != nil {
						return nil, err
					}
				}
				return &invalid, feed(bytes.NewReader(records.Bytes()))
			})
			if !errors.Is(err, pgdb.ErrTaskArchiveFormatMismatch) {
				t.Fatalf("bad metadata was accepted or misclassified: %v", err)
			}
			if !reflect.DeepEqual(before, fingerprint()) {
				t.Fatal("preview modified the archive")
			}
		})
	}
	// Another writer takes an ID after the initial preview. The old preview
	// grants no reservation and must never bypass the in-transaction recheck.
	_, err = d.Exec(`INSERT INTO task_scope(id,task_id,kind,value) VALUES($1,$2,'keyword','unrelated')`, key, other.ID)
	must(err)
	collision := preview()
	if len(collision.Conflicts) != 1 || collision.Conflicts[0].Table != "task_scope" || collision.Conflicts[0].Count != 1 || !slices.Equal(collision.Conflicts[0].Examples, []string{fmt.Sprint(key)}) {
		t.Fatalf("collision %+v", collision)
	}
	_, err = d.QueueTaskArchiveRestore(job.ID)
	must(err)
	claimed, err = d.ClaimTaskArchiveJob(t.Context())
	must(err)
	if claimed == nil || claimed.State != pgdb.Restoring {
		t.Fatal("restore not claimed")
	}
	if _, err = d.RestoreTaskArchiveWithLLMRecords(job.ID, snap, 0, bytes.NewReader(records.Bytes())); err == nil {
		t.Fatal("stale preview allowed restore")
	}
	var owner int64
	must(d.QueryRow("SELECT task_id FROM task_scope WHERE id=$1", key).Scan(&owner))
	if owner != other.ID {
		t.Fatal("restore changed the other row")
	}
	must(d.FailTaskArchiveJob(job.ID, pgdb.Restoring, err))
	preview()
	must(os.WriteFile(path, []byte("corrupt"), 0600))
	before := fingerprint()
	if r := request(true); r.Code != 422 || strings.Contains(r.Body.String(), root) {
		t.Fatalf("invalid package %d %s", r.Code, r.Body)
	}
	if !reflect.DeepEqual(before, fingerprint()) {
		t.Fatal("bad package preview mutated data")
	}
}
