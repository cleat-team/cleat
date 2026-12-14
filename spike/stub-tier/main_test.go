//go:build cgo && stubtier

package main

import "testing"

// T10: only a loopback IP literal with port 0 is admitted.
func TestAPIAddrIsLoopbackPortZero(t *testing.T) {
	for _, ok := range []string{"", "127.0.0.1:0", "[::1]:0"} {
		if _, err := validateAPIAddr(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"127.0.0.1:8080", "0.0.0.0:0", ":0", "localhost:0", "10.0.0.1:0", "not-an-addr"} {
		if _, err := validateAPIAddr(bad); err == nil {
			t.Errorf("%q admitted", bad)
		}
	}
	if _, err := parseFlags([]string{"--driver=stub", "--db=x", "--api-addr=0.0.0.0:0"}); err == nil {
		t.Error("parseFlags admitted 0.0.0.0:0")
	}
}
