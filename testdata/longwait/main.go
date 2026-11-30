// Package longwait is the guest of cleat#4621's end-to-end test: one entry that waits for longer than MySQL's TIMESTAMP column can hold, in the three ways a guest asks for it.
//
// input {"mode":"promise"}: AwaitPromise with WaitForever (the engine clamps it to 100 years);
// input {"mode":"signal"}:  AwaitSignals with WaitForever;
// input {"mode":"sleep"}:   DurableSleep for 20 years.
package longwait

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/cleat-team/cleat/cleat"
)

//cleat:entry
func LongWait(h cleat.HostCalls, input string) (string, error) {
	var in struct {
		Mode string `json:"mode"`
	}
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		return "", err
	}
	switch in.Mode {
	case "promise":
		id, err := h.CreatePromise("gate")
		if err != nil {
			return "", err
		}
		res, timedOut, err := h.AwaitPromise(id, cleat.WaitForever)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf(`{"result":%q,"timed_out":%v}`, res, timedOut), nil
	case "signal":
		r := h.AwaitSignals([]string{"go"}, cleat.WaitForever)
		return fmt.Sprintf(`{"timed_out":%v}`, r.TimedOut), nil
	case "sleep":
		h.DurableSleep(20 * 365 * 24 * time.Hour)
		return `{"slept":true}`, nil
	}
	return "", fmt.Errorf("unknown mode %q", in.Mode)
}
