package engine

import "errors"

// DeployStage names the step of DeployWorkflowDef that failed, for the MySQL and SQL Server
// stores. A caller that has to say which step failed reads it with errors.As instead of searching
// the message text, which is free to change.
type DeployStage string

const (
	DeployStageBegin            DeployStage = "begin"
	DeployStageTenantContext    DeployStage = "tenant-context"
	DeployStageReplacementCheck DeployStage = "replacement-check"
	DeployStageInsert           DeployStage = "insert"
	DeployStageCommit           DeployStage = "commit"
)

// DeployStageError wraps the failure of one DeployWorkflowDef step. Error() is the wrapped
// error's text unchanged, and Unwrap exposes it, so errors.Is and errors.As on the typed
// refusals (WorkflowDefInUseError and the others) still work.
type DeployStageError struct {
	Stage DeployStage
	Err   error
}

func (e *DeployStageError) Error() string { return e.Err.Error() }
func (e *DeployStageError) Unwrap() error { return e.Err }

// atDeployStage marks err with stage unless it already carries one (the innermost step wins).
func atDeployStage(stage DeployStage, err error) error {
	if err == nil {
		return nil
	}
	var existing *DeployStageError
	if errors.As(err, &existing) {
		return err
	}
	return &DeployStageError{Stage: stage, Err: err}
}
