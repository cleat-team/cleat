package auditlog

// S2 (cleat#4543): GET /audit/export exports ONE chain per call, access by default, and
// its checkpoint names the chain. A cursor is only valid on the chain that issued it.

import (
	"encoding/base64"
	"net/url"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// TestAnExportNamesItsStreamAndCarriesOnlyItsRows is TASK's test (j).
func TestAnExportNamesItsStreamAndCarriesOnlyItsRows(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant := uuid.New()
		accessIDs := []string{
			requestRow(e, p, tenant, "user-a", "GET", "/api/one"),
			requestRow(e, p, tenant, "user-a", "POST", "/api/two"),
		}
		domainIDs := []string{
			domainRunRow(e, p, tenant, uuid.NewString(), "t1", "user-a"),
			domainRunRow(e, p, tenant, uuid.NewString(), "t2", "user-b"),
		}
		// ids() sorts, so compare against sorted expectations.
		sort.Strings(accessIDs)
		sort.Strings(domainIDs)

		export := func(target string) (events []exportEvent, cp *exportCheckpoint, code int, body string) {
			code, body = e.get(p, tenant, target)
			if code == 200 {
				events, cp, _ = exportLines(t, body)
			}
			return
		}

		// The default is the access chain, and the checkpoint says so.
		evs, cp, code, body := export("/audit/export")
		if code != 200 || cp == nil {
			t.Fatalf("GET /audit/export: %d %s", code, body)
		}
		if cp.Stream != streamAccess {
			t.Errorf("the default export's checkpoint names stream %q, want %q", cp.Stream, streamAccess)
		}
		if got := ids(evs); !sameStrings(got, accessIDs) {
			t.Errorf("the default export carried %v, want the access rows %v", got, accessIDs)
		}

		// A domain export carries only the domain rows, and its checkpoint names the chain.
		devs, dcp, code, body := export("/audit/export?stream=domain")
		if code != 200 || dcp == nil {
			t.Fatalf("GET /audit/export?stream=domain: %d %s", code, body)
		}
		if dcp.Stream != streamDomain {
			t.Errorf("the domain export's checkpoint names stream %q, want %q", dcp.Stream, streamDomain)
		}
		if got := ids(devs); !sameStrings(got, domainIDs) {
			t.Errorf("the domain export carried %v, want the domain rows %v", got, domainIDs)
		}
		for _, banned := range accessIDs {
			for _, got := range devs {
				if got.ID == banned {
					t.Errorf("the domain export carried the access row %s", banned)
				}
			}
		}

		// A cursor from one chain is refused on the other, and keeps working on its own.
		if len(evs) == 0 || evs[0].Cursor == "" {
			t.Fatalf("the access export handed out no cursor")
		}
		accessCursor := evs[0].Cursor
		if code, body := e.get(p, tenant, "/audit/export?stream=domain&cursor="+url.QueryEscape(accessCursor)); code != 400 || !strings.Contains(body, "another stream") {
			t.Errorf("an access cursor on a domain export: %d %s, want 400 naming another stream", code, body)
		}
		if code, body := e.get(p, tenant, "/audit/export?cursor="+url.QueryEscape(accessCursor)); code != 200 {
			t.Errorf("an access cursor on an access export: %d %s, want 200", code, body)
		}

		// An OLD-form export cursor carries no stream and reads as access. It keeps working on
		// an access export and is refused on a domain one -- the same decision 4 the events
		// cursor makes, pinned here for the export's own parser.
		oldForm := base64.RawURLEncoding.EncodeToString([]byte("c:1"))
		if code, body := e.get(p, tenant, "/audit/export?cursor="+url.QueryEscape(oldForm)); code != 200 {
			t.Errorf("an old-form cursor on an access export: %d %s, want 200", code, body)
		}
		if code, body := e.get(p, tenant, "/audit/export?stream=domain&cursor="+url.QueryEscape(oldForm)); code != 400 || !strings.Contains(body, "another stream") {
			t.Errorf("an old-form cursor on a domain export: %d %s, want 400 naming another stream", code, body)
		}

		// A stream that names no chain is a 400, not a silent default.
		if code, body := e.get(p, tenant, "/audit/export?stream=sideways"); code != 400 {
			t.Errorf("GET /audit/export?stream=sideways: %d %s, want 400", code, body)
		}
	})
}
