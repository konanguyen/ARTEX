package server

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"

	pgdb "github.com/Autumn-27/artex/db"
)

// Preview inspects a managed package without staging files, enqueuing a restore
// or taking the writer locks used when IDs are actually reinserted.
func (s *Server) previewTaskArchive(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "Invalid archive ID")
		return
	}
	item, err := s.m.pg.GetTaskArchive(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if item == nil {
		writeErr(w, 404, "Archive not found")
		return
	}
	preview, err := s.m.pg.PreviewTaskArchive(r.Context(), item, func(visitRecords func(io.Reader) error) (*pgdb.TaskArchiveSnapshot, error) {
		return inspectArchivePackage(r.Context(), s.m.dir, item, visitRecords)
	})
	if err != nil {
		if errors.Is(err, pgdb.ErrTaskArchiveState) {
			writeArchiveError(w, err)
			return
		}
		// Avoid exposing an absolute file path or contents from malformed input.
		writeErr(w, 422, "Cannot verify the archive for preview. No data was changed.")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, preview)
}

func inspectArchivePackage(ctx context.Context, dataDir string, item *pgdb.TaskArchive, visitRecords func(io.Reader) error) (*pgdb.TaskArchiveSnapshot, error) {
	if err := validateArchivePath(dataDir, item.ArchivePath); err != nil {
		return nil, err
	}
	root, err := filepath.Abs(taskArchiveRoot(dataDir))
	if err != nil {
		return nil, err
	}
	path, err := filepath.Abs(item.ArchivePath)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return nil, err
	}
	if item.SHA256 == "" {
		return nil, pgdb.ErrTaskArchiveFormatMismatch
	}
	f, err := os.OpenInRoot(root, rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var manifest *pgdb.TaskArchiveSnapshot
	err = walkTaskArchive(ctx, f, item.SHA256, func(name string, header *tar.Header, body io.Reader) error {
		if header.Typeflag == tar.TypeDir {
			return nil
		}
		switch filepath.ToSlash(name) {
		case "manifest.json":
			if manifest != nil {
				return pgdb.ErrTaskArchiveFormatMismatch
			}
			manifest = &pgdb.TaskArchiveSnapshot{}
			decoder := json.NewDecoder(body)
			if err := decoder.Decode(manifest); err != nil {
				return err
			}
			if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
				return pgdb.ErrTaskArchiveFormatMismatch
			}
		case pgdb.TaskArchiveLLMRecordsPath:
			return visitRecords(body)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if manifest == nil {
		return nil, pgdb.ErrTaskArchiveFormatMismatch
	}
	return manifest, nil
}
