# A Linux toolchain for building Python workflow components.
#
# Why this exists: componentize-py cannot run on the macOS dev machines. Its embedded
# wasmtime installs a mach exception handler into a guarded port and the process dies
# with EXC_GUARD / GUARD_TYPE_MACH_PORT. That guard is a Darwin kernel feature with no
# Linux equivalent, which is why the Linux CI runners have always been able to build
# Python components while a developer's Mac could not.
#
# The consequence was that four Python tests skipped locally forever, and tier 1's
# contract is that a skip is a failure. This image removes the asymmetry: the same
# toolchain runs on a Mac (inside a Linux VM), on a Linux workstation, and in CI.
#
# The output of a componentize run is a .wasm file, which is architecture-independent,
# so an arm64 container producing a component for an amd64 runner is fine.
#
# Build:  docker build -f scripts/docker/python-toolchain.Dockerfile -t cleat-py-toolchain .
# Use:    mkdir -p .wasmtime
#         docker run --rm -v "$PWD":/src -v /src/.wasmtime -v cleat-wasmtime-cache:/cache \
#           -w /src -e CGO_ENABLED=1 cleat-py-toolchain sh -c \
#           "scripts/wasmtime-archive.sh prepare --cache /cache && go test ./engine/ -run 'TestPython'"
#
# WHY /src/.wasmtime GETS A VOLUME OF ITS OWN (cleat#4604). go.work replaces
# the wasmtime-go module with ./.wasmtime/wasmtime-go (cleat#4569), and
# `make wasmtime-archive` fills that with the HOST's library -- on a Mac the
# macOS one. Mounted into Linux as it was, the build looks in
# build/linux-<arch>, finds no library and stops. Measured 2026-12-11 on an
# arm64 Mac, the recipe as it stood:
#
#   /usr/bin/ld: cannot find -lwasmtime: No such file or directory
#   FAIL	github.com/cleat-team/cleat/engine [build failed]
#
# It does not link a macOS library into Linux; it finds none.
# `-v /src/.wasmtime` is an ANONYMOUS volume over that path: the container
# never sees the host's directory, nothing is written to it, and --rm
# deletes the volume with the container. `prepare` fills it with the pinned
# LINUX archive for the container's own platform, as the worker image does
# (cleat#4573).
#
# Not a NAMED volume for that tree: a name is shared by every checkout on the
# host, and prepare replaces the directory wholesale whenever the pins or the
# script differ -- under any other container linking against it. Only the
# download cache is shared (cleat-wasmtime-cache); prepare checks a cached
# tarball's sha256 on every read. TWO FIRST RUNS STARTED TOGETHER into an
# empty cache are the one local cause of
#
#   FINDING: linux-aarch64: the downloaded ... does not match the pinned sha256
#
# which reads as upstream having changed the bytes and is not that: run again.
# A cached run spends about 13s in prepare (measured 2026-12-11, arm64).
# `docker volume rm cleat-wasmtime-cache` when done.
#
# `mkdir -p .wasmtime` first: when it is absent docker creates the mount
# point itself, and on a Linux host with rootful docker it would be owned by
# root, so a later host `make wasmtime-archive` could not write there (read
# from docker's behaviour, not measured).
#
# CHECK THE MOUNT FIRST. This is the one precondition worth a command of its
# own, because failing it does not look like a mount problem:
#
#   docker run --rm -v "$PWD":/src cleat-py-toolchain test -f /src/go.mod \
#     || echo "your docker runtime is not bind-mounting $PWD"
#
# A runtime that cannot mount the path produces an *empty* directory and says
# nothing, so the run fails with
#
#   go: go.mod file not found in current directory or any parent directory
#
# which reads as a broken checkout. Mounting the repo root instead is worse --
# it succeeds and serves a different tree entirely.
#
# THIS USED TO NAME A CONTEXT -- `docker --context desktop-linux run ...` -- and
# that is why the check above replaced it. A context name is a property of one
# machine at one time; the property that actually matters is whether the mount
# works. Two dated observations, kept as evidence rather than as instructions:
#
#   2026-08-06  colima could not mount /Users/Shared/... at all, silently.
#               `--context desktop-linux` was the fix on that machine.
#   2026-09-16  this machine runs orbstack and has no colima. `docker --context
#               desktop-linux` FAILS outright -- "failed to connect to the
#               docker API at unix:///Users/rcownie/.docker/run/docker.sock" --
#               because Docker Desktop is not running, while a plain
#               `docker run -v "$PWD":/src` mounts the tree correctly (go.mod
#               visible, 63 entries). See cleat#1694, and cleat#1667 for the
#               platform change.
#
# So the instruction that was right in August could not work in September, and
# a reader following it got a connection error rather than a hint. Run the check.
#
# CGO_ENABLED=1 for the same reason it is pinned everywhere else: without it
# NewWasmtimeBackend is the `!cgo` stub (engine/backend_wasmtime_stub.go),
# which returns ErrWasmtimeCGOUnavailable, and there is no WASM backend at all.
# The wazero backend was deleted in #459. With it the run reports
#
#   wasmtime registered for [go java rust python javascript]
#
# ---------------------------------------------------------------------------
# If the mount check above FAILS -- recipe verified on colima
# ---------------------------------------------------------------------------
#
# Keyed on the failing check rather than on a runtime name, for the reason the
# header gives: the name that needed this in September was not the name that
# needed it in August. Verified 2026-09-04 on the WS-3 checkout, where
# `docker context ls` offered only colima profiles. All six Python component
# tests pass this way; the recipe is three changes, none obvious:
#
#   1. STAGE THE TREE UNDER $HOME. colima mounts $HOME and does not mount
#      /Users/Shared/... or /tmp/colima. This is the empty-mount trap above,
#      so confirm the mount before trusting a result:
#
#        git archive <ref> | tar -x -C ~/cleat-run
#        mkdir -p ~/cleat-run/.wasmtime
#        docker --context colima run --rm -v ~/cleat-run:/src alpine ls /src
#
#      Mount ~/go/pkg/mod as /go/pkg/mod too, or the module download dominates.
#
#   2. --network host FOR THE DB-BACKED TESTS. TestPythonCronEndToEnd needs
#      Postgres, and the databases run INSIDE the colima VM -- so
#      host.docker.internal:5434 is NOT reachable while localhost:5434 is,
#      once the container shares the VM's network. Pass the DSN BY NAME so it
#      is inherited rather than written into argv:
#
#        docker --context colima run --rm --network host \
#          -v ~/cleat-run:/src -v ~/go/pkg/mod:/go/pkg/mod -w /src \
#          -v /src/.wasmtime -v cleat-wasmtime-cache:/cache \
#          -e CGO_ENABLED=1 -e CLEAT_TEST_POSTGRES \
#          <tag> sh -c "scripts/wasmtime-archive.sh prepare --cache /cache \
#            && go test ./engine/ -run 'Python|Component' -count=1"
#
#   3. REBUILD BEFORE TRUSTING AN EXISTING IMAGE, and this is the one that
#      costs a whole session. A `cleat-py-toolchain` built before the
#      wasm-tools layer above has componentize-py but no wasm-tools, and
#      toolsAvailable() gates on BOTH -- so every Python component test SKIPS
#      and the suite prints `ok`. A green run over code nothing executed is
#      exactly what CLAUDE.md's "Is this result real?" section is about.
#      Measured 2026-09-04: a stale image gave 6 skips, a rebuilt one gave
#      23 pass / 0 skip / 0 fail. The build context must be the repository
#      root, because of the COPY of python-sdk/componentize-py-requirements.txt
#      below (an empty directory built this image until that COPY was added);
#      the staged tree is a repository root:
#
#        docker --context colima build -f scripts/docker/python-toolchain.Dockerfile \
#          -t cleat-py-toolchain ~/cleat-run
#
#   The colima recipe's `-v /src/.wasmtime` and `prepare --cache /cache` lines
#   were added for cleat#4604 and are NOT measured on colima; only the plain
#   recipe above was run (OrbStack, 2026-12-11).
#
# Why this is worth the lines: these are the only tests that exercise
# componentCallRun and the Component Model callback path (engine/component_cgo.go).
# Editing that file with them skipping means editing code nothing local covers.
FROM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f

