package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cleat#4515 S3, row 16: the operator credential is read at boot, never
// logged, never in an error, never in the hash except as a presence flag.

func writeCredentialFile(t *testing.T, value string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "credential")
	if err := os.WriteFile(p, []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestTheOperatorCredentialIsReadAtBootAndArrives: both sources load and the
// value arrives at the named header.
func TestTheOperatorCredentialIsReadAtBootAndArrives(t *testing.T) {
	const sentinel = "SENTINEL-OPERATOR-CREDENTIAL"
	for _, tc := range []struct {
		name  string
		entry func(t *testing.T) string // the source fields, without a leading comma
	}{
		{"credential_env", func(t *testing.T) string {
			t.Setenv("CLEAT_TEST_S3_ENV_SOURCE", sentinel)
			return `"credential_env":"CLEAT_TEST_S3_ENV_SOURCE"`
		}},
		{"credential_file", func(t *testing.T) string {
			return fmt.Sprintf(`"credential_file":%q`, writeCredentialFile(t, sentinel))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := tc.entry(t)
			srv := newHeaderRecordingServer(t, http.StatusOK)
			c := loadedCaller(t, fmt.Sprintf(
				`{"services":{"svc":{"url":%q,"grants":"open","loopback":true,"credential_header":"X-Api-Key",%s}}}`,
				srv.URL, src))
			if _, err := c.Call(context.Background(), "svc", "op", `{}`); err != nil {
				t.Fatalf("call: %v", err)
			}
			if got := srv.last().Get("X-Api-Key"); got != sentinel {
				t.Errorf("X-Api-Key = %q, want the sentinel", got)
			}
		})
	}
}

// TestTheOperatorCredentialIsNeverInTheBootLogTheHashOrAnError plants a
// sentinel and checks every place the value could surface: the boot log, the
// canonical bytes, the hash, the summary, and the errors of a failing answer
// and a refused dial.
//
// Mutant: log the credential at boot (slog.Info("service credential", ...)) --
// the log assertion goes red.
func TestTheOperatorCredentialIsNeverInTheBootLogTheHashOrAnError(t *testing.T) {
	const sentinel = "SENTINEL-OPERATOR-CREDENTIAL"

	var logBuf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	// A 500 answer and a refused dial (no loopback: true, so the floor denies
	// 127.0.0.1) are the two error paths a credential could be named in.
	failing := newHeaderRecordingServer(t, http.StatusInternalServerError)
	file := fmt.Sprintf(`{"services":{
	  "fails":{"url":%q,"grants":"open","loopback":true,"credential_header":"X-Api-Key","credential_env":"CLEAT_TEST_S3_LEAK_ENV"},
	  "denied":{"url":%q,"grants":"open","credential_header":"X-Api-Key","credential_env":"CLEAT_TEST_S3_LEAK_ENV"}}}`,
		failing.URL, "http://127.0.0.1:1")
	t.Setenv("CLEAT_TEST_S3_LEAK_ENV", sentinel)

	decls, err := loadServicesFile(writeServicesFile(t, file))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	// The boot line's own inputs, composed the way main.go composes them.
	slog.Info("service declarations", "count", len(decls),
		"services", serviceDeclsSummary(decls), "hash", serviceDeclsHash(decls))

	c := &dbServiceCaller{serviceEndpoints: decls}
	if _, err := c.Call(context.Background(), "fails", "op", `{}`); err == nil {
		t.Fatal("the 500 was not an error")
	} else if strings.Contains(err.Error(), sentinel) {
		t.Errorf("the 500 error names the credential: %v", err)
	}
	if _, err := c.Call(context.Background(), "denied", "op", `{}`); err == nil {
		t.Fatal("the refused dial was not an error")
	} else if strings.Contains(err.Error(), sentinel) {
		t.Errorf("the egress refusal names the credential: %v", err)
	}

	canonical := string(serviceDeclsCanonical(decls))
	hash := serviceDeclsHash(decls)
	summary := serviceDeclsSummary(decls)
	for name, s := range map[string]string{
		"the boot log":       logBuf.String(),
		"the canonical form": canonical,
		"the hash":           hash,
		"the summary":        summary,
	} {
		if strings.Contains(s, sentinel) {
			t.Errorf("%s contains the credential value", name)
		}
	}
	// The hash DOES carry the presence and the header name, which is what
	// makes the absence above a measurement rather than an empty fixture.
	if !strings.Contains(canonical, `credential_header="X-Api-Key"`) || !strings.Contains(canonical, "credential_present=true") {
		t.Errorf("the canonical form does not carry the header name and presence flag: %s", canonical)
	}
	if !strings.Contains(summary, "cred=X-Api-Key") {
		t.Errorf("the summary does not name the credential header: %s", summary)
	}
}

// TestTwoCredentialsDifferingOnlyInValueHashTheSameAndInPresenceDoNot is row
// 16's "left out of the boot hash except as a presence flag", stated both ways.
func TestTwoCredentialsDifferingOnlyInValueHashTheSameAndInPresenceDoNot(t *testing.T) {
	base := func(value string) map[string]serviceDecl {
		d := serviceDecl{base: "https://h", grants: serviceGrantsOpen, credentialHeader: "X-Api-Key"}
		if value != "" {
			d.credential = value
		}
		return map[string]serviceDecl{"a": d}
	}
	if a, b := serviceDeclsHash(base("one")), serviceDeclsHash(base("two")); a != b {
		t.Errorf("two credentials differing only in VALUE hash differently (%s vs %s); row 16 says presence only", a, b)
	}
	if a, b := serviceDeclsHash(base("one")), serviceDeclsHash(base("")); a == b {
		t.Error("a present credential and an absent one hash the same; presence is exactly what the hash must carry")
	}
}

// TestACredentialSourceThatCannotBeReadIsABootError: missing file, unset
// environment variable and empty value are each refused, naming the entry and
// the path or variable.
func TestACredentialSourceThatCannotBeReadIsABootError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	for _, tc := range []struct {
		name  string
		entry string
		wants string
	}{
		{"missing file", fmt.Sprintf(`"credential_header":"X-Api-Key","credential_file":%q`, missing), "cannot be read"},
		{"unset env", `"credential_header":"X-Api-Key","credential_env":"CLEAT_TEST_S3_DEFINITELY_UNSET"`, "is not set"},
		{"empty env", `"credential_header":"X-Api-Key","credential_env":"CLEAT_TEST_S3_EMPTY"`, "empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CLEAT_TEST_S3_EMPTY", "")
			_, err := loadServicesFile(writeServicesFile(t,
				fmt.Sprintf(`{"services":{"a":{"url":"https://h","grants":"open",%s}}}`, tc.entry)))
			if err == nil {
				t.Fatalf("%s loaded", tc.name)
			}
			for _, w := range []string{`"a"`, tc.wants} {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not contain %q", err, w)
				}
			}
		})
	}
}

