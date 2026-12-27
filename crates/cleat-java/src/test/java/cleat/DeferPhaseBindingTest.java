package cleat;

import static org.junit.jupiter.api.Assertions.*;

import org.junit.jupiter.api.Test;

/**
 * The public {@code deferPhase} tells the host only (cleat#5242).
 *
 * <p>It must not touch the SDK's own guard flag, {@link Defer#inDeferPhase()}:
 * that flag makes {@code continueAsNew} and {@code deferFunc} refuse, and a
 * workflow that brackets a phase by hand has not entered the drain. On the JVM
 * the host call is swallowed, so this pins the half a JVM test can see: the call
 * does not throw, and the flag is false after {@code true} and after
 * {@code false}. The dispatch itself is the hostcalls Java leg's.
 */
class DeferPhaseBindingTest {

    @Test
    void publicDeferPhaseLeavesTheSdkGuardFlagAlone() {
        HostCalls h = new HostCalls();
        assertFalse(Defer.inDeferPhase());
        h.deferPhase(true);
        assertFalse(Defer.inDeferPhase());
        h.deferPhase(false);
        assertFalse(Defer.inDeferPhase());
    }
}
