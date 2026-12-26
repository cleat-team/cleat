package contractchild

import "github.com/cleat-team/cleat/cleat"

//cleat:entry
func Echo(_ cleat.HostCalls, input string) (string, error) { return input, nil }
