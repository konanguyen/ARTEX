package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBulkFindingDeleteValidation(t *testing.T) {
	s := &Server{m: &Manager{}}

	t.Run("bulkDeleteFindingIDs", func(t *testing.T) {
		limitIDs := make([]int64, maxBulkFindingStatus)
		for i := range limitIDs {
			limitIDs[i] = int64(i + 1)
		}
		overLimitIDs := append(append([]int64(nil), limitIDs...), int64(maxBulkFindingStatus+1))

		got, err := bulkDeleteFindingIDs(append(append([]int64(nil), limitIDs...), 0, -1, 1, maxBulkFindingStatus))
		if err != nil || len(got) != maxBulkFindingStatus {
			t.Fatalf("at limit: len=%d err=%v, want len=%d nil", len(got), err, maxBulkFindingStatus)
		}

		wantErr := fmt.Sprintf("too many finding ids: max %d", maxBulkFindingStatus)
		if _, err := bulkDeleteFindingIDs(overLimitIDs); err == nil || err.Error() != wantErr {
			t.Fatalf("over limit: err=%v, want %q", err, wantErr)
		}
	})

	cases := []struct {
		name string
		body string
		want int
	}{
		{"bad json", `{`, http.StatusBadRequest},
		{"empty ids", `{"ids":[]}`, http.StatusBadRequest},
		{"non-positive ids", `{"ids":[0,-3]}`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/exploration/findings/bulk-delete", strings.NewReader(tc.body))
			s.bulkDeleteFindings(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}

	t.Run("too many distinct ids", func(t *testing.T) {
		ids := make([]int64, maxBulkFindingStatus+1)
		for i := range ids {
			ids[i] = int64(i + 1)
		}
		body, err := json.Marshal(map[string]any{"ids": ids})
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/exploration/findings/bulk-delete", strings.NewReader(string(body)))
		s.bulkDeleteFindings(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status %d, want %d: %s", rec.Code, http.StatusBadRequest, rec.Body.String())
		}
		var response struct {
			Error string `json:"error"`
		}
		if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
			t.Fatal(err)
		}
		wantError := fmt.Sprintf("too many finding ids: max %d", maxBulkFindingStatus)
		if response.Error != wantError {
			t.Fatalf("error = %q, want %q", response.Error, wantError)
		}
	})
}
