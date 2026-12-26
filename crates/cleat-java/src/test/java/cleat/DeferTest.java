package cleat;

import static org.junit.jupiter.api.Assertions.*;

import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;

import java.util.ArrayList;
import java.util.List;

/**
 * Defer bodies actually run. IMPROVEMENT-PLAN 3.73.
 *
 * <p>{@link HostCalls#cleatDefer(String)} sends a description and nothing else,
 * so the host recorded that a defer existed and no code anywhere ran it --
 * while the javadoc described "a deferred cleanup callback" executed "in LIFO
 * order". {@link HostCalls#deferFunc(Runnable)} is the one with a body.
 */
class DeferTest {

    @BeforeEach
    void drainBetweenTests() {
        // The registry is static, so a leftover body from one test would run
        // inside the next and make its counts someone else's.
        Defer.runDeferredForHost();
    }

    @Test
    void runsBodiesInLifoOrder() {
        List<String> order = new ArrayList<>();
        Defer.register(() -> order.add("first"));
        Defer.register(() -> order.add("second"));
        Defer.register(() -> order.add("third"));

        assertEquals(3, Defer.runDeferred());
        // LIFO, not registration order. A defer releases what the one before it
        // acquired, so FIFO unwinds the workflow inside-out.
        assertEquals(List.of("third", "second", "first"), order);
    }

    @Test
    void drainingMakesASecondRunANoOp() {
        List<String> runs = new ArrayList<>();
        Defer.register(() -> runs.add("x"));

        assertEquals(1, Defer.runDeferred());
        assertEquals(0, Defer.runDeferred(), "the table was not drained");
        assertEquals(1, runs.size(),
            "cleanup ran twice; a lock would be released twice");
    }

    @Test
    void aThrowingBodyDoesNotStopTheOthers() {
        List<String> ran = new ArrayList<>();
        Defer.register(() -> ran.add("a"));
        Defer.register(() -> { throw new RuntimeException("cleanup blew up"); });
        Defer.register(() -> ran.add("c"));

        assertEquals(3, Defer.runDeferred());
        // "c" registered last so it runs first; "a" must still run after the
        // throwing one between them.
        assertEquals(List.of("c", "a"), ran);
    }

    /**
     * The two callers need OPPOSITE behaviour for a suspending defer, and this
     * pair pins the difference. runDeferred must let SuspendSignal out so the
     * generated wrapper suspends the segment; swallowing it there completes a
     * workflow the host has already recorded as suspended.
     */
    @Test
    void runDeferredLetsASuspendSignalThrough() {
        Defer.register(() -> { throw new SuspendSignal(); });

        assertThrows(SuspendSignal.class, Defer::runDeferred,
            "runDeferred swallowed SuspendSignal. The generated wrapper never "
            + "learns the segment suspended, so a suspended workflow is reported "
            + "as complete.");
    }

    /**
     * R1 (ABI.md 2.10c): the GUEST drain stops at the first body that suspends,
     * so an older body does not run in that segment. The table was taken, so a
     * second drain has nothing left; the wake replays the registrations.
     */
    @Test
    void theGuestDrainStopsAtASuspendingBody() {
        boolean[] olderRan = {false};
        Defer.register(() -> olderRan[0] = true);
        Defer.register(() -> { throw new SuspendSignal(); });

        assertThrows(SuspendSignal.class, Defer::runDeferred);
        assertFalse(olderRan[0],
            "the guest drain continued past a suspending body, so an older body ran "
            + "while a newer one was still mid-wait (ABI.md 2.10c, R1)");
        assertEquals(0, Defer.runDeferred(), "the table was not taken");
    }

    /** ...and the host's drain must NOT let it out: nothing resumes a host drain
     * (ABI.md 2.10c, R2), for a killed workflow and for a live defer segment
     * alike, so an escaping signal would turn the host's cleanup call into a trap. */
    @Test
    void theHostDrainSwallowsASuspendSignal() {
        Defer.register(() -> { throw new SuspendSignal(); });

        assertDoesNotThrow(() -> Defer.runDeferredForHost(),
            "SuspendSignal escaped runDeferredForHost and would trap the host's "
            + "cleanup call, and nothing resumes a host drain");
    }

    /**
     * R2 (ABI.md 2.10c): the HOST drain continues past a body that suspends,
     * because the table was taken and nothing will run the later bodies if it
     * stops. Until cleat#4183 it stopped, and the older body was lost.
     */
    @Test
    void theHostDrainContinuesPastASuspendingBody() {
        boolean[] olderRan = {false};
        Defer.register(() -> olderRan[0] = true);
        Defer.register(() -> { throw new SuspendSignal(); });

        assertEquals(2, Defer.runDeferredForHost(),
            "the host drain stopped at the suspending body (ABI.md 2.10c, R2)");
        assertTrue(olderRan[0],
            "the older body never ran: the host drain consumed it unrun (ABI.md 2.10c, R2)");
    }

    /** The flag is cleared after a host drain whose body suspended, or the next
     * segment's first deferFunc would be refused. */
    @Test
    void theFlagIsClearedAfterAHostDrainWhoseBodySuspends() {
        Defer.register(() -> { throw new SuspendSignal(); });

        Defer.runDeferredForHost();

        assertFalse(Defer.inDeferPhase(),
            "inDeferPhase stayed set after a host drain whose body suspended");
    }

    @Test
    void theHostDrainIsSafeOnAnEmptyTable() {
        assertEquals(0, Defer.runDeferredForHost());
    }

    @Test
    void registeringNullIsIgnored() {
        Defer.register(null);
        assertEquals(0, Defer.runDeferred(),
            "a null body was counted as a defer that ran");
    }

    // ------------------------------------------------------------------
    // IMPROVEMENT-PLAN 3.35 phase 4: the defer-phase flag
    // ------------------------------------------------------------------

    /**
     * Asserted from INSIDE a body.
     *
     * <p>Checking from outside is exactly where the flag is always false, so a
     * test written there would pass against a flag that is never set at all.
     */
    @Test
    void inDeferPhaseIsTrueWhileABodyRuns() {
        java.util.List<Boolean> seen = new java.util.ArrayList<>();
        assertFalse(Defer.inDeferPhase(), "the flag must be clear before the drain");

        Defer.register(() -> seen.add(Defer.inDeferPhase()));
        assertEquals(1, Defer.runDeferred());

        assertEquals(java.util.List.of(Boolean.TRUE), seen,
            "a defer body must observe inDeferPhase() == true");
        assertFalse(Defer.inDeferPhase(),
            "the flag must be clear after the drain, or the next segment's first "
            + "deferFunc would be refused");
    }

    /**
     * The case a pair of plain assignments would get wrong: SuspendSignal is
     * rethrown out of runDeferred, so only try/finally clears the flag.
     */
    @Test
    void theFlagIsClearedWhenABodySuspends() {
        Defer.register(() -> {
            throw new SuspendSignal();
        });
        assertThrows(SuspendSignal.class, Defer::runDeferred);
        assertFalse(Defer.inDeferPhase());
    }

    @Test
    void theFlagIsClearedWhenABodyThrows() {
        Defer.register(() -> {
            throw new IllegalStateException("cleanup blew up");
        });
        assertEquals(1, Defer.runDeferred());
        assertFalse(Defer.inDeferPhase());
    }
}
