// Package versionwire holds the versions API's declared response types: the
// four values GET /api/versions, GET /api/versions/stale and POST
// /api/versions/gc serve.
//
// They are shared so that the writer (engine/version_handler.go, through the
// aliases engine.VersionMetrics and friends) and the OpenAPI document
// (cmd/cleat-worker registers these very types as components) name ONE type.
// Before cleat#5005 the document declared hand-copied mirrors that a reflection
// test tied to the engine structs; a mirror can drift between the test runs a
// reader trusts, and one type cannot.
//
// The package imports no other cleat package, so engine can import it.
package versionwire

import "time"

// Metrics holds operational metrics for a single workflow version.
type Metrics struct {
	Name            string    `json:"name"`
	Version         int       `json:"version"`
	Deprecated      bool      `json:"deprecated"`
	CreatedAt       time.Time `json:"created_at"`
	Age             string    `json:"age"` // human-readable age
	ActiveInstances int       `json:"active_instances"`
	ABIVersion      int       `json:"abi_version"`
	MinVersion      int       `json:"min_version"`
}

// MetricsSummary is a complete summary of version metrics across all
// workflow definitions.
type MetricsSummary struct {
	TotalVersions        int       `json:"total_versions"`
	ActiveVersions       int       `json:"active_versions"`
	Deprecated           int       `json:"deprecated"`
	TotalActiveInstances int       `json:"total_active_instances"`
	Workflows            []Metrics `json:"workflows"`
}

// StaleAlert describes a workflow version that may need attention.
type StaleAlert struct {
	Name             string `json:"name"`
	Version          int    `json:"version"`
	Deprecated       bool   `json:"deprecated"`
	ActiveInstances  int    `json:"active_instances"`
	DaysSinceCreated int    `json:"days_since_created"`
	Message          string `json:"message"`
}

// GCResult summarizes the outcome of a garbage collection run.
//
// It is UNTAGGED, so the served keys are the Go field names (VersionsRemoved,
// VersionsSkipped, Errors), not snake_case, and Errors []error serialises as an
// array of {}. Both are served today and are part of the wire: do not add tags.
type GCResult struct {
	// VersionsRemoved is the number of workflow definition versions deleted.
	VersionsRemoved int

	// VersionsSkipped is the number of deprecated versions that were
	// considered but skipped (e.g., because they still have active instances
	// or are protected by MinVersionsToKeep).
	VersionsSkipped int

	// Errors holds per-version errors that did not abort the entire GC run.
	Errors []error
}
