package main

import (
	"context"
	"strings"
	"testing"
)

// A duplicate shard name is refused before any database is touched, so no database or
// runner is needed to observe it.
func TestARegistryAwareWorkerRefusesDuplicateShardNames(t *testing.T) {
	err := runCoverageStartup(context.Background(), coverageStartupInput{
		Shards: []coverageShard{{name: "s0"}, {name: "s1"}, {name: "s0"}},
	})
	if err == nil || !strings.Contains(err.Error(), `"s0" appears twice`) {
		t.Fatalf("got %v", err)
	}
}

func TestCoverageDialectNamesTheMarkRoutinesDialect(t *testing.T) {
	for _, tc := range []struct {
		driver  string
		sharded bool
		want    string
	}{
		{"postgres", false, "postgres"}, {"mssql", false, "sqlserver"}, {"", false, "postgres"},
		// shards are PostgreSQL whatever --driver says
		{"mssql", true, "postgres"}, {"postgres", true, "postgres"},
	} {
		if got := coverageDialect(tc.driver, tc.sharded); got != tc.want {
			t.Errorf("coverageDialect(%q, sharded=%v) = %q, want %q", tc.driver, tc.sharded, got, tc.want)
		}
	}
}
