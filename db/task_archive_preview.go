package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
)

// TaskArchivePreview is a point-in-time inventory. Existing task and exploration
// stubs are intentional. Other occupied numbers may require remapping or may
// prevent a restore. Only the restore transaction can decide that definitively.
type TaskArchivePreview struct {
	Counts      map[string]int64    `json:"counts"`
	WriteTables []string            `json:"write_tables"`
	Conflicts   []ArchiveIDConflict `json:"conflicts"`
}

type ArchiveIDConflict struct {
	Table    string   `json:"table"`
	Column   string   `json:"column"`
	Count    int64    `json:"count"`
	Examples []string `json:"examples"` // preserve bigint precision in JavaScript
}

// InspectArchive reads the manifest and sends the optional large NDJSON member
// to the visitor once. Neither its contents nor its full list of IDs is retained.
type InspectArchive func(visitRecords func(io.Reader) error) (*TaskArchiveSnapshot, error)

func (d *DB) PreviewTaskArchive(ctx context.Context, item *TaskArchive, inspect InspectArchive) (*TaskArchivePreview, error) {
	if item == nil || (item.State != ArchiveReady && item.State != RestoreFailed) {
		return nil, ErrTaskArchiveState
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	result := &TaskArchivePreview{Counts: map[string]int64{}, Conflicts: []ArchiveIDConflict{}}
	var streamed bool
	var streamCount int64
	snapshot, err := inspect(func(r io.Reader) error {
		if streamed {
			return ErrTaskArchiveFormatMismatch
		}
		streamed = true
		// The exporter writes llm_records in ascending ID order.
		decoder := json.NewDecoder(r)
		var previous int64
		next := func() (int64, error) {
			var row struct {
				ID int64 `json:"id"`
			}
			if err := decoder.Decode(&row); err != nil {
				return 0, err
			}
			if row.ID <= previous {
				return 0, ErrTaskArchiveFormatMismatch
			}
			previous = row.ID
			streamCount++
			return row.ID, nil
		}
		return result.checkIDs(ctx, tx, "llm_records", "id", next)
	})
	if err != nil {
		return nil, err
	}
	if snapshot == nil || snapshot.TaskID != item.TaskID || snapshot.FormatVersion != item.FormatVersion || !IsTaskArchiveFormatSupported(snapshot.FormatVersion) {
		return nil, ErrTaskArchiveFormatMismatch
	}
	if streamed {
		if snapshot.FormatVersion < 2 || len(snapshot.StreamedTables) != 1 || snapshot.StreamedTables["llm_records"] != TaskArchiveLLMRecordsPath || snapshot.DataCounts["llm_records"] != streamCount {
			return nil, ErrTaskArchiveFormatMismatch
		}
	} else if len(snapshot.StreamedTables) > 0 {
		return nil, ErrTaskArchiveFormatMismatch
	}

	var expID int64
	err = tx.QueryRowContext(ctx, `SELECT t.exploration_id FROM task_archives a JOIN tasks t ON a.task_id=t.id
 WHERE a.id=$1 AND a.task_id=$2 AND a.state=$3 AND a.sha256=$4 AND t.archived_at IS NOT NULL AND t.deleted_at IS NOT NULL`,
		item.ID, item.TaskID, item.State, item.SHA256).Scan(&expID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTaskArchiveState
	}
	if err != nil {
		return nil, err
	}
	if expID != snapshot.ExplorationID {
		return nil, ErrTaskArchiveFormatMismatch
	}
	result.WriteTables = archiveSequenceTables(snapshot)
	// Check inline counts before exposing them, including tables without
	// numeric sequences. Traffic lives separately from the database tables.
	for table, count := range snapshot.DataCounts {
		if count < 0 {
			return nil, ErrTaskArchiveFormatMismatch
		}
		if count > 0 {
			if table != "traffic" && len(snapshot.Tables[table]) == 0 {
				return nil, ErrTaskArchiveFormatMismatch
			}
			result.Counts[table] = count
		}
	}
	for table, raw := range snapshot.Tables {
		if slices.Contains(result.WriteTables, table) && !(streamed && table == "llm_records") {
			continue
		}
		var rows []struct{}
		if err := json.Unmarshal(raw, &rows); err != nil {
			return nil, ErrTaskArchiveFormatMismatch
		}
		expected := snapshot.DataCounts[table]
		if streamed && table == "llm_records" {
			expected = 0
		}
		if int64(len(rows)) != expected {
			return nil, ErrTaskArchiveFormatMismatch
		}
	}
	for _, table := range result.WriteTables {
		if table == "llm_records" && streamed {
			continue
		}
		var rows []struct {
			ID      json.RawMessage `json:"id"`
			Ordinal int64           `json:"ordinal"`
		}
		if err := json.Unmarshal(snapshot.Tables[table], &rows); err != nil {
			return nil, ErrTaskArchiveFormatMismatch
		}
		if int64(len(rows)) != snapshot.DataCounts[table] {
			return nil, ErrTaskArchiveFormatMismatch
		}
		if table == "tasks" || table == "explorations" {
			want := item.TaskID
			if table == "explorations" {
				want = expID
			}
			if len(rows) != 1 || string(bytes.TrimSpace(rows[0].ID)) != strconv.FormatInt(want, 10) {
				return nil, ErrTaskArchiveFormatMismatch
			}
			continue
		}
		column := "id"
		if table == "side_question_requests" {
			column = "ordinal"
		}
		seen := make(map[int64]bool, len(rows))
		next := func() (int64, error) {
			if len(rows) == 0 {
				return 0, io.EOF
			}
			row := rows[0]
			rows = rows[1:]
			value := row.Ordinal
			if column == "id" {
				if err := json.Unmarshal(row.ID, &value); err != nil {
					return 0, ErrTaskArchiveFormatMismatch
				}
			}
			if value <= 0 || seen[value] {
				return 0, ErrTaskArchiveFormatMismatch
			}
			seen[value] = true
			return value, nil
		}
		if err := result.checkIDs(ctx, tx, table, column, next); err != nil {
			return nil, err
		}
	}
	if result.Counts["tasks"] != 1 || result.Counts["explorations"] != 1 {
		return nil, ErrTaskArchiveFormatMismatch
	}
	return result, nil
}

// Identifiers are supplied only by archiveSequenceTables or the fixed stream.
// Group lookups so a large recording history does not need one query per row.
func (p *TaskArchivePreview) checkIDs(ctx context.Context, tx *sql.Tx, table, column string, next func() (int64, error)) error {
	const batchSize = 1024
	const exampleLimit = 8
	hit := ArchiveIDConflict{Table: table, Column: column}
	query := `SELECT ` + column + ` FROM ` + table + ` WHERE ` + column + `=ANY($1::bigint[]) ORDER BY 1`
	for {
		ids := make([]int64, 0, batchSize)
		for len(ids) < batchSize {
			if err := ctx.Err(); err != nil {
				return err
			}
			id, err := next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		if len(ids) == 0 {
			break
		}
		rows, err := tx.QueryContext(ctx, query, ids)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			if len(hit.Examples) < exampleLimit {
				hit.Examples = append(hit.Examples, strconv.FormatInt(id, 10))
			}
			hit.Count++
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(ids) < batchSize {
			break
		}
	}
	if hit.Count > 0 {
		p.Conflicts = append(p.Conflicts, hit)
	}
	return nil
}

func archiveSequenceTables(snapshot *TaskArchiveSnapshot) []string {
	var tables []string
	for _, table := range []string{
		"activity", "assets", "exploration_nodes", "explorations", "finding_traffic_bindings",
		"findings", "intercept_pending", "llm_records", "llm_usage", "side_question_requests",
		"skill_usage", "task_constraints", "task_scope", "tasks", "tool_usage",
	} {
		raw := bytes.TrimSpace(snapshot.Tables[table])
		inline := len(raw) > 0 && !bytes.Equal(raw, []byte("[]")) && !bytes.Equal(raw, []byte("null"))
		streamed := table == "llm_records" && snapshot.StreamedTables[table] != "" && snapshot.DataCounts[table] > 0
		if inline || streamed {
			tables = append(tables, table)
		}
	}
	return tables
}
