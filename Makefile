# ---------------------------------------------------------------------------
# Cleat / Durable — Comprehensive Makefile
#
# Targets are grouped:
#   all / ci          — top-level convenience
#   lint / lint-*     — static analysis
#   test / test-*     — run test suites
#   bench / bench-*   — benchmarks & regression detection
#   build / build-*   — compile all targets
#   cluster-*         — Docker Compose cluster lifecycle
#   fmt / fmt-*       — auto-formatting
# ---------------------------------------------------------------------------
SHELL := /usr/bin/env bash
.SHELLFLAGS := -euo pipefail -c

# ----- helpers --------------------------------------------------------------
GO_PACKAGES ?= ./cleat/... ./internal/... ./plugins/... ./cmd/...
GO_BENCHTIME ?= 30s

# ---- convenience -----------------------------------------------------------

.PHONY: all
all: lint test build

.PHONY: ci
ci: lint test bench build

# ---- lint ------------------------------------------------------------------

.PHONY: lint
lint: lint-go lint-python lint-rust lint-sh

.PHONY: lint-go
lint-go: wasmtime-archive
	go vet ./...

.PHONY: lint-python
lint-python:
	ruff check python-sdk/

.PHONY: lint-rust
lint-rust:
	cd crates/cleat-macro && cargo clippy --all-targets -- -D warnings
	cd crates/cleat-sdk && cargo clippy --all-targets -- -D warnings

