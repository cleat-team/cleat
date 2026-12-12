package testutil

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"
)

// fakeDropAdmin lets a test make a DROP or a terminate fail without a server.
type fakeDropAdmin struct {
	failDrop      map[string]bool
	failTerminate map[string]bool
	dropped       []string // DROP statements attempted, in order
}

func (f *fakeDropAdmin) Exec(q string, args ...any) (sql.Result, error) {
	switch {
	case strings.HasPrefix(q, "SELECT pg_terminate_backend"):
		n, _ := args[0].(string)
		if f.failTerminate[n] {
			return nil, fmt.Errorf("cannot terminate %s", n)
		}
	case strings.HasPrefix(q, "DROP DATABASE IF EXISTS "):
		n := strings.TrimPrefix(q, "DROP DATABASE IF EXISTS ")
		f.dropped = append(f.dropped, n)
		if f.failDrop[n] {
			return nil, fmt.Errorf("must be owner of database %s", n)
		}
	default:
		return nil, fmt.Errorf("unexpected query: %q", q)
	}
	return driver.RowsAffected(0), nil
}

func TestEveryFailedDropIsReportedAndKept(t *testing.T) {
	started := time.Unix(1_700_000_000, 0).UTC()
	a := suiteDatabaseNameFor("dropprobe", suiteRun{started: started, tag: "0000000a"})
	b := suiteDatabaseNameFor("dropprobe", suiteRun{started: started, tag: "0000000b"})
	for _, n := range []string{a, b} {
		if !runDatabaseName.MatchString(n) {
			t.Fatalf("%q is not a name the loop would act on; every case below would be vacuous", n)
		}
	}
	set := func(ns ...string) map[string]bool {
		m := map[string]bool{}
		for _, n := range ns {
			m[n] = true
		}
		return m
	}

	cases := []struct {
		name          string
		failDrop      map[string]bool
		failTerminate map[string]bool
		wantInErr     []string
		wantNotInErr  []string
		wantLeft      []string
		wantJoined    int // errors in the joined error; 0 means err must be nil
	}{
		{"two_failing", set(a, b), nil, []string{"dropping " + a, "dropping " + b}, nil, []string{a, b}, 2},
		{"one_failing_one_succeeding", set(a), nil, []string{"dropping " + a}, []string{b}, []string{a}, 1},
		{"none_failing", nil, nil, nil, nil, nil, 0},
		{"terminate_failure_is_reported_and_does_not_stop_the_drop", nil, set(a), []string{"terminating sessions of " + a}, []string{"dropping"}, nil, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := &handedOutSet{}
			h.record(a, "unused")
			h.record(b, "unused")
			admin := &fakeDropAdmin{failDrop: c.failDrop, failTerminate: c.failTerminate}
			err := h.dropEach(admin, []string{a, b})

			if len(admin.dropped) != 2 {
				t.Errorf("DROP attempted for %v; want both names visited", admin.dropped)
			}
			if c.wantJoined == 0 {
				if err != nil {
					t.Errorf("err = %v, want nil", err)
				}
			} else {
				if err == nil {
					t.Fatalf("err = nil, want %d joined errors", c.wantJoined)
				}
				u, ok := err.(interface{ Unwrap() []error })
				if !ok || len(u.Unwrap()) != c.wantJoined {
					t.Errorf("err is not a join of %d errors: %v", c.wantJoined, err)
				}
				for _, w := range c.wantInErr {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("error does not mention %q: %v", w, err)
					}
				}
				for _, w := range c.wantNotInErr {
					if strings.Contains(err.Error(), w) {
						t.Errorf("error mentions %q, want it absent: %v", w, err)
					}
				}
			}

			var left []string
			for n := range h.names {
				left = append(left, n)
			}
			sort.Strings(left)
			want := append([]string(nil), c.wantLeft...)
			sort.Strings(want)
			if strings.Join(left, ",") != strings.Join(want, ",") {
				t.Errorf("left handed out = %v, want %v", left, want)
			}

			if c.name == "two_failing" {
				// Kept means retried: once the DROPs succeed, a second call clears both.
				admin.failDrop = nil
				if err := h.dropEach(admin, left); err != nil {
					t.Errorf("second call err = %v, want nil", err)
				}
				if len(h.names) != 0 {
					t.Errorf("after a successful second call %v are still handed out", h.names)
				}
			}
		})
	}
}
