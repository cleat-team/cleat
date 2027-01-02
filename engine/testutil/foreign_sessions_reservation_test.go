package testutil

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/lib/pq"
)

// TestForeignSessionsAnswersUnderPostgresConnectionExhaustion pins the fix
// for the blind spot cleat#982's 09-20 CI incident found: ForeignSessions
// used to open a fresh connection on every call, including the one made at
// the moment of failure -- exactly the moment a suite's own connections are
// most likely to have spent the server's connection budget, so the probe's
// own attempt to ask failed the same way everything else was failing and it
// reported "could not tell" (ok=false) rather than an answer.
//
// reserveProbeConnection/probeConnection close that gap by claiming one
// connection before the suite can have exhausted anything and reusing it
// instead of opening a fresh one. This test manufactures a real exhaustion
// against this process's own sandbox database -- not a mock, not a stubbed
// driver -- and checks the fix survives it.
//
// Postgres only. It is the dialect the 09-20 incident actually hit, and it
// is the tractable one to exhaust deliberately: max_connections is a single
// server-wide setting, so exhausting it deterministically requires every
// slot of the SERVER to be occupied -- a separate database on a shared
// server is not enough. cleat#2012: the merge queue's Cluster Integration
// Tests job used to give this test its own database on the same Postgres
// server as a live 4-worker cluster, and the cluster's own connections --
// recycled in the background every 5 minutes by database/sql's
// ConnMaxLifetime, independent of load -- could free a slot in that shared,
// server-wide ceiling at exactly the moment this test relied on it staying
// occupied. That job gave itself a dedicated, throwaway Postgres container
// for ./engine/... (cleat#2012). cleat#3935 then removed that run as
// redundant, so this test executes only where its own suite does.
//
// cleat#4044 recorded the precondition failing anyway, on a Tier 1 engine
// shard, so "servers nothing else on the runner draws from" did not hold.
// Two in-job sources of a freed slot existed: the previous package binary's
// sessions, which the server reaps asynchronously after that binary exits
// (cleat#4463, see ForeignSessions), and testPoolIdle, which closes idle
// connections of TestDB pools opened earlier in this same binary
// (cleat#5398). Which of them caused the recorded failure was not
// established. cleat#4044 therefore stopped relying on exclusivity: when the
// probe after a refusal succeeds, a slot was freed after the refusal, so the
// test keeps that connection, exhausts the server again and probes again,
// for at most maxExhaustionRounds rounds. The assertion is unchanged.
func TestForeignSessionsAnswersUnderPostgresConnectionExhaustion(t *testing.T) {
	// Establishes a reservation the same way a real suite does -- at the
	// first TestDB call -- rather than calling reserveProbeConnection
	// directly and testing a path a real run never takes. Its own pool must
	// not close idle connections during the test (cleat#5307 documents this
	// opt-out) and must be closed at the end, because TestDB registers no
	// close and a pool left open would hold a slot for the rest of the
	// process.
	db := TestDB(t, DialectPostgres)
	db.SetConnMaxIdleTime(0)
	defer db.Close()

	// exhaust opens raw connections, holding each, until the server refuses
	// one, and returns that refusal (nil if len(held) reached the cap first).
	// The boundary is DISCOVERED rather than computed from
	// max_connections/superuser_reserved_connections, which differ by image
	// and role and would make this test assert a number instead of a
	// behavior. The handles are raw sql.Open handles, never obtained through
	// TestDB, so testPoolIdle cannot reap them.
	var held []*sql.DB
	defer func() {
		for _, c := range held {
			c.Close()
		}
	}()
	dsn := tagPostgresDSN(PostgresTestDSN())
	const safetyCap = 500
	exhaust := func() error {
		for len(held) < safetyCap {
			c, err := sql.Open("postgres", dsn)
			if err != nil {
				t.Fatalf("sql.Open (connection %d): %v", len(held), err)
			}
			c.SetMaxIdleConns(1)
			if pingErr := c.Ping(); pingErr != nil {
				c.Close()
				return pingErr
			}
			held = append(held, c)
		}
		return nil
	}

	// maxExhaustionRounds bounds the re-exhaustion below. A server with the
	// default max_connections of 100 leaves about 3 slots not held by the
	// loop, one of them this process's reservation, which is never freed, so
	// a run needs few rounds; 20 is a chosen constant with about ten times
	// that headroom, not a measured one. Each round is logged.
	const maxExhaustionRounds = 20
	established := false
	for round := 1; round <= maxExhaustionRounds; round++ {
		exhaustionErr := exhaust()
		if exhaustionErr == nil {
			if round == 1 {
				t.Fatalf("opened %d connections without the server ever refusing one -- "+
					"this test's exhaustion technique did not do what it claims, so nothing "+
					"below is a measurement of anything", len(held))
			}
			t.Fatalf("the server did not refuse again in round %d after %d held connections -- "+
				"the exhaustion is not real", round, len(held))
		}

		// KNOWN-POSITIVE. Confirm the exhaustion this test manufactured actually
		// breaks a FRESH connection attempt the same way the 09-20 incident did --
		// without this, a bug in the exhaustion loop above could leave
		// openProbeConnection free to succeed and the measurement below would
		// pass whether or not the fix does anything.
		probe, err := openProbeConnection(DialectPostgres)
		if err == nil {
			// Another client freed a slot between the refusal and this probe
			// (cleat#4044). Hold it, so it cannot be freed again, and re-exhaust.
			held = append(held, probe)
			t.Logf("round %d: the probe succeeded after the server refused (%v): a slot was freed "+
				"after the refusal; holding it (%d held) and exhausting again", round, exhaustionErr, len(held))
			continue
		}
		var pqErr *pq.Error
		if !errors.As(err, &pqErr) || pqErr.Code != "53300" {
			t.Fatalf("round %d: a fresh connection attempt failed, but not with too_many_connections "+
				"(53300), so this is not the exhaustion under test: %v", round, err)
		}
		established = true
		t.Logf("connection budget exhausted after %d held connections, established on round %d: %v",
			len(held), round, exhaustionErr)
		t.Logf("known-positive OK: a fresh connection attempt fails under this exhaustion: %v", err)
		break
	}
	if !established {
		t.Fatalf("openProbeConnection succeeded in all %d rounds despite holding %d connections -- "+
			"the exhaustion is not real: the server kept freeing slots faster than this test "+
			"could hold them", maxExhaustionRounds, len(held))
	}

	// THE MEASUREMENT. ForeignSessions must still answer, using the
	// reservation TestDB made before the exhaustion above rather than
	// attempting a fresh connection.
	foreign, basis, ok := ForeignSessions(DialectPostgres)
	if !ok {
		t.Fatalf("ForeignSessions could not answer under connection exhaustion: %s\n\n"+
			"This is the cleat#982 09-20 blind spot the reservation exists to close -- "+
			"a fresh connection just failed above by design, and this must not have.", basis)
	}
	t.Logf("ForeignSessions answered under exhaustion: %d foreign session(s), basis: %s",
		len(foreign), basis)

	// Log-only precondition check after the measurement. If the exhaustion
	// lapsed before this point, a green from a mutant that ignores the
	// reservation would not show the reservation is unnecessary.
	if late, err := openProbeConnection(DialectPostgres); err == nil {
		held = append(held, late)
		t.Logf("the exhaustion lapsed before the post-measurement re-check: a fresh connection " +
			"succeeded, so this run does not show the reservation is needed")
	} else {
		t.Logf("the server was still exhausted after the measurement: %v", err)
	}
}

