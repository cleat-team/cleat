package contract

import (
	"encoding/json"
	"strings"
	"testing"
)

// ---- the embedded registry ----

func TestTheEmbeddedRegistryLoadsWithOneCallRowPerExport(t *testing.T) {
	reg, err := Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if reg.SchemaVersion != SupportedSchemaVersion {
		t.Errorf("schema_version = %d, want %d", reg.SchemaVersion, SupportedSchemaVersion)
	}
	if reg.ABIVersion != SupportedABIVersion {
		t.Errorf("abi_version = %d, want %d", reg.ABIVersion, SupportedABIVersion)
	}
	var calls, guarantees int
	for _, c := range reg.Capabilities {
		switch c.Kind {
		case KindCall:
			calls++
		case KindGuarantee:
			guarantees++
		}
	}
	if calls != 58 {
		t.Errorf("registry has %d call rows, want 58 (one per export)", calls)
	}
	if guarantees != 2 {
		t.Errorf("registry has %d guarantee rows, want 2", guarantees)
	}
	if got := len(reg.Capabilities); got != 60 {
		t.Errorf("registry has %d rows, want 60", got)
	}
}

func TestRegistryRolesMatchTheSpecsOwnWords(t *testing.T) {
	reg, err := Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	want := map[string]string{
		"call.cleat_poll_work":              RolePlumbing,
		"call.cleat_complete":               RolePlumbing,
		"call.cleat_register_query_handler": RoleLegacyNoop,
	}
	for id, role := range want {
		c, ok := reg.Capability(id)
		if !ok {
			t.Fatalf("registry has no row for %q", id)
		}
		if c.Role != role {
			t.Errorf("%s role = %q, want %q", id, c.Role, role)
		}
	}
	// Everything else workflow-facing.
	for _, c := range reg.Capabilities {
		if _, pinned := want[c.ID]; pinned {
			continue
		}
		if c.Role != RoleWorkflowFacing {
			t.Errorf("%s role = %q, want %q", c.ID, c.Role, RoleWorkflowFacing)
		}
	}
}

// ---- file form decode: closed vocabularies (R7, R10, vacuous only) ----

func TestParseAdvertisementRefusesAnUnknownKey(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "unknown limit name",
			body: "schema_version: 1\ndeployment_tier: database\nimplementation: cleat-worker\nregistry_version: 1\ncapabilities:\n  - call.cleat_sleep\nlimits:\n  wasm-memry-max-mb: 1\n",
			want: "wasm-memry-max-mb",
		},
		{
			name: "unknown only key",
			body: "schema_version: 1\ndeployment_tier: database\nimplementation: cleat-worker\nregistry_version: 1\ncapabilities:\n  - id: guarantee.change-feed.cursor-expiry\n    only: {dialekt: [postgres]}\nlimits: {}\n",
			want: "dialekt",
		},
		{
			name: "unknown dialect value",
			body: "schema_version: 1\ndeployment_tier: database\nimplementation: cleat-worker\nregistry_version: 1\ncapabilities:\n  - id: guarantee.change-feed.cursor-expiry\n    only: {dialect: [postgre]}\nlimits: {}\n",
			want: "postgre",
		},
		{
			name: "vacuous empty dialect list",
			body: "schema_version: 1\ndeployment_tier: database\nimplementation: cleat-worker\nregistry_version: 1\ncapabilities:\n  - id: guarantee.change-feed.cursor-expiry\n    only: {dialect: []}\nlimits: {}\n",
			want: "claims the id in no shape",
		},
		{
			name: "vacuous empty mapping",
			body: "schema_version: 1\ndeployment_tier: database\nimplementation: cleat-worker\nregistry_version: 1\ncapabilities:\n  - id: guarantee.change-feed.cursor-expiry\n    only: {}\nlimits: {}\n",
			want: "claims the id in no shape",
		},
		{
			name: "unknown top-level key",
			body: "schema_version: 1\ndeployment_tier: database\nimplementation: cleat-worker\nregistry_version: 1\ncapabilities: [call.cleat_sleep]\nlimits: {}\nlimits_typo: {}\n",
			want: "limits_typo",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseAdvertisement([]byte(tc.body))
			if err == nil {
				t.Fatalf("ParseAdvertisement accepted a doctored file form; want an error naming %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not name %q", err, tc.want)
			}
		})
	}
}

