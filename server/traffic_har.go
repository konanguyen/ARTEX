package server

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/traffic"
)

// importTrafficHAR handles POST /api/traffic/import/har: ingests a HAR 1.2 JSON
// capture (up to 32 MiB, 2,000 entries) into the recording traffic store so
// agents can query imported Burp/browser sessions immediately.
func (s *Server) importTrafficHAR(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeErr(w, http.StatusServiceUnavailable, "traffic store unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, traffic.MaxHARImportBytes+1)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeErr(w, http.StatusRequestEntityTooLarge, "HAR payload exceeds 32 MiB limit")
			return
		}
		writeErr(w, http.StatusBadRequest, "failed to read HAR body: "+err.Error())
		return
	}
	res, err := tr.ImportHAR(raw)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// exportTrafficHAR handles GET /api/traffic/export/har: exports filtered
// traffic exchanges as a HAR 1.2 document using the same filter query
// parameters as GET /api/traffic.
func (s *Server) exportTrafficHAR(w http.ResponseWriter, r *http.Request) {
	tr := s.m.Traffic()
	if tr == nil {
		writeErr(w, http.StatusServiceUnavailable, "traffic store unavailable")
		return
	}
	q := r.URL.Query()
	var taskHosts []string
	taskScoped := false
	if rawTaskID := strings.TrimSpace(q.Get("task_id")); rawTaskID != "" {
		taskScoped = true
		if s.m.Assets() == nil {
			writeErr(w, http.StatusServiceUnavailable, "asset store unavailable")
			return
		}
		taskID, err := strconv.ParseInt(rawTaskID, 10, 64)
		if err != nil || taskID <= 0 || s.m.ResolveTask(rawTaskID) == nil {
			writeErr(w, http.StatusNotFound, "task not found")
			return
		}
		taskHosts, err = s.m.Assets().HostsByTaskWithSources(taskID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if taskScoped && len(taskHosts) == 0 {
		stamp := time.Now().UTC().Format("20060102-150405")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="artex-traffic-`+stamp+`.har"`)
		w.Header().Set("X-ARTEX-HAR-Exported", "0")
		w.Header().Set("X-ARTEX-HAR-Total-Matched", "0")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"log":{"version":"1.2","creator":{"name":"ARTEX","version":"v0.3.32"},"entries":[]}}`))
		return
	}
	pageQuery := traffic.PageQuery{
		Hosts:   taskHosts,
		Host:    q.Get("host"),
		Method:  q.Get("method"),
		Query:   q.Get("q"),
		Body:    q.Get("body"),
		Path:    q.Get("path"),
		Status:  q.Get("status"),
		RespMin: int64(atoiDefault(q.Get("resp_min"), -1)),
		RespMax: int64(atoiDefault(q.Get("resp_max"), -1)),
	}
	exp, err := tr.ExportHAR(pageQuery)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	stamp := time.Now().UTC().Format("20060102-150405")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="artex-traffic-`+stamp+`.har"`)
	w.Header().Set("X-ARTEX-HAR-Exported", strconv.Itoa(exp.Exported))
	w.Header().Set("X-ARTEX-HAR-Total-Matched", strconv.Itoa(exp.TotalMatched))
	if exp.Truncated {
		w.Header().Set("X-ARTEX-HAR-Truncated", "true")
		w.Header().Set("X-ARTEX-HAR-Truncated-Reason", exp.TruncatedReason)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(exp.Data)
}
