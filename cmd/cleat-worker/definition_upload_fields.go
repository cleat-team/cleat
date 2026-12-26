package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/internal/jsonschema"
)

// maxTaskQueueUnits is workflow_defs.task_queue's width on the narrowest dialect:
// nvarchar(255) on SQL Server counts UTF-16 code units, varchar(255) on MySQL counts
// characters, and PostgreSQL's text has no limit (migrations/*/001_schema.sql).
const maxTaskQueueUnits = 255

// The stored entry_point_schemas text's limits, each the strictest of the three
// dialects' JSON columns, measured 2026-12-14 against MySQL 8.4, PostgreSQL 16/17 and
// SQL Server 2022 (cleat#4878 S2).
const (
	maxStoredSchemaBytes    = 16 << 20   // (h) policy: keeps PostgreSQL's 268435455-byte jsonb limits out of reach
	maxStoredJSONDepth      = 100        // (a) MySQL 3157; SQL Server's is 128
	mysqlMaxKeyBytes        = 65535      // (g) MySQL 3151, decoded UTF-8 bytes, any depth
	pgMaxNumericExponent    = 1073741823 // (e) PostgreSQL refuses a larger exponent even on zero
	mysqlMaxDecimalExponent = 308        // (b) MySQL refuses E > 308+F even on zero (0e309)
	pgMaxNumericScale       = 16383      // (c) PostgreSQL numeric keeps at most this many fraction digits
	mysqlMaxIntegerDigits   = 308        // (f) MySQL reads the integer digits into a double before the exponent
)

// mysqlDoubleSafeBound is (d)'s bound. MySQL computes a number's double by rounding at
// every integer digit, so some spellings of values just below math.MaxFloat64 overflow
// there although Go rounds them into range (1797693134862315500000e287 is one). That
// error is at most about 7e-14 relative; this bound is 1.76e-13 below the maximum.
const mysqlDoubleSafeBound = 1.797693134862e308

// canonicalMaxFloat is the spelling Go, JavaScript and Python give the largest double
// ("1.7976931348623157e+308", here without the '+'). MySQL accepts it, so (d) does too.
var canonicalMaxFloat = strings.Replace(strconv.FormatFloat(math.MaxFloat64, 'e', -1, 64), "e+", "e", 1)

// storableInt is the range of a signed 32-bit integer column. max_history_length,
// abi_version and min_version are that on every dialect.
func storableInt(v int) bool { return v >= math.MinInt32 && v <= math.MaxInt32 }

// validateUploadFields refuses, before anything is written, a value of one of the
// fields cleat#4878 S2 added that the store cannot hold. A store error is reported
// as a 5xx, which tells the operator the server failed when the request did.
func validateUploadFields(req *createDefRequest) error {
	if req.MaxHistoryLength < 0 || !storableInt(req.MaxHistoryLength) {
		return fmt.Errorf("max_history_length must be between 0 (no limit) and %d, got %d",
			math.MaxInt32, req.MaxHistoryLength)
	}
	if req.MaxMemoryMB < 0 || !storableInt(req.MaxMemoryMB) {
		return fmt.Errorf("max_memory_mb must be between 0 (worker default) and %d, got %d", math.MaxInt32, req.MaxMemoryMB)
	}
	if strings.ContainsRune(req.TaskQueue, 0) {
		return errors.New("task_queue contains a NUL character")
	}
	if n := len(utf16.Encode([]rune(req.TaskQueue))); n > maxTaskQueueUnits {
		return fmt.Errorf("task_queue is %d UTF-16 code units long; the limit is %d", n, maxTaskQueueUnits)
	}
	return validateUploadSchemas(req.EntryPointSchemas)
}

