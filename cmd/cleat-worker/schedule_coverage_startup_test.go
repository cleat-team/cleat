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
	for driver, want := range map[string]string{"postgres": "postgres", "mssql": "sqlserver", "": "postgres"} {
		if got := coverageDialect(driver); got != want {
			t.Errorf("coverageDialect(%q) = %q, want %q", driver, got, want)
		}
	}
}