func TestParseAdvertisementRefusesAnUnknownSchemaVersion(t *testing.T) {
	body := "schema_version: 2\ndeployment_tier: database\nimplementation: cleat-worker\nregistry_version: 1\ncapabilities: [call.cleat_sleep]\nlimits: {}\n"
	_, err := ParseAdvertisement([]byte(body))
	if err == nil || !strings.Contains(err.Error(), "schema_version 2") {
		t.Fatalf("err = %v, want one naming schema_version 2", err)
	}
}

func TestParseAdvertisementAcceptsTheQualifierForms(t *testing.T) {
	body := "schema_version: 1\ndeployment_tier: database\nimplementation: cleat-worker\nregistry_version: 1\ncapabilities:\n  - call.cleat_sleep\n  - id: guarantee.change-feed.cursor-expiry\n    only: {dialect: [postgres], sharded: false}\n  - id: call.cleat_fetch\n    only: {sharded: false}\nlimits:\n  max-body-size: 1048576\n  wasm-instance-timeout: 30s\n"
	ad, err := ParseAdvertisement([]byte(body))
	if err != nil {
		t.Fatalf("ParseAdvertisement: %v", err)
	}
	if len(ad.Capabilities) != 3 || ad.Capabilities[1].Only == nil {
		t.Fatalf("capabilities decoded wrong: %+v", ad.Capabilities)
	}
	if !ad.Capabilities[1].Only.Includes(Shape{Dialect: "postgres"}) {
		t.Error("only {dialect: [postgres], sharded: false} should include an unsharded postgres shape")
	}
	if ad.Capabilities[1].Only.Includes(Shape{Dialect: "mysql"}) {
		t.Error("only {dialect: [postgres]} should exclude mysql")
	}
}

// ---- BuildServed: the state table, the lazy read, and the flag ----

func shippedAd(t *testing.T) *FileAdvertisement {
	t.Helper()
	reg, err := Load()
	if err != nil {
		t.Fatalf("Load(): %v", err)
	}
	if len(reg.Capabilities) == 0 {
		t.Fatal("registry is empty")
	}
	body := []byte(minimalAdYAML)
	ad, err := ParseAdvertisement(body)
	if err != nil {
		t.Fatalf("ParseAdvertisement: %v", err)
	}
	return ad
}

// minimalAdYAML claims one id of each interesting kind plus a few plain calls.
const minimalAdYAML = `schema_version: 1
deployment_tier: database
implementation: cleat-worker
registry_version: 1
capabilities:
  - call.cleat_sleep
  - call.cleat_fetch
  - id: guarantee.change-feed.cursor-expiry
    only: {dialect: [postgres], sharded: false}
limits:
  max-body-size: 1048576
  max-priority-magnitude: 1000
  wasm-memory-max-mb: 256
  wasm-instance-timeout: 30s
  max-queued: 0
`

