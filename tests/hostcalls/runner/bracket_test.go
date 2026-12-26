//go:build cgo

package runner

import (
	"context"
	"testing"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

const root = "../../.."

func loadTree(t *testing.T) guard.Tree {
	t.Helper()
	tree, err := guard.LoadTree(root)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func TestBracketProbe(t *testing.T) {
	ctx := context.Background()
	tree := loadTree(t)
	good, err := ProbeGuest("n1", false)
	if err != nil {
		t.Fatal(err)
	}
	dropped, err := ProbeGuest("n1", true)
	if err != nil {
		t.Fatal(err)
	}
	// Clean twin: brackets seen fresh and on replay, and the tokens are exactly the fixed list.
	u, err := RunProbe(ctx, tree, "go", good, good, "n1", nil, nil)
	if err != nil || u != nil {
		t.Fatalf("clean probe: %v, %v", u, err)
	}
	// Known-positive: a replay whose guest drops its brackets makes the leg UNMEASURED, naming the first missing token.
	u, err = RunProbe(ctx, tree, "go", good, dropped, "n1", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertUnmeasured(t, u, "the bracket probe's replay tokens differ: `end completed` where the probe has `open 0`")
	// Brackets dropped on both runs: UNMEASURED in the fresh run, before replay is even looked at.
	u, err = RunProbe(ctx, tree, "go", dropped, dropped, "n1", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertUnmeasured(t, u, "the bracket probe's fresh tokens differ")
}

func TestCheckProbeIsExactNotMerelyEqual(t *testing.T) {
	assertUnmeasured(t, CheckProbe(ProbeTokens, ProbeTokens[:2]), "replay tokens differ")
	// Both runs equal each other and both wrong: fresh = replay is not enough, the list is fixed.
	wrong := []string{"open 0", "close 0", "return", "end completed"}
	assertUnmeasured(t, CheckProbe(wrong, wrong), "the bracket probe's fresh tokens differ")
	if u := CheckProbe(ProbeTokens, ProbeTokens); u != nil {
		t.Errorf("clean: %v", u)
	}
}
