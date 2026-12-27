package typescript

// cleat#5219, TypeScript guest: `ctx.random()` is the host's signed i64 as a `bigint`, exactly. It was a decimal string, where Go returns
// a number and Python an int. The hostcalls leg checks the SHAPE across fresh and replay; it cannot see rounding, because every TypeScript
// result passes through the host's canonical JSON, which decodes numbers as float64. Exactness is pinned here, against the value the
// engine derives (`execSession.Random`: the first eight bytes of sha256("<workflow id>:<guest step>:<sequence>"), big-endian).

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"testing"
)

func TestTypeScriptRandomIsASignedI64Bigint(t *testing.T) {
	root := needToolchain(t)
	res := build(t, root, "tests/typescript/testdata/workflows/random.ts", "random_bigint")
	if res.exit != 0 {
		t.Fatalf("build failed (exit %d):\n%s", res.exit, res.output)
	}
	wasm, err := os.ReadFile(res.module)
	if err != nil {
		t.Fatal(err)
	}
	e, closeRT := newEngineWith(t)
	defer closeRT()

	type outcome struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	read := func(raw string) outcome {
		t.Helper()
		var o outcome
		if err := json.Unmarshal([]byte(raw), &o); err != nil {
			t.Fatalf("result %q: %v", raw, err)
		}
		return o
	}

	input := json.RawMessage(`{}`)
	first, history, susp, _, _, err := e.Execute(context.Background(), wasm, "random_bigint", input)
	if err != nil || susp != nil {
		t.Fatalf("first run: err=%v suspended=%v", err, susp)
	}
	a := read(first)
	if a.Type != "bigint" {
		t.Errorf("typeof ctx.random() = %q, want %q", a.Type, "bigint")
	}
	got, err := strconv.ParseInt(a.Text, 10, 64)
	if err != nil {
		t.Fatalf("ctx.random() printed %q, which is not a signed 64-bit integer: %v", a.Text, err)
	}

	// The value the engine draws for this run: the first random call of the run, at guest step 0, sequence 0. The workflow id is the
	// one newEngineWith gives the engine (benchWF).
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%d", benchWF, 0, 0)))
	want := int64(binary.BigEndian.Uint64(sum[:8]))
	if got != want {
		t.Errorf("ctx.random() = %d, want the engine's draw %d (a number would round it)", got, want)
	}
	// Exactness only discriminates above 2^53, where a float64 rounds: pin that the value under test is out there.
	if mag := got; mag < 0 {
		if -mag <= 1<<53 {
			t.Errorf("the draw %d is within 2^53, so a float64 round trip would not tell a bigint from a number", got)
		}
	} else if mag <= 1<<53 {
		t.Errorf("the draw %d is within 2^53, so a float64 round trip would not tell a bigint from a number", got)
	}

	replayed, _, rsusp, _, _, err := e.Replay(context.Background(), wasm, "random_bigint", input, history)
	if err != nil || rsusp != nil {
		t.Fatalf("replay: err=%v suspended=%v", err, rsusp)
	}
	if b := read(replayed); b != a {
		t.Errorf("the replay drew %+v, want the first run's %+v", b, a)
	}
}
