//go:build cgo

package engine

// #cgo CFLAGS: -I${SRCDIR}/wasmtimeinc
// #include <stdlib.h>
// #include <wasmtime.h>
// #include <wasmtime/component/component.h>
//
// static wasmtime_error_t *precompile_serialize(const wasmtime_component_t *c, wasm_byte_vec_t *out) {
//     return wasmtime_component_serialize(c, out);
// }
//
// static wasmtime_error_t *precompile_deserialize_file(const wasm_engine_t *e, const char *path, wasmtime_component_t **out) {
//     return wasmtime_component_deserialize_file(e, path, out);
// }
import "C"

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/bytecodealliance/wasmtime-go/v51"
)

// Compiling a component in a child process (cleat-internal/component-precompile-design-2026-11-23.md, Option A).
//
// THE TRADE, so nobody reads this as more than it is. A component compile raises a process's resident memory by ~490 MiB of Cranelift scratch (Python), and the engine keeps ~145 MiB of the result.
// Done in a child, the scratch goes back to the OS when the child exits and the worker loads the serialized artifact for ~27 MiB (73 ms). That lowers the worker's STEADY STATE. It does NOT lower the
// compile PEAK: the child runs in the worker's container, under the same cgroup limit, so the peak is the worker's baseline plus the child's, at once. parallel_compilation=false in the child roughly
// halves the child's high-water. These figures are the measurement harness's, on one machine; see the PR for what the worker itself measured.
//
// THE ARTIFACT IS NATIVE CODE. wasmtime says deserializing is not safe for arbitrary input. So the worker loads ONLY a file its own child just wrote, into a directory the worker created 0700, at a path
// the worker chose, after checking the size and sha-256 the child reported against the file. No option points deserialize anywhere else.

// componentChildRecord is the one JSON line the child prints on stdout: the evidence that a compile happened in ANOTHER process, and with what settings. The parent's own counters cannot show
// that (a parent-side compiles==0 is also what a bug that loads nothing looks like), so a test asserts on this.
type componentChildRecord struct {
	PID         int    `json:"pid"`
	Compiled    int    `json:"compiled"`
	CompileMs   int64  `json:"compile_ms"`
	SerializeMs int64  `json:"serialize_ms"`
	Bytes       int64  `json:"bytes"`
	SHA256      string `json:"sha256"`
	Fuel        bool   `json:"fuel"`
	Epoch       bool   `json:"epoch"`
	Parallel    bool   `json:"parallel_compilation"`
	MaxRSSKiB   int64  `json:"max_rss_kib"`
	// Kind is what the child compiled: "component" or "core". A record that disagrees with what the parent asked for is refused.
	Kind string `json:"kind,omitempty"`
}

// The values of --kind, and of componentChildRecord.Kind.
const (
	childKindComponent = "component"
	childKindCore      = "core"
)

// childExitModuleInvalid is the exit status of a child told --kind=core whose module did not compile. It is not 2, which is what a usage error and a component's compile error both exit,
// and not 3 or any other status the test child uses for its own harness failures: the parent must be able to tell "this module is broken" (an answer, never retried in the worker) from
// "this child could not run" (a fallback).
const childExitModuleInvalid = 11

// childFailure is a failure of the child with the exit status it should have.
type childFailure struct {
	code int
	msg  string
}

func (f *childFailure) Error() string { return f.msg }

// childArtifact is a compiled and serialized module or component, with what to release when the child is done with it.
type childArtifact struct {
	data        []byte
	free        func()
	compileMs   int64
	serializeMs int64
}

// serializeComponentArtifact compiles a component and serializes it. A failure exits 2, as it always has.
func serializeComponentArtifact(eng *wasmtime.Engine, wasm []byte) (*childArtifact, error) {
	t0 := time.Now()
	comp, err := componentCompile(eng, wasm)
	if err != nil {
		return nil, &childFailure{code: 2, msg: err.Error()}
	}
	compileMs := time.Since(t0).Milliseconds()

	t1 := time.Now()
	var vec C.wasm_byte_vec_t
	if cerr := C.precompile_serialize(comp, &vec); cerr != nil {
		C.wasmtime_component_delete(comp)
		return nil, &childFailure{code: 2, msg: "serialize: " + precompileErrString(cerr)}
	}
	return &childArtifact{
		data: unsafe.Slice((*byte)(unsafe.Pointer(vec.data)), int(vec.size)),
		free: func() {
			C.wasm_byte_vec_delete(&vec)
			C.wasmtime_component_delete(comp)
		},
		compileMs: compileMs, serializeMs: time.Since(t1).Milliseconds(),
	}, nil
}

