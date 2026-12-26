package auditexpect

import (
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
)

func checkpoint(stream, tenant string, seq, events, unchained int64) string {
	hash := zeroHash
	if seq > 0 {
		hash = sampleHash
	}
	return fmt.Sprintf(`{"type":"checkpoint","stream":%q,"tenant_id":%q,"head_seq":%d,"head_hash":%q,"floor_seq":0,"floor_hash":%q,"from":null,"to":null,"after_seq":null,"events":%d,"unchained":%d}`+"\n",
		stream, tenant, seq, hash, zeroHash, events, unchained)
}

func TestFromExports(t *testing.T) {
	hugeEvent := `{"type":"event","tenant_id":"t","path":"` + strings.Repeat("x", 1024*1024) + "\"}\n"
	files := map[string]io.Reader{
		"b":     strings.NewReader(checkpoint("domain", "t", 0, 0, 0) + hugeEvent + strings.TrimSpace(checkpoint("access", "t", 3, 1, 0))),
		"a":     strings.NewReader(checkpoint("domain", "t", 12, 0, 0) + checkpoint("access", "t", 0, 2, 2)),
		"empty": strings.NewReader(checkpoint("access", "t", 0, 0, 0)),
	}
	want := Expectation{Schemas: []Schema{
		{"a", []Stream{{"access", 0, zeroHash, 2, 2}, {"domain", 12, sampleHash, 0, 0}}},
		{"b", []Stream{{"access", 3, sampleHash, 1, 0}}},
	}}
	got, err := FromExports(files)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("FromExports = %+v, %v", got, err)
	}
	empty, err := FromExports(nil)
	if err != nil || len(empty.Schemas) != 0 {
		t.Fatalf("empty export set = %+v, %v", empty, err)
	}
}

func TestFromExportsRefusals(t *testing.T) {
	event := `{"type":"event","tenant_id":"t"}` + "\n"
	access := checkpoint("access", "t", 3, 1, 0)
	empty := checkpoint("access", "t", 0, 0, 0)
	for name, raw := range map[string]string{
		"empty file":                   "",
		"event only":                   event,
		"pending after checkpoint":     access + event,
		"mixed tenant":                 event + checkpoint("access", "other", 3, 1, 0),
		"duplicate stream after empty": empty + access,
		"malformed event":              event[:len(event)-3] + "\n" + access,
		"duplicate event metadata":     strings.Replace(event, `"tenant_id":"t"`, `"tenant_id":"t","tenant_id":"t"`, 1) + access,
		"unknown record":               strings.Replace(event, "event", "other", 1) + access,
		"null head":                    strings.Replace(access, `"head_seq":3`, `"head_seq":null`, 1),
		"missing event count":          strings.Replace(access, `,"events":1`, "", 1),
		"from":                         strings.Replace(access, `"from":null`, `"from":"2026-01-01T00:00:00Z"`, 1),
		"to":                           strings.Replace(access, `"to":null`, `"to":"2026-01-01T00:00:00Z"`, 1),
		"after_seq":                    strings.Replace(access, `"after_seq":null`, `"after_seq":0`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := FromExports(map[string]io.Reader{"s": strings.NewReader(raw)}); err == nil {
				t.Fatal("accepted malformed or incomplete export")
			}
		})
	}
	if _, err := FromExports(map[string]io.Reader{
		"a": strings.NewReader(access),
		"b": strings.NewReader(checkpoint("access", "other", 3, 1, 0)),
	}); err == nil {
		t.Fatal("accepted exports for different tenants")
	}
	readErr := errors.New("read failed")
	if _, err := FromExports(map[string]io.Reader{"s": io.MultiReader(strings.NewReader(access), iotest.ErrReader(readErr))}); !errors.Is(err, readErr) {
		t.Fatalf("reader error = %v", err)
	}
}
