package contract

import (
	"strings"
	"testing"
)

// ParseRegistry is Load's parse path with the caller's bytes. These tests pin
// that the override cannot be looser than the embedded registry: same rules,
// same refusal of an unknown key and of a foreign abi_version.
func TestParseRegistryRoundTripsTheEmbeddedBytes(t *testing.T) {
	loaded, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	parsed, err := ParseRegistry(embedded)
	if err != nil {
		t.Fatalf("ParseRegistry: %v", err)
	}
	if parsed.RegistryVersion != loaded.RegistryVersion || parsed.ABIVersion != loaded.ABIVersion {
		t.Errorf("parsed = v%d abi %d, loaded = v%d abi %d",
			parsed.RegistryVersion, parsed.ABIVersion, loaded.RegistryVersion, loaded.ABIVersion)
	}
	if len(parsed.Capabilities) != len(loaded.Capabilities) {
		t.Errorf("parsed %d capabilities, loaded %d", len(parsed.Capabilities), len(loaded.Capabilities))
	}
}

func TestParseRegistryRefusesWhatTheEmbeddedLoaderRefuses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(string) string
		want   string
	}{
		{
			name:   "an unknown top-level key",
			mutate: func(s string) string { return s + "\nbogus_key: 1\n" },
			want:   "bogus_key",
		},
		{
			name: "an abi_version the tool does not describe",
			mutate: func(s string) string {
				return strings.Replace(s, "abi_version: 1", "abi_version: 2", 1)
			},
			want: "abi_version 2 is not supported",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseRegistry([]byte(tc.mutate(string(embedded))))
			if err == nil {
				t.Fatalf("ParseRegistry accepted %s; the override must not be looser than the embed", tc.name)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not name %q", err, tc.want)
			}
		})
	}
}
