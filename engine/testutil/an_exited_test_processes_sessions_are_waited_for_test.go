package testutil

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// cleat#4463: under `go test -p 1` the previous package binary has exited by the
// time this one starts, but the server reaps its sessions asynchronously, so the
// at-start sample's single snapshot saw them as a foreign client. These tests
// pin the wait that replaced it, AND that it waits only for sessions of a
// process that is provably gone.

// liveChild starts a process that stays alive for the test and returns its pid.
func liveChild(t *testing.T) int {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting a live child: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

// stage opens a session tagged tag and closes it when the test ends. Every
// session this file opens goes through here; sql.DB.Close is idempotent, so a
// hook may close the handle early.
func stage(t *testing.T, tag string) *sql.DB {
	t.Helper()
	db := openTagged(t, PostgresTestDSN(), tag)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// quiet fails (never skips) unless the database has no foreign session. A backend
// leaves pg_stat_activity asynchronously, so it polls rather than looking once.
func quiet(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		foreign, basis, ok := ForeignSessions(DialectPostgres)
		if ok && len(foreign) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("database not quiet before this subtest: %v (basis %s)", foreign, basis)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// withWait swaps the wait's package variables, restores them, and returns the
// buffer the wait now prints to.
func withWait(t *testing.T, bound, poll time.Duration, hook func(int)) *bytes.Buffer {
	t.Helper()
	ob, op, ol, oh := exitedClientWaitBound, exitedClientWaitPoll, exitedClientWaitLog, exitedClientWaitHook
	buf := &bytes.Buffer{}
	exitedClientWaitBound, exitedClientWaitPoll, exitedClientWaitLog, exitedClientWaitHook = bound, poll, io.Writer(buf), hook
	t.Cleanup(func() {
		exitedClientWaitBound, exitedClientWaitPoll, exitedClientWaitLog, exitedClientWaitHook = ob, op, ol, oh
	})
	return buf
}

// withAtStartState clears this dialect's at-start state for the test and
// restores the saved values exactly afterwards. It deliberately does NOT
// re-sample: that would record this test's own lingering sessions as foreign and
// make every later TestDB in the package refuse.
func withAtStartState(t *testing.T, dialect Dialect) {
	t.Helper()
	type saved struct {
		v   any
		had bool
	}
	save := func(m *sync.Map) saved { v, ok := m.Load(dialect); return saved{v, ok} }
	restore := func(m *sync.Map, s saved) {
		if s.had {
			m.Store(dialect, s.v)
		} else {
			m.Delete(dialect)
		}
	}
	o, c, f := save(&atStartOnce), save(&atStartCount), save(&atStartForeign)
	atStartOnce.Delete(dialect)
	atStartCount.Delete(dialect)
	atStartForeign.Delete(dialect)
	t.Cleanup(func() { restore(&atStartOnce, o); restore(&atStartCount, c); restore(&atStartForeign, f) })
}

// TestOnlyAnExitedProcessIsTreatedAsGone needs no database.
func TestOnlyAnExitedProcessIsTreatedAsGone(t *testing.T) {
	dead := deadPID(t)
	if !clientProcessExited(dead) {
		t.Errorf("clientProcessExited(%d) = false for a process that was started and reaped", dead)
	}
	for name, pid := range map[string]int{"a live child": liveChild(t), "ourselves": selfPID(), "zero": 0, "negative": -1} {
		if clientProcessExited(pid) {
			t.Errorf("clientProcessExited(%s = %d) = true; only a process ps reported absent may be waited for", name, pid)
		}
	}

	// "Could not tell" must not grant a wait: ps failing for a reason other than
	// finding nothing is not an *exec.ExitError.
	old := exitedClientPS
	exitedClientPS = filepath.Join(t.TempDir(), "no-such-ps")
	defer func() { exitedClientPS = old }()
	if clientProcessExited(dead) {
		t.Error("clientProcessExited was true when ps could not be run at all (not an *exec.ExitError): a lookup that failed was read as 'the process is gone'")
	}
}

func TestTheAtStartSampleWaitsForAnExitedTestProcessAndRefusesAnyoneElse(t *testing.T) {
	TestDB(t, DialectPostgres) // one skip at the top when there is no PostgreSQL

	// judge runs the wait and then the refusal against a recorder, leaving the
	// package's at-start state as it found it.
	judge := func(t *testing.T) (atStartSample, *recordingT) {
		s := sampleAfterExitedClientsDetach(DialectPostgres)
		withAtStartState(t, DialectPostgres)
		recordAtStart(DialectPostgres, s)
		rec := &recordingT{}
		RefuseIfForeignSessionsAtStart(rec, DialectPostgres)
		return s, rec
	}
	tagOf := func(pid int) string { return "cleat-test-" + strconv.Itoa(pid) }

	t.Run("an exited process's session held past the first look is waited for", func(t *testing.T) {
		t.Setenv(AllowForeignSessionsEnv, "")
		quiet(t)
		dead := deadPID(t)
		held := stage(t, tagOf(dead))
		log := withWait(t, 10*time.Second, 50*time.Millisecond, func(n int) {
			if n == 2 {
				_ = held.Close()
			}
		})
		s, rec := judge(t)
		if rec.fatal != "" {
			t.Fatalf("refused although the exited process's session detached during the wait:\n%s", rec.fatal)
		}
		if s.snapshots < 3 || !s.waited || s.boundReached {
			t.Errorf("snapshots=%d waited=%v boundReached=%v; want >=3, true, false", s.snapshots, s.waited, s.boundReached)
		}
		for _, want := range []string{tagOf(dead), "waiting up to", "detached after"} {
			if !strings.Contains(log.String(), want) {
				t.Errorf("wait log lacks %q:\n%s", want, log)
			}
		}
	})

	t.Run("a session naming no pid is refused at the first look", func(t *testing.T) {
		t.Setenv(AllowForeignSessionsEnv, "")
		quiet(t)
		stage(t, "psql")
		log := withWait(t, 2*time.Second, 50*time.Millisecond, nil)
		s, rec := judge(t)
		if !strings.Contains(rec.fatal, `application_name="psql"`) {
			t.Errorf("an untagged session was not refused:\n%s", rec.fatal)
		}
		if s.snapshots != 1 || s.waited || strings.Contains(log.String(), "waiting up to") {
			t.Errorf("an untagged session was waited for: snapshots=%d waited=%v log=%s", s.snapshots, s.waited, log)
		}
	})

	t.Run("a live process that is not ours is refused at the first look", func(t *testing.T) {
		t.Setenv(AllowForeignSessionsEnv, "")
		quiet(t)
		child := liveChild(t)
		stage(t, tagOf(child))
		withWait(t, 2*time.Second, 50*time.Millisecond, nil)
		s, rec := judge(t)
		if !strings.Contains(rec.fatal, tagOf(child)) {
			t.Errorf("a live foreign process's session was not refused:\n%s", rec.fatal)
		}
		if s.snapshots != 1 || s.waited {
			t.Errorf("a live process was waited for: snapshots=%d waited=%v", s.snapshots, s.waited)
		}
	})

	t.Run("an exited process's session that outlasts the bound is still refused", func(t *testing.T) {
		t.Setenv(AllowForeignSessionsEnv, "")
		quiet(t)
		dead := deadPID(t)
		stage(t, tagOf(dead))
		log := withWait(t, 300*time.Millisecond, 50*time.Millisecond, nil)
		s, rec := judge(t)
		if !s.boundReached {
			t.Error("boundReached is false although the session was held for the whole wait")
		}
		if !strings.Contains(rec.fatal, tagOf(dead)) || !strings.Contains(rec.fatal, "still attached after waiting") {
			t.Errorf("the spoofable case was not refused with the bound's explanation:\n%s", rec.fatal)
		}
		if !strings.Contains(log.String(), "still attached after") {
			t.Errorf("wait log lacks the bound line:\n%s", log)
		}
	})

	t.Run("someone else attaching during a wait ends it and is refused", func(t *testing.T) {
		t.Setenv(AllowForeignSessionsEnv, "")
		quiet(t)
		dead := deadPID(t)
		stage(t, tagOf(dead))
		child := liveChild(t)
		log := withWait(t, 10*time.Second, 50*time.Millisecond, func(n int) {
			if n == 2 {
				stage(t, tagOf(child))
			}
		})
		s, rec := judge(t)
		if !strings.Contains(rec.fatal, tagOf(dead)) || !strings.Contains(rec.fatal, tagOf(child)) {
			t.Errorf("the refusal must name both sessions:\n%s", rec.fatal)
		}
		if !s.interrupted || !s.waited || s.boundReached || s.snapshots != 3 {
			t.Errorf("interrupted=%v waited=%v boundReached=%v snapshots=%d; want true, true, false, 3",
				s.interrupted, s.waited, s.boundReached, s.snapshots)
		}
		for _, want := range []string{"stopped waiting", tagOf(child)} {
			if !strings.Contains(log.String(), want) {
				t.Errorf("wait log lacks %q:\n%s", want, log)
			}
		}
	})

	t.Run("the allow override takes one look and does not wait", func(t *testing.T) {
		t.Setenv(AllowForeignSessionsEnv, "1")
		quiet(t)
		dead := deadPID(t)
		stage(t, tagOf(dead))
		withWait(t, 10*time.Second, 50*time.Millisecond, func(int) {
			t.Error("the override still waited")
		})
		s, rec := judge(t)
		if s.snapshots != 1 || s.waited || rec.fatal != "" {
			t.Errorf("snapshots=%d waited=%v fatal=%q; want 1, false, none", s.snapshots, s.waited, rec.fatal)
		}
		if !strings.Contains(rec.logged, tagOf(dead)) || !strings.Contains(rec.logged, "allowed by") {
			t.Errorf("the allowed session was not logged:\n%s", rec.logged)
		}
	})

	t.Run("TestDB's own at-start sample waits for an exited process", func(t *testing.T) {
		t.Setenv(AllowForeignSessionsEnv, "")
		quiet(t)
		withAtStartState(t, DialectPostgres)
		dead := deadPID(t)
		held := stage(t, tagOf(dead))
		log := withWait(t, 10*time.Second, 50*time.Millisecond, func(n int) {
			if n == 2 {
				_ = held.Close()
			}
		})
		SampleForeignSessionsAtStart(DialectPostgres)
		if got := ForeignSessionsAtStart(DialectPostgres); !strings.HasPrefix(got, "none") {
			t.Errorf("ForeignSessionsAtStart = %q; want it to start with none", got)
		}
		if _, present := atStartForeign.Load(DialectPostgres); present {
			t.Error("atStartForeign was set although the held session detached")
		}
		for _, want := range []string{"waiting up to", "detached after"} {
			if !strings.Contains(log.String(), want) {
				t.Errorf("wait log lacks %q:\n%s", want, log)
			}
		}
	})
}