func TestBuildServedResolvesEveryState(t *testing.T) {
	reg, _ := Load()
	ad := shippedAd(t)
	limits := Limits{MaxBodySize: 1048576}

	cases := []struct {
		name        string
		shape       Shape
		switchValue bool
		switchReads int // how many times the reader must be invoked
		wantState   map[string]string
		wantByID    string // the id whose by.name must contain wantBy
		wantBy      string
	}{
		{
			name:        "flag off",
			shape:       Shape{Dialect: "postgres"},
			switchValue: true,
			switchReads: 1,
			wantState:   map[string]string{"call.cleat_fetch": "disabled", "guarantee.change-feed.cursor-expiry": "capabilities"},
			wantByID:    "call.cleat_fetch",
			wantBy:      "--enable-workflow-fetch",
		},
		{
			name:        "flag on",
			shape:       Shape{Dialect: "postgres", WorkflowFetchEnabled: true},
			switchValue: true,
			switchReads: 1,
			wantState:   map[string]string{"call.cleat_fetch": "capabilities", "guarantee.change-feed.cursor-expiry": "capabilities"},
		},
		{
			name:        "postgres switch off",
			shape:       Shape{Dialect: "postgres", WorkflowFetchEnabled: true},
			switchValue: false,
			switchReads: 1,
			wantState:   map[string]string{"guarantee.change-feed.cursor-expiry": "disabled"},
			wantByID:    "guarantee.change-feed.cursor-expiry",
			wantBy:      "the change-feed switch",
		},
		{
			name:        "mysql never reads the switch",
			shape:       Shape{Dialect: "mysql", WorkflowFetchEnabled: true},
			switchValue: false, // would say disabled if it were read
			switchReads: 0,
			wantState:   map[string]string{"guarantee.change-feed.cursor-expiry": "unavailable"},
			wantByID:    "guarantee.change-feed.cursor-expiry",
			wantBy:      "mysql",
		},
		{
			name:        "sharded never reads the switch",
			shape:       Shape{Dialect: "postgres", Sharded: true, WorkflowFetchEnabled: true},
			switchValue: false,
			switchReads: 0,
			wantState:   map[string]string{"guarantee.change-feed.cursor-expiry": "unavailable"},
			wantByID:    "guarantee.change-feed.cursor-expiry",
			wantBy:      "sharded worker",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			reader := func() (bool, error) {
				reads++
				return tc.switchValue, nil
			}
			served, err := BuildServed(reg, ad, tc.shape, limits, reader)
			if err != nil {
				t.Fatalf("BuildServed: %v", err)
			}
			if reads != tc.switchReads {
				t.Errorf("switch reader invoked %d times, want %d (the lazy read is the mechanism)", reads, tc.switchReads)
			}
			stateOf := func(id string) (string, StateSource) {
				for _, s := range served.Capabilities {
					if s == id {
						return "capabilities", StateSource{}
					}
				}
				for _, e := range served.Disabled {
					if e.ID == id {
						return "disabled", e.By
					}
				}
				for _, e := range served.Unavailable {
					if e.ID == id {
						return "unavailable", e.By
					}
				}
				return "absent", StateSource{}
			}
			for id, want := range tc.wantState {
				got, by := stateOf(id)
				if got != want {
					t.Errorf("%s state = %q, want %q", id, got, want)
				}
				if id == tc.wantByID && !strings.Contains(by.Name, tc.wantBy) {
					t.Errorf("%s by.name = %q, want it to contain %q", id, by.Name, tc.wantBy)
				}
			}
		})
	}
}

func TestBuildServedExcludedBeatsTheFlagAndTheSwitch(t *testing.T) {
	// An id the qualifier excludes is unavailable even when the flag is on and the
	// switch says on: the exclusion is decided first (worked example 6).
	reg, _ := Load()
	ad := &FileAdvertisement{
		SchemaVersion:   1,
		DeploymentTier:  "database",
		Implementation:  "cleat-worker",
		RegistryVersion: 1,
		Capabilities: []FileCapability{
			{ID: IDChangeFeed, Only: &Only{Dialect: []string{"postgres"}}},
		},
	}
	served, err := BuildServed(reg, ad, Shape{Dialect: "mysql"}, Limits{}, func() (bool, error) {
		t.Fatal("the switch reader must not be invoked for an excluded id")
		return false, nil
	})
	if err != nil {
		t.Fatalf("BuildServed: %v", err)
	}
	if len(served.Unavailable) != 1 || served.Unavailable[0].By.Kind != ByDialect {
		t.Fatalf("unavailable = %+v, want one dialect exclusion", served.Unavailable)
	}
}

func TestBuildServedPropagatesASwitchReadError(t *testing.T) {
	reg, _ := Load()
	ad := shippedAd(t)
	_, err := BuildServed(reg, ad, Shape{Dialect: "postgres"}, Limits{}, func() (bool, error) {
		return false, errBoom
	})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want the reader's error", err)
	}
}

var errBoom = &boomError{}

type boomError struct{}

func (*boomError) Error() string { return "boom" }

