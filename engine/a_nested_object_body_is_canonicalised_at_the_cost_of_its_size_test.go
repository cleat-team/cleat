package engine

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// cleat#4446. The canonical form is a compatibility surface (a recorded history is compared with a live one), and the cost of producing it is guest-controlled. The reference below is
// the form as it was before cleat#4446, copied verbatim and kept so the change can be shown byte-identical. It calls the production canonicalNumber, which is unchanged.

func canonicalJSONBefore4446(s string) (canon string, ok bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var sb strings.Builder
	if !writeCanonicalBefore4446(dec, &sb, 0) {
		return "", false
	}
	// Nothing but whitespace may follow the one value.
	if _, err := dec.Token(); err != io.EOF {
		return "", false
	}
	return sb.String(), true
}

func writeCanonicalBefore4446(dec *json.Decoder, sb *strings.Builder, depth int) bool {
	if depth > maxCanonicalDepth {
		return false
	}
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			type pair struct{ key, val string }
			var pairs []pair
			seen := map[string]bool{}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return false
				}
				key, isStr := kt.(string)
				if !isStr || seen[key] || strings.ContainsRune(key, utf8.RuneError) {
					return false // a non-string key cannot happen from the decoder, a repeated one has no canonical form, and a U+FFFD may stand for an invalid byte or a lone surrogate
				}
				seen[key] = true
				var vb strings.Builder
				if !writeCanonicalBefore4446(dec, &vb, depth+1) {
					return false
				}
				pairs = append(pairs, pair{key, vb.String()})
			}
			if _, err := dec.Token(); err != nil { // the closing brace
				return false
			}
			sort.Slice(pairs, func(i, j int) bool { return pairs[i].key < pairs[j].key })
			sb.WriteByte('{')
			for i, p := range pairs {
				if i > 0 {
					sb.WriteByte(',')
				}
				kb, _ := json.Marshal(p.key)
				sb.Write(kb)
				sb.WriteByte(':')
				sb.WriteString(p.val)
			}
			sb.WriteByte('}')
		case '[':
			sb.WriteByte('[')
			first := true
			for dec.More() {
				if !first {
					sb.WriteByte(',')
				}
				first = false
				if !writeCanonicalBefore4446(dec, sb, depth+1) {
					return false
				}
			}
			if _, err := dec.Token(); err != nil { // the closing bracket
				return false
			}
			sb.WriteByte(']')
		default:
			return false
		}
	case string:
		if strings.ContainsRune(t, utf8.RuneError) {
			return false // a U+FFFD may stand for an invalid byte or a lone surrogate escape: see sameRequest
		}
		b, _ := json.Marshal(t)
		sb.Write(b)
	case json.Number:
		n, ok := canonicalNumber(string(t))
		if !ok {
			return false
		}
		sb.WriteString(n)
	case bool:
		sb.WriteString(strconv.FormatBool(t))
	case nil:
		sb.WriteString("null")
	default:
		return false
	}
	return true
}

// prefixLengths is every prefix length of an input of n bytes when n is small, else the first 4096 and 64 evenly spaced beyond.
func prefixLengths(n int) []int {
	var out []int
	for i := 0; i <= n && i <= 4096; i++ {
		out = append(out, i)
	}
	if n > 4096 {
		for k := 1; k <= 64; k++ {
			out = append(out, 4096+(n-4096)*k/64)
		}
	}
	return out
}

