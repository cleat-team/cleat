package contracttimer

import (
	"encoding/json"

	"github.com/cleat-team/cleat/cleat"
)

//cleat:entry
func Sleep(h cleat.HostCalls) (string, error) {
	before := h.NowMs()
	h.DurableSleepMs(2000)
	after := h.NowMs()
	out, err := json.Marshal(struct {
		BeforeMs int64 `json:"before_ms"`
		AfterMs  int64 `json:"after_ms"`
	}{BeforeMs: before, AfterMs: after})
	return string(out), err
}
