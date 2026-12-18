//go:build cgo

package runner

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// ProbeTokens is what the bracket probe `[log "probe"]` must produce, exactly, in a fresh run and in its replay (section 5.4).
var ProbeTokens = []string{"open 0", "0 log", "close 0", "return", "end completed"}

// ProbeGuest is the probe as a hand-built core module: it brackets one `log` step with the nonce's open, close and return messages. With
// noBrackets it logs the probe line and nothing else, which is the known-positive: an SDK whose log binding drops, buffers or skips brackets.
func ProbeGuest(nonce string, noBrackets bool) ([]byte, error) {
	messages := []string{"cleat-hostcalls/" + nonce + "/open/0", "probe", "cleat-hostcalls/" + nonce + "/close/0", "cleat-hostcalls/" + nonce + "/return"}
	var data, calls strings.Builder
	offset := 64
	for i, m := range messages {
		if noBrackets && i != 1 {
			continue
		}
		fmt.Fprintf(&data, "  (data (i32.const %d) %q)\n", offset, m)
		fmt.Fprintf(&calls, "    (drop (call $log (i32.const %d) (i32.const %d)))\n", offset, len(m))
		offset += len(m) + 8
	}
	return Wat(fmt.Sprintf(`(module
  (import "env" "cleat_log" (func $log (param i32 i32) (result i64)))
  (memory (export "memory") 1)
%s  (func (export "run") (param i32 i32 i32 i32) (result i64)
%s    (i64.const 0)))`, data.String(), calls.String()))
}

// CheckProbe is the precondition every leg checks first: the probe's fresh tokens and its replay's tokens must both equal ProbeTokens. If an SDK's log
// binding drops brackets on replay (or on both), no case can be attributed in the leg, so the leg is UNMEASURED by name and not failed or passed.
func CheckProbe(fresh, replay []string) *Unmeasured {
	for _, run := range []struct {
		name   string
		tokens []string
	}{{"fresh", fresh}, {"replay", replay}} {
		if d := guard.FirstDifference("probe", ProbeTokens, run.tokens); d != "" {
			return &Unmeasured{fmt.Sprintf("the bracket probe's %s tokens differ: %s", run.name, d)}
		}
	}
	if !slices.Equal(fresh, replay) {
		return &Unmeasured{"the bracket probe's replay tokens are not its fresh tokens"}
	}
	return nil
}

// RunProbe runs the probe fresh with `fresh`, replays its history with `replay` (the same module in a real leg), and applies CheckProbe. The SDK
// names the ABI the tokens are labelled for.
func RunProbe(ctx context.Context, tree guard.Tree, sdk string, fresh, replay []byte, nonce string) (*Unmeasured, error) {
	first, err := Run(ctx, fresh, Input{Nonce: nonce})
	if err != nil {
		return nil, err
	}
	second, err := Run(ctx, replay, Input{Nonce: nonce, History: first.History})
	if err != nil {
		return nil, err
	}
	steps := []guard.ScriptStep{{Path: "0", Op: "log"}}
	return CheckProbe(guard.BuildTokens(tree, sdk, steps, first.Raw).Tokens, guard.BuildTokens(tree, sdk, steps, second.Raw).Tokens), nil
}