func TestBuildServedAlwaysAllocatesTheThreeStates(t *testing.T) {
	// An empty state must marshal as [] and never null (the design's served example
	// shows unavailable: []).
	reg, _ := Load()
	ad := &FileAdvertisement{
		SchemaVersion:   1,
		DeploymentTier:  "database",
		Implementation:  "cleat-worker",
		RegistryVersion: 1,
		Capabilities: []FileCapability{
			{ID: "call.cleat_sleep"},
		},
	}
	served, err := BuildServed(reg, ad, Shape{Dialect: "postgres"}, Limits{}, nil)
	if err != nil {
		t.Fatalf("BuildServed: %v", err)
	}
	body, err := json.Marshal(served)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, want := range []string{`"disabled":[]`, `"unavailable":[]`} {
		if !strings.Contains(string(body), want) {
			t.Errorf("body %s does not contain %s", body, want)
		}
	}
}

// ---- Validate (R1, R3, R4(i)) and ParseServed's fail-closed ----

func TestParseServedThenValidateRefusesAnUnknownID(t *testing.T) {
	// The served form reached from BYTES: this is the third read mode's entry point.
	reg, _ := Load()
	body := []byte(`{"schema_version":1,"deployment_tier":"database","implementation":"cleat-worker","registry_version":1,"capabilities":["call.not_a_real_call"],"disabled":[],"unavailable":[],"limits":{"max-body-size":1,"max-priority-magnitude":0,"wasm-memory-max-mb":0,"wasm-instance-timeout":"30s","max-queued":0}}`)
	served, err := ParseServed(body)
	if err != nil {
		t.Fatalf("ParseServed: %v", err)
	}
	findings, err := Validate(reg, served)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if len(findings) != 1 || findings[0].Code != InvalidTierSet {
		t.Fatalf("findings = %+v, want one invalid-tier-set", findings)
	}
	if !strings.Contains(findings[0].Detail, "call.not_a_real_call") {
		t.Errorf("detail %q does not name the unknown id", findings[0].Detail)
	}
}

func TestParseServedRefusesAnUnknownFieldAndSchemaVersion(t *testing.T) {
	bad := []string{
		`{"schema_version":1,"deployment_tier":"database","implementation":"x","registry_version":1,"capabilities":[],"disabled":[],"unavailable":[],"limits":{"max-body-size":1},"surprise":1}`,
		`{"schema_version":9,"deployment_tier":"database","implementation":"x","registry_version":1,"capabilities":[],"disabled":[],"unavailable":[]}`,
	}
	for _, body := range bad {
		if _, err := ParseServed([]byte(body)); err == nil {
			t.Errorf("ParseServed accepted %s", body)
		}
	}
}

func TestValidateRefusesAServedFormWhoseStatesOverlap(t *testing.T) {
	reg, _ := Load()
	served := &ServedAdvertisement{
		SchemaVersion:   1,
		RegistryVersion: 1,
		Capabilities:    []string{IDWorkflowFetch},
		Disabled:        []StateEntry{{ID: IDWorkflowFetch, By: StateSource{Kind: ByFlag, Name: FlagWorkflowFetch}}},
		Unavailable:     []StateEntry{},
	}
	findings, err := Validate(reg, served)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("findings = %+v, want one R4(i) finding", findings)
	}
	if !strings.Contains(findings[0].Detail, "both") || !strings.Contains(findings[0].Detail, IDWorkflowFetch) {
		t.Errorf("detail %q does not explain the overlap naming the id", findings[0].Detail)
	}
}

func TestValidateSaysUpdateTheToolForANewerVersion(t *testing.T) {
	reg, _ := Load()
	ad, err := ParseAdvertisement([]byte(minimalAdYAML))
	if err != nil {
		t.Fatalf("ParseAdvertisement: %v", err)
	}
	ad.RegistryVersion = 999
	findings, err := Validate(reg, ad)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("findings = %+v, want one", findings)
	}
	if !strings.Contains(findings[0].Detail, "update the tool") {
		t.Errorf("detail %q does not say update the tool", findings[0].Detail)
	}
	if strings.Contains(findings[0].Detail, "unknown id") {
		t.Errorf("detail %q conflates a newer version with an unknown id", findings[0].Detail)
	}
}

// ---- Conformance (R1, R2, R3) and Serve (refuse vs report) ----