.PHONY: lint-sh
lint-sh:
	shellcheck scripts/*.sh benchmarks/*.sh

# cleat#5344: run the scripts/check-* guards the changed paths trigger, before the
# first push (`make lint` runs none of them). It needs no prepared wasmtime archive
# for a diff that triggers no `go test` guard; where one does, the script says
# UNMEASURED and names `make wasmtime-archive`. GUARDS_FLAGS=--slow also runs
# check-dead-exports.sh (more than ten minutes); `scripts/pre-push-guards.sh --list`
# prints the mapping.
.PHONY: guards
guards:
	scripts/pre-push-guards.sh $(GUARDS_FLAGS)

# cleat#4685: type-check cleat-team/cleat-ports' workflow packages against this
# checkout's Go SDK. Needs the network (it clones cleat-ports), so it is not part
# of `lint`. It compiles COMMITTED revs (git archive): uncommitted SDK edits are
# not seen. This target and the script header are the guard's only entry: there
# is no scripts/README.
.PHONY: check-ports
check-ports:
	scripts/check-ports-compile.sh $(or $(BASE),origin/develop) HEAD

# ---- test ------------------------------------------------------------------

.PHONY: test
test: test-go test-python test-java test-plugin-harness

.PHONY: test-go
test-go: wasmtime-archive
	go test -race -count=1 $(GO_PACKAGES)

# All three dialects in ONE invocation, with all three DSNs required: an unset
# DSN skips its dialect and the suite still prints ok, so the script exits 2
# ("unmeasured") rather than run. It reports test failures, package failures,
# build failures, timeouts and skip names, not only an exit status. See
# scripts/test-all-dbs.sh for the environment and for what it deliberately does
# not run. This target ran `go test ./internal/host/...` three times until
# cleat#3457: that path became engine/ in 3eeb74e, so every leg failed with "no
# such file or directory", and `scripts/test-all-dbs.sh --self-test` (run by the
# lint-go job) now fails if a package pattern stops resolving.
.PHONY: test-all-dbs
test-all-dbs: wasmtime-archive
	@scripts/test-all-dbs.sh

.PHONY: test-python
test-python:
	cd python-sdk && python -m pytest -v

.PHONY: test-java
test-java:
	cd crates/cleat-java && if [ -x gradlew ]; then ./gradlew test; else gradle test; fi

# ./engine/... , not ./internal/host/... : commit 3eeb74e moved internal/host/
# to engine/, so this target has been running `go test` against a path that
# does not exist. `go test` on a non-existent pattern exits non-zero, so the
# target has been failing rather than silently passing -- but it means the
# cluster suite has had no working local entry point since that rename.
#
# -p 1 for the same reason ci.yml's cluster job uses it: ./engine/... is two
# packages, engine and engine/testutil, and both build their schema into, and
# wipe rows from, the single database this target points them at. Run in
# parallel they race on the DDL in 001_schema.sql and delete each other's
# fixtures.
#
# Note this does NOT run ./tests/cluster/... . That suite is currently run by
# nothing at all -- see the UNWIRED_SUITES list in
# scripts/check-ci-package-coverage.sh. Pointing this target at it without
# first establishing that it passes would be trading a visibly broken target
# for a quietly broken one.
.PHONY: test-cluster
test-cluster: build-go cluster-up
	@echo "Waiting for cluster to be ready..."
	@sleep 10
	# -timeout=900s, not 180s (cleat#2252). cluster-up's Postgres container
	# listens on the standard 5432, which is also engine/testutil's DSN
	# fallback when no CLEAT_TEST_* is set -- so this step is a real,
	# Postgres-configured ./engine/... run, not a no-DSN one, and measured
	# 452s (engine) on a dedicated, unloaded container 2026-09-30 (see
	# CONTRIBUTING.md's "Test commands by category" for the full per-dialect
	# table and the command that re-derives it). 900s is roughly 2x that.
	#
	# A run that hits this timeout leaves shared test-database state dirty,
	# not just late -- see CONTRIBUTING.md's note on the same target for why,
	# and drop/recreate the cluster (cluster-down/cluster-up) rather than
	# trusting the next run's failures if it ever does.
	go test -p 1 -count=1 -timeout=900s ./engine/...
	$(MAKE) cluster-down

# ---- plugin harness -------------------------------------------------------

.PHONY: test-plugin-harness
test-plugin-harness: wasmtime-archive
	go test -race -count=1 -timeout=300s ./tests/plugin-harness/...

.PHONY: test-plugin-harness-all-dbs
test-plugin-harness-all-dbs: wasmtime-archive
	@echo "=== Plugin harness - PostgreSQL ==="
	@CLEAT_TEST_POSTGRES="$${CLEAT_TEST_POSTGRES:-postgres://localhost:5432/cleat?sslmode=disable}" \
		go test -count=1 -timeout=300s ./tests/plugin-harness/ -run 'MultiDB' -v
	@echo "=== Plugin harness - MySQL ==="
	@CLEAT_TEST_MYSQL="$${CLEAT_TEST_MYSQL:-root:cleat@tcp(127.0.0.1:3306)/cleat?tls=false&parseTime=true}" \
		go test -count=1 -timeout=300s ./tests/plugin-harness/ -run 'MultiDB' -v
	@echo "=== Plugin harness - MSSQL ==="
	@CLEAT_TEST_MSSQL="$${CLEAT_TEST_MSSQL:-sqlserver://sa:CleatTest123!@127.0.0.1:1433?database=master}" \
		go test -count=1 -timeout=300s ./tests/plugin-harness/ -run 'MultiDB' -v

.PHONY: test-plugin-harness-check
test-plugin-harness-check: wasmtime-archive
	@echo "Checking plugin harness..."
	@go build ./tests/plugin-harness/...
	@echo "OK"

# ---- coverage -------------------------------------------------------------

.PHONY: coverage-go
# -timeout 40m, NOT the 10m default. With a database configured the engine
# suite runs its Postgres-backed tests instead of skipping them, and it needs
# well over ten minutes -- the 10m default cuts it partway through and reports
# a package-level timeout, which carries no `"Test"` field and so is invisible
# to a check that counts test failures (CLAUDE.md, "Is this result real?").
#
# It matters here specifically because the Coverage job now supplies a database
# (see ci.yml): before that, this run skipped every DB-backed test and finished
# in minutes, so the default was never exercised.
#
# -p 1, for the reason CLAUDE.md gives: engine/testutil's CleanupPostgresTestData
# issues an UNQUALIFIED `DELETE FROM` over a list that includes
# workflow_instances, so packages running concurrently against one database
# delete each other's fixtures mid-test.
#
# And measured here rather than assumed -- it is also the difference between a
# run that measures something and a run that reports 30 failures. Running the
# seven package trees at the default parallelism against one Postgres exhausted
# it:
#
#     pq: sorry, too many clients already (53300)
#
# 30 of 62 packages failed on that alone, every failure the same, none of them
# about coverage. One package at a time is what keeps the pool bounded.
coverage-go: wasmtime-archive
	-go test -p 1 -coverprofile=coverage.out -covermode=atomic -timeout 40m ./internal/... ./plugins/... ./cmd/... ./engine/... ./plugin/... ./wasm/... ./auth/...
	cd cleat && go test -p 1 -coverprofile=../coverage_cleat.out -covermode=atomic -timeout 40m ./...

.PHONY: coverage-python
coverage-python:
	cd python-sdk && python -m pytest --cov=cleat_sdk --cov-report=term --cov-report=html:tests/coverage

.PHONY: coverage
coverage: coverage-go coverage-python
	@echo "Coverage reports generated"

.PHONY: coverage-report
coverage-report:
	go tool cover -func=coverage.out

# Thresholds (enforced via prefix matching; measured 2026-06-10):
#   engine/testutil    0%     (test helper)
#   plugins/plugintest 0%     (test helper -- NOT a plugin; see below)
#   engine/           70%     (actual 70.0% PG-only; 77.6% with all backends)
#   internal/         65%     (lowest: telemetry 65.7%)
#   plugin/           70%     (actual 71.7%)
#   cleat/wasmtest    60%     (actual 62.6%)
#   cleat/            60%     (lowest: wasmtest 62.6%)
#   plugins/          80%     (actual 84.9% overall; lowest: slacknotify 70.3%)
#   cmd/cleat-plugin-verify   0%  (utility, no tests)
#   cmd/deploy-workflow       0%  (utility, no tests)
#   cmd/wit-rewrite           0%  (utility, no tests)
#   cmd/              40%     (lowest non-zero: cleat-worker 42.8%)
#   wasm/             75%     (actual 79.4%)
#   auth/             90%     (actual 90.9%)
#
# The match below is FIRST-match-wins over `prefixes`, so a package needing its
# own floor has to be listed BEFORE the broader prefix it would otherwise fall
# under. That is why engine/testutil heads the list rather than sitting beside
# engine, and it is the whole mechanism behind the plugins/plugintest entry in
# this table.
#
# plugins/plugintest is a TEST HELPER, not a plugin, and until it was listed it
# inherited `plugins/` -- an 80% floor calibrated for real plugins. It scored
# 5.26% and the Coverage job reported a coverage collapse. It is not one: the
# package's own doc comment says why it exists, and it is the same reason
# engine/testutil is exempt --
#
#   WHY THIS IS A SEPARATE PACKAGE. The natural home is engine/testutil, and it
#   cannot go there: engine's and plugin's own tests import testutil, so
#   testutil importing either is an import cycle in the test binary.
#
# A helper that cannot live with the other helper is exempt for the same
# reason that one is. Nothing about this is a bar being lowered: it is a bar
# that was never meant for this package being correctly withdrawn, and the two
# helper entries should move together if either does.
.PHONY: coverage-check
coverage-check: coverage-go
	@cat coverage_cleat.out 2>/dev/null | grep -v "^mode:" >> coverage.out 2>/dev/null; \
	go tool cover -func=coverage.out 2>/dev/null | awk 'BEGIN { \
	    fail = 0; \
	    printf "=== Coverage by Package ===\n"; \
	    printf "%-40s %8s\n\n", "Package", "Coverage"; \
	    n = split("engine/testutil plugins/plugintest engine internal plugin cleat/wasmtest cleat plugins cmd/cleat-plugin-verify cmd/deploy-workflow cmd/wit-rewrite cmd/cleatctl cmd wasm auth", prefixes, " "); \
	    thresh["engine/testutil"] = 0; \
	    thresh["plugins/plugintest"] = 0; \
	    thresh["engine"] = 70; \
	    thresh["internal"] = 65; \
	    thresh["plugin"] = 70; \
	    thresh["cleat/wasmtest"] = 60; \
	    thresh["cleat"] = 60; \
	    thresh["plugins"] = 80; \
	    thresh["cmd/cleat-plugin-verify"] = 0; \
	    thresh["cmd/deploy-workflow"] = 0; \
	    thresh["cmd/wit-rewrite"] = 0; \
		    thresh["cmd/cleatctl"] = 75; \
	    thresh["cmd"] = 40; \
	    thresh["wasm"] = 75; \
	    thresh["auth"] = 90; \
	} \
	/^total:/ { next } \
	{ \
	    path = $$1; \
	    sub(/:[0-9]+:$$/, "", path); \
	    sub(/\/[^\/]+\.go$$/, "", path); \
	    sub(/^github\.com\/cleat-team\/cleat\//, "", path); \
	    gsub(/%$$/, "", $$NF); \
	    cov[path] += $$NF; \
	    cnt[path]++; \
	} \
	END { \
	    if (length(cov) == 0) { \
	        printf "\033[31mCoverage check FAILED: no package coverage was measured at all\033[0m\n"; \
	        printf "  coverage.out parsed to zero packages. A run that measured NOTHING must not report PASSED --\n"; \
	        printf "  this said \"Coverage check PASSED\" and exited 0 on a header-only profile (cleat#4009).\n"; \
	        exit 1; \
	    } \
	    for (p in cov) { \
	        avg = cov[p] / cnt[p]; \
	        printf "%-40s %7.2f%%\n", p, avg; \
	    } \
	    printf "\n=== Threshold Check ===\n"; \
	    printf "%-40s %8s %10s  %s\n\n", "Package", "Coverage", "Threshold", "Result"; \
	    for (p in cov) { \
	        avg = cov[p] / cnt[p]; \
	        t = -1; \
	        for (i = 1; i <= n; i++) { \
	            prefix = prefixes[i]; \
	            if (p == prefix || index(p, prefix "/") == 1) { \
	                t = thresh[prefix]; \
	                break; \
	            } \
	        } \
	        if (t < 0) continue; \
	        if (avg < t) { \
	            printf "\033[31m%-40s %7.2f%% %5d%%      FAIL\033[0m\n", p, avg, t; \
	            fail = 1; \
	        } else { \
	            printf "\033[32m%-40s %7.2f%% %5d%%      PASS\033[0m\n", p, avg, t; \
	        } \
	    } \
	    printf "\n"; \
	    if (fail) { \
	        printf "\033[31mCoverage check FAILED\033[0m\n"; \
	        exit 1; \
	    } else { \
	        printf "\033[32mCoverage check PASSED\033[0m\n"; \
	    } \
	}'

# ---- tla --------------------------------------------------------------------
#
# cleat#1996: make TLA+ checking real. Runs SANY (parse) then TLC (model
# check) for every specs/*.tla that has a matching specs/*.cfg -- currently
# just CleatClaim.tla. The other three specs in specs/ are NOT run here; see
# specs/README.md for why (superseded by cleat#1997-#2000, not being fixed).
#
# tla2tools.jar is not vendored (it is a ~2MB, rarely-changing Java jar);
# fetched once per machine/CI-cache to .bin/tla2tools.jar and verified
# against a pinned checksum below (trust-on-first-use -- see ci.yml's
# shellcheck pin for the same caveat spelled out in full: this checksum
# proves the file has not changed since the pin was written, not that
# upstream intended it).
TLA_VERSION := v1.7.4
TLA_JAR := .bin/tla2tools.jar
TLA_JAR_SHA256 := 936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88

.PHONY: tla
tla: $(TLA_JAR)
	@fail=0; \
	for cfg in specs/*.cfg; do \
		[ -e "$$cfg" ] || continue; \
		spec="$${cfg%.cfg}.tla"; \
		name="$$(basename "$$spec" .tla)"; \
		echo "==> SANY $$name"; \
		java -cp "$(TLA_JAR)" tla2sany.SANY "$$spec" || { echo "SANY FAILED: $$name"; fail=1; continue; }; \
		echo "==> TLC $$name"; \
		java -cp "$(TLA_JAR)" tlc2.TLC -config "$$cfg" "$$spec" || { echo "TLC FAILED: $$name"; fail=1; continue; }; \
	done; \
	exit $$fail

$(TLA_JAR):
	@mkdir -p "$$(dirname "$(TLA_JAR)")"
	curl -fsSL --retry 5 --retry-delay 2 --retry-all-errors \
		-o "$(TLA_JAR)" \
		"https://github.com/tlaplus/tlaplus/releases/download/$(TLA_VERSION)/tla2tools.jar"
	@if command -v sha256sum >/dev/null 2>&1; then \
		echo "$(TLA_JAR_SHA256)  $(TLA_JAR)" | sha256sum -c -; \
	else \
		echo "$(TLA_JAR_SHA256)  $(TLA_JAR)" | shasum -a 256 -c -; \
	fi

# ---- bench -----------------------------------------------------------------

.PHONY: bench
bench: wasmtime-archive
	go test -bench=. -benchmem -benchtime=$(GO_BENCHTIME) ./benchmarks/

# Cross-framework comparison lives in cleat-team/cleat-bench, which has runners
# for all three frameworks and the infrastructure to run them on equal hardware.
# This target used to call ./benchmarks/compare.sh, a weaker in-repo duplicate
# that was removed with benchmarks/comparative/.
.PHONY: bench-compare
bench-compare: wasmtime-archive
	@echo "Comparative benchmarks moved to https://github.com/cleat-team/cleat-bench"
	@echo "  git clone git@github.com:cleat-team/cleat-bench.git && cd cleat-bench && make bench-quick"
	@exit 1

.PHONY: bench-save
bench-save: wasmtime-archive
	@mkdir -p .benchmarks
	@go test -bench=. -benchmem -benchtime=$(GO_BENCHTIME) ./benchmarks/ \
		| tee .benchmarks/current-$$(uname -m)-go$$(go version | cut -d' ' -f3 | cut -d'.' -f1,2).txt

# ---- build -----------------------------------------------------------------

.PHONY: build
build: build-go build-python build-java

.PHONY: build-go
build-go: wasmtime-archive
	go build ./cmd/...

.PHONY: build-python
build-python:
	cd python-sdk && pip install --upgrade pip && pip install .

.PHONY: build-java
build-java:
	cd crates/cleat-java && if [ -x gradlew ]; then ./gradlew build; else gradle build; fi

# ---- cluster ---------------------------------------------------------------

.PHONY: cluster-up
cluster-up: wasmtime-archive
	go build -o cleat-worker ./cmd/cleat-worker
	docker build -t cleat-worker:latest .
	docker compose -f docker-compose.cluster.yml up -d

.PHONY: cluster-down
cluster-down:
	docker compose -f docker-compose.cluster.yml down -v

.PHONY: cluster-logs
cluster-logs:
	docker compose -f docker-compose.cluster.yml logs -f

# ---- fmt -------------------------------------------------------------------

.PHONY: fmt
fmt: fmt-go fmt-python fmt-rust

.PHONY: fmt-go
fmt-go:
	go fmt ./...
	@if [ -n "$$(go fmt ./...)" ]; then echo "[!] Some files were reformatted by go fmt"; fi

.PHONY: fmt-python
fmt-python:
	ruff format python-sdk/

# cleat#4667: the Rust crates whose formatting is checked, and the toolchain whose
# rustfmt checks them. CI's Lint job runs `make rustfmt-toolchain fmt-check-rust`,
# so this is the only copy of the list and of the version. No crate carries a
# rustfmt.toml, so each is formatted at rustfmt's defaults for its own edition.
# The other Rust packages in the tree (examples/rust-all-host-calls,
# tests/plugin-harness/testdata/hostcallsrust, testdata/agentclientrust and the
# testdata/vet-checks/rust fixtures) are left out on purpose: the vet fixtures'
# layout may be what they test, and the rest are not part of cleat#4667's scope.
# RUST_FMT_COUNT is the number of entries below; fmt-check-rust fails when the
# list stops matching it, so a crate cannot be dropped (or added) unnoticed.
RUST_FMT_COUNT := 7
RUST_FMT_DIRS := \
	crates/cleat-js-link \
	crates/cleat-js-plugin \
	crates/cleat-macro \
	crates/cleat-sdk \
	crates/cleat-test \
	examples/rust-workflow \
	tests/plugin-harness/testdata/rustworkflow

# rustc 1.96.0 ships rustfmt 1.9.0-stable (ac68faa20c 2026-05-25), the rustfmt
# these crates were formatted with. `make rustfmt-toolchain` installs it once.
# A toolchain carrying the same rustfmt can stand in: RUSTFMT_TOOLCHAIN=stable.
# RUSTUP_AUTO_INSTALL=0 stops rustup from installing a missing pin by itself
# (its default, measured 2026-12-08 on rustup 1.29.0): without the pin these targets fail
# with "toolchain ... is not installed" and leave the rustup home alone.
RUSTFMT_TOOLCHAIN ?= 1.96.0
RUSTFMT_CARGO = RUSTUP_AUTO_INSTALL=0 cargo +$(RUSTFMT_TOOLCHAIN)

.PHONY: rustfmt-toolchain
rustfmt-toolchain:
	rustup toolchain install $(RUSTFMT_TOOLCHAIN) --profile minimal --component rustfmt --no-self-update

.PHONY: fmt-rust
fmt-rust:
	@for d in $(RUST_FMT_DIRS); do (cd "$$d" && $(RUSTFMT_CARGO) fmt) || exit 1; done

# Checks every directory before failing, and names each one that fails, so one
# unformatted crate does not hide another. Prints the rustfmt version once and
# one line per directory, so a green log shows what was checked.
.PHONY: fmt-check-rust
fmt-check-rust:
	@[ $(words $(RUST_FMT_DIRS)) -eq $(RUST_FMT_COUNT) ] || { echo "RUST_FMT_DIRS has $(words $(RUST_FMT_DIRS)) entries, RUST_FMT_COUNT says $(RUST_FMT_COUNT): update both together" >&2; exit 2; }
	@$(RUSTFMT_CARGO) fmt --version
	@fail=0; for d in $(RUST_FMT_DIRS); do \
	  echo "cargo fmt --check: $$d"; \
	  if ! (cd "$$d" && $(RUSTFMT_CARGO) fmt --check); then \
	    echo "cargo fmt --check failed in $$d" >&2; fail=1; \
	  fi; \
	done; exit $$fail

# ---- clew (Neon-backed durable dev) -----------------------------------------

.PHONY: clew
clew: wasmtime-archive
	@go build -o cleat-worker ./cmd/cleat-worker
	@if [ -z "$${CLEW_DATABASE_URL:-}" ]; then \
		echo "ERROR: CLEW_DATABASE_URL is not set."; \
		echo ""; \
		echo "Create a .env file in the cleat repo root with:"; \
		echo '  CLEW_DATABASE_URL="postgresql://user:pass@ep-xxx.us-east-1.aws.neon.tech/neondb?sslmode=require"'; \
		echo ""; \
		echo "Or export it directly:"; \
		echo "  export CLEW_DATABASE_URL=\"...\""; \
		exit 1; \
	fi
	@echo "Starting cleat-worker against Neon (migrations run automatically)..."
	./cleat-worker --db "$${CLEW_DATABASE_URL}" --api-addr=:8080 --migrate-on-start

# ---- tools ------------------------------------------------------------------

GO_MIN_VERSION := 1.27
# There used to be a refusal here for Go 1.27.4 and newer (cleat#3787), whose cgo
# rejects the libwasmtime.a that wasmtime-go ships (bytecodealliance/wasmtime-go#299).
# A checkout no longer links that library: `make wasmtime-archive` prepares the
# official release with the LLVM sections stripped, which those Go releases accept
# (cleat#3701), and go.mod's toolchain is go1.27.5. The refusal was removed with the
# hold; cmd/cleat-worker/a_makefile_does_not_reject_the_toolchain_gomod_pins_test.go
# fails if a Go this repository builds with is ever refused again.
.PHONY: tools
tools: tools-go tools-rust tools-python tools-java
	@echo "=== All toolchains checked ==="

.PHONY: tools-go
tools-go:
	@if command -v go >/dev/null 2>&1; then \
		VER=$$(go version | sed -E 's/^go version go([0-9]+\.[0-9]+).*/\1/'); \
		MAJOR=$$(echo $$VER | cut -d. -f1); \
		MINOR=$$(echo $$VER | cut -d. -f2); \
		MIN_MAJOR=$$(echo $(GO_MIN_VERSION) | cut -d. -f1); \
		MIN_MINOR=$$(echo $(GO_MIN_VERSION) | cut -d. -f2); \
		if [ "$$MAJOR" -gt "$$MIN_MAJOR" ] || ([ "$$MAJOR" -eq "$$MIN_MAJOR" ] && [ "$$MINOR" -ge "$$MIN_MINOR" ]); then \
			echo "[OK] Go $$(go version | head -1)"; \
		else \
			echo "[OLD] Go $$(go version | head -1) — need $(GO_MIN_VERSION)+. Install from https://go.dev/dl/"; \
		fi; \
	else \
		echo "[MISSING] Go $(GO_MIN_VERSION)+ — install from https://go.dev/dl/"; \
		echo "  Linux:   wget https://go.dev/dl/go1.27.4.linux-amd64.tar.gz && sudo rm -rf /usr/local/go && sudo tar -C /usr/local -xzf go1.27.4.linux-amd64.tar.gz"; \
		echo "  macOS:   brew install go"; \
	fi


