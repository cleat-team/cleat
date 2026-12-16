// Package auditexpect defines the audit coverage carried in X-Audit-Expect.
package auditexpect

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

const headerLimit = 16 * 1024

// Expectation describes the audit coverage required before a checked tenant drop.
type Expectation struct {
	Schemas       []Schema `json:"schemas"`
	UnchainedLoss string   `json:"unchained_loss,omitempty"`
}

// Schema groups the expected streams in an audit schema.
type Schema struct {
	Schema  string   `json:"schema"`
	Streams []Stream `json:"streams"`
}

// Stream describes an audit head and its retained row counts.
type Stream struct {
	Stream    string `json:"stream"`
	Seq       int64  `json:"seq"`
	Hash      string `json:"hash"`
	Events    int64  `json:"events"`
	Unchained int64  `json:"unchained"`
}

// AcceptUnchainedLoss records acceptance of loss of rows outside the hash chain.
func (e Expectation) AcceptUnchainedLoss() Expectation {
	e.UnchainedLoss = "accepted"
	return e
}

// DecodeHeader decodes and validates an unpadded base64url audit expectation.
func DecodeHeader(header string) (Expectation, error) {
	if len(header) > headerLimit || strings.ContainsAny(header, "\r\n") {
		return Expectation{}, fmt.Errorf("invalid audit expectation header size or alphabet")
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(header)
	if err != nil {
		return Expectation{}, fmt.Errorf("decode audit expectation: %w", err)
	}

	if err := validateHeaderShape(data); err != nil {
		return Expectation{}, err
	}
	var e Expectation
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&e); err != nil {
		return Expectation{}, fmt.Errorf("decode audit expectation JSON: %w", err)
	}
	return validated(e)
}

// Validate the literal keys and presence before decoding typed values. The
// standard decoder otherwise accepts case variants and null scalar values.
func validateHeaderShape(data []byte) error {
	if !jsontext.Value(data).IsValid() {
		return fmt.Errorf("malformed audit expectation JSON")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return fmt.Errorf("expected audit expectation object")
	}
	if raw, ok := fields["unchained_loss"]; ok {
		var acceptance string
		if err := json.Unmarshal(raw, &acceptance); err != nil || acceptance != "accepted" {
			return fmt.Errorf("invalid unchained_loss")
		}
		delete(fields, "unchained_loss")
	}
	if err := requireFields(fields, "schemas"); err != nil {
		return err
	}
	var schemas []map[string]json.RawMessage
	if err := json.Unmarshal(fields["schemas"], &schemas); err != nil {
		return fmt.Errorf("expected schemas array of objects: %w", err)
	}
	for _, schema := range schemas {
		if err := requireFields(schema, "schema", "streams"); err != nil {
			return err
		}
		var streams []map[string]json.RawMessage
		if err := json.Unmarshal(schema["streams"], &streams); err != nil {
			return fmt.Errorf("expected streams array of objects: %w", err)
		}
		for _, stream := range streams {
			if err := requireFields(stream, "stream", "seq", "hash", "events", "unchained"); err != nil {
				return err
			}
		}
	}
	return nil
}

func requireFields(fields map[string]json.RawMessage, names ...string) error {
	for _, name := range names {
		if missingField(fields[name]) {
			return fmt.Errorf("missing or null %q", name)
		}
	}
	if len(fields) != len(names) {
		return fmt.Errorf("unknown audit expectation field")
	}
	return nil
}

func missingField(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(raw, []byte("null"))
}

func readStream(fields map[string]json.RawMessage, stream *Stream, seq, hash string) error {
	for _, f := range []struct {
		name string
		dest any
	}{
		{"stream", &stream.Stream}, {seq, &stream.Seq}, {hash, &stream.Hash},
		{"events", &stream.Events}, {"unchained", &stream.Unchained},
	} {
		if err := field(fields, f.name, f.dest); err != nil {
			return err
		}
	}
	return nil
}

