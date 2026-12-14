//go:build cgo && stubtier

package main

import (
	_ "embed"
	"encoding/json"
	"log/slog"

	"github.com/cleat-team/cleat/contract"
)

//go:embed capabilities.yaml
var capabilitiesYAML []byte

// servedCapabilities builds the served form through the same function the
// database worker serves through, and logs the R2 non-conforming list.
func servedCapabilities() ([]byte, error) {
	reg, err := contract.Load()
	if err != nil {
		return nil, err
	}
	ad, err := contract.ParseAdvertisement(capabilitiesYAML)
	if err != nil {
		return nil, err
	}
	res, err := contract.Serve(reg, ad, contract.Shape{Dialect: "stub"}, ad.Limits,
		func() (bool, error) { return false, nil })
	if err != nil {
		return nil, err
	}
	slog.Warn("capabilities: non-conforming (R2)", "missing", res.NonConforming, "count", len(res.NonConforming))
	return json.Marshal(res.Served)
}
