// cleat#4429. System.nanoTime() is not a clock under this host: TeaVM compiles
// it to an import of teavm.nanoTime, the host defines none, and the module
// fails to load. Measured 2026-12-09 (TeaVM 0.10.2). The static import makes
// the call site a bare nanoTime(), so a table anchored on the spelling
// "System.nanoTime" could not see it.
import static java.lang.System.nanoTime;

public class Main {
    public static long workflow() {
        return nanoTime();
    }
}
