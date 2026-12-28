# 05: there is no replay flag

**Entry.** No cleat SDK tells a workflow whether it is being replayed, so a workflow cannot branch on it. Code that
tries to is refused by the compiler, before anything runs.

**Interpretation, stated plainly.** The task text names this entry "no replay flag" and does not define it. This
README reads it as the sentence above. The evidence for the absence (MEASURED, 2026-12-28):

```sh
git grep -n -i 'isreplaying\|is_replaying' -- cleat python-sdk/cleat_sdk packages/cleat-ts
```

prints no lines (exit 1). The same pattern over `REVIEW-2026-08-09.md` prints line 719, which records the earlier
decision to delete an `isReplaying()` (#448), so the pattern can match.

## What it shows

`testdata/go/is_replaying` calls `IsReplaying()` on its `HostCalls` value to skip a side effect on replay. `cleat.HostCalls` has no such
method, so the package does not type-check.

## The command

```sh
./run.sh 05
```

```sh
"$CLEAT" vet --lang go ./testdata/go/is_replaying
```

## Measured (2026-12-28, `./run.sh 05`)

```
Error loading package: package load errors: [github.com/cleat-team/cleat/examples/refusals/05-no-replay-flag/testdata/go/is_replaying: <repo>/examples/refusals/05-no-replay-flag/testdata/go/is_replaying/is_replaying.go:11:8: h.IsReplaying undefined (type cleat.HostCalls has no field or method IsReplaying)]. Check imports, dependencies, and syntax in the listed packages.
exit=1
```

`go build` on the same directory prints the compiler's own line, quoted here without the receiver name it begins
with: `IsReplaying undefined (type cleat.HostCalls has no
field or method IsReplaying)`, and exits 1 (MEASURED by hand, not a runner row).

## Notes

- The runner's fragment names the method. A bare `undefined` would also match an unrelated failure such as
  `undefined: cleat` from a broken import.
- Only Go is shown. The `git grep` above covers the Python and TypeScript SDKs too and finds nothing there. What
  Python or TypeScript do with a call to a method that does not exist is not shown here (UNMEASURED).