// serializeCoreArtifact compiles a core module and serializes it. A module that does not compile exits childExitModuleInvalid, which the parent reads as the module's own error.
func serializeCoreArtifact(eng *wasmtime.Engine, wasm []byte) (*childArtifact, error) {
	if isComponentWasm(wasm) {
		return nil, &childFailure{code: 2, msg: "--kind=core was given a Component Model component"}
	}
	t0 := time.Now()
	mod, err := wasmtime.NewModule(eng, wasm)
	if err != nil {
		return nil, &childFailure{code: childExitModuleInvalid, msg: err.Error()}
	}
	compileMs := time.Since(t0).Milliseconds()
	t1 := time.Now()
	data, err := mod.Serialize()
	if err != nil {
		mod.Close()
		return nil, &childFailure{code: 2, msg: "serialize: " + err.Error()}
	}
	return &childArtifact{data: data, free: mod.Close, compileMs: compileMs, serializeMs: time.Since(t1).Milliseconds()}, nil
}

func precompileErrString(err *C.wasmtime_error_t) string {
	var msg C.wasm_byte_vec_t
	C.wasmtime_error_message(err, &msg)
	s := C.GoStringN(msg.data, C.int(msg.size))
	C.wasm_byte_vec_delete(&msg)
	C.wasmtime_error_delete(err)
	return s
}

// maxRSSKiB is this process's peak resident size in KiB. getrusage reports KiB on Linux and BYTES on macOS.
func maxRSSKiB() int64 {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0
	}
	if runtime.GOOS == "darwin" {
		return int64(ru.Maxrss) / 1024 //nolint:unconvert // Maxrss is int32 on 32-bit Linux, int64 here
	}
	return int64(ru.Maxrss) //nolint:unconvert // as above
}

// oomScoreAdjPath is where the child asks to be the kernel's first choice for an out-of-memory kill. A var so a test can point it at a file.
var oomScoreAdjPath = "/proc/self/oom_score_adj"

// lowerOOMPriority makes this process the preferred victim of a cgroup out-of-memory kill. The child exists to be thrown away: if the container runs out of memory during a compile, the kernel should
// kill the child, which the worker survives (it logs and compiles in-process), rather than choose the worker that holds every in-flight run. Raising one's own score needs no privilege. A kernel
// without the file (not Linux) is not an error.
func lowerOOMPriority(path string) error {
	return os.WriteFile(path, []byte("1000"), 0o644)
}