.PHONY: tools-rust
tools-rust:
	@if command -v cargo >/dev/null 2>&1; then \
		echo "[OK] cargo $$(cargo --version | cut -d' ' -f2)"; \
		rustup target list --installed | grep -q wasm32-unknown-unknown && echo "[OK] rust target wasm32-unknown-unknown" || \
			(echo "[ADDING] rust target wasm32-unknown-unknown" && rustup target add wasm32-unknown-unknown); \
	else \
		echo "[MISSING] Rust — install from https://rustup.rs"; \
		echo "  curl --proto '=https' --tlsv1.2 -sSf https://sh.rustup.rs | sh"; \
	fi

.PHONY: tools-python
tools-python:
	@if command -v python3 >/dev/null 2>&1; then \
		echo "[OK] python3 $$(python3 --version | cut -d' ' -f2)"; \
	else \
		echo "[MISSING] Python 3 — install from https://python.org"; \
	fi
	@if python3 -c "import componentize" 2>/dev/null; then \
		echo "[OK] componentize-py"; \
	else \
		echo "[MISSING] componentize-py — install with: pip install componentize-py==0.25.1"; \
	fi
	@cd python-sdk && python3 -c "import cleat_sdk" 2>/dev/null && echo "[OK] cleat_sdk (editable)" || \
		echo "[MISSING] cleat_sdk — install with: cd python-sdk && pip install -e ."

