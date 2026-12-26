package contractfail

import "github.com/cleat-team/cleat/cleat"

//cleat:entry
func Fail(h cleat.HostCalls, input string) (string, error) {
	return h.DurableCall("contract", "Fail", `{}`)
}