// RunSerializeComponentChild is the child: `<in.wasm> <out.cwasm> [--instruction-limit N] [--parallel-compilation=false] [--kind component|core]`. It compiles the component (or, with --kind=core,
// the core module) with the engine config the worker would use, serializes it to out, prints one componentChildRecord line on stdout and returns the process exit code. A core module that does not
// compile exits childExitModuleInvalid. Nothing else is read from the environment or the filesystem.
func RunSerializeComponentChild(args []string, stdout, stderr io.Writer) int {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "serialize-component: "+format+"\n", a...)
		return 2
	}
	if len(args) < 2 {
		return fail("usage: %s <in.wasm> <out.cwasm> [--instruction-limit N] [--parallel-compilation=BOOL] [--kind component|core]", SerializeComponentArg)
	}
	in, out := args[0], args[1]
	_ = lowerOOMPriority(oomScoreAdjPath) // best effort: absent off Linux
	fs := flag.NewFlagSet(SerializeComponentArg, flag.ContinueOnError)
	fs.SetOutput(stderr)
	limit := fs.Uint64("instruction-limit", 0, "fuel is enabled iff this is > 0")
	parallel := fs.Bool("parallel-compilation", true, "wasmtime parallel_compilation")
	kind := fs.String("kind", childKindComponent, "what in.wasm is: component or core")
	if err := fs.Parse(args[2:]); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		return fail("unexpected arguments: %v", fs.Args())
	}
	if *kind != childKindComponent && *kind != childKindCore {
		return fail("--kind must be %s or %s, not %q", childKindComponent, childKindCore, *kind)
	}

	wasm, err := os.ReadFile(in)
	if err != nil {
		return fail("read input: %v", err)
	}
	eng := newWasmtimeEngine(*limit > 0, *parallel)
	defer eng.Close()

	serialize := serializeComponentArtifact
	if *kind == childKindCore {
		serialize = serializeCoreArtifact
	}
	art, err := serialize(eng, wasm)
	if err != nil {
		var cf *childFailure
		if errors.As(err, &cf) {
			fmt.Fprintf(stderr, "serialize-component: %s\n", cf.msg)
			return cf.code
		}
		return fail("%v", err)
	}
	defer art.free()
	data := art.data

	// O_EXCL: the parent created an empty directory and chose this name; a file already there is not the child's to overwrite.
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fail("create output: %v", err)
	}
	sum := sha256.Sum256(data)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fail("write output: %v", err)
	}
	if err := f.Close(); err != nil {
		return fail("close output: %v", err)
	}
	rec := componentChildRecord{
		PID: os.Getpid(), Compiled: 1, CompileMs: art.compileMs, SerializeMs: art.serializeMs,
		Bytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:]),
		Fuel: *limit > 0, Epoch: true, Parallel: *parallel, MaxRSSKiB: maxRSSKiB(), Kind: *kind,
	}
	if err := json.NewEncoder(stdout).Encode(rec); err != nil {
		return fail("write record: %v", err)
	}
	return 0
}

// componentPrecompiler is the parent's side: it runs one child per cache miss, one at a time, and loads what the child wrote.
type componentPrecompiler struct {
	exe              string
	dir              string
	timeout          time.Duration
	instructionLimit uint64
	parallel         bool
	log              *slog.Logger
	sem              chan struct{} // one child at a time: a second child would double the peak this exists to bound

	// childEnv is the child's ENTIRE environment. nil means empty, never "inherit": the child needs nothing from the worker's environment, which holds database credentials.
	childEnv []string
	// childInstructionLimit overrides what the child is told, for a test that makes the child's fuel setting disagree with the worker's.
	childInstructionLimit *uint64

	childCompiles atomic.Int64        // components served from a child's artifact
	fallbacks     atomic.Int64        // misses where the child path failed and the worker compiled in-process
	onFallback    func(reason string) // set once, before the precompiler is shared; nil is none
	refusals      atomic.Int64        // misses refused because the child was killed (see ComponentCompileRefusedError)
	spawns        atomic.Int64        // children started

	memLimit uint64
	window   time.Duration
	// now is the clock the refusal window reads; a test replaces it.
	now          func() time.Time
	mu           sync.Mutex
	refusedUntil map[string]precompileRefusal // component or core module key -> when this worker will try it again, and why
	lastRecord   atomic.Pointer[componentChildRecord]
}

func newComponentPrecompiler(cfg ComponentPrecompile, instructionLimit uint64, logger *slog.Logger) (*componentPrecompiler, error) {
	if !filepath.IsAbs(cfg.Executable) {
		return nil, fmt.Errorf("component precompile: executable %q is not an absolute path", cfg.Executable)
	}
	if logger == nil {
		logger = slog.Default()
	}
	dir, err := os.MkdirTemp("", "cleat-precompile-") // 0700
	if err != nil {
		return nil, fmt.Errorf("component precompile: private directory: %w", err)
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultComponentPrecompileTimeout
	}
	window := cfg.RefusalWindow
	if window <= 0 {
		window = DefaultComponentPrecompileRefusalWindow
	}
	return &componentPrecompiler{
		exe: cfg.Executable, dir: dir, timeout: timeout, instructionLimit: instructionLimit,
		parallel: cfg.ParallelCompilation, log: logger, sem: make(chan struct{}, 1),
		memLimit: cfg.MemoryLimitBytes, window: window, now: time.Now, refusedUntil: map[string]precompileRefusal{},
	}, nil
}

// close removes the private directory. Every artifact is already deleted on every path of compile; this removes the directory itself.
func (p *componentPrecompiler) close() {
	if p != nil && p.dir != "" {
		_ = os.RemoveAll(p.dir)
	}
}

