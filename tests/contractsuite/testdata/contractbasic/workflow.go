package contractbasic

import (
	"encoding/json"

	"github.com/cleat-team/cleat/cleat"
)

//cleat:entry
func Result(_ cleat.HostCalls, input string) (string, error) {
	var in struct {
		Value any `json:"value"`
	}
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		return "", err
	}
	out, err := json.Marshal(in)
	return string(out), err
}