// canonCorpus4446 is every input the equality test runs: the existing tables, explicit edge cases, the cut of the flatten rule, and a seeded generated set.
func canonCorpus4446() (inputs []string, sweep []string) {
	add := func(s ...string) { inputs = append(inputs, s...) }
	for _, r := range sameRequestRows {
		add(r.a, r.b)
	}
	for _, h := range hostileRequestBodies() {
		add(h.a, h.b)
	}
	add(`{}`, `[]`, `[{}]`, `{"a":[]}`, `[{},1]`, `[1,{"a":{}},2]`, `{"a":{"b":1},"c":2}`,
		`[{"b":1,"a":2},3,{"d":[{"y":1,"x":2}],"c":4}]`, `{"x":[{"x":[{"b":1,"a":2}]}]}`,
		`{"":1,"<":2,"&":3," ":4,"a\"b":5,"\\":6,"é":7,"z":8,"A":9,"a":10,"日本":11,"😀":12}`,
		`{"a":{"b":{"a":1,"a":2}}}`, `{"a":{"b":"\ud800"}}`, "{\"a\":\"\xff\"}", "{\"a\":\"\uFFFD\"}", `{} {}`, `{"a":1,}`, `not json`, ``,
		strings.Repeat(`{"a":`, 256)+`1`+strings.Repeat("}", 256), strings.Repeat(`{"a":`, 257)+`1`+strings.Repeat("}", 257),
		strings.Repeat(`[{"a":`, 128)+`1`+strings.Repeat("}]", 128), strings.Repeat(`[{"a":`, 129)+`1`+strings.Repeat("}]", 129))
	// objects on both sides of the flatten rule's cut: a string of every length 0..400 under siblings on both sides
	for l := 0; l <= 400; l++ {
		s := fmt.Sprintf(`[{"q":1,"p":2},{"b":"%s","a":[{"z":1,"y":2}]},{"d":1,"c":2}]`, strings.Repeat("x", l))
		add(s)
		if l%10 == 0 {
			sweep = append(sweep, s)
		}
	}
	// a chain of single-key objects of every length, where flattening absorbs nodes, alone and inside an array
	for n := 1; n <= 250; n++ {
		chain := strings.Repeat(`{"":`, n) + `{}` + strings.Repeat("}", n)
		add(chain, "[0,"+chain+",1]")
		if n%10 == 0 {
			sweep = append(sweep, chain)
		}
	}
	// nodes and flattened siblings in one object
	leaf := `"` + strings.Repeat("y", 1024) + `"`
	add(`{"z":` + strings.Repeat(`{"b":`, 255) + leaf + strings.Repeat(`,"a":1}`, 255) + `,"a":[{"b":1,"a":2}]}`)
	// a generated set, with a fixed seed
	r := rand.New(rand.NewPCG(4446, 1))
	keys := []string{"", "<", "&", " ", `a"b`, `\`, "é", "z", "A", "a", "日本", "😀", "k", "kk", "b"}
	strs := []int{0, 1, 5, 50, 200, 600}
	nums := []string{"0", "-0", "1", "1.0", "1e0", "10e-1", "5e-1", "-12.50", "1E+3", "9007199254740993"}
	var gen func(depth int, budget *int) string
	gen = func(depth int, budget *int) string {
		*budget--
		k := r.IntN(8)
		if depth <= 0 || *budget <= 0 {
			k = 3 + r.IntN(5)
		}
		ws := func() string { return []string{"", "", " ", "\n\t"}[r.IntN(4)] }
		switch k {
		case 0, 1:
			var parts []string
			used := map[string]bool{}
			for i, n := 0, r.IntN(6); i < n; i++ {
				key := keys[r.IntN(len(keys))]
				if used[key] && r.IntN(50) != 0 {
					continue
				}
				used[key] = true
				kb, _ := json.Marshal(key)
				parts = append(parts, ws()+string(kb)+ws()+":"+ws()+gen(depth-1, budget))
			}
			return "{" + strings.Join(parts, ",") + ws() + "}"
		case 2:
			var parts []string
			for i, n := 0, r.IntN(6); i < n; i++ {
				parts = append(parts, ws()+gen(depth-1, budget))
			}
			return "[" + strings.Join(parts, ",") + "]"
		case 3, 4:
			return `"` + strings.Repeat("s", strs[r.IntN(len(strs))]) + `"`
		case 5:
			return nums[r.IntN(len(nums))]
		case 6:
			return []string{"true", "false"}[r.IntN(2)]
		}
		return "null"
	}
	for i := 0; i < 2000; i++ {
		budget := 64
		add(gen(r.IntN(41), &budget))
		sweep = append(sweep, inputs[len(inputs)-1])
	}
	return inputs, sweep
}

func assertSameCanonicalForm4446(t *testing.T, s string) bool {
	t.Helper()
	got, gok := canonicalJSON(s)
	want, wok := canonicalJSONBefore4446(s)
	if got != want || gok != wok {
		cut := s
		if len(cut) > 200 {
			cut = cut[:200]
		}
		t.Errorf("canonicalJSON differs from its form before cleat#4446 for an input of %d bytes %q: got (%d bytes, ok=%v), want (%d bytes, ok=%v)", len(s), cut, len(got), gok, len(want), wok)
		return false
	}
	return gok
}

func TestTheCanonicalFormOfABodyIsUnchangedByCleat4446(t *testing.T) {
	start := time.Now()
	inputs, sweep := canonCorpus4446()
	n, oks := 0, 0
	for _, s := range inputs {
		n++
		if assertSameCanonicalForm4446(t, s) {
			oks++
		}
	}
	// truncated inputs, bounded: the sweep list is every 10th chain and L, the hostile and table bodies, and the first 100 generated values up to 1 KiB
	var trunc []string
	for _, r := range sameRequestRows {
		trunc = append(trunc, r.a, r.b)
	}
	for _, h := range hostileRequestBodies() {
		trunc = append(trunc, h.a, h.b)
	}
	trunc = append(trunc, sweep[:len(sweep)-2000]...)
	for _, s := range sweep[len(sweep)-2000 : len(sweep)-1900] {
		if len(s) <= 1024 {
			trunc = append(trunc, s)
		}
	}
	for _, s := range trunc {
		for _, l := range prefixLengths(len(s)) {
			n++
			if assertSameCanonicalForm4446(t, s[:l]) {
				oks++
			}
		}
	}
	t.Logf("%d inputs, %d with a canonical form, in %v", n, oks, time.Since(start))
	if oks == 0 || oks == n {
		t.Fatalf("the corpus is not mixed: %d of %d inputs have a canonical form", oks, n)
	}
}

func FuzzTheCanonicalFormIsUnchangedByCleat4446(f *testing.F) {
	inputs, _ := canonCorpus4446()
	for _, s := range inputs[:len(inputs)-2000] {
		if len(s) <= 4096 {
			f.Add(s)
		}
	}
	f.Fuzz(func(t *testing.T, s string) { assertSameCanonicalForm4446(t, s) })
}

// measure4446 runs canonicalJSON three times and returns the smallest allocation and the smallest wall time, logging all of them.
func measure4446(t *testing.T, name, body string) (alloc uint64, wall time.Duration) {
	t.Helper()
	var ms0, ms1 runtime.MemStats
	var allocs []uint64
	var walls []time.Duration
	for i := 0; i < 3; i++ {
		runtime.ReadMemStats(&ms0)
		t0 := time.Now()
		if _, ok := canonicalJSON(body); !ok {
			t.Fatalf("%s: canonicalJSON refused the body", name)
		}
		w := time.Since(t0)
		runtime.ReadMemStats(&ms1)
		allocs = append(allocs, ms1.TotalAlloc-ms0.TotalAlloc)
		walls = append(walls, w)
	}
	alloc, wall = allocs[0], walls[0]
	for i := range allocs {
		alloc, wall = min(alloc, allocs[i]), min(wall, walls[i])
	}
	t.Logf("%s: %d bytes: allocation per call %v, wall %v", name, len(body), allocs, walls)
	return alloc, wall
}

// The issue's case: a 2 MiB string under 255 nested objects with the keys reordered, so the equal-bytes fast path cannot help.
func TestADeepObjectNestCostsItsSizeNotDepthTimesSize(t *testing.T) {
	leaf := `"` + strings.Repeat("x", 2<<20) + `"`
	deepA := strings.Repeat(`{"b":`, 255) + leaf + strings.Repeat(`,"a":1}`, 255)
	deepB := strings.Repeat(`{"a":1,"b":`, 255) + leaf + strings.Repeat("}", 255)
	shallowA := `{"b":` + leaf + `,"a":1}`
	if deepA == deepB {
		t.Fatalf("the two bodies are the same bytes, so the fast path would decide")
	}
	if _, ok := canonicalJSON(deepA); !ok {
		t.Fatalf("the deep body has no canonical form (past the depth cap?), so the test would measure a refusal")
	}
	if !sameRequest(deepA, deepB) {
		t.Fatalf("the two bodies are not the same request")
	}
	deep, deepWall := measure4446(t, "deep", deepA)
	shallow, shallowWall := measure4446(t, "shallow", shallowA)
	t.Logf("deep/shallow allocation %.1f, wall %.1f (logged, not asserted)", float64(deep)/float64(shallow), float64(deepWall)/float64(shallowWall))
	if deep > 2*shallow {
		t.Errorf("a body nested 255 deep allocated %d bytes against %d for the same string nested once: each object level copied its value into its parent (cleat#4446)", deep, shallow)
	}
	if deep > 32*uint64(len(deepA)) {
		t.Errorf("a body of %d bytes allocated %d bytes, over 32 times its size: each object level copied its value into its parent (cleat#4446)", len(deepA), deep)
	}
}

func wideBodies4446() []struct{ name, body string } {
	rep := func(unit string, n int) string { return "[" + strings.Repeat(unit+",", n) + "{}]" }
	size := 256 << 10
	n := func(unit string) int { return size / (len(unit) + 1) }
	w1, w3, w5, w7 := `{"b":1,"a":2}`, `{"b":{"c":{"e":1,"d":2}}}`, `{"":{"":{}}}`, `{"b":"`+strings.Repeat("x", 1000)+`","a":1}`
	w6 := strings.Repeat(`{"":`, 200) + `{}` + strings.Repeat("}", 200)
	var w4 strings.Builder
	w4.WriteString(`{"x":{"y":{"z":{}}},`)
	for i := 0; w4.Len() < size; i++ {
		fmt.Fprintf(&w4, `"k%06d":0,`, i)
	}
	w4.WriteString(`"~":0}`)
	return []struct{ name, body string }{
		{"W1", rep(w1, n(w1))}, {"W3", rep(w3, n(w3))}, {"W4", w4.String()}, {"W5", rep(w5, n(w5))}, {"W6", rep(w6, n(w6))}, {"W7", rep(w7, n(w7))},
	}
}

// A wide body must not cost more than it did: the rule that keeps a large object a node must not make many small ones dearer.
func TestAWideBodyCostsNoMoreThanItDidBefore4446(t *testing.T) {
	for _, w := range wideBodies4446() {
		w := w
		t.Run(w.name, func(t *testing.T) {
			got, ok := canonicalJSON(w.body)
			want, wok := canonicalJSONBefore4446(w.body)
			if !ok || !wok || got != want {
				t.Fatalf("canonical form differs or is refused: ok=%v/%v", ok, wok)
			}
			newAlloc, _ := measure4446(t, w.name+" new", w.body)
			oldAlloc := func() uint64 {
				var ms0, ms1 runtime.MemStats
				best := uint64(1<<63 - 1)
				for i := 0; i < 3; i++ {
					runtime.ReadMemStats(&ms0)
					canonicalJSONBefore4446(w.body)
					runtime.ReadMemStats(&ms1)
					best = min(best, ms1.TotalAlloc-ms0.TotalAlloc)
				}
				return best
			}()
			t.Logf("%s: new %d, old %d, ratio %.2f", w.name, newAlloc, oldAlloc, float64(newAlloc)/float64(oldAlloc))
			if newAlloc > 2*oldAlloc {
				t.Errorf("%s allocated %d bytes against %d before cleat#4446, over twice as much", w.name, newAlloc, oldAlloc)
			}
		})
	}
}

func BenchmarkCanonicalJSONOfADeepObjectNest(b *testing.B) {
	leaf := `"` + strings.Repeat("x", 2<<20) + `"`
	deepA := strings.Repeat(`{"b":`, 255) + leaf + strings.Repeat(`,"a":1}`, 255)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := canonicalJSON(deepA); !ok {
			b.Fatal("refused")
		}
	}
}

func BenchmarkCanonicalJSONOfAWideBody(b *testing.B) {
	for _, w := range wideBodies4446() {
		body := w.body
		b.Run(w.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, ok := canonicalJSON(body); !ok {
					b.Fatal("refused")
				}
			}
		})
	}
}