// TestReserveProbeConnectionIsIdempotent checks that a second reservation for
// a dialect that already has one does not open (and leak) a second
// connection. Without this, reserveProbeConnection would slowly grow the
// number of connections it holds across every package in a suite that calls
// SampleForeignSessionsAtStart more than once per process -- which
// TestForeignSessionsAnswersUnderPostgresConnectionExhaustion's own reliance
// on TestDB does, indirectly, on every run.
func TestReserveProbeConnectionIsIdempotent(t *testing.T) {
	TestDB(t, DialectPostgres) // ensures a reservation exists

	v1, ok1 := reservedProbeConn.Load(DialectPostgres)
	if !ok1 {
		t.Fatalf("no reservation exists for postgres after TestDB -- reserveProbeConnection " +
			"is not being called where SampleForeignSessionsAtStart expects it to be")
	}

	reserveProbeConnection(DialectPostgres) // must be a no-op

	v2, ok2 := reservedProbeConn.Load(DialectPostgres)
	if !ok2 {
		t.Fatalf("reservation disappeared after a second call to reserveProbeConnection")
	}
	if v1 != v2 {
		t.Fatalf("a second reservation replaced the first *sql.DB rather than reusing it -- " +
			"the earlier connection was leaked (never closed) and a new one opened in its place")
	}
}
