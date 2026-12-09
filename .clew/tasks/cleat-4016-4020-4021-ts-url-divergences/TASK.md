cleat#4016/#4020/#4021: the TS URL shim's three Node divergences — the eight setters, UTS46 CheckJoiners, and the space before ?/# in an opaque path — with Node's answers pinned

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `crates/cleat-js-plugin/src/shims.js` (the URL shim's setter gate, the UTS46 host check and the opaque-path handling) and its tests, and `packages/cleat-ts/DIVERGENCES.md`; one `changelog.d/` fragment if the SDK's rules count a shim change (say which). It must not run beside another task or pull request changing those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4016, #4020 and #4021 are three filed divergences between the TS URL shim and Node, all in one file. **#3829 set the pattern and is merged** — it added the date-setter divergence test (a gate named `datesetters`) after measuring what QuickJS and Node do; READ it before writing anything.

1. **#4016** — the shim **throws** for the eight URL setters; Node accepts or silently ignores them.
2. **#4020** — the shim does not implement UTS46 `CheckJoiners`, so valid ZWNJ/ZWJ hosts are refused.
3. **#4021** — the shim keeps a space before `?`/`#` in an opaque path where Node percent-encodes it.

**READ at your head, and quote what you find:** the shim's URL parts (`shims.js` around the host/IDNA and setter code); #3829's pattern in the same file and its test; Node's answers — measure them with the Node on this machine (or quote the shim's own fixtures if they already pin Node, saying which); and `packages/cleat-ts/DIVERGENCES.md`'s current rows.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4016`, `Refs #4020`, `Refs #4021` (each on its own line if the house style wants one per issue; say which), whose body says "Closes nothing."**

1. **For each divergence, pin Node's actual answer first** (MEASURED with the Node on this machine, or READ from a fixture that already pins it — name which) and record it in the test before changing the shim.
2. **Make the shim match Node** for each, using #3829's pattern (a gate/test where the shim deliberately differs; otherwise the Node behaviour). Keep the shim's security reasoning: a value that is plausible and wrong must not be guessed — say where the line moved and why it is still safe.
3. **A test per divergence** pinning Node's answer (setters: accept/ignore; joiners: the valid ZWNJ/ZWJ host conforms; opaque path: the space is percent-encoded), and **update `packages/cleat-ts/DIVERGENCES.md` in the same change** — the row moves from divergence to conformant, with the test named.
4. **One `changelog.d/` fragment** if the SDK's rules count a shim change; say which.

**Not for this task:** other shims, the SDK's public API, the JS plugin's groups.

## Acceptance

- Each divergence's Node answer is pinned by a named test; the shim conforms; DIVERGENCES.md is updated in the same change; the tests and build pass with their output; every claim is READ / MEASURED / UNMEASURED; `gofmt`/vet untouched for Rust/TS (state the actual gates you ran).
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
