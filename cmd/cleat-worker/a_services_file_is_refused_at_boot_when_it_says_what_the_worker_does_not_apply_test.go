package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// writeServicesFile writes content to a file in a fresh temp dir.
func writeServicesFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "services.json")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const validServicesFile = `{"services":{
  "billing":{"url":"https://billing.internal/","grants":"open"},
  "priorauth":{"url":"http://priorauth.internal:8080/api","grants":"open",
               "path_template":"/v1/{operation}","operations":["GetCoverage","Check"]}}}`

// TestAServicesFileThatIsValidLoads is the known-positive for the refusal
// table: the file every row edits once.
func TestAServicesFileThatIsValidLoads(t *testing.T) {
	got, err := loadServicesFile(writeServicesFile(t, validServicesFile))
	if err != nil {
		t.Fatalf("a valid file was refused: %v", err)
	}
	want := map[string]serviceDecl{
		"billing":   {base: "https://billing.internal", grants: "open"},
		"priorauth": {base: "http://priorauth.internal:8080/api", grants: "open", pathTemplate: "/v1/{operation}", operations: []string{"Check", "GetCoverage"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("loaded %+v, want %+v", got, want)
	}
}

// TestAServicesFileEntryCanRequireAGrant is the known-positive beside the
// refusal table: S2 refused "required", S4 accepts it and carries the mode onto
// the declaration (cleat#4515 S4).
func TestAServicesFileEntryCanRequireAGrant(t *testing.T) {
	got, err := loadServicesFile(writeServicesFile(t,
		`{"services":{"billing":{"url":"https://billing.internal","grants":"required"}}}`))
	if err != nil {
		t.Fatalf("a services-file entry with grants \"required\" was refused: %v", err)
	}
	if d := got["billing"]; d.grants != serviceGrantsRequired {
		t.Fatalf("grants = %q, want %q", d.grants, serviceGrantsRequired)
	}
}

func TestAServicesFileIsRefusedAtBoot(t *testing.T) {
	ok := `"url":"https://h","grants":"open"`
	tmplOps := `"path_template":"/{operation}","operations":["A"]`
	// S2b's ca_file boot checks need a path that is absent and a file that is
	// not PEM; both are built here so the table stays a literal.
	missingCA := filepath.Join(t.TempDir(), "absent.pem")
	notPEM := filepath.Join(t.TempDir(), "not-a-cert.pem")
	if err := os.WriteFile(notPEM, []byte("this is not a certificate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// S3's credential rows need a source that can be read: a variable present
	// for the rows that test a different rule, and absent for the row that
	// tests an unset one.
	t.Setenv("CLEAT_TEST_SERVICE_CREDENTIAL", "credential-value")
	for _, tc := range []struct{ name, file, wants string }{
		{"unknown_field", `{"services":{"a":{` + ok + `,"privat":true}}}`, `unknown field "privat"`},
		{"grants_twice_required_then_open", `{"services":{"a":{"url":"https://h","grants":"required","grants":"open"}}}`, "appears twice"},
		{"grants_case_variant", `{"services":{"a":{"url":"https://h","grants":"required","Grants":"open"}}}`, "must be spelled"},
		{"Services_beside_services", `{"services":{"a":{` + ok + `}},"Services":{}}`, "must be spelled"},
		{"services_twice", `{"services":{"a":{` + ok + `}},"services":{}}`, "appears twice"},
		{"URL_not_url", `{"services":{"a":{"URL":"https://h","grants":"open"}}}`, "must be spelled"},
		{"grants_missing", `{"services":{"a":{"url":"https://h"}}}`, "grants is required"},
		{"grants_closed", `{"services":{"a":{"url":"https://h","grants":"closed"}}}`, `"closed" is not accepted`},
		{"grants_null", `{"services":{"a":{"url":"https://h","grants":null}}}`, "is null"},
		{"name_with_dot", `{"services":{"billing.charge":{` + ok + `}}}`, "contains a dot"},
		{"name_empty", `{"services":{"":{` + ok + `}}}`, "empty name"},
		{"name_with_space", `{"services":{"bill ing":{` + ok + `}}}`, "may contain only"},
		{"name_with_slash", `{"services":{"bill/ing":{` + ok + `}}}`, "may contain only"},
		{"name_with_comma", `{"services":{"bill,ing":{` + ok + `}}}`, "may contain only"},
		{"url_file_scheme", `{"services":{"a":{"url":"file://x","grants":"open"}}}`, "must be http or https"},
		{"url_ftp_scheme", `{"services":{"a":{"url":"ftp://x","grants":"open"}}}`, "must be http or https"},
		{"url_userinfo", `{"services":{"a":{"url":"https://u:p@h","grants":"open"}}}`, "user-info"},
		{"url_query", `{"services":{"a":{"url":"https://h/?a=1","grants":"open"}}}`, "query"},
		{"url_fragment", `{"services":{"a":{"url":"https://h/#f","grants":"open"}}}`, "fragment"},
		{"url_missing", `{"services":{"a":{"grants":"open"}}}`, "has no url"},
		{"url_null", `{"services":{"a":{"url":null,"grants":"open"}}}`, "is null"},
		{"service_twice", `{"services":{"a":{` + ok + `},"a":{` + ok + `}}}`, "appears twice"},
		{"trailing_data", `{"services":{"a":{` + ok + `}}} {}`, "unexpected data"},
		{"empty_file", ``, "is empty"},
		{"whitespace_file", " \n\t ", "is empty"},
		{"no_services_key", `{}`, "names no services"},
		{"services_empty", `{"services":{}}`, "names no services"},
		{"services_null", `{"services":null}`, `field "services" is null`},
		{"top_level_array", `[]`, "is not a JSON object"},
		{"entry_null", `{"services":{"a":null}}`, "is null"},
		{"operations_empty", `{"services":{"a":{` + ok + `,"operations":[]}}}`, "names no operations"},
		{"operations_null_default_route", `{"services":{"a":{` + ok + `,"operations":null}}}`, `field "operations" is null`},
		{"operations_null_template", `{"services":{"a":{` + ok + `,"path_template":"/{operation}","operations":null}}}`, `field "operations" is null`},
		{"template_without_operations", `{"services":{"a":{` + ok + `,"path_template":"/{operation}"}}}`, "operations is required"},
		{"template_bad", `{"services":{"a":{` + ok + `,"path_template":"/x","operations":["A"]}}}`, "exactly one {operation}"},
		{"operation_dot", `{"services":{"a":{` + ok + `,"path_template":"/{operation}","operations":["."]}}}`, "dot-segment"},
		{"operation_dotdot", `{"services":{"a":{` + ok + `,"operations":[".."]}}}`, "dot-segment"},
		{"operation_duplicate", `{"services":{"a":{` + ok + `,` + tmplOps + `,"operations":["A","A"]}}}`, "appears twice"},

		// S2b. The five fields load now, so their null and type-error cases live
		// here instead of in TestAFieldFromALaterReleaseIsRefusedByName.
		{"private_null", `{"services":{"a":{` + ok + `,"private":null}}}`, "is null"},
		{"loopback_null", `{"services":{"a":{` + ok + `,"loopback":null}}}`, "is null"},
		{"ca_file_null", `{"services":{"a":{` + ok + `,"ca_file":null}}}`, "is null"},
		{"timeout_null", `{"services":{"a":{` + ok + `,"timeout":null}}}`, "is null"},
		{"max_response_bytes_null", `{"services":{"a":{` + ok + `,"max_response_bytes":null}}}`, "is null"},
		{"private_not_bool", `{"services":{"a":{` + ok + `,"private":"yes"}}}`, `servicesFileEntry.private`},
		{"loopback_not_bool", `{"services":{"a":{` + ok + `,"loopback":1}}}`, `servicesFileEntry.loopback`},
		{"ca_file_not_string", `{"services":{"a":{` + ok + `,"ca_file":true}}}`, `servicesFileEntry.ca_file`},
		{"timeout_not_string", `{"services":{"a":{` + ok + `,"timeout":true}}}`, `servicesFileEntry.timeout`},
		{"max_response_bytes_not_number", `{"services":{"a":{` + ok + `,"max_response_bytes":true}}}`, `servicesFileEntry.max_response_bytes`},
		{"timeout_unparseable", `{"services":{"a":{` + ok + `,"timeout":"10"}}}`, "not a duration"},
		{"timeout_soon", `{"services":{"a":{` + ok + `,"timeout":"soon"}}}`, "not a duration"},
		{"timeout_zero", `{"services":{"a":{` + ok + `,"timeout":"0s"}}}`, "must be positive"},
		{"timeout_negative", `{"services":{"a":{` + ok + `,"timeout":"-5s"}}}`, "must be positive"},
		{"max_response_bytes_zero", `{"services":{"a":{` + ok + `,"max_response_bytes":0}}}`, "must be positive"},
		{"max_response_bytes_negative", `{"services":{"a":{` + ok + `,"max_response_bytes":-1}}}`, "must be positive"},
		{"ca_file_absent", `{"services":{"a":{` + ok + `,"ca_file":"` + missingCA + `"}}}`, "cannot be read"},
		{"ca_file_not_pem", `{"services":{"a":{` + ok + `,"ca_file":"` + notPEM + `"}}}`, "contains no PEM certificate"},

		// S3. The four fields load now, so their null and type-error cases live
		// here instead of in TestAFieldFromALaterReleaseIsRefusedByName.
		{"credential_header_null", `{"services":{"a":{` + ok + `,"credential_header":null}}}`, "is null"},
		{"credential_file_null", `{"services":{"a":{` + ok + `,"credential_file":null}}}`, "is null"},
		{"credential_env_null", `{"services":{"a":{` + ok + `,"credential_env":null}}}`, "is null"},
		{"secrets_null", `{"services":{"a":{` + ok + `,"secrets":null}}}`, "is null"},
		{"credential_header_not_string", `{"services":{"a":{` + ok + `,"credential_header":true}}}`, `servicesFileEntry.credential_header`},
		{"secrets_not_list", `{"services":{"a":{` + ok + `,"secrets":true}}}`, `servicesFileEntry.secrets`},
		{"secrets_entry_not_string", `{"services":{"a":{` + ok + `,"secrets":["a",1]}}}`, `servicesFileEntry.secrets`},
		{"credential_header_no_source", `{"services":{"a":{` + ok + `,"credential_header":"X-Api-Key"}}}`, "needs exactly one of credential_file or credential_env"},
		{"credential_file_without_header", `{"services":{"a":{` + ok + `,"credential_file":"` + notPEM + `"}}}`, "a credential source needs credential_header"},
		{"credential_env_without_header", `{"services":{"a":{` + ok + `,"credential_env":"CLEAT_TEST_SERVICE_CREDENTIAL"}}}`, "a credential source needs credential_header"},
		{"credential_both_sources", `{"services":{"a":{` + ok + `,"credential_header":"X-Api-Key","credential_env":"CLEAT_TEST_SERVICE_CREDENTIAL","credential_file":"` + notPEM + `"}}}`, "cannot both be set"},
		{"credential_file_absent", `{"services":{"a":{` + ok + `,"credential_header":"X-Api-Key","credential_file":"` + missingCA + `"}}}`, "cannot be read"},
		{"credential_env_absent", `{"services":{"a":{` + ok + `,"credential_header":"X-Api-Key","credential_env":"CLEAT_TEST_SERVICE_CREDENTIAL_UNSET"}}}`, "is not set"},
		{"credential_header_reserved", `{"services":{"a":{` + ok + `,"credential_header":"X-Cleat-Tenant","credential_env":"CLEAT_TEST_SERVICE_CREDENTIAL"}}}`, "is reserved"},
		{"credential_header_not_a_token", `{"services":{"a":{` + ok + `,"credential_header":"X Api Key","credential_env":"CLEAT_TEST_SERVICE_CREDENTIAL"}}}`, "is not a header name"},

		// S-k (recorded): the list's own well-formedness. Both are boot
		// refusals the design does not state; see the slice's S-k row.
		{"secrets_entry_duplicate", `{"services":{"a":{` + ok + `,"secrets":["token_a","token_a"]}}}`, `lists "token_a" twice`},
		{"secrets_entry_empty", `{"services":{"a":{` + ok + `,"secrets":[""]}}}`, "is not a name a ${secret:...} reference can use"},
		{"secrets_entry_with_space", `{"services":{"a":{` + ok + `,"secrets":["token a"]}}}`, "is not a name a ${secret:...} reference can use"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadServicesFile(writeServicesFile(t, tc.file))
			if err == nil {
				t.Fatalf("file %s loaded, want an error containing %q", tc.file, tc.wants)
			}
			if !strings.Contains(err.Error(), tc.wants) {
				t.Fatalf("error %q does not contain %q", err, tc.wants)
			}
		})
	}
	t.Run("unreadable_path", func(t *testing.T) {
		if _, err := loadServicesFile(filepath.Join(t.TempDir(), "absent.json")); err == nil {
			t.Fatal("a missing file loaded")
		}
	})
}

// TestAServicesFileErrorNeverEchoesACredential: a loader error is logged, so
// a refusal that quoted the URL would write the password into the boot log.
func TestAServicesFileErrorNeverEchoesACredential(t *testing.T) {
	for _, u := range []string{
		"https://svc:hunter2@h",
		"https://u:hunter2@",
		"https://u:hunter2@h:bad",
		"https://h/?token=hunter2",
		"https://h/?token=hunter2#hunter2",
		"https://h/%zz?token=hunter2",
	} {
		_, err := loadServicesFile(writeServicesFile(t, fmt.Sprintf(`{"services":{"a":{"url":%q,"grants":"open"}}}`, u)))
		if err == nil {
			t.Fatalf("%s loaded", u)
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("url %s: the error echoes the credential: %v", u, err)
		}
	}
}

// TestTheS2bFieldsLoadOntoTheDecl is the round trip the refusal table cannot
// show: all five S2b fields, well-formed, land on the declaration. Fields are
// asserted individually rather than with reflect.DeepEqual, because caPool holds
// the system roots and does not compare cleanly.
func TestTheS2bFieldsLoadOntoTheDecl(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	var pemBytes bytes.Buffer
	if err := pem.Encode(&pemBytes, &pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(caPath, pemBytes.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	file := fmt.Sprintf(`{"services":{"a":{"url":"https://h","grants":"open","private":true,"loopback":true,"ca_file":%q,"timeout":"100ms","max_response_bytes":4096}}}`, caPath)
	decls, err := loadServicesFile(writeServicesFile(t, file))
	if err != nil {
		t.Fatalf("a file carrying all five S2b fields was refused: %v", err)
	}
	d := decls["a"]
	if !d.private {
		t.Error("private did not load")
	}
	if !d.loopback {
		t.Error("loopback did not load")
	}
	if d.timeout != 100*time.Millisecond {
		t.Errorf("timeout = %v, want 100ms", d.timeout)
	}
	if d.maxResponseBytes != 4096 {
		t.Errorf("maxResponseBytes = %d, want 4096", d.maxResponseBytes)
	}
	if d.responseLimit() != 4096 {
		t.Errorf("responseLimit() = %d, want the per-service 4096", d.responseLimit())
	}
	if d.caFile != caPath {
		t.Errorf("caFile = %q, want %q", d.caFile, caPath)
	}
	sum := sha256.Sum256(pemBytes.Bytes())
	if want := "sha256:" + hex.EncodeToString(sum[:]); d.caDigest != want {
		t.Errorf("caDigest = %q, want %q (the CONTENT digest)", d.caDigest, want)
	}
	if d.caPool == nil {
		t.Error("caPool is nil; the bundle was read but not turned into a pool")
	}
}

func TestTwoBadEntriesNameTheFirstInTheFile(t *testing.T) {
	f := writeServicesFile(t, `{"services":{"zz":{"url":"https://h"},"aa":{"url":"https://h"}}}`)
	for i := 0; i < 20; i++ {
		_, err := loadServicesFile(f)
		if err == nil || !strings.Contains(err.Error(), `"zz"`) {
			t.Fatalf("run %d: error %v does not name the first entry in the file, zz", i, err)
		}
	}
}

// TestAFieldFromALaterReleaseIsRefusedByName pins that the one field this
// release does not accept is refused, and named.
//
// S3 EDITED IT, as S2b did before: its four fields (credential_header,
// credential_file, credential_env, secrets) now LOAD, so they left this map
// (and laterReleaseFields) and their null/type-error cases moved to
// TestAServicesFileIsRefusedAtBoot. tenant_auth_header stays, refused because
// the design does not yet say where its secret name is written (recorded
// question S-a) -- not because it arrives "in a later release", which is the
// release this PR is. The struct-vs-map cross-check below still holds by
// construction: the four are struct fields and not map entries.
func TestAFieldFromALaterReleaseIsRefusedByName(t *testing.T) {
	// The list is written out HERE and not read from laterReleaseFields: a test
	// that ranged over the map under test would pass with a name deleted from it.
	for field, reason := range map[string]string{
		"tenant_auth_header": "does not yet say",
	} {
		for _, val := range []string{`true`, `null`} {
			t.Run(field+"/"+val, func(t *testing.T) {
				_, err := loadServicesFile(writeServicesFile(t,
					fmt.Sprintf(`{"services":{"a":{"url":"https://h","grants":"open","%s":%s}}}`, field, val)))
				if err == nil {
					t.Fatalf("a file with %q loaded", field)
				}
				for _, w := range []string{`"` + field + `"`, "not supported by this release", reason} {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("error %q does not contain %q", err, w)
					}
				}
			})
		}
	}
	// A second reading of the same property, from the struct rather than a file.
	for _, f := range jsonFieldNames(servicesFileEntry{}) {
		if _, later := laterReleaseFields[f]; later {
			t.Errorf("%q is a field of the loader's struct and also listed as arriving later", f)
		}
	}
}

func TestANameInBothTheFileAndTheFlagIsRefused(t *testing.T) {
	file, err := loadServicesFile(writeServicesFile(t, validServicesFile))
	if err != nil {
		t.Fatal(err)
	}
	flag, err := parseServiceEndpoints("crm=https://crm.internal")
	if err != nil {
		t.Fatal(err)
	}
	merged, err := mergeServiceDecls(flag, file)
	if err != nil {
		t.Fatalf("disjoint names were refused: %v", err)
	}
	if len(merged) != 3 || !merged["crm"].legacy || merged["billing"].legacy {
		t.Fatalf("merged = %+v", merged)
	}
	clash, _ := parseServiceEndpoints("priorauth=https://other.internal,billing=https://b2.internal")
	for i := 0; i < 20; i++ {
		_, err = mergeServiceDecls(clash, file)
		if err == nil || !strings.Contains(err.Error(), `"billing"`) {
			t.Fatalf("run %d: err = %v, want the sorted-first clash, billing", i, err)
		}
	}
}

func TestParseServiceEndpointsFillsTheLegacyRecord(t *testing.T) {
	got, err := parseServiceEndpoints("bill-ing_2=https://h/")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]serviceDecl{"bill-ing_2": {base: "https://h", grants: "open", legacy: true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
