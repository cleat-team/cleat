package engine

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
)

// cleat#4446. This is the one test file that names canonicalJSON's internals: it checks the rule that keeps the copying linear (a closed object stays a node only when its text is longer than
// the memory the node would hold), from the STRUCTURE the parse leaves, not from its own bookkeeping. An allocation bound cannot see a rule that flattens too much, because the arena's
// capacity is reused and the copying comes back as time only.

func parseCanon4446(t *testing.T, s string) (canonValue, *canonBuf, canonStat) {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var root canonValue
	c := &canonBuf{cur: &root}
	st, ok := writeCanonical(dec, c, 0)
	if !ok {
		t.Fatalf("writeCanonical refused the body")
	}
	if _, err := dec.Token(); err != io.EOF {
		t.Fatalf("trailing data")
	}
	return root, c, st
}

// costOf recomputes the estimate from the structure: the node, its pairs, its keys twice, and every node reached through its values, arrays included (an array's elements are pieces of
// the pair's value).
func costOf4446(o *canonObject) int {
	n := canonNodeCost + len(o.pairs)*canonPairCost
	for _, p := range o.pairs {
		n += 2 * len(p.keyJSON)
		for _, pc := range p.val {
			if pc.obj != nil {
				n += costOf4446(pc.obj)
			}
		}
	}
	return n
}

// walkNodes calls f with every node reachable from v and its nesting depth.
func walkNodes4446(v canonValue, depth int, f func(o *canonObject, depth int)) {
	for _, pc := range v {
		if pc.obj != nil {
			f(pc.obj, depth)
			for _, p := range pc.obj.pairs {
				walkNodes4446(p.val, depth+1, f)
			}
		}
	}
}

func topNodes4446(v canonValue) (n []*canonObject) {
	for _, pc := range v {
		if pc.obj != nil {
			n = append(n, pc.obj)
		}
	}
	return n
}

func TestAClosedObjectIsKeptAsANodeOnlyWhenItsTextOutweighsIt(t *testing.T) {
	chain := func(n int) string { return strings.Repeat(`{"":`, n) + `{}` + strings.Repeat("}", n) }
	leaf := `"` + strings.Repeat("x", 256<<10) + `"`
	shapes := []struct{ name, body string }{
		{"deepA", strings.Repeat(`{"b":`, 255) + leaf + strings.Repeat(`,"a":1}`, 255)},
		{"W5", "[" + strings.Repeat(`{"":{"":{}}},`, 1200) + "{}]"},
		{"W6", "[" + strings.Repeat(chain(200)+",", 80) + "{}]"},
		{"W7", "[" + strings.Repeat(`{"b":"`+strings.Repeat("x", 1000)+`","a":1},`, 16) + "{}]"},
		{"chain250", chain(250)},
		{"objects inside an array inside an object", `{"k":[` + strings.Repeat(chain(60)+",", 40) + `1]}`},
	}
	for _, sh := range shapes {
		root, c, st := parseCanon4446(t, sh.body)
		total := len(c.appendValue(nil, root))
		want, _ := canonicalJSONBefore4446(sh.body)
		if total != len(want) {
			t.Errorf("%s: the structure writes %d bytes, the form before cleat#4446 is %d", sh.name, total, len(want))
		}
		if got := len(c.text) + st.nodeBytes; got != total {
			t.Errorf("%s: len(text)+nodeBytes = %d, but the root writes %d: the exact capacity is wrong", sh.name, got, total)
		}
		// 1. every node kept is heavier than its estimate
		walkNodes4446(root, 0, func(o *canonObject, depth int) {
			if sz, cost := len(c.appendValue(nil, canonValue{{obj: o}})), costOf4446(o); sz <= cost {
				t.Errorf("%s: a node at depth %d has %d bytes of text against an estimate of %d: it should have been flattened", sh.name, depth, sz, cost)
			}
		})
		// 2. nodes hold less than the text, and the bookkeeping matches the structure
		sum := 0
		for _, o := range topNodes4446(root) {
			sum += costOf4446(o)
		}
		if sum >= total && sum != 0 {
			t.Errorf("%s: the nodes are estimated at %d bytes, not less than the %d bytes of the whole canonical text", sh.name, sum, total)
		}
		if st.cost != sum {
			t.Errorf("%s: the parse reports a node cost of %d, the structure says %d", sh.name, st.cost, sum)
		}
	}

	// 4. a large nest is not flattened: 255 levels below the root, each heavier than its estimate, so each stays a node
	root, _, _ := parseCanon4446(t, shapes[0].body)
	nodes := 0
	for v := root; ; {
		os := topNodes4446(v)
		if len(os) != 1 {
			break
		}
		nodes++
		var next canonValue
		for _, p := range os[0].pairs {
			if p.key == "b" {
				next = p.val
			}
		}
		v = next
	}
	if nodes != 255 {
		t.Errorf("deepA has %d nested nodes, want 255: a 256 KiB object was flattened, and each flatten copies the whole object, so a deep nest costs depth x size again (cleat#4446)", nodes)
	}

	// 5. flattening absorbs nodes: the first chain whose root stays a node is found, and the next level, which adds a few bytes of text, absorbs it
	first := 0
	for n := 1; n <= maxCanonicalDepth-1 && first == 0; n++ {
		if r, _, _ := parseCanon4446(t, chain(n)); len(topNodes4446(r)) == 1 {
			first = n
		}
	}
	if first == 0 {
		t.Fatalf("no single-key chain up to the depth cap stays a node: the rule flattens everything (cleat#4446)")
	}
	r, _, _ := parseCanon4446(t, chain(first+1))
	count := 0
	walkNodes4446(r, 0, func(*canonObject, int) { count++ })
	if count != 0 {
		t.Errorf("the chain of %d levels has %d nodes, want 0: the level above a kept node must absorb it", first+1, count)
	}
	t.Log(fmt.Sprintf("the first single-key chain that stays a node has %d levels", first))
}