// validateUploadSchemas: the start-time reader must be able to read each params, then
// the JSON text the store binds must be one every dialect's column accepts.
func validateUploadSchemas(schemas map[string]engine.EntryPointSchema) error {
	if len(schemas) == 0 {
		return nil // the store binds NULL; nothing to check
	}
	names := make([]string, 0, len(schemas))
	for name := range schemas {
		names = append(names, name)
	}
	sort.Strings(names) // deterministic message
	for _, name := range names {
		if _, err := jsonschema.Validate(schemas[name].Params, json.RawMessage(`{}`)); err != nil {
			return fmt.Errorf("entry_point_schemas[%q].params must be a JSON Schema object or null: %v", clip(name), err)
		}
	}
	// The exact call each store makes before binding (store_deployment.go,
	// mysql_ops.go, mssql_deployment.go). A RawMessage is compacted, not re-encoded,
	// so these bytes keep whatever the caller sent inside params/result.
	raw, err := json.Marshal(schemas)
	if err != nil {
		return fmt.Errorf("entry_point_schemas: %v", err)
	}
	if err = storableJSONText(raw); err == nil {
		err = storableJSONShape(raw)
	}
	if err == nil {
		return nil
	}
	// The whole text is authoritative. Each entry is re-checked, wrapped as it is stored,
	// only to name it in the message; a failure that belongs to no single entry (depth
	// pushed over by the wrapper, or the size of all of them together) names none.
	for _, name := range names {
		k, _ := json.Marshal(name)
		v, _ := json.Marshal(map[string]engine.EntryPointSchema{name: schemas[name]})
		if storableJSONText(k) != nil || storableJSONText(v) != nil || storableJSONShape(v) != nil {
			return fmt.Errorf("entry_point_schemas[%q] %v, which the store cannot hold", clip(name), err)
		}
	}
	return fmt.Errorf("entry_point_schemas %v, which the store cannot hold", err)
}

// storableJSONText refuses JSON text no dialect stores faithfully: invalid UTF-8, a
// \u0000 escape, or a surrogate escape that is not half of a pair.
func storableJSONText(b []byte) error {
	if !utf8.Valid(b) {
		return errors.New("is not valid UTF-8")
	}
	in := false
	for i := 0; i < len(b); i++ {
		c := b[i]
		if !in {
			in = c == '"'
			continue
		}
		switch c {
		case '"':
			in = false
		case '\\':
			i++
			if i >= len(b) {
				return errors.New("ends inside an escape")
			}
			if b[i] != 'u' {
				continue
			}
			if i+5 > len(b) {
				return errors.New(`ends inside a \u escape`)
			}
			r, err := hex4(b[i+1 : i+5])
			if err != nil {
				return err
			}
			i += 4
			switch {
			case r == 0:
				return errors.New(`contains a NUL character (\u0000)`)
			case r >= 0xD800 && r <= 0xDBFF:
				if i+6 < len(b) && b[i+1] == '\\' && b[i+2] == 'u' {
					lo, err := hex4(b[i+3 : i+7])
					if err != nil {
						return err
					}
					if lo >= 0xDC00 && lo <= 0xDFFF {
						i += 6
						continue
					}
				}
				return fmt.Errorf(`contains an unpaired surrogate escape \u%04X`, r)
			case r >= 0xDC00 && r <= 0xDFFF:
				return fmt.Errorf(`contains an unpaired surrogate escape \u%04X`, r)
			}
		}
	}
	return nil
}

// hex4 reads four hex digits. It returns an error, never a zero rune, for anything else.
func hex4(h []byte) (rune, error) {
	v, err := strconv.ParseUint(string(h), 16, 16)
	if err != nil || len(h) != 4 {
		return 0, fmt.Errorf(`has a malformed \u escape %q`, h)
	}
	return rune(v), nil
}

// storableJSONShape reports why a dialect's JSON column would refuse the JSON text b
// for its size, structure, keys or numbers, or nil. A token stream, not a text
// scan, so brackets and digits inside strings are text; iterative, so no recursion.
// b has passed storableJSONText, so every string decodes to the bytes a store keeps.
func storableJSONShape(b []byte) error {
	if len(b) > maxStoredSchemaBytes { // (h)
		return fmt.Errorf("is %d bytes of JSON; the limit is %d", len(b), maxStoredSchemaBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var open []bool  // one per open container, true for an object
	wantKey := false // the innermost object's next token is a member name
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("is not JSON text the store can read: %v", err)
		}
		if k, ok := tok.(string); ok && wantKey { // (g)
			if len(k) > mysqlMaxKeyBytes {
				return fmt.Errorf("has an object key of %d bytes; the limit is %d", len(k), mysqlMaxKeyBytes)
			}
			wantKey = false
			continue
		}
		switch t := tok.(type) {
		case json.Delim:
			if t == '{' || t == '[' {
				if open = append(open, t == '{'); len(open) > maxStoredJSONDepth { // (a)
					return fmt.Errorf("nests arrays and objects %d deep; the limit is %d", len(open), maxStoredJSONDepth)
				}
				wantKey = t == '{'
				continue
			}
			open = open[:len(open)-1]
		case json.Number:
			nt, err := parseNumberToken(string(t))
			if err == nil {
				err = nt.storable()
			}
			if err != nil {
				return err
			}
		}
		// A whole value has been read (a scalar, or a container just closed): in an
		// object, a member name comes next.
		wantKey = len(open) > 0 && open[len(open)-1]
	}
}

