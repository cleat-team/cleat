package engine

import (
	"encoding/json"
	"io"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// sameRequest says whether two request bodies are the same request (cleat#4424): the same bytes, or the same JSON VALUE.
//
// WHY NOT BYTES ALONE. ABI.md §6.7 promises that a history recorded by a workflow in one language replays against the same workflow in another, and the SDKs do not
// serialise one request alike: the Go SDK's map marshals with sorted keys and its structs in field order, the Rust SDK's serde_json::json! sorts at every level. The same
// logical request is therefore a different string, of the same length, depending on who wrote it (measured on tests/cross-language: two 64-byte bodies, two hashes, one request).
// Comparing the raw strings turned that guarantee into a divergence on the first call.
//
// WHAT COUNTS AS THE SAME. Equal bytes always do. Otherwise both must parse as exactly one JSON value, and then the two are the same request when their canonical forms are equal:
// object keys sorted at every level, no insignificant whitespace, strings by their decoded text (so "ü" and "ü" agree), and numbers by their EXACT value, so 1, 1.0 and
// 1e0 agree (two SDKs may render one number differently, which is the very problem above) while 9007199254740993 and 9007199254740992 do not (a float64 would call those equal,
// which is why this decodes with UseNumber and compares as rationals). Array order is significant.
//
// WHAT FALLS BACK TO BYTES, which is to say "different unless identical": a body that is not JSON (nothing is promised about how two SDKs spell a non-JSON request), a body with
// anything after its first value, a body with a DUPLICATE KEY (which value a duplicate means is a parser's choice, and two SDKs' parsers choose differently, so no canonical form
// exists), nesting past maxCanonicalDepth, and a number whose exponent is too large to expand safely, and a string or key that is not valid text: the decoder maps EVERY invalid
// byte and every lone-surrogate escape ("\ud800", which JSON.stringify and Python's json.dumps both emit) to U+FFFD, so the bytes \xff and \xfe, the escapes "\ud800" and "\udc00",
// and a literal U+FFFD would all canonicalise alike, and two different requests would match (found in review; fetch and plugin_call compared bytes exactly before this PR, so for
// them that was a regression). A body with a U+FFFD in any string or key has no canonical form. (Invalid bytes need no check of their own: inside a string the decoder turns each
// into a U+FFFD, which is refused as above, and anywhere else they are a syntax error. A separate utf8.ValidString check decided nothing, and a mutant that removed it stayed green.) A body that cannot be canonicalised can still match an identical copy of itself.
// So of two bodies neither of which parses, only identical ones match: they cannot "match each other" by both failing.
func sameRequest(a, b string) bool {
	if a == b {
		return true
	}
	ca, ok := canonicalJSON(a)
	if !ok {
		return false
	}
	cb, ok := canonicalJSON(b)
	return ok && ca == cb
}

// maxCanonicalDepth bounds the recursion on a hostile body. A real request is a few levels deep.
const maxCanonicalDepth = 256

// canonicalJSON is s as one canonical JSON value, or ok=false when s is not exactly one JSON value or has no canonical form (see sameRequest).
//
// COST. A body is guest-controlled, so this costs a constant times the body whatever its nesting (cleat#4446). It used to build each object level's canonical text in a builder of
// its own and write that into the parent's, so an object nested N deep copied its innermost text N times: a 2 MiB string under 255 nested objects with keys reordered cost ~140 ms
// and ~1 GiB of allocation. An object cannot simply write into its parent, because canonical keys are emitted sorted and the decoder yields them in source order: where a value's
// text goes is unknown until its object closes. So the parse records each value once (scalars and array punctuation into one arena, canonBuf.text), keeps a closed object as a small
// node of sorted pairs, and writes the whole result once, into a buffer of exactly its length. A small object is the exception: see canonNodeCost.
func canonicalJSON(s string) (canon string, ok bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var root canonValue
	c := canonBuf{cur: &root}
	st, ok := writeCanonical(dec, &c, 0)
	if !ok {
		return "", false
	}
	// Nothing but whitespace may follow the one value.
	if _, err := dec.Token(); err != io.EOF {
		return "", false
	}
	// The capacity is exact: len(c.text) is the text that will be emitted, and st.nodeBytes is the punctuation the nodes will add.
	out := c.appendValue(make([]byte, 0, len(c.text)+st.nodeBytes), root)
	c.text, root = nil, nil // the arena and the nodes are garbage before the string copy allocates
	return string(out), true
}

// A closed object is written into canonBuf.text as plain text when its canonical text is no longer than the memory it would hold as a node until the final write (cleat#4446). The two
// costs below estimate that memory (a canonObject and its piece; a canonPair, its value's piece slice and the decoded key). They are estimates: they set where the rule cuts, not whether
// the result is right. Every node kept therefore holds less than its own text, and every byte copied by flattening is paid for by node memory that is never held, so the copying is linear
// in the body whatever its depth.
const (
	canonNodeCost = 64
	canonPairCost = 128
)

// canonBuf holds one body's canonical form as it is parsed.
//
// INVARIANT, which the span extension in addSpan depends on: every byte of text is referenced by exactly one text piece, and is emitted verbatim. The bytes are scalars, array
// punctuation, and the whole canonical text of flattened objects. A NODE object's '{', keys, ':', ',' and '}' are never in text: appendValue writes them. A node is appended to its
// parent as an obj piece when it closes, which ends the parent's last text piece. If an edit writes node punctuation into text, or adds a node without an obj piece, adjacent spans
// merge and the output is wrong with no error.
type canonBuf struct {
	text []byte
	cur  *canonValue // the value being written
}

// canonValue is one JSON value's canonical text, in output order: spans of canonBuf.text and node objects.
type canonValue []canonPiece

type canonPiece struct {
	start, end int          // a span of canonBuf.text, when obj is nil
	obj        *canonObject // a node object, emitted from its sorted pairs
}

type canonObject struct{ pairs []canonPair } // sorted by key when the object closes

type canonPair struct {
	key     string // the decoded key: the pairs are sorted by it
	keyJSON []byte // json.Marshal(key)
	val     canonValue
}

// canonStat is what writeCanonical reports about the value it wrote.
type canonStat struct {
	nodeBytes int // bytes appendValue will add for the value's node objects: braces, keys, colons, commas
	cost      int // the estimated memory those node objects hold (canonNodeCost, canonPairCost)
}

// addSpan records text[start:end] as the next bytes of the current value, extending its last text piece when that piece ends at start.
func (c *canonBuf) addSpan(start, end int) {
	if end == start {
		return
	}
	v := *c.cur
	if n := len(v); n > 0 && v[n-1].obj == nil && v[n-1].end == start {
		v[n-1].end = end
		return
	}
	*c.cur = append(v, canonPiece{start: start, end: end})
}

func (c *canonBuf) write(b []byte) {
	start := len(c.text)
	c.text = append(c.text, b...)
	c.addSpan(start, len(c.text))
}

func (c *canonBuf) writeString(s string) {
	start := len(c.text)
	c.text = append(c.text, s...)
	c.addSpan(start, len(c.text))
}

// appendValue appends v's canonical text to dst. It is the one writer, for the flatten step and for the final output, so the two cannot drift apart. It is safe for dst to be c.text:
// it reads spans below the old len(c.text) through c.text, and append only writes beyond that.
func (c *canonBuf) appendValue(dst []byte, v canonValue) []byte {
	for _, p := range v {
		if p.obj == nil {
			dst = append(dst, c.text[p.start:p.end]...)
			continue
		}
		dst = append(dst, '{')
		for i, pr := range p.obj.pairs {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = append(dst, pr.keyJSON...)
			dst = append(dst, ':')
			dst = c.appendValue(dst, pr.val)
		}
		dst = append(dst, '}')
	}
	return dst
}

// writeCanonical parses one value from dec into c. A closed object either becomes plain text in c.text, when its canonical text is no longer than the memory its node would hold
// (canonNodeCost), or stays a node. So the memory held by nodes is always less than the canonical length, and a flatten copies at most what its node estimate paid for.
func writeCanonical(dec *json.Decoder, c *canonBuf, depth int) (st canonStat, ok bool) {
	if depth > maxCanonicalDepth {
		return canonStat{}, false
	}
	tok, err := dec.Token()
	if err != nil {
		return canonStat{}, false
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			objStart := len(c.text)
			outer := c.cur
			o := &canonObject{}
			seen := map[string]bool{}
			var in canonStat
			keyBytes := 0
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return canonStat{}, false
				}
				key, isStr := kt.(string)
				if !isStr || seen[key] || strings.ContainsRune(key, utf8.RuneError) {
					return canonStat{}, false // a non-string key cannot happen from the decoder, a repeated one has no canonical form, and a U+FFFD may stand for an invalid byte or a lone surrogate
				}
				seen[key] = true
				kj, _ := json.Marshal(key)
				keyBytes += len(kj)
				var val canonValue
				c.cur = &val
				vs, ok := writeCanonical(dec, c, depth+1)
				if !ok {
					return canonStat{}, false
				}
				in.nodeBytes += vs.nodeBytes
				in.cost += vs.cost
				o.pairs = append(o.pairs, canonPair{key, kj, val})
			}
			if _, err := dec.Token(); err != nil { // the closing brace
				return canonStat{}, false
			}
			c.cur = outer
			sort.Slice(o.pairs, func(i, j int) bool { return o.pairs[i].key < o.pairs[j].key })
			own := 2 + keyBytes + len(o.pairs) + max(len(o.pairs)-1, 0) // braces, keys, colons, commas
			end := len(c.text)
			size := (end - objStart) + in.nodeBytes + own
			cost := canonNodeCost + len(o.pairs)*canonPairCost + 2*keyBytes + in.cost
			if size <= cost {
				// Flatten: write the object's canonical text after its values' bytes, then move it down over them.
				c.text = c.appendValue(c.text, canonValue{{obj: o}})
				n := copy(c.text[objStart:], c.text[end:])
				c.text = c.text[:objStart+n]
				c.addSpan(objStart, objStart+n)
				return canonStat{}, true
			}
			*c.cur = append(*c.cur, canonPiece{obj: o})
			return canonStat{nodeBytes: in.nodeBytes + own, cost: cost}, true
		case '[':
			c.writeString("[")
			first := true
			for dec.More() {
				if !first {
					c.writeString(",")
				}
				first = false
				es, ok := writeCanonical(dec, c, depth+1)
				if !ok {
					return canonStat{}, false
				}
				st.nodeBytes += es.nodeBytes
				st.cost += es.cost
			}
			if _, err := dec.Token(); err != nil { // the closing bracket
				return canonStat{}, false
			}
			c.writeString("]")
		default:
			return canonStat{}, false
		}
	case string:
		if strings.ContainsRune(t, utf8.RuneError) {
			return canonStat{}, false // a U+FFFD may stand for an invalid byte or a lone surrogate escape: see sameRequest
		}
		b, _ := json.Marshal(t)
		c.write(b)
	case json.Number:
		n, ok := canonicalNumber(string(t))
		if !ok {
			return canonStat{}, false
		}
		c.writeString(n)
	case bool:
		c.writeString(strconv.FormatBool(t))
	case nil:
		c.writeString("null")
	default:
		return canonStat{}, false
	}
	return st, true
}

// maxNumberExponent bounds how large a power of ten canonicalNumber will expand: big.Rat would build 10^n, and a body is guest-controlled.
const maxNumberExponent = 1000

// canonicalNumber is a JSON number's exact value in lowest terms ("2", "5/2"), so 1, 1.0, 1e0 and 10e-1 are one number and 9007199254740993 is not 9007199254740992.
// ok is false for a literal whose exponent is too large to expand, which makes the body fall back to bytes.
func canonicalNumber(lit string) (string, bool) {
	if i := strings.IndexAny(lit, "eE"); i >= 0 {
		exp, err := strconv.Atoi(strings.TrimPrefix(lit[i+1:], "+"))
		if err != nil || exp > maxNumberExponent || exp < -maxNumberExponent {
			return "", false
		}
	}
	if len(lit) > 4096 {
		return "", false
	}
	r, ok := new(big.Rat).SetString(lit)
	if !ok {
		return "", false
	}
	return r.RatString(), true
}
