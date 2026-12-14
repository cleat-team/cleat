package contractparent

import (
	"encoding/json"
	"errors"

	"github.com/cleat-team/cleat/cleat"
)

//cleat:entry
func Parent(h cleat.HostCalls, input string) (string, error) {
	var in struct {
		ChildName string `json:"child_name"`
		Value     string `json:"value"`
	}
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		return "", err
	}
	if in.ChildName == "" {
		return "", errors.New("child_name is required")
	}
	childInput, err := json.Marshal(map[string]string{"value": in.Value})
	if err != nil {
		return "", err
	}
	runID, err := h.ChildWorkflow(in.ChildName, string(childInput))
	if err != nil {
		return "", err
	}
	return h.AwaitChild(runID)
}
