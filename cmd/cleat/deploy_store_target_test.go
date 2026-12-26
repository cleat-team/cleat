package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"testing"

	"github.com/cleat-team/cleat/engine"
	mssql "github.com/microsoft/go-mssqldb"
)

// cleat#4878 S5: the store target's own decisions, with a fake store and a database/sql driver
// that answers a ping and nothing else. The live tests in
// a_direct_deploy_reaches_mysql_and_sql_server_test.go prove the same paths against real servers;
// these reach the branches a real server cannot be made to take (a commit failure, a replacement
// refusal, a failed read-back) and the flags that need an open run to observe (--force).

type nopDriver struct{}
type nopConn struct{}

func (nopDriver) Open(string) (driver.Conn, error)       { return nopConn{}, nil }
func (nopConn) Prepare(string) (driver.Stmt, error)      { return nil, errors.New("nop") }
func (nopConn) Close() error                             { return nil }
func (nopConn) Begin() (driver.Tx, error)                { return nil, errors.New("nop") }
func (nopConn) Ping(context.Context) error               { return nil }
func (nopConn) ResetSession(context.Context) error       { return nil }
func (nopConn) IsValid() bool                            { return true }
func (nopConn) CheckNamedValue(*driver.NamedValue) error { return nil }
func (nopConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return nil, errors.New("nop")
}

var nopDriverSeq atomic.Int32

func nopDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("s5nop%d", nopDriverSeq.Add(1))
	sql.Register(name, nopDriver{})
	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatal(err)
	}
	return db
}

type fakeStore struct {
	engine.WorkflowStore
	defs        []engine.WorkflowDef
	listErrAt   int // fail the Nth ListWorkflowDefs call (1-based), 0 never
	listCalls   int
	deployErr   error
	deployed    *engine.WorkflowDef
	afterDeploy []engine.WorkflowDef
}

func (f *fakeStore) ListWorkflowDefs(context.Context, string) ([]engine.WorkflowDef, error) {
	f.listCalls++
	if f.listErrAt == f.listCalls {
		return nil, errors.New("list failed")
	}
	if f.deployed != nil {
		return f.afterDeploy, nil
	}
	return f.defs, nil
}
func (f *fakeStore) DeployWorkflowDef(_ context.Context, d *engine.WorkflowDef) error {
	if f.deployErr != nil {
		return f.deployErr
	}
	c := *d
	f.deployed = &c
	return nil
}

type fakeFactory struct {
	store  *fakeStore
	tenant string
}

func (f *fakeFactory) OpenStore(_ context.Context, tenant string, _ ...string) (engine.WorkflowStore, io.Closer, error) {
	f.tenant = tenant
	return f.store, io.NopCloser(nil), nil
}
func (f *fakeFactory) DriverName() string      { return "mssql" }
func (f *fakeFactory) Dialect() engine.Dialect { return engine.DialectMSSQL }

