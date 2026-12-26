package auditexpect

import (
	"encoding/base64"
	"reflect"
	"strings"
	"testing"
)

const zeroHash = "0000000000000000000000000000000000000000000000000000000000000000"
const sampleHash = "abcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcd"

func TestHeaderRoundTrip(t *testing.T) {
	domain := Stream{Stream: "domain", Seq: 12, Hash: strings.ToUpper(sampleHash), Events: 5, Unchained: 2}
	access := Stream{Stream: "access", Hash: zeroHash}
	input := Expectation{Schemas: []Schema{{"z", []Stream{domain, access}}, {"a", []Stream{access}}}}
	ordered := Expectation{Schemas: []Schema{{"a", []Stream{access}}, {"z", []Stream{access, domain}}}}
	ordered.Schemas[1].Streams[1].Hash = sampleHash
	header, err := EncodeHeader(input)
	if err != nil {
		t.Fatal(err)
	}
	otherHeader, err := EncodeHeader(ordered)
	if err != nil || otherHeader != header {
		t.Fatalf("canonical header differs: %v", err)
	}
	got, err := DecodeHeader(header)
	if err != nil || !reflect.DeepEqual(got, ordered) {
		t.Fatalf("decoded expectation = %+v, %v", got, err)
	}
	if input.Schemas[0].Schema != "z" || input.Schemas[0].Streams[0] != domain {
		t.Fatalf("encoding mutated input: %+v", input)
	}
	acceptedHeader, err := EncodeHeader(input.AcceptUnchainedLoss())
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := DecodeHeader(acceptedHeader)
	if err != nil || accepted.UnchainedLoss != "accepted" || !EqualCoverage(got, accepted) || input.UnchainedLoss != "" {
		t.Fatalf("accepted expectation = %+v, %v", accepted, err)
	}
	empty, err := EncodeHeader(Expectation{})
	if err != nil || empty != encodeRaw(`{"schemas":[]}`) {
		t.Fatalf("zero value encoded as %q, %v", empty, err)
	}
}

func TestEqualCoverage(t *testing.T) {
	unchanged := func() Expectation {
		return Expectation{Schemas: []Schema{{"a", []Stream{{"access", 2, sampleHash, 2, 1}}}}}
	}
	for name, edit := range map[string]func(*Expectation){
		"schema":    func(e *Expectation) { e.Schemas[0].Schema = "b" },
		"stream":    func(e *Expectation) { e.Schemas[0].Streams[0].Stream = "domain" },
		"sequence":  func(e *Expectation) { e.Schemas[0].Streams[0].Seq++ },
		"hash":      func(e *Expectation) { e.Schemas[0].Streams[0].Hash = zeroHash },
		"events":    func(e *Expectation) { e.Schemas[0].Streams[0].Events++ },
		"unchained": func(e *Expectation) { e.Schemas[0].Streams[0].Unchained++ },
		"no schema": func(e *Expectation) { e.Schemas = nil },
		"no stream": func(e *Expectation) { e.Schemas[0].Streams = nil },
		"zero entry": func(e *Expectation) {
			e.Schemas[0].Streams = append(e.Schemas[0].Streams, Stream{Stream: "domain", Hash: zeroHash})
		},
	} {
		t.Run(name, func(t *testing.T) {
			changed := unchanged()
			edit(&changed)
			if EqualCoverage(unchanged(), changed) {
				t.Fatal("changed coverage compared equal")
			}
		})
	}
	observed := unchanged()
	observed.Schemas[0].Streams[0].Unchained = 10
	if !EqualCoverage(observed, observed) {
		t.Fatal("coverage comparison applied header validation to a worker observation")
	}
	observed.Schemas = append(observed.Schemas, observed.Schemas[0])
	if EqualCoverage(observed, observed) {
		t.Fatal("duplicate schema compared equal")
	}
}

