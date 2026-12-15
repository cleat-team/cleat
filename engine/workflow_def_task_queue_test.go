package engine

import (
	"database/sql"
	"testing"
)

// TestWorkflowDefTaskQueueParams pins what the three upserts bind for the
// queue (cleat#4878 S1): an INSERT value, and a conflict-arm value that is NULL
// exactly when the caller said nothing.
func TestWorkflowDefTaskQueueParams(t *testing.T) {
	for _, tc := range []struct {
		name, in, insert string
		update           sql.NullString
	}{
		{"empty", "", "default", sql.NullString{}},
		{"gpu", "gpu", "gpu", sql.NullString{String: "gpu", Valid: true}},
		{"default", "default", "default", sql.NullString{String: "default", Valid: true}},
		{"space", " ", " ", sql.NullString{String: " ", Valid: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ins, upd := workflowDefTaskQueueParams(tc.in)
			if ins != tc.insert {
				t.Errorf("%s: insert = %q, want %q", tc.name, ins, tc.insert)
			}
			if upd != tc.update {
				t.Errorf("%s: update = %+v, want %+v", tc.name, upd, tc.update)
			}
		})
	}
}
