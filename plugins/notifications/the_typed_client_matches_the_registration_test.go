package notifications

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// cleat#4526. cleat/pluginclients/notifications is hand-written, because this plugin registers with a raw
// scope.Register and unexported types. This test is what keeps the client's request and reply in step with
// the registration: it compares JSON tag NAMES only. A changed field TYPE passes it, and one such difference
// is deliberate (the plugin's uuid.UUID against the client's string).
//
// It reads ../../cleat/pluginclients/notifications/client.go, a file outside this package's directory, so
// `go test` cannot see it change in its cache key. Run it with -count=1.

// diffTags returns the tag names present on one side only, "plugin-only: x" or "client-only: x".
func diffTags(registered, client []string) []string {
	have := map[string]bool{}
	for _, t := range registered {
		have[t] = true
	}
	got := map[string]bool{}
	for _, t := range client {
		got[t] = true
	}
	var out []string
	for t := range have {
		if !got[t] {
			out = append(out, "plugin-only: "+t)
		}
	}
	for t := range got {
		if !have[t] {
			out = append(out, "client-only: "+t)
		}
	}
	sort.Strings(out)
	return out
}

func reflectTags(t reflect.Type) []string {
	var out []string
	for i := 0; i < t.NumField(); i++ {
		if tag := t.Field(i).Tag.Get("json"); tag != "" {
			out = append(out, strings.Split(tag, ",")[0])
		}
	}
	sort.Strings(out)
	return out
}

func clientTags(t *testing.T, file, structName string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, nil, 0)
	if err != nil {
		t.Fatalf("cannot read the typed client %s: %v", file, err)
	}
	var out []string
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name.Name != structName {
			return true
		}
		st, ok := ts.Type.(*ast.StructType)
		if !ok {
			return true
		}
		found = true
		for _, fld := range st.Fields.List {
			if fld.Tag == nil {
				continue
			}
			tag := reflect.StructTag(strings.Trim(fld.Tag.Value, "`")).Get("json")
			if tag != "" {
				out = append(out, strings.Split(tag, ",")[0])
			}
		}
		return false
	})
	if !found || len(out) == 0 {
		t.Fatalf("%s holds no struct %s with json tags: a parse that finds nothing must not pass", file, structName)
	}
	sort.Strings(out)
	return out
}

func TestTheTypedClientMatchesTheRegistration(t *testing.T) {
	const file = "../../cleat/pluginclients/notifications/client.go"
	for _, c := range []struct {
		client string
		typ    reflect.Type
	}{
		{"SendWebhookInput", reflect.TypeOf(sendWebhookInput{})},
		{"SendWebhookOutput", reflect.TypeOf(sendWebhookOutput{})},
	} {
		if d := diffTags(reflectTags(c.typ), clientTags(t, file, c.client)); len(d) != 0 {
			t.Errorf("%s differs from the plugin's registration: %v", c.client, d)
		}
	}
}

// The known-positive: the diff must say so when a tag is renamed.
func TestDiffTagsReportsARenamedTag(t *testing.T) {
	got := diffTags([]string{"webhook_id", "event_type"}, []string{"webhookId", "event_type"})
	want := []string{"client-only: webhookId", "plugin-only: webhook_id"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("diffTags = %v, want %v", got, want)
	}
}