func TestConformanceReportsAMissingWorkflowFacingID(t *testing.T) {
	reg, _ := Load()
	ad, err := ParseAdvertisement([]byte(minimalAdYAML))
	if err != nil {
		t.Fatalf("ParseAdvertisement: %v", err)
	}
	// minimalAdYAML omits call.cleat_sleep's neighbours, so there are many missing.
	findings := Conformance(reg, []*FileAdvertisement{ad})
	var namedSleep bool
	for _, f := range findings {
		if f.Code != TierLacksCapability {
			t.Errorf("finding %+v has code %q, want %q", f, f.Code, TierLacksCapability)
		}
		if f.ID == "call.cleat_sleep" {
			namedSleep = true
		}
	}
	if len(findings) == 0 {
		t.Fatal("Conformance reported nothing for an advertisement missing most workflow-facing ids")
	}
	if namedSleep {
		// call.cleat_sleep IS claimed by minimalAdYAML; it must not be reported.
		t.Error("Conformance reported call.cleat_sleep, which the advertisement lists")
	}
}

func TestConformanceRefusesAnUnknownID(t *testing.T) {
	// The third read mode: an unknown id fails closed here too, not only in Serve
	// and Validate.
	reg, _ := Load()
	ad := fullClaimAd(t, reg)
	ad.Capabilities = append(ad.Capabilities, FileCapability{ID: "call.not_a_real_call"})
	findings := Conformance(reg, []*FileAdvertisement{ad})
	if len(findings) != 1 {
		t.Fatalf("findings = %+v, want one naming the unknown id", findings)
	}
	if findings[0].Code != InvalidTierSet || findings[0].ID != "call.not_a_real_call" {
		t.Fatalf("finding = %+v, want invalid-tier-set naming call.not_a_real_call", findings[0])
	}
}

func TestConformanceAcceptsTheFullyClaimingForm(t *testing.T) {
	reg, _ := Load()
	ad := fullClaimAd(t, reg)
	if findings := Conformance(reg, []*FileAdvertisement{ad}); len(findings) != 0 {
		t.Fatalf("Conformance reported %v for a form claiming every live id", findings)
	}
}

// fullClaimAd claims every live registry id, qualified only where the design does.
func fullClaimAd(t *testing.T, reg *Registry) *FileAdvertisement {
	t.Helper()
	ad := &FileAdvertisement{SchemaVersion: 1, DeploymentTier: "database", Implementation: "cleat-worker", RegistryVersion: reg.RegistryVersion}
	for _, c := range reg.Capabilities {
		if c.ID == IDChangeFeed {
			sharded := false
			ad.Capabilities = append(ad.Capabilities, FileCapability{ID: c.ID, Only: &Only{Dialect: []string{"postgres"}, Sharded: &sharded}})
			continue
		}
		ad.Capabilities = append(ad.Capabilities, FileCapability{ID: c.ID})
	}
	return ad
}

func TestServeReportsRatherThanRefusesAMissingID(t *testing.T) {
	reg, _ := Load()
	ad := fullClaimAd(t, reg)
	// Drop one workflow-facing id: R2 is a report, not a refusal.
	var kept []FileCapability
	for _, c := range ad.Capabilities {
		if c.ID == "call.cleat_sleep" {
			continue
		}
		kept = append(kept, c)
	}
	ad.Capabilities = kept
	res, err := Serve(reg, ad, Shape{Dialect: "postgres", WorkflowFetchEnabled: true}, Limits{}, func() (bool, error) { return true, nil })
	if err != nil {
		t.Fatalf("Serve refused for an R2 gap; it must report instead: %v", err)
	}
	if len(res.NonConforming) != 1 || res.NonConforming[0] != "call.cleat_sleep" {
		t.Fatalf("NonConforming = %v, want [call.cleat_sleep]", res.NonConforming)
	}
	if res.Served.RegistryVersion != ad.RegistryVersion {
		t.Errorf("served header registry_version = %d, want %d", res.Served.RegistryVersion, ad.RegistryVersion)
	}
}

func TestServeRefusesAnUnknownID(t *testing.T) {
	reg, _ := Load()
	ad := fullClaimAd(t, reg)
	ad.Capabilities = append(ad.Capabilities, FileCapability{ID: "call.not_a_real_call"})
	_, err := Serve(reg, ad, Shape{Dialect: "postgres"}, Limits{}, func() (bool, error) { return true, nil })
	if err == nil || !strings.Contains(err.Error(), "call.not_a_real_call") {
		t.Fatalf("err = %v, want a refusal naming call.not_a_real_call", err)
	}
}

