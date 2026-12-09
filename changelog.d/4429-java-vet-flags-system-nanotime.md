---
section: upgrade
---
- **`cleat vet --lang java` and `cleat build --target java` now refuse `System.nanoTime` (J021, an error) (cleat#4429).** A Java module that reached
  `System.nanoTime()` built, and then failed when a worker instantiated it: TeaVM compiles the call to an import of `teavm.nanoTime`, which the host does
  not define, so the load stopped at `unknown import: teavm::nanoTime has not been defined` (measured with TeaVM 0.10.2). Nothing that ran is lost, since
  such a module never loaded, but a project that built before can stop building. The check follows the same spellings as J001: `System.nanoTime()`,
  `java.lang.System.nanoTime()`, and a bare `nanoTime()` after `import static java.lang.System.nanoTime;`. Use `h.now()`, and subtract two readings for an
  elapsed time. Not seen: `System::nanoTime` (a method reference), a bare `nanoTime()` after `import static java.lang.System.*;`, a library class that
  reaches `nanoTime` itself, and Kotlin sources, which the Java vet does not read.
