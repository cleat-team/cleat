package main

// cleat#4877, child C1: every $ref in the served document resolves, and the
// seven response slots this child filled use component references rather than
// inlined copies.
//
// Tier 1: no database, no environment, no skip.

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// collectRefs walks v and appends every "$ref" string it finds, with the path it
// was found at so a failure can name the site.
func collectRefs(t *testing.T, v any, at string, out *[]string) {
	t.Helper()
	switch node := v.(type) {
	case map[string]any:
		for key, child := range node {
			if key == "$ref" {
				ref, ok := child.(string)
				if !ok {
					t.Errorf("%s.$ref is %T, not a string", at, child)
					continue
				}
				*out = append(*out, ref)
				continue
			}
			collectRefs(t, child, at+"/"+key, out)
		}
	case []any:
		for i, child := range node {
			collectRefs(t, child, fmt.Sprintf("%s/%d", at, i), out)
		}
	}
}

// resolveRef resolves ref as a JSON pointer into doc, unescaping ~1 and ~0.
func resolveRef(doc map[string]any, ref string) bool {
	if !strings.HasPrefix(ref, "#/") {
		return false
	}
	var current any = doc
	for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		object, ok := current.(map[string]any)
		if !ok {
			return false
		}
		current, ok = object[part]
		if !ok {
			return false
		}
	}
	return true
}

// TestEveryRefInTheDocumentResolves is the dangling-pointer guard.
//
// It is not enough on its own: the document already carried
// #/components/responses/Error and #/components/schemas/Error before this child,
// so an implementation that inlined every new component would still find two
// refs and pass. TestTheSevenSlotsRefComponents is the clause that can see that.
func TestEveryRefInTheDocumentResolves(t *testing.T) {
	doc := buildOpenAPIDocument(nil)

	var refs []string
	collectRefs(t, doc["paths"], "paths", &refs)
	collectRefs(t, doc["components"], "components", &refs)

	if len(refs) == 0 {
		t.Fatal("the document contains no $ref at all: a refactor that inlined everything would pass every other check")
	}
	for _, ref := range refs {
		if !resolveRef(doc, ref) {
			t.Errorf("dangling $ref %q: the document does not contain the target", ref)
		}
	}
}

// TestTheSevenSlotsRefComponents is the per-slot vacuity guard.
//
// The document-wide "at least one $ref" check above is satisfied by the
// pre-existing Error refs, so it cannot see a slot that published an inline copy
// of a mirror. This walks the seven slots this child documented and requires
// each 2XX body schema to reference at least one component schema -- the
// property this child introduces -- failing by name.
func TestTheSevenSlotsRefComponents(t *testing.T) {
	slots := []struct{ method, template string }{
		{http.MethodGet, "/api/workflows"},
		{http.MethodGet, "/api/workflows/{id}/terminal"},
		{http.MethodGet, "/api/workflows/{id}/history"},
		{http.MethodGet, "/api/dead-letters"},
		{http.MethodGet, "/api/instances/{id}"},
		{http.MethodGet, "/api/instances/{id}/state"},
		{http.MethodGet, "/api/instances/{id}/events"},
	}

	doc := buildOpenAPIDocument(nil)

	for _, slot := range slots {
		slot := slot
		t.Run(slot.method+" "+slot.template, func(t *testing.T) {
			op := findStaticOp(t, slot.method, slot.template)
			schema := componentResponseSchema(t, op)

			var refs []string
			collectRefs(t, schema, "schema", &refs)

			componentRefs := 0
			for _, ref := range refs {
				if !strings.HasPrefix(ref, "#/components/schemas/") {
					continue
				}
				componentRefs++
				if !resolveRef(doc, ref) {
					t.Errorf("the slot references %q, which the document does not contain", ref)
				}
			}
			if componentRefs == 0 {
				t.Errorf("%s %s serves no component $ref: its body schema is inlined, so it duplicates a mirror's fields instead of naming it",
					slot.method, slot.template)
			}
		})
	}
}
