package cleat

import (
	"encoding/json"
	"fmt"
)

// JSONResult is what an update handler returns: a JSON document, or nothing (cleat#4615).
//
// It is a struct with an unexported field and not `type JSONResult string`, on purpose. A named string type accepts an untyped string constant, so `return "done", nil`
// would still compile, which is the one thing this type exists to refuse: the host fails an update whose result is not a JSON document (cleat#4611), and the author finds out
// at run time. With an opaque struct that line is a compile error, and the two honest spellings are below.
//
// There is deliberately no constructor that takes text and does not check it. RawJSON validates, and JSON encodes; nothing exported builds a JSONResult from text that is not
// a document. The only code that hands the host raw text is the two test guests that test the host's refusal of it (testdata/updateresults and updateresultswait), and they
// write this type's one field with a guarded unsafe cast, which Go allows against any struct and which no application reaches by accident.
//
//	return cleat.JSON(map[string]any{"approved": true})   // a value, encoded once
//	return cleat.JSON("done")                              // the document "done"
//	return cleat.RawJSON(`{"approved":true}`)              // JSON text you already have, checked
//	return cleat.JSONResult{}, nil                         // no result: the caller's promise resolves with null
//
// The zero value is "no result" and resolves the caller's promise with `null`, the same as a handler that returns nothing in the other SDKs.
type JSONResult struct{ doc string }

// JSON encodes v as the handler's result, once. A string is encoded as a JSON string: JSON("done") is the document "done", not the text done. To pass on text that is already
// JSON, use RawJSON, which does not encode it a second time.
func JSON(v any) (JSONResult, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return JSONResult{}, fmt.Errorf("cleat: an update handler's result is not encodable as JSON: %w", err)
	}
	return JSONResult{doc: string(b)}, nil
}

// RawJSON wraps text that is already a JSON document, after checking that it is one. It does not encode it again: RawJSON(`"a"`) is the document "a", where JSON(`"a"`) is the
// document "\"a\"". Text that is not JSON is an error here, at the line that wrote it, instead of a failed update later.
func RawJSON(doc string) (JSONResult, error) {
	if !json.Valid([]byte(doc)) {
		return JSONResult{}, fmt.Errorf("cleat: RawJSON was given text that is not a JSON document: %q (use JSON(v) to encode a value)", doc)
	}
	return JSONResult{doc: doc}, nil
}

// String is the document, or the empty string for "no result". It is what the SDK hands the host.
func (r JSONResult) String() string { return r.doc }