// limitedBuffer keeps at most max bytes, so a child that prints without end cannot grow the worker.
type limitedBuffer struct {
	bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); room > 0 {
		if len(p) > room {
			b.Buffer.Write(p[:room])
		} else {
			b.Buffer.Write(p)
		}
	}
	return len(p), nil
}

// runChild has a child compile and serialize wasm, and verifies what it wrote: the record, the file's type, its size and its sha-256. extra is appended to the child's arguments (--kind=core).
// The CALLER holds p.sem. With readBack the artifact is read into memory once, hashed from that buffer and returned, so the bytes that were checked are the bytes that are loaded; without it the
// artifact stays on disk at the returned path, which is what a component is deserialized from. cleanup removes the work directory and is never nil: the caller defers it at once, so no later
// failure can leave an artifact behind. On an error runChild has already cleaned up.
func (p *componentPrecompiler) runChild(wasm []byte, readBack bool, extra ...string) (path string, artifact []byte, rec componentChildRecord, cleanup func(), err error) {
	cleanup = func() {}
	work, err := os.MkdirTemp(p.dir, "c-")
	if err != nil {
		return "", nil, rec, cleanup, fmt.Errorf("workdir: %w", err)
	}
	cleanup = func() { _ = os.RemoveAll(work) }
	defer func() {
		if err != nil {
			cleanup()
			cleanup = func() {}
		}
	}()
	in, out := filepath.Join(work, "in.wasm"), filepath.Join(work, "out.cwasm")
	if err := os.WriteFile(in, wasm, 0o600); err != nil {
		return "", nil, rec, cleanup, fmt.Errorf("write input: %w", err)
	}

	limit := p.instructionLimit
	if p.childInstructionLimit != nil {
		limit = *p.childInstructionLimit
	}
	ctx, cancel := context.WithTimeout(context.Background(), p.timeout)
	defer cancel()
	p.spawns.Add(1)
	args := append([]string{SerializeComponentArg, in, out,
		"--instruction-limit", fmt.Sprint(limit), fmt.Sprintf("--parallel-compilation=%t", p.parallel)}, extra...)
	cmd := exec.CommandContext(ctx, p.exe, args...)
	cmd.Env = append([]string{}, p.childEnv...) // non-nil: an empty environment, not the worker's
	cmd.Dir = work
	var stdout, stderr limitedBuffer
	stdout.max, stderr.max = 16<<10, 16<<10
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", nil, rec, cleanup, fmt.Errorf("child: timed out after %s: %w", p.timeout, err)
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() && ws.Signal() == syscall.SIGKILL {
				return "", nil, rec, cleanup, &errPrecompileChildKilled{cause: err}
			}
			if ee.ExitCode() == childExitModuleInvalid {
				return "", nil, rec, cleanup, &errPrecompileModuleInvalid{msg: strings.TrimSpace(stderr.String())}
			}
		}
		return "", nil, rec, cleanup, fmt.Errorf("child: %w: %s", err, strings.TrimSpace(stderr.String()))
	}

	line := strings.TrimSpace(stdout.String())
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		return "", nil, rec, cleanup, fmt.Errorf("record: %w (stdout %q)", err, line)
	}
	if rec.Compiled != 1 || rec.PID == os.Getpid() || rec.PID <= 0 {
		return "", nil, rec, cleanup, fmt.Errorf("record: not a compile by another process (compiled=%d pid=%d)", rec.Compiled, rec.PID)
	}

	// The worker loads a file only if it is the one its child just wrote: same path, the size and hash the child reported.
	fi, err := os.Lstat(out)
	if err != nil || !fi.Mode().IsRegular() {
		return "", nil, rec, cleanup, fmt.Errorf("artifact: not a regular file where the child was told to write it (%v)", err)
	}
	if fi.Size() != rec.Bytes {
		return "", nil, rec, cleanup, fmt.Errorf("artifact: %d bytes on disk, the child reported %d", fi.Size(), rec.Bytes)
	}
	var got string
	if readBack {
		// Bounded by the size check above, which compared the file to what the child reported; the buffer is checked again after it is read.
		data, rerr := os.ReadFile(out)
		if rerr != nil {
			return "", nil, rec, cleanup, fmt.Errorf("artifact: %w", rerr)
		}
		if int64(len(data)) != rec.Bytes {
			return "", nil, rec, cleanup, fmt.Errorf("artifact: read %d bytes, the child reported %d", len(data), rec.Bytes)
		}
		sum := sha256.Sum256(data)
		got, artifact = hex.EncodeToString(sum[:]), data
	} else {
		f, oerr := os.Open(out)
		if oerr != nil {
			return "", nil, rec, cleanup, fmt.Errorf("artifact: %w", oerr)
		}
		h := sha256.New()
		_, cerr := io.Copy(h, f)
		f.Close()
		if cerr != nil {
			return "", nil, rec, cleanup, fmt.Errorf("artifact: hash: %w", cerr)
		}
		got = hex.EncodeToString(h.Sum(nil))
	}
	if got != rec.SHA256 {
		return "", nil, rec, cleanup, fmt.Errorf("artifact: sha256 %s does not match the child's %s", got, rec.SHA256)
	}
	return out, artifact, rec, cleanup, nil
}

