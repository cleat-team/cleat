package main

import (
	"fmt"
	"strings"
	"testing"
)

// cleat#4515 S3, item 3 and the recorded points S-i, S-j. Loader tests only: no
// dial, no container.

const s3LoaderCredentialEnv = "CLEAT_TEST_S3_LOADER_CREDENTIAL"

func loadCredentialHeaderEntry(t *testing.T, fields string) (map[string]serviceDecl, error) {
	t.Helper()
	t.Setenv(s3LoaderCredentialEnv, "a-credential-value")
	return loadServicesFile(writeServicesFile(t,
		fmt.Sprintf(`{"services":{"a":{"url":"https://h","grants":"open",%s}}}`, fields)))
}

// TestAReservedHeaderNameIsRefusedForTheCredential: §6's exact set, in two
// casings, refused because the request builder sets those itself. `X-Api-Key`
// and `Authorization` load -- S-g records that `Authorization` is allowed by
// omission, and the known-positives keep the refusals from being a broken
// fixture.
//
// Mutant: drop one name from the reserved set -- that subtest goes red.
func TestAReservedHeaderNameIsRefusedForTheCredential(t *testing.T) {
	// Written out HERE, not read from reservedServiceHeaderNames: a test that
	// ranged over the set under test would lose the subtests for a name
	// deleted from it, and pass. (§6's exact eight.)
	reservedNames := []string{
		"Idempotency-Key", "traceparent", "Content-Length", "Content-Type",
		"Host", "X-Cleat-Tenant", "X-Cleat-Run-Id", "X-Cleat-Workflow",
	}
	for _, reserved := range reservedNames {
		for _, casing := range []string{reserved, strings.ToLower(reserved), strings.ToUpper(reserved)} {
			t.Run(casing, func(t *testing.T) {
				_, err := loadCredentialHeaderEntry(t, fmt.Sprintf(
					`"credential_header":%q,"credential_env":%q`, casing, s3LoaderCredentialEnv))
				if err == nil {
					t.Fatalf("%q was accepted as the credential header", casing)
				}
				if !strings.Contains(err.Error(), "reserved") {
					t.Errorf("error %q does not say the name is reserved", err)
				}
			})
		}
	}
	for _, ok := range []string{"X-Api-Key", "Authorization"} {
		t.Run("known-positive/"+ok, func(t *testing.T) {
			decls, err := loadCredentialHeaderEntry(t, fmt.Sprintf(
				`"credential_header":%q,"credential_env":%q`, ok, s3LoaderCredentialEnv))
			if err != nil {
				t.Fatalf("%q was refused: %v", ok, err)
			}
			if decls["a"].credentialHeader != ok {
				t.Errorf("credentialHeader = %q, want %q", decls["a"].credentialHeader, ok)
			}
		})
	}
}

// TestACredentialHeaderNeedsExactlyOneSource covers item 1 and S-i (a source
// standing alone, refused at boot rather than silently ignored).
//
// Mutants: accept two sources (the both-sources row); drop the
// source-without-header check (the two source-alone rows).
func TestACredentialHeaderNeedsExactlyOneSource(t *testing.T) {
	t.Setenv(s3LoaderCredentialEnv, "a-credential-value")
	credFile := writeCredentialFile(t, "file-credential")
	for _, tc := range []struct {
		name   string
		fields string
		wants  string
	}{
		{"header only", `"credential_header":"X-Api-Key"`, "needs exactly one of"},
		{"both sources", fmt.Sprintf(`"credential_header":"X-Api-Key","credential_env":%q,"credential_file":%q`, s3LoaderCredentialEnv, credFile), "cannot both be set"},
		{"file alone", fmt.Sprintf(`"credential_file":%q`, credFile), "a credential source needs credential_header"},
		{"env alone", fmt.Sprintf(`"credential_env":%q`, s3LoaderCredentialEnv), "a credential source needs credential_header"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadCredentialHeaderEntry(t, tc.fields)
			if err == nil {
				t.Fatalf("%s loaded", tc.name)
			}
			if !strings.Contains(err.Error(), tc.wants) {
				t.Errorf("error %q does not contain %q", err, tc.wants)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		fields string
	}{
		{"header + file", fmt.Sprintf(`"credential_header":"X-Api-Key","credential_file":%q`, credFile)},
		{"header + env", fmt.Sprintf(`"credential_header":"X-Api-Key","credential_env":%q`, s3LoaderCredentialEnv)},
		{"neither", `"loopback":true`},
	} {
		t.Run("known-positive/"+tc.name, func(t *testing.T) {
			if _, err := loadCredentialHeaderEntry(t, tc.fields); err != nil {
				t.Fatalf("%s was refused: %v", tc.name, err)
			}
		})
	}
}

// TestACredentialHeaderMustBeAHeaderName is S-j (recorded: §6 decides the
// reserved set and is silent on syntax; a bad name would fail inside client.Do
// and be retried).
//
// Mutant: drop the token check -- "Bad Header" loads and its refusal goes red.
func TestACredentialHeaderMustBeAHeaderName(t *testing.T) {
	for _, bad := range []string{"Bad Header", "X: Y", "X-Api-Key\t", ""} {
		if bad == "" {
			continue // an empty header is "no credential", covered elsewhere
		}
		t.Run(bad, func(t *testing.T) {
			_, err := loadCredentialHeaderEntry(t, fmt.Sprintf(
				`"credential_header":%q,"credential_env":%q`, bad, s3LoaderCredentialEnv))
			if err == nil {
				t.Fatalf("%q was accepted as a header name", bad)
			}
			if !strings.Contains(err.Error(), "is not a header name") {
				t.Errorf("error %q does not name the token rule", err)
			}
		})
	}
	t.Run("known-positive", func(t *testing.T) {
		if _, err := loadCredentialHeaderEntry(t, fmt.Sprintf(
			`"credential_header":"X-Api-Key","credential_env":%q`, s3LoaderCredentialEnv)); err != nil {
			t.Fatalf("X-Api-Key was refused: %v", err)
		}
	})
}
