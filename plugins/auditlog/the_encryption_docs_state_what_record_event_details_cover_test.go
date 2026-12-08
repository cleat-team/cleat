package auditlog

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

var wsRun = regexp.MustCompile(`\s+`)

func readDoc(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile("../../docs/" + rel)
	if err != nil {
		t.Fatal(err)
	}
	return wsRun.ReplaceAllString(string(b), " ")
}

// TestTheEncryptionDocsStateWhatRecordEventDetailsCover pins the sentences cleat#4550 added
// to the docs, so a change to what ships cannot leave the prose behind. It reads files
// outside the package, so run it with -count=1: go test's cache does not see them.
func TestTheEncryptionDocsStateWhatRecordEventDetailsCover(t *testing.T) {
	for _, c := range []struct{ doc, anchor string }{
		{"explanation/security-model.md", "Under `--encrypt-sensitive-payloads`, audit-log's `record_event` `details` are sealed with the plugin key into `audit_events.metadata`, and the audit chain hashes the ciphertext"},
		{"how-to/rotate-payload-encryption-key.md", "Do not destroy a retired key file while any audit row sealed under it is still within `domain_retention_days`: archive it."},
		{"reference/audit-log.md", "the row carries `metadata_sealed: true` and `metadata` holds the envelope"},
	} {
		if !strings.Contains(readDoc(t, c.doc), c.anchor) {
			t.Errorf("%s no longer says: %s", c.doc, c.anchor)
		}
	}
	howto := readDoc(t, "how-to/rotate-payload-encryption-key.md")
	for _, stale := range []string{"Nothing in the shipped plugin set uses it today", "once one exists"} {
		if strings.Contains(howto, stale) {
			t.Errorf("how-to/rotate-payload-encryption-key.md still says %q, which cleat#4550 made false", stale)
		}
	}
}
