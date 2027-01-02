---
section: fixed
---
- **`cleat conformance-report` exited 2, not 1, for a failing run when a `--registry` or `--tags` table did not load (cleat#5026).** A failing test the results parser had already observed was hidden behind the `UNMEASURED:` exit for an unreadable registry override, an unreadable tag table, or a tag table that failed to parse, although every other check failure already left exit 1 in place. The failing run now prints `FAILED:` and the `UNMEASURED:` line and exits 1; a run with no failing test still exits 2. `--help` and `docs/design/tier-capabilities.md` §10.1 now state the exit 0 with a `NOTE:` versus exit 2 split for a complete run with no tagged evidence, the exact-name leaf rule, and the `pass withheld` and no-start-event reasons.
