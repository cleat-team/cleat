package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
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

func TestAServicesFileIsRefusedAtBoot(t *testing.T) {
	ok := `"url":"https://h","grants":"open"`
	tmplOps := `"path_template":"/{operation}","operations":["A"]`
	for _, tc := range []struct{ name, file, wants string }{
		{"unknown_field", `{"services":{"a":{` + ok + `,"privat":true}}}`, `unknown field "privat"`},
		{"grants_twice_required_then_open", `{"services":{"a":{"url":"https://h","grants":"required","grants":"open"}}}`, "appears twice"},
		{"grants_case_variant", `{"services":{"a":{"url":"https://h","grants":"required","Grants":"open"}}}`, "must be spelled"},
		{"Services_beside_services", `{"services":{"a":{` + ok + `}},"Services":{}}`, "must be spelled"},
		{"services_twice", `{"services":{"a":{` + ok + `}},"services":{}}`, "appears twice"},
		{"URL_not_url", `{"services":{"a":{"URL":"https://h","grants":"open"}}}`, "must be spelled"},
		{"grants_missing", `{"services":{"a":{"url":"https://h"}}}`, "grants is required"},
		{"grants_required", `{"services":{"a":{"url":"https://h","grants":"required"}}}`, "later release"},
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

func TestTwoBadEntriesNameTheFirstInTheFile(t *testing.T) {
	f := writeServicesFile(t, `{"services":{"zz":{"url":"https://h"},"aa":{"url":"https://h"}}}`)
	for i := 0; i < 20; i++ {
		_, err := loadServicesFile(f)
		if err == nil || !strings.Contains(err.Error(), `"zz"`) {
			t.Fatalf("run %d: error %v does not name the first entry in the file, zz", i, err)
		}
	}
}

// TestAFieldFromALaterReleaseIsRefusedByName pins that none of S2b's or S3's
// fields is known to the loader yet. S2b and S3 edit THIS test when they add a
// field, and say so.
func TestAFieldFromALaterReleaseIsRefusedByName(t *testing.T) {
	// The list is written out HERE and not read from laterReleaseFields: a test
	// that ranged over the map under test would pass with a name deleted from it.
	for field, slice := range map[string]string{
		"private": "S2b", "loopback": "S2b", "ca_file": "S2b", "timeout": "S2b", "max_response_bytes": "S2b",
		"credential_header": "S3", "credential_file": "S3", "credential_env": "S3", "tenant_auth_header": "S3", "secrets": "S3",
	} {
		for _, val := range []string{`true`, `null`} {
			t.Run(field+"/"+val, func(t *testing.T) {
				_, err := loadServicesFile(writeServicesFile(t,
					fmt.Sprintf(`{"services":{"a":{"url":"https://h","grants":"open","%s":%s}}}`, field, val)))
				if err == nil {
					t.Fatalf("a file with %q loaded", field)
				}
				for _, w := range []string{`"` + field + `"`, "later release", slice} {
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
