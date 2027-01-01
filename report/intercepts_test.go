package report

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
)

func readInterceptCSV(t *testing.T, records ...*db.InterceptDetail) [][]string {
	t.Helper()
	var buf bytes.Buffer
	out := NewInterceptCSV(&buf)
	for _, record := range records {
		if err := out.Write(record); err != nil {
			t.Fatal(err)
		}
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	body, ok := strings.CutPrefix(buf.String(), "\xEF\xBB\xBF")
	if !ok {
		t.Fatal("missing BOM")
	}
	rows, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestInterceptCSV(t *testing.T) {
	requested := time.Date(2026, 3, 1, 9, 0, 0, 0, time.FixedZone("KST", 9*3600))
	decided := requested.Add(time.Minute)
	task := "42"
	record := &db.InterceptDetail{Audit: &db.InterceptAudit{ExecutionStatus: "not_executed", RuleName: "deleted rule"}}
	record.ID = 7
	record.CreatedAt, record.DecidedAt = requested, &decided
	record.Status, record.DecisionSource = "denied", "rule"
	record.DecidedBy = "human"
	record.ToolName = "bash"
	record.ToolInput = json.RawMessage(`{"command":"echo \"a,b\""}`)
	record.Reason = "=HYPERLINK(\"http://x\")\nsecond line"
	record.TaskID = &task

	rows := readInterceptCSV(t, record)
	want := []string{"7", "2026-03-01T00:00:00Z", "2026-03-01T00:01:00Z", "denied", "rule", "bash",
		`{"command":"echo \"a,b\""}`, "deleted rule", "'=HYPERLINK(\"http://x\")\nsecond line", "42", "", "", "not_executed", "human"}
	if len(rows) != 2 || strings.Join(rows[1], "|") != strings.Join(want, "|") {
		t.Fatalf("got %q\nwant %q", rows, want)
	}
	if len(rows[0]) != len(want) || rows[0][1] != "Requested at" {
		t.Fatalf("header %q", rows[0])
	}
}

func TestPlainCell(t *testing.T) {
	for _, start := range []string{"=", "+", "-", "@", "\t", "\r", "\n"} {
		if got := plainCell(start + "1+1"); got != "'"+start+"1+1" {
			t.Errorf("%q was not neutralised: %q", start+"1+1", got)
		}
	}
	for _, value := range []string{"", "echo =1", "42", "한국어"} {
		if got := plainCell(value); got != value {
			t.Errorf("plain text %q changed to %q", value, got)
		}
	}
}

func TestInterceptCSVEmpty(t *testing.T) {
	rows := readInterceptCSV(t)
	if len(rows) != 1 {
		t.Fatalf("want header only, got %q", rows)
	}
	for _, cell := range rows[0] {
		if cell == "" {
			t.Fatalf("empty header %q", rows[0])
		}
	}
}

func TestSummaryNeverExportsFreeTextCodes(t *testing.T) {
	record := new(db.InterceptDetail)
	record.Status = "=private-status"
	record.DecisionSource = "private-source"
	record.DecidedBy = "private-actor"
	record.ToolInput = json.RawMessage(`{"secret":"private-input"}`)
	summary := SummarizeApproval(record)
	if summary.Status != "unknown" || summary.DecisionSource != "unknown" || summary.DecidedBy != "unknown" {
		t.Fatalf("unexpected fields in summary: %#v", summary)
	}
	var buf bytes.Buffer
	writer := NewApprovalSummaryCSV(&buf)
	if err := writer.Write(record); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(buf.String(), "\xef\xbb\xbf"))).ReadAll()
	if err != nil || len(rows) != 2 || len(rows[0]) != 6 || rows[0][1] != "Requested at" || strings.Contains(buf.String(), "private") {
		t.Fatalf("summary %q, %v", buf.String(), err)
	}
}