func encodeRaw(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

func TestDecodeMalformedHeader(t *testing.T) {
	stream := `{"stream":"access","seq":1,"hash":"` + sampleHash + `","events":1,"unchained":0}`
	schema := `{"schema":"s","streams":[` + stream + `]}`
	nullSeq := `{"schemas":[{"schema":"s","streams":[{"stream":"access","seq":null,"hash":"` + zeroHash + `","events":0,"unchained":0}]}]}`
	valid := `{"schemas":[` + schema + `]}`
	tests := map[string]string{
		"trailing":                     valid + " {}",
		"UTF-8":                        strings.Replace(valid, `"s"`, "\"\xff\"", 1),
		"unpaired surrogate":           strings.Replace(valid, `"s"`, `"\ud800"`, 1),
		"root type":                    `[]`,
		"root null":                    `null`,
		"missing schemas":              `{}`,
		"null schemas":                 `{"schemas":null}`,
		"unknown root key":             `{"schemas":[],"extra":1}`,
		"case variant root key":        `{"Schemas":[]}`,
		"duplicate root key":           `{"schemas":[],"schemas":[]}`,
		"null schema":                  `{"schemas":[null]}`,
		"missing schema name":          strings.Replace(valid, `"schema":"s",`, "", 1),
		"empty schema name":            strings.Replace(valid, `"schema":"s"`, `"schema":""`, 1),
		"duplicate schema key":         strings.Replace(valid, `"schema":"s"`, `"schema":"r","schema":"s"`, 1),
		"unknown schema key":           strings.Replace(valid, `"schema":"s"`, `"schema":"s","extra":1`, 1),
		"case variant schema key":      strings.Replace(valid, `"schema":"s"`, `"Schema":"s"`, 1),
		"duplicate schema":             `{"schemas":[` + schema + "," + schema + `]}`,
		"null streams":                 strings.Replace(valid, "["+stream+"]", "null", 1),
		"no streams":                   strings.Replace(valid, "["+stream+"]", "[]", 1),
		"duplicate stream":             strings.Replace(valid, stream, stream+","+stream, 1),
		"unknown stream":               strings.Replace(valid, "access", "writes", 1),
		"unknown stream key":           strings.Replace(valid, `"seq":1`, `"seq":1,"extra":true`, 1),
		"case variant stream key":      strings.Replace(valid, `"seq":1`, `"Seq":1`, 1),
		"duplicate stream key":         strings.Replace(valid, `"seq":1`, `"seq":1,"seq":1`, 1),
		"missing seq":                  strings.Replace(valid, `"seq":1,`, "", 1),
		"null seq":                     nullSeq,
		"overflow":                     strings.Replace(valid, `"seq":1`, `"seq":9223372036854775808`, 1),
		"negative seq":                 strings.Replace(valid, `"seq":1`, `"seq":-1`, 1),
		"zero seq with head":           strings.Replace(valid, `"seq":1`, `"seq":0`, 1),
		"zero seq with chained events": strings.Replace(strings.Replace(valid, `"seq":1`, `"seq":0`, 1), sampleHash, zeroHash, 1),
		"short hash":                   strings.Replace(valid, sampleHash, "123", 1),
		"nonhex hash":                  strings.Replace(valid, sampleHash, strings.Repeat("z", 64), 1),
		"negative events":              strings.Replace(valid, `"events":1`, `"events":-1`, 1),
		"negative unchained":           strings.Replace(valid, `"unchained":0`, `"unchained":-1`, 1),
		"excess unchained":             strings.Replace(valid, `"unchained":0`, `"unchained":2`, 1),
		"wrong acceptance":             `{"schemas":[],"unchained_loss":"yes"}`,
		"empty acceptance":             `{"schemas":[],"unchained_loss":""}`,
		"null acceptance":              `{"schemas":[],"unchained_loss":null}`,
	}
	for name, raw := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeHeader(encodeRaw(raw)); err == nil {
				t.Fatal("accepted malformed header")
			}
		})
	}
}

func TestHeaderEncodingLimits(t *testing.T) {
	stream := Stream{Stream: "access", Hash: zeroHash}
	e := Expectation{Schemas: []Schema{{"s", []Stream{stream}}}}
	encoded, err := EncodeHeader(e)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	e.Schemas[0].Schema = strings.Repeat("s", 12288-len(raw)+1)
	boundary, err := EncodeHeader(e)
	if len(boundary) != 16384 || err != nil {
		t.Fatalf("boundary length = %d, %v", len(boundary), err)
	}
	if _, err := DecodeHeader(boundary); err != nil {
		t.Fatal(err)
	}
	boundaryJSON, err := base64.RawURLEncoding.DecodeString(boundary)
	if err != nil {
		t.Fatal(err)
	}
	e.Schemas[0].Schema += "s"
	if _, err := EncodeHeader(e); err == nil {
		t.Fatal("encoded an oversized expectation")
	}
	empty := encodeRaw(`{"schemas":[]}`)
	wrongAlphabet := base64.RawStdEncoding.EncodeToString([]byte(strings.Replace(string(raw), `"s"`, `"~~~~~~~~"`, 1)))
	for name, header := range map[string]string{
		"oversize":              encodeRaw(string(boundaryJSON) + " "),
		"padding":               empty + "=",
		"CRLF":                  empty + "\r\n",
		"wrong alphabet":        wrongAlphabet,
		"nonzero trailing bits": empty[:len(empty)-1] + "1",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeHeader(header); err == nil {
				t.Fatal("decoded invalid base64url")
			}
		})
	}
}