RUN apt-get update && apt-get install -y --no-install-recommends \
      python3 python3-pip python3-venv ca-certificates curl xz-utils \
    && rm -rf /var/lib/apt/lists/*

# wasm-tools is a SECOND prerequisite, and a separate one. The engine's Python tests
# (component_fence_test.go, python_wasm_e2e_test.go) check for it independently of
# componentize-py and skip on "missing: wasm-tools" -- so installing componentize-py
# alone still leaves them skipping, just with a different message. It ships as a
# prebuilt binary; `cargo install wasm-tools` (what the skip message suggests) would
# drag a whole Rust toolchain into this image for one executable.
#
# The version and both digests are the SAME pin the workflows carry, and they move
# together with it (cleat#3923): the x86_64 digest is tier1-gate.yml's
# WASM_TOOLS_SHA256, and both digests are subjects of one SLSA attestation for the
# release (re-verified 2026-12-30; the command and the record of it are in
# tier1-gate.yml's top-level env comment). The download is checked offline against
# the digest for this machine's arch before it is unpacked, so a changed or
# truncated tarball fails the build rather than installing. Overriding only
# WASM_TOOLS_VERSION with --build-arg therefore fails the check, on purpose.
ARG WASM_TOOLS_VERSION=1.255.0
ARG WASM_TOOLS_SHA256_X86_64=a62237f4731c45f665f1115cad39acaeec02963cbc848c9473ab033eed837072
ARG WASM_TOOLS_SHA256_AARCH64=b51adcd4b7e2b85c689af3a1800534e7de192fdf47b1b6b6a8b5bcb0f449c392
RUN set -eux; \
    case "$(uname -m)" in \
      aarch64) arch=aarch64; sha="${WASM_TOOLS_SHA256_AARCH64}" ;; \
      x86_64)  arch=x86_64;  sha="${WASM_TOOLS_SHA256_X86_64}" ;; \
      *) echo "unsupported arch $(uname -m)" >&2; exit 1 ;; \
    esac; \
    curl -sSLf -o /tmp/wasm-tools.tar.gz "https://github.com/bytecodealliance/wasm-tools/releases/download/v${WASM_TOOLS_VERSION}/wasm-tools-${WASM_TOOLS_VERSION}-${arch}-linux.tar.gz"; \
    echo "${sha}  /tmp/wasm-tools.tar.gz" | sha256sum -c -; \
    tar xzf /tmp/wasm-tools.tar.gz -C /tmp; \
    mv /tmp/wasm-tools-*/wasm-tools /usr/local/bin/wasm-tools; \
    rm -rf /tmp/wasm-tools-* /tmp/wasm-tools.tar.gz; \
    wasm-tools --version

# A venv, because bookworm's python is externally-managed (PEP 668) and pip refuses
# to install into it without --break-system-packages.
ENV VIRTUAL_ENV=/opt/venv
RUN python3 -m venv "$VIRTUAL_ENV"
ENV PATH="$VIRTUAL_ENV/bin:$PATH"

# componentize-py is installed from the ONE file that states its version and the sha256 of every file PyPI publishes for it
# (cleat#4355), with --require-hashes, exactly as CI does through scripts/install-componentize-py.sh: pip refuses a file whose hash is
# not listed. The build context is the repository root (see "Build:" above), so the file is there to COPY.
COPY python-sdk/componentize-py-requirements.txt /tmp/componentize-py-requirements.txt
RUN pip install --no-cache-dir --upgrade pip \
    && pip install --no-cache-dir --require-hashes --no-deps -r /tmp/componentize-py-requirements.txt \
    && rm /tmp/componentize-py-requirements.txt

# Fail the build rather than the test run if the toolchain is not actually usable.
RUN componentize-py --version

WORKDIR /src
