package auditexpect

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

// FromExports extracts coverage from the checkpoints of verified, full JSONL
// exports. Supply one reader per schema, with one or both stream exports
// concatenated in that reader. Event contents and chain integrity require
// separate verification.
func FromExports(files map[string]io.Reader) (Expectation, error) {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	var e Expectation
	var tenant string
	for _, name := range names {
		if name == "" || !utf8.ValidString(name) || files[name] == nil {
			return Expectation{}, fmt.Errorf("invalid audit export input for schema %q", name)
		}
		streams, err := exportStreams(files[name], &tenant)
		if err != nil {
			return Expectation{}, fmt.Errorf("audit export for schema %q: %w", name, err)
		}
		if len(streams) > 0 {
			e.Schemas = append(e.Schemas, Schema{Schema: name, Streams: streams})
		}
	}
	return validated(e)
}

func exportStreams(input io.Reader, tenant *string) ([]Stream, error) {
	r := bufio.NewReader(input)
	seen := make(map[string]bool)
	var streams []Stream
	pending := false
	for line := 1; ; line++ {
		raw, err := r.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
		if len(raw) != 0 {
			checkpoint, parseErr := exportRecord(raw, tenant)
			if parseErr != nil {
				return nil, fmt.Errorf("line %d: %w", line, parseErr)
			}
			pending = checkpoint == nil
			if checkpoint != nil {
				if seen[checkpoint.Stream] {
					return nil, fmt.Errorf("line %d: duplicate %s checkpoint", line, checkpoint.Stream)
				}
				seen[checkpoint.Stream] = true
				if checkpoint.Seq > 0 || checkpoint.Events > 0 {
					streams = append(streams, *checkpoint)
				}
			}
		}
		if err == io.EOF {
			break
		}
	}
	if len(seen) == 0 || pending {
		return nil, fmt.Errorf("missing checkpoint at end of export")
	}
	return streams, nil
}

func exportRecord(raw []byte, tenant *string) (*Stream, error) {
	fields, err := object(raw)
	if err != nil {
		// The JSON decoder may quote bytes from an event payload in its error.
		return nil, fmt.Errorf("malformed JSON record")
	}
	var kind, id string
	if err := field(fields, "type", &kind); err != nil {
		return nil, err
	}
	if err := field(fields, "tenant_id", &id); err != nil {
		return nil, err
	}
	if id == "" || (*tenant != "" && *tenant != id) {
		return nil, fmt.Errorf("missing or inconsistent tenant")
	}
	*tenant = id
	switch kind {
	case "event":
		return nil, nil
	case "checkpoint":
		for name := range fields {
			switch name {
			case "type", "tenant_id", "stream", "head_seq", "head_hash",
				"floor_seq", "floor_hash", "from", "to", "after_seq", "events", "unchained":
			default:
				return nil, fmt.Errorf("unknown checkpoint field")
			}
		}
		for _, name := range []string{"from", "to", "after_seq"} {
			if raw, ok := fields[name]; ok && !bytes.Equal(raw, []byte("null")) {
				return nil, fmt.Errorf("export is restricted by %q", name)
			}
		}
		var stream Stream
		if err := readStream(fields, &stream, "head_seq", "head_hash"); err != nil {
			return nil, err
		}
		stream.Hash = strings.ToLower(stream.Hash)
		if err := validateStream(stream); err != nil {
			return nil, err
		}
		return &stream, nil
	default:
		return nil, fmt.Errorf("unknown record type")
	}
}
