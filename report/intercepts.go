package report

import (
	"encoding/csv"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
)

var interceptCSVColumns = []string{
	"Requested at", "Decided at", "Status", "Source", "Tool", "Parameters",
	"Rule", "Reason", "Task", "Conversation", "Agent", "Execution",
	"Decided by", // appended last so existing column positions keep working
}

var approvalSummaryCSVColumns = []string{
	"Requested at", "Decided at", "Status", "Source", "Decided by",
}

// ApprovalSummary is a closed export schema. Never embed the source row or audit.
// Older imported rows may have free text even in fields that are normally enums.
type ApprovalSummary struct {
	ID             int64      `json:"id"`
	CreatedAt      time.Time  `json:"created_at"`
	DecidedAt      *time.Time `json:"decided_at"`
	Status         string     `json:"status"`
	DecisionSource string     `json:"decision_source"`
	DecidedBy      string     `json:"decided_by"`
}

func SummarizeApproval(r *db.InterceptDetail) ApprovalSummary {
	code := func(value string, allowed ...string) string {
		if slices.Contains(allowed, value) {
			return value
		}
		return "unknown"
	}
	return ApprovalSummary{
		ID: r.ID, CreatedAt: r.CreatedAt, DecidedAt: r.DecidedAt,
		Status:         code(r.Status, "pending", "allowed", "denied", "timeout"),
		DecisionSource: code(r.DecisionSource, "model", "rule"),
		DecidedBy:      code(r.DecidedBy, "", "human", "rule", "model", "timeout", "cancelled"),
	}
}

// InterceptCSV writes approval records as CSV rows with a UTF-8 BOM for Excel.
// Headers are in English; status values stay machine-readable.
type InterceptCSV struct {
	w       io.Writer
	csv     *csv.Writer
	started bool
	summary bool
}

func NewInterceptCSV(w io.Writer) *InterceptCSV {
	return &InterceptCSV{w: w, csv: csv.NewWriter(w)}
}

func NewApprovalSummaryCSV(w io.Writer) *InterceptCSV {
	c := NewInterceptCSV(w)
	c.summary = true
	return c
}

func (c *InterceptCSV) start() error {
	if c.started {
		return nil
	}
	c.started = true
	if _, err := io.WriteString(c.w, "\xEF\xBB\xBF"); err != nil {
		return err
	}
	header := []string{"ID"}
	columns := interceptCSVColumns
	if c.summary {
		columns = approvalSummaryCSVColumns
	}
	header = append(header, columns...)
	return c.csv.Write(header)
}

func (c *InterceptCSV) Write(r *db.InterceptDetail) error {
	if err := c.start(); err != nil {
		return err
	}
	if c.summary {
		s := SummarizeApproval(r)
		return c.csv.Write([]string{strconv.FormatInt(s.ID, 10), csvTime(&s.CreatedAt), csvTime(s.DecidedAt), s.Status, s.DecisionSource, s.DecidedBy})
	}
	rule, execution := r.RuleName, ""
	if r.Audit != nil {
		execution = r.Audit.ExecutionStatus
		if rule == "" { // The rule may have been deleted since the decision.
			rule = r.Audit.RuleName
		}
	}
	task, conversation := "", ""
	if r.TaskID != nil {
		task = *r.TaskID
	}
	if r.ConversationID != nil {
		conversation = strconv.FormatInt(*r.ConversationID, 10)
	}
	row := []string{
		strconv.FormatInt(r.ID, 10), csvTime(&r.CreatedAt), csvTime(r.DecidedAt), r.Status, r.DecisionSource,
		r.ToolName, string(r.ToolInput), rule, r.Reason, task, conversation, r.AgentName, execution, r.DecidedBy,
	}
	for i := range row {
		row[i] = plainCell(row[i])
	}
	return c.csv.Write(row)
}

// Close flushes buffered rows. An export without matches still has its header.
func (c *InterceptCSV) Close() error {
	if err := c.start(); err != nil {
		return err
	}
	c.csv.Flush()
	return c.csv.Error()
}

func csvTime(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// plainCell stops a spreadsheet from running recorded text as a formula. Agent and
// target output is untrusted, and an auditor opens this file in Excel.
func plainCell(value string) string {
	if value != "" && strings.ContainsRune("=+-@\t\r\n", rune(value[0])) {
		return "'" + value
	}
	return value
}