// numberToken is one JSON number as written. The counts are kept apart from the text
// so the arms can be tested at counts no request could carry (the (e) bound needs a
// token of over 1 GiB to reach on its own).
type numberToken struct {
	text      string // as sent, sign included
	intDigits int64  // I: digits before the '.', or before the exponent if there is no '.'
	frac      int64  // F: digits after the '.', trailing zeros included
	consumed  int64  // C <= F: the fraction digits MySQL's number parser reads into its significand
	exp       int64  // E: the written exponent, 0 if none
	lead      int64  // decimal exponent of the first nonzero digit, written exponent included
	nonzero   bool   // some mantissa digit is not '0'
}

// parseNumberToken splits a token that is valid JSON number grammar (Token() returned it).
func parseNumberToken(n string) (numberToken, error) {
	t := numberToken{text: n}
	mant := strings.TrimPrefix(n, "-")
	if i := strings.IndexAny(mant, "eE"); i >= 0 {
		e, err := strconv.ParseInt(mant[i+1:], 10, 64) // takes a leading '+' or '-'
		if err != nil {
			return t, fmt.Errorf("has the number %s, whose exponent is out of range", clip(n))
		}
		t.exp, mant = e, mant[:i]
	}
	if j := strings.IndexByte(mant, '.'); j >= 0 {
		t.intDigits, t.frac = int64(j), int64(len(mant)-j-1)
	} else {
		t.intDigits = int64(len(mant))
	}
	t.consumed = mysqlConsumedFraction(mant, strings.HasPrefix(n, "-"))
	if k := strings.IndexAny(mant, "123456789"); k >= 0 {
		pos := int64(k) // index among the digits, so skip the '.' when the digit is after it
		if int64(k) > t.intDigits {
			pos--
		}
		t.nonzero, t.lead = true, t.intDigits-1-pos+t.exp
	}
	return t, nil
}

// storable applies the number arms in a fixed order; the first that applies names the
// reason, so each arm's refusal text is its own.
func (t numberToken) storable() error {
	n := clip(t.text)
	switch {
	case t.exp > pgMaxNumericExponent: // (e)
		return fmt.Errorf("has the number %s, whose exponent is above %d", n, pgMaxNumericExponent)
	case t.exp > mysqlMaxDecimalExponent+t.consumed: // (b): C, not F, which is the whole point of C
		return fmt.Errorf("has the number %s, whose exponent is above %d plus its fraction digits", n, mysqlMaxDecimalExponent)
	case t.exp < t.frac-pgMaxNumericScale: // (c): max(0, F-E) > 16383, written so it cannot overflow
		return fmt.Errorf("has the number %s, with more than %d digits after the decimal point", n, pgMaxNumericScale)
	case t.intDigits > mysqlMaxIntegerDigits: // (f)
		return fmt.Errorf("has the number %s, with more than %d digits before the decimal point", n, mysqlMaxIntegerDigits)
	}
	v, err := t.float() // (d)
	if err != nil || (math.Abs(v) >= mysqlDoubleSafeBound && !isCanonicalMaxFloat(t.text)) {
		return fmt.Errorf("has the number %s, at or beyond the edge of the range of a double", n)
	}
	return nil
}

