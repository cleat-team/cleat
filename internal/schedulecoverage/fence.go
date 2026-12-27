package schedulecoverage

import (
	"context"
	"errors"
	"os/exec"
	"time"

	"github.com/google/uuid"
)

// Binding names what a fence must cut off: the destination incarnation of one generation of
// one engine lineage. Incarnation is uuid.Nil when the controller has no incarnation to
// name (a lineage that was never activated, or whose history is gone); the fence must then
// cut off every binding to the lineage.
type Binding struct {
	Deployment, Lineage, Incarnation uuid.UUID
}

// Fencer retires a binding: it makes the old incarnation unable to reach the engine
// database and ends the sessions and admitted actions it holds. A platform supplies its
// own. Fence MUST be idempotent: a retry after a fence that succeeded but timed out repeats
// it. kind is "revoke" or the recovery kind.
type Fencer interface {
	Fence(ctx context.Context, b Binding, kind string) error
}

// ErrNoFencer is what the fencer installed when none is configured returns.
var ErrNoFencer = errors.New("no fence is configured")

type refusingFencer struct{}

func (refusingFencer) Fence(context.Context, Binding, string) error { return ErrNoFencer }

// DefaultCommandFenceTimeout bounds one --fence-command run. It is a chosen bound.
const DefaultCommandFenceTimeout = 10 * time.Second

// CommandFencer runs an operator-supplied program: no shell, argv
// <kind> <deployment> <lineage> <incarnation|->, an empty environment (so a credential
// the controller holds is not handed on). Exit status 0 means fenced; any other exit, a
// failure to start, or the timeout means not fenced. Its output is discarded.
type CommandFencer struct {
	Path    string
	Timeout time.Duration
}

// Fence implements Fencer.
func (f CommandFencer) Fence(ctx context.Context, b Binding, kind string) error {
	timeout := f.Timeout
	if timeout <= 0 {
		timeout = DefaultCommandFenceTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	inc := "-"
	if b.Incarnation != uuid.Nil {
		inc = b.Incarnation.String()
	}
	//nolint:gosec // G204: Path is the operator's own --fence-command flag, run with an empty environment; the arguments are a fixed kind word and three UUIDs this process generated. Nothing a worker or caller sends reaches it.
	cmd := exec.CommandContext(ctx, f.Path, kind, b.Deployment.String(), b.Lineage.String(), inc)
	cmd.Env = []string{}
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return errors.New("the fence command did not report success")
	}
	return nil
}