func TestTheStoreTargetPassesTheOptionsToTheStore(t *testing.T) {
	const dsn = "sqlserver://u:pw-Zq81@h?database=d"
	const tenant = "3c711305-dcbc-4bd7-af7f-3c8081376e9a"
	run := func(t *testing.T, st *fakeStore, req deployRequest) (deployResult, error, *fakeFactory) {
		t.Helper()
		ff := &fakeFactory{store: st}
		tgt := &storeTarget{ConnStr: dsn,
			openDB:       func(dbDialect, string) (*sql.DB, error) { return nopDB(t), nil },
			mssqlFactory: func(string) engine.StoreFactory { return ff }}
		req.Name, req.Tenant, req.WASMBytes = "wf", tenant, []byte{0, 'a', 's', 'm'}
		res, err := tgt.Deploy(context.Background(), req)
		return res, err, ff
	}

	t.Run("force, carry-forward, tenant and queue", func(t *testing.T) {
		st := &fakeStore{afterDeploy: []engine.WorkflowDef{{Version: 1, TaskQueue: "kept"}}}
		res, err, ff := run(t, st, deployRequest{Force: true, TaskQueue: "default"})
		if err != nil || res.Outcome != deployCreated || res.Dialect != dialectMSSQL || !res.QueueRead || res.TaskQueue != "kept" {
			t.Fatalf("got %+v, %v", res, err)
		}
		d := st.deployed
		if d == nil || !d.ReplaceUnderOpenRuns || !d.CarryForwardOnConflict || d.TaskQueue != "" || ff.tenant != tenant {
			t.Errorf("deployed %+v on tenant %q: want force and carry-forward set, no queue written (the flag was not passed), the resolved tenant", d, ff.tenant)
		}
		res, err, _ = run(t, &fakeStore{}, deployRequest{TaskQueue: "gpu", TaskQueueSet: true})
		if err != nil || res.QueueRead || res.QueueUnknown {
			t.Errorf("with --task-queue nothing is read back: %+v, %v", res, err)
		}
		st2 := &fakeStore{}
		run(t, st2, deployRequest{TaskQueue: "gpu", TaskQueueSet: true})
		if st2.deployed == nil || st2.deployed.TaskQueue != "gpu" || st2.deployed.ReplaceUnderOpenRuns {
			t.Errorf("--task-queue gpu without --force wrote %+v", st2.deployed)
		}
	})

	t.Run("the version is the stamp, else one past the highest", func(t *testing.T) {
		st := &fakeStore{defs: []engine.WorkflowDef{{Version: 3}, {Version: 1}}}
		res, _, _ := run(t, st, deployRequest{})
		if res.Version != 4 || res.Outcome != deployCreated {
			t.Errorf("unstamped: %+v, want created v4", res)
		}
		st = &fakeStore{defs: []engine.WorkflowDef{{Version: 3}}}
		res, _, _ = run(t, st, deployRequest{Meta: mustMeta(t, s3Artifact(t, "wf", 3, "d", "")), WASMBytes: nil})
		if res.Version != 3 || res.Outcome != deployUpdated {
			t.Errorf("stamped v3 over an existing v3: %+v, want updated v3", res)
		}
	})

	t.Run("failures keep their stage and class", func(t *testing.T) {
		cases := []struct {
			name  string
			st    *fakeStore
			stage deployStage
			class error
		}{
			{"the version read fails", &fakeStore{listErrAt: 1}, stageMaxVersion, errTargetServerFault},
			{"an open-runs refusal", &fakeStore{deployErr: &engine.WorkflowDefInUseError{}}, stageReplacementCheck, errTargetConflict},
			{"a commit failure", &fakeStore{deployErr: &engine.DeployStageError{Stage: engine.DeployStageCommit, Err: errors.New("x")}}, stageCommit, errTargetServerFault},
			{"a failed begin", &fakeStore{deployErr: &engine.DeployStageError{Stage: engine.DeployStageBegin, Err: errors.New("x")}}, stageBegin, errTargetServerFault},
			{"a failed tenant context", &fakeStore{deployErr: &engine.DeployStageError{Stage: engine.DeployStageTenantContext, Err: errors.New("x")}}, stageTenantContext, errTargetServerFault},
			{"a failed replacement query", &fakeStore{deployErr: &engine.DeployStageError{Stage: engine.DeployStageReplacementCheck, Err: errors.New("x")}}, stageReplacementCheck, errTargetServerFault},
			{"an open-runs refusal wrapped with its stage", &fakeStore{deployErr: &engine.DeployStageError{Stage: engine.DeployStageReplacementCheck, Err: &engine.WorkflowDefInUseError{}}}, stageReplacementCheck, errTargetConflict},
			{"message text that merely says commit", &fakeStore{deployErr: errors.New("deploy workflow def: commit: not a stage")}, stageInsert, errTargetServerFault},
			{"a login refusal while writing", &fakeStore{deployErr: fmt.Errorf("deploy workflow def: %w", mssql.Error{Number: 229})}, stageInsert, errTargetAuthRefused},
			{"any other write failure", &fakeStore{deployErr: errors.New("boom")}, stageInsert, errTargetServerFault},
		}
		for _, c := range cases {
			_, err, _ := run(t, c.st, deployRequest{})
			de, ok := asDeployError(err)
			if !ok || de.Stage != c.stage || de.Class != c.class {
				t.Errorf("%s: %v, want stage %v class %v", c.name, err, c.stage, c.class)
			}
		}
	})

	t.Run("an unchanged redeploy is a success that wrote nothing", func(t *testing.T) {
		st := &fakeStore{deployErr: &engine.WorkflowDefUnchangedError{}}
		res, err, _ := run(t, st, deployRequest{})
		if err != nil || res.Outcome != deployUnchanged || res.NoOp == nil {
			t.Errorf("got %+v, %v", res, err)
		}
	})

	t.Run("a failed read-back costs the queue clause, never the deploy", func(t *testing.T) {
		st := &fakeStore{listErrAt: 2}
		res, err, _ := run(t, st, deployRequest{})
		if err != nil || !res.QueueUnknown || res.QueueRead || st.deployed == nil {
			t.Errorf("got %+v, %v (deployed %v)", res, err, st.deployed != nil)
		}
	})
}
