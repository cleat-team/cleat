package capabilities

import (
	"strings"
	"testing"

	"github.com/cleat-team/cleat/contract"
)

// The shipped file form must pass `serve` in every shape it runs in — the design
// requires the file CI ships to pass conformance, and this is the bytes the worker
// starts from (not the repo file the Python guard reads).
func TestTheShippedFileFormPassesServeInEveryShape(t *testing.T) {
	reg, err := contract.Load()
	if err != nil {
		t.Fatalf("contract.Load(): %v", err)
	}
	ad, err := contract.ParseAdvertisement(Bytes())
	if err != nil {
		t.Fatalf("contract.ParseAdvertisement: %v", err)
	}
	shapes := []contract.Shape{
		{Dialect: "postgres"},
		{Dialect: "postgres", WorkflowFetchEnabled: true},
		{Dialect: "postgres", Sharded: true},
		{Dialect: "mysql"},
		{Dialect: "mssql"},
	}
	for _, shape := range shapes {
		res, err := contract.Serve(reg, ad, shape, contract.Limits{MaxBodySize: 1048576}, func() (bool, error) {
			return false, nil
		})
		if err != nil {
			t.Errorf("shape %+v: Serve refused the shipped form: %v", shape, err)
			continue
		}
		if len(res.NonConforming) != 0 {
			t.Errorf("shape %+v: the shipped form is non-conforming: %v", shape, res.NonConforming)
		}
	}
}

// The change-feed claim is qualified to postgres and unsharded. That is the whole
// reason the served form has a third state, so it is asserted rather than assumed.
func TestTheShippedFormQualifiesTheChangeFeedToPostgres(t *testing.T) {
	reg, err := contract.Load()
	if err != nil {
		t.Fatalf("contract.Load(): %v", err)
	}
	ad, err := contract.ParseAdvertisement(Bytes())
	if err != nil {
		t.Fatalf("contract.ParseAdvertisement: %v", err)
	}
	served, err := contract.BuildServed(reg, ad, contract.Shape{Dialect: "mysql", WorkflowFetchEnabled: true}, contract.Limits{}, func() (bool, error) {
		t.Fatal("the switch must not be read on mysql")
		return false, nil
	})
	if err != nil {
		t.Fatalf("BuildServed: %v", err)
	}
	found := false
	for _, e := range served.Unavailable {
		if e.ID == contract.IDChangeFeed {
			found = true
			if e.By.Kind != contract.ByDialect || !strings.Contains(e.By.Name, "mysql") {
				t.Errorf("change-feed unavailable by %+v, want dialect/mysql", e.By)
			}
		}
	}
	if !found {
		t.Errorf("the change-feed guarantee is not unavailable on mysql; served form: %+v", served)
	}
}