// compile has a child compile and serialize a component, verifies what it wrote and loads it. A non-nil error means the caller must compile in-process; the stage names what failed. The artifact and its
// directory are removed on every path.
func (p *componentPrecompiler) compile(engine *wasmtime.Engine, wasm []byte) (*C.wasmtime_component_t, componentChildRecord, error) {
	p.sem <- struct{}{}
	defer func() { <-p.sem }()

	out, _, rec, cleanup, err := p.runChild(wasm, false)
	defer cleanup()
	if err != nil {
		return nil, rec, err
	}
	cpath := C.CString(out)
	defer C.free(unsafe.Pointer(cpath))
	var comp *C.wasmtime_component_t
	if cerr := C.precompile_deserialize_file(getEnginePtr(engine), cpath, &comp); cerr != nil {
		return nil, rec, fmt.Errorf("deserialize: %s", precompileErrString(cerr))
	}
	return comp, rec, nil
}

// compileModule is compile for a core module: a child compiles it with --kind=core, and the worker deserializes the artifact from the buffer it hashed, not from the file. NewModuleDeserializeFile is
// not used: wasmtime maps that file, so every cached module would pin an unlinked file for as long as it stays cached.
func (p *componentPrecompiler) compileModule(engine *wasmtime.Engine, wasm []byte) (*wasmtime.Module, componentChildRecord, error) {
	p.sem <- struct{}{}
	defer func() { <-p.sem }()

	_, artifact, rec, cleanup, err := p.runChild(wasm, true, "--kind="+childKindCore)
	defer cleanup()
	if err != nil {
		return nil, rec, err
	}
	if rec.Kind != childKindCore {
		return nil, rec, fmt.Errorf("record: the child compiled a %q, not a core module", rec.Kind)
	}
	mod, err := wasmtime.NewModuleDeserialize(engine, artifact)
	if err != nil {
		return nil, rec, fmt.Errorf("deserialize: %w", err)
	}
	return mod, rec, nil
}

// errPrecompileChildKilled is a child that died of SIGKILL, which in a container is nearly always the out-of-memory killer. compileComponentMiss turns it into a ComponentCompileRefusedError.
type errPrecompileChildKilled struct{ cause error }

func (e *errPrecompileChildKilled) Error() string {
	return "the precompile child was killed: " + e.cause.Error()
}
func (e *errPrecompileChildKilled) Unwrap() error { return e.cause }

// errPrecompileModuleInvalid is a core module the child could not compile. It is the module's own error, an answer and not a failure of the child: the worker neither falls back to compiling it
// in-process (a module built to fail late would get a second, uncancellable compile) nor refuses it.
type errPrecompileModuleInvalid struct{ msg string }

func (e *errPrecompileModuleInvalid) Error() string { return e.msg }

// precompileRefusal is one live refusal: until when, why, and whether the module was a core module (which decides the wording of the error).
type precompileRefusal struct {
	until  time.Time
	reason string // ComponentCompileRefusedChildKilled or ComponentCompileRefusedTimeout
	core   bool
}

// refusalFor returns how long key is still refused on this worker, and the refusal.
func (p *componentPrecompiler) refusalFor(key string) (time.Duration, precompileRefusal, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r, ok := p.refusedUntil[key]
	if !ok {
		return 0, precompileRefusal{}, false
	}
	if left := r.until.Sub(p.now()); left > 0 {
		return left, r, true
	}
	delete(p.refusedUntil, key) // expired: forget it, so the map holds only live refusals
	return 0, precompileRefusal{}, false
}