// object reads an exact-key object and rejects duplicate keys before they can be lost.
func object(data []byte) (map[string]json.RawMessage, error) {
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("invalid UTF-8 in JSON")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, fmt.Errorf("expected JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return nil, fmt.Errorf("read JSON key: %w", err)
		}
		key := token.(string)
		if _, exists := fields[key]; exists {
			return nil, fmt.Errorf("duplicate JSON key %q", key)
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return nil, fmt.Errorf("read JSON value: %w", err)
		}
		fields[key] = value
	}
	if _, err := d.Token(); err != nil {
		return nil, fmt.Errorf("close JSON object: %w", err)
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing JSON input")
	}
	return fields, nil
}

func field(fields map[string]json.RawMessage, name string, dest any) error {
	raw := fields[name]
	if missingField(raw) {
		return fmt.Errorf("missing or null %q", name)
	}
	if err := json.Unmarshal(raw, dest); err != nil {
		return fmt.Errorf("invalid %q: %w", name, err)
	}
	return nil
}

// EncodeHeader validates and encodes a canonical audit expectation.
func EncodeHeader(e Expectation) (string, error) {
	e, err := validated(e)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	if base64.RawURLEncoding.EncodedLen(len(data)) > headerLimit {
		return "", fmt.Errorf("audit expectation exceeds %d encoded bytes", headerLimit)
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func validated(e Expectation) (Expectation, error) {
	if e.UnchainedLoss != "" && e.UnchainedLoss != "accepted" {
		return Expectation{}, fmt.Errorf("invalid unchained_loss")
	}
	e = canonical(e)
	for i, schema := range e.Schemas {
		if schema.Schema == "" || !utf8.ValidString(schema.Schema) || len(schema.Streams) == 0 ||
			(i > 0 && e.Schemas[i-1].Schema == schema.Schema) {
			return Expectation{}, fmt.Errorf("invalid or duplicate audit schema %q", schema.Schema)
		}
		for j, stream := range schema.Streams {
			if j > 0 && schema.Streams[j-1].Stream == stream.Stream {
				return Expectation{}, fmt.Errorf("duplicate audit stream %q in schema %q", stream.Stream, schema.Schema)
			}
			if err := validateStream(stream); err != nil {
				return Expectation{}, fmt.Errorf("audit schema %q: %w", schema.Schema, err)
			}
		}
	}
	return e, nil
}

func validateStream(s Stream) error {
	if s.Stream != "access" && s.Stream != "domain" {
		return fmt.Errorf("unknown audit stream %q", s.Stream)
	}
	hash, err := hex.DecodeString(s.Hash)
	if err != nil || len(hash) != 32 {
		return fmt.Errorf("invalid hash for audit stream %q", s.Stream)
	}
	if s.Seq < 0 || s.Events < 0 || s.Unchained < 0 || s.Unchained > s.Events ||
		(s.Seq == 0 && (s.Events != s.Unchained || s.Hash != strings.Repeat("0", 64))) {
		return fmt.Errorf("invalid head or row counts for audit stream %q", s.Stream)
	}
	return nil
}

func canonical(e Expectation) Expectation {
	e.Schemas = append(make([]Schema, 0, len(e.Schemas)), e.Schemas...)
	slices.SortFunc(e.Schemas, func(a, b Schema) int { return strings.Compare(a.Schema, b.Schema) })
	for i := range e.Schemas {
		streams := slices.Clone(e.Schemas[i].Streams)
		slices.SortFunc(streams, func(a, b Stream) int { return strings.Compare(a.Stream, b.Stream) })
		for j := range streams {
			streams[j].Hash = strings.ToLower(streams[j].Hash)
		}
		e.Schemas[i].Streams = streams
	}
	return e
}

// EqualCoverage reports whether both expectations describe the same schema and
// stream sets, heads and counts, independently of acceptance of unchained loss.
func EqualCoverage(expected, observed Expectation) bool {
	a, b := canonical(expected), canonical(observed)
	if len(a.Schemas) != len(b.Schemas) {
		return false
	}
	for i, s := range a.Schemas {
		other := b.Schemas[i]
		if s.Schema != other.Schema || !slices.Equal(s.Streams, other.Streams) ||
			(i > 0 && a.Schemas[i-1].Schema == s.Schema) {
			return false
		}
		for j := 1; j < len(s.Streams); j++ {
			if s.Streams[j-1].Stream == s.Streams[j].Stream {
				return false
			}
		}
	}
	return true
}
