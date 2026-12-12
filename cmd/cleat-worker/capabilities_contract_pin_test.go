package main

import (
	"sort"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/contract"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/wasm"
)

// The contract package must not import engine or wasm (it has to build before the
// Lint job prepares wasmtime), so it carries a COPY of the ABI version and the
// dialect vocabulary. This test, which can import all three, is what keeps the copies
// from drifting. The Python guard derives the same set from tiers.yaml.
func TestTheContractRegistryPinsTheEngineABIAndDialects(t *testing.T) {
	reg, err := contract.Load()
	if err != nil {
		t.Fatalf("contract.Load(): %v", err)
	}
	if reg.ABIVersion != wasm.CurrentABIVersion {
		t.Errorf("registry abi_version = %d, wasm.CurrentABIVersion = %d", reg.ABIVersion, wasm.CurrentABIVersion)
	}
	if contract.SupportedABIVersion != wasm.CurrentABIVersion {
		t.Errorf("contract.SupportedABIVersion = %d, wasm.CurrentABIVersion = %d", contract.SupportedABIVersion, wasm.CurrentABIVersion)
	}

	engineDialects := []string{
		string(engine.DialectPostgres),
		string(engine.DialectMySQL),
		string(engine.DialectMSSQL),
	}
	contractDialects := append([]string(nil), contract.Dialects...)
	sort.Strings(engineDialects)
	sort.Strings(contractDialects)
	if strings.Join(engineDialects, ",") != strings.Join(contractDialects, ",") {
		t.Errorf("contract.Dialects = %v, engine.Dialect values = %v", contractDialects, engineDialects)
	}
}

// The DSN scheme `sqlserver` is not a dialect name; the closed set must refuse it.
func TestTheContractDialectVocabularyRefusesTheDSNScheme(t *testing.T) {
	body := "schema_version: 1\ndeployment_tier: database\nimplementation: cleat-worker\nregistry_version: 1\ncapabilities:\n  - id: guarantee.change-feed.cursor-expiry\n    only: {dialect: [sqlserver]}\nlimits: {}\n"
	_, err := contract.ParseAdvertisement([]byte(body))
	if err == nil || !strings.Contains(err.Error(), "sqlserver") {
		t.Fatalf("err = %v, want a decode error naming sqlserver", err)
	}
}