// refuse records that key's child was killed (or, for a core module, timed out: reason) and returns the error that releases the run. repeat is true when no child was started, and then the caller passes the reason and kind refusalFor returned.
func (p *componentPrecompiler) refuse(key, reason string, core bool, cause error, left time.Duration, repeat bool) error {
	if !repeat {
		p.mu.Lock()
		p.refusedUntil[key] = precompileRefusal{until: p.now().Add(p.window), reason: reason, core: core}
		p.mu.Unlock()
		left = p.window
	}
	p.refusals.Add(1)
	e := &ComponentCompileRefusedError{MemoryLimitBytes: p.memLimit, ParallelCompilation: p.parallel, RetryAfter: left, Window: p.window, Repeat: repeat, Cause: cause, Reason: reason, CoreModule: core}
	if reason == ComponentCompileRefusedTimeout {
		e.Timeout = p.timeout
	}
	return e
}

// compileComponentMiss is acquireComponent's compile step. It returns the component and whether it was compiled IN THIS PROCESS, which is what componentCache.compiles counts. With a precompiler
// configured it tries the child first and falls back to the in-process compile on any failure, logged and counted, never returned as an error.
func (b *wasmtimeBackend) compileComponentMiss(key string, wasmBytes []byte) (*C.wasmtime_component_t, bool, error) {
	// ONE compile at a time per worker, child or in-process (cleat-team/cleat#4397 follow-up): see componentCompileSem. A refusal that needs no compile is answered first, below, without waiting.
	if p := b.precompiler; p != nil {
		if left, _, refused := p.refusalFor(key); refused {
			err := p.refuse(key, "", false, nil, left, true)
			b.log().Warn("component compile refused without trying: its precompile child was killed within the refusal window", "retry_after", left.Round(time.Second))
			return nil, false, err
		}
	}
	// A component refused for want of memory within the window is answered the same way without waiting for a turn or reading the memory again.
	if h := b.compileHeadroom; h != nil {
		if left, refused := h.refusalFor(key); refused {
			return nil, false, h.refusal(0, h.needFor(len(wasmBytes)), true, left)
		}
	}
	if sem := b.componentCompileSem; sem != nil {
		start := time.Now()
		sem <- struct{}{}
		defer func() { <-sem }()
		if w := time.Since(start); w >= time.Second {
			b.log().Info("component compile waited for another compile to finish", "waited", w.Round(time.Millisecond))
		}
	}
	if p := b.precompiler; p != nil {
		if left, _, refused := p.refusalFor(key); refused {
			// One attempt per component per window: a run released for retry must not respawn a child that was just killed.
			err := p.refuse(key, "", false, nil, left, true)
			b.log().Warn("component compile refused without trying: its precompile child was killed within the refusal window", "retry_after", left.Round(time.Second))
			return nil, false, err
		}
		comp, rec, err := p.compile(b.engine, wasmBytes)
		if err == nil {
			p.childCompiles.Add(1)
			p.lastRecord.Store(&rec)
			b.log().Info("component compiled in a child process", "child_pid", rec.PID, "compile_ms", rec.CompileMs, "artifact_bytes", rec.Bytes,
				"child_max_rss_kib", rec.MaxRSSKiB, "parallel_compilation", rec.Parallel)
			return comp, false, nil
		}
		var killed *errPrecompileChildKilled
		if errors.As(err, &killed) {
			// SIGKILL is, on a container, almost always the kernel's out-of-memory kill (the child asks to be its first choice, see lowerOOMPriority). Compiling in THIS process needs more memory than
			// the child did, so it would be killed too, with every run it holds, and a restart would replay into the same compile. Refuse this one execution with the reason instead.
			refusal := p.refuse(key, "", false, err, 0, false)
			b.log().Error("component precompile child was killed; not compiling in this process, which would need more memory",
				"memory_limit_mib", p.memLimit>>20, "parallel_compilation", p.parallel, "retry_after", p.window.Round(time.Second), "error", refusal)
			return nil, false, refusal
		}
		n := p.fallbacks.Add(1)
		reason := precompileFallbackReason(err)
		if p.onFallback != nil {
			p.onFallback(reason)
		}
		b.log().Warn("component precompile in a child failed; compiling in this process, one component at a time. Every such compile costs this worker the memory a compile retains "+
			"(198 to 308 MiB for each of the first four further distinct Python components and 44 to 76 for each of the next three (mean 175)). The cause is in error: a timeout means --component-precompile-timeout (default "+DefaultComponentPrecompileTimeout.String()+") or a loaded node, an exit or an "+
			"artifact error means the child could not run or write (is the system temp directory writable and not full?), and the worker's own binary is the child, so a binary replaced under a running worker "+
			"does it. Counted on cleat_component_precompile_fallbacks_total{reason}. To compile in this process on purpose, set --component-precompile=false",
			"reason", reason, "fallbacks_total", n, "error", err)
	}
	// The compile below runs in THIS process: the fallback after a child that failed, or every compile with precompile off. Look at the memory left NOW, inside our turn, so the compile
	// ahead of us has already kept what it keeps.
	if h := b.compileHeadroom; h != nil {
		refusal, unreadable := h.check(key, len(wasmBytes))
		if refusal != nil {
			var ref *ComponentCompileRefusedError
			if errors.As(refusal, &ref) {
				b.log().Error("component not compiled in this process: not enough memory left; returning the run to the queue and keeping the components already compiled running",
					"headroom_mib", ref.HeadroomBytes>>20, "needed_mib", ref.NeededBytes>>20, "memory_limit_mib", ref.MemoryLimitBytes>>20, "retry_after", ref.RetryAfter.Round(time.Second), "reason", ref.Reason)
			}
			return nil, false, refusal
		}
		if unreadable && h.unreadable.CompareAndSwap(false, true) {
			b.log().Warn("the memory left in this container could not be read, so an in-process component compile is not checked against it")
		}
	}
	comp, err := componentCompileFunc(b.engine, wasmBytes)
	return comp, true, err
}

