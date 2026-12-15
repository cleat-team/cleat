package engine

import (
	"errors"
	"fmt"
	"testing"
)

func TestDeployStageErrorKeepsTheMessageAndTheTypedCause(t *testing.T) {
	inner := &WorkflowDefInUseError{}
	err := atDeployStage(DeployStageReplacementCheck, inner)
	if err.Error() != inner.Error() {
		t.Errorf("message changed: %q vs %q", err.Error(), inner.Error())
	}
	var in *WorkflowDefInUseError
	var se *DeployStageError
	if !errors.As(err, &in) || !errors.As(err, &se) || se.Stage != DeployStageReplacementCheck {
		t.Errorf("lost the typed cause or the stage: %v", err)
	}
	// The innermost stage wins, so a tenant-context failure inside begin stays tenant-context.
	deep := &DeployStageError{Stage: DeployStageTenantContext, Err: errors.New("x")}
	got := atDeployStage(DeployStageBegin, fmt.Errorf("deploy workflow def: begin: %w", deep))
	if !errors.As(got, &se) || se.Stage != DeployStageTenantContext {
		t.Errorf("stage = %v, want tenant-context", se)
	}
	if atDeployStage(DeployStageInsert, nil) != nil {
		t.Error("nil must stay nil")
	}
}
