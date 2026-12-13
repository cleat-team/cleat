package main

// cleat#4946 slice 3b: `cleat deploy` prints the design's §9.10 sentence when the artefact's
// required capability set cannot be judged, and says nothing when it can. The print is
// information: the command is not capability-gated.

import (
	"bytes"
	"strings"
	"testing"
)

// The exact header of a real componentize-py artifact (version 13, layer 1), the bytes
// wasm/component_header_test.go measures: a component is unmeasured until slice 5.
func capComponentHeaderForWarn() []byte {
	return []byte{0x00, 0x61, 0x73, 0x6d, 0x0d, 0x00, 0x01, 0x00}
}

func TestADeployWarnsWhenTheRequiredCapabilitySetIsUnknown(t *testing.T) {
	t.Run("a component prints the reason", func(t *testing.T) {
		var stderr bytes.Buffer
		warnUnmeasuredCapabilitySet(&stderr, capComponentHeaderForWarn())
		got := stderr.String()
		if !strings.Contains(got, "Warning:") || !strings.Contains(got, "unmeasured") {
			t.Fatalf("stderr = %q, want the §9.10 warning naming the unmeasured set", got)
		}
	})

	t.Run("a plain core module prints nothing", func(t *testing.T) {
		var stderr bytes.Buffer
		// A core module with no imports: the required set is known and empty, so there is
		// nothing to say and the command must stay quiet.
		warnUnmeasuredCapabilitySet(&stderr, []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00})
		if stderr.Len() != 0 {
			t.Fatalf("stderr = %q, want nothing for a known required set", stderr.String())
		}
	})
}