// TestACredentialWithAControlByteOrAnEmptyValueIsRefusedAtBoot is S-b
// (recorded: the design does not state a validity rule; the boot refusal is the
// one that cannot leak or loop). A refused value must not appear in the error,
// because the loader's error is logged.
//
// Mutant: drop the boot value check -- the "a\nb" row loads and its refusal
// assertion goes red (the sentinel row rides the same run).
func TestACredentialWithAControlByteOrAnEmptyValueIsRefusedAtBoot(t *testing.T) {
	const sentinel = "SENTINEL-CRED"
	for _, tc := range []struct {
		name  string
		value string
		wants string
	}{
		{"empty", "", "empty"},
		{"whitespace only", "   ", "whitespace only"},
		{"newline", "a\nb", "control byte"},
		{"carriage return", "a\rb", "control byte"},
		{"nul", "a\x00b", "control byte"},
		{"trailing newline", "value\n", "control byte"},
		{"del", "a\x7fb", "control byte"},
		// The sentinel row: a malformed but still secret value must not be
		// quoted back in the refusal, because the refusal is logged.
		{"sentinel with a newline", sentinel + "\n", "control byte"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := fmt.Sprintf(`{"services":{"a":{"url":"https://h","grants":"open","credential_header":"X-Api-Key","credential_file":%q}}}`,
				writeCredentialFile(t, tc.value))
			_, err := loadServicesFile(writeServicesFile(t, file))
			if err == nil {
				t.Fatalf("a credential of %q loaded", tc.value)
			}
			if !strings.Contains(err.Error(), tc.wants) {
				t.Errorf("error %q does not contain %q", err, tc.wants)
			}
			if strings.Contains(err.Error(), sentinel) {
				t.Errorf("the boot refusal quotes the credential: %v", err)
			}
		})
	}

	// Known-positive, and the "never trimmed" rule asserted where it lives:
	// the LOADER does not trim, so a surrounded value loads with its spaces
	// intact. (The wire is a different question: net/http trims header values
	// on the way out, so asserting " v " arrived would be asserting the
	// transport, not the loader.)
	p := writeCredentialFile(t, " v ")
	decls, err := loadServicesFile(writeServicesFile(t, fmt.Sprintf(
		`{"services":{"a":{"url":"https://h","grants":"open","credential_header":"X-Api-Key","credential_file":%q}}}`, p)))
	if err != nil {
		t.Fatalf("a credential that is only space-surrounded was refused: %v", err)
	}
	if got := decls["a"].credential; got != " v " {
		t.Errorf("the loader returned %q, want %q -- the value the loader holds is not trimmed", got, " v ")
	}
}