func TestServeUsesTheLimitValuesItIsGivenNotTheFileForms(t *testing.T) {
	reg, _ := Load()
	ad := fullClaimAd(t, reg)
	ad.Limits = Limits{MaxBodySize: 1, WasmMemoryMaxMB: 1}
	effective := Limits{MaxBodySize: 1 << 20, WasmMemoryMaxMB: 512, WasmInstanceTimeout: "45s"}
	res, err := Serve(reg, ad, Shape{Dialect: "postgres"}, effective, func() (bool, error) { return true, nil })
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if res.Served.Limits != effective {
		t.Errorf("served limits = %+v, want the effective values %+v", res.Served.Limits, effective)
	}
}

// ---- the liveness predicate decides something ----

func TestTheLivenessPredicateDecidesAtSyntheticVersions(t *testing.T) {
	// Every shipped row is since_registry 1 with no removal, so on real data the
	// predicate decides nothing. This synthetic registry makes it decide.
	body := []byte(`schema_version: 1
registry_version: 2
abi_version: 1
capabilities:
  - id: call.introduced_at_two
    kind: call
    role: workflow-facing
    spec: ABI.md#x
    since_registry: 2
  - id: call.removed_at_two
    kind: call
    role: workflow-facing
    spec: ABI.md#x
    since_registry: 1
    removed_registry: 2
  - id: call.live_throughout
    kind: call
    role: workflow-facing
    spec: ABI.md#x
    since_registry: 1
`)
	reg, err := parseRegistry(body)
	if err != nil {
		t.Fatalf("parseRegistry: %v", err)
	}
	liveAt1 := reg.liveIDs(1)
	if _, ok := liveAt1["call.introduced_at_two"]; ok {
		t.Error("call.introduced_at_two is live at version 1 but was introduced at 2")
	}
	if _, ok := liveAt1["call.removed_at_two"]; !ok {
		t.Error("call.removed_at_two is not live at version 1 but was removed at 2")
	}
	liveAt2 := reg.liveIDs(2)
	if _, ok := liveAt2["call.introduced_at_two"]; !ok {
		t.Error("call.introduced_at_two is not live at version 2")
	}
	if _, ok := liveAt2["call.removed_at_two"]; ok {
		t.Error("call.removed_at_two is live at version 2 but was removed at 2")
	}

	// R1: advertising an id before it exists is refused; advertising it at its
	// version is not.
	early := &FileAdvertisement{RegistryVersion: 1, Capabilities: []FileCapability{
		{ID: "call.introduced_at_two"}, {ID: "call.removed_at_two"}, {ID: "call.live_throughout"},
	}}
	findings, _ := Validate(reg, early)
	if len(findings) != 1 || findings[0].ID != "call.introduced_at_two" {
		t.Fatalf("findings at v1 = %+v, want one naming call.introduced_at_two", findings)
	}
	late := &FileAdvertisement{RegistryVersion: 2, Capabilities: []FileCapability{
		{ID: "call.introduced_at_two"}, {ID: "call.removed_at_two"}, {ID: "call.live_throughout"},
	}}
	findings, _ = Validate(reg, late)
	if len(findings) != 1 || findings[0].ID != "call.removed_at_two" {
		t.Fatalf("findings at v2 = %+v, want one naming call.removed_at_two", findings)
	}

	// R2 (Conformance): an id introduced at 2 is not required of a v1 advertisement.
	atOne := &FileAdvertisement{RegistryVersion: 1, Capabilities: []FileCapability{
		{ID: "call.removed_at_two"}, {ID: "call.live_throughout"},
	}}
	if findings := Conformance(reg, []*FileAdvertisement{atOne}); len(findings) != 0 {
		t.Fatalf("Conformance required an id not live at v1: %+v", findings)
	}
	// ... and is required at v2, where it is live.
	atTwo := &FileAdvertisement{RegistryVersion: 2, Capabilities: []FileCapability{
		{ID: "call.live_throughout"},
	}}
	findings = Conformance(reg, []*FileAdvertisement{atTwo})
	if len(findings) != 1 || findings[0].ID != "call.introduced_at_two" {
		t.Fatalf("Conformance at v2 = %+v, want one naming call.introduced_at_two", findings)
	}
}
