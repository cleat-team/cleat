package schedulecoverage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func registryJSON(engines, plugins string) string {
	return `{"engine_targets":[` + engines + `],"plugin_targets":[` + plugins + `]}`
}

func engineJSON(alias, lineage string) string {
	return fmt.Sprintf(`{"aliases":[%q],"lineage_id":%q,"destination_id":%q,"dialect":"postgres","mark_writer_dsn_env":"E"}`, alias, lineage, uuid.NewString())
}

func TestTheRegistryRefusesAmbiguityWithoutQuotingAConnectionString(t *testing.T) {
	l1, l2 := uuid.NewString(), uuid.NewString()
	for name, body := range map[string]string{
		"a repeated alias":        registryJSON(engineJSON("a", l1)+","+engineJSON("a", l2), ""),
		"a repeated lineage":      registryJSON(engineJSON("a", l1)+","+engineJSON("b", l1), ""),
		"a lineage not a uuid":    registryJSON(engineJSON("a", "nope"), ""),
		"an unknown field":        `{"engine_targets":[],"dsn":"postgres://u:pw@h/d"}`,
		"no engine targets":       registryJSON("", ""),
		"a bad dialect":           strings.Replace(registryJSON(engineJSON("a", l1), ""), `"postgres"`, `"oracle"`, 1),
		"a plugin without a uuid": registryJSON(engineJSON("a", l1), `{"alias":"p","destination_id":"x","scheduler_destination_id":"y"}`),
		"data after the object":   registryJSON(engineJSON("a", l1), "") + ` {"engine_targets":[]}`,
	} {
		if _, err := parseRegistry([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "pw@") {
			t.Errorf("%s: the error quotes the input: %v", name, err)
		}
	}
	p := filepath.Join(t.TempDir(), "r.json")
	if err := os.WriteFile(p, []byte(registryJSON(engineJSON("a", l1), "")), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadRegistry(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Engine("a"); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Engine("b"); !errors.Is(err, ErrUnresolvedAlias) {
		t.Fatalf("got %v", err)
	}
	if _, err := LoadRegistry(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Fatal("an absent registry was accepted")
	}
}

type codeErr struct{ state string }

func (e codeErr) Error() string    { return "driver message with host db.internal and role cleat_app" }
func (e codeErr) SQLState() string { return e.state }

type numErr struct{}

func (numErr) Error() string         { return "driver message" }
func (numErr) SQLErrorNumber() int32 { return 229 }

func TestADatabaseErrorIsReducedToItsCode(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{codeErr{"42501"}, "SQLSTATE 42501"},
		{fmt.Errorf("wrapped: %w", numErr{}), "SQL Server error 229"},
		{context.DeadlineExceeded, "timed out"},
		{context.Canceled, "cancelled"},
		{errors.New("dial tcp 10.0.0.1:5432: refused"), "connection or driver error"},
	} {
		got := describeDBError(tc.err)
		if got != tc.want || strings.Contains(got, "db.internal") || strings.Contains(got, "10.0.0.1") {
			t.Errorf("%v -> %q, want %q", tc.err, got, tc.want)
		}
	}
	if err := sanitize("record mark", codeErr{"P0001"}); err == nil || err.Error() != "record mark: SQLSTATE P0001" {
		t.Fatalf("got %v", err)
	}
	if sanitize("x", nil) != nil {
		t.Fatal("nil must stay nil")
	}
}

func TestAnUnknownDialectIsRefusedBeforeAnyQuery(t *testing.T) {
	if err := ProbeEvidenceReadable(context.Background(), nil, "oracle"); err == nil {
		t.Fatal("accepted")
	}
	if _, err := MarkPresent(context.Background(), nil, "oracle", uuid.New(), uuid.New()); err == nil {
		t.Fatal("accepted")
	}
	if err := (SQLMarkWriter{Dialect: "oracle"}).RecordMark(context.Background(), uuid.New(), uuid.New(), Evidence{}); err == nil {
		t.Fatal("accepted")
	}
}