.PHONY: tools-java
tools-java:
	@if command -v gradle >/dev/null 2>&1; then \
		echo "[OK] Gradle $$(gradle --version | grep '^Gradle ' | cut -d' ' -f2)"; \
	elif [ -x crates/cleat-java/gradlew ]; then \
		echo "[OK] Gradle wrapper (gradlew)"; \
	else \
		echo "[MISSING] Gradle — install from https://gradle.org/install/"; \
	fi
	@if command -v java >/dev/null 2>&1; then \
		echo "[OK] Java $$(java -version 2>&1 | head -1)"; \
	else \
		echo "[MISSING] JDK 11+ — install from https://adoptium.net"; \
	fi

.PHONY: tools-check
tools-check:
	@echo "=== WASM Compilation Toolchains ==="
	@echo ""
	@$(MAKE) --no-print-directory tools-rust
	@echo ""
	@$(MAKE) --no-print-directory tools-python
	@echo ""
	@$(MAKE) --no-print-directory tools-java
	@echo ""
	@echo "=== Done ==="

# Every target that runs go and may import wasmtime depends on this one: go.work replaces the wasmtime-go module with the directory it builds (cleat#3701),
# and a go command that imports wasmtime fails while that directory is missing. It is a no-op when .wasmtime is already up to date.
# The official wasmtime C API library, verified against the digests in scripts/wasmtime-archive.pins and with its LLVM bitcode sections removed, laid out as a
# copy of the wasmtime-go module under .wasmtime/. See the header of scripts/wasmtime-archive.sh for why and what it needs.
.PHONY: wasmtime-archive
wasmtime-archive:
	@scripts/wasmtime-archive.sh prepare