// float converts the token to a double. strconv.ParseFloat stops reading an exponent
// at 5 digits and so misplaces a long mantissa written with a long exponent (it
// underflows 0.<100000 zeros>1e100400, whose value is 1e399, to zero); so a token whose
// exact leading exponent is known is rebuilt as d.ddd e<lead>, where the exponent is
// short, and a lead beyond any double is an overflow without asking.
func (t numberToken) float() (float64, error) {
	if !t.nonzero {
		return strconv.ParseFloat(t.text, 64)
	}
	if t.lead > 400 {
		return math.Inf(1), strconv.ErrRange
	}
	if t.lead < -400 {
		return 0, nil // below the smallest double; an underflow to zero is accepted
	}
	mant := strings.TrimPrefix(t.text, "-")
	if i := strings.IndexAny(mant, "eE"); i >= 0 {
		mant = mant[:i]
	}
	digits := strings.TrimLeft(strings.Replace(mant, ".", "", 1), "0")
	norm := digits + "e" + strconv.FormatInt(t.lead, 10)
	if len(digits) > 1 {
		norm = digits[:1] + "." + digits[1:] + "e" + strconv.FormatInt(t.lead, 10)
	}
	if strings.HasPrefix(t.text, "-") {
		norm = "-" + norm
	}
	return strconv.ParseFloat(norm, 64)
}

// mysqlConsumedFraction replays how MySQL 8.4's bundled rapidjson reader
// (extra/rapidjson/include/rapidjson/reader.h, ParseNumber) counts fraction digits:
// the exponent limit is 308 + the digits it consumed into the significand, and it
// stops consuming once 17 significant digits are held, so a long fraction does not
// raise the limit. mant is the mantissa without sign or exponent; the sign moves the
// 32- and 64-bit integer thresholds, as in the reader.
func mysqlConsumedFraction(mant string, minus bool) int64 {
	intPart, frac, hasFrac := strings.Cut(mant, ".")
	if !hasFrac || frac == "" {
		return 0
	}
	var i, i64 uint64
	var sig int
	lim32, lim32Digit := uint64(429496729), byte('5') // 2^32-1 positive, 2^31 negative
	lim64, lim64Digit := uint64(0x1999999999999999), byte('5')
	if minus {
		lim32, lim32Digit = 214748364, '8'
		lim64, lim64Digit = 0x0CCCCCCCCCCCCCCC, '8'
	}
	use64, useDouble, dPositive := false, false, false
	if intPart != "0" && intPart != "" {
		i = uint64(intPart[0] - '0')
		dPositive = true
		rest := intPart[1:]
		for len(rest) > 0 && !use64 { // 32-bit phase
			if i >= lim32 && (i != lim32 || rest[0] > lim32Digit) {
				i64, use64 = i, true
				break
			}
			i, rest, sig = i*10+uint64(rest[0]-'0'), rest[1:], sig+1
		}
		for use64 && len(rest) > 0 { // 64-bit phase
			if i64 >= lim64 && (i64 != lim64 || rest[0] > lim64Digit) {
				useDouble = true
				break
			}
			i64, rest, sig = i64*10+uint64(rest[0]-'0'), rest[1:], sig+1
		}
	}
	var consumed int64
	if !useDouble {
		if !use64 {
			i64 = i
		}
		for len(frac) > 0 && i64 <= 0x1FFFFFFFFFFFFF {
			i64 = i64*10 + uint64(frac[0]-'0')
			frac, consumed = frac[1:], consumed+1
			if i64 != 0 {
				sig++
			}
		}
		dPositive = i64 > 0
	}
	for len(frac) > 0 && sig < 17 {
		consumed++
		dPositive = dPositive || frac[0] != '0'
		if dPositive {
			sig++
		}
		frac = frac[1:]
	}
	return consumed
}

func isCanonicalMaxFloat(s string) bool {
	s = strings.ToLower(strings.TrimPrefix(s, "-"))
	return strings.Replace(s, "e+", "e", 1) == canonicalMaxFloat
}

// clip keeps an error message short when a number token or an entry name is long.
func clip(s string) string {
	if len(s) > 40 {
		return s[:20] + "…" + s[len(s)-12:]
	}
	return s
}

// metadataInt is one ABI/min field from the binary's metadata, or 1 when the metadata
// was unreadable or the value is not in [1, MaxInt32]. Never refused: an upload accepted
// before this field existed must still be accepted.
func metadataInt(readable bool, v int) int {
	if readable && v >= 1 && storableInt(v) {
		return v
	}
	return 1
}