// markCoreRefusal says a refusal was for a core module, so the error and the release it causes name the right thing. Any other error passes through.
func markCoreRefusal(err error) error {
	var ref *ComponentCompileRefusedError
	if errors.As(err, &ref) {
		ref.CoreModule = true
	}
	return err
}

// compileModuleMiss is loadOrCompileModule's compile step for a core module, the core counterpart of compileComponentMiss and bounded the same way. A backend with neither a precompiler nor a
// headroom check (a library caller who set neither option) compiles in-process with nothing to wait for, as it always did. Otherwise it takes the one compile slot the components share, tries the
// child first, and compiles in this process only after a child that FAILED, and only above the headroom. Where a core module differs from a component:
//   - a child that times out is a refusal, not a fallback. An in-process compile cannot be cancelled, so retrying one after a timeout is the unbounded hang this exists to stop;
//   - a module the child could not compile is the module's own compile error. It is not retried in this process and does not count as a fallback.
func (b *wasmtimeBackend) compileModuleMiss(key string, wasm []byte) (*wasmtime.Module, error) {
	p, h := b.precompiler, b.compileHeadroom
	if p == nil && h == nil {
		return coreModuleCompileFunc(b.engine, wasm)
	}
	if p != nil {
		if left, r, refused := p.refusalFor(key); refused {
			err := p.refuse(key, r.reason, r.core, nil, left, true)
			b.log().Warn("core module compile refused without trying: its precompile child failed within the refusal window", "retry_after", left.Round(time.Second), "reason", r.reason)
			return nil, err
		}
	}
	if h != nil {
		if left, refused := h.refusalFor(key); refused {
			return nil, markCoreRefusal(h.refusal(0, h.needFor(len(wasm)), true, left))
		}
	}
	if sem := b.componentCompileSem; sem != nil {
		start := time.Now()
		sem <- struct{}{}
		defer func() { <-sem }()
		if w := time.Since(start); w >= time.Second {
			b.log().Info("core module compile waited for another compile to finish", "waited", w.Round(time.Millisecond))
		}
	}
	if p != nil {
		if left, r, refused := p.refusalFor(key); refused {
			err := p.refuse(key, r.reason, r.core, nil, left, true)
			b.log().Warn("core module compile refused without trying: its precompile child failed within the refusal window", "retry_after", left.Round(time.Second), "reason", r.reason)
			return nil, err
		}
		mod, rec, err := p.compileModule(b.engine, wasm)
		if err == nil {
			p.childCompiles.Add(1)
			p.lastRecord.Store(&rec)
			b.log().Info("core module compiled in a child process", "child_pid", rec.PID, "compile_ms", rec.CompileMs, "artifact_bytes", rec.Bytes, "child_max_rss_kib", rec.MaxRSSKiB)
			return mod, nil
		}
		var invalid *errPrecompileModuleInvalid
		if errors.As(err, &invalid) {
			b.log().Debug("core module did not compile in the child process", "error", invalid.msg)
			return nil, errors.New(invalid.msg)
		}
		var killed *errPrecompileChildKilled
		if errors.As(err, &killed) {
			refusal := p.refuse(key, "", true, err, 0, false)
			b.log().Error("core module precompile child was killed; not compiling in this process, which would need more memory",
				"memory_limit_mib", p.memLimit>>20, "retry_after", p.window.Round(time.Second), "error", refusal)
			return nil, refusal
		}
		reason := precompileFallbackReason(err)
		if reason == "timeout" {
			refusal := p.refuse(key, ComponentCompileRefusedTimeout, true, err, 0, false)
			b.log().Error("core module precompile child timed out; not compiling in this process, which cannot be stopped once started. Raise --component-precompile-timeout if the module is only slow",
				"timeout", p.timeout, "retry_after", p.window.Round(time.Second), "error", refusal)
			return nil, refusal
		}
		n := p.fallbacks.Add(1)
		if p.onFallback != nil {
			p.onFallback(reason)
		}
		b.log().Warn("core module precompile in a child failed; compiling in this process, one compile at a time. The cause is in error: an exit or an artifact error means the child could not run or write "+
			"(is the system temp directory writable and not full?), and the worker's own binary is the child, so a binary replaced under a running worker does it. Counted on "+
			"cleat_component_precompile_fallbacks_total{reason}. To compile in this process on purpose, set --component-precompile=false",
			"reason", reason, "fallbacks_total", n, "error", err)
	}
	// The compile below runs in THIS process: the fallback after a child that failed, or every compile with precompile off. It cannot be given a time bound, so the memory left is the only one.
	if h != nil {
		refusal, unreadable := h.check(key, len(wasm))
		if refusal != nil {
			var ref *ComponentCompileRefusedError
			if errors.As(refusal, &ref) {
				b.log().Error("core module not compiled in this process: not enough memory left; returning the run to the queue and keeping the modules already compiled running",
					"headroom_mib", ref.HeadroomBytes>>20, "needed_mib", ref.NeededBytes>>20, "memory_limit_mib", ref.MemoryLimitBytes>>20, "retry_after", ref.RetryAfter.Round(time.Second), "reason", ref.Reason)
			}
			return nil, markCoreRefusal(refusal)
		}
		if unreadable && h.unreadable.CompareAndSwap(false, true) {
			b.log().Warn("the memory left in this container could not be read, so an in-process core module compile is not checked against it")
		}
	}
	return coreModuleCompileFunc(b.engine, wasm)
}

// precompileFallbackReason names the stage of a failed child compile for a metric label, from the error p.compile built: a small closed set, never the error text.
func precompileFallbackReason(err error) string {
	msg := err.Error()
	switch {
	case strings.HasPrefix(msg, "child: timed out"):
		return "timeout"
	case strings.HasPrefix(msg, "child:"):
		return "child_exit"
	case strings.HasPrefix(msg, "record:"):
		return "record"
	case strings.HasPrefix(msg, "artifact:"):
		return "artifact"
	case strings.HasPrefix(msg, "deserialize:"):
		return "deserialize"
	case strings.HasPrefix(msg, "workdir:"), strings.HasPrefix(msg, "write input:"):
		return "workdir"
	}
	return "other"
}

// componentCompileFunc is the in-process compile; a variable only so a test can count how many run at once.
var componentCompileFunc = componentCompile

// coreModuleCompileFunc is the in-process core module compile; a variable only so a test can count how many run, and where.
var coreModuleCompileFunc = wasmtime.NewModule

// componentHandle names the compiled component for a test, which cannot import "C".
type componentHandle = *C.wasmtime_component_t