.PHONY: setup
setup:
	@echo "=== Cleat Setup ==="
	@echo ""
	@$(MAKE) --no-print-directory tools-go
	@# After the toolchain check, and only with a Go to run it: a checkout links the prepared wasmtime library, so setup prepares it (cleat#3701).
	@# tools-go is a pure toolchain check and must not do this itself: it has to work, and refuse, with no Go or the wrong one.
	@if command -v go >/dev/null 2>&1; then $(MAKE) --no-print-directory wasmtime-archive; fi
	@echo ""
	@echo "Next steps:"
	@echo "  1. Start PostgreSQL:  docker compose -f docker-compose.partner.yml up -d postgres"
	@echo "  2. Build CLI:         go build -o ./bin/cleat ./cmd/cleat && go build -o ./bin/cleat-worker ./cmd/cleat-worker"
	@echo "  3. Verify:            make tools"
	@echo "  4. Run dev mode:      ./bin/cleat dev --entry-point Greet --input '{\"name\":\"Ada\"}' ./testdata/hello/"
	@echo ""
	@echo "See docs/tutorials/quick-start.md for a full walkthrough."

.PHONY: setup-full
setup-full:
	@echo "=== Cleat Full Setup ==="
	@echo ""
	@$(MAKE) --no-print-directory tools
	@go build ./...
	@echo ""
	@echo "Full toolchain ready. Run 'make test' to verify."
